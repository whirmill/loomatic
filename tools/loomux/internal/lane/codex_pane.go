package lane

// Which pane a Codex on the shared app-server is in (#580). The app-server runs the commands of every thread and gives
// them the pane variables it was itself started with: those of a pane closed since, or of another Codex's. So before a
// command acts for its caller, Main asks the process tree. Below an app-server it finds the pane where that Codex runs
// and names it in this process's environment, which everything else reads (CallerName, OwnPane, CoordinatorPane, what is
// sent to another machine, a detached copy); when it cannot be told, no variable is left to believe, and what needs the
// pane refuses with why. A command of an embedded Codex, or of any other harness, keeps its variables: nothing is asked.

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// codexPaneS bounds the look through the panes, every call of it included; the turn-end guard's has less (its budget).
const codexPaneS = 20.0

// codexOwn is what callerPane found of this process's caller.
var codexOwn codexPane

// codexPane is the caller of a command that a shared Codex app-server runs: its pane, or why that cannot be told.
type codexPane struct {
	shared bool // the zero value: any other caller, whose pane variables are its own
	pane   string
	why    string // "" once pane is known
	fix    string
	named  string // the pane variable as it was inherited, for the refusal
}

// unknown is the refusal of what needs the caller's pane; nil unless it is a shared Codex's that cannot be told.
func (c codexPane) unknown() error {
	if c.why == "" {
		return nil
	}
	return Fail("cannot tell which %s pane this Codex is in: %s. The shared app-server runs its commands with the variables "+
		"of whichever pane started it, so %s is not believed. Fix: %s. Until then only `%s start --workspace ID` (a lane "+
		"with no coordinator pane) and `--as NAME` (send, wait, watch) work without your pane", LauncherLabel(), c.why,
		c.named, c.fix, Tool)
}

// callerPane settles whose pane this process's variables name, once, before command acts. Not for a command that is told
// its caller: a forwarded one (its envelope), a detached copy and a Codex listener (their environment is what the
// process that started them settled). budget bounds what it asks of the multiplexer.
func callerPane(command string, listener bool, budget time.Duration) {
	if command == "help" || command == "forwarded" || listener || Forwarded != nil || LauncherBackend == "" ||
		os.Getenv("CODEX_THREAD_ID") == "" || DetachedState() != nil {
		return
	}
	variable := Named(LauncherBackend).PaneEnv()
	codexOwn = findCodexPane(os.Getenv("CODEX_THREAD_ID"), os.Getenv(variable), time.Now().Add(budget))
	if !codexOwn.shared {
		return
	}
	codexOwn.named = variable + "=" + orDefault(os.Getenv(variable), "(unset)")
	// all of them are the app-server's: the other multiplexer's too, and the sessions of the harness it was started from
	for _, entry := range PaneEnvs {
		for _, key := range entry[1].([]string) {
			os.Unsetenv(key)
		}
	}
	os.Unsetenv("REX_SESSION") // rex prefers it to the block's own session
	os.Unsetenv("CLAUDE_CODE_SESSION_ID")
	os.Unsetenv("ANTIGRAVITY_CONVERSATION_ID")
	if LauncherBackend == "herdr" {
		os.Setenv("HERDR_ENV", "1")
	}
	if codexOwn.pane != "" {
		os.Setenv(variable, codexOwn.pane)
	}
}

// findCodexPane is the pane of the Codex whose thread runs this command, named being the one its environment names. A
// pane counts only while a Codex on the shared app-server runs in it: the one the multiplexer says the thread is in
// (Herdr), else the only one there is on this machine's terminals, unless the multiplexer says that another thread is
// there. On Rex that last one is not proven: a thread of a client with no terminal (a desktop app, an IDE) is taken for the
// terminal Codex's (docs/orchestration.md).
func findCodexPane(thread, named string, deadline time.Time) codexPane {
	untold := func(fix, why string, args ...any) codexPane {
		return codexPane{shared: true, why: fmt.Sprintf(why, args...), fix: fix}
	}
	rows, ok := processRows()
	if !ok {
		return untold("run the command again", "ps does not answer")
	}
	self := int64(os.Getpid())
	server := codexServer(rows, self)
	if server == 0 {
		return codexPane{}
	}
	mux := Named(LauncherBackend)
	left := func() *float64 { value := time.Until(deadline).Seconds(); return &value }
	program := func(pane string) int64 {
		bound := left()
		if !callerName.MatchString(pane) || *bound <= 0.05 {
			return 0
		}
		*bound = min(*bound, CallS)
		pid, err := mux.ShellPID(pane, bound)
		if err != nil || pid <= 1 {
			return 0
		}
		return int64(pid)
	}
	if root := program(named); root != 0 {
		_, inside := startedBelow(rows, self, root)
		if _, below := startedBelow(rows, server, root); inside && (!below || !codexListens(rows[server].command)) {
			return codexPane{} // a program of that pane between them, or its private app-server: the variable is the pane's own
		}
	}
	panes, err := mux.Panes(left())
	if err != nil {
		return untold("run the command again once it answers", "%s does not list its panes (%s)", LauncherLabel(), errText(err))
	}
	var ids, session []string
	others := map[string]bool{} // the panes where another thread is
	for _, row := range panes {
		pane, _ := row.Value("pane_id").(string)
		if pane == "" {
			continue
		}
		ids = append(ids, pane)
		switch there := codexThreadIn(row); there {
		case "":
		case thread:
			session = append(session, pane)
		default:
			others[pane] = true
		}
	}
	if len(session) == 1 && codexOnServer(rows, program(session[0])) != 0 {
		return codexPane{shared: true, pane: session[0]}
	}
	if slices.Contains(ids, named) { // the likeliest first
		ids = append([]string{named}, slices.DeleteFunc(ids, func(id string) bool { return id == named })...)
	}
	elsewhere := ""
	for _, pane := range ids {
		codex := codexOnServer(rows, program(pane))
		if codex == 0 {
			continue
		}
		if others[pane] {
			elsewhere = pane
			continue
		}
		if otherCodex(rows, codex) {
			fix := "keep one Codex on the shared app-server on this machine (end the others, or run them with `codex --no-daemon`)"
			if LauncherBackend == "herdr" {
				fix = "trust Herdr's hook in Codex (/hooks), which tells Herdr each thread's pane, or " + fix
			}
			return untold(fix, "another Codex runs on this machine and %s does not say in which pane this thread is",
				LauncherLabel())
		}
		return codexPane{shared: true, pane: pane}
	}
	if *left() <= 0.05 {
		return untold("run the command again once it answers", "%s did not say in time what runs in its %d panes",
			LauncherLabel(), len(ids))
	}
	if elsewhere != "" {
		return untold(fmt.Sprintf("run this thread's Codex in a %s pane of this machine, with Herdr's hook trusted (/hooks)",
			LauncherLabel()), "%s says that the Codex in pane %s is in another thread", LauncherLabel(), elsewhere)
	}
	return untold(fmt.Sprintf("run this Codex in a %s pane of this machine", LauncherLabel()),
		"no Codex on the shared app-server runs in any of its panes")
}

// codexThreadIn is the Codex thread a multiplexer's pane row says is there; "" when it says none, or another harness's
// session.
func codexThreadIn(row *jsonvalue.Object) string {
	session := row.Value("agent_session")
	if agent, _ := jsonvalue.Get(session, "agent").(string); agent != "" && agent != "codex" {
		return ""
	}
	thread, _ := jsonvalue.Get(session, "value").(string)
	return thread
}

// codexServer is the app-server that runs pid, 0 when the nearest Codex above it is a session of its own (embedded: its
// commands have its pane's variables) or there is none.
func codexServer(rows map[int64]processRow, pid int64) int64 {
	for range shared.AncestryMax {
		row, ok := rows[pid]
		if !ok || row.parent <= 1 {
			return 0
		}
		pid = row.parent
		words, _, ok := codexWords(rows[pid].command)
		if ok && codexSubcommand(words) == "app-server" {
			return pid
		}
		if session, _ := codexSession(rows[pid].command); session {
			return 0
		}
	}
	return 0
}

// codexListens is whether an app-server's command line serves clients on a socket: the shared one does, one that a
// program runs for itself speaks on its stdin.
func codexListens(command string) bool {
	where := optionIn(command, "--listen")
	return where != "" && !strings.HasPrefix(where, "stdio")
}

// codexOnServer is a Codex that uses the shared app-server at or below program, in its terminal's foreground or not; 0
// for none.
func codexOnServer(rows map[int64]processRow, program int64) int64 {
	if program == 0 {
		return 0
	}
	for pid, row := range rows {
		if session, embedded := codexSession(row.command); session && !embedded {
			if _, inside := startedBelow(rows, pid, program); inside {
				return pid
			}
		}
	}
	return 0
}

// codexSubcommand is the first word of a codex command line that is no option, nor the value of one that comes before a
// subcommand.
func codexSubcommand(words []string) string {
	for index := 0; index < len(words); index++ {
		switch word := words[index]; {
		case slices.Contains([]string{"-c", "--config", "-p", "--profile", "--enable", "--disable"}, word):
			index++
		case !strings.HasPrefix(word, "-"):
			return word
		}
	}
	return ""
}

// ownPaneOn is the caller's own pane on backend; what every look for it goes through, so that none asks a backend for the
// pane of a Codex that cannot be told.
func ownPaneOn(backend LaneBackend) (*jsonvalue.Object, error) {
	if err := codexOwn.unknown(); err != nil {
		return nil, err
	}
	return backend.OwnPane()
}

// callerRefusal is a CallerName error as send, wait and watch give it: a wrong --as is a usage error, a pane that cannot
// be told is not.
func callerRefusal(err error) error {
	if codexOwn.why != "" {
		return err
	}
	return argError("%s", errText(err))
}
