package autoname

import (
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

// python is the interpreter for the differential checks: MUX_TEST_PYTHON, else the repository's uv environment, else
// python3 on PATH; "" when none is there.
func python(t *testing.T) string {
	if found := os.Getenv("MUX_TEST_PYTHON"); found != "" {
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
