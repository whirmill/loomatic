// Command git-ff-default fast-forwards the default branch of each repository's primary checkout, only when safe
// (tools/mux/internal/gitff). Its own binary: the git component installs it apart from the mux binary.
//
// Managed by loomatic (mux component); local edits are overwritten on sync.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/loomux/internal/gitff"
)

func main() { os.Exit(gitff.Main(os.Args[1:], gitff.Deps{})) }
