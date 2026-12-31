package lane

// `lane start --role`: a role's harness, model and effort from the machine's routing table (routing.py). This file:
// the table, its chains and [billing]; routing_plan.go: the plan, the billing check and `lane route`.

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	fallbackKey      = "fallback"
	sameVendorKey    = "same_vendor_fallback"
	routesKey        = "routes"
	MaxChain         = 6
	billingKey       = "billing"
	piAliasesKey     = "pi_aliases"
	piOAuthKey       = "pi_oauth_subscriptions"
	DefaultMetered   = "deny"
	DefaultMaxEffort = "high"
	RoutingExample   = "tools/loomux/routing.example.toml"
	// AgyACPProvider is pi-agy-acp's Pi provider (#648): Pi driving the unmodified agy through `agy acp`, on agy's own
	// login, with useG1Credits false (a subscription route); `agy models` is its login check, `agy usage --json` its
	// quota source.
	AgyACPProvider = "agy-acp"
)

var (
	routeFields     = []string{"kind", "model", "effort"}
	EffortOrder     = []string{"off", "none", "minimal", "low", "medium", "high", "xhigh", "max"}
	EffortRank      = map[string]int{"off": 0, "none": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5, "max": 6}
	MeteredModes    = []string{"deny", "listed", "allow"}
	listedKeys      = []string{"role", "provider", "model"}
	PISubscriptions = []string{"google-ai-ultra", "openai-codex", AgyACPProvider}
	// PIAliasKey is a [billing.pi_aliases] key: another login of a subscription provider (#644).
	PIAliasKey = regexp.MustCompile(`^openai-codex-[a-z0-9]+(-[a-z0-9]+)*$`)
	// PIAliasTargets are the providers an alias may log into in this version: OpenAI's subscription only.
	PIAliasTargets = []string{"openai-codex"}
	// PIOAuthProviders are the built-in Pi providers [billing] pi_oauth_subscriptions may name in this version: their
	// stored OAuth sign-in is a subscription (openai's "Sign in with ChatGPT"), their API key stays metered (#644).
	PIOAuthProviders = []string{"openai"}
	// roleKeys are a [roles.<role>] section's keys besides its route or chain: its class and its one-line about.
	roleKeys = []string{"class", "about"}
)

// Listed is one [[billing.listed]] route.
type Listed struct{ Role, Provider, Model string }

// PiAliases is [billing.pi_aliases]: each alias Pi provider and the subscription provider it is another login of
// (#644). nil or empty: none. An alias route is a subscription route of its target, never metered.
type PiAliases map[string]string

// Names is the aliases, sorted.
func (a PiAliases) Names() []string {
	out := make([]string, 0, len(a))
	for alias := range a {
		out = append(out, alias)
	}
	sort.Strings(out)
	return out
}

// PiRoutes is what makes a Pi provider outside PISubscriptions a subscription one (#644): an alias of one, or a
// built-in provider whose OAuth sign-in the table declares a subscription (only its stored OAuth credential: its API
// key stays metered, which the login check and pi-loomatic-core hold).
type PiRoutes struct {
	Aliases PiAliases
	OAuth   []string
}

// subscription is whether provider is a subscription one through these routes.
func (p PiRoutes) subscription(provider string) bool {
	_, alias := p.Aliases[provider]
	return alias || contains(p.OAuth, provider)
}

// Canonical is the built-in provider a subscription route of provider runs on ("" for none): an alias's target, an
// OAuth provider itself.
func (p PiRoutes) Canonical(provider string) string {
	if target := p.Aliases[provider]; target != "" {
		return target
	}
	if contains(p.OAuth, provider) {
		return provider
	}
	return ""
}

// Billing is the table's [billing] settings.
type Billing struct {
	Metered   string
	MaxEffort string
	Listed    []Listed
	Path      string // "" for the defaults (no table)
	Aliases   PiAliases
	OAuth     []string // pi_oauth_subscriptions
}

// Pi is the billing's Pi subscription routes.
func (b Billing) Pi() PiRoutes { return PiRoutes{b.Aliases, b.OAuth} }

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
// start passes it on instead of taking the role's model there). SameVendorFallback: a review-class chain entry the
// owner marked same_vendor_fallback = true (#415): of the authors' vendor, a walk takes it only once no cross-vendor
// subscription entry is eligible, before any metered one; sameVendorSet: the entry names the key, true or false (only
// a review-class role's subscription entry may).
type Route struct {
	Role, Kind, Model, Effort string
	EmptyEffort, EmptyModel   bool
	SameVendorFallback        bool
	sameVendorSet             bool
	// classified, metered: the entry's billing class, set once at its table's load from that load's [billing]
	// (#644: its [billing.pi_aliases]); meteredEntry reads it. An entry never classified is classified without
	// aliases (an alias is then metered: fail closed).
	classified, metered bool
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
		if key == fallbackKey || key == sameVendorKey {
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
	flagged, set := false, entry.Has(sameVendorKey)
	if set {
		value, isBool := entry.Value(sameVendorKey).(bool)
		if !isBool {
			return Route{}, Fail("%s: %s must be true or false, not %s", where, sameVendorKey,
				jsonvalue.Repr(entry.Value(sameVendorKey)))
		}
		flagged = value
	}
	return Route{Role: role, Kind: kind, Model: model, Effort: effort, SameVendorFallback: flagged,
		sameVendorSet: set}, nil
}

// orchestratorRefusal refuses an agy orchestrator model, which hands execution to other models inside the session: an
// automatic model switch (principle 4), on agy itself or through pi-agy-acp (`pi` on `agy-acp/<model>`, #648). The one
// check of a table route, an explicit start and a forwarded one.
func orchestratorRefusal(where, kind, model string) error {
	if !strings.Contains(strings.ToLower(agyModelOf(Route{Kind: kind, Model: model})), "orchestrator") {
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
				item.(*jsonvalue.Object), append(append([]string{}, routeFields...), sameVendorKey), maxEffort)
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
		if meteredEntry(route) && !billing.lists(Listed{role, pi.Provider, pi.Model}) {
			return Fail("%s: metered route pi %s/%s (provider %s is no subscription: billed per use) is a fallback a "+
				"start would take by itself, so it needs a [[billing.listed]] with role %s, provider %s, model %s (the "+
				"listing is your consent; %s)", at, pi.Provider, pi.Model, pi.Provider, role, pi.Provider, pi.Model,
				billing.Source())
		}
	}
	return nil
}

// checkedOrder refuses a chain with a metered entry before a subscription one: a walk would spend money while a
// subscription route is still untried (an alias route is a subscription one, #644).
func checkedOrder(where, role string, chain []Route) error {
	metered := -1
	for number, route := range chain {
		if meteredEntry(route) {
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

// checkedSameVendor refuses same_vendor_fallback, true or false, outside a review-class role (only a review is ever of
// its authors' vendor or not) or on a metered entry (the fallback is a subscription route taken before any metered
// one, never a metered route moved ahead of the others).
func checkedSameVendor(where, role, class string, chain []Route) error {
	for number, route := range chain {
		if !route.sameVendorSet {
			continue
		}
		at := fmt.Sprintf("%s.routes] entry %d (%s)", trimBracket(where), number+1, route.Shown())
		if class != ClassReview {
			return Fail("%s: %s is a review-class role's key only (role %s is of class %s): it lets a review take a "+
				"route of its authors' vendor as a fallback (docs/principles.md, principle 8)", at, sameVendorKey,
				role, class)
		}
		if meteredEntry(route) {
			return Fail("%s: %s is refused on a metered entry: the same-vendor fallback is a subscription route taken "+
				"before every metered one (docs/principles.md, principle 8)", at, sameVendorKey)
		}
	}
	return nil
}

// meteredEntry is whether a chain entry is billed per use: its class from its table's load (classify), else
// MeteredRoute without aliases (fail closed).
func meteredEntry(route Route) bool {
	if route.classified {
		return route.metered
	}
	return routeMetered(route, PiRoutes{})
}

// routeMetered is MeteredRoute of a route.
func routeMetered(route Route, aliases PiRoutes) bool {
	var pi *PiRoute
	if route.Kind == "pi" {
		pi = PiRouteOf(route.Model)
	}
	return MeteredRoute(route.Kind, pi, aliases)
}

// classify is the route with its billing class under aliases, the deciding billing's Pi routes (#644).
func classify(route Route, aliases PiRoutes) Route {
	route.classified, route.metered = true, routeMetered(route, aliases)
	return route
}

func hasSpace(text string) bool { return strings.IndexFunc(text, unicode.IsSpace) >= 0 }

// checkedBilling is [billing], checked.
func checkedBilling(path string, value any) (Billing, error) {
	where := path + ": [billing]"
	entry, ok := value.(*jsonvalue.Object)
	if !ok {
		return Billing{}, Fail("%s must be a table", where)
	}
	if unknown := sortedObjectKeys(entry, []string{"metered", "max_effort", "listed", piAliasesKey, piOAuthKey}); len(unknown) > 0 {
		return Billing{}, Fail("%s: unknown key(s) %s (known: metered, max_effort, listed, %s, %s)", where,
			strings.Join(unknown, ", "), piAliasesKey, piOAuthKey)
	}
	aliases, err := checkedPiAliases(where, entry)
	if err != nil {
		return Billing{}, err
	}
	oauth, err := checkedPiOAuth(where, entry)
	if err != nil {
		return Billing{}, err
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
		if !RoleName.MatchString(role) {
			return Billing{}, Fail("%s: listed role %s is unknown: a role's name is %s", where, role, RoleNamePattern)
		}
		routes = append(routes, Listed{role, object.Value("provider").(string), object.Value("model").(string)})
	}
	return Billing{metered.(string), strings.ToLower(strings.TrimSpace(text)), routes, path, aliases, oauth}, nil
}

// checkedPiOAuth is [billing] pi_oauth_subscriptions, checked: the built-in Pi providers whose stored OAuth sign-in is
// a subscription, openai alone in this version (#644, the owner's decision of 2026-12-31). Without it such a provider
// stays metered.
func checkedPiOAuth(where string, entry *jsonvalue.Object) ([]string, error) {
	if !entry.Has(piOAuthKey) {
		return nil, nil
	}
	items, isList := entry.Value(piOAuthKey).([]any)
	if !isList {
		return nil, Fail("%s: %s must be an array of provider names (%s)", where, piOAuthKey,
			strings.Join(PIOAuthProviders, ", "))
	}
	var out []string
	for _, item := range items {
		name, isText := item.(string)
		if !isText || !contains(PIOAuthProviders, name) || contains(out, name) {
			return nil, Fail("%s: %s entry %s is refused: only %s, once each, in this version (its OAuth sign-in is the "+
				"subscription; its API key stays metered)", where, piOAuthKey, jsonvalue.Repr(item),
				strings.Join(PIOAuthProviders, ", "))
		}
		out = append(out, name)
	}
	return out, nil
}

// checkedPiAliases is [billing.pi_aliases], checked: each key an alias provider name (PIAliasKey), each value the
// subscription provider it is another login of, openai-codex alone in this version (#644). A built-in or models.json
// provider of the same name is refused where Pi runs (the preflight and pi-loomatic-core): this machine's table cannot
// see that host's Pi.
func checkedPiAliases(where string, entry *jsonvalue.Object) (PiAliases, error) {
	if !entry.Has(piAliasesKey) {
		return nil, nil
	}
	table, ok := entry.Value(piAliasesKey).(*jsonvalue.Object)
	if !ok {
		return nil, Fail("%s: %s must be a table, [billing.%s] (alias = \"openai-codex\")", where, piAliasesKey,
			piAliasesKey)
	}
	aliases := PiAliases{}
	for _, alias := range table.Keys() {
		if !PIAliasKey.MatchString(alias) {
			return nil, Fail("%s: [billing.%s] key %s is no alias name: an alias is %s", where, piAliasesKey,
				jsonvalue.Quote(alias), PIAliasKey.String())
		}
		target, isText := table.Value(alias).(string)
		if !isText || !contains(PIAliasTargets, target) {
			return nil, Fail("%s: [billing.%s] %s = %s is refused: an alias logs into %s only in this version (another "+
				"subscription provider, metered or not, is never aliased)", where, piAliasesKey, alias,
				jsonvalue.Repr(table.Value(alias)), strings.Join(PIAliasTargets, ", "))
		}
		aliases[alias] = target
	}
	return aliases, nil
}

// Chains is every role's chain, in the table's order, with its class and about, and the table's Pi subscription
// routes (what classifies its entries, #644).
type Chains struct {
	Order []string
	Of    map[string][]Route
	Class map[string]string
	About map[string]string
	Pi    PiRoutes
}

// ClassOf is a role's class: the table's for a role it declares, else the built-in role's (DefaultClasses); ok false
// for a role neither declares.
func (c Chains) ClassOf(role string) (string, bool) {
	if class, ok := c.Class[role]; ok {
		return class, true
	}
	class, ok := DefaultClasses[role]
	return class, ok
}

// Known is every role a start may name: the table's, in its order, then the built-in ones it does not declare.
func (c Chains) Known() []string {
	known := append([]string{}, c.Order...)
	for _, role := range Roles {
		if !contains(known, role) {
			known = append(known, role)
		}
	}
	return known
}

// Declared is a role's class in a table that exists: the table's for a role it declares, else an explicit-only anchor's
// (coordinator, advisor); ok false for any other role, a built-in one it does not declare included (#643). What a
// start, `lane route` and `lane quota mark` may name; ClassOf and Known stay the wider set [[billing.listed]] admits.
func (c Chains) Declared(role string) (string, bool) {
	if class, ok := c.Class[role]; ok {
		return class, true
	}
	class := DefaultClasses[role]
	return class, ExplicitOnly(class)
}

// Undeclared are the explicit-only anchors the table does not declare, of class ("" for all), in RoleClasses order.
func (c Chains) Undeclared(class string) []string {
	var out []string
	for _, of := range RoleClasses {
		for _, role := range Roles {
			if _, declared := c.Class[role]; !declared && ExplicitOnly(of) && DefaultClasses[role] == of &&
				(class == "" || class == of) {
				out = append(out, role)
			}
		}
	}
	return out
}

// Named is a role as a list shows it: its name, its class and, when it has one, its about.
func (c Chains) Named(role string) string {
	text := fmt.Sprintf("%s (%s)", role, c.Class[role])
	if about := c.About[role]; about != "" {
		text += ": " + about
	}
	return text
}

// OfClass is the table's roles of a class, in its order.
func (c Chains) OfClass(class string) []string {
	var out []string
	for _, role := range c.Order {
		if c.Class[role] == class {
			out = append(out, role)
		}
	}
	return out
}

// RoleClass is role's class in chains (empty without a table, at path). Without a table the built-in roles are known;
// with one, only the roles it declares and the explicit-only anchors: any other is refused, naming the declared roles
// with their class and about (#643).
func RoleClass(chains Chains, role, path string) (string, error) {
	if !isFile(path) {
		if class, ok := chains.ClassOf(role); ok {
			return class, nil
		}
		return "", Fail("unknown role %s: without a routing table (%s does not exist) the roles are the built-in %s",
			jsonvalue.Quote(role), path, strings.Join(Roles, ", "))
	}
	if class, ok := chains.Declared(role); ok {
		return class, nil
	}
	named := make([]string, len(chains.Order))
	for index, name := range chains.Order {
		named[index] = chains.Named(name)
	}
	declared := orDefault(strings.Join(named, "; "), "none")
	if anchors := chains.Undeclared(""); len(anchors) > 0 {
		declared += "; with explicit --kind, --model and --effort: " + strings.Join(anchors, ", ")
	}
	return "", Fail("unknown role %s: %s declares no [roles.%s] (declared roles: %s)", jsonvalue.Quote(role), path, role,
		declared)
}

// ResolveClass is role's class in the table at path (TablePath() for ""): ReadTable's refusal for a table it cannot
// load, RoleClass's for an unknown role.
func ResolveClass(role, path string) (string, error) {
	if path == "" {
		path = TablePath()
	}
	chains := Chains{}
	if isFile(path) {
		var err error
		if chains, _, err = ReadTable(path); err != nil {
			return "", err
		}
	}
	return RoleClass(chains, role, path)
}

// checkedClass is a [roles.<role>] section's class and about, and the section without them (its route or chain): a
// built-in role may omit its class; the anchors keep theirs (role coordinator the one coordinator, role review a
// review).
func checkedClass(where, role string, value any) (string, string, any, error) {
	entry, ok := value.(*jsonvalue.Object)
	if !ok {
		return "", "", value, nil // checkedEntry refuses it
	}
	class, declared := DefaultClasses[role], entry.Has("class")
	if declared {
		text, isText := entry.Value("class").(string)
		if !isText || !contains(RoleClasses, text) {
			return "", "", nil, Fail("%s: class must be one of %s, not %s", where, strings.Join(RoleClasses, ", "),
				jsonvalue.Repr(entry.Value("class")))
		}
		class = text
	} else if class == "" {
		return "", "", nil, Fail("%s: role %s has no class: add class = \"<class>\" (%s; only the built-in roles %s "+
			"may omit it)", where, role, strings.Join(RoleClasses, ", "), strings.Join(Roles, ", "))
	}
	about := ""
	if entry.Has("about") {
		text, isText := entry.Value("about").(string)
		if !isText || strings.ContainsAny(text, "\r\n") {
			return "", "", nil, Fail("%s: about must be one line of text, not %s", where, jsonvalue.Repr(entry.Value("about")))
		}
		about = strings.TrimSpace(text)
	}
	switch {
	case role == CoordinatorRole && class != ClassCoordinator:
		return "", "", nil, Fail("%s: role %s is the anchor of class %s and keeps it, not %s", where, role,
			ClassCoordinator, class)
	case role == ReviewRole && class != ClassReview:
		return "", "", nil, Fail("%s: role %s is the anchor of class %s and keeps it, not %s", where, role, ClassReview,
			class)
	case role == AdvisorRole && class != ClassAdvise:
		return "", "", nil, Fail("%s: role %s is the anchor of class %s and keeps it, not %s", where, role, ClassAdvise,
			class)
	case class == ClassCoordinator && role != CoordinatorRole:
		return "", "", nil, Fail("%s: class %s is role %s's alone (one coordinator role); give role %s another class",
			where, ClassCoordinator, CoordinatorRole, role)
	case class == ClassAdvise && role != AdvisorRole:
		return "", "", nil, Fail("%s: class %s is role %s's alone (one advisor role); give role %s another class",
			where, ClassAdvise, AdvisorRole, role)
	}
	rest := entry.Copy()
	for _, key := range roleKeys {
		rest.Delete(key)
	}
	return class, about, rest, nil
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
	chains := Chains{Of: map[string][]Route{}, Class: map[string]string{}, About: map[string]string{},
		Pi: billing.Pi()}
	for _, role := range roles.Keys() {
		where := fmt.Sprintf("%s: [roles.%s]", path, role)
		if issue, retired := RetiredRoles[role]; retired {
			return Chains{}, Billing{}, Fail("%s: role %s is retired (%s): remove the section, and start such a lane "+
				"with another role or explicit --kind/--model/--effort", where, role, issue)
		}
		if !RoleName.MatchString(role) {
			return Chains{}, Billing{}, Fail("%s: a role's name is %s", where, RoleNamePattern)
		}
		if _, kind := Access[role]; kind {
			return Chains{}, Billing{}, Fail("%s: a role is never named like a harness (%s): `%s quota mark <role|key>` "+
				"could not tell them apart", where, knownKinds(), Tool)
		}
		class, about, entry, err := checkedClass(where, role, roles.Value(role))
		if err != nil {
			return Chains{}, Billing{}, err
		}
		chain, err := checkedEntry(where, role, entry, billing.MaxEffort)
		if err != nil {
			return Chains{}, Billing{}, err
		}
		for index := range chain {
			chain[index] = classify(chain[index], billing.Pi())
		}
		chains.Order = append(chains.Order, role)
		chains.Of[role] = chain
		chains.Class[role], chains.About[role] = class, about
		for number, route := range chain {
			if route.Kind != "pi" {
				continue
			}
			if err := undeclaredAlias(fmt.Sprintf("%s entry %d", where, number+1), PiRouteOf(route.Model),
				billing); err != nil {
				return Chains{}, Billing{}, err
			}
		}
		object, _ := entry.(*jsonvalue.Object)
		legacy := object != nil && !object.Has(routesKey) && object.Has(fallbackKey)
		if err := checkedFallbacks(where, role, chain, billing, legacy); err != nil {
			return Chains{}, Billing{}, err
		}
		if err := checkedOrder(where, role, chain); err != nil {
			return Chains{}, Billing{}, err
		}
		if class == ClassReview {
			if err := checkedReviewVendors(where, role, chain); err != nil {
				return Chains{}, Billing{}, err
			}
		}
		if err := checkedSameVendor(where, role, class, chain); err != nil {
			return Chains{}, Billing{}, err
		}
		if legacy {
			deprecated(where, path, role)
		}
	}
	for _, listed := range billing.Listed {
		if _, ok := chains.ClassOf(listed.Role); !ok {
			return Chains{}, Billing{}, Fail("%s: [billing]: listed role %s is unknown (known: %s)", path, listed.Role,
				strings.Join(chains.Known(), ", "))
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
