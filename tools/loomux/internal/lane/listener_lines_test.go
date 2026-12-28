package lane

// #597: `lane start` says, for every harness, how its caller hears of the lane's events: the line of a harness lane keeps
// no listener for (Pi's extension, Claude Code's hook, an embedded Codex) and the wait to arm when nothing tells it.

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

var listenerLine = regexp.MustCompile(`(?m)^\w+ listener: .*$`)

func TestAStartSaysTheListenerOfEveryHarnessAndTheWaitWithoutOne(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, own := e.logins(), int64(os.Getpid())
		e.ps.setRow(own, &processRow{7001, 0, 0, 1000, "lane start"})
		e.ps.setRow(7001, &processRow{7002, 0, 0, 990, "/bin/bash -c lane start"})
		piRow, codexRow := &processRow{4242, 0, 0, 900, "pi"}, &processRow{4242, 0, 0, 900, "codex --no-daemon"}
		for index, item := range []struct {
			name   string
			caller func()
			says   string // "" for no line
		}{
			{"a caller of no harness", func() {}, ""},
			{"a Pi whose extension listens next", func() { t.Setenv(piListener, "7002:900") },
				"pi listener: extension (it follows lane-%d once this command ends): a message per event, arm nothing; send " +
					"with the lane_wait tool"},
			{"a variable of a Pi that ended", func() { t.Setenv(piListener, "7009:900") }, ""},
			{"a Claude Code with the hook", func() { claudeCaller(t, e, stopEntries(localEntry, rewakeEntry)) },
				"claude listener: hook (the managed lane rewake --claude wakes you with your lanes' events from each turn's " +
					"end): arm nothing; the hook says so if it cannot wait"},
			{"a Claude Code without it", func() { claudeCaller(t, e, stopEntries(guardEntry)) },
				"claude listener: none (no managed rewake hook at turn end in your Claude Code settings): arm one lane watch " +
					"--mine as its own run_in_background command, again after each event"},
			{"a thread's variable, with no Codex above", func() { t.Setenv("CODEX_THREAD_ID", "t-1") }, ""},
			{"an embedded Codex", func() { t.Setenv("CODEX_THREAD_ID", "t-1"); e.ps.setRow(7002, codexRow) },
				"codex listener: none (an embedded Codex, which codex queue never reaches): a lane wait per event; it " +
					"detaches and notifies instead of waking you, and your next wait returns that outcome"},
		} {
			for _, name := range []string{"CLAUDECODE", piListener, "CODEX_THREAD_ID", agyConversation} {
				unsetenv(t, name)
			}
			e.ps.setRow(7002, piRow)
			item.caller()
			code, out, errs := e.start(checks, fmt.Sprint("lane-", index), "--kind", "claude")
			said, want := listenerLine.FindAllString(out, -1), []string{}
			if item.says != "" {
				want = []string{strings.ReplaceAll(item.says, "%d", fmt.Sprint(index))}
			}
			if code != 0 || fmt.Sprint(said) != fmt.Sprint(want) {
				t.Errorf("%s: %d: said %q, want %q\n%s%s", item.name, code, said, want, out, errs)
			}
		}
	})
}

// The lines a start's command decides from what is not of the start itself: a lane its caller's Pi does not follow, a
// Claude Code outside Rex and Herdr, a command another machine forwarded here.
func TestTheUnkeptListenerLineOfEachCaller(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		own := int64(os.Getpid())
		for _, name := range []string{"CLAUDECODE", piListener, "CODEX_THREAD_ID", agyConversation} {
			unsetenv(t, name)
		}
		e.lane("lane-a", "idle")
		e.lane("lane-o", "idle")
		e.updateStart("lane-o", func(data *jsonvalue.Object) { data.Set("coordinator", "w7:p7") })
		e.ps.setRow(own, &processRow{7001, 0, 0, 1000, "lane start lane-o"})
		e.ps.setRow(7001, &processRow{7002, 0, 0, 990, "/bin/bash -c lane start lane-o"})
		e.ps.setRow(7002, &processRow{4242, 0, 0, 900, "pi"})
		LauncherBackend = e.name
		t.Setenv(piListener, "7002:900")
		if line := unkeptListener("lane-o"); line != "pi listener: none follows lane-o: the lane_wait tool sends to it and "+
			"waits; re-arm only a lane_wait that says so" {
			t.Errorf("another coordinator's lane: %q", line)
		}
		if line := unkeptListener("lane-a"); !strings.HasPrefix(line, "pi listener: extension (it follows lane-a ") {
			t.Errorf("its own lane: %q", line)
		}
		unsetenv(t, piListener)
		claudeCaller(t, e, stopEntries(rewakeEntry))
		if line := unkeptListener("lane-a"); !strings.HasPrefix(line, "claude listener: hook (") {
			t.Errorf("a Claude Code with the hook: %q", line)
		}
		t.Setenv("REX_BLOCK", "")
		t.Setenv("HERDR_ENV", "")
		if line := unkeptListener("lane-a"); line != "claude listener: none (outside Rex and Herdr its hook waits for "+
			"nothing): arm one lane watch --mine as its own run_in_background command, again after each event" {
			t.Errorf("outside Rex and Herdr: %q", line)
		}
		t.Setenv(agyConversation, "c-1") // a Claude Code that agy started: agy's own line
		if line := unkeptListener("lane-a"); line != "" {
			t.Errorf("below agy: %q", line)
		}
		unsetenv(t, agyConversation)
		Forwarded = &Envelope{}
		defer func() { Forwarded = nil }()
		if line := unkeptListener("lane-a"); line != "" {
			t.Errorf("forwarded: %q", line)
		}
	})
}

// `lane help wakers` is the whole table: by harness, every state a start's line says and what to arm for it.
func TestTheWakersTableNamesEveryStateAStartSays(t *testing.T) {
	l := newLifecycle(t)
	shown := strings.Join(strings.Fields(l.lane([]string{"help", "wakers"}).stdout), " ")
	for _, want := range []string{"`lane start` prints your harness's line, `<harness> listener: <state>`",
		"Claude Code `hook`: the managed hook", "Only if it asks: `lane watch --mine` once, as a run_in_background command",
		"`none` (no hook): that watch, again after each event",
		"Pi `extension`: its listener, a message per event, no re-arm",
		"does not follow (`none follows`): re-arm only a lane_wait that says so",
		"Antigravity `started` or `alive`: a message per event, no re-arm. `none`: `lane watch --mine --foreground` in an async run_command",
		"Codex `started` or `alive`: every event queued in the thread, no re-arm. `none`: a wait per event",
		"Embedded: it notifies instead, and the next wait returns that outcome"} {
		if !strings.Contains(shown, want) {
			t.Errorf("lacks %q:\n%s", want, shown)
		}
	}
}
