package lane

// pi-agy-acp's routes (#648): `pi` on `agy-acp/<agy model id>` is Pi driving the unmodified agy through `agy acp`, on
// agy's own login with useG1Credits false: a subscription route (never metered), whose login check is agy's (`agy
// models`, listing the route's model, with the package installed), whose quota error is agy's own message and whose
// structured quota source is `agy usage --json`, its group's hold shared with the agy and pi-agy-acp routes it lists.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestAnAgyACPRouteIsASubscriptionRoute(t *testing.T) {
	if MeteredRoute("pi", PiRouteOf("agy-acp/gemini-4-neon-high"), PiRoutes{}) {
		t.Error("agy-acp is metered")
	}
	if !MeteredRoute("pi", PiRouteOf("openrouter/google/gemini-4-neon"), PiRoutes{}) {
		t.Error("openrouter is no longer metered")
	}
	args := &RoleArgs{Kind: "pi", Model: "agy-acp/gemini-4-neon-high", HasKind: true, HasModel: true}
	billing := Billing{Metered: "deny", MaxEffort: "high"}
	if line, err := CheckBilling(args, &billing); err != nil || line != "" {
		t.Errorf("metered = deny refuses an agy-acp route: %q %v", line, err)
	}
}

// agyACPPreflight runs the login check of a pi-agy-acp route with the package at installed (none: not installed) and
// `agy models` answering code, out and errOut: its line, listing, error and the command it ran.
func agyACPPreflightOf(t *testing.T, installed bool, code int, out, errOut string) (string, error, []string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "packages", "pi-agy-acp", "index.ts")
	if installed {
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte("export default () => {};\n"), 0o600)
	}
	savedPackage, savedRun := agyACPPackage, preflightRun
	t.Cleanup(func() { agyACPPackage, preflightRun = savedPackage, savedRun })
	agyACPPackage = func() string { return path }
	var ran []string
	preflightRun = func(argv []string, _ time.Duration, _ []string) (int, string, string, error) {
		ran = append([]string{}, argv...)
		return code, out, errOut, nil
	}
	line, err := Preflight("pi", "agy-acp/gemini-4-neon-high", false)
	return line, err, ran
}

func TestAnAgyACPRoutesLoginCheckIsAgysOwn(t *testing.T) {
	listing := "Fetching available models...\ngemini-4-neon-high\tGemini Neon (High)\n"
	line, err, ran := agyACPPreflightOf(t, true, 0, listing, "")
	if err != nil || line != "login ok (pi on agy acp: agy)" || strings.Join(ran, " ") != "agy models" {
		t.Errorf("a listed model: %q %v %v", line, err, ran)
	}
	_, err, ran = agyACPPreflightOf(t, false, 0, listing, "")
	if err == nil || !strings.Contains(errText(err), "the pi-agy-acp package is not installed here") || ran != nil {
		t.Errorf("no package: %v %v", err, ran)
	}
	_, err, _ = agyACPPreflightOf(t, true, 1, "", "You are not logged into Antigravity.")
	var lane *LaneError
	if !errors.As(err, &lane) || lane.Kind != loginFailedErr || !strings.Contains(errText(err), "agy is not logged in") {
		t.Errorf("logged out: %v", err)
	}
	_, err, _ = agyACPPreflightOf(t, true, 0, "gemini-4-carbon-high\tGemini Carbon (High)\n", "")
	if err == nil || errors.As(err, &lane) && lane.Kind == loginFailedErr ||
		!strings.Contains(errText(err), "agy models does not list 'gemini-4-neon-high'") {
		t.Errorf("an unlisted model: %v", err)
	}
	// Any other Pi route keeps Pi's own check.
	savedRun := preflightRun
	t.Cleanup(func() { preflightRun = savedRun })
	var other []string
	preflightRun = func(argv []string, _ time.Duration, _ []string) (int, string, string, error) {
		other = argv
		return 0, `{"status": "ready"}`, "", nil
	}
	if _, err := Preflight("pi", "openai-codex/gpt-6-luna", false); err != nil || other[0] != "pi" {
		t.Errorf("an openai-codex route: %v %v", err, other)
	}
}

func TestAnAgyACPTurnsQuotaErrorIsDetected(t *testing.T) {
	found := Classify("pi", Structured, rexAgyQuota)
	if found == nil || found.Class != Window || found.Label != "Antigravity individual quota (agy acp)" {
		t.Fatalf("%+v", found)
	}
	if found := Classify("pi", Screen, rexAgyQuota); found != nil {
		t.Errorf("a screen line: %+v", found)
	}
}

const agyACPTable = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"agy-acp/gemini-4-neon-high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"agy-acp/claude-opus-5-5-high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n\n" +
	"[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"agy-acp/gemini-4-carbon-high\"\n"

func writeAgyACPTable(t *testing.T) {
	t.Helper()
	os.MkdirAll(filepath.Dir(TablePath()), 0o755)
	os.WriteFile(TablePath(), []byte(agyACPTable), 0o600)
	if _, err := LoadTable(TablePath()); err != nil {
		t.Fatal(err)
	}
}

// A pi-agy-acp lane's quota failure reads `agy usage --json` for its agy model: held until the spent bucket's reset,
// shared with the agy and pi-agy-acp routes its group lists, never another group's or a Pi provider's of its own.
func TestAnAgyACPQuotaFailureReadsAgysUsageAndSharesItsGroup(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	s := newSourceFixture(t)
	writeAgyACPTable(t)
	fiveHours, _ := s.agyUsage(map[string]float64{"gemini-5h": 0}, "")
	text, marker := s.failed("pi", "rex", rexAgyQuota, "agy-acp/gemini-4-neon-high")
	if marker == nil || !near(marker.Value("until"), fiveHours) || structuredState(marker) != "read" ||
		!strings.Contains(text, "QUOTA: pi/agy-acp/gemini-4-neon-high reports Antigravity individual quota (agy acp)") {
		t.Fatalf("%q %v", text, marker)
	}
	for _, key := range [][2]string{{"agy", "gemini-4-neon-high"}, {"pi", "agy-acp/gemini-4-carbon-high"}} {
		shared := ActiveMarker(key[0], key[1], nil)
		if shared == nil || !near(shared.Value("until"), fiveHours) ||
			shared.Value("shared_from") != "pi/agy-acp/gemini-4-neon-high" {
			t.Errorf("%s/%s is not shared: %v", key[0], key[1], shared)
		}
	}
	for _, key := range [][2]string{{"pi", "agy-acp/claude-opus-5-5-high"}, {"pi", "google-ai-ultra/gemini-4-neon"}} {
		if other := ActiveMarker(key[0], key[1], nil); other != nil {
			t.Errorf("%s/%s is marked: %v", key[0], key[1], other)
		}
	}
	if !strings.Contains(text, "the same marker is set on agy/gemini-4-neon-high, pi/agy-acp/gemini-4-carbon-high.") {
		t.Errorf("%q", text)
	}
}

// An agy lane's quota failure is shared with the pi-agy-acp routes of its group too: the same agy and login.
func TestAnAgyQuotaFailureIsSharedWithItsGroupsAgyACPRoutes(t *testing.T) {
	osTest(t, "a fake agy script it wrote runs as the structured source's child")
	s := newSourceFixture(t)
	writeAgyACPTable(t)
	fiveHours, _ := s.agyUsage(map[string]float64{"gemini-5h": 0}, "")
	_, marker := s.agyFailed(agyNeon)
	shared := ActiveMarker("pi", "agy-acp/gemini-4-neon-high", nil)
	if marker == nil || shared == nil || !near(shared.Value("until"), fiveHours) ||
		shared.Value("shared_from") != "agy/gemini-4-neon-high" {
		t.Errorf("%v %v", marker, shared)
	}
	// A pi-agy-acp lane on another machine is read there.
	source := readQuotaSource("x", jsonvalue.NewObject("machine", "far"), "pi", "agy-acp/gemini-4-neon-high", 0)
	if source.Name != "agy usage --json" || source.Missing != "the lane runs on another machine" {
		t.Errorf("%+v", source)
	}
	// Another Pi route is never read from agy: its source is the lane's own Pi failure record (#644).
	if source := readQuotaSource("x", nil, "pi", "google-ai-ultra/gemini-4-neon", 0); source.Name != "Pi's failure record" {
		t.Errorf("a google-ai-ultra route has another source: %+v", source)
	}
}

// installAgyACP is the pi-agy-acp package installed for the test (the login check's own seam).
func installAgyACP(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "packages", "pi-agy-acp", "index.ts")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte("export default () => {};\n"), 0o600)
	saved := agyACPPackage
	t.Cleanup(func() { agyACPPackage = saved })
	agyACPPackage = func() string { return path }
}

// The login check needs the route's model in `agy models`' table whatever its size: a table it cannot read (progress
// only, an unknown format, no model) is an ordinary failure, never a pass and never a logged-out answer.
func TestAnAgyACPLoginCheckNeedsItsModelInAReadableTable(t *testing.T) {
	for name, out := range map[string]string{
		"progress only": "Fetching available models...\n",
		"unparseable":   "Models: gemini-4-neon-high (High)\n",
		"zero models":   "Fetching available models...\nNo models available.\n",
	} {
		line, err, _ := agyACPPreflightOf(t, true, 0, out, "")
		var lane *LaneError
		if err == nil || (errors.As(err, &lane) && lane.Kind == loginFailedErr) ||
			!strings.Contains(errText(err), "agy models listed no model this check can read") {
			t.Errorf("%s: %q %v", name, line, err)
		}
	}
}

// agy's orchestrator models are refused on pi-agy-acp routes too (principle 4): the table, explicit starts on both
// backends, a start before forwarding and a forwarded one on Herdr and Rex.
func TestAnAgyACPOrchestratorRouteRefusesTheTable(t *testing.T) {
	r := newRoutingTables(t)
	for _, model := range orchestrators {
		_, err := LoadTable(r.table("[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"agy-acp/" + model + "\"\n"))
		if err == nil || !strings.Contains(errText(err), "[roles.ops]: agy model agy-acp/"+model+orchestratorWords) {
			t.Errorf("%s: %v", model, err)
		}
	}
	if _, err := LoadTable(r.table("[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"openrouter/acme/orchestrator-x\"\n" +
		"[billing]\nmetered = \"allow\"\n")); err != nil {
		t.Errorf("another Pi provider's model is no agy model: %v", err)
	}
}

func TestAnExplicitAgyACPOrchestratorStartIsRefused(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		for _, model := range orchestrators {
			code, out, errs := e.start(checks, "lane-z", "--kind", "pi", "--model", "agy-acp/"+model)
			e.refusedBefore(t, checks, code, out, errs, "lane start lane-z: agy model agy-acp/"+model+orchestratorWords, "lane-z")
		}
	})
}

func TestAnAgyACPOrchestratorStartIsRefusedBeforeForwardingAndThere(t *testing.T) {
	f := newForward(t)
	model := "agy-acp/" + orchestrators[0]
	refused := f.lane([]string{"start", "fix-x", "--kind", "pi", "--model", model, "--cwd", f.worktree, "--machine", "box2"},
		f.peerConfig())
	if refused.code == 0 || !strings.Contains(refused.stderr, "lane start fix-x: agy model "+model+orchestratorWords) ||
		len(f.sshArgvs()) != 0 {
		t.Error(refused, f.sshArgvs())
	}
	f.nothingStarted(f.forwardedThere([]string{"start", "fix-y", "--kind", "pi", "--model", model, "--cwd", f.worktree},
		map[string]any{"role": "review", "role_class": "review", "routed": true, "explicit": []any{}}, nil),
		"the forwarded start of fix-y: agy model "+model+orchestratorWords)
}

func TestAForwardedAgyACPOrchestratorStartIsRefusedThereOnRex(t *testing.T) {
	f := newRexFixture(t)
	f.constants["mux_lane.forwarding.MACHINE_LABEL"] = "box2"
	model := "agy-acp/" + orchestrators[1]
	envelope, _ := json.Marshal(map[string]any{"interface": 2, "nonce": strings.Repeat("ab", 16), "backend": "rex",
		"argv":   []string{"start", "fix-x", "--kind", "pi", "--model", model, "--cwd", f.cwd},
		"caller": map[string]any{"machine": "mac", "pane": "block:09-mac", "target": "box2"}, "files": []any{},
		"cursors": map[string]any{}, "expect": map[string]any{}, "held": false,
		"start": map[string]any{"role": "review", "role_class": "review", "routed": true, "explicit": []any{}}})
	out := runInput(t, f.laneBin, []string{"forwarded", "--interface", strconv.Itoa(ForwardInterface())},
		withoutKeys(f.env(), "REX_BLOCK"), string(envelope)+"\n")
	if out.code == 0 || !strings.Contains(out.stderr, "the forwarded start of fix-x: agy model "+model+orchestratorWords) ||
		len(newWindowCalls(f)) != 0 || exists(f.lanes+"/fix-x/.meta/lane.json") {
		t.Error(out)
	}
}

// Pi shows the model ID (`(agy-acp) <id>`), never agy's display name: the start's model line finds it.
func TestAnAgyACPStartPrintsPisModelLine(t *testing.T) {
	installAgyACP(t)
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		out, _ := e.startShowing(t, "acp-line", " (agy-acp) gemini-4-neon-high • 0.0%/1M\n", "", 0,
			"--kind", "pi", "--model", "agy-acp/gemini-4-neon-high")
		if !strings.Contains(out, "; model: (agy-acp) gemini-4-neon-high • 0.0%/1M\n") {
			t.Error(out)
		}
	})
}
