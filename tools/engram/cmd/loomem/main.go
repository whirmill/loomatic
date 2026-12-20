// Command loomem is the engram unit's one binary (#334): the shared Engram memory for Pi, Codex and Claude Code, one
// isolated store per Git repository (keyed by its origin remote) and a personal store, run through the pinned Engram
// core, and its harness hook. Installed as ~/.local/bin/loomem, it runs the memory CLI; `loomem hook <harness>` is the
// hook entry the harnesses' hook lines run; the hook re-runs this binary as the memory CLI (`--as=loomem`, the hook
// package's As) with the 20 s timeout of one run. A first argument --as=<name> names the command whatever the binary's
// name. The former names agent-memory, pi-memory and agent-memory-hook (links to it until v0.3.0; their compatibility
// release was v0.2.0) are refused as any unknown name (docs/cleanup.md, "Former command names").
//
// Exit codes (the memory CLI): 0 ok, 1 error ({"error": ...} on stderr), 2 usage error or an incomplete outcome (a
// rekey whose copy did not sync). The hook always exits 0.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/tools/engram/internal/hook"
	"github.com/whirmill/loomatic/tools/engram/internal/memory"
)

func main() {
	os.Exit(run(os.Args))
}

const (
	commandName = "loomem"
	hookCommand = "hook"
)

func run(args []string) int {
	name, argv := filepath.Base(args[0]), args[1:]
	if len(argv) > 0 && strings.HasPrefix(argv[0], "--as=") {
		name, argv = strings.TrimPrefix(argv[0], "--as="), argv[1:]
	}
	if name == commandName {
		if len(argv) > 0 && argv[0] == hookCommand {
			return hook.Main(argv[1:], hook.Deps{})
		}
		return memory.Main(argv, memoryDeps(name))
	}
	fmt.Fprintf(os.Stderr, "loomem: unknown command name %q (expected loomem)\n", name)
	return 2
}

// memoryDeps is the memory CLI's run as name: a background sync re-runs this binary as loomem (--as=loomem, the hook's
// As), whatever its file or link is named.
func memoryDeps(name string) memory.Deps {
	return memory.Deps{Prog: name, Executable: self(), ExecutableArgs: []string{hook.As}}
}

// self is what a background sync starts: this executable with its links resolved, so it runs as loomem whatever
// name started it (on macOS os.Executable can be a link, and a link's name picks the command).
func self() string {
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}
