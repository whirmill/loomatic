// Package fixture is the installer's Go test support: the checkout the tests run in and the fixture repository the
// installer suites install from (the Python's installer/tests/fixture_tree.py), never the checkout's own trees.
package fixture

import (
	"os"
	"path/filepath"
)

// Checkout is the repository root: the nearest directory above the working directory (a test's package directory)
// holding go.mod and installer/manifest.toml.
func Checkout() string {
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	for {
		if exists(filepath.Join(dir, "go.mod")) && exists(filepath.Join(dir, "installer/manifest.toml")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			panic("fixture: no checkout above the working directory")
		}
		dir = parent
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
