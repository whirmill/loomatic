package lane

// The command line (cli.py): the parser, then each subcommand's own function.

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// NeedsLauncherBackend are the commands that act for the caller rather than on one lane's record: with no backend
// chosen they exit 2 before doing anything.
var NeedsLauncherBackend = []string{"start", "reroute"}

// RetiredProtocol is the remote protocol number a retired `lane remote` answers with.
const RetiredProtocol = 7

// RetiredRemoteOps are the ops of the retired remote protocol (none of them pause, resume or status).
var RetiredRemoteOps = map[string]bool{"version": true, "preflight": true, "stat": true, "result": true, "watch": true,
	"heavy": true, "origin": true, "fresh": true, "checkpoints": true, "record": true, "release": true,
	"close-mirror": true, "read": true, "seen": true, "dir": true, "put": true, "worktree": true, "job": true,
	"poll": true, "lanes": true, "status-batch": true, "session": true}

// GuardRetired is `lane guard`'s retirement text (mux_rex/lane.py).
const GuardRetired = "lane: `lane guard` is retired: Rex has no lane guard any more (docs/loomux.md). Stop a leftover " +
	"one with: loomux-service stop lane-guard"

// RetiredRemote is whether `remote <rest>` is a call of the retired remote protocol.
func RetiredRemote(rest []string) bool {
	return contains(rest, "--protocol") || (len(rest) > 0 && RetiredRemoteOps[rest[0]])
}

// floatValue is argparse's type=float.
func floatValue(text string) (float64, error) {
	number, err := shared.PyFloat(text)
	if err != nil {
		return 0, fmt.Errorf("invalid float value: %s", jsonvalue.Quote(text))
	}
	return number, nil
}

// parsed is the command line, every subcommand's arguments.
type parsed struct {
	top                                                                     *cli.Parser
	start                                                                   StartArgs
	kind, role, model, effort, resume, workspace, machine, wtBranch, base   string
	kindOpt, roleOpt, modelOpt, effortOpt, resumeOpt, workspaceOpt, baseOpt *cli.Option
	machineOpt, wtBranchOpt, routeOpt                                       *cli.Option
	route                                                                   int
	panelVendor                                                             string
	panelVendorOpt                                                          *cli.Option
	closeArgs                                                               CloseArgs
	lane, rerouteReason, file, source, putName, text, checkpointKind, topic string
	checkpointsKind                                                         string
	noDeliver                                                               bool
	rerouteRoute, lines                                                     int
	linesOpt, rerouteReasonOpt, rerouteRouteOpt, fileOpt, putNameOpt        *cli.Option
	textArg, routeRoleArg                                                   *cli.Positional
	all, asJSON, routeSummary                                               bool
	brief                                                                   BriefArgs
	briefResultOpt, branchOpt, forgeOpt, writesOpt, readOnlyOpt             *cli.Option
	watch                                                                   WatchArgs
	subscribe                                                               SubscribeArgs
	subscribeAsOpt                                                          *cli.Option
	asName                                                                  string
	asNameOpt                                                               *cli.Option
	days                                                                    float64
	dryRun                                                                  bool
	piAliases                                                               bool
	quota                                                                   QuotaArgs
	hours                                                                   float64
	until                                                                   string
	hoursOpt, untilOpt                                                      *cli.Option
	iface                                                                   int
	rest                                                                    []string
	send                                                                    SendArgs
	sendText                                                                string
	sendTextArg                                                             *cli.Positional
	sendFileOpt                                                             *cli.Option
	commands                                                                map[string]*cli.Parser
	resultLines                                                             int
	resultFileOpt                                                           *cli.Option
	sendAsOpt                                                               map[string]*cli.Option
	fetch                                                                   FetchArgs
	fetchRepoOpt                                                            *cli.Option
	cleanup                                                                 CleanupArgs
	cleanupRepoOpt                                                          *cli.Option
	pruneRepo                                                               string
	pruneRepoOpt                                                            *cli.Option
	locateOrigin                                                            string
	locateProbe                                                             bool
	arch                                                                    string
	locateStartCwd                                                          bool
	envMachine                                                              string
	clone                                                                   CloneArgs
}

// command adds a subcommand with its own text (CommandHelp) as the epilog of its --help.
func (p *parsed) command(name, help string, listed bool) *cli.Parser {
	var sub *cli.Parser
	if listed {
		sub = p.top.Command(name, help)
	} else {
		sub = p.top.CommandWithoutHelp(name)
	}
	text, ok := CommandHelp[name]
	if name == "checkpoint" {
		text, ok = Topics["checkpoints"], true
	}
	if ok {
		sub.Epilog = ToolWords(text)
	}
	sub.RawDescription = true
	p.commands[name] = sub
	return sub
}

// machineHelp is --machine's help, by the launcher's backend.
func machineHelp() string {
	text := "a saved Herdr machine (herdr machine list): start the lane there"
	switch LauncherBackend {
	case "rex":
		text = "a Rex host (rex hosts): start the lane on its Rex server"
	case "":
		text = "a Rex host (rex hosts) on Rex, a saved Herdr machine (herdr machine list) on Herdr: start the lane there"
	}
	return text + "; --cwd is a path on that machine"
}

// buildParser is `lane`'s parser.
func buildParser() *parsed {
	p := &parsed{commands: map[string]*cli.Parser{}, sendAsOpt: map[string]*cli.Option{}}
	usage := ToolWords(Usage)
	description, epilog, _ := strings.Cut(usage, "\n\n")
	top := cli.New(Tool, description)
	top.Epilog, top.RawDescription = epilog, true
	top.CommandDest, top.CommandMetavar = "command", "<command>"
	top.Stdout, top.Stderr = stdout, stderr
	p.top = top

	begin := p.command("start", "start a lane's root in its own tab", true)
	begin.Arg(&p.start.Name, "name", cli.One, "lane name: its branch slug, lowercase kebab, at most 32 characters")
	kinds := sortedStringKeys(Access)
	p.kindOpt = begin.String(&p.kind, "the harness (required without --role)", "--kind").Choices(kinds...)
	p.roleOpt = begin.String(&p.role, "take --kind, --model and --effort from this role's route in the routing table "+
		"(${XDG_CONFIG_HOME:-~/.config}/loomux/routing.toml; any [roles.<name>] there, `lane route --summary` "+
		"lists them, or coordinator or advisor); explicit --model/--effort win and pin it, an explicit "+
		"--kind must be the role's (coordinator or advisor without a route: explicit --kind, --model and --effort, all "+
		"three); it walks "+
		"the role's route chain, skipping an entry on a failed login check or a quota marker, always printed "+
		"(FALLBACK:)", "--role").Metavar("ROLE")
	p.routeOpt = begin.Int(&p.route, "with --role: start entry N of the role's route chain as it is (no walk)",
		"--route").Metavar("N")
	noFallback := begin.Flag(&p.start.NoFallback, "with --role: start entry 1 only, never walk the chain (a failed "+
		"entry 1 stops the start)", "--no-fallback")
	fallback := begin.Flag(&p.start.Fallback, "", "--fallback").Suppress()
	begin.Exclusive(p.routeOpt, noFallback, fallback)
	begin.String(&p.start.Cwd, "the lane's worktree", "--cwd").Required()
	p.modelOpt = begin.String(&p.model, "model to pass to the CLI (Pi: also needed for the login check)", "--model")
	p.effortOpt = begin.String(&p.effort, "reasoning effort (Codex model_reasoning_effort, Claude and agy --effort, "+
		"Pi --thinking)", "--effort")
	p.workspaceOpt = begin.String(&p.workspace, "a workspace's (Rex: session's) ID or unique label, recorded as its "+
		"ID; an unknown one is refused. Default: your own pane's workspace (with --machine: the workspace there "+
		"labeled like yours, created without focus when missing)", "--workspace")
	p.machineOpt = begin.String(&p.machine, machineHelp(), "--machine")
	local := begin.Flag(&p.start.Local, "start the lane on this machine, never placed on another one (#407; with "+
		"placement: when the work needs this machine's services, data or files)", "--local")
	begin.Flag(&p.start.OwnerFacing, "with --role coordinator, from a root, on this machine only: the lane answers to "+
		"the owner in its own pane (it asks and reports there), and you advise it: arm no wait on it, status warns of "+
		"nothing (lane help advisor)", "--owner-facing")
	begin.Exclusive(p.machineOpt, local)
	begin.String(&p.arch, "run only on a machine of this architecture (amd64 or arm64; x86_64 and aarch64 are read as "+
		"them): native, never emulated; refused when none is available (#407)", "--arch").Metavar("ARCH")
	begin.Flag(&p.start.Force, "start even when the target machine's lanes reach its lane cap (lane-heavy's lane "+
		"budget; recorded in the usage log); never lifts a taken name or worktree", "--force")
	p.wtBranchOpt = begin.String(&p.wtBranch, "--cwd is the repository: start in BRANCH's Worktrunk worktree there, "+
		"created when missing (wt switch [--create] --no-cd --no-hooks, on the lane's machine), tracking "+
		"origin/BRANCH when only origin has it", "--wt-branch").Metavar("BRANCH")
	p.baseOpt = begin.String(&p.base, "with --wt-branch: base of a new branch (default: wt's, the default branch); "+
		"refused when origin has the branch", "--base").Metavar("REF")
	p.resumeOpt = begin.String(&p.resume, "resume this harness session instead of a new one (claude --resume, pi "+
		"--session, codex resume, agy --conversation); the other flags come from this start", "--resume").
		Metavar("SESSION")
	begin.Append(&p.start.For, "with --role review (or another review-class role): the lanes whose work it reviews "+
		"(comma-separated, repeatable); their recorded model's vendor is an author's, and no route of an author's "+
		"vendor is taken", "--for").Metavar("LANE[,LANE...]")
	begin.Append(&p.start.Author, "with --role review (or another review-class role): the authors' vendors "+
		"(anthropic, google, openai, or another vendor's name; comma-separated, repeatable), e.g. the coordinator's "+
		"own work's; no route of theirs is taken", "--author").Metavar("VENDOR[,VENDOR...]")
	p.panelVendorOpt = begin.String(&p.panelVendor, "with --role review (or another review-class role), when the owner "+
		"asks for a reviewer of this vendor ("+strings.Join(KnownVendors, ", ")+"): a panel seat on that vendor's "+
		"subscription routes of the role's chain alone, an author's vendor too (then never the cross-vendor review); "+
		"here, on --machine or where placement puts it", "--panel-vendor").Metavar("VENDOR")
	begin.Flag(&p.start.ShareCwd, "with --wt-branch: allow another live lane in that worktree (read-only lanes; one "+
		"writer per worktree), else refused; without it a shared cwd only warns", "--share-cwd")

	p.closeArgs.TimeoutMin = CloseWaitMin
	end := p.command("close", "close accepted lanes", true)
	end.Args(&p.closeArgs.Names, "names", cli.Some, "")
	end.Flag(&p.closeArgs.Wait, "wait for a working lane to stop (an unknown one to reach idle, done or blocked), "+
		"then close it", "--wait")
	end.Flag(&p.closeArgs.Force, "close a working or unknown lane too, stopping its harness (with --cascade, its "+
		"lanes too; with --wait, once the wait times out); the usage log records it as forced", "--force")
	cli.Func(end, &p.closeArgs.TimeoutMin, floatValue, fmt.Sprintf("bound for --wait (default %d)", CloseWaitMin),
		"--timeout-min").Metavar("TIMEOUT_MIN")
	end.Flag(&p.closeArgs.Cascade, "a coordinator lane: close its own lanes first (else refused while it has any), "+
		"then it; one that does not close leaves it open", "--cascade")

	again := p.command("reroute", "restart a lane that hit its quota on its role's next route", true)
	again.Arg(&p.lane, "lane", cli.One, "")
	p.rerouteRouteOpt = again.Int(&p.rerouteRoute, "start entry N of its role's chain as it is (default: walk on "+
		"from the entry after the failed one)", "--route").Metavar("N")
	p.rerouteReasonOpt = again.String(&p.rerouteReason, "why, when its last outcome is no recorded quota or credit "+
		"failure (else refused)", "--reason").Metavar("TEXT")

	fetcher := p.command("fetch", "fast-forward a lane's branch here from its machine", true)
	fetcher.Arg(&p.fetch.Lane, "lane", cli.One, "a lane on another machine, running or closed (a left-behind record)")
	fetcher.String(&p.fetch.Branch, "the branch, when the lane name left several behind", "--branch").Metavar("B")
	fetcher.String(&p.fetch.Machine, "the machine, when its records are on several", "--machine").Metavar("M")
	fetcher.String(&p.fetch.Path, "the worktree path there, when its records name several", "--path").Metavar("P")
	p.fetchRepoOpt = fetcher.String(&p.fetch.Repo, "this machine's clone to fetch into (default: the current "+
		"directory's)", "--repo").Metavar("PATH")

	cleaner := p.command("cleanup", "remove a closed lane's left-behind worktree, losing nothing", true)
	cleaner.Arg(&p.cleanup.Lane, "lane", cli.One, "a closed lane with a left-behind record")
	cleaner.String(&p.cleanup.Branch, "the branch, when the lane name left several behind", "--branch").Metavar("B")
	cleaner.String(&p.cleanup.Machine, "the machine, when its records are on several", "--machine").Metavar("M")
	cleaner.String(&p.cleanup.Path, "the worktree path there, when its records name several", "--path").Metavar("P")
	p.cleanupRepoOpt = cleaner.String(&p.cleanup.Repo, "this machine's clone that must hold the branch's commits "+
		"(default: the current directory's)", "--repo").Metavar("PATH")
	archiveEnv := cleaner.Flag(&p.cleanup.ArchiveEnv, "archive its diverged development .env files there first "+
		"(wt-env archive)", "--archive-env")
	discardEnv := cleaner.Flag(&p.cleanup.DiscardEnv, "drop its diverged .env files with the worktree (they are lost)",
		"--discard-env")
	cleaner.Exclusive(archiveEnv, discardEnv)
	cleaner.String(&p.cleanup.DropIntent, "drop this machine's retained-checkout intent ID of the lane, after checking "+
		"its worktree (#651; the worktree itself is left as it is)", "--drop-intent").Metavar("ID")

	listing := p.command("status", "name your own pane, list your lanes and what needs you", true)
	listing.Flag(&p.all, "every recorded lane, not only yours (and your workspace's orphans)", "--all")
	listing.Flag(&p.asJSON, "print the rows as JSON", "--json")

	reader := p.command("read", "print the lane's recent screen, read on the lane's machine", true)
	reader.Arg(&p.lane, "lane", cli.One, "lane name (or pane ID)")
	p.linesOpt = reader.Int(&p.lines, "last N lines (default: the lane's multiplexer's)", "--lines").Metavar("N")

	shown := p.command("result", "print the lane's result file, read on the lane's machine", true)
	shown.Arg(&p.lane, "lane", cli.One, "")
	p.fileOpt = shown.String(&p.file, "another file there (default: the recorded one)", "--file").Metavar("PATH")
	p.resultLines = ResultLines
	p.resultFileOpt = p.fileOpt
	shown.Int(&p.resultLines, fmt.Sprintf("last N lines (default %d)", ResultLines), "--lines").Metavar("N")
	shown.Flag(&p.noDeliver, "", "--no-deliver").Suppress() // an advisor's read, forwarded: nothing delivered (#470)

	copier := p.command("put", "copy a local file into the lane's directory on its machine", true)
	copier.Arg(&p.lane, "lane", cli.One, "")
	copier.Arg(&p.source, "source", cli.One, "a file on this machine")
	p.putNameOpt = copier.String(&p.putName, "file name there (default: the source's)", "--name")

	briefer := p.command("brief", "write the lane's assignment: task plus standing lane rules", true)
	briefer.Arg(&p.brief.Lane, "lane", cli.One, "")
	briefer.String(&p.brief.Task, "your text, with sections headed Objective and Acceptance (a path on this machine)",
		"--task").Required().Metavar("FILE")
	p.writesOpt = briefer.Append(&p.brief.Writes, "a path, app or system the lane may change (repeatable)",
		"--writes").Metavar("WHAT")
	p.readOnlyOpt = briefer.Flag(&p.brief.ReadOnly, "the lane changes nothing but its result file", "--read-only")
	briefer.Exclusive(p.writesOpt, p.readOnlyOpt)
	p.branchOpt = briefer.String(&p.brief.Branch, "default: the --wt-branch of start, else the local cwd's branch",
		"--branch")
	briefer.Append(&p.brief.Skill, "a skill to load (repeatable)", "--skill").Metavar("NAME")
	briefer.Append(&p.brief.Check, "a check to run (repeatable)", "--check").Metavar("COMMAND")
	briefer.Append(&p.brief.Service, "a shared or rate-limited service and how this lane may use it (repeatable)",
		"--service").Metavar("RULE")
	p.forgeOpt = briefer.String(&p.brief.Forge, "the Git and forge authority it carries", "--forge").Metavar("TEXT")
	briefer.Append(&p.brief.GitGrant, gitGrantHelp, "--git-grant").Choices(shared.GitForms...).Metavar("FORM")
	p.briefResultOpt = briefer.String(&p.brief.Result, "absolute result path on the lane's machine (default: a new "+
		"one in its directory)", "--result").Metavar("PATH")
	requiredGroup(briefer, "[--writes WHAT | --read-only]", "(--writes WHAT | --read-only)")

	p.watch.TimeoutMin = 60
	watcher := p.command("watch", "wait on several lanes: the first event of any, at once", true)
	watcher.Args(&p.watch.Lanes, "lanes", cli.Any, "the lanes (or --mine)")
	watcher.Flag(&p.watch.Mine, "every open lane whose coordinator is your pane, here and on other machines, the "+
		"lanes you start or first send to while it runs included, the closed ones dropped (one watch per "+
		"coordinator: send to its lanes with --no-wait)", "--mine")
	cli.Func(watcher, &p.watch.TimeoutMin, floatValue, "bound (default 60)", "--timeout-min").Metavar("TIMEOUT_MIN")
	p.asNameOpt = watcher.String(&p.asName, "who reads the outcomes, outside a pane (default: your pane, else "+
		"\"default\")", "--as").Metavar("NAME")
	watchForeground := watcher.Flag(&p.watch.Foreground, "wait here (implied in Claude Code)", "--foreground")
	watchThread := watcher.String(&p.watch.Thread, "Codex thread to wake (default CODEX_THREAD_ID)", "--thread")
	watcher.Exclusive(watchForeground, watchThread)

	// `lane subscribe --mine` (#550), hidden from `lane help` because only the harness adapters and contracts start it
	// (docs/orchestration.md).
	listener := p.command("subscribe", "", false)
	listener.Flag(&p.subscribe.Mine, "every open lane whose coordinator is your pane (required: it takes no lane names)",
		"--mine")
	listener.Flag(&p.subscribe.JSON, "one JSON object per line instead of a text line", "--json")
	listener.Flag(&p.subscribe.Agy, "push each event to the agy conversation the environment names (agy agentapi "+
		"send-message) instead of writing it; alone, ensure the one lane start keeps for it", "--agy")
	listener.Int(&p.subscribe.ConsumerPID, "the process that gets its events, when that is not its parent (an adapter "+
		"that starts it detached): it ends with that process", "--consumer-pid").Metavar("PID")
	listener.String(&p.subscribe.CodexThread, "push each event to this Codex thread (codex queue) instead of writing it",
		"--codex-thread").Metavar("THREAD")
	listener.String(&p.subscribe.Generation, "the start that recorded this listener's supervisor: it runs only while "+
		"that is the pane's current one", "--generation").Metavar("ID")
	listener.Flag(&p.subscribe.Supervise, "keep that Codex or agy listener running (what lane start runs, detached)",
		"--supervise")
	p.subscribeAsOpt = listener.String(&p.asName, "your own pane, checked: a listener for another caller's is refused",
		"--as").Metavar("PANE")

	p.checkpointKind = CheckpointKinds[0]
	mark := p.command("checkpoint", "from a lane's own pane: wake its coordinator's armed wait", true)
	p.textArg = mark.Arg(&p.text, "text", cli.Optional, "what the coordinator should know or decide (or --file)")
	p.fileOpt2(mark)
	mark.String(&p.checkpointKind, "summary (default: news a watch may batch), question (the coordinator must "+
		"decide; you go on) or alert (something broke or is at risk): a question or an alert wakes every watch at "+
		"once; decision and message (an advisor lane's only, with alert: the owner's words or request, quoted)", "--kind").
		Choices(CheckpointKinds...)

	logged := p.command("checkpoints", "print a lane's checkpoint log, read on the lane's machine", true)
	logged.Arg(&p.lane, "lane", cli.One, "")
	logged.String(&p.checkpointsKind, "only the checkpoints of this kind", "--kind").Choices(CheckpointKinds...)
	logged.Flag(&p.asJSON, "print the checkpoints as JSON", "--json")

	p.days = PruneDays
	pruner := p.command("prune", "remove this machine's closed-lane archives older than N days", true)
	cli.Func(pruner, &p.days, floatValue, fmt.Sprintf("remove the archives closed more than N days ago (default %s)",
		jsonvalue.FormatG(PruneDays)), "--days").Metavar("N")
	pruner.Flag(&p.dryRun, "only list each archive and whether it would go", "--dry-run")
	pruner.Flag(&p.asJSON, "print the rows as JSON", "--json")
	p.pruneRepoOpt = pruner.String(&p.pruneRepo, "the clone whose private refs (refs/loomatic/bundles/*, "+
		"refs/loomatic/tmp/*) a killed start left are swept (default: the current directory's, if any)", "--repo").
		Metavar("PATH")

	routes := p.command("route", "show each role's route chain and the entry a start takes now", true)
	p.routeRoleArg = routes.Arg(&p.role, "role", cli.Optional, "one role (default: every role in the table, listed first with its "+
		"class and about)")
	routes.Flag(&p.asJSON, "print the chains as JSON", "--json")
	routes.Flag(&p.piAliases, "print only [billing.pi_aliases] as JSON, [billing] alone checked (Pi's one reader of "+
		"the aliases, #644)", "--pi-aliases")
	routes.Flag(&p.routeSummary, "only the roles, grouped by class, each with its about (with ROLE: its line)", "--summary")

	quotas := p.command("quota", "list, mark or clear the quota markers start --role skips", true)
	quotas.Arg(&p.quota.Action, "action", cli.Optional, "default: list (read-only)").Choices("list", "mark", "clear")
	quotas.Arg(&p.quota.Target, "target", cli.Optional, "a role (its primary route in the routing table) or a key "+
		"<kind>[/<model>]; clear without one clears every marker").Metavar("ROLE|KEY")
	p.hoursOpt = cli.Func(quotas, &p.hours, floatValue, "mark: how long, up to 840 (35 days; default "+
		"LANE_QUOTA_HOURS, 5)", "--hours").Metavar("N")
	p.untilOpt = quotas.String(&p.until, "mark: until this ISO time (local without an offset)", "--until").
		Metavar("TIME")
	quotas.Flag(&p.quota.UntilCleared, "mark: until quota clear lifts it", "--until-cleared")
	quotas.Flag(&p.quota.JSON, "list: print the markers as JSON", "--json")

	locator := p.command("locate", "find a repository's clone by its origin, here or on a machine", true)
	locator.Arg(&p.locateOrigin, "origin", cli.One, "a remote URL, host/owner/repo or the path of a checkout here")
	locator.String(&p.machine, "a saved machine (loomux hosts): look there", "--machine")
	locator.Flag(&p.asJSON, "print the machine, origin, sources root and paths as JSON", "--json")
	locator.Flag(&p.locateProbe, "with --json: add the machine's health (architecture, cores, load, memory) and the "+
		"development .env file names of the one clone (names only), as placement asks (#407)", "--probe")
	locator.Flag(&p.locateStartCwd, "", "--start-cwd").Suppress() // a base bundle's question (bundleTargetWhy)

	p.clone.TimeoutMin = CloneTimeoutMin
	cloner := p.command("clone", "make a repository's missing clone on a saved machine", true)
	cloner.Arg(&p.clone.Origin, "origin", cli.One, "a remote URL, host/owner/repo or the path of a checkout here (the "+
		"clone URL and forge remotes come from this machine's clone)")
	cloner.String(&p.clone.Machine, "the saved machine (loomux hosts) to clone on", "--machine")
	cli.Func(cloner, &p.clone.TimeoutMin, floatValue, fmt.Sprintf("bound for the clone, its LFS objects and "+
		"submodules (default %s)", jsonvalue.FormatG(CloneTimeoutMin)), "--timeout-min").Metavar("TIMEOUT_MIN")
	cloner.Flag(&p.clone.JSON, "print the outcome as JSON", "--json")
	cloner.Append(&p.clone.Remotes, "", "--with-remote").Suppress()

	// Out of the top index (its line budget): the synopsis of `lane help all` and `lane version --help` show it.
	versioned := p.command("version", "", false)
	versioned.String(&p.machine, "a saved machine (loomux hosts): ask its lane", "--machine")
	versioned.Flag(&p.asJSON, "print machine, interface and features as JSON", "--json")

	topic := p.command("help", "what several commands share, by topic", true)
	topic.Arg(&p.topic, "topic", cli.Optional, "").Choices(append(append([]string{}, TopicsOrder...), "all")...)

	// wt-env push and status's transport (#411): unlisted, the request on stdin, never words.
	envFiles := p.command("env-files", "", false)
	envFiles.String(&p.envMachine, "", "--machine")

	inner := p.command("forwarded", "", false)
	inner.Int(&p.iface, "", "--interface").Required()

	remote := p.command("remote", "pause or resume new remote lanes on this machine (a cutover)", true)
	remote.Args(&p.rest, "rest", cli.Remainder, "").Metavar("pause [REASON] | resume | status [--json]")

	for _, name := range []string{"send", "wait"} {
		help := "wait for a lane to settle or to finish its result file"
		if name == "send" {
			help = "submit a prompt or reply, then wait"
		}
		command := p.command(name, help, true)
		command.Arg(&p.send.Lane, "lane", cli.One, "lane name (or pane ID)")
		if name == "send" {
			p.sendTextArg = command.Arg(&p.sendText, "text", cli.Optional, "prompt or reply to submit (or --file)")
			p.sendFileOpt = command.String(&p.file, "submit this file's text instead (a path on this machine): no "+
				"shell quoting", "--file").Metavar("PATH")
			command.Flag(&p.send.Brief, fmt.Sprintf("submit the kickoff prompt of the brief `%s brief` wrote and wait "+
				"on its result file", Tool), "--brief")
			command.Flag(&p.send.NoWait, "submit only: arm no wait and leave an armed wait running", "--no-wait")
			command.Flag(&p.send.NewResult, "allocate a new result file in the lane's directory on its machine, name "+
				"it in the prompt and wait on it", "--new-result")
		}
		p.send.TimeoutMin = 60
		cli.Func(command, &p.send.TimeoutMin, floatValue, "bound for the wait (default 60)", "--timeout-min").
			Metavar("TIMEOUT_MIN")
		command.Flag(&p.send.CloseOnDone, "with a result file (its assignment's): close the lane after RESULT: done "+
			"once it is idle, never after BLOCKED", "--close-on-done")
		foreground := command.Flag(&p.send.Foreground, "wait here and print the outcome (Pi; implied in Claude Code)",
			"--foreground")
		thread := command.String(&p.send.Thread, "Codex thread to wake (default CODEX_THREAD_ID)", "--thread")
		command.Exclusive(foreground, thread)
		command.Flag(&p.send.NoDetach, "", "--no-detach").Suppress()
		p.sendAsOpt[name] = command.String(&p.asName, "who reads the outcome, outside a pane (default: your pane, else \"default\"): "+
			"each caller gets each outcome once", "--as").Metavar("NAME")
	}
	return p
}

// fileOpt2 is checkpoint's --file.
func (p *parsed) fileOpt2(mark *cli.Parser) {
	p.fileOpt = mark.String(&p.file, "take the text from this file", "--file").Metavar("PATH")
}

// requiredGroup shows a required mutually exclusive group in parentheses in the usage (argparse's required=True
// group); main checks that one of its options was given.
func requiredGroup(parser *cli.Parser, optional, required string) {
	usage := strings.TrimSuffix(strings.TrimPrefix(parser.FormatUsage(), "usage: "), "\n")
	parser.Usage = strings.Replace(usage, optional, required, 1)
}

// ShowHelp is `lane help [topic]`.
func ShowHelp(topic string) int {
	switch topic {
	case "all":
		fmt.Fprintln(stdout, pyStrip(ToolWords(Usage)))
		fmt.Fprintf(stdout, "\n%s\n", pyRstrip(ToolWords(Synopsis)))
		for _, name := range CommandHelpOrder {
			fmt.Fprintf(stdout, "\n== %s %s\n\n%s\n", Tool, name, ToolWords(CommandHelp[name]))
		}
		for _, name := range TopicsOrder {
			fmt.Fprintf(stdout, "\n== %s\n\n%s\n", name, ToolWords(Topics[name]))
		}
	case "":
		fmt.Fprintf(stdout, "%s help <topic>: %s, all. A command's rules: %s <command> --help.\n", Tool,
			strings.Join(TopicsOrder, ", "), Tool)
	default:
		fmt.Fprintln(stdout, ToolWords(Topics[topic]))
	}
	return 0
}

// Main is `lane`'s command line with backend for new lanes ("" for none chosen: only the commands keyed by a lane
// record run); `guard` prints its retirement and exits 2 (mux_dispatch.core.run_lane).
// brokenPipes makes a write to a closed pipe an EPIPE error here, never the end of this process, as Python ignores
// SIGPIPE (a foreground outcome nobody reads is then recorded as not delivered); handled, not ignored, so the
// commands this process starts get the default disposition back at exec.
var brokenPipes sync.Once

// handleBrokenPipes installs that handler once per process (a test calls it before a synctest bubble: the process's
// first signal.Notify starts the runtime's signal goroutine, which must not belong to a bubble).
func handleBrokenPipes() {
	brokenPipes.Do(func() { signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE) })
}

func Main(argv []string, backend string) int {
	handleBrokenPipes()
	resetCtx()
	LauncherBackend, Tool = backend, "lane"
	commandWords = append([]string{Tool}, argv...)
	if len(argv) > 0 && argv[0] == "guard" {
		fmt.Fprintln(stderr, GuardRetired)
		return 2
	}
	if len(argv) > 0 && argv[0] == StopGuardCommand { // a harness's Stop hook (#556, #557): before any check that refuses or
		// asks the multiplexer (AdvisorRefusal)
		return StopGuardMain(argv[1:])
	}
	if len(argv) > 0 && argv[0] == RewakeCommand { // Claude Code's asyncRewake hook (#587): as above, and no usage error's exit 2
		return RewakeMain(argv[1:])
	}
	if err := loadConfig(); err != nil { // Python's import-time ValueError: its traceback ends with this line
		fmt.Fprintln(stderr, err)
		return 1
	}
	if len(argv) > 0 && argv[0] == "allow" {
		fmt.Fprintf(stderr, "%s allow: retired with the lane authority guard (#167): lanes hold no capabilities.\n", Tool)
		return 2
	}
	p := buildParser()
	if code, ok := p.top.Run(argv); !ok {
		return code
	}
	command := p.top.Chosen().Name()
	if command == "help" {
		return ShowHelp(p.topic)
	}
	callerPane(command, command == SubscribeCommand && (p.subscribe.CodexThread != "" || p.subscribe.Agy && p.subscribe.ConsumerPID != 0), seconds(codexPaneS))
	if refusal := AdvisorRefusal(command); refusal != "" {
		fmt.Fprintf(stderr, "%s %s: %s\n", Tool, command, refusal)
		return 1
	}
	if code, done := p.plainCommand(command); done {
		return code
	}
	return p.sendOrWait(command)
}

// AdvisorCommands are the commands an advisor lane runs (#470): lane's read commands and checkpoint.
var AdvisorCommands = []string{"status", "read", "result", "checkpoints", "route", "locate", "help", "checkpoint"}

// AdvisorRefusal is why command is refused in the caller's pane ("" when it is not): inside an advisor lane (class
// advise, CallerAdvisor) only AdvisorCommands run. A role check like StartRole's, no
// boundary: an advisor pulls what it reads and drives nothing.
func AdvisorRefusal(command string) string {
	if contains(AdvisorCommands, command) {
		return ""
	}
	lane, _ := CallerAdvisor(nil)
	if lane == "" {
		return ""
	}
	return fmt.Sprintf("refused inside advisor lane %s (class %s): an advisor runs only lane's read commands (%s) "+
		"and checkpoint (a decision, a message the owner asked for or an alert); it arms no wait or watch and drives no lane; nothing was done",
		lane, ClassAdvise, strings.Join(AdvisorCommands[:len(AdvisorCommands)-1], ", "))
}

// usageError prints a parser.error of the top parser: exit 2.
func (p *parsed) usageError(message string) int {
	p.top.PrintError(message)
	return cli.ExitUsage
}

// laneFailure is a caught LaneError: `lane <command>: <error>` and its exit code; a forwarded command's trailer
// learns a login or startup-quota refusal.
func (p *parsed) laneFailure(command string, err error) int {
	var arg *ArgError
	if errorsAs(err, &arg) {
		return p.usageError(arg.Message)
	}
	var exit *exitError
	if errorsAs(err, &exit) {
		return exit.code
	}
	failure := asLane(err)
	if failure == nil {
		panic(err)
	}
	fmt.Fprintf(stderr, "%s %s: %s\n", Tool, command, failure.Message)
	if ForwardResult != nil && failure.Kind == loginFailedErr {
		ForwardResult.Set("login_failed", true)
	}
	if ForwardResult != nil && failure.Kind == startupQuotaErr {
		ForwardResult.Set("startup_quota", failure.Reason)
	}
	return failure.Code
}

// plainCommand runs every command but send and wait: (its exit code, true); (0, false) for those two.
func (p *parsed) plainCommand(command string) (code int, done bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err, ok := recovered.(error)
			if !ok || (asLane(err) == nil && !isArgError(err)) {
				panic(recovered)
			}
			code, done = p.laneFailure(command, err), true
		}
	}()
	if command == "send" || command == "wait" {
		return 0, false
	}
	code, err := p.dispatch(command)
	if err != nil {
		return p.laneFailure(command, err), true
	}
	return code, true
}

func isArgError(err error) bool {
	var arg *ArgError
	return errorsAs(err, &arg)
}
