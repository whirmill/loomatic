package lane

// #532 through Herdr's laneguard plugin (the hook run as this test binary over a fake herdr): an advisor lane's
// checkpoints its coordinator was not told are a Herdr notification once per untold set.

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestAnAdvisorsUntoldCheckpointIsAHerdrNotificationOncePerUntoldSet(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardHook)")
	h := newGuardHook(t)
	meta := h.lanes + "/adv-a/.meta"
	os.MkdirAll(meta, 0o755)
	os.WriteFile(meta+"/lane.json", []byte(`{"pane_id": "w1:p5", "coordinator": "w1:p1", "role": "advisor", "role_class": "advise"}`), 0o644)
	os.WriteFile(h.agents+"/adv-a", []byte("idle"), 0o644)
	log := meta + "/checkpoints"
	kindCheckpoint(t, log, "w1:p5", Decision, `the owner: "ship it"`)
	shown := h.fire("w1:p5", "idle", "", "")
	if len(shown) != 1 || !strings.HasPrefix(shown[0], "herdr notification show Advisor lane adv-a has 1 checkpoint(s) "+
		"its coordinator was not told --body Coordinator pane w1:p1 was not told 1 decision(s) of advisor lane adv-a, "+
		"and no lane wait or watch of that pane follows it.") {
		t.Fatalf("untold: %q\n%s", shown, fileText(h.log))
	}
	if again := h.fire("w1:p5", "done", "", ""); len(again) != 0 {
		t.Fatalf("the same untold set again: %q", again)
	}
	// a wait of its coordinator armed: a checkpoint added while it follows the lane is no notice
	sleeper := exec.Command("sh", "-c", "sleep 60; :", "lane", "wait", "adv-a")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sleeper.Process.Kill(); sleeper.Wait() })
	writeJSONFile(t, meta+"/"+WaitPrefix+"w1:p1.pid", map[string]any{"pid": sleeper.Process.Pid, "lane": "adv-a"})
	kindCheckpoint(t, log, "w1:p5", "alert", "the build broke")
	if armed := h.fire("w1:p5", "idle", "", ""); len(armed) != 0 {
		t.Fatalf("a wait of its coordinator armed: %q", armed)
	}
	// that wait delivered both (its told cursor) and ended: nothing is left to tell
	writeJSONFile(t, meta+"/"+ToldPrefix+"w1:p1", map[string]any{"caller": "w1:p1", "log": 2})
	os.Remove(meta + "/" + WaitPrefix + "w1:p1.pid")
	if delivered := h.fire("w1:p5", "idle", "", ""); len(delivered) != 0 {
		t.Fatalf("delivered: %q", delivered)
	}
	kindCheckpoint(t, log, "w1:p5", Message, `the owner asked: "pause the plan"`)
	if shown := h.fire("w1:p5", "idle", "", ""); len(shown) != 1 ||
		!strings.Contains(shown[0], "Advisor lane adv-a has 1 checkpoint(s)") || !strings.Contains(shown[0], "1 message(s)") {
		t.Fatalf("a checkpoint added after the delivery: %q", shown)
	}
}
