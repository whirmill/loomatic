package lane

// #470 PR 1, the advisor (topology A): role advisor is class advise, its anchor; an advisor lane starts on explicit
// flags without a route, is never placed unasked, adds no vendor a review must cover and is no review route; its brief
// carries its own rules and refuses --writes; it records only decision and alert checkpoints, and only it records a
// decision, which ends a wait or watch at once as OWNER DECISION; a --mine watch keeps following it once it owes
// nothing; a checkpoint says when no wait is armed and status lists the decisions not told; `lane checkpoints` prints
// the log; --close-on-done is refused for it; in its pane lane runs only its read commands and checkpoint. The tests
// name the class, the role and the kind by their words, so that they fail by assertion on a binary without them.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/internal/placement"
)

const advisorRoute = "[roles.advisor]\nclass = \"advise\"\nabout = \"advises the coordinator\"\nkind = \"codex\"\neffort = \"high\"\n"

// advisorLane is a started advisor lane (role advisor, class advise, as start records it): its pane.
func advisorLane(e *engine, lane, agent string) string {
	pane := e.lane(lane, agent)
	e.updateStart(lane, func(data *jsonvalue.Object) { data.Set("role", "advisor").Set("role_class", "advise") })
	return pane
}

// inLanePane makes the engine's caller the lane's own pane (its multiplexer pane and LOOMATIC_LANE) until the returned
// function puts the coordinator's back.
func inLanePane(t *testing.T, e *engine, lane, pane string) func() {
	own := e.fake.Own
	e.fake.Own = pane
	t.Setenv(paneEnvOf[e.name], pane)
	t.Setenv("LOOMATIC_LANE", lane)
	return func() {
		e.fake.Own = own
		t.Setenv(paneEnvOf[e.name], own)
		os.Unsetenv("LOOMATIC_LANE")
	}
}

// kindCheckpoint appends a checkpoint of kind to the log at path, as `lane checkpoint --kind` in the lane's pane does.
func kindCheckpoint(t *testing.T, path, pane, kind, text string) {
	row, _ := json.Marshal(map[string]any{"time": time.Now().Format("2006-01-02T15:04:05-0700"), "pane": pane,
		"kind": kind, "text": text})
	os.MkdirAll(filepath.Dir(path), 0o755)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	file.Write(append(row, '\n'))
	file.Close()
}

// briefTask is a task file with the sections a brief needs.
func briefTask(t *testing.T, dir string) string {
	path := filepath.Join(dir, "task.md")
	os.WriteFile(path, []byte("## Objective\n\nAdvise on the plan.\n\n## Acceptance\n\nAn answer.\n"), 0o644)
	return path
}

func TestARoleOfClassAdviseLoadsAndItsAnchorIsKept(t *testing.T) {
	r := newRoutingTables(t)
	chains, err := LoadTable(r.table(advisorRoute))
	if err != nil || chains.Class["advisor"] != "advise" || chains.About["advisor"] != "advises the coordinator" {
		t.Fatal(chains, err)
	}
	// the protected role declares its class, as every role does (#649)
	if built, err := LoadTable(r.table("[roles.advisor]\nclass = \"advise\"\nkind = \"codex\"\n")); err != nil || built.Class["advisor"] != "advise" {
		t.Fatal(built, err)
	}
	if class, err := ResolveClass("advisor", r.dir+"/none.toml"); err != nil || class != "advise" {
		t.Fatal(class, err)
	}
	if known := strings.Join(Chains{}.Known(), ","); !strings.Contains(known, "advisor") {
		t.Error(known)
	}
	for _, test := range [][2]string{
		{"[roles.advisor]\nclass = \"read\"\nkind = \"codex\"\n",
			"[roles.advisor]: role advisor is bound to class advise and keeps it, not read"},
		{"[roles.advisor]\nclass = \"coordinate\"\nkind = \"codex\"\n",
			"[roles.advisor]: role advisor is bound to class advise and keeps it, not coordinate"},
		{"[roles.advisor]\nkind = \"codex\"\n", "[roles.advisor]: role advisor has no class: add class = \"advise\""},
	} {
		if _, err := LoadTable(r.table(test[0])); err == nil || !strings.Contains(errText(err), test[1]) {
			t.Errorf("%q: %v", test[0], err)
		}
	}
	// The binding is one way (#649): another role may be of class advise too.
	if both, err := LoadTable(r.table(advisorRoute + "\n[roles.counsel]\nclass = \"advise\"\nkind = \"codex\"\n")); err != nil ||
		both.Class["counsel"] != ClassAdvise {
		t.Error(both, err)
	}
	// Without a [roles.advisor], the start needs explicit --kind, --model and --effort, as a coordinator lane does.
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		work := e.work()
		code, out, errs := e.run("start", "adv-a", "--role", "advisor", "--kind", "claude", "--cwd", work, "--workspace", "ws1")
		if code == 0 || !strings.Contains(errs, "(no [roles.advisor]) and --model, --effort were not passed (or blank)") ||
			e.startRecord("adv-a") != nil {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		code, out, errs = e.run("route", "advisor")
		if code == 0 || !strings.Contains(errs, "does not exist") {
			t.Errorf("route without a table: %d %s %s", code, out, errs)
		}
	})
}

func TestAnAdvisorLaneRecordsItsClassAndStartsNoLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		work := e.work()
		code, out, errs := e.run("start", "adv-a", "--role", "advisor", "--kind", "claude", "--model", "claude-a",
			"--effort", "high", "--cwd", work, "--workspace", "ws1")
		record := e.startRecord("adv-a")
		if code != 0 || record.Value("role") != "advisor" || record.Value("role_class") != "advise" ||
			record.Has("orchestrate") || !jsonvalue.Eq(record.Value("depth"), 1) {
			t.Fatalf("%d %s %s %v", code, out, errs, record)
		}
		// `lane route` lists the role with its class, from a table that routes it
		os.MkdirAll(e.base+"/config/loomux", 0o755)
		os.WriteFile(e.base+"/config/loomux/routing.toml", []byte(advisorRoute), 0o644)
		if code, out, errs := e.run("route"); code != 0 || !strings.Contains(out, "  advisor (advise): advises the coordinator\n") {
			t.Errorf("route: %d %s %s", code, out, errs)
		}
		// inside it, no lane is started
		back := inLanePane(t, e, "adv-a", e.fake.NamedAgent("adv-a"))
		code, out, errs = e.run("start", "adv-b", "--kind", "claude", "--cwd", work, "--workspace", "ws1")
		back()
		if code != 1 || !strings.Contains(errs, "lane start: refused inside advisor lane adv-a (class advise)") ||
			e.startRecord("adv-b") != nil || e.fake.NamedAgent("adv-b") != "" {
			t.Fatalf("inside: %d %s %s", code, out, errs)
		}
	})
}

func TestAnAdvisorStartIsNeverPlacedUnasked(t *testing.T) {
	config := &placement.Config{Policy: placement.PolicyBalanced}
	start := func(class string) *StartArgs {
		args := &StartArgs{WtBranch: "feat/x"}
		args.Class = class
		return args
	}
	if why := stayHere(start("write"), config); why != "" {
		t.Fatal("a writer is placed:", why)
	}
	if why := stayHere(start("advise"), config); why != "role class advise" {
		t.Errorf("an advisor: %q", why)
	}
	asked := start("advise")
	asked.Local = true
	if why := stayHere(asked, config); why != "--local" {
		t.Errorf("--local: %q", why)
	}
}

func TestAnAdvisorRouteIsNoReviewRouteAndAddsNoVendorToCover(t *testing.T) {
	r := newRoutingTables(t)
	// an advisor on anthropic beside a review on anthropic only: no write or coordinator route produces anthropic, so
	// the table loads (an advisor's route is no work a review must cover)
	table := "[roles.writer]\nclass = \"write\"\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n\n[roles.review]\nclass = \"review\"\nkind = \"claude\"\nmodel = \"claude-r\"\n\n" +
		"[roles.advisor]\nclass = \"advise\"\nkind = \"claude\"\nmodel = \"claude-a\"\neffort = \"high\"\n"
	chains, err := LoadTable(r.table(table))
	if err != nil {
		t.Fatal(err)
	}
	if reviewers := chains.OfClass("review"); strings.Join(reviewers, ",") != "review" {
		t.Errorf("review routes: %v", reviewers)
	}
	// a writer on anthropic in the same table is refused: the check runs, and the advisor's route does not cover it
	if _, err := LoadTable(r.table(strings.Replace(table, "kind = \"codex\"\nmodel = \"gpt-6.2-sol\"",
		"kind = \"claude\"\nmodel = \"claude-w\"", 1))); err == nil || !strings.Contains(errText(err), "vendor anthropic") {
		t.Errorf("uncovered writer: %v", err)
	}
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		os.MkdirAll(e.base+"/config/loomux", 0o755)
		os.WriteFile(e.base+"/config/loomux/routing.toml", []byte(table), 0o644)
		code, out, errs := e.run("start", "adv-a", "--role", "advisor", "--author", "openai", "--cwd", e.work(), "--workspace", "ws1")
		if code == 0 || !strings.Contains(errs, "--for and --author name the authors of the work a review reviews: they go "+
			"with --role review only") || e.startRecord("adv-a") != nil {
			t.Errorf("--author: %d %s %s", code, out, errs)
		}
	})
}

func TestAnAdvisorsBriefCarriesItsOwnRulesAndRefusesWrites(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		advisorLane(e, "adv-a", "idle")
		task := briefTask(t, e.base)
		code, out, errs := e.run("brief", "adv-a", "--task", task, "--writes", "tools/**", "--branch", "feat/x")
		if code != 1 || !strings.Contains(errs, "adv-a is an advisor lane (class advise): it changes nothing but its result "+
			"files and checkpoints, so its brief is --read-only, never --writes") || strings.Contains(out, "brief:") {
			t.Fatalf("--writes: %d %s %s", code, out, errs)
		}
		code, out, errs = e.run("brief", "adv-a", "--task", task, "--read-only")
		path, _, _ := strings.Cut(strings.TrimPrefix(out, "brief: "), "\n")
		text := fileText(path)
		for _, want := range []string{"- Ownership: advisor: read-only\n", "- Role: advisor (advise)\n",
			"- You are an advisor: you think with the owner and advise the coordinator. You hold no\n  authority",
			"`lane status` first (its lanes, wherever they run)",
			"Read-only measurements are allowed: a test run under `lane-heavy`\n  as a `loomux-job`; no install, sync or service.", "Arm no wait or watch: between\n  the owner's messages you receive nothing but a consultation.",
			"run `lane checkpoint --kind decision --file <file>`",
			"Never record as a decision what\n  they did not say. Nothing goes to the coordinator before a decision",
			"Your questions for the coordinator go in a consultation's result file. Outside one, only\n  a decision, a message the owner asked for or an alert goes to it.",
			"If `lane checkpoint` says no wait is armed, tell the owner.", "You stay open between consultations.",
			// #504: a message only on the owner's explicit request, no decision, never on its own initiative
			"- Only when the owner, in a turn they started, explicitly asks you to send the coordinator\n  a message, run " +
				"`lane checkpoint --kind message --file <file>`: their request quoted\n  exactly, then the message.",
			"It is no decision and carries no authority. Never send one on\n  your own initiative.",
			// #507: the untold count goes to the owner too
			"Tell them too what it says\n  the coordinator was not told yet."} {
			if !strings.Contains(text, want) {
				t.Errorf("missing %q", want)
			}
		}
		if code != 0 || strings.Contains(text, "Questions and blockers go in the result file") ||
			strings.Contains(text, "--kind question") {
			t.Fatalf("%d %s %s\n%s", code, out, errs, text)
		}
	})
}

func TestAnAdvisorLaneTakesOnlyDecisionAndAlertCheckpoints(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		plain := e.lane("lane-p", "working")
		log, plainLog := e.statePath("adv-a", ".checkpoints"), e.statePath("lane-p", ".checkpoints")
		back := inLanePane(t, e, "adv-a", pane)
		for _, kind := range []string{"summary", "question"} {
			code, out, errs := e.run("checkpoint", "the owner prefers B", "--kind", kind)
			if code != 1 || !strings.Contains(errs, "lane adv-a is an advisor (class advise): it records only a decision, a "+
				"message or an alert checkpoint, never a "+kind) || exists(log) {
				t.Errorf("%s: %d %s %s", kind, code, out, errs)
			}
		}
		for _, kind := range []string{"decision", "alert"} {
			if code, out, errs := e.run("checkpoint", "the owner: \"go with B\". It changes the plan's order.", "--kind", kind); code != 0 ||
				!strings.Contains(out, "checkpoint ("+kind+") recorded for lane adv-a") {
				t.Errorf("%s: %d %s %s", kind, code, out, errs)
			}
		}
		back()
		if kinds := LoggedCheckpoints("adv-a"); len(kinds) != 2 || kinds[0].Kind != "decision" || kinds[1].Kind != "alert" {
			t.Errorf("logged: %+v", kinds)
		}
		// only an advisor lane records a decision
		back = inLanePane(t, e, "lane-p", plain)
		code, out, errs := e.run("checkpoint", "the owner said so", "--kind", "decision")
		if code != 1 || !strings.Contains(errs, "--kind decision is an advisor lane's (class advise), relaying the owner's "+
			"own words; lane lane-p is of class none") || exists(plainLog) {
			t.Errorf("plain decision: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("checkpoint", "half way", "--kind", "question"); code != 0 {
			t.Errorf("plain question: %d %s %s", code, out, errs)
		}
		back()
	})
}

func TestADecisionCheckpointEndsAnArmedWaitAndWatchAtOnce(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := sentWorking(t, e, "adv-a")
		e.updateStart("adv-a", func(data *jsonvalue.Object) { data.Set("role", "advisor").Set("role_class", "advise") })
		log := e.statePath("adv-a", ".checkpoints")
		for index, argv := range [][]string{{"wait", "adv-a"}, {"watch", "adv-a"}} {
			r := e.background(append(argv, "--foreground", "--timeout-min", "30")...)
			if !r.stillRunning(3 * time.Second) {
				t.Fatalf("%v ended at once: %d %s %s", argv, r.code, r.out, r.errs)
			}
			armed := time.Now()
			kindCheckpoint(t, log, pane, "decision", "the owner: \"merge after the review\" (decision "+string(rune('1'+index))+")")
			r.wait(t, time.Minute)
			if r.code != 4 || !strings.Contains(r.out, "lane adv-a: CHECKPOINT OWNER DECISION (relayed by an advisor): the "+
				"owner: \"merge after the review\"") || r.at.Sub(armed) > 30*time.Second {
				t.Errorf("%v: %d %s %s", argv, r.code, r.out, r.errs)
			}
		}
	})
}

func TestAMineWatchKeepsFollowingAnAdvisorLaneThatOwesNothingAndEndsOnItsDecision(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "adv-a")
		e.updateStart("adv-a", func(data *jsonvalue.Object) { data.Set("role", "advisor").Set("role_class", "advise") })
		os.WriteFile(result, []byte("my advice\nRESULT: done\n"), 0o644)
		e.setAgent(pane, "idle")
		log := e.statePath("adv-a", ".checkpoints")
		// its consultation's result, told: the watch's Re-arm line keeps following it
		code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.05")
		if code != 0 || !strings.Contains(out, result+" ends with 'RESULT: done'") || strings.Contains(out, "nothing left to watch") ||
			!strings.Contains(out, "Re-arm: lane watch --mine --timeout-min 0.05 (it follows every open lane of yours, the "+
				"ones you start next included; still to report: adv-a)") {
			t.Fatalf("its result: %d %s %s", code, out, errs)
		}
		// it owes nothing now: the owner's turns in its pane wake nobody, its decision does
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "30")
		if !r.stillRunning(5 * time.Second) {
			t.Fatalf("it ended on a lane owing nothing: %d %s %s", r.code, r.out, r.errs)
		}
		e.setAgent(pane, "working")
		if !r.stillRunning(5 * time.Second) {
			t.Fatalf("it ended on the owner's turn: %d %s %s", r.code, r.out, r.errs)
		}
		e.setAgent(pane, "idle")
		if !r.stillRunning(20 * time.Second) {
			t.Fatalf("it ended once the owner's turn settled: %d %s %s", r.code, r.out, r.errs)
		}
		kindCheckpoint(t, log, pane, "decision", "the owner: \"no paid runners\". It drops the larger runner.")
		r.wait(t, time.Minute)
		if r.code != 4 || !strings.Contains(r.out, "lane adv-a: CHECKPOINT OWNER DECISION (relayed by an advisor): the owner: "+
			"\"no paid runners\"") || !strings.Contains(r.out, "still to report: adv-a)") {
			t.Fatalf("its decision: %d %s %s", r.code, r.out, r.errs)
		}
		// told once: the next watch follows it on, and its alert ends that one
		r = e.background("watch", "--mine", "--foreground", "--timeout-min", "30")
		if !r.stillRunning(20 * time.Second) {
			t.Fatalf("the decision was told again: %d %s %s", r.code, r.out, r.errs)
		}
		kindCheckpoint(t, log, pane, "alert", "the owner's machine is going down")
		r.wait(t, time.Minute)
		if r.code != 4 || !strings.Contains(r.out, "CHECKPOINT the owner's machine is going down") || strings.Contains(r.out, "no paid runners") {
			t.Errorf("its alert: %d %s %s", r.code, r.out, r.errs)
		}
	})
}

func TestACheckpointWithNoWaitArmedSaysSoAndStatusListsTheDecisionUntilTold(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "adv-a")
		e.updateStart("adv-a", func(data *jsonvalue.Object) { data.Set("role", "advisor").Set("role_class", "advise") })
		os.WriteFile(result, []byte("my advice\nRESULT: done\n"), 0o644)
		e.setAgent(pane, "idle")
		if code, out, errs := e.run("watch", "adv-a", "--foreground", "--timeout-min", "0.05"); code != 0 {
			t.Fatal(code, out, errs)
		}
		back := inLanePane(t, e, "adv-a", pane)
		code, out, errs := e.run("checkpoint", "the owner: \"ship it\". It ends the plan.", "--kind", "decision")
		back()
		if code != 0 || !strings.Contains(out, "; no wait is armed on the lane, so nothing wakes its coordinator now: it is "+
			"told the checkpoint at its next lane wait or watch (lane status and lane checkpoints only show it). Keep working.") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		for range 2 { // status tells nothing: it lists the decision until a wait or watch tells it
			if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "  not told yet: 1 decision(s) (no wait armed)\n") {
				t.Fatalf("status: %d %s %s", code, out, errs)
			}
		}
		if code, out, errs := e.run("watch", "adv-a", "--foreground", "--timeout-min", "0.05"); code != 4 ||
			!strings.Contains(out, "OWNER DECISION (relayed by an advisor): the owner: \"ship it\"") {
			t.Fatalf("watch: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "decision(s)") {
			t.Errorf("told: %d %s %s", code, out, errs)
		}
		// with a wait armed on the lane (its marker, the process ps names), it says the wait wakes the coordinator
		saved := psCommand
		t.Cleanup(func() { psCommand = saved })
		psCommand = func(pid int64) (string, bool) { return "lane watch adv-a --foreground --timeout-min 60", true }
		writeJSONFile(t, e.statePath("adv-a", ".watch"), jsonvalue.NewObject("pid", 9004242, "lane", "adv-a"))
		back = inLanePane(t, e, "adv-a", pane)
		code, out, errs = e.run("checkpoint", "the build host is down", "--kind", "alert")
		back()
		if code != 0 || !strings.Contains(out, "; a wait is armed on the lane: it wakes its coordinator now. Keep working.") {
			t.Errorf("armed: %d %s %s", code, out, errs)
		}
	})
}

func TestLaneCheckpointsPrintsTheLogByKind(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		log := e.statePath("adv-a", ".checkpoints")
		kindCheckpoint(t, log, pane, "decision", "the owner: \"A\"\nIt picks A.")
		kindCheckpoint(t, log, pane, "alert", "the build broke")
		kindCheckpoint(t, log, pane, "decision", "the owner: \"then B\"")
		code, out, errs := e.run("checkpoints", "adv-a")
		if code != 0 || strings.Count(out, "== ") != 3 || !strings.Contains(out, "  decision\nthe owner: \"A\"\nIt picks A.\n== 2  ") ||
			!strings.Contains(out, "  alert\nthe build broke\n== 3  ") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		code, out, errs = e.run("checkpoints", "adv-a", "--kind", "decision", "--json")
		var rows []map[string]any
		if err := json.Unmarshal([]byte(out), &rows); code != 0 || err != nil || len(rows) != 2 || rows[0]["n"] != 1.0 ||
			rows[1]["n"] != 3.0 || rows[1]["kind"] != "decision" || rows[1]["text"] != "the owner: \"then B\"" ||
			rows[0]["time"] == nil {
			t.Fatalf("json: %d %s %s %v", code, out, errs, err)
		}
		if code, out, errs := e.run("checkpoints", "adv-a", "--kind", "question"); code != 0 ||
			out != "lane adv-a: no question checkpoints recorded\n" {
			t.Errorf("none: %d %q %s", code, out, errs)
		}
		if code, out, errs := e.run("checkpoints", "ghost"); code != 1 || !strings.Contains(errs, "ghost: no start record here") {
			t.Errorf("ghost: %d %s %s", code, out, errs)
		}
		// read-only: it tells nothing, a watch still tells them all, once (none was sent to adv-a: none is baselined away)
		code, out, errs = e.run("watch", "adv-a", "--foreground", "--timeout-min", "0.05")
		if code != 4 || !strings.Contains(out, "CHECKPOINT OWNER DECISION (relayed by an advisor): the owner: \"A\" It picks A.\n  "+
			"the build broke\n  OWNER DECISION (relayed by an advisor): the owner: \"then B\" (still idle)") {
			t.Errorf("watch: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("watch", "adv-a", "--foreground", "--timeout-min", "0.05"); code != 0 ||
			strings.Contains(out, "CHECKPOINT") {
			t.Errorf("told twice: %d %s %s", code, out, errs)
		}
	})
}

func TestCloseOnDoneIsRefusedForAnAdvisorLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		e.assign("adv-a", "")
		for _, argv := range [][]string{{"send", "adv-a", "a pointed question", "--new-result", "--close-on-done"},
			{"wait", "adv-a", "--close-on-done"}} {
			code, out, errs := e.run(append(argv, "--foreground", "--timeout-min", "0.05")...)
			if code != 1 || !strings.Contains(errs, "--close-on-done is refused for an advisor lane (class advise): an advisor "+
				"stays open between consultations; end it with lane close adv-a") || len(e.paneView(pane).Prompts) != 0 {
				t.Errorf("%v: %d %s %s", argv, code, out, errs)
			}
		}
		if e.paneView(pane) == nil || e.startRecord("adv-a") == nil {
			t.Error("closed")
		}
	})
}

func TestAnAdvisorLaneRunsOnlyLanesReadCommandsAndCheckpoint(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		other := e.lane("lane-b", "working")
		result := e.assign("lane-b", "")
		os.WriteFile(result, []byte("half way\n"), 0o644)
		kindCheckpoint(t, e.statePath("lane-b", ".checkpoints"), other, "question", "A or B?")
		task := briefTask(t, e.base)
		attachment := filepath.Join(e.base, "note.txt")
		os.WriteFile(attachment, []byte("x\n"), 0o644)
		records := func() string {
			var all []string
			filepath.Walk(StateDir(), func(path string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() && !strings.HasSuffix(path, ".log") {
					all = append(all, path+"="+fileText(path))
				}
				return nil
			})
			return strings.Join(all, "\n")
		}
		before := records()
		back := inLanePane(t, e, "adv-a", pane)
		defer back()
		for _, argv := range [][]string{{"wait", "lane-b", "--foreground", "--timeout-min", "0.05"},
			{"watch", "--mine", "--foreground", "--timeout-min", "0.05"}, {"send", "lane-b", "go on", "--no-wait"},
			{"brief", "lane-b", "--task", task, "--read-only"}, {"put", "lane-b", attachment}, {"close", "lane-b"},
			{"start", "adv-b", "--kind", "claude", "--cwd", e.work()}, {"reroute", "lane-b"}, {"cleanup", "lane-b"}} {
			code, out, errs := e.run(argv...)
			if code != 1 || out != "" || strings.Count(errs, "\n") != 1 || !strings.HasPrefix(errs, "lane "+argv[0]+": refused "+
				"inside advisor lane adv-a (class advise): an advisor runs only lane's read commands (status, read, "+
				"result, checkpoints, route, locate, help) and checkpoint") {
				t.Errorf("%v: %d %q %q", argv, code, out, errs)
			}
		}
		if after := records(); after != before || len(e.paneView(other).Prompts) != 0 || e.paneView(other) == nil {
			t.Errorf("a record changed:\n%s\n---\n%s", before, after)
		}
		if code, out, errs := e.run("status", "--all"); code != 0 || !strings.Contains(out, "lane-b  ") {
			t.Errorf("status --all: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("result", "lane-b"); code != 0 || !strings.Contains(out, "half way") {
			t.Errorf("result: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("checkpoints", "lane-b"); code != 0 || !strings.Contains(out, "question\nA or B?") {
			t.Errorf("checkpoints: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("help", "advisor"); code != 0 || !strings.Contains(out, "In its pane lane runs only status, "+
			"read, result, checkpoints, route, locate, help and\ncheckpoint") || !strings.Contains(out, "ADVISOR MESSAGE") ||
			!strings.Contains(out, "`[ADVICE NOT TOLD]` with no wait on it") {
			t.Errorf("help: %d %s %s", code, out, errs)
		}
	})
}
