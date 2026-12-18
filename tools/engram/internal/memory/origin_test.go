package memory

// normalize_remote: the cases of tests/repo/test_origin_normalization.py's EXPECTED, plus edge forms, recorded from
// the former Python engram_app.base (Python 3.14, before its removal, #306). That test checks mux_shared's Python copy
// gives the same results and that this table holds each URL ("" where the Python gives None), as for forge-task's.

import "testing"

func TestNormalizeRemoteMatchesThePythonMirror(t *testing.T) {
	for _, entry := range [][2]string{
		{"git@github.com:Owner/Repo.git", "github.com/owner/repo"},
		{"ssh://git@github.com:22/owner/repo", "github.com/owner/repo"},
		{"https://github.com/owner/repo/", "github.com/owner/repo"},
		{"https://user@gitlab.example.com/group/sub/repo.git", "gitlab.example.com/group/sub/repo"},
		{"/local/path", ""}, {"file:///x", ""}, {"", ""}, {"git@github.com:a/../b.git", ""},
		{" git@github.com:o/r.git ", "github.com/o/r"}, {"HTTPS://GitHub.com/O/R.git//", "github.com/o/r"},
		{"github.com/o", "github.com/o"}, {"git@host:o/r/", "host/o/r"}} {
		if got := normalizeRemote(entry[0]); got != entry[1] {
			t.Errorf("normalizeRemote(%q) = %q, want %q", entry[0], got, entry[1])
		}
	}
}
