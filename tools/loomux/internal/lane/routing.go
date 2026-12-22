package lane

// `lane start --role`: a role's harness, model and effort from the machine's routing table (routing.py). This file:
// the table, its chains and [billing]; routing_plan.go: the plan, the billing check and `lane route`.

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	fallbackKey      = "fallback"
	routesKey        = "routes"
	MaxChain         = 6
	billingKey       = "billing"
	DefaultMetered   = "deny"
	DefaultMaxEffort = "high"
	RoutingExample   = "tools/loomux/routing.example.toml"
)

var (
	routeFields     = []string{"kind", "model", "effort"}
	EffortOrder     = []string{"off", "none", "minimal", "low", "medium", "high", "xhigh", "max"}
	EffortRank      = map[string]int{"off": 0, "none": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5, "max": 6}
	MeteredModes    = []string{"deny", "listed", "allow"}
	listedKeys      = []string{"role", "provider", "model"}
	PISubscriptions = []string{"google-ai-ultra", "openai-codex"}
	ExplicitRoles   = []string{"coordinator"}
)

// Listed is one [[billing.listed]] route.
type Listed struct{ Role, Provider, Model string }

// Billing is the table's [billing] settings.
type Billing struct {
	Metered   string
	MaxEffort string
	Listed    []Listed
	Path      string // "" for the defaults (no table)
}

// DefaultBilling is the billing settings without a table.
func DefaultBilling() Billing { return Billing{Metered: DefaultMetered, MaxEffort: DefaultMaxEffort} }

// Source names where the settings come from.
func (b Billing) Source() string {
	if b.Path != "" {
		return "[billing] in " + b.Path
	}
	return "the default billing settings (no routing table)"
}

func (b Billing) lists(entry Listed) bool {
	for _, item := range b.Listed {
		if item == entry {
			return true
		}
	}
	return false
}

// Route is one route of a role's chain ("" for a missing model or effort). EmptyEffort: an explicit --effort given
// empty (Python's "" against None), which CheckBilling refuses as an unknown effort; a table's effort is never empty.
// EmptyModel: an explicit --model given empty, kept given as Python's take keeps it (Pi refuses it; a forwarded
// start passes it on instead of taking the role's model there).
type Route struct {
	Role, Kind, Model, Effort string
	EmptyEffort, EmptyModel   bool
}

// Same is whether two routes are the same harness, model and effort.
func (r Route) Same(other Route) bool {
	return r.Kind == other.Kind && r.Model == other.Model && r.Effort == other.Effort
}

// Shown is the route as `kind / model / effort`.
func (r Route) Shown() string {
	var values []string
	for _, value := range []string{r.Kind, r.Model, r.Effort} {
		if value != "" {
			values = append(values, value)
		}
	}
	return strings.Join(values, " / ")
}

// Fields is the route's non-empty fields.
func (r Route) Fields() *jsonvalue.Object {
	out := jsonvalue.NewObject()
	for _, pair := range [][2]string{{"kind", r.Kind}, {"model", r.Model}, {"effort", r.Effort}} {
		if pair[1] != "" {
			out.Set(pair[0], pair[1])
		}
	}
	return out
}

// TablePath is ${XDG_CONFIG_HOME:-$HOME/.config}/loomux/routing.toml (shared.ConfigFile).
func TablePath() string { return shared.ConfigFile(nil, "routing.toml") }

// effortRank is an effort's rank; ok false for an unknown one.
func effortRank(effort string) (int, bool) {
	rank, ok := EffortRank[strings.ToLower(strings.TrimSpace(effort))]
	return rank, ok
}

func sortedObjectKeys(object *jsonvalue.Object, known []string) []string {
	var out []string
	for _, key := range object.Keys() {
		if !contains(known, key) {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

func knownKinds() string {
	var kinds []string
	for kind := range Access {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return strings.Join(kinds, ", ")
}

// checkedRoute is one route's keys and values, each checked.
func checkedRoute(where, role string, entry *jsonvalue.Object, keys []string, maxEffort string) (Route, error) {
	if unknown := sortedObjectKeys(entry, keys); len(unknown) > 0 {
		return Route{}, Fail("%s: unknown key(s) %s; a route has kind, model and effort, a role's fallbacks are "+
			"further entries of its chain, [[roles.<role>.routes]], never an alternative or a nested route", where,
			strings.Join(unknown, ", "))
	}
	for _, key := range entry.Keys() {
		if key == fallbackKey {
			continue
		}
		text, ok := entry.Value(key).(string)
		if !ok || strings.TrimSpace(text) == "" {
			return Route{}, Fail("%s: %s must be a non-empty string (one value, never a list)", where, key)
		}
	}
	kind, model, effort := textOf(entry.Value("kind")), textOf(entry.Value("model")), textOf(entry.Value("effort"))
	if !entry.Has("kind") {
		return Route{}, Fail("%s: kind is required (%s)", where, knownKinds())
	}
	if _, ok := Access[kind]; !ok {
		return Route{}, Fail("%s: unknown kind %s (known: %s)", where, kind, knownKinds())
	}
	if kind == "pi" && !entry.Has("model") {
		return Route{}, Fail("%s: a pi route needs a model (Pi's login check needs it)", where)
	}
	if err := orchestratorRefusal(where, kind, model); err != nil {
		return Route{}, err
	}
	if entry.Has("effort") {
		rank, ok := effortRank(effort)
		if !ok {
			return Route{}, Fail("%s: unknown effort %s (known: %s)", where, effort, strings.Join(EffortOrder, ", "))
		}
		if rank > EffortRank[maxEffort] {
			return Route{}, Fail("%s: effort %s is refused: above max_effort %s ([billing] in the table; raising it "+
				"there is the user's decision)", where, effort, maxEffort)
		}
	}
	return Route{Role: role, Kind: kind, Model: model, Effort: effort}, nil
}

// orchestratorRefusal refuses an agy orchestrator model, which hands execution to other models inside the session: an
// automatic model switch (principle 4). The one check of a table route, an explicit start and a forwarded one.
func orchestratorRefusal(where, kind, model string) error {
	if kind != "agy" || !strings.Contains(strings.ToLower(model), "orchestrator") {
		return nil
	}
	return Fail("%s: agy model %s is refused: an orchestrator model switches models inside a session, and nothing "+
		"switches model by itself (docs/principles.md, principle 4); name a single model", where, model)
}

// warned is the (path, role) pairs whose deprecated shape was warned about in this process.
var warned = map[string]bool{}

func deprecated(where, path, role string) {
	if warned[path+"\x00"+role] {
		return
	}
	warned[path+"\x00"+role] = true
	fmt.Fprintf(stderr, "warning: %s: [roles.%s.fallback] is deprecated and read as a chain of two routes for this "+
		"release only: move both routes to [[roles.%s.routes]] (the primary first; %s)\n", where, role, role,
		RoutingExample)
}

// trimBracket is where[:-1].
func trimBracket(where string) string { return where[:len(where)-1] }

// checkedEntry is one role's chain.
func checkedEntry(where, role string, value any, maxEffort string) ([]Route, error) {
	entry, ok := value.(*jsonvalue.Object)
	if !ok {
		return nil, Fail("%s must be a table", where)
	}
	if entry.Has(routesKey) {
		if mixed := sortedObjectKeys(entry, []string{routesKey}); len(mixed) > 0 {
			return nil, Fail("%s: mixes [[roles.%s.routes]] with %s: a role is either one route (kind, model, "+
				"effort) or a chain, [[roles.%s.routes]], never both", where, role, strings.Join(mixed, ", "), role)
		}
		items, isList := entry.Value(routesKey).([]any)
		okItems := isList && len(items) > 0
		for _, item := range items {
			if _, isObject := item.(*jsonvalue.Object); !isObject {
				okItems = false
			}
		}
		if !okItems {
			return nil, Fail("%s: routes must be a non-empty array of route tables, [[roles.%s.routes]]", where, role)
		}
		if len(items) > MaxChain {
			return nil, Fail("%s: %d routes: a chain has at most %d", where, len(items), MaxChain)
		}
		var chain []Route
		for number, item := range items {
			route, err := checkedRoute(fmt.Sprintf("%s.routes] entry %d", trimBracket(where), number+1), role,
				item.(*jsonvalue.Object), routeFields, maxEffort)
			if err != nil {
				return nil, err
			}
			for earlier, other := range chain {
				if route.Same(other) {
					return nil, Fail("%s.routes] entry %d is identical to entry %d: each entry of a chain is another "+
						"route", trimBracket(where), number+1, earlier+1)
				}
			}
			chain = append(chain, route)
		}
		return chain, nil
	}
	route, err := checkedRoute(where, role, entry, append(append([]string{}, routeFields...), fallbackKey), maxEffort)
	if err != nil {
		return nil, err
	}
	if !entry.Has(fallbackKey) {
		return []Route{route}, nil
	}
	fallbackWhere := trimBracket(where) + ".fallback]"
	fallback, ok := entry.Value(fallbackKey).(*jsonvalue.Object)
	if !ok {
		return nil, Fail("%s must be a table, [roles.<role>.fallback] (one route, never a list; a chain is "+
			"[[roles.<role>.routes]])", fallbackWhere)
	}
	second, err := checkedRoute(fallbackWhere, role, fallback, routeFields, maxEffort)
	if err != nil {
		return nil, err
	}
	if second.Same(route) {
		return nil, Fail("%s is identical to the role's own route: a fallback is another route", fallbackWhere)
	}
	return []Route{route, second}, nil
}

// checkedFallbacks checks a chain's fallback entries: a metered one must be listed for its role.
func checkedFallbacks(where, role string, chain []Route, billing Billing, legacy bool) error {
	for number, route := range chain[1:] {
		if route.Kind != "pi" {
			continue
		}
		pi := PiRouteOf(route.Model)
		at := fmt.Sprintf("%s.routes] entry %d", trimBracket(where), number+2)
		if legacy {
			at = trimBracket(where) + ".fallback]"
		}
		if pi == nil {
			return Fail("%s: a pi fallback is <provider>/<model> (no space), so its billing can be checked: %s", at,
				jsonvalue.Quote(route.Model))
		}
		if MeteredRoute(route.Kind, pi) && !billing.lists(Listed{role, pi.Provider, pi.Model}) {
			return Fail("%s: metered route pi %s/%s (provider %s is no subscription: billed per use) is a fallback a "+
				"start would take by itself, so it needs a [[billing.listed]] with role %s, provider %s, model %s (the "+
				"listing is your consent; %s)", at, pi.Provider, pi.Model, pi.Provider, role, pi.Provider, pi.Model,
				billing.Source())
		}
	}
	return nil
}

// checkedOrder refuses a chain with a metered entry before a subscription one: a walk would spend money while a
// subscription route is still untried.
func checkedOrder(where, role string, chain []Route) error {
	metered := -1
	for number, route := range chain {
		var pi *PiRoute
		if route.Kind == "pi" {
			pi = PiRouteOf(route.Model)
		}
		if MeteredRoute(route.Kind, pi) {
			if metered < 0 {
				metered = number
			}
			continue
		}
		if metered >= 0 {
			return Fail("%s: role %s's chain has the metered entry %d (%s) before the subscription entry %d (%s): metered "+
				"entries go last, so a start spends money only once every subscription route is skipped", where, role,
				metered+1, chain[metered].Shown(), number+1, route.Shown())
		}
	}
	return nil
}

func hasSpace(text string) bool { return strings.IndexFunc(text, unicode.IsSpace) >= 0 }

// checkedBilling is [billing], checked.
func checkedBilling(path string, value any) (Billing, error) {
	where := path + ": [billing]"
	entry, ok := value.(*jsonvalue.Object)
	if !ok {
		return Billing{}, Fail("%s must be a table", where)
	}
	if unknown := sortedObjectKeys(entry, []string{"metered", "max_effort", "listed"}); len(unknown) > 0 {
		return Billing{}, Fail("%s: unknown key(s) %s (known: metered, max_effort, listed)", where,
			strings.Join(unknown, ", "))
	}
	metered := any(DefaultMetered)
	if entry.Has("metered") {
		metered = entry.Value("metered")
	}
	if text, isText := metered.(string); !isText || !contains(MeteredModes, text) {
		return Billing{}, Fail("%s: metered must be one of %s, not %s", where, strings.Join(MeteredModes, ", "),
			jsonvalue.Repr(metered))
	}
	maxEffort := any(DefaultMaxEffort)
	if entry.Has("max_effort") {
		maxEffort = entry.Value("max_effort")
	}
	text, isText := maxEffort.(string)
	if _, known := effortRank(text); !isText || !known {
		return Billing{}, Fail("%s: max_effort must be one of %s, not %s", where, strings.Join(EffortOrder, ", "),
			jsonvalue.Repr(maxEffort))
	}
	listed := any([]any{})
	if entry.Has("listed") {
		listed = entry.Value("listed")
	}
	items, isList := listed.([]any)
	if !isList {
		return Billing{}, Fail("%s: listed must be an array of tables, [[billing.listed]]", where)
	}
	var routes []Listed
	for _, item := range items {
		object, isObject := item.(*jsonvalue.Object)
		good := isObject && object.Len() == 3
		for _, key := range listedKeys {
			value, isValue := object.Value(key).(string)
			if !object.Has(key) || !isValue || strings.TrimSpace(value) == "" || hasSpace(value) {
				good = false
			}
		}
		if !good {
			return Billing{}, Fail("%s: each [[billing.listed]] has exactly role, provider and model, non-empty strings "+
				"without spaces", where)
		}
		role := object.Value("role").(string)
		if !contains(Roles, role) {
			return Billing{}, Fail("%s: listed role %s is unknown (known: %s)", where, role, strings.Join(Roles, ", "))
		}
		routes = append(routes, Listed{role, object.Value("provider").(string), object.Value("model").(string)})
	}
	return Billing{metered.(string), strings.ToLower(strings.TrimSpace(text)), routes, path}, nil
}

// Chains is every role's chain, in the table's order.
type Chains struct {
	Order []string
	Of    map[string][]Route
}

// Get is a role's chain (nil without one).
func (c Chains) Get(role string) []Route { return c.Of[role] }

// Has is whether the table routes the role.
func (c Chains) Has(role string) bool { _, ok := c.Of[role]; return ok }

// ReadTable is every role's chain in the table and its billing settings, each checked.
func ReadTable(path string) (Chains, Billing, error) {
	if !isFile(path) {
		return Chains{}, Billing{}, Fail("--role needs a routing table and %s does not exist: copy %s from the "+
			"Loomatic repository there and set your routes, or pass --kind/--model/--effort", path, RoutingExample)
	}
	data, billing, err := readBilling(path)
	if err != nil {
		return Chains{}, Billing{}, err
	}
	rolesValue := any(jsonvalue.NewObject())
	if data.Has("roles") {
		rolesValue = data.Value("roles")
	}
	roles, ok := rolesValue.(*jsonvalue.Object)
	if !ok {
		return Chains{}, Billing{}, Fail("%s: `roles` must be tables, [roles.<role>]", path)
	}
	chains := Chains{Of: map[string][]Route{}}
	for _, role := range roles.Keys() {
		where := fmt.Sprintf("%s: [roles.%s]", path, role)
		if issue, retired := RetiredRoles[role]; retired {
			return Chains{}, Billing{}, Fail("%s: role %s is retired (%s): remove the section, and start such a lane "+
				"with another role or explicit --kind/--model/--effort (known: %s)", where, role, issue,
				strings.Join(Roles, ", "))
		}
		if !contains(Roles, role) {
			return Chains{}, Billing{}, Fail("%s: unknown role (known: %s)", where, strings.Join(Roles, ", "))
		}
		entry := roles.Value(role)
		chain, err := checkedEntry(where, role, entry, billing.MaxEffort)
		if err != nil {
			return Chains{}, Billing{}, err
		}
		chains.Order = append(chains.Order, role)
		chains.Of[role] = chain
		object, _ := entry.(*jsonvalue.Object)
		legacy := object != nil && !object.Has(routesKey) && object.Has(fallbackKey)
		if err := checkedFallbacks(where, role, chain, billing, legacy); err != nil {
			return Chains{}, Billing{}, err
		}
		if err := checkedOrder(where, role, chain); err != nil {
			return Chains{}, Billing{}, err
		}
		if role == ReviewRole {
			if err := checkedReviewVendors(where, chain); err != nil {
				return Chains{}, Billing{}, err
			}
		}
		if legacy {
			deprecated(where, path, role)
		}
	}
	if err := checkedCoverage(path, chains); err != nil {
		return Chains{}, Billing{}, err
	}
	return chains, billing, nil
}

// LoadTable is every role's chain in the table, each checked.
func LoadTable(path string) (Chains, error) {
	chains, _, err := ReadTable(path)
	return chains, err
}

// LoadBilling is the billing settings of the table at path, [billing] alone checked (every start's billing check:
// a [roles.*] error refuses --role starts and `lane route`, never an explicit --kind start); the defaults when there
// is no table.
func LoadBilling(path string) (Billing, error) {
	if !isFile(path) {
		return DefaultBilling(), nil
	}
	_, billing, err := readBilling(path)
	return billing, err
}

// readBilling is the table at path and its [billing], checked: the table's top-level keys, then [billing] alone.
func readBilling(path string) (*jsonvalue.Object, Billing, error) {
	data, err := readTOML(path)
	if err != nil {
		return nil, Billing{}, Fail("%s: unreadable routing table (%s)", path, err)
	}
	if extra := sortedObjectKeys(data, []string{"roles", billingKey}); len(extra) > 0 {
		return nil, Billing{}, Fail("%s: unknown top-level key(s) %s; routes go in [roles.<role>], the billing "+
			"settings in [billing]", path, strings.Join(extra, ", "))
	}
	billingValue := any(jsonvalue.NewObject())
	if data.Has(billingKey) {
		billingValue = data.Value(billingKey)
	}
	billing, err := checkedBilling(path, billingValue)
	return data, billing, err
}

// readTOML is tomllib.loads: the document as ordered objects (tables in the document's order).
func readTOML(path string) (*jsonvalue.Object, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s", osErrorText(err))
	}
	var data map[string]any
	meta, err := toml.Decode(string(raw), &data)
	if err != nil {
		return nil, err
	}
	order := map[string]int{}
	for index, key := range meta.Keys() {
		name := key.String()
		if _, seen := order[name]; !seen {
			order[name] = index
		}
	}
	return tomlValue(data, "", order).(*jsonvalue.Object), nil
}

func tomlValue(value any, path string, order map[string]int) any {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		position := func(key string) int {
			name := key
			if path != "" {
				name = path + "." + key
			}
			if index, ok := order[name]; ok {
				return index
			}
			return 1 << 30
		}
		sort.SliceStable(keys, func(a, b int) bool {
			if position(keys[a]) != position(keys[b]) {
				return position(keys[a]) < position(keys[b])
			}
			return keys[a] < keys[b]
		})
		out := jsonvalue.NewObject()
		for _, key := range keys {
			child := key
			if path != "" {
				child = path + "." + key
			}
			out.Set(key, tomlValue(v[key], child, order))
		}
		return out
	case []map[string]any:
		out := make([]any, len(v))
		for index, item := range v {
			out[index] = tomlValue(item, path, order)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for index, item := range v {
			out[index] = tomlValue(item, path, order)
		}
		return out
	case int64:
		return int(v)
	}
	return value
}
