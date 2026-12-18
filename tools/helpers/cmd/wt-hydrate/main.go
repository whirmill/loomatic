// Command wt-hydrate hydrates the current Worktrunk worktree: it copies what .worktreeinclude selects (never secrets
// or virtual environments, never overwriting a file), then runs a locked install of the root's lockfiles, the whole
// run in one lane-heavy slot (outside one it re-runs itself as `lane-heavy -- wt-hydrate ...`). --dry-run prints the
// plan and changes nothing. Exit 0 done, 1 a step failed or was refused, 2 usage, 69 no heavy-slot limiter.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/helpers/internal/wthydrate"
)

func main() {
	os.Exit(wthydrate.Main(os.Args[1:], wthydrate.Deps{}))
}
