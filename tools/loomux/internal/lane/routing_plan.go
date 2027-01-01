package lane

// The route plan of `lane start --role`, the billing check and `lane route` (routing.py).

import (
	"fmt"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// RoutePlan is what --role resolved to, before anything is checked.
type RoutePlan struct {
	Role      string
	Routes    []Route
	Explicit  []string
	Path      string
	Mode      string // "auto", "pinned" or "off"
	OffReason string
	Routed    bool
	Pinned    int
	First     int
	FirstWhys []string
	Listed    bool           // a review's explicit --kind pi --model <listed review model> (#370)
	Skip      map[int]string // entries (0-based) a walk skips: of the review's authors' vendor (#415)
	// Order is a review walk's entries (0-based) in the order it tries them, nil for the chain's from First: a
	// same-vendor fallback entry (Deferred) goes after every other subscription entry and before the metered ones
	// (#415).
	Order    []int
	Deferred map[int]bool
	Panel    *PanelSeat // a --panel-vendor start's seat (#645): Order holds its candidates alone
}

// WalkOrder is the entries (0-based) an auto plan's walk tries, in order.
func (p *RoutePlan) WalkOrder() []int {
	if p.Order != nil {
		return p.Order
	}
	var out []int
	for index := p.First; index < len(p.Routes); index++ {
		out = append(out, index)
	}
	return out
}

// sameVendorWhy is what the FALLBACK: line and the record say of a same-vendor fallback taken (#415).
const sameVendorWhy = "same-vendor fallback: no cross-vendor subscription route available"

// Primary is entry 1; a panel seat's, its first candidate.
func (p *RoutePlan) Primary() Route {
	if p.Panel != nil {
		return p.Routes[p.Panel.Candidates[0]]
	}
	return p.Routes[0]
}

// Line is the route line `start` prints once, for the entry (0-based) it took.
func (p *RoutePlan) Line(index int) string {
	route := p.Routes[index]
	if !p.Routed {
		return fmt.Sprintf("role %s: %s (explicit --kind, --model, --effort; no [roles.%s] route in %s)", p.Role,
			route.Shown(), p.Role, p.Path)
	}
	pinned := ""
	if p.Listed {
		pinned = "; explicit --kind pi --model: a [[billing.listed]] review model"
	} else if len(p.Explicit) > 0 && index == 0 {
		pinned = "; explicit --" + strings.Join(p.Explicit, ", --")
	}
	which := ""
	if index > 0 {
		which = fmt.Sprintf(" route %d/%d", index+1, len(p.Routes))
	}
	return fmt.Sprintf("role %s%s: %s (from %s%s)", p.Role, which, route.Shown(), p.Path, pinned)
}

// BillingPlan is what a forwarded start's billing check needs (its table path here, whether the role had a table
// route, which flags were explicit).
type BillingPlan struct {
	Path     string
	Routed   bool
	Explicit []string
}

// RoleArgs are the start arguments routing reads and sets ("" and nil for None).
type RoleArgs struct {
	Kind, Model, Effort string
	HasKind, HasModel   bool
	HasEffort           bool
	Role                string
	HasRole             bool   // --role was given (an empty one too: refused as an unknown role, never dropped)
	Class               string // the role's class, as Plan resolved it (a forwarded start: as its envelope names it)
	About               string // the role's about, bounded (roleAbout), resolved as Class is: descriptive only (#643)
	Route               *int
	NoFallback          bool
	Fallback            bool
	Resume              *string
	WalkFrom            int
	WalkEarlier         []string
	WalkWhy             string
	WalkSkipped         []skip // a reroute's recorded skips (route and why), told apart by route on a reordered walk
	RoutePlan           *RoutePlan
	BillingPlan         *BillingPlan
	For, Author         []string // a review's --for and --author, as given
	Authors, ReviewFor  []string // what Plan resolved them to: the authors' vendors and the --for lanes
	KeptFor             []string // a reroute's recorded review_for: the --for lanes when none is given
	PanelVendor         string   // --panel-vendor (#645), normalized by Plan
	HasPanelVendor      bool
	Seat                *PanelSeat // a forwarded start's seat, as the target checked it (#650); nil here: RoutePlan.Panel

	// Billing is the start's one billing snapshot (#644): the table's as Plan read it, or a forwarded start's as the
	// target read it once; CheckBilling and the walk read it, never the file again. nil: CheckBilling loads it.
	Billing *Billing
}

// Plan is args.Role's plan, explicit flags applied to entry 1; nil without --role. A review's plan skips every entry
// of its authors' vendor on the walk and refuses one on a pinned path (#415), a panel seat's none (#645).
func Plan(args *RoleArgs, path string) (*RoutePlan, error) {
	plan, err := rolePlan(args, path)
	if err != nil || plan == nil || len(args.Authors) == 0 || plan.Panel != nil {
		return plan, err
	}
	return plan, skipAuthors(args, plan)
}

// planAuthors resolves a review-class start's --for and --author into args.Authors and args.ReviewFor: a review start
// needs one of them, any other start neither. reviewers are the review-class roles a refusal names.
func planAuthors(args *RoleArgs, class string, reviewers []string) error {
	args.Authors, args.ReviewFor = nil, nil
	given := len(args.For) > 0 || len(args.Author) > 0
	if class != ClassReview {
		if given {
			if len(reviewers) == 0 {
				reviewers = []string{ReviewRole}
			}
			return Fail("--for and --author name the authors of the work a review reviews: they go with --role %s only",
				strings.Join(reviewers, "|"))
		}
		return nil
	}
	if !given {
		return Fail("lane start --role %s needs the authors of the work it reviews: --for <lane>[,<lane>...] (the "+
			"lanes that wrote it; their recorded model tells the vendor) and/or --author <vendor>[,<vendor>...] (%s, or "+
			"another vendor's name; the coordinator names its own work's), so no route of their vendor is taken "+
			"(docs/principles.md, principle 8); nothing was started", args.Role, strings.Join(KnownVendors, ", "))
	}
	vendors, lanes, err := ResolveAuthors(args.For, args.Author)
	if err != nil {
		return err
	}
	if len(lanes) == 0 {
		lanes = args.KeptFor // a reroute's recorded --for lanes: kept as metadata, never resolved again
	}
	args.Authors, args.ReviewFor = vendors, lanes
	return nil
}

// skipAuthors marks the walk's entries of the authors' vendor skipped, and refuses a plan that could only start one:
// a pinned --route N, a listed review model, a pinned entry 1, or a chain whose every entry left is theirs.
func skipAuthors(args *RoleArgs, plan *RoutePlan) error {
	named := authorsNamed(args.Authors, args.ReviewFor)
	same := func(index int) bool { return contains(args.Authors, ModelVendor(plan.Routes[index].Model)) }
	never := "a review is never of its authors' vendor (docs/principles.md, principle 8); nothing was started"
	switch {
	case plan.Listed:
		if vendor := ModelVendor(plan.Routes[0].Model); vendor == "" || vendor == VendorOther {
			why := "is of no known family"
			if vendor == "" {
				why = "names two vendors"
			}
			return Fail("explicit --kind pi --model %s: that listed review model %s, so it cannot be told apart from "+
				"the authors' %s: %s", plan.Routes[0].Model, why, named, never)
		}
		if same(0) {
			return Fail("explicit --kind pi --model %s: that listed review model is of the authors' %s: %s",
				plan.Routes[0].Model, named, never)
		}
	case plan.Mode == "pinned":
		if same(plan.Pinned) {
			return Fail("%s: route %d of role %s's chain in %s (%s) is of the authors' %s: %s", plan.OffReason,
				plan.Pinned+1, plan.Role, plan.Path, plan.Routes[plan.Pinned].Shown(), named, never)
		}
	case plan.Mode == "off":
		if same(0) {
			return Fail("role %s: route 1 (%s) is of the authors' %s and no other route is walked to (%s): %s",
				plan.Role, plan.Routes[0].Shown(), named, plan.OffReason, never)
		}
	default:
		plan.Skip, plan.Deferred = map[int]string{}, map[int]bool{}
		var walked, deferred, metered []int
		for _, index := range deferredBefore(plan.Routes, args.Authors, plan.First) {
			deferred = append(deferred, index)
		}
		for index := plan.First; index < len(plan.Routes); index++ {
			route := plan.Routes[index]
			switch {
			case same(index) && route.SameVendorFallback:
				deferred = append(deferred, index)
			case same(index) && meteredEntry(route):
				// Skipped where a walk reaches it: among the metered entries, after the deferred fallback.
				plan.Skip[index] = authorsWhy(ModelVendor(route.Model))
				metered = append(metered, index)
			case same(index):
				plan.Skip[index] = authorsWhy(ModelVendor(route.Model))
				walked = append(walked, index)
			case meteredEntry(route):
				metered = append(metered, index)
			default:
				walked = append(walked, index)
			}
		}
		for _, index := range deferred {
			plan.Deferred[index] = true
		}
		plan.Order = append(append(walked, deferred...), metered...)
		if len(plan.Skip) == len(plan.Order) {
			return Fail("role %s: every route of its chain in %s left to walk is of the authors' %s: %s", plan.Role,
				plan.Path, named, never)
		}
		reordered := false
		for index, route := range plan.Routes {
			reordered = reordered || route.SameVendorFallback && same(index)
		}
		if reordered && plan.First > 0 {
			// The lane's own walk may have tried its entries out of the chain's order: its skips are told apart by
			// route, never by position.
			plan.FirstWhys = earlierByRoute(plan, args.WalkSkipped)
		}
	}
	return nil
}

// deferredBefore is a reroute's same-vendor fallback entries before the one the lane failed on (first-1, 0-based),
// walked again: the lane's own walk deferred them and never tried them, as it ran on a cross-vendor subscription
// entry. When it ran on a fallback or a metered entry, every earlier fallback was tried before it: none (#415).
func deferredBefore(chain []Route, authors []string, first int) []int {
	failed := first - 1
	if failed < 0 || failed >= len(chain) {
		return nil
	}
	theirs := func(route Route) bool { return contains(authors, ModelVendor(route.Model)) }
	if theirs(chain[failed]) || meteredEntry(chain[failed]) {
		return nil
	}
	var out []int
	for index := 0; index < failed; index++ {
		if chain[index].SameVendorFallback && theirs(chain[index]) {
			out = append(out, index)
		}
	}
	return out
}

// earlierByRoute is a reroute's whys of the entries before plan.First when its lane's walk was reordered: each
// recorded skip found by its route (a chain's entries are distinct), "not taken before route N" for the others, the
// reroute's own why last; a fallback entry walked again keeps none (it is walked, not skipped).
func earlierByRoute(plan *RoutePlan, recorded []skip) []string {
	failed := plan.FirstWhys[len(plan.FirstWhys)-1]
	whys := make([]string, 0, plan.First)
	for index := 0; index < plan.First-1; index++ {
		why := fmt.Sprintf("not taken before route %d", plan.First)
		for _, item := range recorded {
			if item.route.Same(plan.Routes[index]) {
				why = item.why
				break
			}
		}
		whys = append(whys, why)
	}
	return append(whys, failed)
}

// rolePlan is Plan before the authors' vendor is skipped.
func rolePlan(args *RoleArgs, path string) (*RoutePlan, error) {
	if args.Fallback {
		return nil, Fail("--fallback is retired (#221): `start --role` walks the role's route chain by itself, and " +
			"--route N starts its entry N as it is (--route 2: the former declared fallback)")
	}
	if args.HasPanelVendor {
		if err := checkedPanel(args); err != nil {
			return nil, err
		}
	}
	if args.Role == "" && !args.HasRole {
		if args.Route != nil || args.NoFallback {
			return nil, Fail("--route and --no-fallback need --role (the chain is the role's, in its table)")
		}
		args.Class, args.About = "", ""
		return nil, planAuthors(args, "", nil)
	}
	if args.Route != nil && args.NoFallback {
		return nil, Fail("--route and --no-fallback exclude each other")
	}
	if args.Resume != nil && (args.Route != nil || args.NoFallback) {
		return nil, Fail("--route and --no-fallback are refused with --resume: a resumed session keeps its own " +
			"harness (pass the --kind/--model it ran on)")
	}
	if path == "" {
		path = TablePath()
	}
	role := args.Role
	chains, billing := Chains{Of: map[string][]Route{}}, DefaultBilling()
	if isFile(path) {
		var err error
		if chains, billing, err = ReadTable(path); err != nil {
			return nil, err
		}
	}
	args.Billing = &billing
	class, err := RoleClass(chains, role, path)
	if err != nil {
		return nil, err
	}
	args.Class, args.About = class, roleAbout(chains.About[role])
	if args.HasPanelVendor && class != ClassReview {
		return nil, Fail("--panel-vendor is a seat of a review: it goes with a review-class role only (role %s is of "+
			"class %s); nothing was started", role, class)
	}
	if err := planAuthors(args, class, chains.OfClass(ClassReview)); err != nil {
		return nil, err
	}
	chain, routed := chains.Of[role]
	if !routed && ExplicitOnly(class) {
		return explicitPlan(args, role, path)
	}
	if !routed { // a role with no chain in what was read above: there was no table (a declared role always has one)
		if _, _, err := ReadTable(path); err != nil {
			return nil, err // its refusal names the example to copy
		}
		return nil, Fail("%s changed while it was read: run the command again; nothing was started", path)
	}
	if args.HasPanelVendor {
		return panelPlan(args, chain, path)
	}
	var explicit []string
	if args.HasModel {
		explicit = append(explicit, "model")
	}
	if args.HasEffort {
		explicit = append(explicit, "effort")
	}
	if args.Route != nil {
		number := *args.Route
		if len(explicit) > 0 || args.HasKind {
			return nil, Fail("--route %d takes entry %d of the chain as it is: drop --kind, --model and --effort",
				number, number)
		}
		if number < 1 || number > len(chain) {
			return nil, Fail("--route %d: role %s's chain in %s has %d route(s) (1..%d)", number, role, path, len(chain),
				len(chain))
		}
		return &RoutePlan{Role: role, Routes: chain, Path: path, Mode: "pinned", OffReason: fmt.Sprintf("--route %d",
			number), Routed: true, Pinned: number - 1}, nil
	}
	if plan := listedReviewPick(args, class, chain, billing, path); plan != nil {
		return plan, nil
	}
	if class == ClassReview && (args.HasKind || args.HasModel) {
		if err := reviewPin(args, chain, billing, path); err != nil {
			return nil, err
		}
	}
	first := chain[0]
	if args.HasKind && args.Kind != first.Kind {
		return nil, Fail("--kind %s differs from role %s's kind %s in %s: its model and effort belong to that kind; "+
			"drop --role and pass --kind/--model/--effort instead", args.Kind, role, first.Kind, path)
	}
	primary := Route{Role: role, Kind: first.Kind, Model: first.Model, Effort: first.Effort,
		SameVendorFallback: first.SameVendorFallback}
	if args.HasModel {
		primary.Model, primary.EmptyModel = args.Model, args.Model == ""
	}
	if args.HasEffort {
		primary.Effort, primary.EmptyEffort = args.Effort, args.Effort == ""
	}
	off := ""
	switch {
	case len(chain) == 1:
		off = "none declared"
	case args.NoFallback:
		off = "--no-fallback"
	case args.Resume != nil:
		off = "--resume keeps its harness"
	case len(explicit) > 0:
		off = fmt.Sprintf("explicit --%s pin route 1", strings.Join(explicit, ", --"))
	}
	primary = classify(primary, billing.Pi()) // its model may be the explicit --model's
	routes := append([]Route{primary}, chain[1:]...)
	if args.WalkFrom > 0 {
		if off != "" || args.WalkFrom >= len(chain) && len(deferredBefore(chain, args.Authors, args.WalkFrom)) == 0 {
			return nil, Fail("role %s's chain in %s has no route after route %d/%d: nothing to walk on to (--route N "+
				"starts a given entry)", role, path, args.WalkFrom, len(chain))
		}
		earlier := args.WalkEarlier
		if len(earlier) > args.WalkFrom-1 {
			earlier = earlier[:args.WalkFrom-1]
		}
		earlier = append([]string{}, earlier...)
		for len(earlier) < args.WalkFrom-1 {
			earlier = append(earlier, fmt.Sprintf("not taken before route %d", args.WalkFrom))
		}
		failed := orDefault(args.WalkWhy, fmt.Sprintf("lane reroute after route %d", args.WalkFrom))
		return &RoutePlan{Role: role, Routes: routes, Explicit: explicit, Path: path, Mode: "auto", Routed: true,
			First: args.WalkFrom, FirstWhys: append(earlier, failed)}, nil
	}
	mode := "auto"
	if off != "" {
		mode = "off"
	}
	return &RoutePlan{Role: role, Routes: routes, Explicit: explicit, Path: path, Mode: mode, OffReason: off,
		Routed: true}, nil
}

// reviewPin refuses a review-class start (its harness and model never chosen by hand, #370) whose explicit
// --kind/--model is no entry of the chain: a later entry (with its model, or its kind alone) is pointed to --route N,
// and a [[billing.listed]] review model, taken only as `--kind pi --model` (listedReviewPick), to that form or to the
// chain's missing Pi route.
func reviewPin(args *RoleArgs, chain []Route, billing Billing, path string) error {
	kind, model := chain[0].Kind, chain[0].Model
	if args.HasKind {
		kind = args.Kind
	}
	if args.HasModel {
		model = args.Model
	}
	var given []string
	if args.HasKind {
		given = append(given, "--kind "+args.Kind)
	}
	if args.HasModel {
		given = append(given, "--model "+args.Model)
	}
	role := args.Role
	if pi := PiRouteOf(args.Model); args.HasModel && pi != nil &&
		billing.lists(Listed{role, pi.Provider, pi.Model}) {
		for _, route := range chain {
			if route.Kind == "pi" {
				return Fail("%s: a [[billing.listed]] review model starts only as --kind pi --model %s (`lane route %s` "+
					"shows the chain)", strings.Join(given, " "), args.Model, role)
			}
		}
		return Fail("%s: %s is a [[billing.listed]] review model, but role %s's chain in %s has no Pi route to take it "+
			"(`lane route %s` shows the chain)", strings.Join(given, " "), args.Model, role, path, role)
	}
	for number, route := range chain {
		if route.Kind == kind && (!args.HasModel && number > 0 || sameModel(kind, route.Model, model)) {
			if number == 0 {
				return nil
			}
			return Fail("%s is route %d of role %s's chain in %s: start it with --route %d (`lane route %s` shows the "+
				"chain)", strings.Join(given, " "), number+1, role, path, number+1, role)
		}
	}
	return Fail("%s is no route of role %s's chain in %s and no [[billing.listed]] review model: a review runs on its "+
		"route chain, never on a harness or model chosen by hand (`lane route %s` shows the chain; --route N starts "+
		"its entry N)", strings.Join(given, " "), role, path, role)
}

// listedReviewPick is the plan of a review-class start's explicit `--kind pi --model <m>` when m is a
// [[billing.listed]] model of that role and its chain has a Pi route (any entry): that route alone, its effort
// --effort's or else the chain's Pi route's (one with the same model first). No flag counts as explicit for billing:
// the listing is the consent, and CheckBilling still applies metered and max_effort and prints the metered line
// (#370). nil otherwise.
func listedReviewPick(args *RoleArgs, class string, chain []Route, billing Billing, path string) *RoutePlan {
	role := args.Role
	if class != ClassReview || !args.HasKind || args.Kind != "pi" || !args.HasModel {
		return nil
	}
	pi := PiRouteOf(args.Model)
	if pi == nil || !billing.lists(Listed{role, pi.Provider, pi.Model}) {
		return nil
	}
	var effort *string
	for _, route := range chain {
		if route.Kind == "pi" && (effort == nil || sameModel("pi", route.Model, args.Model)) {
			effort = &route.Effort
		}
	}
	if effort == nil {
		return nil
	}
	route := Route{Role: role, Kind: "pi", Model: args.Model, Effort: *effort}
	var explicit []string
	if args.HasEffort {
		route.Effort, route.EmptyEffort, explicit = args.Effort, args.Effort == "", []string{"effort"}
	}
	return &RoutePlan{Role: role, Routes: []Route{route}, Explicit: explicit, Path: path, Mode: "off",
		OffReason: "explicit --kind pi --model: a listed review model", Routed: true, Listed: true}
}

// sameModel is whether two models of kind are one: a Pi model's thinking suffix aside.
func sameModel(kind, a, b string) bool {
	if kind == "pi" {
		if first, second := PiRouteOf(a), PiRouteOf(b); first != nil && second != nil {
			return first.Provider == second.Provider && first.Model == second.Model
		}
	}
	return a == b
}

// explicitPlan is the coordinator-class role without [roles.<role>]: the caller's --kind, --model and --effort.
func explicitPlan(args *RoleArgs, role, path string) (*RoutePlan, error) {
	var missing []string
	for _, pair := range [][2]string{{"kind", args.Kind}, {"model", args.Model}, {"effort", args.Effort}} {
		if strings.TrimSpace(pair[1]) == "" {
			missing = append(missing, "--"+pair[0])
		}
	}
	lacks := fmt.Sprintf("%s does not exist (no [roles.%s])", path, role)
	if isFile(path) {
		lacks = fmt.Sprintf("%s has no [roles.%s]", path, role)
	}
	if len(missing) > 0 {
		verb := "were"
		if len(missing) == 1 {
			verb = "was"
		}
		return nil, Fail("%s and %s %s not passed (or blank): add [roles.%s] to it, or pass --kind, --model and "+
			"--effort with --role %s (never another role's route instead)", lacks, strings.Join(missing, ", "), verb,
			role, role)
	}
	if args.Route != nil {
		return nil, Fail("--route %d: %s, so no route chain is declared: drop --route", *args.Route, lacks)
	}
	off := fmt.Sprintf("no [roles.%s]: explicit --kind, --model, --effort", role)
	if args.NoFallback {
		off = "--no-fallback"
	} else if args.Resume != nil {
		off = "--resume keeps its harness"
	}
	return &RoutePlan{Role: role, Routes: []Route{{Role: role, Kind: args.Kind, Model: args.Model, Effort: args.Effort}},
		Explicit: append([]string{}, routeFields...), Path: path, Mode: "off", OffReason: off, Routed: false}, nil
}

// Take starts on route: its kind, model and effort become the start's; a model or effort given empty stays given, so
// CheckBilling refuses an empty effort (Pi an empty model) here and a forwarded start passes it on (Python's take
// keeps "" apart from None).
func Take(args *RoleArgs, route Route) {
	args.Kind, args.Model, args.Effort = route.Kind, route.Model, route.Effort
	args.HasKind, args.HasModel = true, route.Model != "" || route.EmptyModel
	args.HasEffort = route.Effort != "" || route.EmptyEffort
}

// PiRoute is a Pi --model as provider, model and thinking suffix.
type PiRoute struct{ Provider, Model, Thinking string }

// PiRouteOf is a Pi --model as provider, model and thinking suffix; nil when it names no provider.
func PiRouteOf(model string) *PiRoute {
	if model == "" || hasSpace(model) {
		return nil
	}
	provider, name, found := strings.Cut(model, "/")
	if !found || provider == "" || name == "" {
		return nil
	}
	if index := strings.LastIndex(name, ":"); index > 0 {
		base, suffix := name[:index], name[index+1:]
		if _, ok := effortRank(suffix); ok {
			return &PiRoute{provider, base, strings.ToLower(suffix)}
		}
	}
	return &PiRoute{provider, name, ""}
}

// MeteredRoute is whether a route is billed per use, with routes the Pi subscription routes of the billing that
// decides (the table's at its load, the executing host's at a start's check): a Pi provider that is a subscription's,
// an alias of one or a declared OAuth subscription provider is no metered route (#644).
func MeteredRoute(kind string, pi *PiRoute, routes PiRoutes) bool {
	if kind != "pi" {
		return false
	}
	if pi == nil {
		return true
	}
	if contains(PISubscriptions, strings.ToLower(pi.Provider)) {
		return false
	}
	return !routes.subscription(pi.Provider)
}

// undeclaredAlias refuses a Pi route whose provider is named like an alias (PIAliasKey) that the deciding billing
// does not declare: another host's alias, or one this host dropped, is never billed here as a metered route (#644).
func undeclaredAlias(where string, pi *PiRoute, billing Billing) error {
	if pi == nil || !PIAliasKey.MatchString(pi.Provider) {
		return nil
	}
	if _, declared := billing.Aliases[pi.Provider]; declared {
		return nil
	}
	return Fail("%s: provider %s is named like an OpenAI subscription alias, but %s declares no [billing.%s] %s: every "+
		"host declares the same aliases (each holds its own login), and an undeclared one is never taken as a metered "+
		"route", where, pi.Provider, billing.Source(), piAliasesKey, pi.Provider)
}

// CheckBilling is the one billing validator, run once per attempted route: the line to print for an allowed metered
// route, else "".
func CheckBilling(args *RoleArgs, billing *Billing) (string, error) {
	var planPath string
	var routed bool
	var explicitFlags []string
	hasPlan := false
	if args.RoutePlan != nil {
		hasPlan, planPath, routed, explicitFlags = true, args.RoutePlan.Path, args.RoutePlan.Routed, args.RoutePlan.Explicit
	} else if args.BillingPlan != nil {
		hasPlan, planPath, routed, explicitFlags = true, args.BillingPlan.Path, args.BillingPlan.Routed,
			args.BillingPlan.Explicit
	}
	if billing == nil {
		billing = args.Billing // the plan's snapshot: a concurrent edit of the table never reclassifies it (#644)
	}
	if billing == nil {
		path := TablePath()
		if hasPlan {
			path = planPath
		}
		loaded, err := LoadBilling(path)
		if err != nil {
			return "", err
		}
		billing = &loaded
		args.Billing = billing // the start's one snapshot from here on (its login check reads it; PR #661 review N3)
	}
	route := Route{Kind: args.Kind, Model: args.Model, Effort: args.Effort}
	shown := route.Shown()
	var pi *PiRoute
	if args.Kind == "pi" {
		pi = PiRouteOf(args.Model)
		if pi == nil {
			if args.Resume != nil {
				return "", Fail("--resume on pi needs --model <provider>/<model> (the provider and model the session " +
					"ran on): an unresolvable resumed route is refused, its billing cannot be checked")
			}
			return "", Fail("pi route %s: --model must be <provider>/<model> (no space), so its billing can be checked: "+
				"Pi's own default provider is refused as ambiguous", shown)
		}
	}
	levels := [][2]string{{"effort", args.Effort}}
	if pi != nil {
		levels = append(levels, [2]string{"pi thinking suffix", pi.Thinking})
	}
	for index, pair := range levels {
		if pair[1] == "" && (index > 0 || !args.HasEffort) { // unset (None); an --effort given empty is refused
			continue
		}
		rank, ok := effortRank(pair[1])
		if !ok {
			return "", Fail("route %s: unknown %s %s (known: %s)", shown, pair[0], pair[1], strings.Join(EffortOrder, ", "))
		}
		if rank > EffortRank[billing.MaxEffort] {
			return "", Fail("route %s: %s %s is above max_effort %s (%s): raising it there is the user's decision",
				shown, pair[0], pair[1], billing.MaxEffort, billing.Source())
		}
	}
	if err := undeclaredAlias("route "+shown, pi, *billing); err != nil {
		return "", err
	}
	if !MeteredRoute(args.Kind, pi, billing.Pi()) {
		return "", nil
	}
	what := fmt.Sprintf("metered route pi %s/%s (provider %s is no subscription: billed per use)", pi.Provider,
		pi.Model, pi.Provider)
	if seatOf(args) != nil { // a subscription entry when planned: never paid for
		return "", Fail("%s is refused: a panel seat takes only a subscription route, whatever metered says", what)
	}
	if billing.Metered == "deny" {
		return "", Fail("%s is refused: metered = \"deny\" (%s)", what, billing.Source())
	}
	if billing.Metered == "listed" {
		explicit := explicitFlags
		if hasPlan && !routed {
			explicit = routeFields
		}
		why := ""
		switch {
		case !hasPlan:
			why = "it was started without --role"
		case !routed:
			why = fmt.Sprintf("role %s has no table route (explicit --kind, --model, --effort)", args.Role)
		case args.Resume != nil:
			why = "--resume is never a listed route"
		case len(explicit) > 0:
			why = fmt.Sprintf("explicit --%s override the role's route", strings.Join(explicit, ", --"))
		}
		if why == "" && !billing.lists(Listed{args.Role, pi.Provider, pi.Model}) {
			why = fmt.Sprintf("no [[billing.listed]] has role %s, provider %s, model %s", orDefault(args.Role, "None"),
				pi.Provider, pi.Model)
		}
		if why != "" {
			return "", Fail("%s is refused: metered = \"listed\" and %s (%s)", what, why, billing.Source())
		}
	}
	return fmt.Sprintf("billing: %s allowed (metered = \"%s\", %s)", what, billing.Metered, billing.Source()), nil
}

// BillingVerdict is `lane route`'s billing verdict of one chain entry.
func BillingVerdict(role string, route Route, billing Billing, path string) *jsonvalue.Object {
	args := &RoleArgs{Kind: route.Kind, Model: route.Model, Effort: route.Effort, Role: role,
		RoutePlan: &RoutePlan{Path: path, Routed: true}}
	var pi *PiRoute
	if route.Kind == "pi" {
		pi = PiRouteOf(route.Model)
	}
	line, err := CheckBilling(args, &billing)
	if err != nil {
		return jsonvalue.NewObject("metered", MeteredRoute(route.Kind, pi, billing.Pi()), "verdict", "refused",
			"detail", errText(err))
	}
	verdict := "subscription"
	if line != "" {
		verdict = "allowed"
	}
	return jsonvalue.NewObject("metered", line != "", "verdict", verdict, "detail", strOrNone(line))
}
