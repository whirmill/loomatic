package lane

// tools/mux/tests/lane/test_lane_forwarding.py, part 3 (RemotePauseTests, second half): a worker lane, unreadable
// markers, resume's failures, the races with a pause or resume, and a role start under a pause.

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestAWorkerLaneCannotPauseOrResume(t *testing.T) {
	f := newForward(t)
	for _, op := range []string{"pause", "resume"} {
		if refused := f.lane([]string{"remote", op}, "LOOMATIC_LANE=worker-x"); refused.code != 1 || !strings.Contains(refused.stderr, "refused inside lane worker-x") {
			t.Error(op, refused)
		}
	}
	if exists(f.lanes + "/.remote-pause") {
		t.Error("a marker directory")
	}
}

func TestAnUnreadableMarkerIsAPause(t *testing.T) {
	f := newForward(t)
	os.MkdirAll(f.lanes+"/.remote-pause", 0o755)
	os.WriteFile(f.lanes+"/.remote-pause/pause.json", []byte("{not json"), 0o644)
	if refused := f.refusedStart("fix-x"); !strings.Contains(refused.stderr, "an unreadable pause marker") || len(f.sshArgvs()) != 0 {
		t.Error(refused)
	}
}

func TestPruneNeverRemovesTheMarker(t *testing.T) {
	f := newForward(t)
	f.pause([]string{"long cutover"}, false)
	marker := f.lanes + "/.remote-pause/pause.json"
	os.Chtimes(marker, time.Unix(0, 0), time.Unix(0, 0))
	t.Setenv("XDG_STATE_HOME", f.state)
	resetCtx()
	loadConfig()
	t.Cleanup(resetCtx)
	if _, err := Prune(0, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	if !exists(marker) {
		t.Fatal("prune removed the marker")
	}
	f.refusedStart("fix-x")
}

type brokenMarker struct {
	name    string
	make    func()
	problem string
}

func (f *forward) brokenMarkers() []brokenMarker {
	folder := f.lanes + "/.remote-pause"
	marker := folder + "/pause.json"
	text := func(body string) func() {
		return func() { os.MkdirAll(folder, 0o755); os.WriteFile(marker, []byte(body), 0o644) }
	}
	return []brokenMarker{
		{"unsearchable directory", func() { text(`{"time": "now", "reason": "hidden"}`)(); os.Chmod(folder, 0) }, "Permission denied"},
		{"directory is a file", func() { os.MkdirAll(f.lanes, 0o755); os.WriteFile(folder, []byte("not a directory"), 0o644) }, "Not a directory"},
		{"link loop", func() { os.MkdirAll(folder, 0o755); os.Symlink(marker, marker) }, "Too many levels of symbolic links"},
		{"dangling link", func() { os.MkdirAll(folder, 0o755); os.Symlink(folder+"/gone.json", marker) }, "a dangling link"},
		{"marker is a directory", func() { os.MkdirAll(marker+"/inside", 0o755) }, "Is a directory"},
		{"empty", text(""), "empty"}, {"not json", text("{not json"), "not JSON"},
		{"empty object", text("{}"), "not a pause marker: no time"}, {"a list", text("[]"), "not a pause marker: no time"},
	}
}

func (f *forward) clearMarker() {
	folder := f.lanes + "/.remote-pause"
	if info, err := os.Lstat(folder); err == nil {
		if info.Mode().IsDir() {
			os.Chmod(folder, 0o755)
			os.RemoveAll(folder)
		} else {
			os.Remove(folder)
		}
	}
}

func TestAMarkerThereThatCannotBeReadIsAPauseNamingTheProblem(t *testing.T) {
	osTest(t, "its process fixture (newForward) starts after its root check")
	if os.Geteuid() == 0 {
		t.Skip("root reads an unsearchable directory")
	}
	f := newForward(t)
	t.Cleanup(f.clearMarker)
	path := f.lanes + "/.remote-pause/pause.json"
	for _, broken := range f.brokenMarkers() {
		func() {
			broken.make()
			defer f.clearMarker()
			refused := f.refusedStart("fix-x")
			named := "an unreadable pause marker " + path + " (" + broken.problem + ")"
			if !strings.Contains(refused.stderr, named) || !strings.Contains(refused.stderr, "make it readable, or remove it with `lane remote resume`") || len(f.sshArgvs()) != 0 {
				t.Error(broken.name, refused)
			}
			if shown := f.lane([]string{"remote", "status"}); shown.code != 0 || !strings.Contains(shown.stdout, "remote starts paused by an unknown caller: "+named) {
				t.Error(broken.name, shown)
			}
			listed := map[string]any{}
			json.Unmarshal([]byte(f.lane([]string{"remote", "status", "--json"}).stdout), &listed)
			if listed["unreadable"] != broken.problem {
				t.Error(broken.name, listed)
			}
			if status := f.lane([]string{"status"}); !strings.Contains(status.stdout, "note: remote starts paused by an unknown caller: an unreadable pause marker") {
				t.Error(broken.name, status)
			}
		}()
	}
	for _, make := range []func(){func() {}, func() { os.MkdirAll(f.lanes+"/.remote-pause", 0o755) }} {
		make()
		if out := strings.TrimSpace(f.lane([]string{"remote", "status", "--json"}).stdout); out != "null" {
			t.Error(out)
		}
	}
	f.start("fix-x", nil)
}

func TestResumeOnAnUnusableStateDirectoryFailsAndNeverSaysNotPaused(t *testing.T) {
	f := newForward(t)
	os.RemoveAll(f.lanes)
	os.MkdirAll(f.state, 0o755)
	os.WriteFile(f.lanes, []byte("not a directory\n"), 0o644)
	resumed := f.lane([]string{"remote", "resume"})
	if resumed.code != 1 || strings.Contains(resumed.stderr, "panic") || strings.Contains(resumed.stdout, "were not paused") ||
		!strings.Contains(resumed.stderr, "cannot read the lane state directory "+f.lanes) {
		t.Error(resumed)
	}
}

func TestResumeLiftsAMarkerItCanRemoveAndNamesOneItCannot(t *testing.T) {
	osTest(t, "its process fixture (newForward) starts after its root check")
	if os.Geteuid() == 0 {
		t.Skip("root removes from a read-only directory")
	}
	f := newForward(t)
	t.Cleanup(f.clearMarker)
	path := f.lanes + "/.remote-pause/pause.json"
	cases := map[string]brokenMarker{}
	for _, broken := range f.brokenMarkers() {
		cases[broken.name] = broken
	}
	for _, name := range []string{"empty object", "not json", "link loop", "dangling link"} {
		func() {
			cases[name].make()
			defer f.clearMarker()
			resumed := f.lane([]string{"remote", "resume"})
			_, err := os.Lstat(path)
			if resumed.code != 0 || !strings.Contains(resumed.stdout, "resumed: remote starts paused by an unknown caller: an unreadable pause marker "+path+
				" ("+cases[name].problem+")") || err == nil {
				t.Error(name, resumed)
			}
		}()
	}
	directoryUnlink := syscall.EISDIR.Error()
	if runtime.GOOS == "darwin" {
		directoryUnlink = syscall.EPERM.Error()
	}
	for _, test := range [][2]string{{"directory is a file", "Not a directory"}, {"marker is a directory", directoryUnlink}} {
		func() {
			cases[test[0]].make()
			defer f.clearMarker()
			failed := f.lane([]string{"remote", "resume"})
			if failed.code != 1 || strings.Contains(failed.stderr, "panic") || !strings.Contains(failed.stderr, "cannot remove the pause marker "+path+": [Errno") ||
				!strings.Contains(strings.ToLower(failed.stderr), strings.ToLower(test[1])) || !strings.Contains(failed.stderr, "remove it by hand") {
				t.Error(test[0], failed)
			}
			f.refusedStart("fix-x")
		}()
	}
	f.pause([]string{"read-only"}, false)
	os.Chmod(f.lanes+"/.remote-pause", 0o555)
	failed := f.lane([]string{"remote", "resume"})
	if failed.code != 1 || !strings.Contains(failed.stderr, "cannot remove the pause marker "+path+": [Errno 13] Permission denied") ||
		!strings.Contains(f.refusedStart("fix-x").stderr, "by pane w9:p1 on mac: read-only") {
		t.Error(failed)
	}
}

// inProcess is this test's environment for this process (pausing.py in process).
// The whole environment is put back after the test (registered first, so it runs after every other cleanup): a
// cleared key t.Setenv set would otherwise be restored to its cleared state, unset for every later test.
func (f *forward) inProcess() {
	environ := f.env()
	saved := os.Environ()
	f.t.Cleanup(func() {
		os.Clearenv()
		for _, entry := range saved {
			key, value, _ := strings.Cut(entry, "=")
			os.Setenv(key, value)
		}
	})
	os.Clearenv()
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		f.t.Setenv(key, value)
	}
	resetCtx()
	Backend = "herdr"
	loadConfig()
	f.t.Cleanup(resetCtx)
}

// racing runs op here (RemoteMain) while `lane remote words` starts in another process right after op read the
// marker, given 2 s before op goes on: what op prints, and the other process.
func (f *forward) racing(op string, words ...string) (*spawned, string) {
	var other *spawned
	real := pausedNow
	pausedNow = func() *jsonvalue.Object {
		found := real()
		if other == nil {
			other = spawnProgram(f.t, f.laneBin, append([]string{"remote"}, words...), os.Environ())
			waitUntil(2*time.Second, func() bool { return !other.running() })
		}
		return found
	}
	defer func() { pausedNow = real }()
	var out bytes.Buffer
	kept := stdout
	stdout = &out
	code, err := RemoteMain([]string{op})
	stdout = kept
	if code != 0 || err != nil || other == nil {
		f.t.Fatal(code, err, other)
	}
	return other, out.String()
}

func TestAResumeNeverRemovesAPauseMadeWhileItRuns(t *testing.T) {
	f := newForward(t)
	f.pause([]string{"older"}, false)
	f.inProcess()
	other, resumed := f.racing("resume", "pause", "newer")
	out := other.wait(t, 30*time.Second)
	marker := f.lanes + "/.remote-pause/pause.json"
	if out.code != 0 || !strings.Contains(resumed, "by pane w9:p1 on mac: older (lifted)") || !strings.Contains(out.stdout, "paused: ") || !exists(marker) ||
		readMap(t, marker)["reason"] != "newer" || !strings.Contains(f.refusedStart("fix-x").stderr, "on mac: newer") {
		t.Error(out, resumed)
	}
}

func TestAResumeDuringAPauseWaitsForItAndLiftsThePauseItMade(t *testing.T) {
	f := newForward(t)
	f.pause([]string{"older"}, false)
	f.inProcess()
	other, paused := f.racing("pause", "resume")
	out := other.wait(t, 30*time.Second)
	if out.code != 0 || !strings.Contains(paused, "replaced: ") || !strings.Contains(out.stdout, "resumed: remote starts paused since") ||
		!strings.Contains(out.stdout, "by pane w9:p1 on mac: no reason given (lifted)") || exists(f.lanes+"/.remote-pause/pause.json") {
		t.Fatal(out, paused)
	}
	f.start("fix-x", nil)
}

func TestAMarkerRemovedOrWrittenWhileItIsReadIsNeverAnUnreadableOne(t *testing.T) {
	f := newForward(t)
	f.pause([]string{"short"}, false)
	f.inProcess()
	marker := f.lanes + "/.remote-pause/pause.json"
	saved := readPauseMarker
	t.Cleanup(func() { readPauseMarker = saved })
	readPauseMarker = func(path string) ([]byte, error) {
		if path == marker {
			os.Remove(marker) // a resume between the check and the read
		}
		return saved(path)
	}
	if found := Paused(); found != nil {
		t.Fatal(jsonvalue.Dump(found))
	}
	written := `{"reason": "just now", "time": "2026-12-16T21:00:00+01:00"}`
	readPauseMarker = func(path string) ([]byte, error) {
		if path == marker && !exists(marker) {
			os.WriteFile(marker, []byte(written), 0o644) // a pause right after a read found nothing
			return nil, &fs.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
		}
		return saved(path)
	}
	if found := Paused(); jsonvalue.Dump(found) != written {
		t.Error(jsonvalue.Dump(found))
	}
}

const (
	peerRoutes     = "[roles.review]\nclass = \"review\"\nkind = \"claude\"\nmodel = \"claude-other\"\n"
	fallbackRoutes = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-a\"\n\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openai-codex/gpt-x\"\n\n"
)

func (f *forward) roleTable(here string) {
	for _, root := range [][2]string{{f.base + "/config", here}, {f.base + "/peer-config", peerRoutes}} {
		os.MkdirAll(root[0]+"/loomux", 0o755)
		os.WriteFile(root[0]+"/loomux/routing.toml", []byte(root[1]), 0o644)
	}
}

func (f *forward) roleStart(extra ...string) laneRun {
	return f.lane([]string{"start", "fix-x", "--role", "review", "--author", "other", "--cwd", f.worktree, "--machine", "box2"},
		append([]string{"FAKE_PEER_CONFIG=" + f.base + "/peer-config", "FAKE_PEER_LOGGED_OUT=1"}, extra...)...)
}

func TestARoleStartRefusedByAPauseNeverTakesItsFallback(t *testing.T) {
	f := newForward(t)
	f.roleTable(fallbackRoutes)
	for _, test := range []struct {
		peer bool
		ssh  int
	}{{false, 0}, {true, 1}} {
		f.pause([]string{"cutover"}, test.peer)
		refused := f.roleStart()
		words := "remote starts paused since"
		if test.peer {
			words = "this machine has remote starts paused"
		}
		if refused.code != 1 || !strings.Contains(refused.stderr, words) || strings.Contains(refused.stdout+refused.stderr, "FALLBACK") || len(f.sshArgvs()) != test.ssh ||
			exists(f.base+"/pi.log") || exists(f.lanes+"/fix-x/.meta/forward.json") || exists(f.peer+"/fix-x/.meta/lane.json") {
			t.Fatal(test, refused)
		}
		var extra []string
		if test.peer {
			extra = []string{"XDG_STATE_HOME=" + filepath.Dir(f.peer)}
		}
		if resumed := f.lane([]string{"remote", "resume"}, extra...); resumed.code != 0 {
			t.Fatal(resumed)
		}
	}
	if started := f.roleStart(); started.code != 0 || !strings.Contains(started.stdout, "FALLBACK: role review") {
		t.Error(started)
	}
}

func TestAPauseHereSinceThePrimarysAttemptStopsTheFallbackBeforeSSH(t *testing.T) {
	f := newForward(t)
	f.roleTable(fallbackRoutes)
	marker := f.lanes + "/.remote-pause/pause.json"
	writeScript(t, f.bin+"/claude", "#!/bin/sh\nif [ -n \"$FAKE_ON_PEER\" ]; then\n  mkdir -p '"+filepath.Dir(marker)+"'\n"+
		"  printf '%s' '{\"reason\": \"mid-start\", \"machine\": \"mac\", \"time\": \"2026-12-16T21:00:00+01:00\"}' > '"+marker+"'\n"+
		"  echo '{\"loggedIn\": false}'; exit 1\nfi\necho '{\"loggedIn\": true}'\n")
	refused := f.roleStart()
	if refused.code != 1 || !strings.Contains(refused.stderr, "login check failed") || !strings.Contains(refused.stderr, "on mac: mid-start") ||
		!strings.Contains(refused.stderr, "The fallback route was not forwarded") || len(f.sshArgvs()) != 1 || exists(f.base+"/pi.log") ||
		exists(f.lanes+"/fix-x/.meta/forward.json") || exists(f.peer+"/fix-x/.meta/lane.json") {
		t.Error(refused)
	}
}
