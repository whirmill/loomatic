package lane

// `lane route` (routing.survey and route_main).

import (
	"fmt"
	"strings"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

// Survey is one role's chain as `lane route` shows it.
func Survey(role string, chain []Route, billing Billing, path string) *pyjson.Object {
	rows := []any{}
	takeNow, stops := 0, ""
	walk := len(chain) > 1
	for index, route := range chain {
		marker := ActiveMarker(route.Kind, route.Model, nil)
		bill := BillingVerdict(role, route, billing, path)
		var why string
		switch {
		case marker != nil && walk:
			why = "skipped: quota marker until " + UntilText(marker.Value("until"), nil)
		case pyjson.Eq(bill.Value("verdict"), "refused"):
			why = "stops the start: billing refused"
		case marker != nil:
			why = "marked, but the role's only route: a start takes it anyway, with a warning"
		default:
			why = "eligible"
		}
		var markerField any
		if marker != nil {
			kept := pyjson.NewObject()
			for _, key := range []string{"key", "until", "source", "origin", "cls", "how"} {
				if value, ok := marker.Get(key); ok {
					kept.Set(key, value)
				}
			}
			markerField = kept
		}
		rows = append(rows, merge(pyjson.NewObject("index", index+1), route.Fields(), pyjson.NewObject(
			"billing", bill, "marker", markerField, "eligible", why == "eligible" || strings.HasPrefix(why, "marked"),
			"why", why)))
		if takeNow == 0 && stops == "" && !(marker != nil && walk) {
			if pyjson.Eq(bill.Value("verdict"), "refused") {
				stops = fmt.Sprintf("entry %d is refused by billing: %s", index+1, pyjson.Str(bill.Value("detail")))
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
	return pyjson.NewObject("role", role, "path", path, "metered", billing.Metered, "routes", rows, "next", next,
		"stops", strOrNone(stops))
}

// RouteMain is `lane route [role] [--json]`.
func RouteMain(role string, asJSON bool) error {
	path := TablePath()
	if !isFile(path) {
		return Fail("no routing table on this machine to show: %s does not exist: copy %s from the Loomatic "+
			"repository there and set your routes (with none, every lane starts on explicit --kind, --model and "+
			"--effort)", path, RoutingExample)
	}
	chains, billing, err := ReadTable(path)
	if err != nil {
		return err
	}
	var roles []string
	if role != "" {
		roles = []string{role}
		if !chains.Has(role) {
			if contains(ExplicitRoles, role) {
				return Fail("%s has no [roles.%s]: role %s starts on explicit --kind, --model and --effort, with no "+
					"chain", path, role, role)
			}
			return Fail("%s has no [roles.%s]", path, role)
		}
	} else {
		for _, name := range Roles {
			if chains.Has(name) {
				roles = append(roles, name)
			}
		}
	}
	views := []any{}
	for _, name := range roles {
		views = append(views, Survey(name, chains.Get(name), billing, path))
	}
	if asJSON {
		fmt.Fprintln(stdout, pyjson.DumpIndent(views, 2, false))
		return nil
	}
	if len(views) == 0 {
		fmt.Fprintf(stdout, "no roles in %s\n", path)
	}
	for _, item := range views {
		view := item.(*pyjson.Object)
		fmt.Fprintf(stdout, "role %s (%s; metered = \"%s\"):\n", pyjson.Str(view.Value("role")),
			pyjson.Str(view.Value("path")), pyjson.Str(view.Value("metered")))
		for _, rowItem := range view.Value("routes").([]any) {
			row := rowItem.(*pyjson.Object)
			var values []string
			for _, key := range routeFields {
				if row.Truthy(key) {
					values = append(values, pyjson.Str(row.Value(key)))
				}
			}
			bill := row.Object("billing")
			billed := ""
			switch pyjson.Str(bill.Value("verdict")) {
			case "subscription":
				billed = "subscription"
			case "allowed":
				billed = "metered, allowed"
			default:
				if bill.Truthy("metered") {
					billed = "metered, "
				}
				billed += "refused: " + pyjson.Str(bill.Value("detail"))
			}
			mark := ""
			if pyjson.Eq(row.Value("index"), view.Value("next")) {
				mark = " <- next"
			}
			fmt.Fprintf(stdout, "  %s. %s  [%s]  %s%s\n", pyjson.Str(row.Value("index")), strings.Join(values, " / "),
				billed, pyjson.Str(row.Value("why")), mark)
		}
		if view.Truthy("next") {
			fmt.Fprintf(stdout, "  a start --role %s now takes entry %s (its login checked then)\n",
				pyjson.Str(view.Value("role")), pyjson.Str(view.Value("next")))
		} else {
			fmt.Fprintf(stdout, "  a start --role %s now stops: %s\n", pyjson.Str(view.Value("role")),
				pyjson.Str(view.Value("stops")))
		}
	}
	return nil
}
