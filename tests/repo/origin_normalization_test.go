package repo

// The port of test_origin_normalization.py (#312): remote normalization agrees across its copies, loomux's
// (shared.NormalizeRemote, which the lane engine uses) and Engram's and forge-task's mirrors, each installed on its
// own. Each one's table test pins the same results, which this test checks are the expected ones ("" where a remote
// has no network form), and the lane engine keeps no copy of its own.

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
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

func TestOriginNormalizationMatchesEngramAndForgeTask(t *testing.T) {
	for _, table := range []string{"tools/loomux/internal/shared/origin_test.go",
		"tools/forge/internal/forgetask/pyval_test.go", "tools/engram/internal/memory/origin_test.go"} {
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
