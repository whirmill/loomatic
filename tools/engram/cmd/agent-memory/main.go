// Command agent-memory is the shared Engram memory for Pi, Codex and Claude Code: one isolated store per Git
// repository (keyed by its origin remote) and a personal store, run through the pinned Engram core. The pi-memory
// alias is the same binary under another name (the name argparse shows is the command's own).
//
// Exit codes: 0 ok, 1 error ({"error": ...} on stderr), 2 usage error or an incomplete outcome (a rekey whose copy
// did not sync).
package main

import (
	"os"
	"path/filepath"

	"github.com/whirmill/loomatic/tools/engram/internal/memory"
)

func main() {
	os.Exit(memory.Main(os.Args[1:], memory.Deps{Prog: filepath.Base(os.Args[0])}))
}
