package lane

// The panel seat (#645; owner, 2026-12-30): `lane start --role review --panel-vendor V` starts one review on vendor V's
// own subscription routes of the role's chain, the authors' vendor included, when the owner asks for one reviewer per
// vendor. A same-vendor seat is an extra opinion, never the cross-vendor review of docs/principles.md, principle 8.
// The seat is local: never forwarded, never placed; `lane reroute` restarts it as a seat of its vendor, on the vendor's
// candidates after the one it failed on (#651).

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

// forwardedSeat refuses a forwarded start whose envelope carries a seat or a seat's route: none ever travels, so its
// sender is not one this machine knows.
func forwardedSeat(name string, start *jsonvalue.Object) error {
	taken, _ := start.Value("taken").(*jsonvalue.Object)
	if start.Value(panelSeatKey) == nil && taken.Value("panel_primary") == nil {
		return nil
	}
	return Fail("the forwarded start of %s carries a panel seat: a panel seat runs only on its coordinator's machine; "+
		"nothing was started here", name)
}

// panelStart refuses a panel seat anywhere but on the machine its coordinator runs on, before any effect, and keeps
// it there (--local).
func panelStart(args *StartArgs) error {
	switch {
	case !args.HasPanelVendor:
		return nil
	case Forwarded != nil:
		return Fail("the start forwarded from %s names --panel-vendor: a panel seat runs only on its coordinator's "+
			"machine; nothing was started here", Forwarded.Machine())
	case args.Machine != "":
		return Fail("--panel-vendor runs its seat on this machine only: drop --machine %s; nothing was started",
			args.Machine)
	}
	args.Local = true
	return nil
}
