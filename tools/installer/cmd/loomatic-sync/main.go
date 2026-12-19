// Command loomatic-sync is Loomatic's installer: install, preview, doctor, list, render-contracts, verify,
// setup-nvim and check NAME. installer/sync (the entry point) builds it with the pinned Go and runs it with
// LOOMATIC_SYNC_PROG (the program name its usage shows: sync), LOOMATIC_SYNC_ROOT (the checkout) and
// LOOMATIC_SYNC_LOCK_FD (its cache lock, kept from what this runs), all removed from the environment before anything
// runs.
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
	prog, root := os.Getenv(syncmain.ProgVariable), os.Getenv(syncmain.RootVariable)
	syncmain.KeepLock(os.Getenv(syncmain.LockFDVariable))
	_ = os.Unsetenv(syncmain.ProgVariable)
	_ = os.Unsetenv(syncmain.RootVariable)
	_ = os.Unsetenv(syncmain.LockFDVariable)
	if prog == "" {
		prog = filepath.Base(os.Args[0])
	}
	if root == "" {
		root = os.Getenv("LOOMATIC_REPO")
	}
	if root == "" {
		root = syncmain.FindRoot(filepath.Dir(self), cwd)
	}
	// The install handles SIGTERM and SIGHUP itself (app.ApplyInstall); the context is the process's.
	os.Exit(syncmain.Main(os.Args[1:], prog, syncmain.Deps{Self: self,
		Bootstrap: bootstrap.Deps{Root: root, App: app.Deps{Context: context.Background()}}}))
}
