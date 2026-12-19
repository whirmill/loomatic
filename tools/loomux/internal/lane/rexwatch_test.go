package lane

// tools/mux/tests/lane/test_lane_rex_stream.py, part 3 (FewerCallsWatchRexTest): a watch's reads, rex calls and
// streams on a fake clock.

import (
	"math"
	"os"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

func TestAnIdleWatchOfThreeWorkingLanesReadsItsFilesOnlyAtItsBackstops(t *testing.T) {
	w := newRexWatch(t)
	w.script = &scriptStream{clock: w.clock}
	marks := map[string]map[string]int{}
	for second := 1; second < 30; second++ {
		for _, lane := range watchedLanes {
			w.script.at(w.second(float64(second)), w.report(lane, "working"))
		}
	}
	w.script.at(w.second(1.5), nothing(func() { marks["first"] = w.snapshot() }))
	w.script.at(w.second(29.5), nothing(func() { marks["last"] = w.snapshot() }))
	w.countReads()
	_, message, code := w.watch(watchedLanes, 0.5)
	if !strings.Contains(message, "no event from") || code != 0 || len(w.opened) != 1 {
		t.Fatal(message, code, len(w.opened))
	}
	first, last := marks["first"], marks["last"]
	during := map[string]int{}
	for _, seen := range []map[string]int{first, last} {
		for kind := range seen {
			during[kind] = last[kind] - first[kind]
		}
	}
	backstops := int(math.Ceil(28 / CheckpointBackstopS))
	total := 0
	for _, count := range w.reads {
		total += count
	}
	if during[".json"] != 0 || during["assignment.json"] != 0 || during[".lane"] != 0 || during["result"] > len(watchedLanes)*backstops || during[".checkpoints"] > len(watchedLanes)*backstops ||
		total > 80 || w.statusCalls() != 2*len(watchedLanes) {
		t.Error(during, w.reads, w.statusCalls())
	}
	t.Logf("[rex-calls] idle 3-lane watch, 30 s: file reads %v, during the working stretch %v; rex calls %d", w.reads, during, len(w.calls))
}

func TestAResultWrittenWhileWorkingIsJudgedAtTheNextSightingNotTheBackstop(t *testing.T) {
	w := newRexWatch(t)
	w.script = &scriptStream{clock: w.clock}
	for second := 1; second < 30; second++ {
		w.script.at(w.second(float64(second)), w.report("lane-b", "working"))
	}
	w.script.at(w.second(3.5), nothing(func() { os.WriteFile(w.resultOf("lane-b"), []byte("Done.\nRESULT: done\n"), 0o644) }))
	w.countReads()
	_, message, _ := w.watch(watchedLanes, 0.5)
	if !strings.Contains(message, "ends with 'RESULT: done'") || w.elapsed() >= 4+0.01 || w.reads["result"] > 8 {
		t.Error(message, w.elapsed(), w.reads)
	}
}

func TestAWatchAcrossThreeSendsKeepsOneStream(t *testing.T) {
	w := newRexWatch(t)
	w.script = &scriptStream{clock: w.clock}
	for index, second := range []float64{5, 10, 15} {
		number := float64(index + 2)
		w.script.at(w.second(second), func() (*provider.Event, error) {
			w.send("lane-a", number)
			return w.report("lane-a", "working")()
		})
	}
	watch, message, _ := w.watch(watchedLanes, 0.5)
	if !strings.Contains(message, "no event from") || len(w.opened) != 1 || !w.opened[0].closed || watch.trackers["lane-a"].Since != 4.0 ||
		w.statusCalls() != 4*len(watchedLanes)+len(watchedLanes) {
		t.Error(message, len(w.opened), watch.trackers["lane-a"].Since, w.statusCalls())
	}
}
