package lane

// `lane start` (starting.py): the route walk, the login check, the admission, the reservation and the start itself,
// here or forwarded to --machine.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/heavy"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// StartArgs are `lane start`'s arguments and what the start sets on them on its way.
type StartArgs struct {
	RoleArgs
	Name, Cwd, Workspace, Machine, WtBranch string
	Base                                    *string
	Force, ShareCwd, Local                  bool
	OwnerFacing                             bool              // --owner-facing: a coordinator lane that answers to the owner (#470)
	Arch                                    string            // --arch: amd64 or arm64 ("" for any)
	Placement                               *jsonvalue.Object // the PLACEMENT record, kept in the lane's records
	Placed                                  bool              // forwarded by placement: a start that created nothing there falls back here
	Origin                                  string            // a placed start's normalized origin
	BaseBundle                              *BaseBundle       // a placed start's --base bundle, made from its --cwd clone here
	RouteTaken                              *jsonvalue.Object
	KeepBrief                               *jsonvalue.Object
	ResendsBrief                            bool // reroute: its send --brief --no-wait next says the no-net gap (#479)
	Announce                                func()
	AdmissionEvent                          *jsonvalue.Object
	AdmissionDown                           []string
	OwnPane                                 *jsonvalue.Object // the pane a start here runs in (nil: none, or a forwarded start)
	ModelShown                              string            // Model's display name, as its CLI's login check listed it (agy; "" for none)
	// A reroute's bindings (#651): the exact target a lane there restarts on (nil: Resolve --machine), the class it
	// started with ("" for none bound), and the new instance its start made (BoundIdentity; set by the start).
	BoundTarget *Target
	BoundClass  string
	Started     *jsonvalue.Object
	// StartID names this start's retained-checkout intent (#651): a forwarded start's nonce, else one per `lane start`,
	// shared by the attempts of its walk.
	StartID string
}

// AgentArgs are the harness's arguments: full access, the kind's lane arguments, model and effort; agy's session
// settings with trusted, Codex's session-only trust of trusted; Claude's `--autocompact window`; Pi's excluded tools.
func AgentArgs(kind, model, effort string, trusted []string, window string, excluded []string) []string {
	args := append(append([]string{}, Access[kind]...), LaneArgs[kind]...)
	if kind == "agy" {
		args = append(args, "--settings", AgySessionSettings(trusted))
	}
	switch kind {
	case "codex":
		if len(trusted) > 0 {
			args = append(args, "-c", CodexSessionOverride(trusted))
		}
		if model != "" {
			args = append(args, "-m", model)
		}
		if effort != "" {
			args = append(args, "-c", "model_reasoning_effort="+effort)
		}
	case "claude", "agy":
		if window != "" && kind == "claude" {
			args = append(args, "--autocompact", window)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
	default:
		if len(excluded) > 0 {
			args = append(args, "--exclude-tools", strings.Join(excluded, ","))
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		if effort != "" {
			args = append(args, "--thinking", effort)
		}
	}
	return args
}

// AutocompactWindow is a non-coordinator Claude lane's context window on Opus (#142).
const AutocompactWindow = "600k"

// Autocompact is the lane's `--autocompact` window ("" for none); class is its role's class.
func Autocompact(kind, model, class string) string {
	if kind == "claude" && model != "" && strings.Contains(strings.ToLower(model), "opus") && class != ClassCoordinate {
		return AutocompactWindow
	}
	return ""
}

// AgyHeadlessSignin is what a failed agy login check over SSH on Linux adds.
const AgyHeadlessSignin = "on Linux over SSH agy reads no desktop keyring: sign in once for headless use, see " +
	"docs/antigravity.md, \"Linux: sign in for headless use\""

// LoginRemedy is what a failed login check adds.
func LoginRemedy(kind string, overSSH bool, platform string) string {
	if platform == "" {
		platform = runtime.GOOS
	}
	if kind == "agy" && overSSH && strings.HasPrefix(platform, "linux") {
		return " (" + AgyHeadlessSignin + ")"
	}
	return ""
}

// JSONAnswer is a login check's JSON object: its whole stdout, else its last line; nil otherwise.
func JSONAnswer(stdout string) *jsonvalue.Object {
	stripped := pyStrip(stdout)
	lines := splitLines(stripped)
	last := ""
	if len(lines) > 0 {
		last = lines[len(lines)-1]
	}
	for _, text := range []string{stripped, last} {
		if value, err := jsonvalue.DecodeString(text); err == nil {
			if object, ok := value.(*jsonvalue.Object); ok {
				return object
			}
		}
	}
	return nil
}

// LoggedOut is whether a login check's answer is a positive "logged out", the one failure a chain walk skips.
func LoggedOut(kind string, code int, stdout, text string) bool {
	if code != 0 && code != 1 {
		return false
	}
	switch kind {
	case "pi":
		answer := JSONAnswer(stdout)
		return code == 1 && answer != nil && (jsonvalue.Eq(answer.Value("status"), "not_ready") ||
			answer.Value("loggedIn") == false)
	case "claude":
		answer := JSONAnswer(stdout)
		return (answer != nil && answer.Value("loggedIn") == false) || strings.Contains(text, "Not logged in")
	case "codex":
		return strings.Contains(strings.ToLower(text), "not logged in")
	}
	return strings.Contains(strings.ToLower(text), "not logged into antigravity") || text == ""
}

// preflightRun is runText as Preflight calls it (a seam: the Python tests patch starting.subprocess.run).
var preflightRun = runText

// Preflight is the target's own login status command; LoginFailed only when it answered "logged out".
func Preflight(kind, model string, overSSH bool) (string, error) {
	line, _, err := preflight(kind, model, overSSH, PiRoutes{})
	return line, err
}

// agyACPPackage is pi-agy-acp's extension where Pi loads it here (a test's own: a temporary one).
var agyACPPackage = func() string {
	agent := os.Getenv("PI_CODING_AGENT_DIR")
	if agent == "" {
		agent = filepath.Join(shared.Home(), ".pi", "agent")
	}
	return filepath.Join(agent, "packages", "pi-agy-acp", "index.ts")
}

// agyACPPreflight is a pi-agy-acp route's login check (#648): the package installed, then agy's own, `agy models`,
// which must list the route's agy model (Pi's auth check knows no login of agy's).
func agyACPPreflight(model string, overSSH bool) (line, listing string, failure error) {
	if _, err := os.Stat(agyACPPackage()); err != nil {
		return "", "", Fail("pi route %s/%s: the pi-agy-acp package is not installed here (%s): run `installer/sync "+
			"install --yes --components pi` on this machine", AgyACPProvider, model, agyACPPackage())
	}
	line, listing, failure = preflight("agy", "", overSSH, PiRoutes{})
	if failure != nil {
		return "", "", failure
	}
	names := agyModelNames([]byte(listing))
	if len(names) == 0 {
		return "", "", Fail("pi route %s/%s: agy models listed no model this check can read (%s), so %s cannot be "+
			"checked: run `agy models` on this machine", AgyACPProvider, model, orDefault(cut(pyStrip(listing), 160),
			"no output"), jsonvalue.Quote(model))
	}
	if names[model] == "" {
		return "", "", Fail("pi route %s/%s: agy models does not list %s on this machine: name a model it lists "+
			"(agy's model ID, its effort included)", AgyACPProvider, model, jsonvalue.Quote(model))
	}
	return "login ok (pi on agy acp: agy)", listing, nil
}

// preflight is Preflight with the command's stdout (agy's lists its models); a Pi route on an alias or a declared OAuth
// subscription provider (this machine's routes) is checked by its credential's type, never by `pi auth check` (#644).
func preflight(kind, model string, overSSH bool, routes PiRoutes) (line, listing string, failure error) {
	if route := PiRouteOf(model); kind == "pi" && route != nil && strings.ToLower(route.Provider) == AgyACPProvider {
		return agyACPPreflight(route.Model, overSSH)
	}
	commands := map[string][]string{"agy": {"agy", "models"}, "claude": {"claude", "auth", "status"},
		"codex": {"codex", "login", "status"}, "pi": {"pi", "auth", "check", "--model", model, "--json", "--no-refresh"}}
	command, ok := commands[kind]
	if !ok {
		panic("KeyError: " + jsonvalue.Quote(kind))
	}
	if kind == "pi" && model == "" {
		return "login not checked: Pi needs --model for `pi auth check`", "", nil
	}
	if pi := PiRouteOf(model); kind == "pi" && pi != nil && routes.subscription(pi.Provider) {
		line, err := piAliasLogin(pi.Provider)
		return line, "", err
	}
	code, out, errOut, err := preflightRun(command, 30*time.Second, nil)
	if err != nil {
		return "", "", Fail("%s: login check failed (%s)", kind, osErrorText(err))
	}
	text := pyStrip(out + errOut)
	if LoggedOut(kind, code, out, text) {
		return "", "", LoginFailed(fmt.Sprintf("%s is not logged in: %s%s. Login belongs to the user.", kind, cut(text, 300),
			LoginRemedy(kind, overSSH, "")))
	}
	if code != 0 {
		return "", "", Fail("%s: login check failed (exit %d, no logged-out answer): %s", kind, code,
			orDefault(cut(text, 300), "no output"))
	}
	return fmt.Sprintf("login ok (%s)", kind), out, nil
}

// CheckAnswer is a login check's answer: {"login", "cwd", "billing"}.
type CheckAnswer struct{ Login, Cwd, Billing string }

// LoginCheck is the login check of the start's route, here where the lane runs; the route's billing first.
func LoginCheck(args *StartArgs) (CheckAnswer, error) {
	if args.Billing == nil { // a start without --role: its one snapshot, read here (#644)
		path := TablePath()
		if args.RoutePlan != nil {
			path = args.RoutePlan.Path
		} else if args.BillingPlan != nil {
			path = args.BillingPlan.Path
		}
		billing, err := LoadBilling(path)
		if err != nil {
			return CheckAnswer{}, err
		}
		args.Billing = &billing
	}
	line, err := CheckBilling(&args.RoleArgs, nil)
	if err != nil {
		return CheckAnswer{}, err
	}
	cwd := expandUser(args.Cwd)
	if !isDir(cwd) {
		return CheckAnswer{}, Fail("%s is not a directory on this machine", args.Cwd)
	}
	login, listing, err := preflight(args.Kind, args.Model, Forwarded != nil, args.Billing.Pi())
	if err != nil {
		return CheckAnswer{}, err
	}
	args.ModelShown = "" // the walk's earlier entry may have set it
	// A pi-agy-acp route's stays "": Pi shows the model ID, never agy's display name.
	if args.Kind == "agy" {
		args.ModelShown = agyModelNames([]byte(listing))[args.Model]
	}
	return CheckAnswer{login, realpath(absPath(cwd)), line}, nil
}

// absPath is a path made absolute against the working directory.
func absPath(path string) string {
	if absolute, err := filepath.Abs(path); err == nil {
		return absolute
	}
	return path
}

// MarkerText is why a quota marker skips a route.
func MarkerText(marker *jsonvalue.Object) string {
	return fmt.Sprintf("quota marker %s %s", jsonvalue.Str(marker.Value("key")), HoldText(marker))
}

// skip is one entry a walk skipped, with why.
type skip struct {
	route Route
	why   string
}

func skippedText(skipped []skip) string {
	parts := make([]string, len(skipped))
	for index, item := range skipped {
		parts[index] = fmt.Sprintf("%s (%s)", item.route.Shown(), item.why)
	}
	return strings.Join(parts, "; ")
}

// TakenRecord is the record's `route`: the entry taken (1-based), the chain's length and every skip, and for a
// same-vendor fallback (#415) same_vendor_fallback true and its note; nil for entry 1 unskipped. A panel seat's is
// always there, with its primary's number and what pinned it (#645).
func TakenRecord(plan *RoutePlan, index int, skipped []skip) *jsonvalue.Object {
	fallback := sameVendorTaken(plan, index)
	if index == 0 && len(skipped) == 0 && !fallback && plan.Panel == nil {
		return nil
	}
	items := []any{}
	for _, item := range skipped {
		items = append(items, jsonvalue.NewObject("route", item.route.Fields(), "reason", cut(collapseSpaces(item.why), 300)))
	}
	record := jsonvalue.NewObject("index", index+1, "of", len(plan.Routes), "skipped", items)
	if plan.Mode == "pinned" || plan.Panel != nil && plan.Mode != "auto" {
		record.Set("by", plan.OffReason)
	}
	if plan.Panel != nil {
		record.Set("panel_primary", plan.Panel.Candidates[0]+1)
	}
	if fallback {
		record.Set("same_vendor_fallback", true).Set("note", sameVendorWhy)
	}
	return record
}

// withDeferred is a walk's skips as the start taking index reports them: with every same-vendor fallback before index
// in the chain that the walk deferred and has not tried (left: the walk's entries after index), last, so a route
// taken after one says why it was passed over (#415).
func withDeferred(plan *RoutePlan, left []int, index int, skipped []skip) []skip {
	passed := append([]skip{}, skipped...)
	for _, later := range left {
		if plan.Deferred[later] && later < index {
			route := plan.Routes[later]
			passed = append(passed, skip{route, deferredWhy(ModelVendor(route.Model))})
		}
	}
	return passed
}

// deferredWhy is why a walk passed over a same-vendor fallback it deferred (#415).
func deferredWhy(vendor string) string {
	return "vendor " + vendor + " is the authors': deferred until no cross-vendor subscription route is available " +
		"(principle 8)"
}

// sameVendorTaken is whether an auto walk takes index as its same-vendor fallback (#415).
func sameVendorTaken(plan *RoutePlan, index int) bool {
	return plan.Mode == "auto" && plan.Deferred[index]
}

// announce is what a start on index prints once it runs: one FALLBACK: line, the billing line, the route line.
func announce(plan *RoutePlan, index int, skipped []skip, answer CheckAnswer) {
	if fallback := sameVendorTaken(plan, index); plan.Panel != nil {
		announceSeat(plan, index, skipped)
	} else if index != 0 || fallback {
		why := orDefault(plan.OffReason, "None")
		if len(skipped) > 0 {
			why = "skipped " + skippedText(skipped)
		}
		if fallback && len(skipped) > 0 {
			why += "; " + sameVendorWhy
		} else if fallback {
			why = sameVendorWhy
		}
		fmt.Fprintf(stdout, "FALLBACK: role %s: %s -> route %d/%d %s: %s\n", plan.Role, plan.Primary().Shown(), index+1,
			len(plan.Routes), plan.Routes[index].Shown(), why)
	}
	if answer.Billing != "" {
		fmt.Fprintln(stdout, answer.Billing)
	}
	fmt.Fprintln(stdout, plan.Line(index))
}

// activeMarker is ActiveMarker (a seam: the Python tests patch starting.quota.active).
var activeMarker = ActiveMarker

// RoutedCheck walks the role's chain (an auto plan) from entry 1 (plan.First for `lane reroute`), skipping an entry
// an unexpired quota marker names, whose login check answers "logged out", or whose harness came up on its quota or
// credit error before any prompt; any other error stops the start (fail closed). A pinned or off plan starts its one
// entry. check: LoginCheck here, a forwarded attempt's whole start; run: the start itself (nil: check ran it).
func RoutedCheck(args *StartArgs, check func(*StartArgs) (CheckAnswer, error), run func(CheckAnswer) error) (CheckAnswer,
	error) {
	if check == nil {
		check = LoginCheck
	}
	plan := args.RoutePlan
	goOn := func(answer CheckAnswer, say func()) error {
		if run == nil {
			say()
			return nil
		}
		args.Announce = say
		defer func() { args.Announce = nil }()
		return run(answer)
	}
	if plan == nil {
		answer, err := check(args)
		if err != nil {
			return answer, err
		}
		return answer, goOn(answer, func() {
			if answer.Billing != "" {
				fmt.Fprintln(stdout, answer.Billing)
			}
		})
	}
	if plan.Mode != "auto" {
		index := plan.Pinned
		route := plan.Routes[index]
		if marker := activeMarker(route.Kind, route.Model, nil); marker != nil {
			fmt.Fprintf(stdout, "warning: quota marker %s until %s names this route; starting it anyway (%s)\n",
				jsonvalue.Str(marker.Value("key")), UntilText(marker.Value("until"), nil), orDefault(plan.OffReason, "None"))
		}
		Take(&args.RoleArgs, route)
		args.RouteTaken = TakenRecord(plan, index, nil)
		answer, err := check(args)
		if err != nil {
			return answer, err
		}
		return answer, goOn(answer, func() { announce(plan, index, nil, answer) })
	}
	var skipped []skip
	order := plan.WalkOrder()
	for index, why := range plan.FirstWhys {
		if plan.Panel != nil && !slices.Contains(plan.Panel.Candidates, index) {
			continue // a seat's walk never had another vendor's entry to skip (#651)
		}
		if !slices.Contains(order, index) { // an earlier same-vendor fallback a reroute walks again (#415)
			skipped = append(skipped, skip{plan.Routes[index], why})
		}
	}
	for at, index := range order {
		route := plan.Routes[index]
		if why, ok := plan.Skip[index]; ok {
			skipped = append(skipped, skip{route, why})
			continue
		}
		if marker := activeMarker(route.Kind, route.Model, nil); marker != nil {
			skipped = append(skipped, skip{route, MarkerText(marker)})
			continue
		}
		Take(&args.RoleArgs, route)
		passed := withDeferred(plan, order[at+1:], index, skipped)
		args.RouteTaken = TakenRecord(plan, index, passed)
		answer, err := check(args)
		if err != nil {
			switch {
			case isKind(err, startupQuotaErr):
				skipped = append(skipped, skip{route, asLane(err).Reason})
				continue
			case isKind(err, loginFailedErr):
				skipped = append(skipped, skip{route, "login check failed: " + collapseSpaces(errText(err))})
				continue
			case isLane(err) && len(skipped) > 0:
				return answer, FailCode(asLane(err).Code, "role %s: skipped %s, and route %d/%d %s fails: %s", plan.Role,
					skippedText(skipped), index+1, len(plan.Routes), route.Shown(), errText(err))
			}
			return answer, err
		}
		err = goOn(answer, func() { announce(plan, index, passed, answer) })
		if isKind(err, startupQuotaErr) {
			fmt.Fprintf(stdout, "%s; the walk goes on\n", errText(err))
			skipped = append(skipped, skip{route, asLane(err).Reason})
			continue
		}
		return answer, err
	}
	args.RouteTaken = nil
	if plan.Panel != nil {
		return CheckAnswer{}, Fail("%s: skipped %s; nothing was started", plan.Panel.unavailable(plan.Role),
			skippedText(skipped))
	}
	return CheckAnswer{}, Fail("role %s: every route of its chain is skipped: %s; nothing was started", plan.Role,
		skippedText(skipped))
}

var (
	modelPrefix  = regexp.MustCompile(`^claude|[-_. ]`)
	modelSpaces  = regexp.MustCompile(`[-_. ]`)
	modelGeneric = regexp.MustCompile(`(?i)opus|sonnet|haiku|fable|gemini|gpt-|glm|claude max| high| medium`)
)

// modelSettleS bounds the model line's re-reads of a screen still being drawn.
const modelSettleS = 10.0

// AgyBannerS is that bound for agy, which may count as started before it draws its banner (#534).
func AgyBannerS() float64 {
	return shared.ConstantFloat("mux_lane.starting.AGY_BANNER_S", modelSettleS)
}

// ModelLine is the model line from the lane's screen; settleS re-reads a screen still being drawn. shown is the
// model's display name when its CLI draws that and never the ID (agy): only its forms match then.
func ModelLine(name, model, shown string, settleS float64) string {
	parts := strings.Split(strings.ToLower(model), "/")
	wanted := modelPrefix.ReplaceAllString(parts[len(parts)-1], "")
	forms := agyModelForms(shown)
	matches := func(line string) bool {
		if len(forms) > 0 {
			lower := strings.ToLower(line)
			return slices.ContainsFunc(forms, func(form string) bool { return strings.Contains(lower, form) })
		}
		flat := modelSpaces.ReplaceAllString(strings.ToLower(line), "")
		return (wanted != "" && strings.Contains(flat, wanted)) || (wanted == "" && modelGeneric.MatchString(line))
	}
	deadline := time.Now().Add(seconds(settleS))
	for {
		lines := LaneScreen(name)
		if lines == nil {
			return "model: screen not readable"
		}
		for _, line := range lines {
			if matches(line) {
				return "model: " + cut(line, 160)
			}
		}
		if !time.Now().Before(deadline) {
			return "model: no model line on screen; check it before prompting"
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// agyModelForms are the forms agy draws a model's display name in, in lower case: its banner's ("Gemini Carbon
// (High)", as `agy models` lists it) and its status line's ("Gemini Carbon · high"); none without a name.
func agyModelForms(shown string) []string {
	if shown == "" {
		return nil
	}
	lower := strings.ToLower(shown)
	forms := []string{lower}
	if found := agyEffort.FindStringSubmatch(shown); found != nil {
		base := strings.ToLower(found[1])
		forms = append(forms, base+" · "+strings.Trim(lower[len(base):], " ()"))
	}
	return forms
}

// ExistingLane is why name cannot be started again ("" when it can): its start record here, a flat record of that
// name, or a live agent of that name there.
func ExistingLane(name string) string {
	if flat := FlatRecordNote(name); flat != "" {
		return name + ": " + flat
	}
	record := StartRecord(name)
	if record.Len() == 0 {
		record = pointerOf(name)
	}
	if record != nil {
		return RecordedText(name, record)
	}
	if pending := PendingPointer(name); pending != nil {
		return PendingText(name, pending)
	}
	pane := NamedAgentPane(name)
	if pane == "" {
		return ""
	}
	return fmt.Sprintf("an agent named %s already runs (pane %s; another coordinator's lane?): pick another name",
		name, pane)
}

// NameRecorded is why name is recorded here ("" when it is not): a flat record, its start record, its pointer or its
// pending pointer (a live agent of that name alone holds only this machine).
func NameRecorded(name string) string {
	if flat := FlatRecordNote(name); flat != "" {
		return name + ": " + flat
	}
	reason := ExistingLane(name)
	if reason != "" && (StartRecord(name) != nil || Pointer(name) != nil || PendingPointer(name) != nil) {
		return reason
	}
	return ""
}

// pointerOf is Pointer (a seam: the tests' close that drops a pointer between two readings).
var pointerOf = Pointer

// pointerRefusal is why a pointer or pending pointer here holds name, from one reading of each (#407): a close that
// drops the pointer meanwhile never leaves an empty refusal; nil without either.
func pointerRefusal(name string) error {
	if pointer := pointerOf(name); pointer != nil {
		return Fail("%s", RecordedText(name, pointer))
	}
	if pending := PendingPointer(name); pending != nil {
		return Fail("%s", PendingText(name, pending))
	}
	return nil
}

// RecordedText is why name's record (here, or a pointer to another machine's) holds it.
func RecordedText(name string, record *jsonvalue.Object) string {
	where := ""
	if record.Truthy("machine") {
		where = " on " + jsonvalue.Str(record.Value("machine"))
	}
	pane, coordinator := "?", "?"
	if record.Truthy("pane_id") {
		pane = jsonvalue.Str(record.Value("pane_id"))
	}
	if record.Truthy("coordinator") {
		coordinator = jsonvalue.Str(record.Value("coordinator"))
	}
	return fmt.Sprintf("a lane named %s is already recorded (pane %s%s, coordinator %s): pick another name "+
		"(%s-2, or a -<kind> suffix), or release it first with %s close %s when it is done", name, pane, where,
		coordinator, name, Tool, name)
}

// PendingText is why a pending pointer holds name: a start forwarded to a machine that has not confirmed it.
func PendingText(name string, pending *jsonvalue.Object) string {
	branch := ""
	if pending.Truthy("branch") {
		branch = " and its branch " + jsonvalue.Str(pending.Value("branch"))
	}
	machine := jsonvalue.Str(pending.Value("machine"))
	since := time.Unix(0, int64(floatOf(pending.Value("pending"))*1e9)).Format("2006-01-02 15:04")
	return fmt.Sprintf("%s: a start forwarded to %s is not confirmed (its pending pointer, since %s, holds the name%s): "+
		"%s status resolves it once %s answers, keeping the lane if it started there, dropping the pointer if not",
		name, machine, since, branch, Tool, machine)
}

// NamedAgentPane is the pane of a live agent of that name on the current multiplexer ("" for none).
func NamedAgentPane(name string) string {
	backend, err := CurrentBackend()
	if err != nil {
		panic(err)
	}
	return backend.NamedAgent(name)
}

// Admission is a start's admission: the cap line to print and the event its usage-log start row records (the cap
// passed with --force); Refused: why it is refused, with the live lanes there its hint looks at.
type Admission struct {
	Line    string
	Event   *jsonvalue.Object
	Refused string
	Live    []LaneRecordPair
	Down    []string
}

// AdmissionCheck is the cap, under AdmissionLocked when it starts a lane: this machine's lanes against lane-heavy's
// lane budget, refused at it unless --force. report: this machine's lane-heavy report (nil: the budget read here).
func AdmissionCheck(name string, force bool, report *jsonvalue.Object) Admission {
	budget, budgetOK := exactInt(report.Value("lane_budget"))
	origin := report.Value("lane_budget_source")
	if _, isBool := report.Value("lane_budget").(bool); isBool || !budgetOK || budget < 1 {
		value, source, _ := heavy.LaneBudgetInfo()
		budget, origin = int64(value), source
	}
	source := ""
	if jsonvalue.Eq(origin, "LANE_HEAVY_LANE_BUDGET") {
		source = " from LANE_HEAVY_LANE_BUDGET"
	}
	here := NewListing(nil)
	lanes, live := AdmissionCount(name, here.LocalPanes)
	_, unknown := UnknownLanes(name, here)
	line := fmt.Sprintf("lanes on this machine: %d (starts in flight included) of its cap %d (lane-heavy's lane "+
		"budget%s)", lanes, budget, source)
	var notes []string
	for _, backend := range sortedStringKeys(here.Unasked) {
		why := here.Unasked[backend]
		if len(unknown[backend]) > 0 {
			why += fmt.Sprintf(", %d lane(s) not counted", len(unknown[backend]))
		} else if why == "failed" {
			why += ", its lanes counted as gone"
		}
		notes = append(notes, fmt.Sprintf("%s (%s)", backend, why))
	}
	if len(notes) > 0 {
		line += "; not asked: " + strings.Join(notes, ", ")
	}
	down := here.DownNames()
	unseen := 0
	var where []string
	for backend, lanesThere := range unknown {
		unseen += len(lanesThere)
		where = append(where, backend)
	}
	sortStrings(where)
	if int64(lanes+unseen) < budget {
		return Admission{Line: line, Down: down}
	}
	var over, refused, forced string
	if int64(lanes) >= budget {
		over = fmt.Sprintf("%d lane(s) reach the cap of %d", lanes, budget)
		refused, forced = fmt.Sprintf("this machine is at its lane cap: %s (%s)", over, line), "at the cap"
	} else {
		over = fmt.Sprintf("%d lane(s) and %d not asked on %s may reach the cap of %d", lanes, unseen,
			strings.Join(where, ", "), budget)
		refused, forced = fmt.Sprintf("this machine may be at its lane cap: %s (%s)", over, line), "maybe at the cap"
	}
	if !force {
		return Admission{Line: line, Refused: refused, Live: live, Down: down}
	}
	return Admission{Line: fmt.Sprintf("%s; %s, started with --force", line, forced),
		Event: jsonvalue.NewObject("budget", budget, "over", []any{over}, "live", jsonvalue.NewObject("lanes", lanes),
			"forced", "--force"), Down: down}
}

// sortedStringKeys are a map's keys, sorted.
func sortedStringKeys[V any](items map[string]V) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	sortStrings(keys)
	return keys
}

// AdmissionRefusal is a refused admission's error, with the idle or done lanes there to close.
func AdmissionRefusal(verdict Admission) error {
	var closable []string
	for _, row := range verdict.Live {
		var state string
		err := using(RecordBackend(row.Record), func() error {
			look, err := LaneLook(row.Lane, true, nil)
			state = look.State
			return err
		})
		if err != nil {
			return err
		}
		if state != "idle" && state != "done" {
			continue
		}
		result := ""
		func() {
			defer recoverLane()
			view := ViewOf(row.Lane, DefaultCaller, row.Record, false)
			file := view.ResultPath()
			found := ""
			if file != "" {
				found = jsonvalue.Str(LaneResult(file, false).Value("line"))
				if LaneResult(file, false).Value("line") == nil {
					found = ""
				}
			}
			if found != "" {
				result = ", " + jsonvalue.Quote(cut(found, 60))
			} else {
				result = ", no RESULT: line"
			}
		}()
		closable = append(closable, fmt.Sprintf("%s (%s%s)", row.Lane, state, result))
	}
	hint := ""
	if len(closable) > 0 {
		hint = fmt.Sprintf(" Idle or done lanes there: %s; close the accepted ones with %s close <name>...",
			strings.Join(closable, "; "), Tool)
	}
	return Fail("%s. Wait for lanes to finish, pick another machine, or start anyway with --force.%s", verdict.Refused,
		hint)
}

// CapCheck is AdmissionCheck's line to print; its refusal's error.
func CapCheck(name string, force bool, report *jsonvalue.Object) (string, error) {
	verdict := AdmissionCheck(name, force, report)
	if verdict.Refused != "" {
		return "", AdmissionRefusal(verdict)
	}
	return verdict.Line, nil
}

// LaneDepth are the new lane's depth fields: one deeper than its coordinator (a coordinator lane, its `parent`, or a
// root); `orchestrate` only with a coordinate-class role.
func LaneDepth(class string) *jsonvalue.Object {
	fields := jsonvalue.NewObject("depth", 1)
	if Sub != nil {
		fields = jsonvalue.NewObject("depth", Sub.Depth+1, "parent", Sub.Name)
	}
	if class == ClassCoordinate {
		fields.Set("orchestrate", true)
	}
	return fields
}

// DepthRefusal is why this start goes deeper than LANE_MAX_DEPTH allows ("" for none); class is its role's class.
func DepthRefusal(name, class string) string {
	limit, ok := MaxDepth()
	if !ok {
		return fmt.Sprintf("%s: LANE_MAX_DEPTH is not a whole number >= 0; nothing was started (unset it for the "+
			"default, one level below the root)", name)
	}
	depth, who := 0, "a root"
	if Sub != nil {
		depth, who = Sub.Depth, "coordinator lane "+Sub.Name
	}
	if depth > limit {
		return fmt.Sprintf("%s: %s is at depth %d, beyond LANE_MAX_DEPTH=%d, so it starts no lanes; start %s from a "+
			"root coordinator or a coordinator lane above it", name, who, depth, limit, name)
	}
	if class == ClassCoordinate && depth+1 > limit {
		where := ""
		if Sub != nil {
			where = "from a root coordinator, or "
		}
		return fmt.Sprintf("%s: a coordinator lane started by %s would be at depth %d, beyond LANE_MAX_DEPTH=%d; start "+
			"%s %swithout --role coordinator", name, who, depth+1, limit, name, where)
	}
	return ""
}

// OwnerFacingRefusal is why this start may not be --owner-facing ("" when it may, or is not): only a coordinator lane
// answers to the owner, only a root starts one, and only on its own machine in this version (#470). Read after
// StartRole (Sub) and the role's class; nothing was started.
func OwnerFacingRefusal(args *StartArgs) string {
	switch {
	case !args.OwnerFacing:
		return ""
	case args.Class != ClassCoordinate:
		return "--owner-facing needs --role coordinator"
	case args.Machine != "" || Forwarded != nil:
		return "--owner-facing is local only in this version: no --machine"
	case Sub != nil || CallerLane(nil) != "":
		return "--owner-facing is started only from a root, not from a lane"
	}
	return ""
}

// Start is `lane start` here: typed here, or forwarded from another machine (then the coordinator is the one the
// envelope names and, without --workspace, the lane opens in the session or workspace labeled like the
// coordinator's).
func Start(args *StartArgs) (int, error) {
	if args.StartID == "" {
		args.StartID = startIDOf(args)
	}
	record := StatePath(args.Name, ".lane")
	if err := os.MkdirAll(StateDir(), 0o777); err != nil {
		return 0, err
	}
	if flat := FlatRecordNote(args.Name); flat != "" {
		return 0, Fail("%s: %s", args.Name, flat)
	}
	if StartRecord(args.Name) != nil {
		if reason := ExistingLane(args.Name); reason != "" {
			return 0, Fail("%s", reason)
		}
	}
	envelope := Forwarded
	var own *jsonvalue.Object
	if envelope == nil {
		if found, err := OwnPane(); err == nil {
			own = found
		} else if !isLane(err) {
			return 0, err
		}
	}
	if args.Workspace != "" {
		mux, err := CurrentBackend()
		if err != nil {
			return 0, err
		}
		if args.Workspace, err = mux.ResolveWorkspace(args.Workspace); err != nil {
			return 0, err
		}
	}
	run := func(answer CheckAnswer) error {
		var coordinator, coordinatorWorkspace any
		if envelope != nil {
			coordinator = strOrNone(envelope.Coordinator())
		} else {
			if args.Workspace == "" {
				if own == nil {
					found, err := OwnPane()
					if err != nil {
						return err
					}
					own = found
				}
				args.Workspace = jsonvalue.Str(own.Value("workspace_id"))
			}
			args.OwnPane = own
			if own != nil {
				coordinator = own.Value("pane_id")
			}
			coordinatorWorkspace = strOrNone(args.Workspace)
		}
		if Sub != nil {
			coordinator = Sub.Pane
			coordinatorWorkspace = strOrNone(orDefault(Sub.Workspace, args.Workspace))
		}
		return startOnRoute(args, record, answer.Cwd, answer.Login, coordinator, coordinatorWorkspace)
	}
	if _, err := RoutedCheck(args, nil, run); err != nil {
		return 0, err
	}
	return 0, nil
}

func startOnRoute(args *StartArgs, record, cwd, login string, coordinator, coordinatorWorkspace any) error {
	if reason := ExistingLane(args.Name); reason != "" {
		return Fail("%s", reason)
	}
	report := HeavyReport(false) // asked before the admission lock
	var verdict Admission
	var flight *Flight
	err := AdmissionLocked("", func() error {
		if Duplicate(args.Name) {
			return Fail("another %s start or close of %s is running or already recorded it: pick another name", Tool,
				args.Name)
		}
		verdict = AdmissionCheck(args.Name, args.Force, report)
		if verdict.Refused == "" {
			var err error
			// Its branch and checkout, so a start of that branch to another machine sees it (#407).
			flight, err = ReserveWith(args.Name, "", jsonvalue.NewObject("branch", strOrNone(args.WtBranch), "cwd", cwd))
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if flight == nil {
		return AdmissionRefusal(verdict)
	}
	defer Release(flight)
	fmt.Fprintln(stdout, verdict.Line)
	args.AdmissionEvent, args.AdmissionDown = verdict.Event, verdict.Down
	claimed, releaseClaim, err := LaneClaim(args.Name)
	if err != nil {
		return err
	}
	defer releaseClaim()
	taken := func() error {
		return Fail("another %s start or close of %s is running or already recorded it: pick another name", Tool,
			args.Name)
	}
	if !claimed {
		return taken()
	}
	// A start of the name forwarded from here while this one was admitted (it holds another admission lock) left its
	// pointer or pending pointer: the name is taken (#407).
	if err := pointerRefusal(args.Name); err != nil {
		return err
	}
	reservation := -1
	err = RecordsLocked(nil, true, func() error {
		if err := os.MkdirAll(filepath.Dir(record), 0o777); err != nil {
			return err
		}
		fd, err := syscall.Open(record, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0o644)
		if err == syscall.EEXIST {
			return taken()
		}
		if err != nil {
			return &os.PathError{Op: "open", Path: record, Err: err}
		}
		reservation = fd
		return nil
	})
	if err != nil {
		return err
	}
	defer syscall.Close(reservation)
	return startReserved(args, record, reservation, cwd, login, coordinator, coordinatorWorkspace)
}

// isReservation is whether path is the empty inode this start reserved (fd kept open keeps its inode number).
func isReservation(path string, fd int) bool {
	var current, held syscall.Stat_t
	if syscall.Lstat(path, &current) != nil || syscall.Fstat(fd, &held) != nil {
		return false
	}
	return current.Size == 0 && current.Dev == held.Dev && current.Ino == held.Ino
}

// randomHex is secrets.token_hex(n).
func randomHex(n int) string {
	data := make([]byte, n)
	rand.Read(data)
	return hex.EncodeToString(data)
}

// startReserved opens the lane's pane, writes its record and starts its harness, then says so.
func startReserved(args *StartArgs, record string, reservation int, cwd, login string, coordinator,
	coordinatorWorkspace any) error {
	up, err := startHarness(args, record, reservation, cwd, coordinator, coordinatorWorkspace)
	if err != nil {
		if StartRecord(args.Name) != nil { // it runs, its start not over (a dialog): its events are told all the same
			sayListener(args)
		}
		return err
	}
	resumed := ""
	if up.resume != "" {
		resumed = ", resuming its session"
	}
	settle := 0.0
	if up.trust != "" {
		settle = modelSettleS
	} else if args.Kind == "agy" {
		settle = AgyBannerS()
	}
	fmt.Fprintf(stdout, "started %s: tab %s, pane %s, %s in %s%s; %s; %s\n", args.Name, up.tab, up.pane, args.Kind,
		up.cwd, resumed, login, ModelLine(args.Name, args.Model, args.ModelShown, settle))
	if up.trust != "" {
		fmt.Fprintln(stdout, up.trust)
	}
	listening := sayListener(args)
	if resumed != "" && args.OwnerFacing {
		fmt.Fprintln(stdout, "next: check the model line above; it answers to the owner in its pane: arm no wait on it")
	} else if resumed != "" && listening {
		fmt.Fprintln(stdout, "next: check the model line above; your listener tells you its events")
	} else if resumed != "" && rewoken(args.Name) {
		fmt.Fprintln(stdout, "next: check the model line above; its events reach you by themselves: arm no wait")
	} else if resumed != "" {
		fmt.Fprintf(stdout, "next: check the model line above, then arm a wait or watch on it (%s watch %s)\n", Tool,
			args.Name)
	} else {
		wait := noWaitFor(args.OwnerFacing, listening)
		if wait == "" && rewoken(args.Name) {
			wait = rewokenSend
		}
		fmt.Fprintf(stdout, "next: check the model line above, then %s brief %s (writes the assignment) and %s send %s "+
			"--brief%s\n", Tool, args.Name, Tool, args.Name, wait)
	}
	if line := startGap(args.Name, args.OwnerFacing, args.ResendsBrief); line != "" && !listening {
		fmt.Fprintln(stdout, line)
	}
	return nil
}

// noWaitFor is what a printed send command adds for an owner-facing lane (nobody waits on it) and for a caller whose
// listener tells it the lane's events.
func noWaitFor(ownerFacing, listening bool) string {
	if ownerFacing {
		return " --no-wait (it answers to the owner: arm no wait on it)"
	}
	if listening {
		return " --no-wait (your listener tells you its events)"
	}
	return ""
}

// harnessUp is what a start that runs prints.
type harnessUp struct{ pane, tab, cwd, trust, resume string }

// startHarness is start_reserved up to its `finally`: anything that fails before the harness runs removes what this
// call created (its pane, its record); a harness that runs says its route and loses `starting`.
func startHarness(args *StartArgs, record string, reservation int, cwd string, coordinator,
	coordinatorWorkspace any) (up harnessUp, failure error) {
	pane, tab := "", ""
	var data *jsonvalue.Object
	started := false
	envelope := Forwarded
	var releaseClaims []func()
	closeClaims := func() {
		for _, release := range releaseClaims {
			release()
		}
		releaseClaims = nil
	}
	ownsRecord := func() bool {
		return isReservation(record, reservation) || (data != nil && SameIdentity(StartRecord(args.Name), data))
	}
	trust := ""
	// The start's retained-checkout intent (#651): written before anything is made, resolved below.
	intentWritten, intentFresh, touched, treeMade := false, false, false, false
	defer func() {
		recovered := recover()
		if recovered != nil || failure != nil {
			if !started {
				owns := false
				RecordsLocked(nil, true, func() error { owns = ownsRecord(); return nil })
				if pane != "" && owns {
					ClosePaneID(pane)
				}
				RecordsLocked(nil, true, func() error {
					if ownsRecord() {
						os.Remove(record)
						os.Remove(filepath.Dir(record))
						os.Remove(filepath.Dir(filepath.Dir(record)))
					}
					return nil
				})
			}
		}
		if intentWritten {
			resolveIntent(args, data, started, recovered != nil || failure != nil, intentFresh, touched, treeMade,
				cwd)
		}
		closeClaims()
		if started && args.Announce != nil {
			say := args.Announce
			args.Announce = nil
			say()
		}
		if started && data != nil {
			UpdateRecord(record, func(current *jsonvalue.Object) bool {
				if !SameIdentity(current, data) {
					return false
				}
				current.Delete("starting")
				// A kept brief's result name, never reused by a new brief: reserved only here, under the records lock
				// with the ownership check, so a start rolled back or superseded, or a close that archived the lane
				// meanwhile, leaves no reservation behind (re-review #2 of PR #323).
				if data.Truthy("brief_result") {
					ReserveResult(args.Name, jsonvalue.Str(data.Value("brief_result")))
				}
				return true
			}, false, nil)
		}
		if recovered != nil {
			panic(recovered)
		}
	}()
	generation := randomHex(8)
	mux, err := CurrentBackend()
	if err != nil {
		return up, err
	}
	// Every refusal that needs no bundle comes before one is received: a refused start unpacks nothing here (#407).
	if envelope != nil && args.WtBranch != "" {
		if err := worktreeNames(args.WtBranch, args.Base); err != nil {
			return up, err
		}
	}
	if err := LeftBehindHolder(args.Name, cwd, args.WtBranch, envelope); err != nil { // one holder per branch (#407)
		return up, err
	}
	releaseBase := func() {}
	if envelope != nil {
		release, err := ReceiveBaseBundle(cwd, envelope, args)
		if err != nil {
			return up, err
		}
		releaseBase = release
		defer release()
	}
	if envelope != nil && args.WtBranch != "" {
		if err := ForwardedBase(cwd, args.WtBranch, args.Base); err != nil {
			return up, err
		}
	}
	if args.WtBranch != "" && args.StartID != "" { // before the first effect that may retain a checkout (#651)
		_, existed, err := noteIntent(args.Name, args.StartID, intentUnknown, jsonvalue.NewObject("branch",
			args.WtBranch, "repo", cwd))
		if err != nil {
			return up, Fail("%s: its retained-checkout intent could not be written (%s): nothing was made",
				args.Name, strings.TrimSuffix(errText(err), "."))
		}
		intentWritten, intentFresh = true, !existed
		if !existed {
			fmt.Fprintf(stdout, "checkout intent %s: written before its worktree is made (%s cleanup %s reconciles "+
				"what a start cut short leaves)\n", args.StartID, Tool, args.Name)
		}
	}
	StartTouched = true // from here on a failure may leave a session, a worktree or a pane behind
	workspace := args.Workspace
	var created *jsonvalue.Object
	if envelope != nil && args.Workspace == "" {
		label, _ := envelope.Caller.Value("session").(string)
		if rex, ok := mux.(*RexBackend); ok {
			if workspace, created, err = rex.HostSession(label); err != nil {
				return up, err
			}
		} else {
			if workspace, created, err = ProjectWorkspace(label, cwd, args.Name); err != nil {
				return up, err
			}
			if created != nil {
				pane = jsonvalue.Str(created.Object("root_pane").Value("pane_id"))
			}
		}
	}
	rootPane := ""
	if created != nil {
		rootPane, _ = created.Object("root_pane").Value("pane_id").(string)
	}
	if envelope != nil && args.WtBranch != "" && args.Base != nil && *args.Base != "" &&
		PrimaryBranch(cwd) == args.WtBranch {
		// git-ff-default would move the very branch ForwardedBase found at --base's commit (#407).
		fmt.Fprintf(stdout, "fresh main skipped (--base pins %s, the primary checkout's branch)\n", args.WtBranch)
	} else {
		fmt.Fprintln(stdout, LaneFreshMain(cwd, args.Name, rootPane))
	}
	if args.WtBranch != "" {
		touched = true
		tree, err := MakeWorktree(cwd, args.WtBranch, args.Base)
		if err != nil {
			return up, err
		}
		if !tree.Truthy("path") {
			why := "no answer"
			if tree.Truthy("error") {
				why = jsonvalue.Str(tree.Value("error"))
			}
			return up, Fail("worktree for %s: %s", args.WtBranch, why)
		}
		cwd = realpath(jsonvalue.Str(tree.Value("path"))) // one spelling wherever it is recorded or reported (#679)
		treeMade = true
		if intentWritten {
			if _, _, err := noteIntent(args.Name, args.StartID, "", jsonvalue.NewObject("path", cwd, "action",
				tree.Value("action"))); err != nil {
				return up, err
			}
		}
		releaseBase() // the branch holds the base commit now: its private bundle ref goes (#407)
		line := fmt.Sprintf("worktree: %s %s at %s", jsonvalue.Str(tree.Value("action")), jsonvalue.Str(tree.Value("branch")), cwd)
		if tree.Truthy("base") {
			line += " from " + jsonvalue.Str(tree.Value("base"))
		}
		if tree.Truthy("base_ignored") {
			line += " (the branch exists: --base ignored)"
		}
		if tree.Has("upstream") {
			if tree.Truthy("upstream") {
				line += ", tracking " + jsonvalue.Str(tree.Value("upstream"))
			} else {
				line += ", no upstream"
			}
		}
		fmt.Fprintln(stdout, line)
		if tree.Truthy("note") {
			fmt.Fprintln(stdout, "warning: "+jsonvalue.Str(tree.Value("note")))
		}
	}
	if !args.ShareCwd {
		claimed, release, err := CwdClaim(cwd)
		if err != nil {
			return up, err
		}
		releaseClaims = append(releaseClaims, release)
		other := ""
		if !claimed {
			other = fmt.Sprintf("another %s start in flight", Tool)
		}
		var down []string
		for _, name := range args.AdmissionDown {
			if name != mux.Name() {
				down = append(down, name)
			}
		}
		takenText := ""
		if other == "" {
			holder, err := CwdTaken(args.Name, cwd, down)
			if err != nil {
				if !isLane(err) {
					return up, err
				}
				takenText = fmt.Sprintf("cannot tell whether a loomux-job works in %s (%s): one writer per worktree", cwd,
					errText(err))
			}
			other = holder
		}
		if other != "" {
			takenText = fmt.Sprintf("%s already works in %s: one writer per worktree", other, cwd)
		}
		if takenText != "" {
			if args.WtBranch != "" {
				return up, Fail("%s. Pick another --wt-branch, or pass --share-cwd for a read-only lane", takenText)
			}
			fmt.Fprintf(stdout, "warning: %s (a writer needs its own: --wt-branch)\n", takenText)
		}
	}
	env := [][2]string{{shared.LaneVar, args.Name}, {shared.LaneVar + "_GENERATION", generation}}
	if args.OwnerFacing {
		env = append(env, [2]string{shared.LaneReportsToVar, ReportsToUser})
	}
	if args.Class == ClassAdvise {
		env = append(env, [2]string{shared.LaneNotifyVar, shared.LaneNotifyOwner})
	}
	env = append(env, LaneEnvByKind[args.Kind]...)
	env = append(env, piRouteEnv(args)...) // an alias lane's admitted route (#644)
	var seeded []string
	if contains(SessionTrust, args.Kind) {
		var note string
		seeded, note = SessionTrustOf(args.Kind, cwd)
		fmt.Fprintln(stdout, note)
	}
	resume := ""
	if args.Resume != nil {
		resume = *args.Resume
	}
	window := Autocompact(args.Kind, args.Model, args.Class)
	argv := []string{args.Kind}
	if resume != "" {
		resumed, err := ResumeArgv(args.Kind, resume)
		if err != nil {
			return up, err
		}
		argv = append(argv, resumed...)
	}
	argv = append(argv, AgentArgs(args.Kind, args.Model, args.Effort, seeded, window,
		PiExcludedTools(args.Class, args.OwnerFacing))...)
	open := func() error { // opens the lane's pane and records it
		anchor, side, err := advisorAnchor(args, mux, workspace, coordinator)
		if err != nil {
			return err
		}
		var opened *jsonvalue.Object
		if anchor != "" {
			opened, err = mux.SplitLane(args.Name, anchor, side, workspace, cwd, env, argv, generation)
		} else {
			opened, err = mux.OpenLane(args.Name, workspace, cwd, created, args.WtBranch != "", env, argv, generation)
		}
		if err != nil {
			return err
		}
		pane = jsonvalue.Str(opened.Object("root_pane").Value("pane_id"))
		tab = jsonvalue.Str(opened.Object("tab").Value("tab_id"))
		if opened.Truthy("workspace_id") {
			workspace = jsonvalue.Str(opened.Value("workspace_id"))
		}
		data = startData(args, mux, pane, tab, workspace, cwd, coordinator, coordinatorWorkspace, generation, window,
			resume, envelope)
		return RecordsLocked(nil, true, func() error {
			if !isReservation(record, reservation) {
				return Fail("%s: start reservation changed; stopped without replacing it", args.Name)
			}
			if err := writeJSON(record, data.Copy().Set("starting", true)); err != nil {
				return err
			}
			args.Started = BoundIdentity(data) // the instance this start made: a reroute's resend is bound to it (#651)
			return nil
		})
	}
	if args.Class == ClassAdvise && args.OwnPane != nil {
		// One at a time, from the look for the last advisor to this one's record: two starts at once stay one column.
		err = lockedIn("advisors.lock", open)
	} else {
		err = open()
	}
	if err != nil {
		return up, err
	}
	closeClaims()
	err = RecordsLocked(nil, true, func() error {
		if !SameIdentity(StartRecord(args.Name), data) {
			return Fail("%s: start record changed; stopped without updating it", args.Name)
		}
		forced := any(nil)
		if args.AdmissionEvent != nil {
			forced = true
		}
		UsageRecord("start", "target", args.Name, "kind", args.Kind, "backend", mux.Name(), "caller", coordinator,
			"forced", forced, "role", strOrNone(args.Role), "role_class", strOrNone(args.Class), "generation", generation)
		return nil
	})
	if err != nil {
		return up, err
	}
	Log(StatePath(args.Name, ".log"), startedLine(args, tab, pane, envelope, resume))
	if trust, err = startAgent(args, mux, pane, cwd, env, argv, envelope, &started); err != nil {
		return up, err
	}
	return harnessUp{pane, tab, cwd, trust, resume}, nil
}

// advisorAnchor is the pane an advisor lane is split from, and on which side (#640): below the newest live advisor of this
// coordinator in workspace, else right of the coordinator's own pane; "" for a tab of its own: any other class, a
// forwarded start, and one with no pane of its own in workspace. A pane that took over a dead advisor's ID is none.
func advisorAnchor(args *StartArgs, mux LaneBackend, workspace string, coordinator any) (string, string, error) {
	if args.Class != ClassAdvise || args.OwnPane == nil || !jsonvalue.Eq(args.OwnPane.Value("workspace_id"), workspace) {
		return "", "", nil
	}
	rows, err := mux.Panes(nil)
	if err != nil {
		return "", "", err
	}
	live := map[string]bool{}
	for _, row := range rows {
		if pane, ok := row.Value("pane_id").(string); ok && jsonvalue.Eq(row.Value("workspace_id"), workspace) {
			live[pane] = true
		}
	}
	anchor, newest := "", 0.0
	for _, lane := range LaneRecords(".lane") {
		record := lane.Record
		pane, _ := record.Value("pane_id").(string)
		if !live[pane] || !AdviseRecord(record) || RecordBackend(record) != mux.Name() || record.Truthy("machine") ||
			record.Truthy("coordinator_machine") || !jsonvalue.Eq(record.Value("coordinator"), coordinator) ||
			(anchor != "" && floatOf(record.Value("started")) <= newest) {
			continue
		}
		if record.Has("instance") {
			where, err := InstanceOf(mux, pane)
			if err != nil {
				return "", "", err
			}
			if where == nil || !jsonvalue.Eq(record.Value("instance"), where.Instance) {
				continue
			}
		}
		anchor, newest = pane, floatOf(record.Value("started"))
	}
	if anchor != "" {
		return anchor, SplitBelow, nil
	}
	own, _ := args.OwnPane.Value("pane_id").(string)
	return own, SplitRight, nil
}

// startData is the lane's start record.
func startData(args *StartArgs, mux LaneBackend, pane, tab, workspace, cwd string, coordinator, coordinatorWorkspace any,
	generation, window, resume string, envelope *Envelope) *jsonvalue.Object {
	data := jsonvalue.NewObject("pane_id", pane, "tab_id", tab, "workspace_id", strOrNone(workspace), "kind", args.Kind,
		"cwd", cwd, "coordinator", coordinator, "coordinator_workspace", coordinatorWorkspace, "started", now(),
		"generation", generation)
	data.Update(PaneIdentity(mux, pane))
	if session := callerSession(); session != "" && envelope == nil { // a start run here, by its caller (#601)
		data.Set(sessionField, session)
	}
	if args.WtBranch != "" {
		// Its repository's network origin (null for none): its coordinator's holder of the branch across machines.
		data.Set("branch", args.WtBranch).Set("origin", strOrNone(shared.NormalizeRemote(GitOrigin(cwd))))
	}
	if args.Model != "" {
		data.Set("model", args.Model)
	}
	if args.Effort != "" {
		data.Set("effort", args.Effort)
	}
	if window != "" {
		data.Set("autocompact", window)
	}
	if args.Role != "" {
		data.Set("role", args.Role).Set("role_class", args.Class)
		if args.About != "" {
			data.Set(roleAboutField, args.About) // as of this start: a later edit of the table does not change it (#643)
		}
	}
	if args.OwnerFacing {
		data.Set("reports_to", ReportsToUser)
	}
	if args.Placement != nil {
		data.Set("placement", args.Placement)
	}
	if len(args.Authors) > 0 {
		data.Set("authors", stringsAny(args.Authors))
	}
	if len(args.ReviewFor) > 0 {
		data.Set("review_for", stringsAny(args.ReviewFor))
	}
	data.Update(LaneDepth(args.Class))
	if args.RouteTaken.Len() > 0 {
		data.Set("route", args.RouteTaken)
	}
	if seat := seatOf(&args.RoleArgs); seat != nil {
		data.Set(panelSeatKey, seat.Record())
	}
	if kept := BriefFields(nilObject(args.KeepBrief)); kept.Len() > 0 {
		data.Update(kept) // its result name is reserved once the start owns its record and runs (Start's defer)
	}
	if resume != "" {
		data.Set("resume", resume)
	}
	if envelope != nil {
		data.Set("coordinator_machine", envelope.Machine())
		if target, ok := envelope.Caller.Value("target").(string); ok {
			data.Set("machine_label", target)
		}
		if nonce, ok := envelope.Start.Value("nonce").(string); ok {
			data.Set("start_nonce", nonce) // the caller's pending pointer confirms its own start by it (#407)
		}
	}
	data.Update(ParentFields(envelope))
	if mux.Name() != "herdr" {
		data.Set("backend", mux.Name())
	}
	return data
}

// startedLine is the lane log's start line.
func startedLine(args *StartArgs, tab, pane string, envelope *Envelope, resume string) string {
	line := fmt.Sprintf("started tab=%s pane=%s kind=%s", tab, pane, args.Kind)
	if envelope != nil {
		line += " for " + envelope.Machine()
	}
	if resume != "" {
		line += " resumed its session"
	}
	if taken := args.RouteTaken; taken.Len() > 0 {
		line += fmt.Sprintf(" on route %s/%s of role %s", jsonvalue.Str(taken.Value("index")), jsonvalue.Str(taken.Value("of")),
			orDefault(args.Role, "None"))
		items, _ := jsonvalue.List(taken.Value("skipped"))
		for _, item := range items {
			route := jsonvalue.Get(item, "route")
			var values []string
			if object, ok := route.(*jsonvalue.Object); ok {
				for _, key := range object.Keys() {
					values = append(values, jsonvalue.Str(object.Value(key)))
				}
			}
			line += ", skipped " + strings.Join(values, "/")
		}
	}
	return line
}

// startAgent starts the harness in its pane: a quota or credit error at startup rolls the start back (StartupQuota),
// any other startup error leaves the lane running; a dialog at startup is a trust dialog answered under the
// same-origin rule, else exit 3.
func startAgent(args *StartArgs, mux LaneBackend, pane, cwd string, env [][2]string, argv []string, envelope *Envelope,
	started *bool) (string, error) {
	err := mux.StartAgent(args.Name, args.Kind, pane, env, argv)
	if refusal := piConfigurationRefusal(args, env); refusal != nil {
		return "", refusal // never started: rolled back, never a quota or a walk (#644)
	}
	if err == nil {
		*started = true
		return "", nil
	}
	if isKind(err, startupErr) {
		label := ""
		if envelope != nil {
			label, _ = envelope.Caller.Value("target").(string)
		}
		backend := ""
		if mux.Name() == "rex" {
			backend = "rex"
		}
		reason := QuotaOnStartup(args.Name, args.Kind, args.Model, backend, asLane(err).Detail, label)
		if reason == "" {
			*started = true
			return "", nil
		}
		kept := ""
		if args.WtBranch != "" {
			kept = fmt.Sprintf("; its worktree %s is kept", cwd)
		}
		model := ""
		if args.Model != "" {
			model = "/" + args.Model
		}
		return "", StartupQuota(fmt.Sprintf("%s: %s%s came up on a quota or credit error before any prompt: rolled back "+
			"(no pane, no record%s): %s", args.Name, args.Kind, model, kept, reason), reason)
	}
	if !isLane(err) {
		return "", err
	}
	text := errText(err)
	if strings.Contains(text, "login_required") {
		*started = true
		return "", FailCode(3, "%s: a login blocker for the user, who signs in to agy in that pane (read it with %s); "+
			"never sign in for them", text, ReadCommand(args.Name))
	}
	if !strings.Contains(text, "agent_not_ready") {
		return "", err
	}
	*started = true
	if args.Kind == "claude" || args.Kind == "agy" || args.Kind == "codex" {
		return AcceptTrust(args.Name, pane, cwd, args.Kind)
	}
	return "", FailCode(3, "%s (%s) stopped on a dialog at startup: read it in full with %s, then %s", args.Name, pane,
		ReadCommand(args.Name), DialogRule)
}

// ForwardStart is `start --machine M`: the role resolved here, each attempted route forwarded with its role label and
// the coordinator's trust decision; the target checks its billing and login there. Retry-safe (#407): an in-flight
// entry and the name's claim hold the name against any other start here; a pending pointer, written before anything
// is forwarded, holds the name and the branch until the target answers; the pointer replaces it once a lane of this
// start (its nonce) runs there, even when the start then failed, and it goes when nothing ran there. A timeout or a
// dropped connection leaves it pending: `lane status` resolves it, never a second start. A --base commit origin lacks
// travels in a bundle from the clone of this process's working directory (MakeBaseBundle; a placed start's only from
// its --cwd clone here, made by placement), only once the target says --cwd there is a clone of that clone's origin
// and it speaks BundleInterface (bundleTargetWhy); a placed start's target that refuses it created nothing there. A
// placed start, and a placed lane's reroute, pass this machine's [billing] first.
func ForwardStart(args *StartArgs) (int, error) {
	if flat := FlatRecordNote(args.Name); flat != "" {
		return 0, Fail("%s: %s", args.Name, flat)
	}
	recorded := func() string { return NameRecorded(args.Name) }
	if reason := recorded(); reason != "" {
		return 0, Fail("%s", reason)
	}
	var target Target
	var err error
	if args.BoundTarget != nil { // a reroute's lane there restarts on its exact recorded target, never resolved anew
		target = *args.BoundTarget
	} else if target, err = Resolve(args.Machine); err != nil {
		return 0, err
	}
	bundle := args.BaseBundle // the --base commit origin lacks, sent in the start's envelope (#407)
	// A placed start's bundle comes only from its --cwd clone, made by placement: never this process's own directory's
	// (a base placement found on origin there needs none).
	if !args.Placed && bundle == nil && args.WtBranch != "" && args.Base != nil {
		here, _ := os.Getwd()
		if bundle, err = MakeBaseBundle(here, args.WtBranch, *args.Base); err != nil {
			return 0, err
		}
	}
	if bundle != nil {
		if why := bundleTargetWhy(target, args.Cwd, bundle); why != "" {
			if args.Placed { // only the question of which repository --cwd is went there: nothing was created
				return 0, &placedFallbackError{fmt.Sprintf("%s: its base cannot travel there in a bundle: %s",
					target.Label, why)}
			}
			return 0, bundleRefusal(bundle.Ref, bundle.Commit, why)
		}
	}
	session := ""
	if args.Workspace == "" {
		if own, err := OwnPane(); err == nil {
			if mux, err := CurrentBackend(); err == nil {
				session = mux.WorkspaceLabel(jsonvalue.Str(own.Value("workspace_id")))
			}
		} else if !isLane(err) {
			return 0, err
		}
	}
	taken := func() error {
		return Fail("another %s start or close of %s is running or already recorded it: pick another name", Tool,
			args.Name)
	}
	var flight *Flight
	err = AdmissionLocked(target.Label, func() error {
		if Duplicate(args.Name) {
			return taken()
		}
		// Under the machine's admission lock, before this start's own entry: of two starts of one branch there, the
		// first is admitted and the second refused, never both (#407).
		if holder := BranchHolder(args.Name, target.Label, args.Cwd, args.WtBranch); holder != "" {
			return Fail("%s: --wt-branch %s in %s on %s is held by %s: one writer per branch; pick another branch, or "+
				"resolve that start first (%s status)", args.Name, args.WtBranch, args.Cwd, target.Label, holder, Tool)
		}
		var err error
		fields := jsonvalue.NewObject("branch", strOrNone(args.WtBranch), "cwd", args.Cwd)
		if args.Origin != "" {
			fields.Set("origin", args.Origin) // a placed start's: placement finds the branch's holder by it
		}
		flight, err = ReserveWith(args.Name, target.Label, fields)
		return err
	})
	if err != nil {
		return 0, err
	}
	defer Release(flight)
	claimed, releaseClaim, err := LaneClaim(args.Name)
	if err != nil {
		return 0, err
	}
	defer releaseClaim()
	if !claimed {
		return 0, taken()
	}
	if reason := recorded(); reason != "" { // a start that ended while this one waited for the claim
		return 0, Fail("%s", reason)
	}
	if bundle != nil { // said once admitted here: a start refused before travels nowhere
		commits := fmt.Sprintf("%d commits", bundle.Commits)
		if bundle.Commits == 1 {
			commits = "1 commit"
		}
		fmt.Fprintf(stdout, "base %s (%s) is not on origin: it travels to %s in a bundle (%s, %d bytes)\n",
			bundle.Ref, cut(bundle.Commit, 12), target.Label, commits, len(bundle.Data))
	}
	nonce, coordinator := tokenHex(16), CoordinatorPane()
	if Sub != nil {
		coordinator = Sub.Pane // as the target records it (callerObject)
	}
	placed := jsonvalue.NewObject()
	if args.Origin != "" {
		placed.Set("origin", args.Origin)
	}
	if args.Placement != nil {
		placed.Set("placement", args.Placement)
	}
	if err := WritePending(args.Name, target, nonce, args.WtBranch, args.Cwd, coordinator, placed); err != nil {
		return 0, err
	}
	keepPending := false
	defer func() {
		if !keepPending {
			DropPending(args.Name, nonce)
		}
	}()
	plan := args.RoutePlan
	var origins *jsonvalue.Object
	var started *Answer // the answer whose records show this start's lane running there
	var unconfirmed error
	var kept *jsonvalue.Object // the checkout an attempt of this start kept there (#679), as its target last said it
	// The caller's refusal table of a placed start (#650), on what its answers show: no answer (unconfirmed) never
	// moves it; an attempt that touched anything there (touchedThere) keeps every later one of its walk there; a
	// target that never ran it (NotRun: no SSH session, no `lane`, an older interface) moves it; a terminal refusal
	// (terminal: true, an envelope or any other refusal of the forwarding itself) never does, whatever created says;
	// a typed refusal before anything was made (created: false) moves it, a seat's failed login only once the walk
	// over its vendor's routes there ran out.
	fallback := "" // the last attempt of a placed start created nothing there, and may move: why
	touched, terminal := false, false
	seat := seatOf(&args.RoleArgs)
	attempts := 0
	attempt := func(_ *StartArgs) (CheckAnswer, error) {
		attempts++
		fallback = ""
		if attempts > 1 {
			if reason := StartRefusal("", true); reason != "" {
				return CheckAnswer{}, Fail("%s", reason)
			}
		}
		// Placement never loosens this machine's [billing]: checked here before anything is forwarded, at a placed
		// start and at a placed lane's reroute (its PLACEMENT record kept, #407).
		if args.Placed || args.Placement != nil {
			if _, err := CheckBilling(&args.RoleArgs, nil); err != nil {
				return CheckAnswer{}, err
			}
		}
		trust := jsonvalue.NewObject()
		if args.Kind == "claude" || args.Kind == "agy" || args.Kind == "codex" {
			if origins == nil {
				origins = TrustedOrigins()
			}
			trust = origins
		}
		argv := []string{"start", args.Name, "--kind", args.Kind, "--cwd", args.Cwd}
		optional := []struct {
			flag  string
			value *string
		}{{"--model", nonEmpty(args.Model, args.HasModel)}, {"--effort", nonEmpty(args.Effort, args.HasEffort)},
			{"--workspace", nonEmpty(args.Workspace, args.Workspace != "")},
			{"--wt-branch", nonEmpty(args.WtBranch, args.WtBranch != "")}, {"--base", args.Base}, {"--resume", args.Resume}}
		for _, item := range optional {
			if item.value != nil {
				if item.flag == "--base" && bundle != nil {
					argv = append(argv, item.flag, bundle.Commit) // the commit, never a name that may differ there
					continue
				}
				argv = append(argv, item.flag, *item.value)
			}
		}
		if args.Force {
			argv = append(argv, "--force")
		}
		if args.ShareCwd {
			argv = append(argv, "--share-cwd")
		}
		if args.Arch != "" {
			argv = append(argv, "--arch", args.Arch) // the target refuses another architecture
		}
		route := jsonvalue.NewObject("role", strOrNone(args.Role), "role_class", strOrNone(args.Class), "trust", trust)
		if args.About != "" {
			route.Set(roleAboutField, args.About) // additive: an older target ignores it, and its brief shows none (#643)
		}
		route.Update(ParentRoute())
		route.Set("taken", nilObject(args.RouteTaken))
		explicit := []any{}
		if plan != nil {
			route.Set("routed", plan.Routed)
			explicit = stringsAny(plan.Explicit)
		} else {
			route.Set("routed", nil)
		}
		route.Set("explicit", explicit)
		if len(args.Authors) > 0 {
			route.Set("authors", stringsAny(args.Authors))
		}
		if len(args.ReviewFor) > 0 {
			route.Set("review_for", stringsAny(args.ReviewFor))
		}
		if kept := BriefFields(nilObject(args.KeepBrief)); kept.Len() > 0 {
			route.Set("brief", kept)
		}
		route.Set("nonce", nonce)
		command := NewCommand(argv...)
		if args.WtBranch != "" {
			// Read after this start's own flight entry: its target's LeftBehindHolder (#407).
			holders := leftBehindFor(args.WtBranch, args.Name)
			route.Set("holders", holders)
			if len(holders) > 0 {
				command.Interface = max(command.Interface, HoldersInterface) // a target on 3 refuses it, never ignores them
			}
		}
		if args.Role != "" { // a target on 5 refuses it before it reads it, never reads the class verbs wrong (#649)
			command.Interface = max(command.Interface, ClassInterface)
		}
		if seat != nil { // a target on 4 refuses it before it reads it, never ignores the seat (#650)
			route.Set(panelSeatKey, seat.Record())
			command.Interface = max(command.Interface, PanelSeatInterface)
		}
		if bundle != nil {
			command.Interface = max(command.Interface, BundleInterface) // a target on 3 refuses it, never ignores the bundle
			command.File(BundleFile(bundle))
			route.Set("base_bundle", jsonvalue.NewObject("file", len(command.Files)-1, "commit", bundle.Commit, "ref",
				bundle.Ref, "origin", bundle.Origin))
		}
		command.Lanes, command.Start = []string{args.Name}, route
		if session != "" {
			command.Caller = jsonvalue.NewObject("session", session)
		}
		answer, err := Call(target, command, CallOptions{Timeout: ShortS(), Relay: true})
		if err != nil {
			if failure := asLane(err); failure == nil || !failure.NotRun {
				unconfirmed = err // it may have run there: the pending pointer stays
			} else if args.Placed && !touched {
				fallback = errText(err)
				return CheckAnswer{}, Fail("%s", fallback)
			}
			return CheckAnswer{}, err
		}
		if StartedHere(answer, args.Name, nonce) != nil {
			started = answer
		}
		touched = touched || touchedThere(answer, started != nil)
		kept = laterIntent(kept, keptIntent(answer, args.WtBranch))
		if answer.Trailer.Value("terminal") == true || answer.Refused() != "" {
			terminal = true
			return CheckAnswer{}, FailCode(max(min(answer.Code, 3), 1), "start on %s refused (exit %d): %s; nothing was "+
				"created there, and it is never tried on another machine", target.Label, answer.Code,
				orDefault(LastError(answer), jsonvalue.Str(answer.Trailer.Value("message"))))
		}
		// A placed start refused there before anything was made (an additive trailer flag an older target never
		// sends), while no attempt of its walk touched anything there: the walk stops, and the start moves on from
		// this route, so an earlier route elsewhere is never passed over for a later one there (#407); a seat's failed
		// login walks its vendor's routes there first, and moves once they ran out (#650).
		if args.Placed && !touched && started == nil && answer.Code != 0 && answer.Trailer.Value("created") == false {
			fallback = fmt.Sprintf("%s: %s", target.Label, orDefault(LastError(answer), fmt.Sprintf("exit %d",
				answer.Code)))
			if seat != nil && answer.Trailer.Truthy("login_failed") {
				return CheckAnswer{}, LoginFailed(fallback)
			}
			return CheckAnswer{}, Fail("%s", fallback)
		}
		if answer.Trailer.Truthy("login_failed") {
			return CheckAnswer{}, LoginFailed(fmt.Sprintf("%s: %s", target.Label, LastError(answer)))
		}
		code := 1
		if answer.Code == 1 || answer.Code == 2 || answer.Code == 3 {
			code = answer.Code
		}
		nothing := ""
		if answer.Trailer.Value("created") == false {
			nothing = "; nothing was created there"
		}
		if reason, ok := answer.Trailer.Value("startup_quota").(string); ok {
			applyQuota(answer.Trailer)
			failure := StartupQuota(fmt.Sprintf("%s: %s", target.Label, LastError(answer)), reason)
			failure.Code = code
			return CheckAnswer{}, failure
		}
		if answer.Code != 0 {
			return CheckAnswer{}, FailCode(code, "start on %s failed (exit %d): %s%s", target.Label, answer.Code,
				LastError(answer), nothing)
		}
		if started == nil {
			unconfirmed = Fail("%s: %s reported no record of the lane it started: read it there", args.Name,
				target.Label)
			return CheckAnswer{}, unconfirmed
		}
		return CheckAnswer{Login: "", Cwd: args.Cwd}, nil
	}
	_, walked := RoutedCheck(args, attempt, nil)
	if started == nil && unconfirmed == nil && fallback != "" && !touched && !terminal {
		return 0, &placedFallbackError{fallback}
	}
	if started == nil {
		if unconfirmed != nil {
			keepPending = true
			// An earlier attempt kept a checkout, but this start may run there: no record yet. Its resolution writes it
			// once the lane is proven absent there, never when it ran (#679).
			if kept != nil {
				if err := KeepPendingIntent(args.Name, nonce, kept); err != nil {
					fmt.Fprintf(stderr, "%s: an attempt of its start left a checkout intent on %s, which its pending pointer "+
						"could not note (%s): if no lane runs there, run %s cleanup %s on %s\n", args.Name, target.Label,
						errText(err), Tool, args.Name, target.Label)
				}
			}
			if walked == nil {
				walked = unconfirmed
			}
			return 0, Fail("%s. The start of %s on %s is not confirmed: its pending pointer here holds the name and "+
				"its branch, and no other start takes them; %s status resolves it once %s answers (the lane is kept "+
				"if it started there, the pointer dropped if not)", strings.TrimSuffix(errText(walked), "."),
				args.Name, target.Label, Tool, target.Label)
		}
		// Before the pending pointer goes: the worktree this start kept there keeps its branch held here (#679).
		if kept != nil && !leaveKept(args.Name, nonce, jsonvalue.NewObject("machine", target.Label, "backend",
			strOrNone(target.Backend), "target", strOrNone(target.SSHTarget), "branch", args.WtBranch, "origin",
			strOrNone(args.Origin)), kept) {
			keepPending = true
		}
		return 0, walked
	}
	applyAnswer(started)
	identity := StartedHere(started, args.Name, nonce)
	if err := ConfirmPending(args.Name, target, identity, args.WtBranch); err != nil {
		keepPending = true
		return 0, err
	}
	args.Started = BoundIdentity(merge(Expected(identity), jsonvalue.NewObject("machine", target.Label)))
	if walked != nil {
		sayListener(args)
		return 0, walked // it runs there, and its pointer binds it, but its start failed (a dialog, a login blocker)
	}
	label, ok := shared.BackendLabels[target.Backend]
	if !ok {
		label = "?"
	}
	fmt.Fprintf(stdout, "forwarded to %s (%s): %s commands on %s run there; this machine keeps its pointer and your "+
		"cursors\n", target.Label, label, Tool, args.Name)
	listening := sayListener(args) // its stream to that machine may not serve the lane yet
	if line := startGap(args.Name, args.OwnerFacing, args.ResendsBrief); line != "" && !listening {
		fmt.Fprintln(stdout, line)
	}
	return 0, nil
}

// leaveKept writes the left-behind record of the checkout the failed start nonce of lane kept (where: its machine,
// branch and origin, as its pending pointer has them) and says so (#679). false when it could not be written: the
// pending pointer, which then carries the intent, must stay, and its resolution writes the record (ResolvePending).
func leaveKept(lane, nonce string, where, kept *jsonvalue.Object) bool {
	label := where.Str("machine")
	record, err := LeaveIntent(lane, where, kept)
	if err != nil {
		held := "holds the name and the branch"
		if fault := KeepPendingIntent(lane, nonce, kept); fault != nil {
			held = fmt.Sprintf("could not note it either (%s): %s cleanup %s on %s reports it", errText(fault), Tool, lane,
				label)
		}
		fmt.Fprintf(stderr, "%s: its start kept the worktree %s on %s, but its left-behind record could not be written "+
			"(%s): its pending pointer stays and %s\n", lane, kept.Str("path"), label, osErrorText(err), held)
		return false
	}
	if record != nil {
		fmt.Fprintf(stdout, "left behind by the failed start: %s; %s cleanup %s removes it there, losing nothing\n",
			leftBehindText(record), Tool, lane)
	} else {
		fmt.Fprintf(stdout, "%s: its failed start left %s\n", lane, unrecordedText(lane, label, kept))
	}
	return true
}

// touchedThere is whether a forwarded start's answer shows it touched anything there (#650): its lane runs (started),
// its retained-checkout intent is kept (retained, or unknown: a worktree it may have half made, #651), its harness
// came up on a quota error (after its worktree was made), or it failed with no `created: false` and no terminal
// refusal (an older target says nothing more of what it made).
func touchedThere(answer *Answer, started bool) bool {
	if started {
		return true
	}
	if intent, ok := answer.Trailer.Value("checkout_intent").(*jsonvalue.Object); ok && intent.Value("state") != intentLive {
		return true
	}
	if answer.Trailer.Has("startup_quota") {
		return true
	}
	return answer.Code != 0 && answer.Trailer.Value("created") != false && answer.Trailer.Value("terminal") != true &&
		answer.Refused() == ""
}

// StartedHere is the identity of lane in a target's answer when it is the lane of the start nonce names (it runs
// there: a pane); nil otherwise.
func StartedHere(answer *Answer, lane, nonce string) *jsonvalue.Object {
	identity, _ := answer.Trailer.Object("records").Value(lane).(*jsonvalue.Object)
	if identity == nil || !identity.Truthy("pane_id") || !jsonvalue.Eq(identity.Value("start_nonce"), nonce) {
		return nil
	}
	return identity
}

// ConfirmPending replaces the lane's pending pointer by its pointer: identity is the lane its start made there, of
// branch ("" for none). A start that reports another branch, a path that is not absolute and clean or an origin that
// is not a normalized one is not taken: its pending pointer stays (#407).
func ConfirmPending(lane string, target Target, identity *jsonvalue.Object, branch string) error {
	if reason := identityRefusal(identity, branch); reason != "" {
		return Fail("%s on %s reported %s: its pointer is not written, its pending pointer stays; read it there", lane,
			target.Label, reason)
	}
	coordinator := jsonvalue.Str(identity.Value("coordinator"))
	if !identity.Truthy("coordinator") {
		coordinator = CoordinatorPane()
	}
	// a placed start's origin, branch and PLACEMENT record stay with its pointer (#407)
	if pending := PendingPointer(lane); pending != nil &&
		jsonvalue.Eq(pending.Value("nonce"), identity.Value("start_nonce")) {
		identity = merge(jsonvalue.NewObject(), identity)
		for _, key := range []string{"origin", "branch", "placement"} {
			if pending.Truthy(key) && !identity.Truthy(key) {
				identity.Set(key, pending.Value(key))
			}
		}
	}
	if err := WritePointer(lane, target, identity, coordinator); err != nil {
		return err
	}
	Supersede(target.Label, identity.Str("branch"), identity.Str("cwd")) // its pointer holds them again (#407)
	DropPending(lane, jsonvalue.Str(identity.Value("start_nonce")))
	return nil
}

// identityRefusal is why a target's record of a start of branch is not taken ("" when it is).
func identityRefusal(identity *jsonvalue.Object, branch string) string {
	theirs, _ := identity.Value("branch").(string)
	if theirs != branch {
		return fmt.Sprintf("branch %s, not %s", jsonvalue.Quote(theirs), jsonvalue.Quote(branch))
	}
	if branch == "" {
		return ""
	}
	if !BranchName.MatchString(branch) || strings.Contains(branch, "..") {
		return fmt.Sprintf("an invalid branch %s", jsonvalue.Quote(branch))
	}
	if !cleanPath(identity.Str("cwd")) {
		return fmt.Sprintf("an invalid worktree path %s", jsonvalue.Quote(identity.Str("cwd")))
	}
	if value, ok := identity.Get("origin"); ok && value != nil {
		if origin, isText := value.(string); !isText || !validOrigin(origin) {
			return fmt.Sprintf("an invalid origin %s", jsonvalue.Quote(jsonvalue.Str(value)))
		}
	}
	return ""
}

// BranchHolder is who holds branch in cwd on machine label for another start than lane: a pending pointer or a start
// in flight here naming them ("" for none, and for no branch). A lane running there is the target's to refuse (one
// writer per worktree).
func BranchHolder(lane, label, cwd, branch string) string {
	if branch == "" {
		return ""
	}
	same := func(record *jsonvalue.Object) bool {
		where, ok := record.Value("cwd").(string)
		return ok && jsonvalue.Eq(record.Value("machine"), label) && jsonvalue.Eq(record.Value("branch"), branch) &&
			filepath.Clean(where) == filepath.Clean(cwd) // /repo and /repo/ are one checkout there
	}
	for _, row := range PendingPointers() {
		if row.Lane != lane && same(row.Record) {
			return fmt.Sprintf("the unconfirmed start of %s (its pending pointer)", row.Lane)
		}
	}
	for _, row := range FlightEntries(false) {
		if row.Lane != lane && same(row.Entry) {
			return fmt.Sprintf("the start of %s in flight here", row.Lane)
		}
	}
	return ""
}

// nonEmpty is a given value as a pointer (nil when not given).
func nonEmpty(value string, given bool) *string {
	if !given {
		return nil
	}
	return &value
}

// ParentRoute is a forwarded start's parent: the coordinator lane it runs in, with its machine, start identity and
// depth; empty for a root's start.
func ParentRoute() *jsonvalue.Object {
	if Sub == nil {
		return jsonvalue.NewObject()
	}
	record := StartRecord(Sub.Name)
	return jsonvalue.NewObject("parent", jsonvalue.NewObject("name", Sub.Name, "machine", ThisMachine(), "depth", Sub.Depth,
		"generation", record.Value("generation")))
}

// forwardedClass is a forwarded start's role class: the one its envelope names, typed (the coordinator's table
// resolved it; since #649 every role-bearing start carries one, at ClassInterface). A role name out of shape or retired,
// one named like a harness (as ReadTable refuses it), a missing or unknown class (the spelling before #649 included),
// or one a protected role refuses, is refused: no class is ever guessed from the role's name.
func forwardedClass(role, given any) (string, error) {
	text, ok := role.(string)
	class, named := given.(string)
	_, harness := Access[text]
	bound, protected := BoundClasses[text]
	known := ok && RoleName.MatchString(text) && RetiredRoles[text] == "" && !harness && named &&
		contains(RoleClasses, class) && (!protected || class == bound)
	if !known {
		what := jsonvalue.Repr(role)
		if given != nil {
			what += " of class " + jsonvalue.Repr(given)
		} else {
			what += " without a class"
		}
		return "", Fail("the forwarded start names an unknown role %s (a role with a class: %s; %s)%s; nothing "+
			"was started here", what, strings.Join(RoleClasses, ", "), boundNames(), legacyHint(given))
	}
	return class, nil
}

// boundNames are the protected roles with their class, as a refusal names them.
func boundNames() string {
	named := make([]string, len(Roles))
	for index, role := range Roles {
		named[index] = fmt.Sprintf("role %s is class %s", role, BoundClasses[role])
	}
	return strings.Join(named, ", ")
}

// legacyHint is what a refusal adds for a class spelled as before #649: which machine to sync.
func legacyHint(given any) string {
	if given != LegacyCoordinatorClass {
		return ""
	}
	return fmt.Sprintf(": class %s is the spelling before #649 of %s, so the caller's lane is older than this one; sync "+
		"the mux component there", jsonvalue.Quote(LegacyCoordinatorClass), ClassCoordinate)
}

// classWithoutRole is the refusal of a forwarded start carrying a class but no role (#649): a class comes only with its
// role, and a roleless start's class is null.
func classWithoutRole(given any) string {
	return fmt.Sprintf("the forwarded start carries class %s without a role (a class comes only with its role; a "+
		"roleless start's class is null)%s; nothing was started here", jsonvalue.Repr(given), legacyHint(given))
}

// ForwardedRoute is a forwarded start's route as the coordinator resolved it: its role label and chain entry for the
// record, and what this machine's billing check needs.
func ForwardedRoute(args *StartArgs, envelope *Envelope) error {
	if err := orchestratorRefusal("the forwarded start of "+args.Name, args.Kind, args.Model); err != nil {
		return err
	}
	route := envelope.Start
	if nonce, ok := route.Get("nonce"); ok && !noncePattern.MatchString(textOf(nonce)) {
		return Fail("the forwarded start carries an invalid start nonce %s; nothing was started here",
			jsonvalue.Repr(nonce))
	}
	role := route.Value("role")
	args.Class, args.About = "", ""
	if role == nil && route.Value("role_class") != nil { // refused before anything in ForwardedMain too
		return Fail("%s", classWithoutRole(route.Value("role_class")))
	}
	if role != nil {
		class, err := forwardedClass(role, route.Value("role_class"))
		if err != nil {
			return err
		}
		// Its caller's about, never this machine's table's; bounded again here, and one that is no text is dropped.
		args.Class, args.About = class, roleAbout(textOf(route.Value(roleAboutField)))
	}
	args.Role, _ = role.(string)
	args.RoutePlan = nil
	// This machine's billing, read once for the start (#644): its own [billing.pi_aliases] classify the forwarded
	// route, never the coordinator's, and CheckBilling reads this snapshot.
	billing, err := LoadBilling(TablePath())
	if err != nil {
		return err
	}
	args.Billing = &billing
	parent, err := ForwardedParent(envelope)
	if err != nil {
		return err
	}
	if parent != nil {
		Sub = parent
	}
	if taken, ok := route.Value("taken").(*jsonvalue.Object); ok {
		args.RouteTaken = taken
	} else if from, ok := route.Value("fallback_from").(*jsonvalue.Object); ok {
		args.RouteTaken = RouteOf(jsonvalue.NewObject("fallback", from))
	}
	if kept := BriefFields(route.Value("brief")); kept.Len() > 0 {
		args.KeepBrief = kept
	} else {
		args.KeepBrief = nil
	}
	args.Authors, args.ReviewFor = textList(route.Value("authors")), textList(route.Value("review_for"))
	if err := forwardedSeatRoute(args, route, billing.Pi()); err != nil {
		return err
	}
	// A seat of the authors' vendor is the owner's explicit request (#645): the review check's same-vendor case alone
	// gives way to it, its other checks hold.
	if err := forwardedReviewRefusal(args, args.Seat != nil || forwardedSameVendor(args, route, billing.Pi())); err != nil {
		return err
	}
	if args.Role != "" {
		var explicit []string
		items, _ := jsonvalue.List(route.Value("explicit"))
		for _, item := range items {
			explicit = append(explicit, jsonvalue.Str(item))
		}
		args.BillingPlan = &BillingPlan{Path: TablePath(), Routed: route.Value("routed") == true, Explicit: explicit}
	}
	return nil
}

// forwardedSameVendor is whether a forwarded start's envelope says the coordinator's walk took its route as the
// same-vendor fallback (#415): its taken entry says so, on a routed start with no explicit flag and no pin; anything
// else (an envelope from a binary before it, a pinned or explicit start) is no fallback, so fails closed. Whatever the
// envelope says, the fallback is a fresh subscription route: never on --resume (a pin of its own harness) and never
// a metered route (checkedSameVendor refuses the flag there in a table), aliases this machine's Pi subscription routes.
func forwardedSameVendor(args *StartArgs, route *jsonvalue.Object, aliases PiRoutes) bool {
	if args.Resume != nil || routeMetered(Route{Kind: args.Kind, Model: args.Model}, aliases) {
		return false
	}
	taken, ok := route.Value("taken").(*jsonvalue.Object)
	if !ok || taken.Value("same_vendor_fallback") != true || taken.Has("by") || route.Value("routed") != true {
		return false
	}
	explicit, isList := route.Value("explicit").([]any)
	return isList && len(explicit) == 0
}

// forwardedReviewRefusal is the target's own author check of a forwarded start of a review-class role (#415), as
// orchestratorRefusal is its own model check: a review start names its authors, and its model is of a known vendor
// other than theirs, unless the coordinator's walk took it as the same-vendor fallback (fallback).
func forwardedReviewRefusal(args *StartArgs, fallback bool) error {
	if args.Class != ClassReview {
		return nil
	}
	if len(args.Authors) == 0 {
		return Fail("the forwarded review start of %s names no authors (sent by a lane engine older than #415?): a "+
			"review start needs them (--for or --author), so a route of their vendor is never taken; nothing was "+
			"started here", args.Name)
	}
	for _, author := range args.Authors {
		if !authorValue.MatchString(author) {
			return Fail("the forwarded review start of %s names an invalid author %s (an author is a lowercase vendor "+
				"name, as --author takes it); nothing was started here", args.Name, jsonvalue.Quote(author))
		}
	}
	vendor := ModelVendor(args.Model)
	switch {
	case vendor == "" || vendor == VendorOther:
		return Fail("the forwarded review start of %s: model %s is of no known vendor, so it cannot be told apart "+
			"from the authors' %s (docs/principles.md, principle 8); nothing was started here", args.Name,
			jsonvalue.Quote(args.Model), authorsNamed(args.Authors, args.ReviewFor))
	case contains(args.Authors, vendor) && !fallback:
		return Fail("the forwarded review start of %s: model %s is of the authors' %s: a review is never of its "+
			"authors' vendor (docs/principles.md, principle 8); nothing was started here", args.Name, args.Model,
			authorsNamed(args.Authors, args.ReviewFor))
	}
	return nil
}

// resolveIntent is the start's retained-checkout intent once it ends (#651): a lane that runs (or whose record stays,
// its start not over) supersedes it; a failure after its worktree was made marks it retained; a failure in making it
// leaves it unknown; a failure before any checkout drops it when this attempt wrote it. What is kept is said, and a
// forwarded start's caller gets it in its trailer.
func resolveIntent(args *StartArgs, data *jsonvalue.Object, started, failed, fresh, touched, treeMade bool,
	cwd string) {
	runs := started || (data != nil && SameIdentity(StartRecord(args.Name), data))
	var kept *jsonvalue.Object
	var err error
	switch {
	case runs:
		_, _, err = noteIntent(args.Name, args.StartID, intentLive, nil)
	case !failed:
		return
	case treeMade:
		kept, _, err = noteIntent(args.Name, args.StartID, intentRetained, jsonvalue.NewObject("path", cwd))
	case touched:
		kept = readJSON(intentPath(args.Name, args.StartID)) // its worktree may be half made: unknown
	case fresh:
		dropUntouched(args.Name, args.StartID)
	default:
		kept = readJSON(intentPath(args.Name, args.StartID)) // an earlier attempt's, never downgraded
	}
	if err != nil {
		fmt.Fprintf(stdout, "warning: checkout intent %s of %s could not be updated (%s): %s cleanup %s reports it\n",
			args.StartID, args.Name, errText(err), Tool, args.Name)
		kept = readJSON(intentPath(args.Name, args.StartID))
	}
	if kept != nil {
		fmt.Fprintf(stdout, "%s: kept; %s cleanup %s reports it\n", intentText(kept), Tool, args.Name)
	}
	if Forwarded != nil && ForwardResult != nil {
		state := any(nil)
		if kept != nil {
			made := ""
			if treeMade {
				made = cwd
			}
			state = reportedIntent(kept, made)
		} else if runs {
			state = jsonvalue.NewObject("start_id", args.StartID, "state", intentLive)
		}
		ForwardResult.Set("checkout_intent", state)
	}
}
