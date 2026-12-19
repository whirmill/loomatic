package hconfig

// test_hook_file_step.py (HookFileStepTests): the one JSON hook-file step (HookFileWrite, WithHooks). Its
// HarnessFilesTests, which read the fixture repository, are in harness_files_test.go.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const secret = "opaque-fixture-value"

func commandGroup(command string) *py.Object {
	return py.NewObject("hooks", []any{py.NewObject("type", "command", "command", command, "timeout", int64(10))})
}

type stepFixture struct {
	home, script, current string
	managed               *py.Object
}

func newStep(t *testing.T) stepFixture {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, ".local/lib/mux/lane_session.py")
	current := "python3 -I '" + script + "' codex --now"
	return stepFixture{home, script, current, py.NewObject("SessionStart", commandGroup(current))}
}

func (f stepFixture) write(t *testing.T, value any) string {
	path := filepath.Join(f.home, harness.Codex.Hooks)
	if err := os.WriteFile(path, []byte(py.MustDumps(value, py.DumpOptions{Indent: 4})+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFormerFormsGoTheUsersStayAndTheCurrentIsMerged(t *testing.T) {
	f := newStep(t)
	former := "python3 '" + f.script + "' codex"
	path := f.write(t, py.NewObject("top", int64(1), "hooks", py.NewObject(
		"SessionStart", []any{commandGroup("echo mine"), commandGroup(former)},
		"Stop", []any{commandGroup("echo stop")})))
	write, err := HookFileWrite(f.home, harness.Codex.Hooks, f.managed, "Codex", []string{f.script})
	if err != nil {
		t.Fatal(err)
	}
	if write.Path != path || write.Mode != 0o600 {
		t.Errorf("write %s %o", write.Path, write.Mode)
	}
	want := py.NewObject("top", int64(1), "hooks", py.NewObject(
		"SessionStart", []any{commandGroup("echo mine"), commandGroup(f.current)},
		"Stop", []any{commandGroup("echo stop")}))
	if got, _ := py.Loads(string(write.Content)); !py.Equal(got, want) {
		t.Errorf("got %s", write.Content)
	}
	// Without scripts nothing is dropped: the former form stays beside the current one.
	kept, err := HookFileWrite(f.home, harness.Codex.Hooks, f.managed, "Codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := py.Loads(string(kept.Content))
	if !py.Equal(py.Get(py.Get(got, "hooks"), "SessionStart"),
		[]any{commandGroup("echo mine"), commandGroup(former), commandGroup(f.current)}) {
		t.Errorf("got %s", kept.Content)
	}
}

func TestAnUnchangedFileKeepsItsBytes(t *testing.T) {
	f := newStep(t)
	path := f.write(t, py.NewObject("hooks", py.NewObject("SessionStart", []any{commandGroup(f.current)})))
	write, err := HookFileWrite(f.home, harness.Codex.Hooks, f.managed, "Codex", []string{f.script})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(write.Content) != string(data) {
		t.Errorf("got %q, want the file's bytes %q", write.Content, data)
	}
}

func TestErrorsNameTheFileNeverItsContents(t *testing.T) {
	f := newStep(t)
	for _, test := range []struct{ kind, relative, words string }{
		{"Codex", harness.Codex.Hooks, "Invalid Codex hooks.json JSON"},
		{"Claude", harness.Claude.Hooks, "Invalid Claude settings JSON"},
	} {
		path := filepath.Join(f.home, test.relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"env": "`+secret+`"`), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := HookFileWrite(f.home, test.relative, f.managed, test.kind, nil)
		if err == nil || !strings.Contains(err.Error(), test.words) || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v", test.kind, err)
		}
		if err := os.WriteFile(path, []byte(`["`+secret+`"]`), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err = HookFileWrite(f.home, test.relative, f.managed, test.kind, nil)
		if err == nil || !regexp.MustCompile(`must be an? (JSON )?object`).MatchString(err.Error()) ||
			strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v", test.kind, err)
		}
	}
}
