package lane

// tools/mux/tests/lane/test_lane_billing.py, part 2: unlisted metered fallbacks, deny as the kill switch, the
// principle 4 property, bad tables, the example's defaults.

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
)

func TestAnUnlistedMeteredFallbackEntryRefusesTheTableInEveryMode(t *testing.T) {
	l := newLifecycle(t)
	words := "needs a [[billing.listed]] with role review, provider openrouter, model openai/model-b"
	legacy := "[roles.review]\nclass = \"review\"\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n[roles.review.fallback]\n" +
		"kind = \"pi\"\nmodel = \"openrouter/openai/model-b\"\n"
	for _, mode := range []string{"deny", "listed", "allow"} {
		for _, text := range []string{billingChain(mode, billingListed, "agy gemini-4-neon-high", "pi openrouter/openai/model-b"),
			billingChain(mode, billingListed, "agy gemini-4-neon-high", "pi openrouter-alt/openai/model-a", "pi openrouter/openai/model-b"),
			"[billing]\nmetered = \"" + mode + "\"\n" + billingListed + "\n" + legacy} {
			l.refusedBefore(t, l.billingStart("lane-z", text, true, "--role", "ops"), words, "lane-z")
		}
	}
	listed := billingListed + strings.ReplaceAll(strings.ReplaceAll(billingListed, "openrouter-alt", "openrouter"), "model-a", "model-b")
	var done laneRun
	for _, text := range []string{billingChain("listed", listed, "agy gemini-4-neon-high", "pi openrouter/openai/model-b"),
		"[billing]\nmetered = \"listed\"\n" + listed + "\n" + legacy + "[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"openai-codex/gpt-6.2-sol\"\n"} {
		if done = l.billingStart("lane-ok", text, true, "--role", "ops"); done.code != 0 {
			t.Fatal(done)
		}
		l.lane([]string{"close", "lane-ok", "--force"})
	}
	if !strings.Contains(done.stderr, "[roles.review.fallback] is deprecated") {
		t.Error(done)
	}
}

func TestDenyStillStopsAWalkThatReachesAListedMeteredEntry(t *testing.T) {
	l := newLifecycle(t)
	listed := billingListed + strings.ReplaceAll(billingListed, "model-a", "model-b")
	text := billingChain("deny", listed, "agy gemini-4-neon-high", "pi openrouter-alt/openai/model-a", "pi openrouter-alt/openai/model-b")
	if ops := l.billingStart("lane-o", text, true, "--role", "ops"); ops.code != 0 {
		t.Fatal(ops)
	}
	if marked := l.lane([]string{"quota", "mark", "review", "--hours", "1"}, l.routing(text, true)); marked.code != 0 {
		t.Fatal(marked)
	}
	done := l.billingStart("lane-z", text, true, "--role", "review", "--author", "other")
	l.refusedBefore(t, done, "metered route pi openrouter-alt/openai/model-a (provider openrouter-alt is no subscription: billed per use) "+
		`is refused: metered = "deny"`, "lane-z")
	if !strings.Contains(done.stderr, "role review: skipped agy / gemini-4-neon-high (quota marker") || strings.Contains(done.stdout, "FALLBACK") {
		t.Error(done)
	}
}

// permutations is every order of items.
func permutations(items []string) [][]string {
	if len(items) <= 1 {
		return [][]string{append([]string{}, items...)}
	}
	var out [][]string
	for index, item := range items {
		rest := append(append([]string{}, items[:index]...), items[index+1:]...)
		for _, tail := range permutations(rest) {
			out = append(out, append([]string{item}, tail...))
		}
	}
	return out
}

// subsets is every subset of items, by size then order (itertools.combinations for n in 0..len).
func subsets(items []string) [][]string {
	var out [][]string
	var pick func(start int, chosen []string, size int)
	pick = func(start int, chosen []string, size int) {
		if len(chosen) == size {
			out = append(out, append([]string{}, chosen...))
			return
		}
		for index := start; index < len(items); index++ {
			pick(index+1, append(chosen, items[index]), size)
		}
	}
	for size := 0; size <= len(items); size++ {
		pick(0, nil, size)
	}
	return out
}

func TestNoMarkerStateReachesAnUnlistedMeteredRoute(t *testing.T) {
	l := newLifecycle(t)
	for _, entry := range l.env() {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	resetCtx()
	loadConfig()
	routes := map[string][2]string{"sub-a": {"agy", "gemini-4-neon-high"}, "sub-b": {"pi", "openai-codex/gpt-6.2-sol"},
		"listed": {"pi", "openrouter-alt/openai/model-a"}, "unlisted": {"pi", "openrouter/openai/model-b"}}
	table := l.base + "/property.toml"
	outcomes := map[string]int{"table": 0, "billing": 0, "taken": 0, "skipped": 0}
	savedMarker, savedOut := activeMarker, stdout
	t.Cleanup(func() { activeMarker, stdout = savedMarker, savedOut })
	stdout = io.Discard
	var orders [][]string
	for _, chosen := range subsets([]string{"sub-a", "sub-b", "listed", "unlisted"})[1:] { // [0]: no entry, no chain
		orders = append(orders, permutations(chosen)...)
	}
	for _, order := range orders {
		var entries []string
		for _, name := range order {
			entries = append(entries, routes[name][0]+" "+routes[name][1])
		}
		os.WriteFile(table, []byte(billingChain("listed", billingListed, entries...)), 0o644)
		for _, marked := range subsets(order) {
			args := &StartArgs{Cwd: l.cwd}
			args.Role, args.Author = "review", []string{"other"}
			plan, err := Plan(&args.RoleArgs, table)
			if err != nil {
				// The table is refused for an unlisted metered fallback, else for a metered entry before a subscription one.
				words := "before the subscription entry"
				if indexOf(order, "unlisted") > 0 {
					words = "needs a [[billing.listed]]"
				} else if !meteredBeforeSubscription(order) {
					t.Fatalf("%v: a legal chain was refused: %v", order, err)
				}
				if !isLane(err) || !strings.Contains(err.Error(), words) {
					t.Fatalf("%v %v: %v", order, marked, err)
				}
				outcomes["table"]++
				continue
			}
			args.RoutePlan = plan
			held := map[[2]string]bool{}
			for _, name := range marked {
				held[routes[name]] = true
			}
			activeMarker = func(kind, model string, at *float64) *jsonvalue.Object {
				if held[[2]string{kind, model}] {
					return jsonvalue.NewObject("key", kind+"/"+model, "until", nil)
				}
				return nil
			}
			check := func(args *StartArgs) (CheckAnswer, error) {
				line, err := CheckBilling(&args.RoleArgs, nil)
				return CheckAnswer{Login: "ok", Cwd: args.Cwd, Billing: line}, err
			}
			if _, err := RoutedCheck(args, check, nil); err != nil {
				words := "every route of its chain is skipped"
				if strings.Contains(err.Error(), "metered") {
					words = "is refused"
				}
				if !isLane(err) || !strings.Contains(err.Error(), words) {
					t.Fatalf("%v %v: %v", order, marked, err)
				}
				if words == "is refused" {
					outcomes["billing"]++
				} else {
					outcomes["skipped"]++
				}
				continue
			}
			if [2]string{args.Kind, args.Model} == routes["unlisted"] {
				t.Fatalf("%v %v: took the unlisted metered route", order, marked)
			}
			outcomes["taken"]++
		}
	}
	for branch, count := range outcomes {
		if count == 0 {
			t.Errorf("branch %s never ran: %v", branch, outcomes)
		}
	}
}

func TestABadBillingTableIsRefused(t *testing.T) {
	l := newLifecycle(t)
	for _, test := range [][2]string{
		{"[billing]\nmetered = \"maybe\"\n", "metered must be one of deny, listed, allow"},
		{"[billing]\nmetered = \"allow\"\ncap = 3\n", "[billing]: unknown key(s) cap"},
		{"[billing]\nmax_effort = \"huge\"\n", "max_effort must be one of"},
		{"[[billing.listed]]\nrole = \"review\"\nprovider = \"openrouter-alt\"\n", "each [[billing.listed]] has exactly role, provider and model"},
		{"[[billing.listed]]\nrole = \"lead\"\nprovider = \"p\"\nmodel = \"m\"\n", "listed role lead is unknown"},
		{"billing = \"allow\"\n", "[billing] must be a table"},
	} {
		l.refusedBefore(t, l.billingStart("lane-z", test[0]+billingRoutes, true, "--role", "ops"), test[1], "lane-z")
	}
}

func TestTheExampleTableShipsThePrudentDefaults(t *testing.T) {
	data := map[string]any{}
	if _, err := toml.DecodeFile(gokit.RepoPath(t, "tools/loomux/routing.example.toml"), &data); err != nil {
		t.Fatal(err)
	}
	billing, _ := data["billing"].(map[string]any)
	if len(billing) != 2 || billing["metered"] != "deny" || billing["max_effort"] != "high" {
		t.Errorf("%v", data["billing"])
	}
}

// meteredBeforeSubscription tells whether a test chain has a metered entry (listed, unlisted) before a subscription one.
func meteredBeforeSubscription(order []string) bool {
	metered := false
	for _, name := range order {
		if name == "listed" || name == "unlisted" {
			metered = true
		} else if metered {
			return true
		}
	}
	return false
}
