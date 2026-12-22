// Command wt-env gives the current Worktrunk worktree its project's development .env files from the primary checkout
// (hydrate), tells by key name what its files hold that the primary's do not (check), keeps its diverged files outside
// it (archive) and lists what is kept (pending). Values are never printed, logged or stored in state. Exit 0 done, 1 a
// step failed or was refused, 2 usage, 3 (check) the worktree holds keys the primary checkout does not.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/helpers/internal/wtenv"
)

func main() {
	os.Exit(wtenv.Main(os.Args[1:], wtenv.Deps{}))
}
