package lane

// #500: `lane checkpoint` reads whether a wait is armed on the lane before it writes the row, since the row wakes the
// armed wait or watch, which may end and release its marker before the command looks: a checkpoint it delivered is
// told as heard. With nothing armed it still says so (S4 of #470's acceptance script).

import (
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestACheckpointTheArmedWatchDeliveredIsToldAsHeard(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		log := e.statePath("adv-a", ".checkpoints")
		// the armed watch's marker, its process alive until the row is written: it wakes on the row and ends
		saved := psCommand
		t.Cleanup(func() { psCommand = saved })
		psCommand = func(pid int64) (string, bool) {
			if pid == 9004242 && !exists(log) {
				return "lane watch --mine --foreground --timeout-min 60", true
			}
			return "", false
		}
		writeJSONFile(t, e.statePath("adv-a", ".watch"), jsonvalue.NewObject("pid", 9004242, "lane", "adv-a"))
		back := inLanePane(t, e, "adv-a", pane)
		code, out, errs := e.run("checkpoint", "the owner: \"merge it\". It ends the wave.", "--kind", "decision")
		back()
		if code != 0 || !strings.Contains(out, "; a wait is armed on the lane: it wakes its coordinator now. Keep working.") ||
			strings.Contains(out, "no wait is armed") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		// its watch gone (S4), the next one says no wait is armed
		back = inLanePane(t, e, "adv-a", pane)
		code, out, errs = e.run("checkpoint", "the owner: \"and tag it\". It adds a tag.", "--kind", "decision")
		back()
		if code != 0 || !strings.Contains(out, "; no wait is armed on the lane, so nothing wakes its coordinator now") {
			t.Fatalf("unarmed: %d %s %s", code, out, errs)
		}
	})
}
