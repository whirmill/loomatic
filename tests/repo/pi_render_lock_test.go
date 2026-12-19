package repo

// The port of test_pi_render_lock.py (#312): pi-render's standalone lockfile and the repository's root workspace lock
// pin the same tree (#174). The bootstrap runs `npm ci` on pi-render's own package-lock.json in the installed package;
// the root package-lock.json (the npm workspace of pi-packages/* and tests/pi-testkit) locks the same dependencies for
// the checkout.

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type lockEntry map[string]any

type npmLock struct {
	Name            string               `json:"name"`
	LockfileVersion int                  `json:"lockfileVersion"`
	Packages        map[string]lockEntry `json:"packages"`
}

func readJSON(t testing.TB, rel string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(readRepo(t, rel)), v); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
}

// installedPackages is a lock's installed packages by node_modules path (workspace links left out).
func installedPackages(lock npmLock) map[string]lockEntry {
	found := map[string]lockEntry{}
	for key, value := range lock.Packages {
		if link, _ := value["link"].(bool); strings.HasPrefix(key, "node_modules/") && !link {
			found[key] = value
		}
	}
	return found
}

func TestTheStandaloneLockPinsWhatTheRootLockPins(t *testing.T) {
	if !isFile(repoRoot(t) + "/pi-packages/pi-render/package-lock.json") {
		t.Fatal("pi-render keeps its standalone lock")
	}
	var manifest struct {
		Dependencies map[string]any `json:"dependencies"`
	}
	var own, root npmLock
	readJSON(t, "pi-packages/pi-render/package.json", &manifest)
	readJSON(t, "pi-packages/pi-render/package-lock.json", &own)
	readJSON(t, "package-lock.json", &root)
	workspace, ok := root.Packages["pi-packages/pi-render"]
	if !ok {
		t.Fatal("the root lock has pi-render's workspace")
	}
	if !reflect.DeepEqual(workspace["dependencies"], any(manifest.Dependencies)) {
		t.Errorf("the root lock's workspace dependencies %v, the manifest's %v", workspace["dependencies"], manifest.Dependencies)
	}
	if !reflect.DeepEqual(own.Packages[""]["dependencies"], any(manifest.Dependencies)) {
		t.Errorf("the standalone lock's dependencies %v, the manifest's %v", own.Packages[""]["dependencies"], manifest.Dependencies)
	}
	mine, shared := installedPackages(own), installedPackages(root)
	if len(mine) == 0 {
		t.Fatal("the standalone lock installs nothing")
	}
	for key, entry := range mine {
		other, ok := shared[key]
		if !ok {
			t.Errorf("%s: not in the root lock", key)
			continue
		}
		for _, field := range []string{"version", "resolved", "integrity", "license"} {
			if !reflect.DeepEqual(other[field], entry[field]) {
				t.Errorf("%s %s: root %v, standalone %v", key, field, other[field], entry[field])
			}
		}
	}
}
