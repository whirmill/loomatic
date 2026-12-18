// Package auditcodex is the read-only tool-process census (docs/codex.md), the port of
// tools/helpers/lib/audit_codex_processes.py: it reads ps, keeps the processes of the known tool families and prints
// their count and RSS per family as JSON. It never infers abandonment from age or sleep, and prints no argv or
// environment.
package auditcodex

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/helpers/internal/py"
)

// Note is the census's caveat, printed with it.
const Note = "Heuristic census; RSS may double-count shared pages. Age, PPID=1 and sleep do not establish abandonment " +
	"or safe cleanup. No argv or environment is emitted."

// shells are the commands whose argument text is never a tool process (a shell running a command line names it).
var shells = map[string]bool{"bash": true, "zsh": true, "sh": true, "fish": true, "ps": true, "rg": true}

// families map an argument token to its family, the first match winning.
var families = []struct{ token, family string }{
	{"watchdog/main.js", "chrome-devtools-watchdog"},
	{"chrome-devtools-mcp", "chrome-devtools"},
	{"@aikidosec/mcp", "aikido"}, {"aikido-mcp", "aikido"},
	{"cua-repl.mjs", "cua-repl"}, {"node_repl", "node-repl"},
	{"./server.mjs", "plugin-server"},
	{"cliDaemon.js", "playwright-cli-daemon"},
	{"dashboardApp.js", "playwright-cli-dashboard"},
	{"playwright-cli", "playwright-cli"},
}

// Classify returns the family of a process's argument text, or "" (none, or a shell or search command).
func Classify(args string) string {
	if args == "" {
		return ""
	}
	if fields := py.Fields(args); len(fields) == 0 || shells[py.Name(fields[0])] {
		return ""
	}
	for _, f := range families {
		if strings.Contains(args, f.token) {
			return f.family
		}
	}
	return ""
}

// PSArgs are the ps arguments the census reads.
var PSArgs = []string{"-axww", "-o", "pid=,ppid=,rss=,etime=,state=,args="}

// Deps are the census's seams; the zero value runs the real ps and writes to the process's stdio.
type Deps struct {
	PS             func() (string, error) // ps's output
	Stdout, Stderr io.Writer
}

func (d *Deps) fill() {
	if d.PS == nil {
		d.PS = func() (string, error) {
			out, err := exec.CommandContext(context.Background(), "ps", PSArgs...).Output()
			return string(out), err
		}
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
}

// Census builds the census of ps's output (pid, ppid, rss, etime, state, args per line).
func Census(raw string) jsonout.Object {
	var rows []any
	type group struct{ count, rss int64 }
	var order []string
	groups := map[string]*group{}
	for _, line := range py.Splitlines(raw) {
		fields := py.SplitN(line, 5)
		if len(fields) != 6 {
			continue
		}
		family := Classify(fields[5])
		if family == "" {
			continue
		}
		pid, ppid, rss := number(fields[0]), number(fields[1]), number(fields[2])
		rows = append(rows, jsonout.Object{{Key: "pid", Value: pid}, {Key: "ppid", Value: ppid},
			{Key: "rss_kib", Value: rss}, {Key: "elapsed", Value: fields[3]}, {Key: "state", Value: fields[4]},
			{Key: "family", Value: family}})
		if groups[family] == nil {
			groups[family] = &group{}
			order = append(order, family)
		}
		groups[family].count++
		groups[family].rss += rss
	}
	grouped := jsonout.Object{}
	for _, family := range order {
		grouped = append(grouped, jsonout.Field{Key: family, Value: jsonout.Object{
			{Key: "count", Value: groups[family].count}, {Key: "rss_kib", Value: groups[family].rss}}})
	}
	if rows == nil {
		rows = []any{}
	}
	return jsonout.Object{{Key: "note", Value: Note}, {Key: "groups", Value: grouped}, {Key: "processes", Value: rows}}
}

// number is int() of a ps column; a malformed one is the ValueError the Python would raise.
func number(text string) int64 {
	value, err := strconv.ParseInt(py.Strip(text), 10, 64)
	if err != nil {
		py.Raise("ValueError", "invalid literal for int() with base 10: %s", py.Repr(text))
	}
	return value
}

// Main prints the census as indented JSON; exit 1 when ps fails or prints a malformed line (the Python's crash).
func Main(argv []string, deps Deps) (code int) {
	deps.fill()
	defer func() {
		if recovered := recover(); recovered != nil {
			unexpected, ok := recovered.(*py.Unexpected)
			if !ok {
				panic(recovered)
			}
			fmt.Fprintf(deps.Stderr, "audit-codex-processes: unexpected %s\n", unexpected)
			code = 1
		}
	}()
	raw, err := deps.PS()
	if err != nil {
		fmt.Fprintf(deps.Stderr, "audit-codex-processes: ps %s failed: %v\n", strings.Join(PSArgs, " "), err)
		return 1
	}
	if err := jsonout.Write(deps.Stdout, Census(raw), jsonout.Options{Indent: 2}); err != nil {
		fmt.Fprintf(deps.Stderr, "audit-codex-processes: %v\n", err)
		return 1
	}
	return 0
}
