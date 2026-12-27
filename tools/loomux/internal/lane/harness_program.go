package lane

// Which harness a process is, by its command line. Self-contained: what looks through a process tree for the session that
// runs a command shares it.

import (
	"path/filepath"
	"slices"
	"strings"
)

// scriptFlags are the flags of node and bun that take their value as a word of its own.
var scriptFlags = []string{"-r", "--require", "--import", "--loader", "--experimental-loader", "-C", "--conditions",
	"--env-file", "--title", "--preload", "--cwd", "-c", "--config"}

// programOf is the program a command line runs, its own or the script node or bun runs, and whether it is such a script.
func programOf(command string) (string, bool) {
	words := strings.Fields(command)
	if len(words) == 0 {
		return "", false
	}
	if name := filepath.Base(words[0]); name == "node" || name == "bun" {
		for index := 1; index < len(words); index++ {
			switch word := words[index]; {
			case slices.Contains(scriptFlags, word):
				index++
			case !strings.HasPrefix(word, "-") && !(name == "bun" && word == "run"):
				return word, true
			}
		}
	}
	return words[0], false
}

// claudeSession is whether a command line is Claude Code's: its launcher, the versioned program that one links to, or its
// script under node.
func claudeSession(command string) bool {
	program, _ := programOf(command)
	return filepath.Base(program) == "claude" || strings.Contains(program, "/claude/versions/") ||
		strings.Contains(program, "/@anthropic-ai/claude-code/")
}

// harnessOf is the harness a command line is of ("agy", "claude", "codex", "pi"), "" for any other program. The script of
// Pi's managed shim is cli.js: its package's directory tells it.
func harnessOf(command string) string {
	program, _ := programOf(command)
	switch name := strings.TrimSuffix(filepath.Base(program), ".js"); {
	case claudeSession(command):
		return "claude"
	case name == "pi" || strings.Contains(program, "/pi-coding-agent/"):
		return "pi"
	case name == "antigravity":
		return "agy"
	case name == "agy" || name == "codex":
		return name
	}
	return ""
}
