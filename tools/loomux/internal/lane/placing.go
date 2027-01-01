package lane

// Placement (#407): where `lane start` runs a review-, read- or write-class lane, this machine or a saved one of the
// [placement] table, by the lanes counted here per weight, skipping a machine in distress (the brake), of another
// architecture (--arch) or whose clone lacks the development .env files the primary checkout here has. It only chooses
// the machine: the route, model, harness and billing are the start's, and this machine's [billing] is checked before
// anything is forwarded. A start that stays here makes no SSH call. A writer's --base origin lacks travels in a bundle
// from its --cwd clone here; its branch comes back with `lane fetch`.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/clones"
	"github.com/whirmill/loomatic/internal/envfiles"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/internal/placement"
	"github.com/whirmill/loomatic/tools/loomux/internal/heavy"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// HeldMissingSecrets is a PLACEMENT record's `held` when a start stayed here because a candidate's clone lacks
// development .env files this machine's primary checkout has: `lane status` counts them per repository and role.
const HeldMissingSecrets = "missing-secrets"

// Placement reasons, a PLACEMENT record's `reason`.
const (
	placedStaysHere     = "stays-here"      // a start placement never moves (no SSH)
	placedBalanced      = "balanced"        // the first eligible machine of the weighted order
	placedAllInDistress = "all-in-distress" // every eligible machine in distress: the weighted order decided
	placedHolder        = "holder"          // the machine holding the branch
	placedFallback      = "fallback"        // nothing was created on the chosen machine: started here
)

// PlacementProbeS bounds one placement probe of a saved machine (its SSH connection, locate and health together).
func PlacementProbeS() float64 { return shared.ConstantFloat("mux_lane.placing.PROBE_S", 20.0) }

// placingToken names this process's placement reservation: its own start adopts it (Duplicate skips it).
var placingToken string

// placedFallbackError is a placed start whose forwarded attempt created nothing there: it starts here instead.
type placedFallbackError struct{ why string }

func (e *placedFallbackError) Error() string { return e.why }

// MachineHealth is this machine's health: architecture, cores, 1-minute load and memory (the test kit's
// mux_lane.placing.HEALTH names a JSON file instead, relative to the home).
func MachineHealth() placement.Health {
	if file := shared.ConstantString("mux_lane.placing.HEALTH", ""); file != "" {
		if !filepath.IsAbs(file) {
			home, _ := os.UserHomeDir()
			file = filepath.Join(home, file)
		}
		var health placement.Health
		if data, err := os.ReadFile(file); err == nil && json.Unmarshal(data, &health) == nil {
			return health
		}
	}
	health := placement.Health{OS: runtime.GOOS, Arch: nativeArch(), Cores: heavy.Cores(), Load1: heavy.LoadAverage()[0]}
	health.MemoryPressure, health.MemAvailablePct = memoryHealth()
	return health
}

func healthObject(health placement.Health) *jsonvalue.Object {
	object := jsonvalue.NewObject("os", health.OS, "arch", health.Arch, "cores", health.Cores, "load1",
		jsonvalue.Round(health.Load1, 2), "mem_available_pct", nil, "memory_pressure", nil)
	if health.MemAvailablePct != nil {
		object.Set("mem_available_pct", jsonvalue.Round(*health.MemAvailablePct, 1))
	}
	if health.MemoryPressure != nil {
		object.Set("memory_pressure", *health.MemoryPressure)
	}
	return object
}

func healthOf(object *jsonvalue.Object) placement.Health {
	health := placement.Health{OS: object.Str("os"), Arch: object.Str("arch"), Load1: floatOf(object.Value("load1"))}
	if cores, ok := exactInt(object.Value("cores")); ok {
		health.Cores = int(cores)
	}
	// a decoded JSON number (jsonvalue.Number), whole or not: Linux's mem_available_pct
	if value, ok := jsonvalue.Float(object.Value("mem_available_pct")); ok {
		health.MemAvailablePct = &value
	}
	if value, ok := exactInt(object.Value("memory_pressure")); ok {
		level := int(value)
		health.MemoryPressure = &level
	}
	return health
}

// EnvFileNames are the development .env files of the checkout at dir (gitignored, untracked, no template, staging or
// production file): their paths only, never a byte of them.
func EnvFileNames(dir string) ([]string, error) {
	files, err := envfiles.Candidates(envGit, dir)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, file := range files {
		if file.Name.Selected() {
			names = append(names, file.Path)
		}
	}
	return names, nil
}

// probeObject is `locate --probe`'s answer: this machine's health, and the development .env file names of the one
// clone (nil when there is not exactly one, or they cannot be listed: never guessed).
func probeObject(location *CloneLocation) *jsonvalue.Object {
	object := jsonvalue.NewObject("health", healthObject(MachineHealth()), "env_files", nil)
	if path := location.Path(); path != "" {
		if names, err := EnvFileNames(path); err == nil {
			object.Set("env_files", stringsAny(names))
		} else {
			object.Set("env_error", cut(errText(err), 200))
		}
	}
	return object
}

// probe is a saved machine's answer to a placement: its one clone of origin, its health and that clone's env files.
type probe struct {
	target   Target
	location *CloneLocation
	health   placement.Health
	envFiles []string
	envKnown bool
}

// probeMachine asks a saved machine, bounded by PlacementProbeS: an error when it cannot be asked (never a guess).
func probeMachine(label, origin string) (*probe, error) {
	target, err := Resolve(label)
	if err != nil {
		return nil, err
	}
	command := NewCommand("locate", "--json", "--probe", "--", origin)
	command.Interface = min(ForwardInterface(), ProbeInterface)
	answer, err := Call(target, command, CallOptions{Timeout: PlacementProbeS()})
	if err != nil {
		return nil, err
	}
	if err := olderTarget(target, answer, "locate"); err != nil {
		return nil, err
	}
	found, _ := answer.Trailer.Value("clones").(*jsonvalue.Object)
	probed, _ := answer.Trailer.Value("probe").(*jsonvalue.Object)
	if found == nil || probed == nil {
		return nil, Fail("the lane on %s answered no probe (exit %d: %s): sync the mux component there", label,
			answer.Code, orDefault(LastError(answer), "no answer"))
	}
	result := &probe{target: target, location: &CloneLocation{Machine: target.Label, Origin: origin,
		Root: found.Str("root")}}
	items, _ := jsonvalue.List(found.Value("paths"))
	for _, item := range items {
		if path, ok := item.(string); ok {
			result.location.Paths = append(result.location.Paths, path)
		}
	}
	if health, ok := probed.Value("health").(*jsonvalue.Object); ok {
		result.health = healthOf(health)
	}
	if names, ok := jsonvalue.List(probed.Value("env_files")); ok {
		result.envKnown = true
		for _, item := range names {
			if name, ok := item.(string); ok {
				result.envFiles = append(result.envFiles, name)
			}
		}
	}
	return result, nil
}

// stayHere is why a start is never placed ("" when it may be): it then runs here, as without placement, with no SSH.
func stayHere(args *StartArgs, config *placement.Config) string {
	switch {
	case !config.Enabled():
		return "placement off"
	case args.Local:
		return "--local"
	case args.Class == ClassCoordinate:
		return "role class " + ClassCoordinate
	case args.Class == ClassAdvise: // the owner talks to it here (#470): placed only with --machine
		return "role class advise"
	case args.Class == "":
		return "no role: review, read and write classes are placed"
	case args.Class != ClassReview && args.Class != ClassRead && args.Class != ClassWrite:
		return "role class " + args.Class + ": review, read and write classes are placed"
	case args.WtBranch == "":
		return "no --wt-branch"
	case args.Resume != nil:
		return "--resume"
	case args.Workspace != "":
		return "--workspace"
	case Paused() != nil:
		return "remote starts paused here (lane remote pause)"
	}
	return ""
}

// showRef is whether ref exists in repo.
func showRef(repo, ref string) bool {
	code, _, _, err := runText([]string{"git", "-C", repo, "show-ref", "--verify", "--quiet", ref}, 30*time.Second, nil)
	return err == nil && code == 0
}

// originBase is the --base a placed start sends, or why its base is not on origin (it then stays here, or a writer's
// travels in a bundle: placedBase): origin/<ref> as given (fetched there), another ref as the commit it names here when
// origin's branches known here contain it; none when the branch is new from the default branch or is origin's.
func originBase(repo string, base *string) (*string, string) {
	if base == nil || *base == "" || strings.HasPrefix(*base, "origin/") {
		return base, ""
	}
	commit := commitOf(repo, *base)
	if commit == "" {
		return nil, "--base " + *base + " names no commit here"
	}
	code, out, _, err := runText([]string{"git", "-C", repo, "for-each-ref", "--count=1", "--contains", commit,
		"--format=%(refname)", "refs/remotes/origin/"}, 30*time.Second, nil)
	if err != nil || code != 0 || strings.TrimSpace(out) == "" {
		return nil, "--base " + *base + " is not on origin"
	}
	return &commit, ""
}

// placedBase is the --base a placed start sends, whether it needs a bundle, or why the start stays here: a base on
// origin as originBase sends it; a writer's base origin lacks travels in a bundle of its --cwd clone here (#407:
// placedBundle, made only once a saved machine is about to be asked); a review or ops lane's stays here.
func placedBase(repo string, args *StartArgs) (*string, bool, string) {
	base, why := originBase(repo, args.Base)
	if why == "" {
		return base, false, ""
	}
	if commitOf(repo, *args.Base) == "" { // no commit here: nothing to send
		return nil, false, why
	}
	if args.Class != ClassWrite {
		return nil, false, why + ": a review or ops lane's base travels only from origin"
	}
	return nil, true, ""
}

// placedBundle is a placed writer's --base bundle of its --cwd clone here and the commit it sends, or why it stays
// here: made once, right before the first saved machine is asked, never when this machine takes the start first; a
// base that cannot travel keeps the start here, never a refusal, and asks no saved machine.
func placedBundle(repo string, args *StartArgs) (*string, *BaseBundle, string) {
	base, why := originBase(repo, args.Base)
	if why == "" { // on origin since (a push meanwhile): sent as origin has it
		return base, nil, ""
	}
	bundle, _, cannot := baseBundle(repo, args.WtBranch, *args.Base)
	if cannot != "" {
		return nil, nil, why + " and cannot travel in a bundle: " + cannot
	}
	if bundle == nil {
		return nil, nil, why
	}
	return &bundle.Commit, bundle, ""
}

// holderOf is the machine holding branch of origin for another start than lane, read from branchHolders: the one
// source of what holds a branch (#407), the same one a start's own refusal (LeftBehindHolder) and its target's (the
// holders it carries) read. A left-behind record, a lane (a pointer, or a lane here), a pending pointer or a start in
// flight; one whose repository this machine cannot tell holds it too (fail closed: it may be this one). machine "" is
// this one; inFlight for a start still on its way (its machine may yet change: never a place to send another start
// to), which wins over a settled holder; ok false for none.
func holderOf(lane, origin, branch string) (machine, who string, inFlight, ok bool) {
	if branch == "" || origin == "" {
		return "", "", false, false
	}
	self := ThisMachine()
	var settled *jsonvalue.Object
	for _, found := range branchHolders(branch, lane) {
		if theirs, valid := originOf(found); valid && found.Truthy("origin_known") && theirs != origin {
			continue // another repository's branch of that name
		}
		if found.Str("kind") == holderFlight {
			machine := jsonvalue.Str(found.Value("machine"))
			if jsonvalue.Eq(found.Value("machine"), self) {
				machine = ""
			}
			return machine, "the start of " + found.Str("lane") + " in flight here", true, true
		}
		if settled == nil {
			settled = found
		}
	}
	if settled == nil {
		return "", "", false, false
	}
	machine = jsonvalue.Str(settled.Value("machine"))
	if jsonvalue.Eq(settled.Value("machine"), self) {
		machine = ""
	}
	switch settled.Str("kind") {
	case holderPending:
		who = "the unconfirmed start of " + settled.Str("lane")
	case holderRecord:
		who = "the left-behind record of lane " + settled.Str("lane")
	default:
		who = "lane " + settled.Str("lane")
	}
	return machine, who, false, true
}

// branchHeld refuses a start of a branch another start holds: one holder per branch, whatever the reservations do. A
// start in flight is waited for; a settled holder is named with its machine (machine "" is this one).
func branchHeld(args *StartArgs, who, machine string, inFlight bool) error {
	then := "start it again once that start has settled, or pick another branch"
	if !inFlight && machine != "" {
		then = fmt.Sprintf("it holds it on %s: start it there (--machine %s), or pick another branch", machine, machine)
	} else if !inFlight {
		then = "it holds it here: start it here (--local), or pick another branch"
	}
	return Fail("%s: --wt-branch %s is held by %s: one holder per branch; nothing was started (%s)", args.Name,
		args.WtBranch, who, then)
}

// openLanes are the lanes counted here per machine of the table: this machine's (live and in flight) and each saved
// one's (pointers, pending pointers and starts in flight there, each lane once), never lane itself.
func openLanes(lane string, config *placement.Config) map[string]int {
	open := map[string]int{}
	local, _ := AdmissionCount(lane, NewListing(nil).LocalPanes)
	open[placement.Local] = local
	for _, machine := range config.Machines {
		if machine.Label == placement.Local {
			continue
		}
		seen := map[string]bool{}
		for _, row := range Pointers() {
			if strings.EqualFold(jsonvalue.Str(row.Record.Value("machine")), machine.Label) && row.Lane != lane {
				seen[row.Lane] = true
			}
		}
		for _, row := range PendingPointers() {
			if strings.EqualFold(jsonvalue.Str(row.Record.Value("machine")), machine.Label) && row.Lane != lane {
				seen[row.Lane] = true
			}
		}
		for _, row := range FlightEntries(false) {
			if strings.EqualFold(jsonvalue.Str(row.Entry.Value("machine")), machine.Label) && row.Lane != lane {
				seen[row.Lane] = true
			}
		}
		open[machine.Label] = len(seen)
	}
	return open
}

// PlacementLocked holds the placement lock around body: a count and the reservation it leads to, never SSH.
func PlacementLocked(body func() error) error { return lockedIn("placement.lock", body) }

// placing is one start's placement on its way.
type placing struct {
	args    *StartArgs
	config  *placement.Config
	origin  string
	skipped []*jsonvalue.Object
	flight  *Flight
	at      string // the machine flight reserves ("" for this one)
	held    bool
	stays   bool // a start placement never moves: only another start in flight holds its branch against it
}

func (p *placing) skip(machine, why string) {
	p.skipped = append(p.skipped, jsonvalue.NewObject("machine", machine, "why", why))
}

// reserve moves this start's placement reservation to machine label ("" for this one), under the placement lock.
func (p *placing) reserve(label string) error {
	return PlacementLocked(func() error { return p.reserveLocked(label) })
}

// Every reservation checks the name and the branch again, under the lock: of two starts of one name or one branch,
// the second is refused whatever machine the first one's reservation has moved to (#407).
func (p *placing) reserveLocked(label string) error {
	if Duplicate(p.args.Name) { // another start of this name holds it: refused before anything of this one is made
		return nameTaken(p.args.Name)
	}
	if machine, who, inFlight, ok := holderOf(p.args.Name, p.origin, p.args.WtBranch); ok &&
		(inFlight || (!p.stays && !strings.EqualFold(machine, label))) {
		return branchHeld(p.args, who, machine, inFlight)
	}
	reason := placedNameRecorded(p.args.Name) // a saved machine: a live agent of the name here holds only this one
	if label == "" {
		reason = ExistingLane(p.args.Name)
	}
	if reason != "" {
		return Fail("%s", reason)
	}
	fields := jsonvalue.NewObject("placing", placingToken, "branch", strOrNone(p.args.WtBranch), "origin",
		strOrNone(p.origin))
	if label == "" && p.args.Cwd != "" { // its checkout here, absolute as Start's own entry's: never a path another
		// process would read against its own working directory
		fields.Set("cwd", realpath(absPath(expandUser(p.args.Cwd))))
	}
	// The new reservation first, then the old one's release: this start is in flight all along, never counted out
	// (AdmissionCount, Duplicate) between its two entries; a failed move keeps the old one.
	flight, err := ReserveWith(p.args.Name, label, fields)
	if err != nil {
		return err
	}
	if p.flight != nil {
		Release(p.flight)
	}
	p.flight, p.at = flight, label
	return nil
}

func (p *placing) release() {
	if p.flight != nil {
		Release(p.flight)
		p.flight = nil
	}
}

// record is the PLACEMENT record of a start on machine for reason (text: what the line says of it).
func (p *placing) record(machine, reason, text string) *jsonvalue.Object {
	skipped := []any{}
	for _, item := range p.skipped {
		skipped = append(skipped, item)
	}
	record := jsonvalue.NewObject("machine", machine, "here", machine == ThisMachine(), "reason", reason, "text", text,
		"skipped", skipped, "origin", strOrNone(p.origin), "role", strOrNone(p.args.Role), "class",
		strOrNone(p.args.Class))
	if p.args.Arch != "" {
		record.Set("arch", p.args.Arch)
	}
	if p.held && machine == ThisMachine() {
		record.Set("held", HeldMissingSecrets)
	}
	return record
}

// announcePlacement prints the PLACEMENT: line and appends its record to the usage log.
func announcePlacement(lane string, record *jsonvalue.Object) {
	line := fmt.Sprintf("PLACEMENT: %s on %s (%s)", lane, jsonvalue.Str(record.Value("machine")),
		collapseSpaces(jsonvalue.Str(record.Value("text")))) // one line, whatever an error text says
	if items, _ := jsonvalue.List(record.Value("skipped")); len(items) > 0 {
		var parts []string
		for _, item := range items {
			if skipped, ok := item.(*jsonvalue.Object); ok {
				parts = append(parts, fmt.Sprintf("%s (%s)", skipped.Str("machine"), collapseSpaces(skipped.Str("why"))))
			}
		}
		line += "; skipped " + strings.Join(parts, ", ")
	}
	fmt.Fprintln(stdout, line)
	UsageRecord("place", "target", lane, "placement", record)
}

// archHere refuses a start that runs here on another architecture than --arch asks for (never emulation).
func archHere(args *StartArgs, why string) error {
	if args.Arch == "" {
		return nil
	}
	if arch, _ := placement.NormalizeArch(MachineHealth().Arch); arch != args.Arch {
		return Fail("--arch %s: %s runs on this machine (%s), which is %s: never emulated; nothing was started",
			args.Arch, args.Name, why, orDefault(arch, "of an unknown architecture"))
	}
	return nil
}

// StartPlaced is `lane start` with its placement (#407): a forwarded start runs here; --machine forwards; a start
// placement never moves runs here as before; else the weighted order of the table's machines decides.
func StartPlaced(args *StartArgs, config *placement.Config) (int, error) {
	if Forwarded != nil {
		if err := archHere(args, "a start forwarded here"); err != nil {
			return 0, err
		}
		return Start(args)
	}
	if args.Machine != "" {
		if machine := config.Machine(args.Machine); args.Arch != "" && machine != nil && machine.Arch != "" &&
			machine.Arch != args.Arch {
			return 0, Fail("--arch %s conflicts with --machine %s, which [placement] says is %s; nothing was started",
				args.Arch, args.Machine, machine.Arch)
		}
		return ForwardStart(args) // --arch travels: the target refuses another architecture
	}
	if config.Enabled() {
		// a name already taken is refused before any reservation, SSH call or PLACEMENT record (#407)
		if reason := NameRecorded(args.Name); reason != "" {
			return 0, Fail("%s", reason)
		}
	}
	repo := expandUser(args.Cwd)
	placingToken = tokenHex(8)
	p := &placing{args: args, config: config}
	defer func() {
		p.release()
		placingToken = ""
	}()
	if why := stayHere(args, config); why != "" {
		if err := archHere(args, why); err != nil {
			return 0, err
		}
		if config.Enabled() {
			// reserved under the placement lock before its record: a taken name, or a branch another start in flight
			// holds, is refused with no PLACEMENT record (#407)
			p.stays = true
			if args.WtBranch != "" && isDir(repo) {
				p.origin = clones.Normalize(GitOrigin(repo))
			}
			if err := p.reserve(""); err != nil {
				return 0, err
			}
			args.Placement = p.record(ThisMachine(), placedStaysHere, "here: "+why)
			announcePlacement(args.Name, args.Placement)
		}
		return Start(args)
	}
	force := args.Force // --force lifts the cap of the first choice only
	here := func(reason, text string) (int, error) {
		if err := archHere(args, strings.TrimPrefix(text, "here: ")); err != nil {
			return 0, err
		}
		if err := p.reserve(""); err != nil { // before its record: a duplicate is refused first
			return 0, err
		}
		args.Placement = p.record(ThisMachine(), reason, text)
		announcePlacement(args.Name, args.Placement)
		return Start(args)
	}
	stay := func(why string) (int, error) { return here(placedStaysHere, "here: "+why) }
	if !isDir(repo) {
		return stay("--cwd is no directory here")
	}
	p.origin = clones.Normalize(GitOrigin(repo))
	if p.origin == "" {
		return stay("no network origin")
	}
	// A branch here is asked under the placement lock, after its holder (#407): after `lane fetch` its branch is here
	// too while its left-behind record holds it on its machine, where the start goes.
	base, needsBundle, why := placedBase(repo, args)
	if why != "" {
		return stay(why)
	}
	var bundle *BaseBundle
	var order []placement.Machine
	var holderWhy string
	err := PlacementLocked(func() error {
		if Duplicate(args.Name) { // before any count, probe or record: of two starts of one name, one goes on
			return nameTaken(args.Name)
		}
		if machine, who, inFlight, ok := holderOf(args.Name, p.origin, args.WtBranch); ok {
			if inFlight { // its machine is not settled: refused, never a second holder wherever that one lands
				return branchHeld(args, who, machine, true)
			}
			if machine == "" {
				holderWhy = "branch " + args.WtBranch + " is held here by " + who
				return nil
			}
			order, holderWhy = []placement.Machine{{Label: machine, Weight: 1}}, "holds branch "+args.WtBranch+": "+who
			return p.reserveLocked(machine)
		}
		// Again under the lock: a start here that made the branch after the check above and settled before this
		// lock (its flight gone, the branch made first) holds it here; never a second holder elsewhere (#407).
		if showRef(repo, "refs/heads/"+args.WtBranch) {
			holderWhy = "branch " + args.WtBranch + " is here"
			return nil
		}
		order = config.Order(openLanes(args.Name, config), args.Arch, nil)
		if len(order) == 0 {
			return nil
		}
		label := order[0].Label
		if label == placement.Local {
			label = ""
		}
		return p.reserveLocked(label)
	})
	if err != nil {
		return 0, err
	}
	if holderWhy != "" && len(order) == 0 {
		return stay(holderWhy)
	}
	if len(order) == 0 {
		return 0, Fail("--arch %s: no machine of that architecture in [placement]; nothing was started", args.Arch)
	}
	first := order[0].Label
	primary := PrimaryCheckout(repo)
	var localEnv []string
	localEnvRead := false
	localEnvWhy := "" // why this machine's .env files cannot be compared: no saved machine takes the start then
	var distressed []placement.Machine
	var atCap *Admission        // this machine, skipped at its lane cap
	var createdNothing []string // the saved machines whose placed start created nothing
	probes := map[string]*probe{}
	fallbackText := func() string { return "fallback: nothing was created on " + strings.Join(createdNothing, ", ") }
	// try starts on machine: this one, or forwarded to a saved one; next when that one created nothing, so the next
	// eligible machine of the order is tried (this one in its turn, never ahead of it).
	try := func(machine placement.Machine, reason, text string) (code int, err error, next bool) {
		args.Force = force && machine.Label == first
		if machine.Label == placement.Local {
			if len(createdNothing) > 0 {
				reason, text = placedFallback, fallbackText()
			}
			code, err := here(reason, text)
			return code, err, false
		}
		found := probes[machine.Label]
		if err := p.reserve(found.target.Label); err != nil {
			return 0, err, false
		}
		args.Placement = p.record(found.target.Label, reason, text)
		announcePlacement(args.Name, args.Placement)
		saved := *args
		args.Machine, args.Cwd, args.Base, args.Placed, args.Origin, args.BaseBundle = found.target.Label,
			found.location.Path(), base, true, p.origin, bundle
		code, err = ForwardStart(args)
		var fallback *placedFallbackError
		if !errors.As(err, &fallback) {
			return code, err, false
		}
		*args = saved
		what := cut(collapseSpaces(fallback.why), 200)
		if holderWhy != "" { // the branch's holder created nothing: no second holder of it anywhere else
			return 0, Fail("%s: --wt-branch %s is held on %s (%s), which created nothing (%s): one holder per branch; "+
				"nothing was started", args.Name, args.WtBranch, found.target.Label, holderWhy, what), false
		}
		p.skip(found.target.Label, "created nothing: "+what)
		createdNothing = append(createdNothing, found.target.Label)
		return 0, nil, true
	}
	for _, machine := range order {
		if machine.Label == placement.Local {
			if err := archHere(args, "placed"); err != nil {
				p.skip(ThisMachine(), "not "+args.Arch)
				continue
			}
			verdict := AdmissionCheck(args.Name, force && machine.Label == first, HeavyReport(false))
			if verdict.Refused != "" {
				p.skip(ThisMachine(), "at its lane cap")
				atCap = &verdict
				continue
			}
			if why := config.Brake.Distress(MachineHealth()); why != "" {
				p.skip(ThisMachine(), why)
				distressed = append(distressed, machine)
				continue
			}
			code, err, _ := try(machine, placedBalanced, balancedText(machine, holderWhy))
			return code, err
		}
		if needsBundle { // the first saved machine asked: the bundle is made now, once
			needsBundle = false
			if base, bundle, why = placedBundle(repo, args); why != "" {
				// no saved machine can take it: this machine, if asked already, was first in the order (it decides)
				if atCap != nil { // at its cap: refused, with no PLACEMENT record
					p.skip(machine.Label, why)
					fmt.Fprintf(stderr, "placement: no other machine takes %s (%s)\n", args.Name, skippedLine(p.skipped))
					return 0, AdmissionRefusal(*atCap)
				}
				p.skipped = nil    // it stays here: never listed as skipped on the line that places it here
				args.Force = force // as when it stays here before any machine is asked
				return stay(why)
			}
		}
		if p.flight == nil || p.at != machine.Label {
			if err := p.reserve(machine.Label); err != nil {
				return 0, err
			}
		}
		found, err := probeMachine(machine.Label, p.origin)
		if err != nil {
			p.skip(machine.Label, "not asked: "+cut(collapseSpaces(errText(err)), 200))
			continue
		}
		probes[machine.Label] = found
		if found.location.Path() == "" {
			if len(found.location.Paths) == 0 {
				p.skip(machine.Label, fmt.Sprintf("no clone of %s (%s clone %s --machine %s)", p.origin, Tool, p.origin,
					machine.Label))
			} else {
				p.skip(machine.Label, fmt.Sprintf("%d clones of %s", len(found.location.Paths), p.origin))
			}
			continue
		}
		if arch, _ := placement.NormalizeArch(found.health.Arch); args.Arch != "" && arch != args.Arch {
			p.skip(machine.Label, "not "+args.Arch+" ("+cut(collapseSpaces(orDefault(found.health.Arch, "unknown")), 40)+")")
			continue
		}
		if !localEnvRead {
			localEnvRead = true
			if primary == "" {
				localEnvWhy = "no primary checkout of " + args.Cwd + " to compare its .env files with"
			} else if localEnv, err = EnvFileNames(primary); err != nil {
				localEnvWhy = "its .env files cannot be listed here: " + cut(errText(err), 200)
			}
		}
		if localEnvWhy != "" { // never a guess: skipped, and the holder, --arch, cap and --force rules below decide
			p.skip(machine.Label, "not compared: "+localEnvWhy)
			continue
		}
		if missing := missingNames(localEnv, found); len(missing) > 0 {
			p.held = true
			// names only, one line: a file name never breaks the PLACEMENT: line
			p.skip(machine.Label, "missing secret files: "+cut(collapseSpaces(strings.Join(missing, ", ")), 300))
			continue
		}
		if why := config.Brake.Distress(found.health); why != "" {
			p.skip(machine.Label, why)
			distressed = append(distressed, machine)
			continue
		}
		reason := placedBalanced
		if holderWhy != "" {
			reason = placedHolder
		}
		if code, err, next := try(machine, reason, balancedText(machine, holderWhy)); !next {
			return code, err
		}
	}
	for _, machine := range distressed {
		if code, err, next := try(machine, placedAllInDistress, "all in distress: the weighted order decides"); !next {
			return code, err
		}
	}
	if holderWhy != "" {
		return 0, Fail("%s: --wt-branch %s is held on %s (%s), which cannot take it now: one holder per branch; "+
			"nothing was started", args.Name, args.WtBranch, order[0].Label, holderWhy)
	}
	if args.Arch != "" {
		return 0, Fail("--arch %s: no machine of that architecture is available (%s); nothing was started", args.Arch,
			skippedLine(p.skipped))
	}
	if atCap != nil { // no other machine took it: this one's cap refuses it, with no PLACEMENT record
		fmt.Fprintf(stderr, "placement: no other machine takes %s (%s)\n", args.Name, skippedLine(p.skipped))
		return 0, AdmissionRefusal(*atCap)
	}
	args.Force = force && first == placement.Local
	if len(createdNothing) > 0 {
		return here(placedFallback, fallbackText())
	}
	if p.held {
		return stay("missing secret files on every other machine")
	}
	if localEnvWhy != "" {
		return stay(localEnvWhy)
	}
	return stay("no other machine is eligible")
}

// placedNameRecorded is NameRecorded with no pane listing under the placement lock when nothing records name.
func placedNameRecorded(name string) string {
	if FlatRecordNote(name) == "" && StartRecord(name) == nil && Pointer(name) == nil && PendingPointer(name) == nil {
		return ""
	}
	return NameRecorded(name)
}

// nameTaken refuses a start of a name another start or close holds.
func nameTaken(name string) error {
	return Fail("another %s start or close of %s is running or already recorded it: pick another name", Tool, name)
}

func balancedText(machine placement.Machine, holderWhy string) string {
	if holderWhy != "" {
		return holderWhy
	}
	return fmt.Sprintf("balanced, weight %s", jsonvalue.FormatG(machine.Weight))
}

func skippedLine(skipped []*jsonvalue.Object) string {
	var parts []string
	for _, item := range skipped {
		parts = append(parts, fmt.Sprintf("%s: %s", item.Str("machine"), item.Str("why")))
	}
	return orDefault(strings.Join(parts, "; "), "none in [placement]")
}

// missingNames are the env file names here a probed clone lacks; all of them when it could not list its own.
func missingNames(local []string, found *probe) []string {
	var missing []string
	for _, name := range local {
		if !found.envKnown || !slices.Contains(found.envFiles, name) {
			missing = append(missing, name)
		}
	}
	return missing
}

// HeldCounts are the starts held here for missing secret files, from the usage log's PLACEMENT records: count per
// "origin role" (role "-" for none), and the keys sorted.
func HeldCounts() (map[string]int, []string) {
	counts := map[string]int{}
	for _, log := range []string{UsagePath() + ".1", UsagePath()} {
		data, err := os.ReadFile(log)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(line, HeldMissingSecrets) {
				continue
			}
			row := jsonvalue.DecodeObject(line)
			record, _ := row.Value("placement").(*jsonvalue.Object)
			if !jsonvalue.Eq(row.Value("ev"), "place") || record == nil ||
				!jsonvalue.Eq(record.Value("held"), HeldMissingSecrets) {
				continue
			}
			counts[orDefault(record.Str("origin"), "?")+" "+orDefault(record.Str("role"), "-")]++
		}
	}
	return counts, sortedStringKeys(counts)
}

// HeldNote is `lane status`'s line on the starts held here for missing secret files ("" for none).
func HeldNote() string {
	counts, keys := HeldCounts()
	if len(keys) == 0 {
		return ""
	}
	parts := make([]string, len(keys))
	for index, key := range keys {
		parts[index] = fmt.Sprintf("%s %d", key, counts[key])
	}
	return "placement: starts held here for missing secret files (repository role count, from the usage log): " +
		strings.Join(parts, ", ") + "; wt-env provides them on the other machine (#411)"
}
