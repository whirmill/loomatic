package repo

// The port of test_origin_normalization.py (#312): remote normalization agrees across lane (shared.NormalizeRemote,
// which the lane engine uses), Engram and forge-task. Since #428 each one's normalizeRemote is exactly the root clones
// package's (no unit keeps a mirror of its own) and each one's table test runs the one shared table,
// internal/clones/clonestest.Origins; each still pins the expected rows below ("" where a remote has no network form),
// and the lane engine keeps no copy of its own.

import (
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/clones/clonestest"
)

// expectedOrigins maps each URL to its normalized form ("": no network remote to match).
var expectedOrigins = map[string]string{
	"git@github.com:Owner/Repo.git":                      "github.com/owner/repo",
	"ssh://git@github.com:22/owner/repo":                 "github.com/owner/repo",
	"https://github.com/owner/repo/":                     "github.com/owner/repo",
	"https://user@gitlab.example.com/group/sub/repo.git": "gitlab.example.com/group/sub/repo",
	"/local/path": "", "file:///x": "", "": "", "git@github.com:a/../b.git": "",
}

var normalizeFunc = regexp.MustCompile(`(?m)^func [Nn]ormalize_?[Rr]emote\(`)

// originTables are each unit's table test of its normalizeRemote.
var originTables = []string{"tools/loomux/internal/shared/origin_test.go",
	"tools/forge/internal/forgetask/pyval_test.go", "tools/engram/internal/memory/origin_test.go"}

func TestOriginNormalizationMatchesEngramAndForgeTask(t *testing.T) {
	for _, table := range originTables {
		text := readRepo(t, table)
		for url, expected := range expectedOrigins {
			if !strings.Contains(text, fmt.Sprintf(`{"%s", "%s"}`, url, expected)) {
				t.Errorf("%s: no row {%q, %q}", filepath.Base(table), url, expected)
			}
		}
	}
	root := repoRoot(t)
	var found []string
	err := filepath.WalkDir(filepath.Join(root, "tools/loomux"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		if normalizeFunc.MatchString(readFile(t, path)) {
			found = append(found, rel(t, root, path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	if !slices.Equal(found, []string{"tools/loomux/internal/shared/lanes.go"}) {
		t.Errorf("loomux keeps one remote normalization: %v", found)
	}
	if !strings.Contains(readRepo(t, "tools/loomux/internal/lane/trust.go"), "shared.NormalizeRemote(") {
		t.Error("the lane engine matches origins with loomux's one copy")
	}
}

// #428: one normalization. Each unit's normalizeRemote is exactly the clones.Normalize delegation, its only one, and
// each unit's table test runs the shared table, which holds every expected row.
func TestOneOriginNormalizationThroughInternalClones(t *testing.T) {
	root := repoRoot(t)
	for unit, file := range map[string]string{"tools/loomux": "tools/loomux/internal/shared/lanes.go",
		"tools/forge": "tools/forge/internal/forgetask/core.go", "tools/engram": "tools/engram/internal/memory/base.go"} {
		name := "normalizeRemote"
		if unit == "tools/loomux" {
			name = "NormalizeRemote"
		}
		if delegation := "func " + name + "(url string) string { return clones.Normalize(url) }\n"; !strings.Contains(
			readRepo(t, file), delegation) {
			t.Errorf("%s: no %q", file, strings.TrimSpace(delegation))
		}
		var found []string
		err := filepath.WalkDir(filepath.Join(root, unit), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			if normalizeFunc.MatchString(readFile(t, path)) {
				found = append(found, rel(t, root, path))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(found, []string{file}) {
			t.Errorf("%s keeps one remote normalization, %s's: %v", unit, file, found)
		}
	}
	for _, table := range append([]string{"internal/clones/clones_test.go"}, originTables...) {
		if !strings.Contains(readRepo(t, table), "range clonestest.Origins {") {
			t.Errorf("%s: no table test over clonestest.Origins", table)
		}
	}
	shared := map[string]string{}
	for _, entry := range clonestest.Origins {
		shared[entry[0]] = entry[1]
	}
	for url, expected := range expectedOrigins {
		if got, ok := shared[url]; !ok || got != expected {
			t.Errorf("clonestest.Origins: no row {%q, %q}", url, expected)
		}
	}
}

var (
	legacyCall  = regexp.MustCompile(`\blegacyOrigin\(`)
	legacyField = regexp.MustCompile(`\bLegacyOrigin\b`)
)

// #428: Engram's frozen pre-#428 key only finds a store a repository already has: it is computed where a Repo is
// built (base.go, sync.go's throttleKey) and for rekey --from alone, and only storeInfo reads it; nothing matches
// origins by it.
func TestThePre428KeyOnlyFindsAnExistingStore(t *testing.T) {
	root := repoRoot(t)
	calls, fields := map[string][]string{}, map[string]bool{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && (entry.Name() == ".git" || entry.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		name := rel(t, root, path)
		for _, line := range strings.Split(readFile(t, path), "\n") {
			line = strings.TrimSpace(line)
			if legacyCall.MatchString(line) && !strings.HasPrefix(line, "func legacyOrigin(") {
				calls[name] = append(calls[name], line)
			}
			if legacyField.MatchString(line) && !strings.HasPrefix(line, "//") {
				fields[name] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	const memory = "tools/engram/internal/memory/"
	want := map[string][]string{
		memory + "base.go":  {"repo.Origin, repo.LegacyOrigin = normalizeRemote(origin), legacyOrigin(origin)"},
		memory + "sync.go":  {"repo = &Repo{ID: digestString(resolved), Origin: normalizeRemote(origin), LegacyOrigin: legacyOrigin(origin)}"},
		memory + "rekey.go": {"origin = legacyOrigin(value) // a store under a pre-#428 key the normalization no longer gives still moves"},
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("legacyOrigin is called outside a Repo's construction and rekey --from: %q", calls)
	}
	if rekey := readRepo(t, memory+"rekey.go"); !strings.Contains(rekey, "if origin == \"\" && option == \"--from\" {\n\t\t"+
		"origin = legacyOrigin(value)") {
		t.Error("rekey.go: legacyOrigin serves --from only, after the normalization refused the value")
	}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, []string{memory + "base.go", memory + "store.go", memory + "sync.go"}) {
		t.Errorf("Repo.LegacyOrigin is used outside its construction and storeInfo: %v", got)
	}
}
