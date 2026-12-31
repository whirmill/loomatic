package lane

// #645, the seat's plan on its own: Primary(), which orchestratorRefusal (startMain) and the FALLBACK line read, and the
// seat's text of a record.

import (
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestTheSeatsPrimaryIsItsFirstCandidateNotTheChainsFirstRoute(t *testing.T) {
	r := newRoutingTables(t)
	path := r.table(panelChain)
	for _, test := range []struct {
		vendor, primary, mode string
		order                 []int
	}{{"anthropic", "claude-opus-5-5", "auto", []int{0, 3, 4}}, {"google", "google-ai-ultra/gemini-4-neon", "auto", []int{1}},
		{"openai", "openai-codex/gpt-6.2-sol", "auto", []int{2}}} {
		args := &RoleArgs{Role: "review", Author: []string{"anthropic"}, PanelVendor: test.vendor, HasPanelVendor: true}
		plan, err := Plan(args, path)
		if err != nil || plan.Primary().Model != test.primary || plan.Mode != test.mode ||
			!equalInts(plan.WalkOrder(), test.order) || len(plan.Skip) != 0 || len(plan.Deferred) != 0 {
			t.Errorf("%s: %+v %v", test.vendor, plan, err)
		}
	}
	// The table refuses an orchestrator route at load; startMain's own check reads the seat's primary, not route 1.
	agy, claude := Route{Kind: "agy", Model: "orchestrator-x"}, Route{Kind: "claude", Model: "claude-opus-5-5"}
	for _, test := range []struct {
		first   int
		refused bool
	}{{0, true}, {1, false}} {
		plan := &RoutePlan{Routes: []Route{agy, claude}, Panel: &PanelSeat{Vendor: "anthropic", Candidates: []int{test.first}}}
		if err := orchestratorRefusal("x", plan.Primary().Kind, plan.Primary().Model); (err != nil) != test.refused {
			t.Errorf("primary %d: %v", test.first, err)
		}
	}
}

func TestASeatsTextNamesTheFullChainsIndexAndItsPin(t *testing.T) {
	seat := jsonvalue.NewObject("vendor", "google", "same_vendor", false)
	route := jsonvalue.NewObject("index", 4, "of", 6, "skipped", []any{}, "panel_primary", 2)
	if text := RecordedRouteText("review", route, seat); text != "panel seat google: route 4/6" {
		t.Error(text)
	}
	if text := RecordedRouteText("review", route.Set("by", "--route 4"), seat); text != "panel seat google: route 4/6 (--route 4)" {
		t.Error(text)
	}
	// A field a record lacks reads "?".
	bare := jsonvalue.NewObject("skipped", []any{jsonvalue.NewObject("reason", "marked")})
	if text := RecordedRouteText("review", bare, jsonvalue.NewObject()); text != "panel seat ?: route ?/?, FALLBACK within ? from "+
		"route ?: skipped ? (marked)" {
		t.Error(text)
	}
	if text := RecordedRouteText("review", route, nil); !strings.HasPrefix(text, "FALLBACK of role review: route 4/6, ") {
		t.Error(text)
	}
}
