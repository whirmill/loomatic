package gobuild

// test_go_sync_root.py's module-cache case (#304 N1, #320): the offline module check leaves no module cache it
// created. The rest of go_build.py's behavior is tested through the installer (bootstrap/go_sync_root_test.go).

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// cacheCreatingGo's offline `go mod download` creates the module cache (GOENV=off: GOMODCACHE, else GOPATH's, else
// ~/go's), as the real one does before it finds a module missing, then fails; with $FAKE_CACHE_FILE it also writes
// that file under the cache.
const cacheCreatingGo = `#!/bin/sh
cache="${GOMODCACHE:-${GOPATH:-$HOME/go}/pkg/mod}"
mkdir -p "$cache/cache/download"
[ -z "$FAKE_CACHE_FILE" ] || : > "$cache/$FAKE_CACHE_FILE"
exit 1
`

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// On a machine without ~/go/pkg/mod (a fresh home), the configuration-only sync's check must not leave an empty
// module cache behind; a cache that was there, or one holding a file, stays.
func TestTheOfflineModuleCheckLeavesNoModuleCacheItCreated(t *testing.T) {
	root := gokit.Home(t)
	goPath := filepath.Join(root, "go-bin")
	if err := os.WriteFile(goPath, []byte(cacheCreatingGo), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	base := []string{"PATH=" + gokit.SystemPath(), "HOME=" + home}
	for _, item := range []struct {
		extra   []string
		created string
	}{{nil, filepath.Join(home, "go")}, {[]string{"GOPATH=" + filepath.Join(root, "gopath")}, filepath.Join(root, "gopath")},
		{[]string{"GOMODCACHE=" + filepath.Join(root, "a/b/mod")}, filepath.Join(root, "a")}} {
		if ModulesCached(goPath, root, append(append([]string{}, base...), item.extra...)) {
			t.Fatal("the check passed")
		}
		if lexists(item.created) {
			t.Errorf("%s left behind (%v)", item.created, item.extra)
		}
	}
	existing := filepath.Join(root, "existing-cache")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	if ModulesCached(goPath, root, append(append([]string{}, base...), "GOMODCACHE="+existing)) || !isDirectory(filepath.Join(existing, "cache/download")) {
		t.Error("a cache that was there lost what the check wrote")
	}
	kept := filepath.Join(root, "c/mod")
	if ModulesCached(goPath, root, append(append([]string{}, base...), "GOMODCACHE="+kept, "FAKE_CACHE_FILE=x")) || !lexists(filepath.Join(kept, "x")) {
		t.Error("a created cache holding a file was removed")
	}
}
