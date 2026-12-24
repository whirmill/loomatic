package lane

// What an advisor lane's caller was told (#470). The owner talks to an advisor directly, so its decisions are often
// recorded before any send to it: a send's checkpoint baseline (the checkpoints there at the send) and its cursor
// (one per assignment) would hide them or never keep them. An advisor lane's checkpoints are counted instead by one
// cursor per caller of their own, <lane>/.meta/told-<caller>: how many of its checkpoints that caller was told. A wait
// or watch of an advisor lane takes it as its baseline (nothing is baselined away), every outcome a caller is given
// moves it on, and `lane status` counts what is left.

import (
	"path/filepath"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// ToldPrefix names an advisor lane's per-caller told cursor in its .meta directory.
const ToldPrefix = "told-"

// toldPath is who's told cursor of lane; "" for a name either cannot have.
func toldPath(lane, who string) string {
	if !callerName.MatchString(who) {
		return ""
	}
	meta, err := LaneMeta(lane)
	if err != nil {
		return ""
	}
	return filepath.Join(meta, ToldPrefix+who)
}

// AdviseTold is how many of lane's checkpoints who was told (0 before any).
func AdviseTold(lane, who string) int {
	path := toldPath(lane, who)
	if path == "" {
		return 0
	}
	number, ok := jsonvalue.Int(readJSON(path).Value("log"))
	if !ok || number < 0 {
		return 0
	}
	return int(number)
}

// TellAdvisor moves who's told cursor of lane on to log checkpoints (never back).
func TellAdvisor(lane, who string, log int) {
	path := toldPath(lane, who)
	if path == "" || log <= AdviseTold(lane, who) {
		return
	}
	data := jsonvalue.NewObject("caller", who, "log", log, "updated", now())
	_ = shared.WritePrivate(path, []byte(jsonvalue.Dump(jsonvalue.SortKeys(data))), true)
}

// AdviseSpec is the checkpoint spec a wait or watch of advisor lane follows for who: every checkpoint after the ones
// who was told.
func AdviseSpec(lane, who string) *jsonvalue.Object {
	return jsonvalue.NewObject("lane", lane, "file", nil, "pattern", CheckpointPat, "log", AdviseTold(lane, who),
		"lines", 0)
}

// tellAdvisorOf moves the told cursor of a delivered outcome of an advisor lane: what its checkpoints counted.
func tellAdvisorOf(item *staged) {
	target := item.View.Target
	if !AdviseLane(target) {
		return
	}
	spec, ok := item.Fields.Value("checkpoints").(*jsonvalue.Object)
	if !ok {
		return
	}
	if log, ok := jsonvalue.Int(spec.Value("log")); ok {
		TellAdvisor(target, item.View.Who, int(log))
	}
}

// UntoldAdvice is how many decisions and alerts of advisor lane who was not told yet.
func UntoldAdvice(lane, who string) (decisions, alerts int) {
	func() {
		defer recoverLane()
		kinds, _ := jsonvalue.List(CheckpointNews(AdviseSpec(lane, who)).Value("kinds"))
		for _, kind := range kinds {
			switch kind {
			case Decision:
				decisions++
			case "alert":
				alerts++
			}
		}
	}()
	return decisions, alerts
}
