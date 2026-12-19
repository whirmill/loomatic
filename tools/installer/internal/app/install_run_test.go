package app

// test_install_run.py: one install per home (the install lock), a stop by SIGTERM or SIGHUP after its cleanups, an
// absent home created only by a real sync, and the directory sync's staging.

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// childVariable makes the test binary a child install (runChild) instead of the suites.
const childVariable = "LOOMATIC_APP_TEST_CHILD"

var singleManifest = func() *py.Object {
	return py.NewObject("components", py.NewObject("single", py.NewObject("kind", "sync", "sync_roots",
		[]any{py.NewObject("source", "source", "target", "~/.managed", "type", "file")})))
}

func singleApp(t *testing.T, repo, home string, dryRun bool) *testApp {
	var out bytes.Buffer
	a, err := New(repo, home, singleManifest(), dryRun, Deps{Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatal(err)
	}
	return &testApp{a, &out, &out}
}

// runChild is the signal test's child: it pauses inside the second component's directory sync, with the staging
// directory in the home, until the parent's signal arrives; a stop exits 128 + the signal.
func runChild(kind string, args []string) int {
	if kind == "fakerex" {
		return fakeRexMain(args)
	}
	if kind == "lockwait" {
		return lockWaitChild(args)
	}
	repo, home, marker := args[0], args[1], args[2]
	manifestData := py.NewObject("components", py.NewObject(
		"first", py.NewObject("kind", "sync", "sync_roots", []any{py.NewObject("source", "first", "target", "~/.first",
			"type", "file")}),
		"second", py.NewObject("kind", "sync", "sync_roots", []any{py.NewObject("source", "second", "target", "~/.second",
			"type", "directory", "delete", true)})))
	a, err := New(repo, home, manifestData, false, Deps{Stdout: os.Stdout, Stderr: os.Stderr})
	if err != nil {
		return 3
	}
	directoryCopy = func(a *App, _, _ string) error {
		_ = os.WriteFile(marker, []byte("paused"), 0o644)
		select {
		case <-a.ctx.Done():
		case <-time.After(60 * time.Second):
		}
		return nil
	}
	err = a.ApplyInstall([]string{"first", "second"}, true)
	var stopped *Terminated
	if errors.As(err, &stopped) {
		return stopped.ExitCode()
	}
	if err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		return 1
	}
	return 0
}

func homeState(t *testing.T, root string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		relative, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			out[relative] = "<dir>"
		} else {
			out[relative] = string(readFile(t, path))
		}
		return nil
	})
	return out
}

func TestManagedStagingNeverFollowsExternalSymlinks(t *testing.T) {
	for _, failure := range []bool{false, true} {
		root := tempHome(t)
		source, target, external := filepath.Join(root, "source"), filepath.Join(root, "target"), filepath.Join(root, "external")
		for _, name := range []string{"a", "nested/file", "z"} {
			writeFile(t, filepath.Join(source, name), []byte("new"), 0o644)
		}
		writeFile(t, filepath.Join(external, "file"), []byte("keep"), 0o644)
		writeFile(t, filepath.Join(external, "a"), []byte("keep"), 0o644)
		os.Mkdir(target, 0o777)
		for link, to := range map[string]string{"a": filepath.Join(external, "a"), "nested": external,
			"z": filepath.Join(root, "missing"), "local": external} {
			if err := os.Symlink(to, filepath.Join(target, link)); err != nil {
				t.Fatal(err)
			}
		}
		copies := 0
		err := bsync.ApplyPlan(bsync.PlanDirectorySync(source, target, true, []string{"local/***"}),
			func(from, to string) error {
				copies++
				if failure && copies == 2 {
					return errors.New("injected")
				}
				return bsync.Copy2(from, to)
			})
		if err != nil && !failure {
			t.Fatal("unexpected copy failure")
		}
		if string(readFile(t, filepath.Join(external, "file"))) != "keep" || string(readFile(t, filepath.Join(external, "a"))) != "keep" {
			t.Fatal("wrote through external symlink")
		}
		if !isLink(filepath.Join(target, "local")) {
			t.Fatal("excluded link lost")
		}
		if failure {
			if !isLink(filepath.Join(target, "a")) || !isLink(filepath.Join(target, "nested")) {
				t.Fatal("failed copy changed live links")
			}
		} else if string(readFile(t, filepath.Join(target, "a"))) != "new" ||
			string(readFile(t, filepath.Join(target, "nested/file"))) != "new" || isLink(filepath.Join(target, "z")) {
			t.Fatal("managed links not materialized")
		}
	}
}

func TestFailedCopyRollsBackLiveDirectory(t *testing.T) {
	root := tempHome(t)
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	writeFile(t, filepath.Join(source, "first"), []byte("first"), 0o644)
	writeFile(t, filepath.Join(source, "second"), []byte("second"), 0o644)
	writeFile(t, filepath.Join(target, "first"), []byte("old"), 0o644)
	writeFile(t, filepath.Join(target, "local"), []byte("local"), 0o644)
	copied := 0
	err := bsync.ApplyPlan(bsync.PlanDirectorySync(source, target, true, nil), func(from, to string) error {
		copied++
		if copied == 2 {
			return errors.New("injected copy failure")
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		return os.WriteFile(to, data, 0o644)
	})
	if err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("got %v", err)
	}
	if string(readFile(t, filepath.Join(target, "first"))) != "old" {
		t.Fatal("live tree changed after failed sync")
	}
	if string(readFile(t, filepath.Join(target, "local"))) != "local" {
		t.Fatal("live tree cleanup ran before commit")
	}
	if leaked, _ := filepath.Glob(filepath.Join(root, ".target.bootstrap-*")); len(leaked) > 0 {
		t.Fatalf("rollback/staging evidence leaked after rollback: %v", leaked)
	}
}

func TestInstallWithAbsentHomeCreatesItOnlyForRealSync(t *testing.T) {
	root := tempHome(t)
	repo, home := filepath.Join(root, "repo"), filepath.Join(root, "new-home")
	writeFile(t, filepath.Join(repo, "source"), []byte("managed"), 0o644)
	if err := singleApp(t, repo, home, true).ApplyInstall([]string{"single"}, true); err != nil {
		t.Fatal(err)
	}
	if fileExists(home) {
		t.Fatal("dry-run created an absent home")
	}
	if err := singleApp(t, repo, home, false).ApplyInstall([]string{"single"}, true); err != nil {
		t.Fatal(err)
	}
	if string(readFile(t, filepath.Join(home, ".managed"))) != "managed" {
		t.Fatal("install into absent home failed")
	}
}

func TestSecondInstallWaitsForTheLockThenFails(t *testing.T) {
	root := tempHome(t)
	repo, home := filepath.Join(root, "repo"), filepath.Join(root, "home")
	writeFile(t, filepath.Join(repo, "source"), []byte("managed"), 0o644)
	os.Mkdir(home, 0o777)
	t.Setenv(paths.KnobName(LockTimeoutKnob), "0.5")
	lock, err := AcquireInstallLock(home, func(string) {}, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(home, InstallLock)); err != nil || !info.Mode().IsRegular() {
		t.Fatal("the held lock has no file under ~/.local/state/loomatic")
	}
	started := time.Now()
	blocked := singleApp(t, repo, home, false)
	err = blocked.ApplyInstall([]string{"single"}, true)
	if !asError(err, new(*bootstrapError)) || !strings.Contains(err.Error(), "Another bootstrap install is running") ||
		!strings.Contains(err.Error(), "0.5s") {
		t.Fatalf("got %v", err)
	}
	if time.Since(started) < 500*time.Millisecond {
		t.Fatal("the second install did not wait for the lock")
	}
	if !strings.Contains(blocked.out.String(), "waiting up to 0.5s") {
		t.Fatal("the second install did not say it waits")
	}
	if fileExists(filepath.Join(home, ".managed")) {
		t.Fatal("the blocked install wrote into the home")
	}
	started = time.Now()
	preview := singleApp(t, repo, home, true)
	if err := preview.ApplyInstall([]string{"single"}, true); err != nil {
		t.Fatal(err)
	}
	if time.Since(started) >= 500*time.Millisecond || strings.Contains(preview.out.String(), "waiting") {
		t.Fatal("a dry run waited for the lock")
	}
	lock.Release()
	if entries, _ := os.ReadDir(home); len(entries) > 0 {
		t.Fatalf("the released lock left its file or directories in the home: %v", entries)
	}
}

func TestWaitingInstallRunsOnceTheLockIsReleased(t *testing.T) {
	root := tempHome(t)
	repo, home := filepath.Join(root, "repo"), filepath.Join(root, "home")
	writeFile(t, filepath.Join(repo, "source"), []byte("managed"), 0o644)
	lock, err := AcquireInstallLock(home, func(string) {}, 10)
	if err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(300*time.Millisecond, lock.Release)
	defer timer.Stop()
	t.Setenv(paths.KnobName(LockTimeoutKnob), "10")
	a := singleApp(t, repo, home, false)
	if err := a.ApplyInstall([]string{"single"}, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.out.String(), "waiting up to 10s") {
		t.Fatal("the second install did not wait")
	}
	if string(readFile(t, filepath.Join(home, ".managed"))) != "managed" {
		t.Fatal("the waiting install did not run")
	}
	if fileExists(filepath.Join(home, InstallLock)) {
		t.Fatal("the lock file outlived the install")
	}
}

func TestAFailureBeforeAnyConfigurationWriteLogsNoRecoveryLine(t *testing.T) {
	root := tempHome(t)
	repo, home := filepath.Join(root, "repo"), filepath.Join(root, "home")
	writeFile(t, filepath.Join(repo, "source"), []byte("managed"), 0o644)
	os.Mkdir(home, 0o777)
	a := singleApp(t, repo, home, false)
	a.stubs = &Stubs{Doctor: func(*App, []string, bool) *py.Object { return py.NewObject("issues", []any{"injected refusal"}) }}
	if err := a.ApplyInstall([]string{"single"}, true); !asError(err, new(*bootstrapError)) ||
		!strings.Contains(err.Error(), "injected refusal") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(a.out.String(), "not rolled back") {
		t.Fatalf("a recovery line for a run that wrote nothing: %q", a.out.String())
	}
	if fileExists(filepath.Join(home, ".managed")) {
		t.Fatal("the refused run wrote the configuration")
	}
}

func TestTerminatingSignalStopsTheInstallAndCleansUp(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		name := signalName(signal)
		root := tempHome(t)
		repo, home, marker := filepath.Join(root, "repo"), filepath.Join(root, "home"), filepath.Join(root, "paused")
		writeFile(t, filepath.Join(repo, "first"), []byte("new"), 0o644)
		writeFile(t, filepath.Join(repo, "second/a"), []byte("new"), 0o644)
		writeFile(t, filepath.Join(home, ".first"), []byte("old"), 0o644)
		writeFile(t, filepath.Join(home, ".second/a"), []byte("old"), 0o644)
		writeFile(t, filepath.Join(home, ".second/local"), []byte("local"), 0o644)
		before := homeState(t, filepath.Join(home, ".second"))
		child := exec.Command(self, repo, home, marker)
		child.Env = append(os.Environ(), childVariable+"=signal")
		var stdout, stderr bytes.Buffer
		child.Stdout, child.Stderr = &stdout, &stderr
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- child.Wait() }()
		deadline := time.Now().Add(30 * time.Second)
		for !fileExists(marker) {
			select {
			case <-exited:
				t.Fatalf("child exited before the pause: %s", stderr.String())
			default:
			}
			if time.Now().After(deadline) {
				child.Process.Kill()
				t.Fatal("child never reached the directory sync")
			}
			time.Sleep(50 * time.Millisecond)
		}
		if string(readFile(t, filepath.Join(home, ".first"))) != "new" {
			t.Fatal("the first component was not synced yet")
		}
		if staging, _ := filepath.Glob(filepath.Join(home, "..second.bootstrap-*")); len(staging) == 0 {
			t.Fatal("no staging directory mid-sync")
		}
		if !fileExists(filepath.Join(home, InstallLock)) {
			t.Fatal("the install did not hold the lock")
		}
		child.Process.Signal(signal)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			child.Process.Kill()
			t.Fatalf("%s: the child did not stop", name)
		}
		if code := child.ProcessState.ExitCode(); code != 128+int(signal) {
			t.Fatalf("%s: exit %d, stderr %q", name, code, stderr.String())
		}
		if got := homeState(t, filepath.Join(home, ".second")); !reflect.DeepEqual(got, before) {
			t.Fatalf("%s: the interrupted directory changed: %v", name, got)
		}
		if staging, _ := filepath.Glob(filepath.Join(home, "..second.bootstrap-*")); len(staging) > 0 {
			t.Fatalf("%s: the staging directory was left behind", name)
		}
		if fileExists(filepath.Join(home, InstallLock)) {
			t.Fatalf("%s: the install lock was left behind", name)
		}
		if string(readFile(t, filepath.Join(home, ".first"))) != "new" {
			t.Fatalf("%s: the synced component changed", name)
		}
		backups, _ := os.ReadDir(filepath.Join(home, paths.State, paths.Backups))
		if len(backups) != 1 {
			t.Fatalf("%s: backup directories %v", name, backups)
		}
		backup := filepath.Join(home, paths.State, paths.Backups, backups[0].Name())
		recovery := "[bootstrap] The install did not finish: the files it already synced were not rolled back; the " +
			"replaced files are backed up in " + backup + "; fix the error and rerun installer/sync install\n"
		if !strings.Contains(stdout.String(), "[bootstrap] Install stopped by "+name+"\n"+recovery) {
			t.Fatalf("%s: no recovery line in %q", name, stdout.String())
		}
	}
}
