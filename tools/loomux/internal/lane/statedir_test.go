package lane

// tools/mux/tests/lane/test_lane_state_dir_and_wakes.py: the $XDG_STATE_HOME/lane/ state directory (writer and
// readers), the wake paths and the repository guard. The retired names are spelled in parts (legacyLane and the
// rest, onlyengine2_test.go) so that the guard finds none here.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/gitff"
	"github.com/whirmill/loomatic/tools/loomux/internal/job"
	"github.com/whirmill/loomatic/tools/loomux/internal/lanesession"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestStateDirWritesAllArtifactsUnderLaneOnly(t *testing.T) {
	l := newLifecycle(t)
	stateHome := l.base + "/xdg"
	lanes, old := stateHome+"/lane", stateHome+"/"+legacyLane
	meta := lanes + "/demo/.meta"
	started := l.start("demo", l.cwdArgs("codex"))
	if started.code != 0 || !isFile(meta+"/lane.json") || !isFile(meta+"/log") ||
		!isFile(lanes+"/events.jsonl") || exists(lanes+"/demo.events") {
		t.Fatal(started)
	}
	record := l.record("demo")
	if done := l.lane([]string{"checkpoint", "ready for check"}, "LOOMATIC_LANE=demo", "CLAUDE_CODE_SESSION_ID=lane-session", "HERDR_PANE_ID="+record["pane_id"].(string)); done.code != 0 ||
		!isFile(meta+"/checkpoints") {
		t.Fatal(done)
	}
	input, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "sess-123", "cwd": l.cwd})
	hookEnv := shared.Env{"HOME": l.base + "/home", "XDG_STATE_HOME": stateHome, "LOOMATIC_LANE": "demo",
		"LOOMATIC_LANE_GENERATION": record["generation"].(string)}
	if code := lanesession.Main([]string{"codex"}, lanesession.Deps{Stdin: bytes.NewReader(input), Stdout: &bytes.Buffer{}, Env: hookEnv}); code != 0 ||
		!isFile(meta+"/session") {
		t.Fatal("the session hook", code)
	}
	brief := l.base + "/brief.md"
	os.WriteFile(brief, []byte("# Brief\n"), 0o644)
	if put := l.lane([]string{"put", "demo", brief}); put.code != 0 || !isFile(lanes+"/demo/brief.md") {
		t.Fatal(put)
	}
	forwarded, trailer := runForwarded(t, l.laneBin, cleanEnv(t, l.base+"/home", []string{l.bin}, "XDG_STATE_HOME="+stateHome,
		"FAKE_STATE="+l.state, "FAKE_LOG="+l.calls), map[string]any{"argv": []string{"status"}, "backend": "herdr",
		"caller": map[string]any{"machine": "mac", "pane": "w9:p1"}})
	if listing, _ := os.ReadDir(lanes + "/.forwarded"); forwarded.code != 0 || trailer["code"] != 0.0 ||
		strings.Contains(forwarded.stdout+forwarded.stderr, "own pane:") || !isDir(lanes+"/.forwarded") || len(listing) != 0 {
		t.Fatal(forwarded)
	}
	if closed := l.lane([]string{"close", "demo"}); closed.code != 0 {
		t.Fatal(closed)
	}
	archived, _ := filepath.Glob(lanes + "/.archive/demo-*")
	if len(archived) != 1 || exists(meta) || !strings.Contains(fileText(archived[0]+"/.meta/log"), "closed pane") {
		t.Fatal(archived)
	}
	listing, _ := os.ReadDir(lanes)
	for _, item := range listing {
		switch filepath.Ext(item.Name()) {
		case ".lane", ".log", ".session", ".checkpoints", ".forward":
			t.Errorf("a flat file of the previous layout: %s", item.Name())
		}
	}
	if exists(old) {
		t.Error("the legacy state directory was made")
	}
}

// writeDemoRecord is lane demo's start record in its lane directory under folder, or (flat) where the previous
// layout kept it (<folder>/demo.lane).
func writeDemoRecord(t *testing.T, lanes string, data map[string]any, flat bool) {
	path := lanes + "/demo/.meta/lane.json"
	if flat {
		path = lanes + "/demo.lane"
	}
	os.MkdirAll(filepath.Dir(path), 0o755)
	writeJSONFile(t, path, data)
}

const fakeFFHerdr = "#!/bin/sh\n[ \"$*\" = \"pane list\" ] || exit 2\necho '{\"result\": {\"panes\": [{\"pane_id\": \"w1:p9\", \"label\": \"demo\"}]}}'\n"

func readerGitFF(t *testing.T, folder string, flat bool) bool {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	state := root + "/state"
	os.MkdirAll(state+"/"+folder, 0o755)
	os.MkdirAll(root+"/bin", 0o755)
	writeScript(t, root+"/bin/herdr", fakeFFHerdr)
	for _, entry := range []string{"HOME=" + root + "/home", "XDG_STATE_HOME=" + state, "PATH=" + gokit.SystemPath(root+"/bin"),
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid"} {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	for _, key := range []string{"HERDR_PANE_ID", "REX_BLOCK", "LOOMUX_BACKEND", "HERDR_ENV"} {
		unsetenv(t, key)
	}
	origin, upstream, clone := root+"/origin.git", root+"/upstream", root+"/clone"
	gitIn(t, "init", "-q", "--bare", "-b", "main", origin)
	gitIn(t, "clone", "-q", origin, upstream)
	os.WriteFile(upstream+"/a.txt", []byte("v1\n"), 0o644)
	for _, args := range [][]string{{"add", "a.txt"}, {"commit", "-qm", "v1"}, {"push", "-q", "origin", "main"}} {
		gitIn(t, append([]string{"-C", upstream}, args...)...)
	}
	gitIn(t, "clone", "-q", origin, clone)
	os.WriteFile(upstream+"/a.txt", []byte("v2\n"), 0o644)
	for _, args := range [][]string{{"add", "a.txt"}, {"commit", "-qm", "v2"}, {"push", "-q", "origin", "main"}} {
		gitIn(t, append([]string{"-C", upstream}, args...)...)
	}
	writeDemoRecord(t, state+"/"+folder, map[string]any{"pane_id": "w1:p9", "cwd": clone}, flat)
	var out bytes.Buffer
	if code := gitff.Main([]string{clone}, gitff.Deps{Stdout: &out, Stderr: &out}); code != 0 {
		t.Fatal(code, out.String())
	}
	return strings.Contains(out.String(), "lane demo")
}

func readerLaneguard(t *testing.T, folder string, flat bool) bool {
	h := newGuardHook(t)
	os.RemoveAll(h.lanes + "/fix-auth")
	writeDemoRecord(t, h.base+"/state/"+folder, map[string]any{"pane_id": "w1:p4", "kind": "codex"}, flat)
	for _, line := range h.fire("w1:p4", "blocked", "", "herdr") {
		if strings.Contains(line, "Lane demo is blocked") {
			return true
		}
	}
	return false
}

func readerJobLaneLive(t *testing.T, folder string, flat bool) bool {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	writeDemoRecord(t, state+"/"+folder, map[string]any{"pane_id": "block:9"}, flat)
	return job.LaneLive("demo")
}

func readerNotify(t *testing.T, folder string, flat bool) bool {
	state := t.TempDir()
	writeDemoRecord(t, state+"/"+folder, map[string]any{"pane_id": "block:99"}, flat)
	_, inLane := shared.LaneCaller(shared.Env{"HOME": t.TempDir(), "XDG_STATE_HOME": state, "REX_BLOCK": "block:99"})
	return inLane
}

func readerRexRunner(t *testing.T, folder string, flat bool) bool {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	resetCtx()
	t.Cleanup(resetCtx)
	writeDemoRecord(t, state+"/"+folder, map[string]any{"generation": "gen1", "pane_id": "block:9"}, flat)
	return ownRecord("demo", "gen1", "block:9")
}

func TestStateDirReaderSeesLaneAndIgnoresHerdrLane(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (readerGitFF)")
	for _, reader := range []struct {
		name  string
		probe func(*testing.T, string, bool) bool
	}{{"git_ff_default", readerGitFF}, {"laneguard", readerLaneguard}, {"mux_job_lane_live", readerJobLaneLive},
		{"mux_notify", readerNotify}, {"rex_lane_runner", readerRexRunner}} {
		t.Run(reader.name, func(t *testing.T) {
			var seen [3]bool
			t.Run("lane", func(t *testing.T) { seen[0] = reader.probe(t, "lane", false) })
			t.Run("legacy", func(t *testing.T) { seen[1] = reader.probe(t, legacyLane, false) })
			t.Run("flat", func(t *testing.T) { seen[2] = reader.probe(t, "lane", true) })
			if seen != [3]bool{true, false, false} {
				t.Errorf("seen (lane, legacy, flat) = %v", seen)
			}
		})
	}
}
