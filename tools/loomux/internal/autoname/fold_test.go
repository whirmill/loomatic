package autoname

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// foldDriver prints, for every non-ASCII code point, the slug's view of unicodedata's NFKD ASCII (letters and digits,
// any other ASCII as _), one "<hex> <ascii>" line per code point with any, and the Unicode version first.
const foldDriver = `
import re, sys, unicodedata
print(unicodedata.unidata_version)
for c in range(0x80, 0x110000):
    if 0xD800 <= c <= 0xDFFF:
        continue
    a = unicodedata.normalize("NFKD", chr(c)).encode("ascii", "ignore").decode()
    if a:
        print("%x %s" % (c, re.sub(r"[^A-Za-z0-9]", "_", a)))
`

// python is the interpreter for the differential checks: LOOMUX_TEST_PYTHON, else the repository's uv environment, else
// python3 on PATH; "" when none is there.
func python(t *testing.T) string {
	if found := os.Getenv("LOOMUX_TEST_PYTHON"); found != "" {
		return found
	}
	if venv := gokit.RepoPath(t, ".venv/bin/python"); exists(venv) {
		return venv
	}
	found, _ := exec.LookPath("python3")
	return found
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// updateFold rewrites fold_table.go from the running Python's unicodedata (go test -run Fold -update-fold).
var updateFold = flag.Bool("update-fold", false, "rewrite fold_table.go from python3's unicodedata")

// The fold table against Python's unicodedata for every code point, where a Python of the table's Unicode version
// runs (another version's NFKD differs by its new characters only: skipped, not failed).
func TestTheFoldTableIsUnicodedatasNFKD(t *testing.T) {
	interpreter := python(t)
	if interpreter == "" {
		t.Skip("python3 is absent: no differential check")
	}
	out, err := exec.Command(interpreter, "-I", "-c", foldDriver).Output()
	if err != nil {
		t.Skipf("python3 cannot run the driver: %v", err)
	}
	version, table, _ := strings.Cut(strings.TrimRight(string(out), "\n"), "\n")
	if *updateFold {
		header := "// Code generated from Python's unicodedata " + version + "; DO NOT EDIT. The differential test (fold_test.go) checks it.\n\n" +
			"package autoname\n\n// foldVersion is the Unicode version of the table (Python's unicodedata.unidata_version).\n" +
			fmt.Sprintf("const foldVersion = %q\n\n", version)
		body := strings.SplitN(string(mustRead(t, "fold_table.go")), "// foldTable is", 2)[1]
		comment, _, _ := strings.Cut(body, "const foldTable")
		text := header + "// foldTable is" + comment + "const foldTable = `" + table + "`\n"
		if err := os.WriteFile("fold_table.go", []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if version != foldVersion {
		t.Skipf("Python's Unicode is %s, the table's %s: no differential check", version, foldVersion)
	}
	if table != foldTable {
		t.Fatal("fold_table.go differs from Python's unicodedata of the same version: regenerate it")
	}
	// And fold reads it: a sample of each kind (a letter, a ligature, a fullwidth form, a separator, nothing).
	for text, want := range map[string]string{"é": "e", "ﬁ": "fi", "Ａ": "A", "½": "12", "℅": "c_o", "ß": "", " ": "_"} {
		if got := fold(text); got != want {
			t.Errorf("fold(%q) = %q, want %q", text, got, want)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
