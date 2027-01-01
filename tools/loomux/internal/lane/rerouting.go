package lane

// `lane reroute` (rerouting.py): restart a lane that failed on its route's quota or credit limit on its role's next
// route (#221). It never moves a running lane; every refusal comes before anything is closed. Bound (#651): a lane
// here restarts here (--local), a lane there on its exact recorded target, never on a machine resolved or placed
// anew; its class is the one it started with; the destination's remote pause is read before the close; the close and
// the brief's resend are bound to the instance read and to the restart's new instance; a panel seat restarts as a
// seat of its vendor, here or on its machine there (#686).

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// QuotaFailure is the lane's last outcome when it is a recorded quota or credit failure; nil otherwise. remote: a
// lane on another machine (its pointer), read through its `status --json` row there.
func QuotaFailure(lane string, remote *jsonvalue.Object) *jsonvalue.Object {
	var failure any
	if remote != nil {
		failure = remoteFailure(lane, remote)
	} else if found := ViewOf(lane, DefaultCaller, nil, true); found.Assigned() {
		failure = found.Record.Value("failure")
	}
	return quotaOf(failure)
}

// remoteFailure is the `failure` of a lane on another machine: its row of one `status --json --all` there.
func remoteFailure(lane string, pointer *jsonvalue.Object) any {
	probed, err := probeThere(lane, pointer)
	if err != nil {
		if isLane(err) {
			return nil
		}
		panic(err)
	}
	return probed.failure
}

// probedThere is what one `status --json --all` on a lane's machine says: its row's failure, the machine's remote
// pause (nil: none), whether its trailer carries the pause at all (a machine before #651 never sends it) and the
// forwarding interface it speaks (ifaceKnown: its trailer names one).
type probedThere struct {
	failure     any
	paused      any
	pausedKnown bool
	iface       int64
	ifaceKnown  bool
	refused     string
	code        int    // the status's exit status there
	malformed   string // why its output is no status rows ("": rows, or none)
}

// probeThere asks the lane's machine once: its status row of the lane and its remote pause.
func probeThere(lane string, pointer *jsonvalue.Object) (probedThere, error) {
	command := NewCommand("status", "--json", "--all")
	command.Lanes, command.Expect = []string{lane}, jsonvalue.NewObject(lane, Expected(pointer))
	answer, err := Call(TargetOf(pointer), command, CallOptions{Timeout: ShortS(), Relay: false})
	if err != nil {
		return probedThere{}, err
	}
	out := probedThere{refused: answer.Refused(), code: answer.Code}
	out.paused, out.pausedKnown = answer.Trailer.Get("paused")
	out.iface, out.ifaceKnown = trailerInterface(answer)
	stdout := answer.Stdout
	if stdout == "" {
		stdout = "[]"
	}
	value, err := jsonvalue.DecodeString(stdout)
	if err != nil {
		out.malformed = "its output is not JSON"
		return out, nil // no row to read: no recorded failure
	}
	rows, isRows := value.([]any)
	if !isRows {
		out.malformed = "its output is not a list of status rows"
	}
	for _, item := range rows {
		row, ok := item.(*jsonvalue.Object)
		if ok && jsonvalue.Eq(row.Value("lane"), lane) && jsonvalue.Eq(row.Value("pane_id"), pointer.Value("pane_id")) {
			out.failure = row.Value("failure")
			break
		}
	}
	return out, nil
}

// quotaOf is a failure as QuotaFailure takes it: a recorded quota or credit failure, else nil.
func quotaOf(failure any) *jsonvalue.Object {
	object, ok := failure.(*jsonvalue.Object)
	if !ok {
		return nil
	}
	if _, ok := object.Value("quota").(*jsonvalue.Object); !ok {
		return nil
	}
	return object
}

// sameTarget is whether resolved is the target recorded: the same saved machine, backend and SSH target.
func sameTarget(resolved, recorded Target) bool {
	return strings.EqualFold(resolved.Label, recorded.Label) && resolved.Backend == recorded.Backend &&
		resolved.SSHTarget == recorded.SSHTarget
}

// shownTarget is a target as a refusal names it.
func shownTarget(target Target) string {
	return fmt.Sprintf("%s (%s, %s)", target.Label, orDefault(target.Backend, "no backend"),
		orDefault(target.SSHTarget, "no SSH target"))
}

// roleRerouteGap refuses the reroute of a role lane whose machine, label, speaks below ClassInterface (#649) or names
// no interface: its restart there would be refused after the close (exit 69, the gap).
func roleRerouteGap(name string, remote *jsonvalue.Object, label string, iface int64, known bool) error {
	role := remote.Value("role")
	if role == nil || known && iface >= ClassInterface {
		return nil
	}
	speaks := "names no forwarding interface"
	if known {
		speaks = fmt.Sprintf("speaks forwarding interface %d", iface)
	}
	return FailCode(shared.ExUnavailable, "%s has role %s, whose restart needs forwarding interface %d on %s (role "+
		"classes as verbs, #649), which %s: sync the mux component on %s (installer/sync install --yes "+
		"--skip-dependency-install there), then reroute again; nothing was done", name, jsonvalue.Str(role),
		ClassInterface, label, speaks, label)
}

// remotePreflight is a lane there's reroute checks before its close (#651): its machine resolves to the exact target
// its pointer recorded, answers its status (failing closed), and is not paused (a machine before #651 says nothing of
// its pause: refused, sync it). A panel seat's machine speaks PanelSeatInterface too (#686), and a role lane's
// ClassInterface (#649): an older one would refuse the start after the close. The recorded failure, as QuotaFailure reads it.
func remotePreflight(name string, remote *jsonvalue.Object) (*jsonvalue.Object, *Target, error) {
	recorded := TargetOf(remote)
	resolved, err := Resolve(recorded.Label)
	if err != nil {
		return nil, nil, Fail("%s: its machine %s cannot be resolved (%s): a reroute restarts a lane only on its "+
			"recorded target; nothing was done", name, recorded.Label, strings.TrimSuffix(errText(err), "."))
	}
	if !sameTarget(resolved, recorded) {
		return nil, nil, Fail("%s: its machine %s now resolves to %s, not the recorded %s: a reroute restarts a lane only "+
			"on its exact recorded target; close it and start it again yourself where it belongs; nothing was done",
			name, recorded.Label, shownTarget(resolved), shownTarget(recorded))
	}
	probed, err := probeThere(name, remote)
	if err == nil && probed.refused != "" {
		err = Fail("it refused the status (%s)", probed.refused)
	} else if err == nil && probed.code != 0 { // a status that failed there, even with its trailer (#651)
		err = Fail("its status exited %d", probed.code)
	} else if err == nil && probed.malformed != "" {
		err = Fail("%s", probed.malformed)
	}
	if err != nil {
		return nil, nil, Fail("%s: %s did not answer its status before the close (%s): never rerouted on a guess; "+
			"nothing was done", name, recorded.Label, strings.TrimSuffix(errText(err), "."))
	}
	if seat := PanelSeatOf(remote); seat != nil && (!probed.ifaceKnown || probed.iface < PanelSeatInterface) {
		speaks := "names no forwarding interface"
		if probed.ifaceKnown {
			speaks = fmt.Sprintf("speaks forwarding interface %d", probed.iface)
		}
		return nil, nil, Fail("%s is a panel seat of vendor %s, whose restart needs forwarding interface %d on %s, which "+
			"%s: sync the mux component on %s (installer/sync install --yes --skip-dependency-install there), then "+
			"reroute again; nothing was done", name, orDefault(seat.Str("vendor"), "?"), PanelSeatInterface,
			recorded.Label, speaks, recorded.Label)
	}
	if err := roleRerouteGap(name, remote, recorded.Label, probed.iface, probed.ifaceKnown); err != nil {
		return nil, nil, err
	}
	if !probed.pausedKnown {
		return nil, nil, Fail("%s: %s's lane says nothing of its remote pause (it is older than this one): sync the mux "+
			"component on %s (installer/sync install --yes --skip-dependency-install there), then reroute again; "+
			"nothing was done", name, recorded.Label, recorded.Label)
	}
	if marker, ok := probed.paused.(*jsonvalue.Object); ok {
		return nil, nil, Fail("%s: %s has %s: its restart there would be refused after the close; %s reroute %s once "+
			"it is resumed there; nothing was done", name, recorded.Label, DescribePause(marker), Tool, name)
	} else if probed.paused != nil {
		return nil, nil, Fail("%s: %s answered a malformed remote pause: never rerouted on a guess; nothing was done",
			name, recorded.Label)
	}
	return quotaOf(probed.failure), &recorded, nil
}

// FailedIndex is the chain entry (1-based) the lane ran on: its record's `route`, entry 1 without one.
func FailedIndex(record *jsonvalue.Object) int {
	taken := RouteOf(record)
	if index, ok := exactInt(taken.Value("index")); ok && index >= 1 {
		return int(index)
	}
	return 1
}

// Writer is whether the lane is a writer: its brief said so, else it started in its own worktree.
func Writer(record *jsonvalue.Object) bool {
	if flag, ok := record.Value("brief_writer").(bool); ok {
		return flag
	}
	return record.Truthy("branch")
}

// EarlierWhys are why the lane's own start skipped each entry before the one it ran on, in order.
func EarlierWhys(record *jsonvalue.Object) []string {
	whys := []string{}
	items, ok := RouteOf(record).Value("skipped").([]any)
	if !ok {
		return whys
	}
	for _, item := range items {
		if object, ok := item.(*jsonvalue.Object); ok {
			reason := ""
			if object.Truthy("reason") {
				reason = jsonvalue.Str(object.Value("reason"))
			}
			whys = append(whys, reason)
		}
	}
	return whys
}

// earlierSkips are the routes the lane's own start skipped, each with why (a walk reordered by a same-vendor
// fallback, #415, tells them apart by route).
func earlierSkips(record *jsonvalue.Object) []skip {
	var out []skip
	items, _ := RouteOf(record).Value("skipped").([]any)
	for _, item := range items {
		object, ok := item.(*jsonvalue.Object)
		if !ok {
			continue
		}
		fields, _ := object.Value("route").(*jsonvalue.Object)
		if fields == nil {
			continue
		}
		route := Route{Kind: fields.Str("kind"), Model: fields.Str("model"), Effort: fields.Str("effort")}
		out = append(out, skip{route, object.Str("reason")})
	}
	return out
}

// RestartNote is what the resent kickoff adds: the previous lane stopped on its quota; a writer runs `git status`.
func RestartNote(name, why string, writes bool) string {
	note := fmt.Sprintf(" The previous lane %s stopped on its route's quota or credit limit (%s) and was closed; you "+
		"are its restart on another route of its role.", name, why)
	if writes {
		note += " Its worktree and branch are kept as it left them, possibly mid-change: run `git status` first and " +
			"carry on from what is there."
	}
	return note
}

// reroute is `lane reroute <lane> [--route N] [--reason TEXT]`: close, restart on the role's next route, resend the
// brief.
func (p *parsed) reroute() (int, error) {
	name := p.lane
	if err := codexOwn.unknown(); err != nil { // its start would refuse it after the close
		return 0, err
	}
	if _, err := PlacementConfig("nothing was done"); err != nil { // its start would refuse it after the close
		return 0, err
	}
	remote, err := CheckedLane(name)
	if err != nil {
		return 0, err
	}
	record := remote
	if record == nil {
		record = StartRecord(name)
	}
	if record.Len() == 0 {
		return 0, Fail("%s: no lane of that name is recorded here (nothing to reroute; %s start --role starts one)",
			name, Tool)
	}
	if record.Truthy("coordinator_machine") {
		return 0, Fail("%s was started from %s: its coordinator reroutes it there (%s reroute %s); nothing was done", name,
			jsonvalue.Str(record.Value("coordinator_machine")), Tool, name)
	}
	seat := PanelSeatOf(record)
	if seat != nil && !contains(KnownVendors, seat.Str("vendor")) {
		return 0, Fail("%s is a panel seat of vendor %s that this reroute cannot restart as one: %s; nothing was done",
			name, orDefault(seat.Str("vendor"), "?"), panelRestart(seat))
	}
	role, _ := record.Value("role").(string)
	if role == "" {
		return 0, Fail("%s was started without --role: no route chain to walk on; close it and start the work again "+
			"yourself; nothing was done", name)
	}
	// A class its record names but no live read takes (the spelling before #649, or no class of its role): its bound
	// class is unknown, so the guard below could not hold it (#651); refused before the close (#649).
	if legacy := LegacyClass(record); legacy != "" {
		return 0, Fail("%s: its record's %s, so a reroute cannot keep the class it started as: close it and start it "+
			"again (%s close %s, then %s start --role); nothing was done", name, legacy, Tool, name, Tool)
	}
	var failure *jsonvalue.Object
	var boundTarget *Target
	if remote != nil { // before the close: its exact target, its answer and its pause (#651)
		var err error
		if failure, boundTarget, err = remotePreflight(name, remote); err != nil {
			return 0, err
		}
	} else {
		failure = QuotaFailure(name, nil)
	}
	reason := ""
	if p.rerouteReasonOpt.Given() {
		reason = collapseSpaces(p.rerouteReason)
	}
	if failure == nil && reason == "" {
		return 0, Fail("%s: its last outcome is no recorded quota or credit failure (a wait or watch records one): "+
			"never rerouted on a guess; pass --reason TEXT to reroute it anyway; nothing was done", name)
	}
	why := reason
	if failure != nil {
		spent := failure.Object("quota")
		key := "quota"
		if spent.Truthy("key") {
			key = jsonvalue.Str(spent.Value("key"))
		} else if spent.Truthy("error") {
			key = jsonvalue.Str(spent.Value("error"))
		}
		line := ""
		if failure.Truthy("line") {
			line = jsonvalue.Str(failure.Value("line"))
		}
		why = key + ": " + collapseSpaces(line)
	}
	why = cut(why, 200)
	index := FailedIndex(record)
	cwd, _ := record.Value("cwd").(string)
	branch, _ := record.Value("branch").(string)
	if cwd == "" {
		return 0, Fail("%s: its record names no cwd; nothing was done", name)
	}
	argv := []string{"start", name, "--role", role, "--cwd", cwd}
	if authors := textList(record.Value("authors")); len(authors) > 0 {
		argv = append(argv, "--author", strings.Join(authors, ","))
	} else if RecordClass(record) == ClassReview {
		return 0, Fail("%s: its record names no authors (a review started before #415), so a restart could take a "+
			"route of their vendor: close it and start the review again with --for or --author; nothing was done", name)
	}
	if branch != "" {
		argv = append(argv, "--wt-branch", branch)
	}
	if remote != nil {
		argv = append(argv, "--machine", jsonvalue.Str(remote.Value("machine")))
	} else {
		argv = append(argv, "--local") // a lane here restarts here: never placed anew (#651)
	}
	if seat != nil {
		argv = append(argv, "--panel-vendor", seat.Str("vendor")) // a seat restarts as a seat of its vendor (#651)
	}
	if OwnerFacing(record) {
		argv = append(argv, "--owner-facing")
	}
	if p.rerouteRouteOpt.Given() {
		argv = append(argv, "--route", strconv.Itoa(p.rerouteRoute))
	}
	again := buildParser()
	if code, ok := again.top.Run(argv); !ok {
		return 0, &exitError{code}
	}
	args := again.startArgs()
	args.BoundTarget = boundTarget
	args.BoundClass = RecordClass(record)
	// A placed lane's restart stays placed (#407): its PLACEMENT record and origin go on to the new pointer, and this
	// machine's [billing] is checked before anything is forwarded, as at its placed start (ForwardStart).
	// a placement key of any other value than a non-empty object is malformed, whatever its type: refused (fail
	// closed), never read as an unplaced lane's, which this machine's [billing] would not guard
	value, placed := remote.Get("placement") // remote nil: no key
	if placed {
		if kept, ok := value.(*jsonvalue.Object); ok && kept.Len() > 0 {
			args.Placement = kept
		} else {
			return 0, Fail("%s: its pointer's PLACEMENT record is malformed; nothing was done", name)
		}
		if origin, ok := remote.Value("origin").(string); ok {
			args.Origin = origin
		}
	}
	args.KeptFor = textList(record.Value("review_for"))
	if !p.rerouteRouteOpt.Given() {
		args.WalkFrom = index
	}
	args.WalkWhy = fmt.Sprintf("lane reroute: %s failed on route %d: %s", name, index, why)
	args.WalkEarlier = EarlierWhys(record)
	args.WalkSkipped = earlierSkips(record)
	planned, err := Plan(&args.RoleArgs, "")
	if err != nil {
		return 0, err
	}
	if args.BoundClass != "" && args.Class != args.BoundClass { // the class it started with is bound (#651)
		return 0, Fail("%s started as class %s, but role %s is of class %s now: a reroute never restarts a lane as "+
			"another class; close it and start it again on a declared role (%s route); nothing was done", name,
			args.BoundClass, role, orDefault(args.Class, "none"), Tool)
	}
	if seat != nil && planned != nil {
		// a seat's failed route is found by identity (harness, model, effort) in the current chain: a changed chain,
		// or one that no longer has that entry, is refused (#651)
		ran := Route{Kind: record.Str("kind"), Model: record.Str("model"), Effort: record.Str("effort")}
		if index < 1 || index > len(planned.Routes) {
			return 0, Fail("%s: role %s's chain has %d route(s) now, no route %d, the %s the seat ran on: its chain "+
				"changed; %s; nothing was done", name, role, len(planned.Routes), index, ran.Shown(), panelRestart(seat))
		}
		if failed := planned.Routes[index-1]; !failed.Same(ran) {
			return 0, Fail("%s: route %d of role %s is %s now, not the %s the seat ran on: its chain changed; %s; "+
				"nothing was done", name, index, role, failed.Shown(), ran.Shown(), panelRestart(seat))
		}
	}
	if planned != nil && planned.Mode == "auto" {
		left := planned.WalkOrder()
		var parts []string
		all := len(left) > 0
		for _, index := range left {
			route := planned.Routes[index]
			if _, theirs := planned.Skip[index]; theirs {
				continue // an entry of the authors' vendor: never taken, whatever its marker
			}
			marker := ActiveMarker(route.Kind, route.Model, nil)
			if marker == nil {
				all = false
				break
			}
			parts = append(parts, fmt.Sprintf("%s (%s)", route.Shown(), MarkerText(marker)))
		}
		if all {
			return 0, Fail("%s: every route of role %s after route %d has a quota marker: %s; nothing was done (%s reroute "+
				"%s once one clears, or --route N starts a marked entry anyway)", name, role, index,
				joinSemicolon(parts), Tool, name)
		}
	}
	if placed { // the route its restart takes first, refused by this machine's [billing], is refused before the close
		if err := placedRerouteBilling(planned, args.RoleArgs); err != nil {
			return 0, Fail("%s: %s; this machine's [billing] decides a placed lane's routes: nothing was done", name,
				strings.TrimSuffix(errText(err), "."))
		}
	}
	if _, err := StartRole(nil, ""); err != nil {
		return 0, err
	}
	if refusal := OwnerFacingRefusal(args); refusal != "" { // before the close, not after it
		return 0, Fail("%s", refusal)
	}
	if refusal := DepthRefusal(name, args.Class); refusal != "" {
		return 0, Fail("%s", refusal)
	}
	if remote != nil {
		if refusal := StartRefusal("", false); refusal != "" {
			return 0, Fail("%s", refusal)
		}
	} else {
		var state string
		err := using(RecordBackend(record), func() error {
			look, err := LaneLook(name, true, nil)
			state = look.State
			return err
		})
		if err != nil {
			return 0, err
		}
		if state == "working" {
			return 0, Fail("%s is working: %s reroute never moves a running lane; nothing was done", name, Tool)
		}
	}
	return p.restart(name, record, remote, args, argv, why)
}

// placedRerouteBilling is this machine's [billing] refusal of the route a placed lane's restart takes first (the pinned
// one, else the first its walk does not skip), checked before the close; nil when it passes. ForwardStart checks each
// route it forwards again (a route skipped there moves the walk on).
func placedRerouteBilling(planned *RoutePlan, args RoleArgs) error {
	if planned != nil {
		args.RoutePlan = planned
		if planned.Mode != "auto" {
			Take(&args, planned.Routes[planned.Pinned])
		} else {
			first := -1
			for _, index := range planned.WalkOrder() {
				route := planned.Routes[index]
				if _, theirs := planned.Skip[index]; theirs || ActiveMarker(route.Kind, route.Model, nil) != nil {
					continue
				}
				first = index
				break
			}
			if first < 0 {
				return nil // every route skipped: the start refuses it before anything is forwarded
			}
			Take(&args, planned.Routes[first])
		}
	}
	_, err := CheckBilling(&args, nil)
	return err
}

func joinSemicolon(parts []string) string {
	out := ""
	for index, part := range parts {
		if index > 0 {
			out += "; "
		}
		out += part
	}
	return out
}

// rerouteClose and rerouteStart are the restart's close and start (seams: the Python test patches closing.close and
// cli.start_main).
var (
	rerouteClose = Close
	rerouteStart = func(p *parsed, args *StartArgs) (int, error) { return p.startMain(args) }
)

// restart closes the lane, starts it again on its new route and resends its brief.
func (p *parsed) restart(name string, record, remote *jsonvalue.Object, args *StartArgs, argv []string,
	why string) (int, error) {
	brief, _ := record.Value("brief").(string)
	result, _ := record.Value("brief_result").(string)
	hasBrief := brief != "" && result != ""
	writes := Writer(record)
	var fields *jsonvalue.Object
	if hasBrief {
		fields = jsonvalue.NewObject("brief", brief, "brief_result", result, "brief_writer", writes, "brief_note",
			RestartNote(name, why, writes))
	}
	if hasBrief && remote == nil {
		if _, err := os.Lstat(result); err == nil {
			return 0, Fail("%s: its brief's result file %s is there already (the stopped lane wrote it), so the restart "+
				"could not wait on it: read it (%s result %s), move it aside, then reroute again, or close the lane and "+
				"`%s brief` a new task; nothing was done", name, result, Tool, name, Tool)
		}
	}
	args.KeepBrief = fields
	args.ResendsBrief = fields != nil // its send says the no-net gap, once per command (#479)
	backend := Backend
	code, err := func() (int, error) {
		defer func() { Backend = backend }()
		bound := record // the instance read: the close never takes another one of the name (#651)
		if remote != nil {
			bound = remote
		}
		return rerouteClose(CloseArgs{Names: []string{name}, TimeoutMin: CloseWaitMin,
			Bound: map[string]*jsonvalue.Object{name: BoundIdentity(bound)}})
	}()
	if err != nil {
		return 0, err
	}
	if code != 0 {
		return 0, Fail("%s was not closed (above): nothing was restarted", name)
	}
	started, err := rerouteStart(p, args)
	noWait := []string{} // what a printed send adds where nobody is to wait: an owner-facing lane (#470), a rewoken caller
	if args.OwnerFacing || rewokenOnceUp(name) {
		noWait = []string{"--no-wait"}
	}
	prompt := strings.Join(append([]string{Tool, "send", name, "<its prompt>"}, noWait...), " ")
	if err != nil {
		failure := asLane(err)
		if failure == nil {
			return 0, err
		}
		var restarted *jsonvalue.Object
		if failure.Code == 3 {
			if remote == nil {
				restarted = StartRecord(name)
			} else {
				restarted = Pointer(name)
			}
		}
		if restarted.Len() > 0 {
			then := fmt.Sprintf("then send its prompt again yourself (%s)", prompt)
			if fields != nil {
				then = "then resend its brief with the restart note: " + shared.Join(append([]string{Tool, "send", name, "--brief"}, noWait...))
			}
			return 0, FailCode(3, "%s was closed and restarted on its role's next route, but stopped before any prompt: "+
				"%s. Handle that first, %s", name, failure.Message, then)
		}
		kept := "Its worktree is kept"
		if remote != nil && remote.Truthy("branch") {
			kept = fmt.Sprintf("Its worktree and branch are kept on %s, recorded here (%s prune lists them; %s fetch %s "+
				"brings the branch here)", jsonvalue.Str(remote.Value("machine")), Tool, Tool, name)
		}
		return 0, FailCode(failure.Code, "%s was closed, but its restart failed: %s. %s; start it again yourself (%s)",
			name, failure.Message, kept, shared.Join(append([]string{Tool}, argv...)))
	}
	if started != 0 {
		return started, nil
	}
	if fields == nil {
		fmt.Fprintf(stdout, "%s restarted; it had no brief from %s brief: send its prompt again yourself (%s)\n",
			name, Tool, prompt)
		return 0, nil
	}
	if args.Started == nil { // never guessed by name (#651)
		return 0, FailCode(3, "%s restarted, but its start named no new instance to resend its brief to: check it (%s "+
			"status), then resend its brief with the restart note yourself (%s send %s --brief)", name, Tool, Tool, name)
	}
	if remote != nil {
		if kept, err := KeepBriefBound(name, fields, args.Started); err != nil || !kept {
			why := "its pointer here is no longer that instance"
			if err != nil {
				why = "its pointer here could not be updated: " + strings.TrimSuffix(errText(err), ".")
			}
			return 0, FailCode(3, "%s restarted, but %s (pane %s): its brief was not resent; check it (%s status)",
				name, why, jsonvalue.Str(args.Started.Value("pane_id")), Tool)
		}
	}
	send := buildParser()
	if code, ok := send.top.Run([]string{"send", name, "--brief", "--no-wait"}); !ok {
		return code, nil
	}
	send.send.Bound = args.Started // the resend goes to the restart's new instance only (#651)
	sent := send.sendOrWait("send")
	if sent == 0 && !args.OwnerFacing && !rewoken(name) { // the send said what tells such a caller its events
		fmt.Fprintf(stdout, "next: arm a wait on it: %s wait %s (Claude Code: its own run_in_background command)\n", Tool,
			name)
	}
	return sent, nil
}
