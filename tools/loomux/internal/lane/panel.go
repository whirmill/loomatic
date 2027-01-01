package lane

// The panel seat (#645; owner, 2026-12-30): `lane start --role review --panel-vendor V` starts one review on vendor V's
// own subscription routes of the role's chain, the authors' vendor included, when the owner asks for one reviewer per
// vendor. A same-vendor seat is an extra opinion, never the cross-vendor review of docs/principles.md, principle 8.
// `lane reroute` restarts a seat as a seat of its vendor, on the vendor's candidates after the one it failed on (#651),
// on its own machine when it runs on another one (#686). Across machines (#650): a seat runs here, on --machine or
// where placement puts it; its envelope carries it at PanelSeatInterface, and the target checks it again
// (checkedSeatEnvelope, forwardedSeatRoute).

import (
	"fmt"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// panelSeatKey is the start record's, and a status row's, seat: {"vendor", "same_vendor"}.
const panelSeatKey = "panel_seat"

// sameVendorSeatNote is what the start, status, the brief and the result say of a seat of an author's vendor.
const sameVendorSeatNote = "same-vendor panel seat: never the cross-vendor review"

// PanelSeat is a panel start's seat on its plan: the vendor asked for, whether it is an author's, and the entries
// (0-based) of the role's chain it may take, in chain order; the first is its primary.
type PanelSeat struct {
	Vendor     string
	SameVendor bool
	Candidates []int
}

// checkedPanel normalizes args.PanelVendor and refuses what no panel seat takes, before the table is read.
func checkedPanel(args *RoleArgs) error {
	if args.Role == "" && !args.HasRole {
		return Fail("--panel-vendor needs --role %s (or another review-class role): the seat is taken from that role's "+
			"chain; nothing was started", ReviewRole)
	}
	vendor := strings.ToLower(strings.TrimSpace(args.PanelVendor))
	if !contains(KnownVendors, vendor) {
		return Fail("--panel-vendor %s: the vendor is one of %s; nothing was started", jsonvalue.Quote(args.PanelVendor),
			strings.Join(KnownVendors, ", "))
	}
	args.PanelVendor = vendor
	var given []string
	for _, flag := range []struct {
		name  string
		given bool
	}{{"--kind", args.HasKind}, {"--model", args.HasModel}, {"--effort", args.HasEffort}, {"--resume", args.Resume != nil}} {
		if flag.given {
			given = append(given, flag.name)
		}
	}
	if len(given) > 0 {
		return Fail("--panel-vendor %s takes vendor %s's routes of the role's chain as they are: drop %s (--route N picks "+
			"one of them); nothing was started", vendor, vendor, strings.Join(given, ", "))
	}
	return nil
}

// panelPlan is the plan of a panel seat: the walk over the vendor's subscription entries only (auto with one entry
// too), the entry --route N names, or the first one with --no-fallback. Neither the authors' skip nor the same-vendor
// fallback's order (#415) applies: a flagged entry is an ordinary candidate.
func panelPlan(args *RoleArgs, chain []Route, path string) (*RoutePlan, error) {
	vendor := args.PanelVendor
	seat := &PanelSeat{Vendor: vendor, SameVendor: contains(args.Authors, vendor)}
	for index, route := range chain {
		if ModelVendor(route.Model) == vendor && !meteredEntry(route) {
			seat.Candidates = append(seat.Candidates, index)
		}
	}
	if len(seat.Candidates) == 0 {
		return nil, Fail("--panel-vendor %s: %s (its chain in %s; `lane route %s` shows it); nothing was started", vendor,
			seat.unavailable(args.Role), path, args.Role)
	}
	plan := &RoutePlan{Role: args.Role, Routes: chain, Path: path, Mode: "auto", Routed: true, Panel: seat,
		Order: seat.Candidates}
	switch {
	case args.Route != nil:
		number := *args.Route
		if !slices.Contains(seat.Candidates, number-1) {
			return nil, Fail("--route %d is no subscription route of vendor %s in role %s's chain in %s (its: %s); nothing "+
				"was started", number, vendor, args.Role, path, seat.numbers())
		}
		plan.Mode, plan.OffReason, plan.Pinned = "pinned", fmt.Sprintf("--route %d", number), number-1
	case args.NoFallback:
		plan.Mode, plan.OffReason, plan.Pinned = "off", "--no-fallback", seat.Candidates[0]
	case args.WalkFrom > 0: // a reroute: the vendor's candidates after the entry the seat failed on (#651)
		var later []int
		for _, index := range seat.Candidates {
			if index >= args.WalkFrom {
				later = append(later, index)
			}
		}
		if len(later) == 0 {
			return nil, Fail("--panel-vendor %s: role %s's chain in %s has no subscription route of vendor %s after route "+
				"%d (its: %s): nothing to walk on to (--route N starts one of them); nothing was started", vendor, args.Role, path, vendor,
				args.WalkFrom, seat.numbers())
		}
		whys := make([]string, args.WalkFrom)
		for index := 0; index < args.WalkFrom-1; index++ {
			whys[index] = fmt.Sprintf("not taken before route %d", args.WalkFrom)
			for _, item := range args.WalkSkipped {
				if item.route.Same(chain[index]) {
					whys[index] = item.why
					break
				}
			}
		}
		whys[args.WalkFrom-1] = orDefault(args.WalkWhy, fmt.Sprintf("lane reroute after route %d", args.WalkFrom))
		plan.Order, plan.First, plan.FirstWhys = later, args.WalkFrom, whys
	}
	return plan, nil
}

// unavailable is why a seat has no route to start on.
func (s *PanelSeat) unavailable(role string) string {
	return fmt.Sprintf("no available subscription route of vendor %s in role %s", s.Vendor, role)
}

// numbers are the seat's candidates as the chain's route numbers (1-based).
func (s *PanelSeat) numbers() string {
	parts := make([]string, len(s.Candidates))
	for at, index := range s.Candidates {
		parts[at] = fmt.Sprint(index + 1)
	}
	if len(parts) == 1 {
		return "route " + parts[0]
	}
	return "routes " + strings.Join(parts, ", ")
}

// Record is the seat as the start record keeps it.
func (s *PanelSeat) Record() *jsonvalue.Object {
	return jsonvalue.NewObject("vendor", s.Vendor, "same_vendor", s.SameVendor)
}

// PanelSeatOf is a start record's (or a status row's) panel seat; nil for any other lane.
func PanelSeatOf(record *jsonvalue.Object) *jsonvalue.Object {
	seat, _ := record.Value(panelSeatKey).(*jsonvalue.Object)
	return seat
}

// sameVendorSeat is whether a recorded seat is of an author's vendor.
func sameVendorSeat(seat *jsonvalue.Object) bool { return seat.Value("same_vendor") == true }

// SeatText is a recorded seat with its route (always the full chain's index and length), as the start, status, the
// brief and the result say it.
func SeatText(seat, route *jsonvalue.Object) string {
	vendor := orDefault(seat.Str("vendor"), "?")
	text := fmt.Sprintf("panel seat %s: %s", vendor, routeNumber(route))
	if by := route.Str("by"); by != "" {
		text += " (" + by + ")"
	}
	if skipped := skippedOf(route); len(skipped) > 0 {
		primary := "?"
		if value, ok := route.Get("panel_primary"); ok {
			primary = jsonvalue.Str(value)
		}
		text += fmt.Sprintf(", FALLBACK within %s from route %s: skipped %s", vendor, primary, strings.Join(skipped, "; "))
	}
	return text
}

// RecordedRouteText is a record's route: a panel seat's (SeatText), else the role's (RouteText).
func RecordedRouteText(role any, route, seat *jsonvalue.Object) string {
	if seat != nil {
		return SeatText(seat, route)
	}
	return RouteText(role, route)
}

// announceSeat is announce for a panel seat: a FALLBACK line only after an automatic skip, the seat's line, the
// same-vendor note.
func announceSeat(plan *RoutePlan, index int, skipped []skip) {
	seat := plan.Panel
	if len(skipped) > 0 {
		fmt.Fprintf(stdout, "FALLBACK within %s: role %s: %s -> route %d/%d %s: skipped %s\n", seat.Vendor, plan.Role,
			plan.Primary().Shown(), index+1, len(plan.Routes), plan.Routes[index].Shown(), skippedText(skipped))
	}
	fmt.Fprintf(stdout, "%s; vendor %s's subscription entries: %s\n", SeatText(seat.Record(), TakenRecord(plan, index, nil)),
		seat.Vendor, seat.numbers())
	if seat.SameVendor {
		fmt.Fprintln(stdout, "NOTE: "+sameVendorSeatNote)
	}
}

// panelRestart is what a seat's coordinator does when `lane reroute` cannot restart it as a seat.
func panelRestart(seat *jsonvalue.Object) string {
	return "close it and start a new seat with --panel-vendor " + orDefault(seat.Str("vendor"), "?")
}

// seatOnEnvelope is whether a forwarded start's envelope carries a panel seat: its panel_seat, or a taken route's
// panel_primary (either alone is a seat, and is checked as one).
func seatOnEnvelope(start *jsonvalue.Object) bool {
	taken, _ := start.Value("taken").(*jsonvalue.Object)
	return start.Has(panelSeatKey) || taken.Has("panel_primary")
}

// checkedSeatEnvelope is the target's early check of a forwarded panel seat (#650), right after the envelope is read
// and before any marker, scratch, bundle or worktree: "" for an envelope that carries none, or a seat whose fields are
// whole; else why it is refused, a terminal refusal (refuseTerminal: no caller moves it to another machine). The
// checks of its argv (the model's vendor, --resume, a metered route) are ForwardedRoute's (forwardedSeatRoute).
func checkedSeatEnvelope(envelope *Envelope) string {
	start := envelope.Start
	if !seatOnEnvelope(start) {
		return ""
	}
	name := "?"
	if len(envelope.Argv) > 1 {
		name = envelope.Argv[1]
	}
	refused := func(format string, values ...any) string {
		return fmt.Sprintf("the forwarded panel seat %s %s; nothing was started here", name, fmt.Sprintf(format, values...))
	}
	if envelope.Argv[0] != "start" {
		return fmt.Sprintf("a forwarded %s carries a panel seat: only a start does; nothing was done here",
			envelope.Argv[0])
	}
	if envelope.Interface < PanelSeatInterface {
		return refused("came at forwarding interface %d: a seat needs %d, which no caller below it sends", envelope.Interface,
			PanelSeatInterface)
	}
	seat, ok := start.Value(panelSeatKey).(*jsonvalue.Object)
	vendor, named := seat.Value("vendor").(string)
	if !ok || !named || !contains(KnownVendors, vendor) {
		return refused("names no known vendor (panel_seat %s; known: %s)", jsonvalue.Repr(start.Value(panelSeatKey)),
			strings.Join(KnownVendors, ", "))
	}
	if value, has := seat.Get("same_vendor"); has {
		if _, isBool := value.(bool); !isBool {
			return refused("says same_vendor %s, no boolean", jsonvalue.Repr(value))
		}
	}
	role, _ := start.Value("role").(string)
	if class, err := forwardedClass(start.Value("role"), start.Value("role_class")); err != nil || class != ClassReview {
		return refused("names role %s, of no review class: a seat is a review's", jsonvalue.Repr(start.Value("role")))
	}
	if start.Value("routed") != true {
		return refused("is no routed start of role %s", role)
	}
	if explicit, isList := start.Value("explicit").([]any); !isList || len(explicit) > 0 {
		return refused("carries explicit flags %s: a seat takes its vendor's routes as they are",
			jsonvalue.Repr(start.Value("explicit")))
	}
	authors, isList := start.Value("authors").([]any)
	if !isList || len(authors) == 0 {
		return refused("names no authors")
	}
	for _, author := range authors {
		if text, isText := author.(string); !isText || !authorValue.MatchString(text) {
			return refused("names an invalid author %s", jsonvalue.Repr(author))
		}
	}
	if contains(envelope.Argv, "--resume") {
		return refused("resumes a session: a seat is a fresh start")
	}
	taken, ok := start.Value("taken").(*jsonvalue.Object)
	if !ok {
		return refused("carries no taken route")
	}
	number := func(key string) (int64, bool) {
		value := taken.Value(key)
		if _, isBool := value.(bool); isBool {
			return 0, false
		}
		return jsonvalue.Int(value)
	}
	index, okIndex := number("index")
	of, okOf := number("of")
	primary, okPrimary := number("panel_primary")
	if !okIndex || !okOf || !okPrimary || primary < 1 || primary > index || index > of {
		return refused("carries a taken route out of bounds (%s): 1 <= panel_primary <= index <= of",
			jsonvalue.Dump(taken))
	}
	skipped, isList := taken.Value("skipped").([]any)
	if !isList {
		return refused("carries a taken route whose skipped is no list")
	}
	if taken.Has("same_vendor_fallback") {
		return refused("is taken as a same-vendor fallback: a seat never is one")
	}
	if by, has := taken.Get("by"); has {
		pinned := by == fmt.Sprintf("--route %d", index) || (by == "--no-fallback" && index == primary)
		if !pinned || len(skipped) > 0 {
			return refused("is pinned by %s with %d skips at route %d (its primary %d): a pin takes its one route",
				jsonvalue.Repr(by), len(skipped), index, primary)
		}
	}
	return ""
}

// forwardedSeatRoute is the target's check of a forwarded seat's argv (#650), once the envelope's is whole: its model
// is of the seat's vendor, a subscription route under this machine's billing, no --resume; the seat's same_vendor is
// derived here from the authors, never taken from the envelope. It sets args.Seat; nil for a start that is no seat.
// Each refusal is terminal.
func forwardedSeatRoute(args *StartArgs, route *jsonvalue.Object, aliases PiRoutes) error {
	args.Seat = nil
	if !seatOnEnvelope(route) {
		return nil
	}
	seat, _ := route.Value(panelSeatKey).(*jsonvalue.Object)
	vendor := seat.Str("vendor")
	refused := func(format string, values ...any) error {
		failure := Fail("the forwarded panel seat %s of vendor %s %s; nothing was started here", args.Name, vendor,
			fmt.Sprintf(format, values...))
		failure.Terminal = true
		return failure
	}
	if args.Resume != nil {
		return refused("resumes a session: a seat is a fresh start")
	}
	if theirs := ModelVendor(args.Model); theirs != vendor {
		return refused("runs model %s, of vendor %s: a seat runs only its vendor's routes", jsonvalue.Quote(args.Model),
			orDefault(theirs, "none"))
	}
	if routeMetered(Route{Kind: args.Kind, Model: args.Model}, aliases) {
		return refused("runs %s / %s, metered here: a panel seat takes only a subscription route, whatever metered says",
			args.Kind, args.Model)
	}
	args.Seat = &PanelSeat{Vendor: vendor, SameVendor: contains(args.Authors, vendor)}
	return nil
}

// seatOf is a start's panel seat: its plan's here, the one its envelope carried on a forwarded start; nil for none.
func seatOf(args *RoleArgs) *PanelSeat {
	if args.RoutePlan != nil && args.RoutePlan.Panel != nil {
		return args.RoutePlan.Panel
	}
	return args.Seat
}

// panelStart refuses a panel seat's flags a forwarded start never carries (the seat travels in its envelope, #650):
// a seat runs here, on --machine, or where placement puts it.
func panelStart(args *StartArgs) error {
	if args.HasPanelVendor && Forwarded != nil {
		return Fail("the start forwarded from %s names --panel-vendor: a forwarded seat travels in its envelope, never "+
			"as a flag; nothing was started here", Forwarded.Machine())
	}
	return nil
}
