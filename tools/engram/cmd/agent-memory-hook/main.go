// Command agent-memory-hook is the Claude Code, Codex and Antigravity hook of the shared Engram memory: SessionStart
// injects recall's context, PostCompact saves the compaction summary as the branch checkpoint. It runs the installed
// agent-memory (~/.local/bin/agent-memory), is silent on any failure and always exits 0.
//
// Usage: agent-memory-hook [claude|codex|antigravity] < hook-payload.json
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/engram/internal/hook"
)

func main() {
	os.Exit(hook.Main(os.Args[1:], hook.Deps{}))
}
