package lane

// Which harness a process is, by its command line. Self-contained: what looks through a process tree for the session that
// runs a command shares it.

import (
	"path/filepath"
	"slices"
	"strings"
)

// scriptFlags are the flags of node and bun that take their value as a word of its own; inlineFlags those that run code
// given there (or on stdin), and so no script.
var (
	scriptFlags = []string{"-r", "--require", "--import", "--loader", "--experimental-loader", "-C", "--conditions",
		"--env-file", "--env-file-if-exists", "--input-type", "--title", "--preload", "--cwd", "-c", "--config"}
	inlineFlags = []string{"-e", "--eval", "-p", "--print", "-pe", "-"}
)

// programOf is the program a command line runs, its own or the script node or bun runs, and whether it is such a script.
func programOf(command string) (string, bool) {
	words := strings.Fields(command)
	if len(words) == 0 {
		return "", false
	}
	if name := filepath.Base(words[0]); name == "node" || name == "bun" {
		for index := 1; index < len(words); index++ {
			switch word := words[index]; {
			case slices.Contains(inlineFlags, strings.SplitN(word, "=", 2)[0]):
				return words[0], false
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
func claudeSession(command string) bool { return harnessOf(command) == "claude" }

// harnessOf is the harness a command line is of ("agy", "claude", "codex", "pi"), "" for any other program. The script of
// Pi's managed shim is cli.js, as Claude Code's is: its package's directory tells it (Pi's dist, what the package runs: a
// checkout of that name has scripts of its own). A program that is no script is told by its name.
func harnessOf(command string) string {
	program, script := programOf(command)
	within := func(dir string) bool { return script && strings.Contains(program, dir) }
	switch name := strings.TrimSuffix(filepath.Base(program), ".js"); {
	case name == "claude" || strings.Contains(program, "/claude/versions/") || within("/@anthropic-ai/claude-code/"):
		return "claude"
	case name == "pi" || within("/pi-coding-agent/dist/"):
		return "pi"
	case name == "antigravity":
		return "agy"
	case name == "agy" || name == "codex":
		return name
	}
	return ""
}
