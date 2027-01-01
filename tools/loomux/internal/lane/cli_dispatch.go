package lane

// The dispatch of each command but send and wait (cli.py's plain_command and start_main).

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/internal/placement"
)

func errorsAs(err error, target any) bool { return errors.As(err, target) }

// dispatch runs one plain command: its exit code, or the LaneError (or ArgError) it raised.
func (p *parsed) dispatch(command string) (int, error) {
	if LauncherBackend == "" && contains(NeedsLauncherBackend, command) {
		return 0, FailCode(2, "%s", NoChoice())
	}
	switch command {
	case "start":
		return p.startMain(p.startArgs())
	case "reroute":
		return p.reroute()
	case "forwarded":
		return ForwardedMain(p.iface, RunArgv), nil
	case "remote":
		if !RetiredRemote(p.rest) {
			return RemoteMain(p.rest)
		}
		fmt.Fprintln(stdout, jsonvalue.Dump(jsonvalue.NewObject("error", "protocol", "protocol", RetiredProtocol)))
		return 0, nil
	}
	if command == "result" && p.noDeliver && Forwarded == nil { // an advisor's forwarded read only (#470)
		return 0, argError("--no-deliver is internal: only a forwarded read of an advisor lane takes it")
	}
	if (command == "read" || command == "result" || command == "put" || command == "brief" ||
		command == "checkpoints") && Forwarded == nil {
		lane := p.lane
		if command == "brief" {
			lane = p.brief.Lane
			if err := p.briefGroup(); err != nil { // argparse's: before the lane is looked up, here or there
				return 0, err
			}
		}
		record, err := CheckedLane(lane)
		if err != nil {
			return 0, err
		}
		if command == "brief" { // who may grant destructive git (#478), here or forwarded
			target := record
			if target == nil {
				target = readJSON(StatePath(lane, ".lane"))
			}
			if err := GrantAuthority(lane, target, record != nil, p.brief.GitGrant); err != nil {
				return 0, err
			}
		}
		if record != nil {
			return p.forwardLaneCommand(command, record)
		}
	}
	switch command {
	case "close":
		if p.closeArgs.TimeoutMin <= 0 {
			return 0, argError("--timeout-min must be positive")
		}
		return Close(p.closeArgs)
	case "status":
		return Status(p.all, p.asJSON), nil
	case "fetch":
		if Forwarded != nil {
			return FetchThere(p.fetch.Lane)
		}
		p.fetch.RepoGiven = p.fetchRepoOpt.Given()
		return Fetch(p.fetch)
	case "cleanup":
		if Forwarded != nil {
			return CleanupThere(p.cleanup.Lane)
		}
		p.cleanup.RepoGiven = p.cleanupRepoOpt.Given()
		return Cleanup(p.cleanup)
	case "prune":
		if math.IsInf(p.days, 0) || math.IsNaN(p.days) || p.days < 0 {
			return 0, argError("--days must be a finite number, not negative")
		}
		return PruneCommand(p.days, p.dryRun, p.asJSON, p.pruneRepo, p.pruneRepoOpt.Given())
	case "quota":
		p.quota.Hours, p.quota.Until = nil, nil
		if p.hoursOpt.Given() {
			p.quota.Hours = &p.hours
		}
		if p.untilOpt.Given() {
			p.quota.Until = &p.until
		}
		return 0, QuotaMain(p.quota)
	case "route":
		if p.piAliases {
			if p.routeRoleArg.Given() || p.routeSummary {
				return 0, argError("--pi-aliases takes no role and no --summary: the aliases are the table's [billing]")
			}
			return 0, PiAliasesMain()
		}
		if p.routeSummary {
			if p.asJSON {
				return 0, argError("--summary and --json exclude each other: --json already carries each role's class and about")
			}
			return 0, RouteSummary(p.role, p.routeRoleArg.Given())
		}
		return 0, RouteMain(p.role, p.routeRoleArg.Given(), p.asJSON)
	case "read":
		if p.linesOpt.Given() && p.lines <= 0 {
			return 0, argError("--lines must be positive")
		}
		return 0, ReadLane(p.lane, p.lines)
	case "result":
		if p.resultLines <= 0 {
			return 0, argError("--lines must be positive")
		}
		return 0, ShowResult(p.lane, p.file, p.resultLines, p.noDeliver || advisorReads())
	case "put":
		return 0, Put(p.lane, p.source, p.putName)
	case "checkpoints":
		return 0, ShowCheckpoints(p.lane, p.checkpointsKind, p.asJSON)
	case "brief":
		if err := p.briefChecks(); err != nil {
			return 0, err
		}
		return 0, Brief(p.brief)
	case "watch":
		p.watch.AsName = nil
		if p.asNameOpt.Given() {
			p.watch.AsName = &p.asName
		}
		return WatchMain(&p.watch)
	case "subscribe":
		p.subscribe.AsName = nil
		if p.subscribeAsOpt.Given() {
			p.subscribe.AsName = &p.asName
		}
		return SubscribeMain(&p.subscribe)
	case "locate":
		if p.locateStartCwd {
			return LocateStartCwd(p.locateOrigin, p.machine, p.asJSON)
		}
		return LocateMain(p.locateOrigin, p.machine, p.asJSON, p.locateProbe)
	case "clone":
		return CloneMain(p.clone)
	case "version":
		return VersionMain(p.machine, p.asJSON)
	case "env-files":
		return EnvFilesMain(p.envMachine)
	case "checkpoint":
		text, err := p.checkpointText()
		if err != nil {
			return 0, err
		}
		return 0, CheckpointCommand(pyStrip(text), p.checkpointKind)
	}
	return 0, fmt.Errorf("unknown command %s", command)
}

// advisorReads is whether the caller is an advisor lane (#470): what it reads is delivered to nobody (its
// coordinator is still told), here or forwarded.
func advisorReads() bool {
	if Forwarded != nil {
		return false // the caller's machine told by --no-deliver
	}
	lane, _ := CallerAdvisor(nil)
	return lane != ""
}

// briefGroup is brief's required group (--writes or --read-only), a usage error.
func (p *parsed) briefGroup() error {
	if !p.writesOpt.Given() && !p.readOnlyOpt.Given() {
		p.commands["brief"].PrintError("one of the arguments --writes --read-only is required")
		return &exitError{cliExitUsage}
	}
	return nil
}

// briefChecks are brief's own usage errors: its required group, an absolute --result.
func (p *parsed) briefChecks() error {
	if err := p.briefGroup(); err != nil {
		return err
	}
	if p.briefResultOpt.Given() && !filepath.IsAbs(p.brief.Result) {
		return argError("--result must be an absolute path on the lane's machine")
	}
	return nil
}

// checkpointText is checkpoint's text, from the command line or --file.
func (p *parsed) checkpointText() (string, error) {
	if p.textArg.Given() == p.fileOpt.Given() {
		return "", argError("checkpoint takes the text or --file PATH, exactly one of them")
	}
	text := p.text
	if p.fileOpt.Given() {
		data, err := os.ReadFile(expandUser(p.file))
		if err != nil {
			return "", argError("--file %s: %s", p.file, osErrorText(err))
		}
		decoded, err := decodeUTF8Sig(data)
		if err != nil {
			return "", argError("--file %s: %s", p.file, err.Error())
		}
		text = pyRstrip(decoded)
	}
	if pyStrip(text) == "" {
		return "", argError("the checkpoint text is empty")
	}
	return text, nil
}

// exitError is an exit status already explained on stderr.
type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("exit %d", e.code) }

const cliExitUsage = 2

// forwardLaneCommand is read, result, put or brief of a lane another machine runs: the same checks, then forwarded.
func (p *parsed) forwardLaneCommand(command string, record *jsonvalue.Object) (int, error) {
	switch command {
	case "read":
		if p.linesOpt.Given() && p.lines <= 0 {
			return 0, argError("--lines must be positive")
		}
		return ForwardRead(p.lane, record, p.lines)
	case "result":
		if p.resultLines <= 0 {
			return 0, argError("--lines must be positive")
		}
		return ForwardResultCommand(p.lane, record, p.file, p.resultLines, p.noDeliver || advisorReads())
	case "put":
		return ForwardPut(p.lane, record, p.source, p.putName)
	case "checkpoints":
		argv := []string{"checkpoints", p.lane}
		if p.checkpointsKind != "" {
			argv = append(argv, "--kind", p.checkpointsKind)
		}
		if p.asJSON {
			argv = append(argv, "--json")
		}
		return LaneCommand(p.lane, record, argv, nil, 0)
	}
	if p.briefResultOpt.Given() && !filepath.IsAbs(p.brief.Result) {
		return 0, argError("--result must be an absolute path on the lane's machine")
	}
	return ForwardBrief(p.brief, record)
}

// startArgs are start's parsed arguments.
func (p *parsed) startArgs() *StartArgs {
	args := p.start
	args.Kind, args.HasKind = p.kind, p.kindOpt.Given()
	args.Role, args.HasRole = p.role, p.roleOpt.Given()
	args.Model, args.HasModel = p.model, p.modelOpt.Given()
	args.Effort, args.HasEffort = p.effort, p.effortOpt.Given()
	args.PanelVendor, args.HasPanelVendor = p.panelVendor, p.panelVendorOpt.Given()
	if p.routeOpt.Given() {
		route := p.route
		args.Route = &route
	}
	if p.resumeOpt.Given() {
		resume := p.resume
		args.Resume = &resume
	}
	if p.baseOpt.Given() {
		base := p.base
		args.Base = &base
	}
	args.Workspace, args.Machine, args.WtBranch, args.Arch = p.workspace, p.machine, p.wtBranch, p.arch
	return &args
}

// startMain is `start` (and the start `reroute` runs): the remote pause, who may start lanes and how deep, the name
// and flags, the route plan, then the start here or forwarded to --machine.
func (p *parsed) startMain(args *StartArgs) (code int, failure error) {
	StartTouched = false
	defer func() {
		// A forwarded start refused before it made anything here (no session, worktree, pane or record) says so: its
		// caller may then start it elsewhere; an older target never says it, so its caller never does (#407).
		// A validation refusal (#650) is terminal instead: never `created: false`, so no caller moves it.
		if failure := asLane(failure); Forwarded != nil && ForwardResult != nil && failure != nil && failure.Terminal {
			ForwardResult.Set("terminal", true)
			return
		}
		if Forwarded != nil && ForwardResult != nil && (failure != nil || code != 0) && !StartTouched {
			ForwardResult.Set("created", false)
		}
	}()
	if err := panelStart(args); err != nil {
		return 0, err
	}
	if args.Machine != "" || Forwarded != nil {
		from := ""
		if Forwarded != nil {
			from = Forwarded.Machine()
		}
		if reason := StartRefusal(from, false); reason != "" {
			return 0, Fail("%s", reason)
		}
	}
	if err := codexOwn.unknown(); err != nil && args.Workspace == "" {
		return 0, err
	}
	if _, err := StartRole(nil, ""); err != nil {
		return 0, err
	}
	config := placement.Off()
	if Forwarded == nil { // this machine's placement table (#407); a forwarded start is never placed again
		var err error
		if config, err = PlacementConfig("nothing was started"); err != nil {
			return 0, err
		}
	}
	if args.Arch != "" {
		arch, ok := placement.NormalizeArch(args.Arch)
		if !ok {
			return 0, argError("--arch %s is not one of %s", jsonvalue.Quote(args.Arch),
				strings.Join(placement.Arches, ", "))
		}
		args.Arch = arch
	}
	if envelope := Forwarded; envelope != nil {
		if args.Machine != "" {
			return 0, Fail("a start forwarded from %s runs on this machine: --machine %s is refused here; nothing was "+
				"started", envelope.Machine(), args.Machine)
		}
		if err := ForwardedRoute(args, envelope); err != nil {
			return 0, err
		}
	}
	roled := Forwarded == nil && (args.Role != "" || args.HasRole)
	boundClass := func(class string) error { // a reroute's class, checked again after its close
		if args.BoundClass != "" && class != args.BoundClass {
			return Fail("role %s is of class %s now, not the class %s its lane started as: a reroute never restarts "+
				"a lane as another class; nothing was started", args.Role, orDefault(class, "none"), args.BoundClass)
		}
		return nil
	}
	classRead := ""
	if roled {
		class, err := ResolveClass(args.Role, "")
		if err != nil {
			return 0, err
		}
		if err := boundClass(class); err != nil {
			return 0, err
		}
		args.Class, classRead = class, class
	}
	if reason := OwnerFacingRefusal(args); reason != "" {
		return 0, Fail("%s", reason)
	}
	if reason := DepthRefusal(args.Name, args.Class); reason != "" {
		return 0, Fail("%s", reason)
	}
	if AsyncList() {
		how := "send as its own command (Claude Code: one run_in_background command per lane)"
		if rewakeHooked() {
			how = "send --no-wait (its events reach you by themselves)"
		}
		fmt.Fprintf(stderr, "%s start: warning: this runs as `... &` inside a compound shell command. start arms no "+
			"wait: once %s is up, send its prompt with %s %s, never `... &`.\n", Tool, args.Name, Tool, how)
	}
	if !LaneName.MatchString(args.Name) {
		return 0, argError("the name must match [a-z][a-z0-9_-]{0,31}")
	}
	if !args.HasKind && args.Role == "" {
		return 0, argError("--kind or --role is required")
	}
	args.RoutePlan = nil
	if Forwarded == nil {
		plan, err := Plan(&args.RoleArgs, "")
		if err != nil {
			return 0, err
		}
		args.RoutePlan = plan
		// Plan read the table again and set the class it found: the class every check above read, and a reroute's
		// bound class, or nothing is started (#651).
		if roled {
			if err := boundClass(args.Class); err != nil {
				return 0, err
			}
			if args.Class != classRead {
				return 0, Fail("role %s changed class while it was read (%s, then %s): run the command again; nothing "+
					"was started", args.Role, orDefault(classRead, "none"), orDefault(args.Class, "none"))
			}
		}
		kind, model := args.Kind, args.Model
		if plan != nil { // an explicit --model is on the primary; the table's own routes were checked at load
			kind, model = plan.Primary().Kind, plan.Primary().Model
		}
		if err := orchestratorRefusal("lane start "+args.Name, kind, model); err != nil {
			return 0, err
		}
	}
	if args.Resume != nil && !ValidSession(*args.Resume) {
		return 0, argError("--resume takes one session ID (or Pi session path): letters, digits and ._:@+=/~-, not " +
			"starting with -")
	}
	return StartPlaced(args, config)
}

// sendOrWait is send and wait: a refusal before anything is armed is told and exits 1.
func (p *parsed) sendOrWait(command string) (code int) {
	args := p.send
	args.Command = command
	args.AsName = nil
	if p.sendAsOpt[command].Given() {
		asName := p.asName
		args.AsName = &asName
	}
	if command == "send" {
		if p.sendTextArg.Given() {
			text := p.sendText
			args.Text = &text
		}
		if p.sendFileOpt.Given() {
			file := p.file
			args.TextFile = &file
		}
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			err, ok := recovered.(error)
			if !ok || asLane(err) == nil {
				panic(recovered)
			}
			fmt.Fprintf(stderr, "%s %s %s: %s\n", Tool, command, args.Lane, errText(err))
			code = 1
		}
	}()
	result, err := SendOrWait(&args)
	if err != nil {
		var arg *ArgError
		if errorsAs(err, &arg) {
			return p.usageError(arg.Message)
		}
		if asLane(err) == nil {
			panic(err)
		}
		fmt.Fprintf(stderr, "%s %s %s: %s\n", Tool, command, args.Lane, errText(err))
		return 1
	}
	return result
}

// RunArgv is a command forwarded here: parsed and run as `lane <argv>`, its exit code.
func RunArgv(argv []string) int {
	p := buildParser()
	if code, ok := p.top.Run(argv); !ok {
		return code
	}
	command := p.top.Chosen().Name()
	if command == "help" {
		return ShowHelp(p.topic)
	}
	if code, done := p.plainCommand(command); done {
		return code
	}
	return p.sendOrWait(command)
}
