package shared

// NormalizeRemote: the cases of tests/repo/origin_normalization_test.go's expectedOrigins ("" where the former Python
// mux_shared.normalize_remote gave None), plus the edge forms Engram's and forge-task's tables hold. That test checks
// this table, Engram's and forge-task's hold the same results: the lane engine, agent-memory and forge-task match an
// origin alike (before the loomux switchover, #310, it ran mux_shared's Python copy). Since #428 all three are the root
// clones package's and run one table, clonestest.Origins.

import (
	"testing"

	"github.com/whirmill/loomatic/internal/clones/clonestest"
)

func TestNormalizeRemoteMatchesTheOtherCopies(t *testing.T) {
	for _, entry := range [][2]string{
		{"git@github.com:Owner/Repo.git", "github.com/owner/repo"},
		{"ssh://git@github.com:22/owner/repo", "github.com/owner/repo"},
		{"https://github.com/owner/repo/", "github.com/owner/repo"},
		{"https://user@gitlab.example.com/group/sub/repo.git", "gitlab.example.com/group/sub/repo"},
		{"/local/path", ""}, {"file:///x", ""}, {"", ""}, {"git@github.com:a/../b.git", ""},
		{" git@github.com:o/r.git ", "github.com/o/r"}, {"HTTPS://GitHub.com/O/R.git//", "github.com/o/r"},
		{"github.com/o", "github.com/o"}, {"git@host:o/r/", "host/o/r"}} {
		if got := NormalizeRemote(entry[0]); got != entry[1] {
			t.Errorf("NormalizeRemote(%q) = %q, want %q", entry[0], got, entry[1])
		}
	}
}

func TestNormalizeRemoteMatchesForgeTaskAndEngram(t *testing.T) {
	for _, entry := range clonestest.Origins {
		if got := NormalizeRemote(entry[0]); got != entry[1] {
			t.Errorf("NormalizeRemote(%q) = %q, want %q", entry[0], got, entry[1])
		}
	}
}
