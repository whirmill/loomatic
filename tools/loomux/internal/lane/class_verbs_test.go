package lane

// #649: role classes as verbs, in one cutover. A table's class "coordinator" is refused with its fix; without a table
// the roles are the protected ones; a start records, logs and forwards its class as a verb; a live record naming the
// old spelling has no class, and status says why; history (archives, pending pointers, the usage log) is read as it was
// written. Across machines every start carrying a role needs ClassInterface on both (the old peer of interface 5 from
// its recorded transcripts, and an older caller's envelope), while a roleless start and a status keep their floors.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// devTable is one write role and the protected coordinator role, routed.
const devTable = "[roles.dev]\nclass = \"write\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\neffort = \"high\"\n\n" +
	"[roles.coordinator]\nclass = \"coordinate\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\neffort = \"high\"\n"

// A table naming class "coordinator" is refused where it is read, naming the file, the role and the fix; so is a
// role with no class, chain-only ones included.
func TestATableOfTheClassBeforeTheVerbsIsRefusedWithItsFix(t *testing.T) {
	l := newLifecycle(t)
	path := l.base + "/config/loomux/routing.toml"
	table := l.routing("[roles.lead]\nclass = \"coordinator\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n", true)
	want := path + ": [roles.lead]: class \"coordinator\" is now \"coordinate\" (#649): set class = \"coordinate\" in " +
		"[roles.lead]"
	if shown := l.lane([]string{"route", "--json"}, table); shown.code != 1 || shown.stdout != "" ||
		!strings.Contains(shown.stderr, want) {
		t.Error(shown)
	}
	l.refusedBefore(t, l.start("lead-a", []string{"--role", "lead", "--cwd", l.cwd}, table), want, "lead-a")
	chain := l.routing("[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n", true)
	if shown := l.lane([]string{"route", "--json"}, chain); shown.code != 1 || !strings.Contains(shown.stderr,
		path+": [roles.review]: role review has no class: add class = \"review\"") {
		t.Error(shown)
	}
}

// Without a table the roles are the protected ones: writer and ops are no longer built in.
func TestWithoutATableTheRolesAreTheProtectedOnes(t *testing.T) {
	l := newLifecycle(t)
	none := l.routing("", false)
	path := l.base + "/config/loomux/routing.toml"
	l.refusedBefore(t, l.start("wr-z", []string{"--role", "writer", "--kind", "claude", "--model", "claude-opus-5-5",
		"--effort", "high", "--cwd", l.cwd}, none), "unknown role 'writer': without a routing table ("+path+
		" does not exist) the roles are the built-in coordinator, review, advisor", "wr-z")
	summary := l.lane([]string{"route", "--summary"}, none)
	if summary.code != 0 || !strings.Contains(summary.stdout, "coordinate:\n  coordinator (coordinate): explicit-only") ||
		!strings.Contains(summary.stdout, "advise:\n  advisor (advise): explicit-only") ||
		strings.Contains(summary.stdout, "writer") || strings.Contains(summary.stdout, "ops") {
		t.Error(summary)
	}
}

// A start records its class as a verb and logs it in its usage row (additive: a roleless start's row has none); a
// usage log written before keeps its bytes.
func TestAStartRecordsAndLogsItsClassAsAVerb(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(devTable, true)
	log := l.lanes() + "/events.jsonl"
	old := `{"v": 1, "ts": "2026-12-30T10:00:00.000Z", "machine": "mac", "ev": "start", "target": "sub-old", ` +
		`"kind": "claude", "role": "coordinator", "generation": "g-old"}` + "\n"
	os.MkdirAll(l.lanes(), 0o755)
	os.WriteFile(log, []byte(old), 0o644)
	for _, start := range [][]string{
		{"sub-a", "--role", "coordinator", "--cwd", l.cwd},
		{"dev-a", "--role", "dev", "--cwd", l.cwd},
		{"plain-a", "--kind", "claude", "--cwd", l.cwd},
	} {
		if done := l.start(start[0], start[1:], table); done.code != 0 {
			t.Fatal(done)
		}
	}
	if record := l.record("sub-a"); record["role_class"] != ClassCoordinate || record["orchestrate"] != true {
		t.Fatal(record)
	}
	if !strings.HasPrefix(fileText(log), old) {
		t.Error("the usage log written before lost its bytes")
	}
	for lane, class := range map[string]any{"sub-a": "coordinate", "dev-a": "write", "plain-a": nil} {
		rows := usageRowsOf(l.lanes(), lane)
		if len(rows) == 0 || rows[0].Value("ev") != "start" || rows[0].Value("role_class") != class ||
			class == nil && rows[0].Has("role_class") {
			t.Error(lane, rows)
		}
	}
}

// A live record whose role_class is the spelling before the verbs has no class: status shows none and says why,
// reporting only; the same record with the verb is a coordinator lane's.
func TestAStatusRowOfALegacyRecordShowsNoClassAndSaysWhy(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(devTable, true)
	if done := l.start("sub-a", []string{"--role", "coordinator", "--cwd", l.cwd}, table); done.code != 0 {
		t.Fatal(done)
	}
	row := statusRow(t, l.lane([]string{"status", "--json"}, table).stdout, "sub-a")
	if row["class"] != ClassCoordinate || strings.Contains(seatJSON(row["warnings"]), "#649") {
		t.Fatal(row)
	}
	record := l.record("sub-a")
	record["role_class"] = LegacyCoordinatorClass
	writeLaneJSON(t, l.lanes()+"/sub-a/.meta/lane.json", record)
	shown := l.lane([]string{"status", "--json"}, table)
	row = statusRow(t, shown.stdout, "sub-a")
	if shown.code != 0 || row["class"] != nil || !strings.Contains(seatJSON(row["warnings"]),
		"role_class 'coordinator' is the spelling before #649 of coordinate: it grants no class here") {
		t.Fatal(shown)
	}
}

// History is read as it was written: an archive and a pending pointer of the spelling before the verbs keep their
// bytes, an author lookup and a closed lane's check read the archive, and a pending pointer still blocks a --for.
func TestHistoryOfTheClassBeforeTheVerbsIsReadAsItWasWritten(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	lanes := state + "/lane"
	archived := lanes + "/.archive/sub-old-g1/.meta/lane.json"
	old := `{"pane_id": "w1:p5", "generation": "g1", "role": "coordinator", "role_class": "coordinator", ` +
		`"orchestrate": true, "depth": 1, "kind": "claude", "model": "claude-opus-5-5"}`
	os.MkdirAll(filepath.Dir(archived), 0o755)
	os.WriteFile(archived, []byte(old), 0o600)
	vendors, _, err := ResolveAuthors([]string{"sub-old"}, nil)
	if err != nil || strings.Join(vendors, ",") != VendorAnthropic || !closedHere("sub-old") {
		t.Fatal(vendors, err)
	}
	if err := WritePending("dev-old", Target{Label: "box2"}, "n1", "", "/work", ""); err != nil {
		t.Fatal(err)
	}
	pending := PendingPointer("dev-old")
	if _, _, err := ResolveAuthors([]string{"dev-old"}, nil); pending == nil ||
		!strings.Contains(errText(err), "--for dev-old: its start forwarded to box2 is still pending") {
		t.Error(pending, err)
	}
	if fileText(archived) != old {
		t.Error("the archive changed")
	}
}

// classDev starts role dev on box2.
func (s *seatSide) classDev(name string, extra ...string) laneRun {
	s.t.Helper()
	return s.lane([]string{"start", name, "--role", "dev", "--cwd", s.cwd, "--machine", "box2"}, extra...)
}

// A start carrying a role to a machine below ClassInterface (the old peer of interface 5, main before #649) is refused
// with exit 69 naming the gap and the machine to sync, sent once at ClassInterface and never again at an older one;
// a roleless start still reaches it at its floor, and a status at its own.
func TestARoleStartToAMachineBelowTheClassInterfaceIsRefusedNamingTheGap(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(devTable, devTable)
		old := installOldPeerOf(t, s.bin, "oldpeer5")
		s.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "old-peer"}, func() {
			for _, test := range []struct {
				name, class string
				flags       []string
			}{
				{"dev-y", "write", nil},
				{"sub-y", "coordinate", nil},
			} {
				before := strings.Count(s.wire(), "old-peer forwarded --interface ")
				var refused laneRun
				if test.name == "dev-y" {
					refused = s.classDev(test.name, old)
				} else {
					refused = s.lane([]string{"start", test.name, "--role", "coordinator", "--cwd", s.cwd, "--machine",
						"box2"}, old)
				}
				wire := s.wire()
				if refused.code != 69 || !strings.Contains(refused.stderr, "box2 speaks forwarding interface 5, and a start "+
					"with a role (class "+test.class+") needs 6 on both machines (role classes as verbs, #649): sync the "+
					"mux component on box2") || !strings.Contains(refused.stderr, "nothing was started there") ||
					strings.Contains(refused.stderr, "no transcript") ||
					strings.Count(wire, "old-peer forwarded --interface ")-before != 1 ||
					!strings.Contains(wire, "old-peer forwarded --interface "+strconv.Itoa(ClassInterface)) ||
					s.pointer(test.name) != nil || exists(s.lanes+"/"+test.name+"/.meta/forward-pending.json") {
					t.Error(test.name, refused, wire)
				}
			}
			if strings.Contains(s.wire(), "old-peer forwarded --interface 3") {
				t.Error("a role start was sent again at an older interface")
			}
			plain := s.lane([]string{"start", "plain-y", "--kind", "claude", "--cwd", s.cwd, "--machine", "box2"}, old)
			if plain.code == 69 || !strings.Contains(plain.stderr, "is not a directory on this machine") ||
				!strings.Contains(s.wire(), "old-peer forwarded --interface 3") {
				t.Error("a roleless start stopped reaching the old peer at its floor", plain)
			}
			if shown := s.lane([]string{"version", "--machine", "box2", "--json"}, old); shown.code != 0 ||
				!strings.Contains(shown.stdout, `"interface": 5`) || !strings.Contains(s.wire(), "old-peer forwarded --interface 2") {
				t.Error("a status stopped reaching the old peer at its floor", shown)
			}
		})
	})
}

// oldCallerStart is the start object main before #649 sends for role (its class as that version names it).
func oldCallerStart(role, class any) map[string]any {
	return map[string]any{"role": role, "role_class": class, "trust": map[string]any{}, "taken": nil, "routed": nil,
		"explicit": []any{}}
}

// An older caller's start carrying a role is refused here before anything, as an interface gap naming the number it
// needs (so that caller names the machine to sync), whatever its class; its roleless start is served at its floor; a
// start at ClassInterface naming the class before the verbs is refused, and the verb starts.
func TestAnOlderCallersRoleStartIsRefusedBeforeAnythingHere(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(devTable, devTable)
		argv := func(name string) []string {
			return []string{"start", name, "--kind", "claude", "--model", "claude-opus-5-5", "--effort", "high", "--cwd", s.cwd}
		}
		for _, test := range []struct {
			iface       int
			role, class any
		}{
			{3, "coordinator", "coordinator"}, {4, "coordinator", "coordinator"}, {5, "coordinator", "coordinator"},
			{3, "dev", "write"}, {5, "dev", "write"}, {5, "coordinator", "coordinate"},
		} {
			out := s.seatThere(test.iface, argv("role-y"), oldCallerStart(test.role, test.class))
			trailer := trailerOf(out)
			if out.code == 0 || trailer == nil || trailer["error"] != "interface" || trailer["theirs"] != float64(ClassInterface) ||
				!strings.Contains(out.stderr, "(a start with a role needs 6 on both machines: role classes as verbs, #649)") ||
				s.peerRecord("role-y") != nil {
				t.Errorf("%d %v %v: %v", test.iface, test.role, test.class, out)
			}
		}
		// A class without a role, the role null or absent, at every interface: forged, refused before anything is done
		// (terminal: no created false, so no caller moves it elsewhere), never a roleless start that drops its class.
		absent := oldCallerStart(nil, "write")
		delete(absent, "role")
		for index, test := range []struct {
			iface int
			start map[string]any
			hint  string
		}{
			{ClassInterface, oldCallerStart(nil, "write"), ""}, {ClassInterface, absent, ""},
			{ClassInterface, oldCallerStart(nil, "coordinator"), "class 'coordinator' is the spelling before #649"},
			{ClassInterface, oldCallerStart(nil, 1), ""}, {5, oldCallerStart(nil, "write"), ""}, {5, absent, ""},
			{3, oldCallerStart(nil, "coordinate"), ""}, {4, oldCallerStart(nil, "coordinator"), "spelling before #649"},
		} {
			name := "bare-" + strconv.Itoa(index)
			out := s.seatThere(test.iface, argv(name), test.start)
			trailer := trailerOf(out)
			if out.code == 0 || trailer == nil || trailer["terminal"] != true || trailer["created"] != nil ||
				!strings.Contains(out.stderr, "without a role (a class comes only with its role; a roleless start's class "+
					"is null)") || !strings.Contains(out.stderr, test.hint) || s.peerRecord(name) != nil {
				t.Errorf("%d %v: %v", test.iface, test.start, out)
			}
		}
		if out := s.seatThere(3, argv("plain-y"), oldCallerStart(nil, nil)); out.code != 0 || s.peerRecord("plain-y") == nil ||
			s.peerRecord("plain-y")["role"] != nil {
			t.Error("an older caller's roleless start is no longer served", out)
		}
		legacy := s.seatThere(ClassInterface, argv("sub-y"), oldCallerStart("coordinator", "coordinator"))
		if legacy.code == 0 || !strings.Contains(legacy.stderr, "class 'coordinator' is the spelling before #649 of "+
			"coordinate") || s.peerRecord("sub-y") != nil {
			t.Error(legacy)
		}
		if out := s.seatThere(ClassInterface, argv("dev-y"), oldCallerStart("dev", "write")); out.code != 0 ||
			s.peerRecord("dev-y")["role_class"] != ClassWrite {
			t.Error(out)
		}
	})
}

// A colocated upgraded pair: a role start goes at ClassInterface, and both records, the pointer, the usage row there
// and status here carry its class as a verb.
func TestAnUpgradedPairCarriesTheClassAsAVerb(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(devTable, devTable)
		for _, start := range [][]string{
			{"start", "dev-a", "--role", "dev", "--cwd", s.cwd, "--machine", "box2"},
			{"start", "sub-a", "--role", "coordinator", "--cwd", s.cwd, "--machine", "box2"},
		} {
			if done := s.lane(start); done.code != 0 {
				t.Fatal(done)
			}
		}
		if !strings.Contains(s.wire(), "lane forwarded --interface "+strconv.Itoa(ClassInterface)) {
			t.Error(s.wire())
		}
		shown := s.lane([]string{"status", "--json"})
		for lane, class := range map[string]string{"dev-a": "write", "sub-a": "coordinate"} {
			record, pointer := s.peerRecord(lane), s.pointer(lane)
			rows := usageRowsOf(s.peerLanes, lane)
			if record["role_class"] != class || pointer["role_class"] != class || len(rows) == 0 ||
				rows[0].Value("role_class") != class || statusRow(t, shown.stdout, lane)["class"] != class {
				t.Error(lane, record, pointer, rows, shown)
			}
		}
	})
}

// A reroute of a role lane on a machine below ClassInterface is refused before its close (#649): its restart there
// would be refused after it.
func TestARerouteOfARoleLaneOnAnOlderMachineIsRefusedBeforeTheClose(t *testing.T) {
	record := jsonvalue.NewObject("role", "dev", "role_class", "write")
	// remotePreflight's check on the probed interface, as the reroute runs it.
	for _, test := range []struct {
		iface int64
		known bool
		words string
	}{
		{5, true, "speaks forwarding interface 5"},
		{0, false, "names no forwarding interface"},
	} {
		err := roleRerouteGap("dev-a", record, "box2", test.iface, test.known)
		if lane := asLane(err); lane == nil || lane.Code != 69 || !strings.Contains(lane.Message, "dev-a has role dev, "+
			"whose restart needs forwarding interface 6 on box2 (role classes as verbs, #649), which "+test.words) {
			t.Error(test, err)
		}
	}
	if err := roleRerouteGap("dev-a", record, "box2", int64(ClassInterface), true); err != nil {
		t.Error(err)
	}
	if err := roleRerouteGap("plain-a", jsonvalue.NewObject("role", nil), "box2", 5, true); err != nil {
		t.Error(err)
	}
}

// The same end to end (#649): a role lane on box2, whose machine is then the old peer of interface 5, is refused
// before its close with exit 69 naming the gap; one status crossed, the lane there and its pointer are as they were.
func TestARerouteOfARoleLaneOnAnOlderMachineIsRefusedEndToEnd(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(devTable, devTable)
		if started := s.classDev("dev-a"); started.code != 0 {
			t.Fatal(started)
		}
		record, pointer := seatJSON(s.peerRecord("dev-a")), seatJSON(s.pointer("dev-a"))
		old := installOldPeerOf(t, s.bin, "oldpeer5")
		s.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "old-peer"}, func() {
			refused := s.lane([]string{"reroute", "dev-a", "--reason", "a test"}, old, "FAKE_RESTARTS=1")
			if refused.code != 69 || !strings.Contains(refused.stderr, "dev-a has role dev, whose restart needs "+
				"forwarding interface 6 on box2 (role classes as verbs, #649), which speaks forwarding interface 5") ||
				!strings.Contains(refused.stderr, "nothing was done") || strings.Contains(refused.stderr, "no transcript") ||
				!strings.Contains(s.wire(), "old-peer forwarded --interface 2") ||
				seatJSON(s.peerRecord("dev-a")) != record || seatJSON(s.pointer("dev-a")) != pointer {
				t.Fatal(refused, s.wire())
			}
		})
	})
}

// A reroute of a lane whose record names a class no live read takes (the spelling before the verbs, or no class of
// its role) is refused before its close (#649): its bound class is unknown, so it is closed and started again.
func TestARerouteOfALaneOfALegacyOrInvalidClassIsRefusedBeforeTheClose(t *testing.T) {
	osTest(t, "the lifecycle process fixture, one per class")
	for _, test := range []struct{ class, words string }{
		{LegacyCoordinatorClass, "its record's role_class 'coordinator' is the spelling before #649 of coordinate"},
		{"bogus", "its record's role_class 'bogus' is no class of role 'review'"},
		{"write", "its record's role_class 'write' is no class of role 'review'"},
	} {
		r := newRerouteHerdr(t)
		r.briefed("rev-l", []string{"--read-only"})
		r.failOnQuota("rev-l")
		record := r.record("rev-l")
		record["role_class"] = test.class
		writeLaneJSON(t, r.lanes()+"/rev-l/.meta/lane.json", record)
		refused := r.reroute([]string{"rev-l"})
		if refused.code != 1 || !strings.Contains(refused.stderr, "rev-l: "+test.words) ||
			!strings.Contains(refused.stderr, "so a reroute cannot keep the class it started as: close it and start it "+
				"again (lane close rev-l, then lane start --role); nothing was done") ||
			len(r.callsOf("pane close")) != 0 || r.record("rev-l")["generation"] != record["generation"] {
			t.Error(test.class, refused)
		}
	}
	r := newRerouteHerdr(t) // its class as a verb: rerouted
	r.briefed("rev-v", []string{"--read-only"})
	r.failOnQuota("rev-v")
	if done := r.reroute([]string{"rev-v"}); done.code != 0 {
		t.Error(done)
	}
}
