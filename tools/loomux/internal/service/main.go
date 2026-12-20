package service

import (
	"errors"
	"fmt"
	"strings"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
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

type parsed struct {
	top, start, restart, stop, list, run, closed               *cli.Parser
	name, cwd, ready, workspace, machine, laneGuard, laneAllow string
	token, pane, closedName, closedToken                       string
	names                                                      []string
	timeoutS, respawn                                          float64
	readyOption, timeoutOption, respawnOption, workspaceOption *cli.Option
	restartWorkspace, laneGuardOption, closedNameOption        *cli.Option
	closedTokenOption, restartGuard                            *cli.Option
}

// Parser is the command line: the entry's help, the four commands, and the hidden runner and hooks.
func (c *Core) Parser() *parsed {
	p := &parsed{timeoutS: 60}
	entry := c.Entry
	description, epilog, _ := strings.Cut(entry.Doc, "\n\n")
	top := cli.New(entry.Prog, description)
	top.Epilog, top.RawDescription = epilog, true
	top.CommandDest, top.CommandMetavar = "action", "{start,restart,stop,list}"
	top.Stdout, top.Stderr = c.Stdout, c.Stderr
	p.top = top
	metavar := c.Provider.WorkspaceMetavar()
	p.start = top.CommandWithoutHelp("start")
	p.start.Arg(&p.name, "name", cli.One, "")
	p.start.String(&p.cwd, "", "--cwd").Required()
	p.readyOption = p.start.String(&p.ready, "regex that marks the service ready", "--ready")
	p.timeoutOption = cli.Func(p.start, &p.timeoutS, FloatValue, "", "--timeout-s")
	p.respawnOption = cli.Func(p.start, &p.respawn, FloatValue, "run the command again this long after it exits",
		"--respawn").Metavar("SECONDS")
	p.workspaceOption = p.start.String(&p.workspace, entry.StartWorkspaceHelp, "--workspace", "--session").
		Metavar(metavar)
	p.restart = top.CommandWithoutHelp("restart")
	p.restart.Arg(&p.name, "name", cli.One, "")
	p.restartWorkspace = p.restart.String(&p.workspace, entry.RestartWorkspaceHelp, "--workspace", "--session").
		Metavar(metavar)
	p.stop = top.CommandWithoutHelp("stop")
	p.stop.Args(&p.names, "names", cli.Some, "")
	p.list = top.CommandWithoutHelp("list")
	for _, command := range []*cli.Parser{p.start, p.restart, p.stop, p.list} {
		command.String(&p.machine, entry.MachineHelp, "--machine")
	}
	for _, command := range []*cli.Parser{p.start, p.restart} {
		// Hidden: the lane a caller on another machine runs this for (--machine forwards the caller's).
		option := command.String(&p.laneGuard, "", "--lane-guard").Suppress()
		if command == p.start {
			p.laneGuardOption = option
		} else {
			p.restartGuard = option
		}
		command.String(&p.laneAllow, "", "--lane-allow").Suppress()
	}
	p.run = top.CommandWithoutHelp("run") // the service's runner, in its pane
	p.run.Arg(&p.name, "name", cli.One, "")
	p.run.String(&p.token, "", "--token").Required()
	p.closed = top.CommandWithoutHelp("closed") // the hook a pane's state change runs (the pane-state-hook capability)
	p.closed.Arg(&p.pane, "pane", cli.One, "")
	p.closedNameOption = p.closed.String(&p.closedName, "", "--name")
	p.closedTokenOption = p.closed.String(&p.closedToken, "", "--token")
	return p
}

// Main is the command line of loomux-service on this provider: the exit status.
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
	extra, err := p.top.ParseKnown(argv[:split])
	if err != nil {
		var usage *cli.UsageError
		switch {
		case errors.Is(err, cli.ErrHelp), errors.Is(err, cli.ErrVersion):
			return 0
		case errors.As(err, &usage):
			usage.Parser.PrintError(usage.Message)
		default:
			p.top.PrintError(err.Error())
		}
		return cli.ExitUsage
	}
	action := p.top.Chosen().Name()
	if len(extra) > 0 {
		p.top.PrintError("unrecognized arguments: " + strings.Join(extra, " "))
		return cli.ExitUsage
	}
	var names []string
	switch action {
	case "stop":
		names = p.names
	case "closed":
		if p.closedNameOption.Given() && p.closedName != "" {
			names = []string{p.closedName}
		}
	case "start", "restart", "run":
		names = []string{p.name}
	}
	for _, name := range names {
		if !Name.MatchString(name) {
			p.top.PrintError(fmt.Sprintf("the name must be lowercase kebab, at most 28 characters (the %s is "+
				"svc-<name>)", c.Provider.Place()))
			return cli.ExitUsage
		}
	}
	if (action == "start" || action == "run") && len(command) == 0 {
		p.top.PrintError("give the command after --")
		return cli.ExitUsage
	}
	if action == "start" && p.respawnOption.Given() && p.respawn <= 0 {
		p.top.PrintError("--respawn takes a positive number of seconds")
		return cli.ExitUsage
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			err, ok := recovered.(*Error)
			if !ok {
				panic(recovered)
			}
			code = c.failed(action, err)
		}
	}()
	var given Record
	if p.laneGuardOption != nil && (p.laneGuardOption.Given() || (p.restartGuard != nil && p.restartGuard.Given())) {
		given = jsonvalue.NewObject("name", p.laneGuard)
	}
	var workspace *string
	if (action == "start" && p.workspaceOption.Given()) || (action == "restart" && p.restartWorkspace.Given()) {
		workspace = &p.workspace
	}
	machineGiven := p.machine != ""
	switch {
	case machineGiven && (action == "start" || action == "restart" || action == "stop" || action == "list"):
		code, err = c.onMachine(p.machine, argv)
	case action == "start":
		args := LaunchArgs{Name: p.name, Cwd: p.cwd, TimeoutS: int64(60), Workspace: workspace, Command: command,
			Lane: given}
		if p.readyOption.Given() {
			args.Ready = &p.ready
		}
		if p.timeoutOption.Given() {
			args.TimeoutS = p.timeoutS
		}
		if p.respawnOption.Given() {
			args.Respawn = p.respawn
		}
		code, err = c.Start(args)
	case action == "restart":
		code, err = c.Restart(p.name, workspace, given)
	case action == "stop":
		code = c.Stop(p.names)
	case action == "list":
		c.List()
	case action == "closed":
		if err := provider.Require(c.Stderr, c.Provider, shared.PaneStateHook, c.Prog+" closed", c.Prog); err != nil {
			var exit *shared.ExitError
			if errors.As(err, &exit) {
				return exit.Code
			}
			return c.failed(action, err)
		}
		err = c.Closed(p.pane, p.closedName, p.closedToken, p.closedTokenOption.Given())
	case action == "run":
		return c.NewRunner(p.name, p.token, command).Run()
	default:
		err = fail("no %s on %s", action, c.Provider.Name())
	}
	if err != nil {
		return c.failed(action, err)
	}
	return code
}

// failed says err as `<prog> <action>: <message>`: exit 1.
func (c *Core) failed(action string, err error) int {
	fmt.Fprintf(c.Stderr, "%s %s: %s\n", c.Prog, action, err.Error())
	return 1
}
