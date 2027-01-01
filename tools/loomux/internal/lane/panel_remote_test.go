package lane

// #650: panel seats across machines, on the process fixtures of both backends (the Herdr forwarding fixture and the
// Rex host fixture): a seat forwarded with --machine or placed, at PanelSeatInterface; the target's own check of the
// seat; the caller's refusal table of a placed start; the old peer (the lane installed from main) from its recorded
// transcripts; `lane version`.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// seatChain is a review chain with one anthropic entry on Claude and one google entry on Pi.
const seatChain = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\n"

// seatSide is one backend's fixture, as the seat tests drive it.
type seatSide struct {
	t                  *testing.T
	name               string
	cwd, bin           string
	lanes, peerLanes   string
	constants          map[string]any
	fixed              []string // every run's extra environment
	run                func(args []string, extra ...string) laneRun
	input              func(args []string, input string, extra ...string) laneRun // run with stdin, in the test's environment
	wire               func() string                                              // the calls that name `lane forwarded --interface N`
	configHere, config string                                                     // this machine's and the saved machine's configuration directories
}

func (s *seatSide) lane(args []string, extra ...string) laneRun {
	s.t.Helper()
	return s.run(args, append(append([]string{}, s.fixed...), extra...)...)
}

// tables writes this machine's routing table and the saved machine's.
func (s *seatSide) tables(here, there string) {
	for _, root := range [][2]string{{s.configHere, here}, {s.config, there}} {
		os.MkdirAll(root[0]+"/loomux", 0o755)
		os.WriteFile(root[0]+"/loomux/routing.toml", []byte(root[1]), 0o644)
	}
}

func (s *seatSide) peerRecord(lane string) map[string]any {
	path := s.peerLanes + "/" + lane + "/.meta/lane.json"
	if !exists(path) {
		return nil
	}
	return readMap(s.t, path)
}

func (s *seatSide) pointer(lane string) map[string]any {
	path := s.lanes + "/" + lane + "/.meta/forward.json"
	if !exists(path) {
		return nil
	}
	return readMap(s.t, path)
}

// seat starts a panel seat of vendor for work of authors on box2.
func (s *seatSide) seat(name, vendor, authors string, extra ...string) laneRun {
	s.t.Helper()
	return s.lane([]string{"start", name, "--role", "review", "--author", authors, "--panel-vendor", vendor, "--cwd", s.cwd,
		"--machine", "box2"}, extra...)
}

// rexPeerZsh is the Rex host's zsh, with the saved machine's own configuration when FAKE_PEER_CONFIG names one.
var rexPeerZsh = strings.Replace(rexHostZsh, "FAKE_ON_PEER=1", "FAKE_ON_PEER=1 ${FAKE_PEER_CONFIG:+XDG_CONFIG_HOME=\"$FAKE_PEER_CONFIG\"}", 1)

// herdrSeatSide is the Herdr forwarding fixture as a seatSide.
func herdrSeatSide(t *testing.T, f *forward) *seatSide {
	s := &seatSide{t: t, name: "herdr", cwd: f.worktree, bin: f.bin, lanes: f.lanes, peerLanes: f.peer, constants: f.constants,
		fixed: []string{f.peerConfig()}, run: f.lane, wire: func() string { return fileText(f.calls) },
		input: func(args []string, input string, extra ...string) laneRun {
			return runInput(t, f.laneBin, args, withoutKeys(f.env(extra...), "HERDR_PANE_ID", "HERDR_SOCKET_PATH"), input)
		},
		configHere: f.base + "/config", config: f.base + "/peer-config"}
	return s
}

// rexSeatSide is the Rex host fixture as a seatSide.
func rexSeatSide(t *testing.T, r *remoteRex) *seatSide {
	writeScript(t, r.bin+"/zsh", rexPeerZsh)
	config := r.tmp + "/peer-config"
	os.MkdirAll(config+"/loomux", 0o755)
	return &seatSide{t: t, name: "rex", cwd: r.cwd, bin: r.bin, lanes: r.lanes, peerLanes: r.peerLanes, constants: r.constants,
		fixed: []string{"FAKE_PEER_CONFIG=" + config}, run: r.lane,
		input: func(args []string, input string, extra ...string) laneRun {
			return runInput(t, r.laneBin, args, withoutKeys(r.env(extra...), "REX_BLOCK"), input)
		},
		wire:       func() string { return fileText(r.log) + fileText(r.peerLog) + fileText(r.sshLog) },
		configHere: r.configHome, config: config}
}

// eachSeatSide runs body on both backends' fixtures.
func eachSeatSide(t *testing.T, body func(t *testing.T, s *seatSide)) {
	t.Run("herdr", func(t *testing.T) { body(t, herdrSeatSide(t, newForward(t))) })
	t.Run("rex", func(t *testing.T) { body(t, rexSeatSide(t, newForwardedRex(t))) })
}

// withConstants is a constants override for the runs of body.
func (s *seatSide) withConstants(overrides map[string]any, body func()) {
	saved := map[string]any{}
	for key, value := range s.constants {
		saved[key] = value
	}
	for key, value := range overrides {
		s.constants[key] = value
	}
	defer func() {
		for key := range s.constants {
			delete(s.constants, key)
		}
		for key, value := range saved {
			s.constants[key] = value
		}
	}()
	body()
}

func seatJSON(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}

// A seat with --machine goes at ClassInterface, above PanelSeatInterface (a seat is a role's start, #649); the target records it, its same_vendor derived from the authors,
// and the pointer here keeps it, so status shows it offline too.
func TestAPanelSeatStartsOnASavedMachineAtThePanelSeatInterface(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(seatChain, seatChain)
		done := s.seat("rev-g", "google", "anthropic")
		record := s.peerRecord("rev-g")
		if done.code != 0 || !strings.Contains(done.stdout, "panel seat google: route 2/2; vendor google's subscription entries: route 2\n") ||
			strings.Contains(done.stdout, "NOTE: same-vendor") || !strings.Contains(s.wire(), "lane forwarded --interface "+strconv.Itoa(ClassInterface)) ||
			seatJSON(record["panel_seat"]) != `{"same_vendor":false,"vendor":"google"}` || record["model"] != "google-ai-ultra/gemini-4-neon" ||
			seatJSON(record["route"]) != `{"index":2,"of":2,"panel_primary":2,"skipped":[]}` {
			t.Fatal(done, record)
		}
		if pointer := s.pointer("rev-g"); seatJSON(pointer["panel_seat"]) != `{"same_vendor":false,"vendor":"google"}` {
			t.Fatal("the pointer keeps the seat", pointer)
		}
		same := s.seat("rev-a", "anthropic", "anthropic")
		if record := s.peerRecord("rev-a"); same.code != 0 || !strings.Contains(same.stdout, sameVendorSeat645+"\n") ||
			seatJSON(record["panel_seat"]) != `{"same_vendor":true,"vendor":"anthropic"}` || record["kind"] != "claude" {
			t.Fatal(same, record)
		}
		shown := s.lane([]string{"status", "--json"})
		if row := statusRow(t, shown.stdout, "rev-g"); shown.code != 0 || seatJSON(row["panel_seat"]) != `{"same_vendor":false,"vendor":"google"}` {
			t.Fatal(shown)
		}
	})
}

// anthropicTriple is a review chain of three anthropic entries around a google one.
const anthropicTriple = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/gemini-4-neon\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/claude-opus-5-5\"\n\n" +
	"[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-fable-5-2\"\n"

// A seat on another machine reroutes there as a seat of its vendor (#686): on the vendor's next subscription route of
// the chain here, its seat, authors and brief kept, sent at PanelSeatInterface to its pointer's machine; --route N pins
// one of the vendor's; none left is refused before the close. Its quota recovery hint says so.
func TestAPanelSeatThereReroutesThereAsASeatOfItsVendor(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(anthropicTriple, anthropicTriple)
		// The Rex host's harnesses stop on their quota at each prompt: a restart's resend of the brief leaves the seat
		// settled on its failure for the next reroute, never in a turn (the Herdr fake's agents are always idle).
		s.fixed = append(s.fixed, "FAKE_AGENT_MODE=quota", "FAKE_QUOTA_TEXT=You've hit your limit")
		if started := s.seat("rev-a", "anthropic", "anthropic"); started.code != 0 {
			t.Fatal(started)
		}
		if briefed := s.lane([]string{"brief", "rev-a", "--task", briefTask(t, t.TempDir()), "--read-only"}); briefed.code != 0 {
			t.Fatal(briefed)
		}
		first := s.peerRecord("rev-a")
		if hint := Recovery("rev-a", jsonObject(first)); !strings.Contains(hint, "lane reroute rev-a (it closes rev-a and starts it again as "+
			"a seat of vendor anthropic on that vendor's next subscription route of role review, on box2, its own machine; with none "+
			"left it is refused before the close)") {
			t.Error(hint)
		}
		seats := func() int {
			return strings.Count(s.wire(), "lane forwarded --interface "+strconv.Itoa(ClassInterface))
		}
		// runs checks that the seat runs there on route index, its record and the pointer here agreeing.
		runs := func(what string, done laneRun, model, route string) {
			t.Helper()
			record, pointer := s.peerRecord("rev-a"), s.pointer("rev-a")
			if done.code != 0 || record["model"] != model || seatJSON(record["panel_seat"]) != `{"same_vendor":true,"vendor":"anthropic"}` ||
				!strings.HasPrefix(seatJSON(record["route"]), route) || seatJSON(record["authors"]) != `["anthropic"]` ||
				record["brief"] != first["brief"] || record["brief_result"] != first["brief_result"] ||
				pointer["machine"] != "box2" || pointer["model"] != model || pointer["pane_id"] != record["pane_id"] ||
				seatJSON(pointer["panel_seat"]) != seatJSON(record["panel_seat"]) || exists(s.lanes+"/rev-a/.meta/lane.json") {
				t.Fatal(what, done, record, pointer)
			}
		}
		before := seats()
		next := s.lane([]string{"reroute", "rev-a", "--reason", "a test"}, "FAKE_RESTARTS=1")
		runs("its vendor's next route", next, "google-ai-ultra/claude-opus-5-5", `{"index":3,"of":4,"panel_primary":1,"skipped":[`)
		if !strings.Contains(next.stdout, "FALLBACK within anthropic: role review: claude / claude-opus-5-5 -> route 3/4 pi / "+
			"google-ai-ultra/claude-opus-5-5: skipped claude / claude-opus-5-5 (lane reroute: rev-a failed on route 1: a test)") ||
			!strings.Contains(next.stdout, sameVendorSeat645+"\n") || seats() <= before {
			t.Fatal(next)
		}
		pinned := s.lane([]string{"reroute", "rev-a", "--route", "4", "--reason", "a test"}, "FAKE_RESTARTS=1")
		runs("a pinned route", pinned, "claude-fable-5-2", `{"by":"--route 4","index":4,"of":4,"panel_primary":1,"skipped":[]}`)

		for words, argv := range map[string][]string{
			"has no subscription route of vendor anthropic after route 4": nil,
			"--route 2 is no subscription route of vendor anthropic":      {"--route", "2"},
		} {
			record, pointer := seatJSON(s.peerRecord("rev-a")), seatJSON(s.pointer("rev-a"))
			refused := s.lane(append([]string{"reroute", "rev-a", "--reason", "a test"}, argv...), "FAKE_RESTARTS=1")
			if refused.code != 1 || !strings.Contains(refused.stderr, words) || seatJSON(s.peerRecord("rev-a")) != record ||
				seatJSON(s.pointer("rev-a")) != pointer {
				t.Error("refused before the close", refused)
			}
		}
	})
}

// A seat whose machine speaks less than PanelSeatInterface now is refused before its close (#686): one status crossed,
// the lane there and its pointer are as they were.
func TestAPanelSeatsRerouteIsRefusedBeforeTheCloseByAnOlderMachine(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(anthropicTriple, anthropicTriple)
		if started := s.seat("rev-a", "anthropic", "google"); started.code != 0 {
			t.Fatal(started)
		}
		record, pointer := seatJSON(s.peerRecord("rev-a")), seatJSON(s.pointer("rev-a"))
		old := installOldPeer(t, s.bin)
		s.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "old-peer"}, func() {
			refused := s.lane([]string{"reroute", "rev-a", "--reason", "a test"}, old, "FAKE_RESTARTS=1")
			if refused.code != 1 || !strings.Contains(refused.stderr, "rev-a is a panel seat of vendor anthropic, whose restart needs "+
				"forwarding interface 5 on box2, which speaks forwarding interface 4: sync the mux component on box2") ||
				!strings.Contains(refused.stderr, "nothing was done") || strings.Contains(refused.stderr, "no transcript") ||
				seatJSON(s.peerRecord("rev-a")) != record || seatJSON(s.pointer("rev-a")) != pointer {
				t.Fatal(refused)
			}
		})
	})
}

// seatStart is a forwarded seat's start object, valid as the caller sends it (same_vendor as the envelope says it).
func seatStart() map[string]any {
	return map[string]any{"role": "review", "role_class": "review", "routed": true, "explicit": []any{}, "trust": map[string]any{},
		"authors": []any{"anthropic"}, "panel_seat": map[string]any{"vendor": "google", "same_vendor": true},
		"taken": map[string]any{"index": 2, "of": 2, "skipped": []any{}, "panel_primary": 2}}
}

// seatThere runs `lane forwarded --interface iface` as box2 with a start envelope of argv and start.
func (s *seatSide) seatThere(iface int, argv []string, start map[string]any) laneRun {
	s.t.Helper()
	backend, pane := "herdr", "w9:p1"
	if s.name == "rex" {
		backend, pane = "rex", "block:09-mac"
	}
	envelope, _ := json.Marshal(map[string]any{"interface": iface, "nonce": strings.Repeat("ab", 16), "backend": backend, "argv": argv,
		"caller": map[string]any{"machine": "mac", "pane": pane, "target": "box2"}, "files": []any{}, "cursors": map[string]any{},
		"expect": map[string]any{}, "held": false, "start": start})
	var out laneRun
	s.withConstants(map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box2"}, func() {
		out = s.input([]string{"forwarded", "--interface", strconv.Itoa(iface)}, string(envelope)+"\n",
			"XDG_STATE_HOME="+filepath.Dir(s.peerLanes), "XDG_CONFIG_HOME="+s.config, "FAKE_ON_PEER=1")
	})
	return out
}

// The target checks a forwarded seat again (#650), before anything is made: its envelope's fields (a seat below
// PanelSeatInterface is forged), the vendor of its argv's model, a subscription route under its own billing, no
// --resume; each refusal is terminal and never says created: false. A whole seat starts, its same_vendor derived.
func TestTheTargetChecksAForwardedSeatAgainAndRefusesItTerminally(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(seatChain, seatChain)
		argv := func(extra ...string) []string {
			return append([]string{"start", "rev-x", "--kind", "pi", "--model", "google-ai-ultra/gemini-4-neon", "--cwd", s.cwd}, extra...)
		}
		with := func(change func(map[string]any)) map[string]any {
			start := seatStart()
			change(start)
			return start
		}
		taken := func(fields map[string]any) func(map[string]any) {
			return func(start map[string]any) {
				merged := map[string]any{"index": 2, "of": 2, "skipped": []any{}, "panel_primary": 2}
				for key, value := range fields {
					merged[key] = value
				}
				start["taken"] = merged
			}
		}
		for _, test := range []struct {
			iface int
			argv  []string
			start map[string]any
			words string
		}{
			{4, argv(), seatStart(), "came at forwarding interface 4: a seat needs 5"},
			// Below a start's own floor too (#686): never the floor's refusal, whose created: false moves a placed start.
			{2, argv(), seatStart(), "came at forwarding interface 2: a seat needs 5"},
			{ClassInterface, argv(), with(func(start map[string]any) { delete(start, "taken") }), "carries no taken route"},
			{ClassInterface, argv(), with(taken(map[string]any{"panel_primary": 3, "of": 3})), "out of bounds"},
			{ClassInterface, argv(), with(taken(map[string]any{"of": 1})), "out of bounds"},
			{ClassInterface, argv(), with(taken(map[string]any{"index": true})), "out of bounds"},
			{ClassInterface, argv(), with(taken(map[string]any{"by": "--route 1"})), "is pinned by '--route 1'"},
			{ClassInterface, argv(), with(taken(map[string]any{"by": "--no-fallback", "skipped": []any{map[string]any{}}})), "is pinned by '--no-fallback' with 1 skips"},
			{ClassInterface, argv(), with(taken(map[string]any{"same_vendor_fallback": true})), "is taken as a same-vendor fallback"},
			{ClassInterface, argv(), with(func(start map[string]any) { start["explicit"] = []any{"--model"} }), "carries explicit flags"},
			{ClassInterface, argv(), with(func(start map[string]any) { start["routed"] = false }), "is no routed start"},
			{ClassInterface, argv(), with(func(start map[string]any) { start["role"], start["role_class"] = "writer", "write" }), "of no review class"},
			{ClassInterface, argv(), with(func(start map[string]any) { delete(start, "authors") }), "names no authors"},
			{ClassInterface, argv(), with(func(start map[string]any) { start["panel_seat"] = map[string]any{"vendor": "mistral"} }), "names no known vendor"},
			{ClassInterface, argv(), with(func(start map[string]any) { delete(start, "panel_seat") }), "names no known vendor"},
			{ClassInterface, argv(), with(func(start map[string]any) {
				start["panel_seat"] = map[string]any{"vendor": "google", "same_vendor": "no"}
			}), "no boolean"},
			{ClassInterface, argv("--resume", "sess-1"), seatStart(), "resumes a session"},
			// Its argv, checked in the start itself: another vendor's model, a route metered here.
			{ClassInterface, []string{"start", "rev-x", "--kind", "claude", "--model", "claude-opus-5-5", "--cwd", s.cwd}, seatStart(),
				"runs model 'claude-opus-5-5', of vendor anthropic: a seat runs only its vendor's routes"},
			{ClassInterface, []string{"start", "rev-x", "--kind", "pi", "--model", "openrouter/google/gemini-4-carbon", "--cwd", s.cwd}, seatStart(),
				"metered here: a panel seat takes only a subscription route"},
		} {
			out := s.seatThere(test.iface, test.argv, test.start)
			trailer := trailerOf(out)
			if _, said := trailer["created"]; out.code == 0 || !strings.Contains(out.stderr, test.words) || trailer == nil ||
				trailer["terminal"] != true || said || trailer["nonce"] != strings.Repeat("ab", 16) || s.peerRecord("rev-x") != nil {
				t.Errorf("%s: %v", test.words, out)
			}
		}
		// The seat's flag never travels as a word: refused as before, nothing made.
		if out := s.seatThere(ClassInterface, argv("--panel-vendor", "google"), seatStart()); out.code == 0 ||
			!strings.Contains(out.stderr, "names --panel-vendor: a forwarded seat travels in its envelope") || s.peerRecord("rev-x") != nil {
			t.Error(out)
		}
		// A whole seat starts; its same_vendor is the target's own, from the authors.
		out := s.seatThere(ClassInterface, argv(), seatStart())
		if record := s.peerRecord("rev-x"); out.code != 0 || seatJSON(record["panel_seat"]) != `{"same_vendor":false,"vendor":"google"}` ||
			seatJSON(record["route"]) != `{"index":2,"of":2,"panel_primary":2,"skipped":[]}` {
			t.Fatal(out, record)
		}
	})
}

// placedSeat starts a seat of vendor on branch feat/<name> in the clone here, placement on.
func (p *placed) placedSeat(name, vendor, authors string, extra ...string) laneRun {
	p.t.Helper()
	return p.lane([]string{"start", name, "--role", "review", "--author", authors, "--panel-vendor", vendor, "--cwd", p.here,
		"--wt-branch", "feat/" + name}, p.sealed(extra...)...)
}

// placedLines are the machines of the run's PLACEMENT lines, in order.
func placedLines(run laneRun) []string {
	var machines []string
	for _, found := range placementLine.FindAllStringSubmatch(run.stdout, -1) {
		machines = append(machines, found[2])
	}
	return machines
}

// A seat is placed as any review is (#650): with this machine too loaded, it runs on box2, its seat recorded there
// and in the pointer here; on a Rex host, the weighted order places the first seat here and the next one there.
func TestAPlacedPanelSeatGoesWhereAReviewGoes(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	t.Run("herdr", func(t *testing.T) {
		p := newPlaced(t, placementTable)
		p.health(false, healthJSON("arm64", 50, 1))
		os.WriteFile(p.base+"/config/loomux/routing.toml", []byte(seatChain), 0o644)
		done := p.placedSeat("rev-a", "anthropic", "anthropic")
		record := p.peerRecord("rev-a")
		if done.code != 0 || strings.Join(placedLines(done), ",") != "box2" || !strings.Contains(done.stdout, sameVendorSeat645) ||
			!strings.Contains(fileText(p.calls), "lane forwarded --interface 6") ||
			seatJSON(record["panel_seat"]) != `{"same_vendor":true,"vendor":"anthropic"}` ||
			seatJSON(p.pointer("rev-a")["panel_seat"]) != `{"same_vendor":true,"vendor":"anthropic"}` {
			t.Fatal(done, record)
		}
	})
	t.Run("rex", func(t *testing.T) {
		r, here, env := newPlacedRex(t)
		os.WriteFile(r.configHome+"/loomux/routing.toml", []byte(seatChain), 0o644)
		seat := func(name, vendor string) laneRun {
			return r.lane([]string{"start", name, "--role", "review", "--author", "anthropic", "--panel-vendor", vendor, "--cwd", here,
				"--wt-branch", "feat/" + name}, env...)
		}
		first := seat("rev-a", "anthropic")
		if machine, _ := placedOn(first); first.code != 0 || machine != "mac" ||
			seatJSON(readMap(t, r.lanes+"/rev-a/.meta/lane.json")["panel_seat"]) != `{"same_vendor":true,"vendor":"anthropic"}` {
			t.Fatal(first)
		}
		second := seat("rev-g", "google")
		if machine, _ := placedOn(second); second.code != 0 || machine != "box2" ||
			seatJSON(readMap(t, r.peerLanes+"/rev-g/.meta/lane.json")["panel_seat"]) != `{"same_vendor":false,"vendor":"google"}` ||
			seatJSON(readMap(t, r.lanes+"/rev-g/.meta/forward.json")["panel_seat"]) != `{"same_vendor":false,"vendor":"google"}` {
			t.Fatal(second)
		}
	})
}

// The old peer (the lane installed from main, from its transcripts) refuses a seat sent at ClassInterface (a seat is a
// role's start, #649) before it reads it: with --machine the start is refused with exit 69 naming the gap and the
// machine to sync, its pending pointer gone, nothing made there; a placed seat moves on (nothing ran there) and starts
// here. A start without a seat still reaches it at 3.
func TestAnOldPeerRefusesASeatUnreadAndAPlacedSeatStartsHere(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(seatChain, seatChain)
		old := installOldPeer(t, s.bin)
		s.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "old-peer"}, func() {
			refused := s.seat("rev-g", "google", "anthropic", old)
			if refused.code != 69 || !strings.Contains(refused.stderr, "box2 speaks forwarding interface 4, and a start with a "+
				"role (class review) needs 6 on both machines (role classes as verbs, #649): sync the mux component on box2") ||
				s.peerRecord("rev-g") != nil ||
				s.pointer("rev-g") != nil || exists(s.lanes+"/rev-g/.meta/forward-pending.json") {
				t.Error(refused)
			}
			plain := s.lane([]string{"start", "rev-y", "--kind", "claude", "--cwd", "/nonexistent/old-peer-cwd", "--machine", "box2"}, old)
			if plain.code != 1 || !strings.Contains(plain.stderr, "start on box2 failed (exit 1): /nonexistent/old-peer-cwd "+
				"is not a directory on this machine; nothing was created there") || !strings.Contains(s.wire(), "old-peer forwarded --interface 3") {
				t.Error(plain)
			}
		})
	})
	t.Run("herdr placed", func(t *testing.T) {
		p := newPlaced(t, placementTable)
		p.health(false, healthJSON("arm64", 50, 1))
		os.WriteFile(p.base+"/config/loomux/routing.toml", []byte(seatChain), 0o644)
		old := installOldPeer(t, p.bin)
		p.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "old-peer"}, func() {
			done := p.placedSeat("rev-g", "google", "anthropic", old)
			if done.code != 0 || strings.Join(placedLines(done), ",") != "box2,mac" ||
				!strings.Contains(done.stdout, "fallback: nothing was created on box2") || exists(p.peer+"/rev-g") ||
				seatJSON(readMap(t, p.lanes+"/rev-g/.meta/lane.json")["panel_seat"]) != `{"same_vendor":false,"vendor":"google"}` {
				t.Fatal(done)
			}
		})
	})
	t.Run("rex placed", func(t *testing.T) {
		r, here, env := newPlacedRex(t)
		os.WriteFile(r.configHome+"/loomux/routing.toml", []byte(seatChain+opsRoles), 0o644)
		if first := r.lane([]string{"start", "ops-a", "--role", "ops", "--cwd", here, "--wt-branch", "feat/ops-a"}, env...); first.code != 0 {
			t.Fatal(first) // this machine's share taken: the seat goes to box2 first
		}
		env = append(env, installOldPeer(t, r.bin))
		r.constants["mux_lane.forwarding.REMOTE_TOOL"] = "old-peer"
		done := r.lane([]string{"start", "rev-g", "--role", "review", "--author", "anthropic", "--panel-vendor", "google", "--cwd", here,
			"--wt-branch", "feat/rev-g"}, env...)
		if done.code != 0 || strings.Join(placedLines(done), ",") != "box2,mac" || exists(r.peerLanes+"/rev-g") ||
			seatJSON(readMap(t, r.lanes+"/rev-g/.meta/lane.json")["panel_seat"]) != `{"same_vendor":false,"vendor":"google"}` {
			t.Fatal(done)
		}
	})
}

// `lane version` says the interface and features of this machine's lane and, with --machine, of the saved machine's,
// from a read-only status forwarded at the oldest interface and bound to its own nonce: the old peers answer 4, no
// features, and 5, the panel seat (#649); an answer bound to no request of its own, or none, is no version.
func TestLaneVersionSaysEachMachinesInterfaceFromItsOwnAnswer(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		here := s.lane([]string{"version"})
		if here.code != 0 || here.stdout != "mac: forwarding interface 6; features: panel_seat, class_verbs\n" {
			t.Fatal(here)
		}
		for _, test := range []struct {
			tool, want string
			extra      []string
		}{
			{"lane", `{"machine": "box2", "interface": 6, "features": ["panel_seat", "class_verbs"]}`, nil},
			{"old-peer", `{"machine": "box2", "interface": 5, "features": ["panel_seat"]}`, []string{installOldPeerOf(t, s.bin, "oldpeer5")}},
			{"old-peer", `{"machine": "box2", "interface": 4, "features": []}`, []string{installOldPeer(t, s.bin)}},
		} {
			s.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": test.tool}, func() {
				there := s.lane([]string{"version", "--machine", "box2", "--json"}, test.extra...)
				if there.code != 0 || strings.TrimSpace(there.stdout) != test.want ||
					!strings.Contains(s.wire(), test.tool+" forwarded --interface "+strconv.Itoa(ForwardInterfaceFloor)) {
					t.Error(test.tool, there)
				}
			})
		}
		writeScript(t, s.bin+"/impostor", "#!/bin/sh\ncat > /dev/null\nprintf '\\036lane-forwarded {\"interface\": 9, \"code\": 0, "+
			"\"nonce\": \"ffffffffffffffffffffffffffffffff\"}\\n'\n")
		s.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "impostor"}, func() {
			if forged := s.lane([]string{"version", "--machine", "box2"}); forged.code == 0 || strings.Contains(forged.stdout, "9") ||
				!strings.Contains(forged.stderr, "ended without an answer") {
				t.Error("an answer bound to another request", forged)
			}
		})
	})
}

// aliasSeatChain is openai's one review entry, on an alias this machine declares (#644).
const aliasSeatChain = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openai-codex-alt/gpt-6.2-sol\"\n"

// A placed seat the target refuses terminally (its route metered there: box2 declares no such alias) is never tried
// on another machine, though this one could take it (#650's caller table: a terminal refusal never moves a start).
func TestAPlacedSeatRefusedTerminallyThereIsNeverTriedElsewhere(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	check := func(t *testing.T, done laneRun, lanes, peer string) {
		t.Helper()
		if done.code == 0 || strings.Join(placedLines(done), ",") != "box2" ||
			!strings.Contains(done.stderr, "metered here: a panel seat takes only a subscription route") ||
			!strings.Contains(done.stderr, "it is never tried on another machine") || exists(lanes+"/rev-o/.meta/lane.json") ||
			exists(lanes+"/rev-o/.meta/forward.json") || exists(lanes+"/rev-o/.meta/forward-pending.json") || exists(peer+"/rev-o/.meta/lane.json") {
			t.Fatal(done)
		}
	}
	t.Run("herdr", func(t *testing.T) {
		p := newPlaced(t, placementTable)
		p.health(false, healthJSON("arm64", 50, 1))
		peerConfig := p.base + "/peer-config"
		os.MkdirAll(peerConfig+"/loomux", 0o755)
		os.WriteFile(peerConfig+"/loomux/config.toml", []byte("backend = \"herdr\"\n"), 0o644)
		os.WriteFile(peerConfig+"/loomux/routing.toml", []byte(aliasForwardBare+aliasSeatChain), 0o644)
		os.WriteFile(p.base+"/config/loomux/routing.toml", []byte(aliasForwardBilling+aliasSeatChain), 0o644)
		check(t, p.placedSeat("rev-o", "openai", "anthropic", "FAKE_PEER_CONFIG="+peerConfig), p.lanes, p.peer)
	})
	t.Run("rex", func(t *testing.T) {
		r, here, env := newPlacedRex(t)
		writeScript(t, r.bin+"/zsh", strings.Replace(rexPeerZsh, "FAKE_ON_PEER=1", "FAKE_ON_PEER=1 SOURCES_ROOT=\"$FAKE_PEER_SOURCES\"", 1))
		peerConfig := r.tmp + "/peer-config"
		os.MkdirAll(peerConfig+"/loomux", 0o755)
		os.WriteFile(peerConfig+"/loomux/config.toml", []byte("backend = \"rex\"\n"), 0o644)
		os.WriteFile(peerConfig+"/loomux/routing.toml", []byte(aliasForwardBare+aliasSeatChain+opsRoles), 0o644)
		os.WriteFile(r.configHome+"/loomux/routing.toml", []byte(aliasForwardBilling+aliasSeatChain+opsRoles), 0o644)
		if first := r.lane([]string{"start", "ops-a", "--role", "ops", "--cwd", here, "--wt-branch", "feat/ops-a"}, env...); first.code != 0 {
			t.Fatal(first) // this machine's share taken: the seat goes to box2 first
		}
		check(t, r.lane([]string{"start", "rev-o", "--role", "review", "--author", "anthropic", "--panel-vendor", "openai", "--cwd", here,
			"--wt-branch", "feat/rev-o"}, append(env, "FAKE_PEER_CONFIG="+peerConfig)...), r.lanes, r.peerLanes)
	})
}

// anthropicPair is anthropic's two review entries: Claude, then Pi.
const anthropicPair = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"google-ai-ultra/claude-opus-5-5\"\n"

// A placed seat walks its vendor's routes on the machine that failed its login (#650): a failed login there moves it
// to that machine's next candidate, never to another machine while one is left; once every candidate's login failed
// there (nothing was made), it moves on and starts here from its first candidate.
func TestAPlacedSeatWalksItsVendorThereBeforeItMoves(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 50, 1))
	os.WriteFile(p.base+"/config/loomux/routing.toml", []byte(anthropicPair), 0o644)
	walked := p.placedSeat("rev-a", "anthropic", "google", "FAKE_PEER_LOGGED_OUT=1")
	if record := p.peerRecord("rev-a"); walked.code != 0 || strings.Join(placedLines(walked), ",") != "box2" ||
		!strings.Contains(walked.stdout, "FALLBACK within anthropic") || record["model"] != "google-ai-ultra/claude-opus-5-5" {
		t.Fatal(walked, record)
	}
	moved := p.placedSeat("rev-b", "anthropic", "google", "FAKE_PEER_LOGGED_OUT=1", "FAKE_PEER_PI_LOGGED_OUT=1")
	record := readMap(t, p.lanes+"/rev-b/.meta/lane.json")
	if moved.code != 0 || strings.Join(placedLines(moved), ",") != "box2,mac" || !strings.Contains(moved.stdout, "fallback: nothing was "+
		"created on box2") || record["model"] != "claude-opus-5-5" || exists(p.peer+"/rev-b/.meta/lane.json") {
		t.Fatal(moved, record)
	}
}

// An attempt that touched anything there (its harness came up on its quota after the worktree was made) keeps every
// later attempt of the walk there: a later one refused before it made anything never moves the start (#650).
func TestAPlacedSeatThatTouchedItsMachineNeverMoves(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 50, 1))
	os.WriteFile(p.base+"/config/loomux/routing.toml", []byte(anthropicPair), 0o644)
	done := p.placedSeat("rev-q", "anthropic", "google", "FAKE_RESTARTS=1", "FAKE_BANNER=⎿ Usage limit reached",
		"FAKE_BANNER_KIND=claude", "FAKE_PEER_PI_LOGGED_OUT=1")
	if done.code == 0 || strings.Join(placedLines(done), ",") != "box2" || exists(p.lanes+"/rev-q/.meta/lane.json") ||
		!strings.Contains(done.stdout+done.stderr, "Usage limit reached") {
		t.Fatal(done)
	}
}

// refusingTarget is a saved machine's lane that refuses every start as an invalid envelope, bound to its request and
// saying created: false, as a target older than #650 does; any other command is the real lane's.
const refusingTarget = "#!/bin/sh\nline=$(cat)\ncase \"$line\" in\n*'\"argv\": [\"start\"'*)\n" +
	"  nonce=$(printf '%s\\n' \"$line\" | sed -n 's/^{\"interface\": [0-9]*, \"nonce\": \"\\([0-9a-f]*\\)\".*/\\1/p')\n" +
	"  echo 'lane forwarded: invalid envelope: a test; nothing was done here' >&2\n" +
	"  printf '\\036lane-forwarded {\"interface\": 4, \"error\": \"envelope\", \"message\": \"invalid envelope\", \"created\": false, " +
	"\"nonce\": \"%s\"}\\n' \"$nonce\"\n  exit 2 ;;\nesac\nprintf '%s\\n' \"$line\" | exec lane \"$@\"\n"

// An envelope refusal is terminal for a placed start whatever created says (#650): the start is never tried on
// another machine, though this one could take it.
func TestAPlacedStartRefusedAsAnInvalidEnvelopeNeverMoves(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	check := func(t *testing.T, done laneRun, lanes string) {
		t.Helper()
		if done.code == 0 || strings.Join(placedLines(done), ",") != "box2" || !strings.Contains(done.stderr, "start on box2 refused "+
			"(exit 2): ") || !strings.Contains(done.stderr, "it is never tried on another machine") ||
			exists(lanes+"/pl-e/.meta/lane.json") || exists(lanes+"/pl-e/.meta/forward-pending.json") {
			t.Fatal(done)
		}
	}
	t.Run("herdr", func(t *testing.T) {
		p := newPlaced(t, placementTable)
		p.health(false, healthJSON("arm64", 50, 1))
		writeScript(t, p.bin+"/refusing-lane", refusingTarget)
		p.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "refusing-lane"}, func() {
			check(t, p.start("pl-e", "feat/pl-e"), p.lanes)
		})
	})
	t.Run("rex", func(t *testing.T) {
		r, here, env := newPlacedRex(t)
		if first := r.lane([]string{"start", "ops-a", "--role", "ops", "--cwd", here, "--wt-branch", "feat/ops-a"}, env...); first.code != 0 {
			t.Fatal(first) // this machine's share taken: the next start goes to box2 first
		}
		writeScript(t, r.bin+"/refusing-lane", refusingTarget)
		r.constants["mux_lane.forwarding.REMOTE_TOOL"] = "refusing-lane"
		check(t, r.lane([]string{"start", "pl-e", "--role", "ops", "--cwd", here, "--wt-branch", "feat/pl-e"}, env...), r.lanes)
	})
}

// touchingTarget is a saved machine's lane older than #651 (no checkout intent in its answers): its first start comes
// up on a quota error after it made the worktree (no created: false), every later one is refused at its login before
// anything is made (created: false); any other command is the real lane's. $TOUCHED_MARK counts the starts.
const touchingTarget = "#!/bin/sh\nline=$(cat)\ncase \"$line\" in\n*'\"argv\": [\"start\"'*)\n" +
	"  nonce=$(printf '%s\\n' \"$line\" | sed -n 's/^{\"interface\": [0-9]*, \"nonce\": \"\\([0-9a-f]*\\)\".*/\\1/p')\n" +
	"  if [ ! -e \"$TOUCHED_MARK\" ]; then : > \"$TOUCHED_MARK\"\n" +
	"    echo 'lane start: came up on its quota error: rolled back, its worktree is kept' >&2\n" +
	"    printf '\\036lane-forwarded {\"interface\": 4, \"code\": 1, \"startup_quota\": \"window\", \"records\": {}, \"quota\": [], " +
	"\"nonce\": \"%s\"}\\n' \"$nonce\"\n  else\n    echo 'lane start: not logged in' >&2\n" +
	"    printf '\\036lane-forwarded {\"interface\": 4, \"code\": 1, \"created\": false, \"login_failed\": true, \"records\": {}, " +
	"\"quota\": [], \"nonce\": \"%s\"}\\n' \"$nonce\"\n  fi\n  exit 1 ;;\nesac\nprintf '%s\\n' \"$line\" | exec lane \"$@\"\n"

// A target that does not report what an earlier attempt left there: the caller remembers it (#650), so a later
// attempt of the walk refused before it made anything never moves the start to another machine.
func TestAPlacedSeatRemembersATouchAnOlderTargetDoesNotReport(t *testing.T) {
	osTest(t, "the forwarding and placement process fixtures of both backends")
	check := func(t *testing.T, done laneRun, lanes string) {
		t.Helper()
		if done.code == 0 || strings.Join(placedLines(done), ",") != "box2" || !strings.Contains(done.stderr, "not logged in") ||
			exists(lanes+"/rev-q/.meta/lane.json") || strings.Contains(done.stdout, "fallback: nothing was created") {
			t.Fatal(done)
		}
	}
	t.Run("herdr", func(t *testing.T) {
		p := newPlaced(t, placementTable)
		p.health(false, healthJSON("arm64", 50, 1))
		os.WriteFile(p.base+"/config/loomux/routing.toml", []byte(anthropicPair), 0o644)
		writeScript(t, p.bin+"/touching-lane", touchingTarget)
		p.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "touching-lane"}, func() {
			check(t, p.placedSeat("rev-q", "anthropic", "google", "TOUCHED_MARK="+p.base+"/touched"), p.lanes)
		})
	})
	t.Run("rex", func(t *testing.T) {
		r, here, env := newPlacedRex(t)
		// a google entry too: the ops table's Claude writer needs a review route of another vendor
		os.WriteFile(r.configHome+"/loomux/routing.toml", []byte(anthropicPair+"\n[[roles.review.routes]]\nkind = \"pi\"\n"+
			"model = \"google-ai-ultra/gemini-4-neon\"\n"+opsRoles), 0o644)
		if first := r.lane([]string{"start", "ops-a", "--role", "ops", "--cwd", here, "--wt-branch", "feat/ops-a"}, env...); first.code != 0 {
			t.Fatal(first) // this machine's share taken: the seat goes to box2 first
		}
		writeScript(t, r.bin+"/touching-lane", touchingTarget)
		r.constants["mux_lane.forwarding.REMOTE_TOOL"] = "touching-lane"
		check(t, r.lane([]string{"start", "rev-q", "--role", "review", "--author", "google", "--panel-vendor", "anthropic", "--cwd", here,
			"--wt-branch", "feat/rev-q"}, append(env, "TOUCHED_MARK="+r.tmp+"/touched")...), r.lanes)
	})
}
