package lane

// pi-agy-acp's routes (#648): `pi` on `agy-acp/<agy model id>` is Pi driving the unmodified agy through `agy acp`, on
// agy's own login with useG1Credits false: a subscription route (never metered), whose login check is agy's (`agy
// models`, listing the route's model, with the package installed), whose quota error is agy's own message and whose
// structured quota source is `agy usage --json`, its group's hold shared with the agy and pi-agy-acp routes it lists.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestAnAgyACPRouteIsASubscriptionRoute(t *testing.T) {
	if MeteredRoute("pi", PiRouteOf("agy-acp/gemini-4-neon-high")) {
		t.Error("agy-acp is metered")
	}
	if !MeteredRoute("pi", PiRouteOf("openrouter/google/gemini-4-neon")) {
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

const agyACPTable = "[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"agy-acp/gemini-4-neon-high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"agy\"\nmodel = \"gemini-4-neon-high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"agy-acp/claude-opus-5-5-high\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\neffort = \"high\"\n\n" +
	"[roles.ops]\nkind = \"pi\"\nmodel = \"agy-acp/gemini-4-carbon-high\"\n"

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
	if source := readQuotaSource("x", nil, "pi", "google-ai-ultra/gemini-4-neon", 0); source.Name != "" {
		t.Errorf("a google-ai-ultra route has a source: %+v", source)
	}
}
