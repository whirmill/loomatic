// Command loomatic-sync is Loomatic's installer (installer/sync.py's Go port): install, preview, doctor, list,
// render-contracts, verify and check NAME.
package main

import (
	"context"
	"os"
	"path/filepath"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/bootstrap"
	"github.com/whirmill/loomatic/tools/installer/internal/syncmain"
)

func main() {
	self, _ := os.Executable()
	cwd, _ := os.Getwd()
	root := os.Getenv("LOOMATIC_REPO")
	if root == "" {
		root = syncmain.FindRoot(filepath.Dir(self), cwd)
	}
	// The install handles SIGTERM and SIGHUP itself (app.ApplyInstall); the context is the process's.
	os.Exit(syncmain.Main(os.Args[1:], filepath.Base(os.Args[0]), syncmain.Deps{Self: self,
		Bootstrap: bootstrap.Deps{Root: root, App: app.Deps{Context: context.Background()}}}))
}
