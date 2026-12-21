package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const luaLS = "aqua:LuaLS/lua-language-server"

// mise's executable of a version under home's mise installs.
func miseExecutable(t *testing.T, home, version string) string {
	t.Helper()
	path := filepath.Join(home, ".local/share/mise/installs/aqua-lua-ls-lua-language-server", version, "bin/lua-language-server")
	writeFile(t, path, []byte("binary"), 0o755)
	return path
}

// The wrapper replaces a symlink into mise's installs, is executable, runs the installed path, and a second write
// changes nothing.
func TestAnExecWrapperReplacesTheMiseSymlink(t *testing.T) {
	home := tempHome(t)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	installs := a.MiseInstalls(py.NewObject())
	path := miseExecutable(t, home, "3.19.4")
	link := filepath.Join(home, ".local/bin/lua-language-server")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := a.writeExecWrapper(luaLS, path, link, installs); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v, err %v", info.Mode(), err)
	}
	if got := string(readFile(t, link)); got != ExecWrapper(luaLS, path) || !strings.HasPrefix(got, "#!/bin/sh\n") ||
		!strings.HasSuffix(got, "\nexec "+path+" \"$@\"\n") {
		t.Fatalf("wrapper %q", got)
	}
	if target, ok := execWrapperTarget(link); !ok || target != path {
		t.Fatalf("target %q %v", target, ok)
	}
	before, _ := os.Stat(link)
	if err := a.writeExecWrapper(luaLS, path, link, installs); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(link); !os.SameFile(before, after) {
		t.Fatal("an unchanged wrapper was rewritten")
	}
	// A new version: the managed wrapper is replaced as is, no backup.
	newer := miseExecutable(t, home, "3.20.0")
	if err := a.writeExecWrapper(luaLS, newer, link, installs); err != nil {
		t.Fatal(err)
	}
	if target, _ := execWrapperTarget(link); target != newer || a.BackupDir != "" && exists(filepath.Join(a.BackupDir, ".local/bin/lua-language-server")) {
		t.Fatalf("target %q or a backup of the managed wrapper", target)
	}
}

// A file of the user's own at the command's name is backed up before the wrapper takes its place.
func TestAnExecWrapperBacksUpAForeignFile(t *testing.T) {
	home := tempHome(t)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	path := miseExecutable(t, home, "3.19.4")
	link := filepath.Join(home, ".local/bin/lua-language-server")
	writeFile(t, link, []byte("#!/bin/sh\nexec my-own-lua-ls \"$@\"\n"), 0o755)
	if err := a.writeExecWrapper(luaLS, path, link, a.MiseInstalls(py.NewObject())); err != nil {
		t.Fatal(err)
	}
	if string(readFile(t, link)) != ExecWrapper(luaLS, path) ||
		string(readFile(t, filepath.Join(a.BackupDir, ".local/bin/lua-language-server"))) != "#!/bin/sh\nexec my-own-lua-ls \"$@\"\n" {
		t.Fatal("the foreign file was not backed up before the wrapper replaced it")
	}
}

// Pruning removes a managed wrapper whose mise version is gone, and keeps a live one and any other script.
func TestPruneRemovesOnlyStaleManagedWrappers(t *testing.T) {
	home := tempHome(t)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	installs := a.MiseInstalls(py.NewObject())
	bin := filepath.Join(home, ".local/bin")
	live := miseExecutable(t, home, "3.20.0")
	stale := filepath.Join(installs, "aqua-lua-ls-lua-language-server/3.19.4/bin/lua-language-server")
	writeFile(t, filepath.Join(bin, "lua-language-server"), []byte(ExecWrapper(luaLS, live)), 0o755)
	writeFile(t, filepath.Join(bin, "old-lua-ls"), []byte(ExecWrapper(luaLS, stale)), 0o755)
	foreign := "#!/bin/sh\nexec " + stale + " \"$@\"\n"
	writeFile(t, filepath.Join(bin, "mine"), []byte(foreign), 0o755)
	if err := a.PruneMiseLinks(py.NewObject()); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(bin, "lua-language-server")) || exists(filepath.Join(bin, "old-lua-ls")) ||
		string(readFile(t, filepath.Join(bin, "mine"))) != foreign {
		t.Fatal("prune removed a live wrapper or a foreign script, or kept a stale wrapper")
	}
}

// A path the shell would split is quoted, and the wrapper still reads back to it.
func TestAnExecWrapperQuotesAPathWithSpaces(t *testing.T) {
	home := tempHome(t)
	path := filepath.Join(home, "Application Support/mise/installs/lua ls/bin/lua-language-server")
	link := filepath.Join(home, ".local/bin/lua-language-server")
	writeFile(t, link, []byte(ExecWrapper(luaLS, path)), 0o755)
	if !strings.Contains(string(readFile(t, link)), "exec '"+path+"' \"$@\"") {
		t.Fatalf("unquoted: %q", readFile(t, link))
	}
	if target, ok := execWrapperTarget(link); !ok || target != path {
		t.Fatalf("target %q %v", target, ok)
	}
}
