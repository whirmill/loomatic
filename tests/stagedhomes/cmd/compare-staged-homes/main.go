// Command compare-staged-homes installs two revisions into two temporary homes and compares what they install
// (tests/stagedhomes):
//
//	go run ./tests/stagedhomes/cmd/compare-staged-homes [--base REF] [--head REF] [--components LIST] [--keep]
//
// Exit 0 the homes are equal, 1 they differ, 2 usage or an install failed. Run it from the checkout: the repository
// is the working directory's.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/whirmill/loomatic/tests/stagedhomes"
)

func main() {
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, "compare-staged-homes: not in a Git checkout:", err)
		os.Exit(2)
	}
	os.Exit(stagedhomes.Main(os.Args[1:], stagedhomes.Deps{Root: strings.TrimSpace(string(root)), Environ: os.Environ(),
		Run: stagedhomes.Run, Stdout: os.Stdout, Stderr: os.Stderr}))
}
