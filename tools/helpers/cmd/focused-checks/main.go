// Command focused-checks runs the generic checks that the changed files call for, and says which ran (the
// implementation skill's focused checks):
//
//	focused-checks [--base REF] [--shfmt | --no-shfmt] [PATH...]
//
// Without PATH it takes the files changed since the merge base with REF (default: the remote's default branch),
// uncommitted and untracked ones included. One line per check: passed, failed (with its diagnostics) or not run (with
// the reason); a check not run never counts as passing. Read-only. Exit 1 a check failed, 2 usage or Git error,
// else 0.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/helpers/internal/focusedchecks"
)

func main() {
	os.Exit(focusedchecks.Main(os.Args[1:], focusedchecks.Deps{}))
}
