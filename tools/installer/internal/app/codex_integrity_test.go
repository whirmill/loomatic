package app

// test_codex_integrity_regressions.py: ownership-safe cleanup of managed Codex skills; a malformed receipt must never
// widen what cleanup may delete.

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func names(set map[string]bool) []string {
	out := []string{}
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func TestManagedReceipts(t *testing.T) {
	// The reader.
	if len(ManagedReceiptNames(nil)) != 0 {
		t.Fatal("null top level must read as no receipt")
	}
	for _, payload := range []any{nil, []any{}, "managed_skill_dirs", int64(1), true, []any{"managed_skill_dirs"},
		py.NewObject(), py.NewObject("managed_skill_dirs", nil), py.NewObject("managed_skill_dirs", "stale-skill"),
		py.NewObject("managed_skill_dirs", py.NewObject("stale-skill", true)), py.NewObject("managed_skill_dirs", int64(7))} {
		if got := ManagedReceiptNames(payload); len(got) != 0 {
			t.Fatalf("malformed receipt %s produced names %v", py.Repr(payload), got)
		}
	}
	hostile := []any{"", ".", "..", "a/b", "../outside", "/abs", "nested\\x", "a\x00b", nil, int64(3), []any{"x"},
		py.NewObject("n", int64(1)), false, "stale-skill", "with.dot", "x-y_z"}
	if got := names(ManagedReceiptNames(py.NewObject("managed_skill_dirs", hostile))); !reflect.DeepEqual(got,
		[]string{"stale-skill", "with.dot", "x-y_z"}) {
		t.Fatalf("invalid entries survived or valid ones dropped: %v", got)
	}
	// Entries are never repaired: a trailing slash is dropped, a leading space kept verbatim.
	if got := ManagedReceiptNames(py.NewObject("managed_skill_dirs", []any{"stale-skill/"})); len(got) != 0 {
		t.Fatal("a trailing-slash entry was normalized into a valid name")
	}
	if got := names(ManagedReceiptNames(py.NewObject("managed_skill_dirs", []any{" stale-skill"}))); !reflect.DeepEqual(
		got, []string{" stale-skill"}) {
		t.Fatal("a leading-space entry was trimmed into a different name")
	}

	root := tempHome(t)
	repo := fixtureRepo(t)
	// The file reader.
	reader := newTestApp(t, repo, filepath.Join(root, "reader"), false, nil)
	state := filepath.Join(root, "reader/receipt.json")
	huge := strings.Repeat("1", py.IntMaxStrDigits+1)
	for _, text := range []string{"", "{", "null", "[]", `"x"`, strings.Repeat("[", 100000), "\xff\xfe{}",
		`{"managed_skill_dirs": ["ok"], "junk": ` + huge + `}`, `{"managed_skill_dirs": [` + huge + `, "ok"]}`} {
		writeFile(t, state, []byte(text), 0o644)
		if got := reader.LoadManagedCodexSkills(state); len(got) != 0 {
			t.Fatalf("unreadable receipt %q produced names %v", text[:min(20, len(text))], got)
		}
	}
	writeFile(t, state, []byte(`{"managed_skill_dirs": ["ok", "../escape", ""]}`), 0o644)
	if got := names(reader.LoadManagedCodexSkills(state)); !reflect.DeepEqual(got, []string{"ok"}) {
		t.Fatalf("file reader kept an unsafe entry: %v", got)
	}

	// The consumer: stale targets, a leaf symlink to outside, and sentinels.
	home := filepath.Join(root, "runtime")
	base := filepath.Join(home, ".codex/skills")
	outside := filepath.Join(home, "outside-tree")
	writeFile(t, filepath.Join(outside, "keep/file"), []byte("keep"), 0o644)
	absolute := filepath.Join(home, "absolute-victim")
	writeFile(t, filepath.Join(absolute, "file"), []byte("keep"), 0o644)
	parent := filepath.Join(filepath.Dir(base), "parent-victim")
	writeFile(t, filepath.Join(parent, "file"), []byte("keep"), 0o644)
	nested := filepath.Join(base, "nested/child")
	writeFile(t, filepath.Join(nested, "file"), []byte("keep"), 0o644)
	writeFile(t, filepath.Join(base, "stale-skill/SKILL.md"), []byte("stale"), 0o644)
	writeFile(t, filepath.Join(base, "stale-file"), []byte("stale"), 0o644)
	if err := os.Symlink(outside, filepath.Join(base, "stale-link")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, "marker"), []byte("base sentinel"), 0o644)
	receipt := py.NewObject("managed_skill_dirs", []any{"stale-skill", "stale-file", "stale-link", "", ".", "..",
		"../parent-victim", "nested/child", absolute, "a\x00b", nil, int64(9)})
	writeFile(t, filepath.Join(base, ".loomatic-managed.json"), []byte(py.MustDumps(receipt, py.DumpOptions{})), 0o644)
	a := newTestApp(t, repo, home, false, nil)
	a.SkipDependencyInstall = true
	if err := a.SyncCodexSkills(); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"stale-skill", "stale-file", "stale-link"} {
		if fileExists(filepath.Join(base, gone)) {
			t.Fatalf("%s survived", gone)
		}
	}
	for path, want := range map[string]string{filepath.Join(outside, "keep/file"): "keep",
		filepath.Join(base, "marker"): "base sentinel", filepath.Join(absolute, "file"): "keep",
		filepath.Join(parent, "file"): "keep", filepath.Join(nested, "file"): "keep"} {
		if got := string(readFile(t, path)); got != want {
			t.Fatalf("%s: %q, want %q", path, got, want)
		}
	}
}
