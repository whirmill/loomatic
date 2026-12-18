package py

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// The expected values are Python 3.14's on the same inputs.
var stripCases = []struct{ in, want string }{
	{"  a b \n", "a b"},
	{"\u001c\u001dx\u001e\u001f", "x"},
	{" y　", "y"},
	{"z ", "z"},
	{"​q", "​q"},
}
var splitlinesCases = []struct {
	in   string
	want []string
}{
	{"a\nb\r\nc\rd\u000be\ff\u001cgh i", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}},
	{"x\n", []string{"x"}},
	{"", []string{}},
	{"\n\n", []string{"", ""}},
	{"a\r\n", []string{"a"}},
}
var splitNCases = []struct {
	in   string
	n    int
	want []string
}{
	{" 1  2 3  4 5 a b  c  ", 5, []string{"1", "2", "3", "4", "5", "a b  c  "}},
	{"1 2", 5, []string{"1", "2"}},
	{"   ", 5, []string{}},
	{"a  b", 0, []string{"a  b"}},
}
var pathCases = []struct {
	in, pure, name, suffix string
	parts                  []string
}{
	{"foo.", "foo.", "foo.", ".", []string{"foo."}},
	{".bashrc", ".bashrc", ".bashrc", "", []string{".bashrc"}},
	{"a.tar.gz", "a.tar.gz", "a.tar.gz", ".gz", []string{"a.tar.gz"}},
	{"Dockerfile.dev", "Dockerfile.dev", "Dockerfile.dev", ".dev", []string{"Dockerfile.dev"}},
	{"x/..", "x/..", "..", "", []string{"x", ".."}},
	{"//a//b/", "//a/b", "b", "", []string{"//", "a", "b"}},
	{"///a", "/a", "a", "", []string{"/", "a"}},
	{"", ".", "", "", []string{}},
	{".", ".", "", "", []string{}},
	{"a/./b/", "a/b", "b", "", []string{"a", "b"}},
	{"..", "..", "..", "", []string{".."}},
	{"a..", "a..", "a..", ".", []string{"a.."}},
	{".a.b", ".a.b", ".a.b", ".b", []string{".a.b"}},
	{"..a", "..a", "..a", "", []string{"..a"}},
	{"/", "/", "", "", []string{"/"}},
	{"//", "//", "", "", []string{"//"}},
}

func TestStringsLikePython(t *testing.T) {
	for _, c := range stripCases {
		if got := Strip(c.in); got != c.want {
			t.Errorf("Strip(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, c := range splitlinesCases {
		if got := Splitlines(c.in); !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("Splitlines(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, c := range splitNCases {
		if got := SplitN(c.in, c.n); !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("SplitN(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestPurePathsLikePathlib(t *testing.T) {
	for _, c := range pathCases {
		parts := Parts(c.in)
		if got := PurePath(c.in); got != c.pure {
			t.Errorf("PurePath(%q) = %q, want %q", c.in, got, c.pure)
		}
		if got := Name(c.in); got != c.name {
			t.Errorf("Name(%q) = %q, want %q", c.in, got, c.name)
		}
		if got := Suffix(c.in); got != c.suffix {
			t.Errorf("Suffix(%q) = %q, want %q", c.in, got, c.suffix)
		}
		if !reflect.DeepEqual(parts, c.parts) && !(len(parts) == 0 && len(c.parts) == 0) {
			t.Errorf("Parts(%q) = %q, want %q", c.in, parts, c.parts)
		}
	}
}

func TestOSErrorLikePython(t *testing.T) {
	_, err := os.ReadFile("/nonexistent-dir-for-test/x")
	if got := OSError(err, "/nonexistent-dir-for-test/x"); got != "[Errno 2] No such file or directory: '/nonexistent-dir-for-test/x'" {
		t.Errorf("OSError = %q", got)
	}
	if got := Strerror(syscall.ECONNREFUSED); got != "Connection refused" {
		t.Errorf("Strerror(ECONNREFUSED) = %q", got)
	}
	if got := Strerror(errors.New("timed out")); got != "timed out" {
		t.Errorf("Strerror(plain) = %q", got)
	}
}

// shutil.which: a PATH directory's executable file, never a directory or a file without x; a name with a slash as
// it is; no PATH entry at all with PATH="".
func TestWhichLikeShutil(t *testing.T) {
	dir := gokit.Home(t)
	for name, mode := range map[string]os.FileMode{"tool": 0o755, "plain": 0o644} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	environ := []string{"PATH=" + dir + ":/usr/bin"}
	if got := Which("tool", environ); got != dir+"/tool" {
		t.Errorf("Which(tool) = %q", got)
	}
	for _, name := range []string{"plain", "sub", "missing"} {
		if got := Which(name, environ); got != "" {
			t.Errorf("Which(%s) = %q, want none", name, got)
		}
	}
	if got := Which(dir+"/tool", nil); got != dir+"/tool" {
		t.Errorf("Which(path) = %q", got)
	}
	if got := Which("tool", []string{"PATH="}); got != "" {
		t.Errorf("Which with PATH='' = %q", got)
	}
}

// Recorded from Python 3.14's bytes.decode("utf-8").
func TestUTF8ErrorLikePython(t *testing.T) {
	cases := map[string]string{
		"ab\xff":           "'utf-8' codec can't decode byte 0xff in position 2: invalid start byte",
		"\xe2\x82A":        "'utf-8' codec can't decode bytes in position 0-1: invalid continuation byte",
		"\xe2A":            "'utf-8' codec can't decode byte 0xe2 in position 0: invalid continuation byte",
		"x\xe2\x82":        "'utf-8' codec can't decode bytes in position 1-2: unexpected end of data",
		"x\xe2":            "'utf-8' codec can't decode byte 0xe2 in position 1: unexpected end of data",
		"\xf0\x9f\x98":     "'utf-8' codec can't decode bytes in position 0-2: unexpected end of data",
		"\xc0\x80":         "'utf-8' codec can't decode byte 0xc0 in position 0: invalid start byte",
		"\xed\xa0\x80":     "'utf-8' codec can't decode byte 0xed in position 0: invalid continuation byte",
		"\xf4\x90\x80\x80": "'utf-8' codec can't decode byte 0xf4 in position 0: invalid continuation byte",
		"\xe0\x80\x80":     "'utf-8' codec can't decode byte 0xe0 in position 0: invalid continuation byte",
		"\xf0\x80":         "'utf-8' codec can't decode byte 0xf0 in position 0: invalid continuation byte",
		"é😀 ok":            "",
	}
	for data, want := range cases {
		if got := UTF8Error([]byte(data)); got != want {
			t.Errorf("UTF8Error(%q) = %q, want %q", data, got, want)
		}
	}
	if text, err := ReadText([]byte("a\r\nb\rc\n")); err != nil || text != "a\nb\nc\n" {
		t.Errorf("ReadText: %q, %v", text, err)
	}
}

// Recorded from Python 3.14's bytes.decode("utf-8", errors="replace").
func TestDecodeReplaceLikePython(t *testing.T) {
	cases := map[string]string{"ab\xff": "ab�", "\xe2\x82A": "�A", "x\xe2\x82": "x�",
		"\xf0\x80\x80": "���", "ok é": "ok é"}
	for data, want := range cases {
		if got := DecodeReplace([]byte(data)); got != want {
			t.Errorf("DecodeReplace(%q) = %q, want %q", data, got, want)
		}
	}
}

// Path.resolve(): links followed as far as the path exists, ".." after them, a missing rest kept.
func TestResolveLikePathlib(t *testing.T) {
	dir := gokit.Home(t)
	os.MkdirAll(filepath.Join(dir, "real/sub"), 0o755)
	os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "abs"))
	os.Symlink("real/sub", filepath.Join(dir, "rel"))
	cases := map[string]string{
		"abs/x":              dir + "/real/x",
		"rel/../y":           dir + "/real/y",
		dir + "/missing/./z": dir + "/missing/z",
		".":                  dir,
	}
	for name, want := range cases {
		if got := Resolve(name, dir); got != want {
			t.Errorf("Resolve(%q) = %q, want %q", name, got, want)
		}
	}
	// Only links count toward the loop limit: a link below 300 plain directories is still followed, a loop is kept.
	deep := filepath.Join(dir, strings.Repeat("d/", 300))
	os.MkdirAll(deep, 0o755)
	os.Symlink(filepath.Join(dir, "real"), filepath.Join(deep, "link"))
	os.Symlink("loop", filepath.Join(dir, "loop"))
	for name, want := range map[string]string{filepath.Join(deep, "link/x"): dir + "/real/x", "loop/x": dir + "/loop/x"} {
		if got := Resolve(name, dir); got != want {
			t.Errorf("Resolve(%q) = %q, want %q", name, got, want)
		}
	}
}

// Loops resolve as os.path.realpath's seen map does, not by counting links (the PR #315 re-review): a multi-hop loop
// keeps the link it was entered by, a self-expanding link expands once, and a link met again after its loop takes the
// value recorded then. Recorded from Python 3.14: str(Path(dir, name).resolve()) with the same links.
func TestResolveLoopsLikeRealpathsSeenMap(t *testing.T) {
	dir := gokit.Home(t)
	os.Mkdir(filepath.Join(dir, "real"), 0o755)
	for link, target := range map[string]string{"a": "b", "b": "a", "s": "s/s", "c": "c2", "c2": "c", "r": "real",
		"via": "r/../a"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{
		"a/x": "/a/x", "b/x": "/b/x", "s/x": "/s/s/x", "a/x/../../a/y": "/a/y", "c/x": "/c/x", "via/z": "/a/z",
		"r/../a/q": "/a/q", "a/../r/t": "/real/t", "r/x/../../r/u": "/real/u",
	} {
		if got := Resolve(name, dir); got != dir+want {
			t.Errorf("Resolve(%q) = %q, want %q", name, got, dir+want)
		}
	}
}
