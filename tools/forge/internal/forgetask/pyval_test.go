package forgetask

// The port's own helpers where the Python had a standard-library or mirrored function: normalize_remote (its cases
// are tests/repo/test_origin_normalization.py's URLS, plus edge forms, recorded from the former Python forge.core; that
// test checks the Python copies, mux_shared's and Engram's, give the same results and that this table holds each
// URL), shlex, str.splitlines, pathlib's str(Path), format(x, "g").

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
		equal(t, normalizeRemote(entry[0]), entry[1], entry[0])
	}
}

func TestPythonStringHelpers(t *testing.T) {
	equal(t, shellQuote(""), "''")
	equal(t, shellQuote("a-b/c.d@e%f+g=h:i,j"), "a-b/c.d@e%f+g=h:i,j")
	equal(t, shellQuote("it's $x"), `'it'"'"'s $x'`)
	equal(t, shellJoin([]string{"git-ff-default", "a b", "--x"}), `git-ff-default 'a b' --x`)
	equal(t, pySplitLines("a\r\nb\rc\nd\x1ce f\n"), []string{"a", "b", "c", "d", "e", "f"})
	equal(t, splitKeepEnds("a\r\nb"), []string{"a\r\n", "b"})
	equal(t, pathStr("a//b/./c/"), "a/b/c")
	equal(t, pathStr(""), ".")
	equal(t, pathStr("//x"), "//x")
	equal(t, pathStr("///x"), "/x")
	equal(t, fmtG(900), "900")
	equal(t, fmtG(0.5), "0.5")
	equal(t, fmtG(1234567), "1.23457e+06")
	equal(t, cut("héllo", 2), "hé")
	equal(t, cutLast("héllo", 4), "éllo")
}
