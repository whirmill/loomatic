package lane

// The fail-closed guards of #415: agy's orchestrator models (table, explicit start, forwarded start), a metered chain
// entry before a subscription one, and Claude's safeguard refusals as a failure that is no quota event.

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// orchestratorWords are what every orchestrator refusal says after the model.
const orchestratorWords = " is refused: an orchestrator model switches models inside a session, and nothing switches " +
	"model by itself (docs/principles.md, principle 4)"

var orchestrators = []string{"gemini-pro-orchestrator", "GEMINI-PRO-ORCHESTRATOR-NEON"}

func TestAnAgyOrchestratorModelRefusesTheTable(t *testing.T) {
	r := newRoutingTables(t)
	for _, model := range orchestrators {
		for where, text := range map[string]string{
			"[roles.ops]": "[roles.ops]\nkind = \"agy\"\nmodel = \"" + model + "\"\n",
			"[roles.review.routes] entry 2": chainOf("codex gpt-6.1-sol", "agy "+model) +
				"[roles.ops]\nkind = \"codex\"\n",
			"[roles.review.fallback]": "[roles.review]\nkind = \"codex\"\n[roles.review.fallback]\nkind = \"agy\"\nmodel = \"" + model + "\"\n",
		} {
			_, err := LoadTable(r.table(text))
			if err == nil || !strings.Contains(errText(err), where+": agy model "+model+orchestratorWords) {
				t.Errorf("%s %s: %v", where, model, err)
			}
		}
	}
	for _, route := range []string{"agy gemini-4-neon-high", "codex gpt-my-orchestrator"} { // the rule is agy's alone
		if _, err := LoadTable(r.table(chainOf(route))); err != nil {
			t.Errorf("%s: %v", route, err)
		}
	}
}

// orchestratorStarts are the explicit starts of model: without a role, over a table route and as an unrouted role.
func orchestratorStarts(model string) [][]string {
	return [][]string{{"--kind", "agy", "--model", model}, {"--role", "ops", "--model", model},
		{"--role", "coordinator", "--kind", "agy", "--model", model, "--effort", "high"}}
}

const agyOps = "[roles.ops]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n"

func TestAnExplicitAgyOrchestratorStartIsRefusedOnHerdr(t *testing.T) {
	l := newLifecycle(t)
	for _, model := range orchestrators {
		for _, flags := range orchestratorStarts(model) {
			done := l.billingStart("lane-z", agyOps, true, flags...)
			l.refusedBefore(t, done, "lane start lane-z: agy model "+model+orchestratorWords, "lane-z")
			if strings.Contains(fileText(l.calls), "agy models") {
				t.Errorf("%v: a login check ran", flags)
			}
		}
	}
	if done := l.billingStart("lane-ok", agyOps, true, "--kind", "agy", "--model", "gemini-4-neon-high"); done.code != 0 {
		t.Error(done)
	}
}

func TestAnExplicitAgyOrchestratorStartIsRefusedOnRex(t *testing.T) {
	f := newQuotaWaitRex(t)
	f.writeRouting(agyOps)
	for _, model := range orchestrators {
		for _, flags := range orchestratorStarts(model) {
			done := f.lane(append([]string{"start", "lane-z", "--cwd", f.cwd}, flags...), "FAKE_AGENT_MODE=idle")
			if done.code == 0 || !strings.Contains(done.stderr, "lane start lane-z: agy model "+model+orchestratorWords) ||
				len(newWindowCalls(f)) != 0 || exists(f.lanes+"/lane-z/.meta/lane.json") {
				t.Errorf("%v: %s", flags, done)
			}
		}
	}
}

func TestAnAgyOrchestratorStartIsRefusedHereBeforeForwarding(t *testing.T) {
	f := newForward(t)
	refused := f.lane([]string{"start", "fix-x", "--kind", "agy", "--model", orchestrators[0], "--cwd", f.worktree, "--machine", "box2"},
		f.peerConfig())
	if refused.code == 0 || !strings.Contains(refused.stderr, "lane start fix-x: agy model "+orchestrators[0]+orchestratorWords) ||
		len(f.sshArgvs()) != 0 || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Error(refused, f.sshArgvs())
	}
}

// A start forwarded by a machine without the guard is refused where the lane would run.
func TestAForwardedAgyOrchestratorStartIsRefusedThereOnHerdr(t *testing.T) {
	f := newForward(t)
	for _, model := range orchestrators {
		f.nothingStarted(f.forwardedThere([]string{"start", "fix-x", "--kind", "agy", "--model", model, "--cwd", f.worktree},
			map[string]any{"role": "review", "routed": true, "explicit": []any{}}, nil),
			"the forwarded start of fix-x: agy model "+model+orchestratorWords)
	}
}

func TestAForwardedAgyOrchestratorStartIsRefusedThereOnRex(t *testing.T) {
	f := newRexFixture(t)
	f.constants["mux_lane.forwarding.MACHINE_LABEL"] = "box2"
	for _, model := range orchestrators {
		envelope, _ := json.Marshal(map[string]any{"interface": 2, "nonce": strings.Repeat("ab", 16), "backend": "rex",
			"argv":   []string{"start", "fix-x", "--kind", "agy", "--model", model, "--cwd", f.cwd},
			"caller": map[string]any{"machine": "mac", "pane": "block:09-mac", "target": "box2"}, "files": []any{},
			"cursors": map[string]any{}, "expect": map[string]any{}, "held": false,
			"start": map[string]any{"role": "review", "routed": true, "explicit": []any{}}})
		out := runInput(t, f.laneBin, []string{"forwarded", "--interface", strconv.Itoa(ForwardInterface())}, withoutKeys(f.env(), "REX_BLOCK"), string(envelope)+"\n")
		if out.code == 0 || !strings.Contains(out.stderr, "the forwarded start of fix-x: agy model "+model+orchestratorWords) ||
			len(newWindowCalls(f)) != 0 || exists(f.lanes+"/fix-x/.meta/lane.json") {
			t.Error(model, out)
		}
	}
}

func TestAMeteredEntryBeforeASubscriptionOneRefusesTheTable(t *testing.T) {
	r := newRoutingTables(t)
	const meteredA, meteredB = "pi openrouter-alt/openai/model-a", "pi openrouter-alt/openai/model-b"
	listed := billingListed + strings.ReplaceAll(billingListed, "model-a", "model-b")
	for _, test := range []struct {
		entries []string
		words   string
	}{
		{[]string{meteredA, "agy gemini-4-neon-high"}, "metered entry 1 (pi / openrouter-alt/openai/model-a) before the " +
			"subscription entry 2 (agy / gemini-4-neon-high)"},
		{[]string{"codex gpt-6.1-sol", meteredA, meteredB, "pi openai-codex/gpt-6.1-sol"}, "metered entry 2 (pi / " +
			"openrouter-alt/openai/model-a) before the subscription entry 4 (pi / openai-codex/gpt-6.1-sol)"},
	} {
		for _, mode := range MeteredModes {
			_, err := LoadTable(r.table(billingChain(mode, listed, test.entries...)))
			if err == nil || !strings.Contains(errText(err), "role review's chain has the "+test.words) {
				t.Errorf("%s %v: %v", mode, test.entries, err)
			}
		}
	}
	legacy := "[billing]\nmetered = \"listed\"\n" + billingListed + "\n[roles.review]\nkind = \"pi\"\nmodel = \"openrouter-alt/openai/model-a\"\n\n" +
		"[roles.review.fallback]\nkind = \"codex\"\n"
	if _, err := LoadTable(r.table(legacy)); err == nil || !strings.Contains(errText(err), "before the subscription entry 2 (codex)") {
		t.Errorf("the former fallback: %v", err)
	}
	for _, entries := range [][]string{{"agy gemini-4-neon-high", meteredA}, {"agy gemini-4-neon-high"},
		{"agy gemini-4-neon-high", meteredA, meteredB}, {meteredA}, {meteredA, meteredB}} {
		chains, err := LoadTable(r.table(billingChain("listed", listed, entries...)))
		if err != nil || len(chains.Get("review")) != len(entries) {
			t.Errorf("%v: %v", entries, err)
		}
	}
}

// safeguardBanners are the claude 2.1.354 binary's safeguard refusals, bare and as Claude shows an error.
var safeguardBanners = []string{"Claude's safeguards flagged this message and stopped the reply", "Safeguards flagged this message",
	"This model's safeguards flagged this message. This sometimes happens with safe, normal conversations.",
	"⎿ Claude's safeguards flagged this message and stopped the reply"}

func TestAClaudeSafeguardRefusalIsAFailureAtOnceAndNoQuotaEvent(t *testing.T) {
	engineSetup(t)
	q := newQuotaFixture(t)
	for _, banner := range safeguardBanners {
		screen := func() []string { return []string{"> review the patch", banner} }
		verdict := Judge(look("idle", "", func(o *Observation) { o.HasFile, o.Screen = true, screen }))
		if verdict.Kind != OutcomeFailed || !verdict.Ends || verdict.Detail != banner {
			t.Errorf("%q: %v", banner, verdict)
			continue
		}
		if text, fields := q.screenFailure("rev-c", screen()); text != "" || fields.Len() != 0 {
			t.Errorf("%q: %q %v", banner, text, fields)
		}
		for _, detector := range Detectors {
			if detector.Pattern.MatchString(banner) {
				t.Errorf("%q: the %s detector %q matches", banner, detector.Kind, detector.Label)
			}
		}
	}
	if len(Markers()) != 0 {
		t.Error(Markers())
	}
	for _, line := range []string{"● The safeguards flagged this message earlier", "The model's safeguards flagged this message",
		"● Safeguards flagged this message is the banner"} {
		if ErrorLine.MatchString(line) {
			t.Errorf("matched: %q", line)
		}
	}
}

func TestAWaitOnASafeguardRefusalFailsWithoutAMarkerOnRex(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-g", "claude", "idle")
	f.nameResult("lane-g", f.tmp+"/result.md")
	done := f.lane([]string{"send", "lane-g", "say:⎿ " + safeguardBanners[0], "--timeout-min", "0.3"})
	if !strings.Contains(done.stdout, "settled on a harness error") || !strings.Contains(done.stdout, safeguardBanners[0]) ||
		strings.Contains(done.stdout, "QUOTA") || strings.Contains(done.stdout, "reroute") || len(f.quotaMarkers()) != 0 {
		t.Error(done)
	}
}

func TestAWaitOnASafeguardRefusalFailsWithoutAMarkerOnHerdr(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-g", l.cwdArgs("claude"), "FAKE_STATUS=working")
	waited := l.lane([]string{"wait", "lane-g", "--timeout-min", "2"}, "FAKE_SETTLES_TO=unknown", "FAKE_SCREEN=banner",
		"FAKE_BANNER=⎿ "+safeguardBanners[0])
	found, _ := filepath.Glob(l.lanes() + "/.quota/*.json")
	if !strings.Contains(waited.stdout, "settled on a harness error") || !strings.Contains(waited.stdout, safeguardBanners[0]) ||
		strings.Contains(waited.stdout, "QUOTA") || strings.Contains(waited.stdout, "reroute") || len(found) != 0 {
		t.Error(waited, found)
	}
}
