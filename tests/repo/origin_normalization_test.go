package repo

// The port of test_origin_normalization.py (#312): remote normalization agrees across lane (shared.NormalizeRemote,
// which the lane engine uses), Engram and forge-task. Since #428 each one's normalizeRemote is exactly the root clones
// package's (no unit keeps a mirror of its own) and each one's table test runs the one shared table,
// internal/clones/clonestest.Origins; each still pins the expected rows below ("" where a remote has no network form),
// and the lane engine keeps no copy of its own.

import (
	"fmt"
	"io/fs"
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
	for _, table := range originTables {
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
