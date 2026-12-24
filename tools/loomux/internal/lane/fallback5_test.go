package lane

// tools/mux/tests/lane/test_lane_fallback.py, part 5 (QuotaWaitRexTests): a Pi lane on Rex that fails on its
// provider's quota: the wait or watch sets the marker here and names the recovery; any other failure sets none.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const quotaKey = "pi/google-ai-ultra/gemini-4-neon"

func newQuotaWaitRex(t *testing.T) *rexFixture {
	f := newRexFixture(t)
	f.writeRouting(reviewChain2)
	return f
}

// writeRouting makes text this fixture's routing table.
func (f *rexFixture) writeRouting(text string) {
	os.MkdirAll(f.home+"/.config/loomux", 0o755)
	os.WriteFile(f.home+"/.config/loomux/routing.toml", []byte(text), 0o644)
}

// quotaLane is a Pi lane on Rex on review's primary route, as `start --role review` records it.
func (f *rexFixture) quotaLane(name string) map[string]any {
	f.t.Helper()
	done := f.lane([]string{"start", name, "--kind", "pi", "--model", "google-ai-ultra/gemini-4-neon", "--cwd", f.cwd, "--share-cwd"}, "FAKE_AGENT_MODE=idle")
	if done.code != 0 {
		f.t.Fatalf("%s%s", done, f.startEvidence(name))
	}
	record := f.record(name)
	record["role"], record["brief"], record["brief_result"] = "review", f.tmp+"/brief.md", f.tmp+"/result.md"
	f.writeJSON(filepath.Join(f.lanes, name, ".meta/lane.json"), record)
	return record
}

func (f *rexFixture) quotaMarkers() []map[string]any {
	found, _ := filepath.Glob(f.lanes + "/.quota/*.json")
	var markers []map[string]any
	for _, path := range found {
		marker := map[string]any{}
		json.Unmarshal([]byte(fileText(path)), &marker)
		markers = append(markers, marker)
	}
	return markers
}

func TestAWaitOnAQuotaErrorSetsTheMarkerAndTheNextRoleStartSkipsIt(t *testing.T) {
	f := newQuotaWaitRex(t)
	record := f.quotaLane("rev-p")
	if record["backend"] != "rex" || record["model"] != "google-ai-ultra/gemini-4-neon" {
		t.Fatal(record)
	}
	f.nameResult("rev-p", f.tmp+"/result.md")
	done := f.lane([]string{"send", "rev-p", "error:" + allowance, "--timeout-min", "1"})
	if !strings.Contains(done.stdout, "settled on a harness error") || !strings.Contains(done.stdout, "QUOTA: "+quotaKey+" reports Google AI Ultra allowance; marker set until") ||
		!strings.Contains(done.stdout, "(lane quota clear "+quotaKey+" lifts it)") ||
		!strings.Contains(done.stdout, "Recovery, never automatic: lane reroute rev-p (it closes rev-p, runs lane start rev-p --role review --cwd "+record["cwd"].(string)+
			" walking the chain from route 2 on, and resends its existing brief ("+f.tmp+"/brief.md, result "+f.tmp+"/result.md)).") {
		t.Fatal(done)
	}
	markers := f.quotaMarkers()
	if len(markers) != 1 || markers[0]["key"] != quotaKey || markers[0]["source"] != "wait" || markers[0]["lane"] != "rev-p" ||
		markers[0]["until"] != nil { // its "Resets in 5h 18m" is no listed template: until cleared (#510 round 3)
		t.Fatal(markers)
	}
	failure := f.assignment("rev-p")["failure"].(map[string]any)
	var outcomes []string
	for _, row := range usageRowsOf(f.lanes, "rev-p") {
		if row.Value("ev") == "deliver" {
			outcomes = append(outcomes, jsonvalue.Str(row.Value("outcome")))
		}
	}
	if failure["quota"].(map[string]any)["key"] != quotaKey || strings.Join(outcomes, ",") != "failed" {
		t.Fatal(failure, outcomes)
	}
	next := f.lane([]string{"start", "rev-q", "--role", "review", "--author", "other", "--cwd", f.cwd, "--share-cwd"}, "FAKE_AGENT_MODE=idle")
	if next.code != 0 || !strings.Contains(next.stdout, "FALLBACK: role review: pi / google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / gemini-4-neon-high: skipped "+
		"pi / google-ai-ultra/gemini-4-neon / high (quota marker "+quotaKey+" until") {
		t.Fatal(next, f.startEvidence("rev-q"))
	}
	started := f.record("rev-q")
	skipped := started["route"].(map[string]any)["skipped"].([]any)
	if started["kind"] != "agy" || started["model"] != "gemini-4-neon-high" || skipped[0].(map[string]any)["route"].(map[string]any)["kind"] != "pi" {
		t.Fatal(started)
	}
	if cleared := f.lane([]string{"quota", "clear", quotaKey}); cleared.code != 0 || len(f.quotaMarkers()) != 0 {
		t.Error(cleared)
	}
}

func TestStatusOnAQuotaFailedLaneWritesNoMarker(t *testing.T) {
	f := newQuotaWaitRex(t)
	f.quotaLane("rev-s")
	if sent := f.lane([]string{"send", "rev-s", "error:" + allowance, "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	var shown laneRun
	if !waitUntil(20*time.Second, func() bool {
		shown = f.lane([]string{"status", "--all"})
		return strings.Contains(shown.stdout, "idle (failed)")
	}) {
		t.Fatal(shown)
	}
	if f.lane([]string{"status", "--all", "--json"}).code != 0 || len(f.quotaMarkers()) != 0 || exists(f.lanes+"/.quota") {
		t.Error("status wrote a marker")
	}
}

func TestAQuotaErrorLineOnTheScreenSetsNoMarker(t *testing.T) {
	f := newQuotaWaitRex(t)
	f.quotaLane("rev-t")
	f.nameResult("rev-t", f.tmp+"/result.md")
	done := f.lane([]string{"send", "rev-t", "say:API Error: 429 quota exceeded", "--timeout-min", "1"})
	if !strings.Contains(done.stdout, "settled on a harness error") || !strings.Contains(done.stdout, "API Error: 429 quota exceeded") ||
		strings.Contains(done.stdout, "QUOTA") || len(f.quotaMarkers()) != 0 {
		t.Error(done)
	}
}

func TestAPiLaneOnRexWithoutAModelSetsNoDeadMarker(t *testing.T) {
	f := newQuotaWaitRex(t)
	if done := f.lane([]string{"start", "rev-m", "--kind", "pi", "--model", "google-ai-ultra/gemini-4-neon", "--cwd", f.cwd}, "FAKE_AGENT_MODE=idle"); done.code != 0 {
		t.Fatal(done, f.startEvidence("rev-m"))
	}
	record := f.record("rev-m")
	delete(record, "model")
	f.writeJSON(f.lanes+"/rev-m/.meta/lane.json", record)
	f.nameResult("rev-m", f.tmp+"/result.md")
	done := f.lane([]string{"send", "rev-m", "error:" + allowance, "--timeout-min", "1"})
	quota := f.assignment("rev-m")["failure"].(map[string]any)["quota"].(map[string]any)
	if !strings.Contains(done.stdout, "QUOTA: pi reports Google AI Ultra allowance; no marker set") || strings.Contains(done.stdout, "quota clear pi ") ||
		len(f.quotaMarkers()) != 0 || len(quota) != 2 || quota["key"] != nil || quota["error"] != "no model recorded" {
		t.Error(done, quota)
	}
}

func TestAWatchOnAQuotaErrorSetsTheMarkerAndAnotherErrorNone(t *testing.T) {
	f := newQuotaWaitRex(t)
	f.quotaLane("rev-w")
	if sent := f.lane([]string{"send", "rev-w", "error:insufficient balance", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	plain := f.lane([]string{"watch", "rev-w", "--timeout-min", "1", "--foreground"})
	if !strings.Contains(plain.stdout, "settled on a harness error") || strings.Contains(plain.stdout, "QUOTA") || len(f.quotaMarkers()) != 0 {
		t.Fatal(plain)
	}
	if sent := f.lane([]string{"send", "rev-w", "error:" + unexplained, "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	done := f.lane([]string{"watch", "rev-w", "--timeout-min", "1", "--foreground"})
	markers := f.quotaMarkers()
	if !strings.Contains(done.stdout, "QUOTA: "+quotaKey+" reports Google AI Ultra allowance") || len(markers) != 1 || markers[0]["source"] != "watch" ||
		markers[0]["until"] != nil { // its "(resets in 12d 4h)" is no listed template: until cleared (#510 round 3)
		t.Error(done, markers)
	}
}

func TestExplicitFlagCoordinatorQuotaFailureRecoveryOmitsFallback(t *testing.T) {
	f := newQuotaWaitRex(t)
	empty := f.tmp + "/empty-config"
	os.MkdirAll(empty, 0o755)
	started := f.lane([]string{"start", "sub-exp", "--role", "coordinator", "--kind", "pi", "--model", "google-ai-ultra/gemini-4-neon", "--effort", "high",
		"--cwd", f.cwd}, "FAKE_AGENT_MODE=idle", "XDG_CONFIG_HOME="+empty)
	if started.code != 0 {
		t.Fatal(started, f.startEvidence("sub-exp"))
	}
	f.nameResult("sub-exp", f.tmp+"/sub-result.md")
	done := f.lane([]string{"send", "sub-exp", "error:" + allowance, "--timeout-min", "1"}, "XDG_CONFIG_HOME="+empty)
	markers := f.quotaMarkers()
	if !strings.Contains(done.stdout, "QUOTA: "+quotaKey+" reports Google AI Ultra allowance; marker set until") || strings.Contains(done.stdout, "lane start sub-exp") ||
		!regexp.MustCompile(`(?i)\bclose\b`).MatchString(done.stdout) || !regexp.MustCompile(`(?i)(another route|--kind|explicit|reset)`).MatchString(done.stdout) ||
		!regexp.MustCompile(`(?i)never.*automatic`).MatchString(done.stdout) || len(markers) != 1 || markers[0]["key"] != quotaKey || markers[0]["lane"] != "sub-exp" {
		t.Error(done, markers)
	}
}
