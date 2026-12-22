package lane

// Placement (#407, PR 3's review): Linux memory read from a probe, one holder per branch, duplicate names refused
// first, a start that created nothing tries the next machine, a saved machine labeled local, --force on the first
// choice only, and the PLACEMENT line kept on one line.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// placeRows are the usage log's PLACEMENT rows of lane.
func (p *placed) placeRows(lane string) int {
	rows := 0
	for _, line := range strings.Split(fileText(p.state+"/lane/events.jsonl"), "\n") {
		if strings.Contains(line, `"ev":"place"`) && strings.Contains(line, `"target":"`+lane+`"`) {
			rows++
		}
	}
	return rows
}

// capHere makes this machine's lane cap FAKE_HERE_BUDGET (10 without it, and always on box2).
func (p *placed) capHere() {
	writeScript(p.t, p.base+"/heavy-capped", "#!/bin/sh\nbudget=10\n"+
		"if [ -z \"$FAKE_ON_PEER\" ] && [ -n \"$FAKE_HERE_BUDGET\" ]; then budget=$FAKE_HERE_BUDGET; fi\n"+
		"echo \"{\\\"max\\\": 4, \\\"slots\\\": [], \\\"cores\\\": 16, \\\"lane_budget\\\": $budget, \\\"load\\\": [0.5, 0.5, 0.5]}\"\n")
	p.constants["mux_lane.api.HEAVY_BIN"] = p.base + "/heavy-capped"
}

// linuxHealth is a Linux health file: amd64, the 1-minute load on 10 cores, MemAvailable / MemTotal in percent as
// /proc/meminfo gives it (pct: its JSON number as written).
func linuxHealth(pct string) string {
	return `{"os": "linux", "arch": "amd64", "cores": 10, "load1": 1, "mem_available_pct": ` + pct + `}`
}

func TestARemoteLinuxMachineShortOfMemoryIsSkippedByTheBrake(t *testing.T) {
	p := newPlaced(t, placementTable)
	if first := p.start("lm-a", "feat/lm-a"); first.code != 0 {
		t.Fatal(first)
	}
	for _, item := range []struct{ lane, pct, why string }{
		{"lm-b", "9.6", "box2 (memory available 10% < 15%)"},  // a fraction
		{"lm-c", "12.0", "box2 (memory available 12% < 15%)"}, // a whole number as Linux's probe writes it
	} {
		p.health(true, linuxHealth(item.pct))
		done := p.start(item.lane, "feat/"+item.lane)
		if machine, line := placedOn(done); done.code != 0 || machine != "mac" || !strings.Contains(line, "skipped "+item.why) {
			t.Fatal("box2 short of memory is skipped: the next lane stays here", item, done)
		}
	}
	p.health(true, linuxHealth("40.5"))
	if healthy := p.start("lm-d", "feat/lm-d"); healthy.code != 0 {
		t.Fatal(healthy)
	} else if machine, _ := placedOn(healthy); machine != "box2" {
		t.Fatal("box2 with memory to spare takes its turn", healthy)
	}
}

func TestABranchHeldOnAnotherMachineNeverStartsHereWhenThatOneCreatedNothing(t *testing.T) {
	p := newPlaced(t, placementTable)
	pointer := p.lanes + "/hold-a/.meta/forward.json"
	os.MkdirAll(filepath.Dir(pointer), 0o755)
	writeJSONFile(t, pointer, map[string]any{"machine": "box2", "pane_id": "w5:p1", "branch": "feat/held", "cwd": p.there,
		"origin": "github.com/example-user/example-repo"})
	for _, extra := range [][]string{{"FAKE_PEER_LOGGED_OUT=1"}} {
		refused := p.lane([]string{"start", "hold-b", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/held"},
			p.sealed(extra...)...)
		if machine, line := placedOn(refused); refused.code == 0 || machine != "box2" ||
			!strings.Contains(line, "holds branch feat/held: lane hold-a") ||
			!strings.Contains(refused.stderr, "hold-b: --wt-branch feat/held is held on box2 (holds branch feat/held: lane "+
				"hold-a), which created nothing") || !strings.Contains(refused.stderr, "one holder per branch") ||
			exists(p.lanes+"/hold-b/.meta/lane.json") || exists(p.base+"/wt-feat-held") ||
			strings.Contains(fileText(p.calls), "switch --create feat/held") {
			t.Fatal("a second holder of the branch is never made here", extra, refused)
		}
	}
}

func TestATakenNameIsRefusedBeforeAnyProbeOrPlacementRecord(t *testing.T) {
	p := newPlaced(t, placementTable)
	if first := p.start("du-a", "feat/du-a"); first.code != 0 {
		t.Fatal(first)
	}
	p.health(false, healthJSON("arm64", 1, 2)) // this machine in distress: box2 would be asked first
	pending := p.lanes + "/du-p/.meta/forward-pending.json"
	os.MkdirAll(filepath.Dir(pending), 0o755)
	writeJSONFile(t, pending, map[string]any{"machine": "box2", "nonce": "n1", "branch": "feat/other", "cwd": p.there,
		"origin": "github.com/example-user/example-repo", "pending": nowSeconds()})
	for _, lane := range []string{"du-a", "du-p"} {
		before, rows := p.sshCalls(), p.placeRows(lane)
		again := p.start(lane, "feat/"+lane+"-again")
		if machine, _ := placedOn(again); again.code != 1 || machine != "" || p.sshCalls() != before ||
			p.placeRows(lane) != rows || !strings.Contains(again.stderr, lane) {
			t.Fatal("a taken name makes no SSH call and no PLACEMENT record", lane, again, fileText(p.calls))
		}
	}
	// a stays-here start (--local) of a taken name records no PLACEMENT either
	if local := p.start("du-a", "feat/du-a-local", "--local"); local.code != 1 || strings.Contains(local.stdout, "PLACEMENT:") ||
		p.placeRows("du-a") != 1 {
		t.Fatal(local)
	}
}

func TestConcurrentStartsOfOneNameAdmitOneAndRefuseTheOther(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // both ask box2 first: the window two starts of one name share
	answers := parallel([]string{"feat/twin-a", "feat/twin-b"}, func(branch string) laneRun { return p.start("twin", branch) })
	started, refused := 0, 0
	for _, run := range answers {
		switch {
		case run.code == 0:
			started++
		case strings.Contains(run.stderr, "pick another name") || strings.Contains(run.stderr, "twin"):
			refused++
		}
	}
	if started != 1 || refused != 1 || p.placeRows("twin") != 1 {
		t.Fatal("of two starts of one name, one starts and the other is refused, never both", answers,
			fileText(p.state+"/lane/events.jsonl"))
	}
}

func TestAPlacedStartThatCreatedNothingTriesTheNextMachineBeforeThisOne(t *testing.T) {
	p := newPlaced(t, placementTable+"[placement.machines.box3]\nweight = 1\n")
	// --arch amd64 skips this arm64 machine; box2 is logged out (created nothing), box3 (box2's peer) is not
	done := p.lane([]string{"start", "nx-a", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/nx-a", "--arch", "amd64"},
		p.sealed("FAKE_PEER_LOGGED_OUT=1", "FAKE_BOX3=1")...)
	lines := placementLine.FindAllStringSubmatch(done.stdout, -1)
	if done.code != 0 || len(lines) != 2 || lines[0][2] != "box2" || lines[1][2] != "box3" ||
		!strings.Contains(lines[1][0], "box2 (created nothing: box2:") || exists(p.lanes+"/nx-a/.meta/lane.json") {
		t.Fatal("box3 takes it after box2 created nothing, never this machine of another architecture", done)
	}
	if pointer := p.pointer("nx-a"); pointer["machine"] != "box3" {
		t.Fatal(pointer)
	}
	// this machine in distress comes after box3: box2 then box3, this one last
	p.health(false, healthJSON("arm64", 1, 2))
	next := p.lane([]string{"start", "nx-b", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/nx-b"},
		p.sealed("FAKE_PEER_LOGGED_OUT=1", "FAKE_BOX3=1")...)
	if machine, line := placedOn(next); next.code != 0 || !strings.Contains(next.stdout, "PLACEMENT: nx-b on box3") ||
		strings.Contains(next.stdout, "PLACEMENT: nx-b on mac") || machine == "" || line == "" {
		t.Fatal("a machine in distress waits for the healthy ones", next)
	}
}

func TestASavedMachineLabeledLocalRefusesTheStart(t *testing.T) {
	p := newPlaced(t, placementTable)
	refused := p.lane([]string{"start", "lo-a", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/lo-a"},
		p.sealed("FAKE_SAVED_LOCAL=1")...)
	if refused.code != 1 || !strings.Contains(refused.stderr, `a saved machine is labeled "Local" too`) ||
		!strings.Contains(refused.stderr, "nothing was started") || strings.Contains(refused.stdout, "PLACEMENT:") ||
		exists(p.lanes+"/lo-a/.meta/lane.json") || p.sshCalls() != 0 {
		t.Fatal(refused)
	}
	if fine := p.start("lo-b", "feat/lo-b"); fine.code != 0 {
		t.Fatal("without it the start runs", fine)
	}
}

func TestARexHostLabeledLocalRefusesTheStart(t *testing.T) {
	r := newForwardedRex(t)
	os.WriteFile(r.configHome+"/loomux/config.toml", []byte(strings.Replace(placementTable, "herdr", "rex", 1)), 0o644)
	os.WriteFile(r.configHome+"/loomux/routing.toml", []byte(opsRoles), 0o644)
	hosts, _ := json.Marshal([]any{map[string]any{"id": "host:1", "label": "box2", "endpoints": []any{"ssh://me@box2.lan"}},
		map[string]any{"id": "host:2", "label": "local", "endpoints": []any{"ssh://me@other.lan"}}})
	refused := r.lane([]string{"start", "rl-a", "--role", "ops", "--cwd", r.cwd}, "FAKE_REX_HOSTS="+string(hosts))
	if refused.code != 1 || !strings.Contains(refused.stderr, `a saved machine is labeled "local" too`) ||
		exists(r.lanes+"/rl-a/.meta/lane.json") {
		t.Fatal(refused)
	}
}

func TestForceLiftsTheFirstChoicesCapOnlyAndACapRefusalRecordsNoPlacement(t *testing.T) {
	p := newPlaced(t, placementTable)
	if first := p.start("fc-a", "feat/fc-a"); first.code != 0 {
		t.Fatal(first)
	}
	p.capHere()
	os.Remove(p.there + "/.env") // box2, first in the order, lacks it: this machine, at its cap of 1, is the second
	for _, flags := range [][]string{{"--force"}, nil} {
		done := p.lane(append([]string{"start", "fc-b", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/fc-b"}, flags...),
			p.sealed("FAKE_HERE_BUDGET=1")...)
		if done.code != 1 || strings.Contains(done.stdout, "PLACEMENT:") || p.placeRows("fc-b") != 0 ||
			!strings.Contains(done.stderr, "of its cap 1") ||
			!strings.Contains(done.stderr, "placement: no other machine takes fc-b (box2: missing secret files: .env; mac: at its lane cap)") ||
			exists(p.lanes+"/fc-b/.meta/lane.json") {
			t.Fatal("--force lifts the cap of the first choice only, and a refusal at the cap records no placement", flags, done)
		}
	}
	// the first choice's cap: --force lifts it
	os.WriteFile(p.there+"/.env", []byte("SECRET=its-own\n"), 0o600)
	for _, lane := range []string{"fc-x", "fc-y"} {
		if there := p.start(lane, "feat/"+lane); there.code != 0 {
			t.Fatal(there)
		} else if machine, _ := placedOn(there); machine != "box2" {
			t.Fatal(there)
		}
	}
	// here 1 lane (1/1), box2 2 (2/2): a tie, this machine first
	forced := p.lane([]string{"start", "fc-c", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/fc-c", "--force"},
		p.sealed("FAKE_HERE_BUDGET=1")...)
	if machine, _ := placedOn(forced); forced.code != 0 || machine != "mac" {
		t.Fatal(forced)
	}
}

func TestAPlacementLineStaysOneLine(t *testing.T) {
	var out bytes.Buffer
	saved := stdout
	stdout = &out
	defer func() { stdout = saved }()
	record := jsonvalue.NewObject("machine", "mac", "text", "here: its .env files cannot be listed here: fatal:\nnot a "+
		"git repository", "skipped", []any{jsonvalue.NewObject("machine", "box2", "why", "not asked:\r\nbroken")})
	announcePlacement("one-line", record)
	if text := out.String(); strings.Count(text, "\n") != 1 || !strings.Contains(text, "fatal: not a git repository") ||
		!strings.Contains(text, "box2 (not asked: broken)") {
		t.Fatalf("%q", text)
	}
}

func TestAFreshProcessStateHasNoPlacingToken(t *testing.T) {
	placingToken = "stale"
	resetCtx()
	if placingToken != "" {
		t.Fatal("a stale placement token would let a duplicate pass")
	}
}

func TestAPlacedReviewLaneTakesItsRouteOnBox2(t *testing.T) {
	p := newPlaced(t, placementTable)
	os.WriteFile(p.base+"/config/loomux/routing.toml", []byte(opsRoles+"\n[roles.review]\nclass = \"review\"\n\n"+
		"[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n[[roles.review.routes]]\nkind = \"agy\"\n"+
		"model = \"gemini-4-neon-high\"\n"), 0o644)
	review := func(lane string) laneRun {
		return p.lane([]string{"start", lane, "--role", "review", "--author", "openai", "--cwd", p.here, "--wt-branch",
			"feat/" + lane}, p.sealed()...)
	}
	if first := review("rv-a"); first.code != 0 {
		t.Fatal(first)
	} else if machine, _ := placedOn(first); machine != "mac" {
		t.Fatal(first)
	}
	second := review("rv-b")
	if machine, line := placedOn(second); second.code != 0 || machine != "box2" || !strings.Contains(line, "balanced") {
		t.Fatal("a review lane is placed like an ops lane", second)
	}
	if record := p.peerRecord("rv-b"); record["kind"] != "claude" {
		t.Fatal("its route, not the author's vendor's, runs there", record)
	}
}

func TestAMachineThatCannotBeAskedIsSkipped(t *testing.T) {
	p := newPlaced(t, placementTable+"[placement.machines.box9]\nweight = 4\n")
	if first := p.start("ua-a", "feat/ua-a"); first.code != 0 {
		t.Fatal(first)
	}
	// box2 and box9 (saved nowhere) come first: neither can be asked
	done := p.lane([]string{"start", "ua-b", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/ua-b"},
		p.sealed("FAKE_SSH_DOWN=1")...)
	if machine, line := placedOn(done); done.code != 0 || machine != "mac" || !strings.Contains(line, "box9 (not asked: ") ||
		!strings.Contains(line, "box2 (not asked: ") || !strings.Contains(line, "balanced, weight 1") {
		t.Fatal(done)
	}
	if older := p.lane([]string{"start", "ua-c", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/ua-c"},
		p.sealed("FAKE_NO_LANE=1")...); older.code != 0 || !strings.Contains(older.stdout, "box2 (not asked: ") {
		t.Fatal("a machine without lane is skipped, fail-closed", older)
	}
}

func TestThisMachineAtItsCapIsSkippedForBox2(t *testing.T) {
	p := newPlaced(t, strings.Replace(placementTable, "[placement.machines.local]\nweight = 1\n",
		"[placement.machines.local]\nweight = 4\n", 1))
	for _, lane := range []string{"cp-a", "cp-b", "cp-c"} {
		if done := p.start(lane, "feat/"+lane); done.code != 0 {
			t.Fatal(done)
		}
	}
	p.capHere()
	// here 2 lanes (2/4), box2 1 (1/2): a tie, this machine first, at its cap of 2; box2 has room
	done := p.lane([]string{"start", "cp-d", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/cp-d"},
		p.sealed("FAKE_HERE_BUDGET=2")...)
	if machine, line := placedOn(done); done.code != 0 || machine != "box2" || !strings.Contains(line, "skipped mac (at its lane cap)") {
		t.Fatal(done)
	}
}

func TestATwoRouteChainFallsBackHereOnItsFirstRoute(t *testing.T) {
	p := newPlaced(t, placementTable)
	os.WriteFile(p.base+"/config/loomux/routing.toml", []byte("[roles.ops]\nclass = \"read\"\n\n[[roles.ops.routes]]\n"+
		"kind = \"claude\"\n\n[[roles.ops.routes]]\nkind = \"codex\"\nmodel = \"gpt-6.1-sol\"\n"), 0o644)
	if first := p.start("tr-a", "feat/tr-a"); first.code != 0 {
		t.Fatal(first)
	}
	done := p.lane([]string{"start", "tr-b", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/tr-b"},
		p.sealed("FAKE_PEER_LOGGED_OUT=1")...)
	lines := placementLine.FindAllStringSubmatch(done.stdout, -1)
	if done.code != 0 || len(lines) != 2 || lines[0][2] != "box2" || lines[1][2] != "mac" || exists(p.peer+"/tr-b") ||
		strings.Contains(fileText(p.calls), "box2: codex") {
		t.Fatal("route 2 there is never taken over route 1 here", done, fileText(p.calls))
	}
	if record := readMap(t, p.lanes+"/tr-b/.meta/lane.json"); record["kind"] != "claude" {
		t.Fatal(record)
	}
}

func TestFiveConcurrentPlacedStartsSplitTwoAndThree(t *testing.T) {
	p := newPlaced(t, placementTable)
	answers := parallel([]string{"c5-a", "c5-b", "c5-c", "c5-d", "c5-e"}, func(lane string) laneRun {
		return p.start(lane, "feat/"+lane)
	})
	count := map[string]int{}
	for lane, run := range answers {
		machine, _ := placedOn(run)
		if run.code != 0 || machine == "" {
			t.Fatal(lane, run)
		}
		count[machine]++
	}
	if count["mac"] != 2 || count["box2"] != 3 {
		t.Fatal("five lanes at 1:2 split 2+3", count)
	}
}
