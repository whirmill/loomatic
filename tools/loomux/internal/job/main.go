package job

import (
	"errors"
	"fmt"
	"strings"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// FloatValue is argparse's type=float: Python's float() of the value.
func FloatValue(value string) (float64, error) {
	number, err := shared.PyFloat(value)
	if err != nil {
		return 0, fmt.Errorf("invalid float value: %s", jsonvalue.Quote(value))
	}
	return number, nil
}

// StopEpilog is what `stop --help` says of its reach.
const StopEpilog = `It sends SIGTERM to the job's process group and to every process descended from it, those
in a group or session of their own included (a test binary of lane-heavy go test, a fixture it
started), then SIGKILL after LOOMUX_JOB_STOP_S (10) to what is left, waits up to LOOMUX_JOB_KILL_S
(5), and exits 1 naming any still running or any ps could not confirm gone. Out of its reach: a process the job left behind
before the stop, outside its group, whose parent had ended (a daemon such as ssh -f), and the
remote side of a command run through ssh: the stop ends the local ssh only, and the remote
command goes on until it writes to the closed connection (with ssh -t the remote terminal's
hangup reaches only the remote shell and its foreground group). Run a long remote command as
that machine's own job (loomux-job run there) and stop it there: ssh HOST loomux-job stop NAME.`

type parsed struct {
	top, run, wait, status, log, stop, clean, prune, runner *cli.Parser
	name, cwd, workspace, thread, token                     string
	names                                                   []string
	keepOpen, notify, foreground, asJSON, keepFiles, dry    bool
	timeoutMin                                              float64
	lines                                                   int
	threadOption                                            *cli.Option
}

// Parser is loomux-job's command line (its help is the entry's doc: the first paragraph, then the rest).
func (c *Core) Parser() *parsed {
	p := &parsed{timeoutMin: 60, lines: 80}
	description, epilog, _ := strings.Cut(c.Doc, "\n\n")
	place := c.Provider.Place()
	top := cli.New(Prog, description)
	top.Epilog, top.RawDescription = epilog, true
	top.CommandDest, top.CommandMetavar = "action", "{run,wait,status,log,stop,clean,prune}"
	top.Stdout, top.Stderr = c.Stdout, c.Stderr
	p.top = top
	p.run = top.Command("run", fmt.Sprintf("start a job in %s job-<name> and return", place))
	p.run.Arg(&p.name, "name", cli.One, "")
	p.run.String(&p.cwd, "directory to run it in (default: here)", "--cwd")
	p.run.Flag(&p.keepOpen, fmt.Sprintf("keep the %s open at the end (a login shell), whatever the exit", place),
		"--keep-open")
	p.run.Flag(&p.notify, "emit a terminal notification on finish or failure (OSC 9 on Rex)", "--notify")
	p.run.String(&p.workspace, "where to open the "+place, "--workspace").Metavar(c.Provider.WorkspaceMetavar())
	p.wait = top.Command("wait", "wait for the first of the jobs to finish")
	p.wait.Args(&p.names, "names", cli.Some, "")
	cli.Func(p.wait, &p.timeoutMin, FloatValue, "", "--timeout-min").Metavar("TIMEOUT_MIN")
	foreground := p.wait.Flag(&p.foreground, "wait here and print the outcome (implied in Claude Code)",
		"--foreground")
	p.threadOption = p.wait.String(&p.thread, "Codex thread to wake (default CODEX_THREAD_ID)", "--thread")
	p.wait.Exclusive(foreground, p.threadOption)
	p.status = top.Command("status", "list jobs and their state")
	p.status.Args(&p.names, "names", cli.Any, "")
	p.status.Flag(&p.asJSON, "", "--json")
	p.log = top.Command("log", "print the end of a job's log")
	p.log.Arg(&p.name, "name", cli.One, "")
	p.log.Int(&p.lines, "how many last lines (0: all)", "--lines")
	p.stop = top.Command("stop", fmt.Sprintf("kill the jobs' processes and close their %ss", place))
	p.stop.Args(&p.names, "names", cli.Some, "")
	p.stop.Epilog, p.stop.RawDescription = StopEpilog, true
	p.clean = top.Command("clean", fmt.Sprintf("close finished jobs' %ss and remove their files", place))
	p.clean.Args(&p.names, "names", cli.Any, "")
	p.clean.Flag(&p.keepFiles, "only close the "+place+"s", "--keep-files")
	p.prune = top.Command("prune", "remove expired jobs (also run, at most hourly, by run and clean)")
	p.prune.Flag(&p.dry, "list what would go, remove nothing", "--dry-run")
	p.runner = top.CommandWithoutHelp("runner")
	p.runner.Arg(&p.name, "name", cli.One, "")
	p.runner.String(&p.token, "", "--token").Required()
	return p
}

// Main is loomux-job's command line on this provider: the exit status.
func (c *Core) Main(argv []string) (code int) {
	p := c.Parser()
	split := len(argv)
	for index, arg := range argv {
		if arg == "--" {
			split = index
			break
		}
	}
	var command []string
	if split < len(argv) {
		command = argv[split+1:]
	}
	if exit, ok := p.top.Run(argv[:split]); !ok {
		return exit
	}
	action := p.top.Chosen().Name()
	if action == "run" && len(command) == 0 {
		p.top.PrintError("give the command after --")
		return cli.ExitUsage
	}
	if action != "run" && action != "runner" && len(command) > 0 {
		p.top.PrintError(action + " takes no command after --")
		return cli.ExitUsage
	}
	var names []string
	if action == "run" || action == "log" || action == "runner" {
		names = append(names, p.name)
	}
	names = append(names, p.names...)
	for _, name := range names {
		if !Name.MatchString(name) {
			p.top.PrintError(fmt.Sprintf("%s: a job name is lowercase kebab, at most 28 characters (the %s is "+
				"job-<name>)", jsonvalue.Quote(name), c.Provider.Place()))
			return cli.ExitUsage
		}
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			err, ok := recovered.(error)
			if !ok {
				panic(recovered)
			}
			code = c.failed(action, err)
		}
	}()
	var err error
	switch action {
	case "run":
		err = c.Run(RunArgs{Name: p.name, Cwd: p.cwd, Workspace: p.workspace, Command: command,
			KeepOpen: p.keepOpen, Notify: p.notify})
	case "runner":
		return c.NewRunner(p.name, p.token, command).Run()
	case "wait":
		code, err = c.Wait(WaitArgs{Names: p.names, TimeoutMin: p.timeoutMin, Foreground: p.foreground,
			Thread: p.thread, ThreadGiven: p.threadOption.Given(), parser: p.top})
	case "status":
		code, err = c.Status(p.names, p.asJSON)
	case "log":
		err = c.ShowLog(p.name, p.lines)
	case "stop":
		code, err = c.Stop(p.names)
	case "prune":
		err = c.Prune(p.dry, false)
	default:
		code, err = c.Clean(p.names, p.keepFiles)
	}
	if err != nil {
		return c.failed(action, err)
	}
	return code
}

func (c *Core) failed(action string, err error) int {
	var exit *shared.ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	fmt.Fprintf(c.Stderr, "%s %s: %s\n", Prog, action, err.Error())
	return 1
}
