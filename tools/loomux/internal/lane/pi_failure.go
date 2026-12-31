package lane

// A Pi lane's failure record (#644, PiFailure) on both backends: what Herdr's state lacks (Pi's error text), and
// the typed class Pi's own wording loses (a throttle and an exhausted entitlement both read "You have hit your ChatGPT
// usage limit"). The record is the turn's own (pi-loomatic-core clears it at the next agent_start); a reader takes
// it only for the lane's current generation.

import (
	"fmt"
	"sync"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// piFailureLabel is the label of an entitlement the failure record's code proves and no detector named.
const piFailureLabel = "ChatGPT subscription usage limit"

// piPlanCode is the code of a plan that does not include the model: that route's hold, until cleared (no reset).
const piPlanCode = "usage_not_included"

// laneFailure is the lane's own Pi failure record: its start record here of kind pi, this generation's record.
func laneFailure(lane string, record *jsonvalue.Object) *jsonvalue.Object {
	if record == nil {
		record = StartRecord(lane)
	}
	if record == nil || !jsonvalue.Eq(record.Value("kind"), "pi") {
		return nil
	}
	return PiFailure(lane, textOf(record.Value("generation")))
}

// piFailureNote is the failure a settled Pi lane's record states ("" for none) and when it was written: what Herdr,
// which keeps no Pi error text, reports as the lane's failure, as Rex's root record does.
func piFailureNote(lane string) (string, *float64) {
	data := laneFailure(lane, nil)
	if data == nil {
		return "", nil
	}
	message := collapseSpaces(jsonvalue.Str(data.Value("message")))
	if message == "" {
		message = "pi failed (" + jsonvalue.Str(data.Value("class")) + ")"
	}
	at, _ := jsonvalue.Float(data.Value("at"))
	return message, &at
}

// namedRecord is a copy of a lane's start record with its name, what piRecordStates reads (a start record names no
// lane).
func namedRecord(record *jsonvalue.Object, lane string) *jsonvalue.Object {
	if record == nil {
		record = jsonvalue.NewObject()
	}
	return record.Copy().Set("name", lane)
}

// piRecordStates is whether detail is what the Pi lane's own failure record (this generation's) states: a detail off
// Rex is structured only then, never a screen's or another source's text (#644).
func piRecordStates(record *jsonvalue.Object, detail string) bool {
	lane, _ := record.Value("name").(string)
	if lane == "" || !LaneName.MatchString(lane) {
		return false
	}
	data := PiFailure(lane, textOf(record.Value("generation")))
	if data == nil {
		return false
	}
	message := collapseSpaces(jsonvalue.Str(data.Value("message")))
	return message != "" && message == collapseSpaces(detail)
}

// herdrLookTimes is when the record each pane's last Herdr look answered from was written (Herdr's LookTime): a
// tracker ignores a failure written before its send.
var (
	herdrLookTimes   = map[string]float64{}
	herdrLookTimesMu sync.Mutex
)

func setHerdrLookTime(pane string, at *float64) {
	herdrLookTimesMu.Lock()
	defer herdrLookTimesMu.Unlock()
	if at == nil {
		delete(herdrLookTimes, pane)
		return
	}
	herdrLookTimes[pane] = *at
}

func herdrLookTime(pane string) *float64 {
	herdrLookTimesMu.Lock()
	defer herdrLookTimesMu.Unlock()
	if at, ok := herdrLookTimes[pane]; ok {
		return &at
	}
	return nil
}

// piTyped is the quota match of a Pi lane's failure once its record's typed class is read: a throttle is never quota,
// a configuration refusal never a quota or a walk, an entitlement one even when Pi's text names no detector's limit;
// found as it is without a record or for an unclassified one.
func piTyped(lane, kind string, found *QuotaMatch) *QuotaMatch {
	if kind != "pi" {
		return found
	}
	data := laneFailure(lane, nil)
	if data == nil {
		return found
	}
	code := jsonvalue.Str(data.Value("code"))
	switch jsonvalue.Str(data.Value("class")) {
	case "throttle":
		return &QuotaMatch{Throttle, fmt.Sprintf("a rate limit (%s: a throttle, never quota)", orDefault(code, "429")),
			Structured}
	case "configuration":
		return nil
	case "entitlement":
		if found != nil && found.Class != Throttle {
			return found
		}
		return &QuotaMatch{Window, fmt.Sprintf("%s (%s)", piFailureLabel, code), Structured}
	}
	return found
}

// piSource is the failure record as the structured source of a Pi lane's quota failure: the reset its code's error
// states (resets_at), for an entitlement; a plan that does not include the model holds the route until cleared
// (Closed); without a record, an entitlement or a usable reset, Pi's message and its templates decide (Missing).
func piSource(source quotaSource, lane string, record *jsonvalue.Object, at float64) quotaSource {
	data := laneFailure(lane, record)
	if data == nil {
		source.Missing = "no failure record of this start of the lane's Pi (pi-loomatic-core)"
		return source
	}
	observed, _ := jsonvalue.Float(data.Value("at"))
	if observed <= 0 || observed > at+sourceSlackS {
		source.Missing = "its failure record has no time, or one after now (stale)"
		return source
	}
	source.Observed = observed
	code := jsonvalue.Str(data.Value("code"))
	if !jsonvalue.Eq(data.Value("class"), "entitlement") {
		source.Missing = "its failure record states no entitlement (" + jsonvalue.Str(data.Value("class")) + ")"
		return source
	}
	if code == piPlanCode {
		source.Closed = "the account's plan does not include this model (" + piPlanCode + "): this route alone"
		return source
	}
	reset, ok := jsonvalue.Float(data.Value("resets_at"))
	if !ok || reset <= at || reset-observed > QuotaMaxS {
		source.Missing = "its failure record states no usable reset"
		return source
	}
	source.Limits = []sourceLimit{{Window, reset, fmt.Sprintf("%s (%s)", piFailureLabel, code)}}
	return source
}

// readPiMinutes is Pi's "Try again in ~N min.": N minutes from at, plus one (Pi rounds to the nearest minute).
func readPiMinutes(fields []string, at float64) *float64 {
	var minutes int
	if _, err := fmt.Sscanf(fields[0], "%d", &minutes); err != nil || minutes < 0 {
		return nil
	}
	reset := at + float64(minutes+1)*60
	return &reset
}
