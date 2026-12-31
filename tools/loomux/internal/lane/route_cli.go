package lane

// `lane route` (routing.survey and route_main).

import (
	"fmt"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// Survey is one role's chain as `lane route` shows it.
func Survey(role string, chain []Route, billing Billing, path string) *jsonvalue.Object {
	rows := []any{}
	takeNow, stops := 0, ""
	walk := len(chain) > 1
	for index, route := range chain {
		marker := ActiveMarker(route.Kind, route.Model, nil)
		bill := BillingVerdict(role, route, billing, path)
		var why string
		switch {
		case marker != nil && walk:
			why = "skipped: quota marker " + HoldText(marker)
		case jsonvalue.Eq(bill.Value("verdict"), "refused"):
			why = "stops the start: billing refused"
		case marker != nil:
			why = "marked, but the role's only route: a start takes it anyway, with a warning"
		default:
			why = "eligible"
		}
		var markerField any
		if marker != nil {
			kept := jsonvalue.NewObject()
			for _, key := range []string{"key", "until", "source", "origin", "cls", "how"} {
				if value, ok := marker.Get(key); ok {
					kept.Set(key, value)
				}
			}
			markerField = kept
		}
		row := merge(jsonvalue.NewObject("index", index+1), route.Fields(), jsonvalue.NewObject(
			"billing", bill, "marker", markerField, "eligible", why == "eligible" || strings.HasPrefix(why, "marked"),
			"why", why))
		if route.SameVendorFallback {
			row.Set(sameVendorKey, true)
		}
		rows = append(rows, row)
		if takeNow == 0 && stops == "" && !(marker != nil && walk) {
			if jsonvalue.Eq(bill.Value("verdict"), "refused") {
				stops = fmt.Sprintf("entry %d is refused by billing: %s", index+1, jsonvalue.Str(bill.Value("detail")))
			} else {
				takeNow = index + 1
			}
		}
	}
	if takeNow == 0 && stops == "" {
		stops = "every entry is skipped by a quota marker"
	}
	var next any
	if takeNow != 0 {
		next = takeNow
	}
	return jsonvalue.NewObject("role", role, "path", path, "metered", billing.Metered, "routes", rows, "next", next,
		"stops", strOrNone(stops))
}

// PiAliasesMain is `lane route --pi-aliases`: this machine's [billing.pi_aliases] as one JSON object, alias to
// target, and nothing else ({} without a table); [billing] alone checked, as LoadBilling (a [roles.*] error refuses no
// alias). It is pi-loomatic-core's one reader of the aliases (#644): Pi parses no TOML of its own, and any refusal
// here (exit 1) makes it register none. Read-only.
func PiAliasesMain() error {
	path := TablePath()
	billing, err := LoadBilling(path)
	if err != nil {
		return err
	}
	aliases := jsonvalue.NewObject()
	for _, alias := range billing.Aliases.Names() {
		aliases.Set(alias, billing.Aliases[alias])
	}
	fmt.Fprintln(stdout, jsonvalue.Dump(aliases))
	return nil
}

// RouteSummary is `lane route [role] --summary` (#643): the declared roles grouped by class, in RoleClasses order and
// the table's order inside one, with the explicit-only anchors the table does not declare; or role's line alone. No
// chain, billing verdict or marker: what a coordinator reads to choose a role.
func RouteSummary(role string, one bool) error {
	path := TablePath()
	chains, table := Chains{}, isFile(path)
	if table {
		var err error
		if chains, _, err = ReadTable(path); err != nil {
			return err
		}
	}
	line := func(name string) string {
		if chains.Has(name) {
			return chains.Named(name)
		}
		return fmt.Sprintf("%s (%s): explicit-only: no [roles.%s], so it starts on --kind, --model and --effort", name,
			DefaultClasses[name], name)
	}
	if one {
		class, err := RoleClass(chains, role, path)
		if err != nil {
			return err
		}
		if !table && !ExplicitOnly(class) {
			return noTable(path)
		}
		fmt.Fprintln(stdout, line(role))
		return nil
	}
	if table {
		fmt.Fprintf(stdout, "roles in %s:\n", path)
	} else {
		fmt.Fprintf(stdout, "no routing table (%s does not exist): no write tiers configured\n", path)
	}
	for _, class := range RoleClasses {
		names := append(chains.OfClass(class), chains.Undeclared(class)...)
		if len(names) == 0 {
			continue
		}
		fmt.Fprintf(stdout, "%s:\n", class)
		for _, name := range names {
			fmt.Fprintln(stdout, "  "+line(name))
		}
	}
	return nil
}

// noTable is `lane route`'s refusal without a routing table.
func noTable(path string) error {
	return Fail("no routing table on this machine to show: %s does not exist: copy %s from the Loomatic "+
		"repository there and set your routes (with none, every lane starts on explicit --kind, --model and "+
		"--effort)", path, RoutingExample)
}

// RouteMain is `lane route [role] [--json]`; one is whether a role was given (an empty one is refused as unknown,
// never taken for every role).
func RouteMain(role string, one, asJSON bool) error {
	path := TablePath()
	if !isFile(path) {
		return noTable(path)
	}
	chains, billing, err := ReadTable(path)
	if err != nil {
		return err
	}
	roles := chains.Order
	if one {
		roles = []string{role}
		class, err := RoleClass(chains, role, path)
		if err != nil {
			return err
		}
		if !chains.Has(role) && ExplicitOnly(class) {
			return Fail("%s has no [roles.%s]: role %s starts on explicit --kind, --model and --effort, with no "+
				"chain", path, role, role)
		}
	}
	views := []any{}
	for _, name := range roles {
		view := Survey(name, chains.Get(name), billing, path)
		view.Set("class", chains.Class[name]).Set("about", strOrNone(chains.About[name]))
		views = append(views, view)
	}
	if asJSON {
		fmt.Fprintln(stdout, jsonvalue.DumpIndent(views, 2, false))
		return nil
	}
	if len(views) == 0 {
		fmt.Fprintf(stdout, "no roles in %s\n", path)
	} else if !one {
		fmt.Fprintf(stdout, "roles in %s:\n", path)
		for _, name := range roles {
			fmt.Fprintln(stdout, "  "+chains.Named(name))
		}
	}
	for _, item := range views {
		view := item.(*jsonvalue.Object)
		fmt.Fprintf(stdout, "role %s (%s; metered = \"%s\"):\n", jsonvalue.Str(view.Value("role")),
			jsonvalue.Str(view.Value("path")), jsonvalue.Str(view.Value("metered")))
		for _, rowItem := range view.Value("routes").([]any) {
			row := rowItem.(*jsonvalue.Object)
			var values []string
			for _, key := range routeFields {
				if row.Truthy(key) {
					values = append(values, jsonvalue.Str(row.Value(key)))
				}
			}
			bill := row.Object("billing")
			billed := ""
			switch jsonvalue.Str(bill.Value("verdict")) {
			case "subscription":
				billed = "subscription"
			case "allowed":
				billed = "metered, allowed"
			default:
				if bill.Truthy("metered") {
					billed = "metered, "
				}
				billed += "refused: " + jsonvalue.Str(bill.Value("detail"))
			}
			if row.Value(sameVendorKey) == true {
				billed += "; same-vendor fallback: taken for its authors' vendor only once no cross-vendor " +
					"subscription route is available"
			}
			mark := ""
			if jsonvalue.Eq(row.Value("index"), view.Value("next")) {
				mark = " <- next"
			}
			fmt.Fprintf(stdout, "  %s. %s  [%s]  %s%s\n", jsonvalue.Str(row.Value("index")), strings.Join(values, " / "),
				billed, jsonvalue.Str(row.Value("why")), mark)
		}
		if view.Truthy("next") {
			fmt.Fprintf(stdout, "  a start --role %s now takes entry %s (its login checked then)\n",
				jsonvalue.Str(view.Value("role")), jsonvalue.Str(view.Value("next")))
		} else {
			fmt.Fprintf(stdout, "  a start --role %s now stops: %s\n", jsonvalue.Str(view.Value("role")),
				jsonvalue.Str(view.Value("stops")))
		}
	}
	return nil
}
