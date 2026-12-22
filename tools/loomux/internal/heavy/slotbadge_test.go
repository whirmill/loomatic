package heavy

// #147: while the command runs in a slot, the caller's pane shows the slot it holds ("heavy: slot N/M") beside it,
// through the provider's sidebar status as the queued wait does; set once the slot is taken, cleared when it is
// released on every exit path, and never by a nested lane-heavy (it runs in the outer one's slot).

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// inBothTerminals sets the fixture's environment in this process (never reniced) with a Rex block and a live Herdr pane.
func inBothTerminals(t *testing.T, h *heavyCase) {
	env, err := gokit.Constants(h.env, map[string]any{"mux_heavy.NICE": 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	os.Unsetenv(SlotEnv)
	t.Setenv("REX_BLOCK", "block:01")
	t.Setenv("HERDR_PANE_ID", "w1:p2")
	t.Setenv("HERDR_SOCKET_PATH", "/s")
	t.Setenv("HERDR_ENV", "")
}

func TestTheSlotHeldIsShownBesideEachTerminalAndClearedOnEveryExit(t *testing.T) {
	for _, c := range []struct {
		name    string
		command []string
		code    int
	}{
		{"exit 0", []string{"true"}, 0},
		{"exit 3", []string{"sh", "-c", "exit 3"}, 3},
		{"crash signal", []string{"sh", "-c", "kill -SEGV $$"}, 128 + int(syscall.SIGSEGV)},
		{"not found", []string{filepath.Join(t.TempDir(), "no-such-command")}, 127},
		{"cannot run", []string{notExecutable(t)}, 126},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHeavy(t)
			inBothTerminals(t, h)
			built := map[string]*fakes.Provider{}
			d := Deps{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Provider: func(name string) provider.Provider {
				if built[name] == nil {
					built[name] = fakes.New()
				}
				return built[name]
			}}
			atRelease := map[string]int{} // the reports each terminal had when the slot was released
			original := closeSlot
			closeSlot = func(fd int) error {
				for name, fake := range built {
					atRelease[name] = len(fake.Sidebar)
				}
				return original(fd)
			}
			t.Cleanup(func() { closeSlot = original })
			code := Main(append([]string{"--"}, c.command...), d)
			want(t, code, c.code)
			record := fmt.Sprintf("lane-heavy-%d", os.Getpid())
			for name, ids := range map[string]map[string]any{"rex": {"block_id": "block:01"}, "herdr": {"pane_id": "w1:p2"}} {
				if built[name] == nil {
					t.Fatalf("%s: no report", name)
				}
				rows := built[name].Sidebar
				if len(rows) != 2 || atRelease[name] != 1 {
					t.Fatalf("%s: %d at release, %+v", name, atRelease[name], rows)
				}
				for index, state := range []string{"working", "clear"} {
					text := map[string]string{"working": "heavy: slot 1/1", "clear": ""}[state]
					row := rows[index]
					if fmt.Sprint(row.IDs) != fmt.Sprint(ids) || row.State != state || row.Text != text ||
						row.Record != record || row.Badge != "heavy: slot 1/1" || row.Source != "lane-heavy" {
						t.Fatalf("%s row %d: %+v", name, index, row)
					}
				}
			}
			if h.busy() != 0 {
				t.Fatal("the slot is still held")
			}
		})
	}
}

func TestANestedLaneHeavyNeverShowsOrClearsTheSlot(t *testing.T) {
	h := newHeavy(t)
	inBothTerminals(t, h)
	t.Setenv(SlotEnv, "1") // inside the outer lane-heavy's slot
	fake := fakes.New()
	d := Deps{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Provider: func(string) provider.Provider { return fake }}
	want(t, Main([]string{"--", "sh", "-c", "exit 4"}, d), 4)
	want(t, len(fake.Sidebar), 0)
}

// slotBadges runs lane-heavy as a process with a fake herdr and a pty as its Rex block's terminal; calls reads the
// herdr calls, records the OSC 7501 records written so far.
func slotBadges(t *testing.T, h *heavyCase) (env []string, calls func() []string, records func() [][]string) {
	herdr := filepath.Join(h.base, "bin", "herdr")
	os.WriteFile(herdr, []byte("#!/bin/sh\necho \"herdr $*\" >> \"$FAKE_LOG\"\n"), 0o755)
	tty, read := ptyRecords(t)
	env = []string{"HERDR_BIN_PATH=" + herdr, "HERDR_SOCKET_PATH=" + filepath.Join(h.base, "herdr.sock"),
		"REX_BLOCK=block:01", "LOOMUX_NOTICE_TTY=" + tty}
	calls = func() []string {
		data, _ := os.ReadFile(h.log)
		var out []string
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "herdr ") {
				out = append(out, line)
			}
		}
		return out
	}
	var seen [][]string
	records = func() [][]string {
		for _, found := range osc7501.FindAllSubmatch(read(), -1) {
			fields := map[string]string{}
			for _, pair := range strings.Split(string(found[1]), ":") {
				key, value, _ := strings.Cut(pair, "=")
				fields[key] = value
			}
			message, _ := base64.StdEncoding.DecodeString(fields["msg"])
			seen = append(seen, []string{fields["state"], fields["app"], fields["id"], string(message)})
		}
		return seen
	}
	return env, calls, records
}

const (
	slotSet   = "herdr pane report-metadata w1:p7 --source lane-heavy --title heavy: slot 1/1 --state-label working=heavy: slot 1/1"
	slotClear = "herdr pane report-metadata w1:p7 --source lane-heavy --clear-title --clear-state-labels"
)

// notExecutable is a file marked executable that the system cannot run (exec format error: exit 126).
func notExecutable(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "not-a-program")
	if err := os.WriteFile(path, []byte{0, 1, 2, 3}, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TERM and HUP sent to lane-heavy are passed on, INT reaches the command from the terminal (its process group): the
// command dies of it, the badge is cleared and lane-heavy dies of it too. The signal is sent once the command runs.
func TestTheSlotBadgeIsClearedWhenTERMIsPassedOn(t *testing.T) {
	for _, c := range []struct {
		signum syscall.Signal
		group  bool
	}{{syscall.SIGTERM, false}, {syscall.SIGHUP, false}, {syscall.SIGINT, true}} {
		t.Run(c.signum.String(), func(t *testing.T) {
			h := newHeavy(t)
			env, calls, records := slotBadges(t, h)
			started := filepath.Join(h.base, "started")
			// The shell marks the start itself and becomes the one process that holds the slot: a group SIGINT
			// arriving while a child (a touch, a loop's sleep) ended on its own is waited out by bash, which then
			// goes on (its cooperative exit on SIGINT), so the command lived on past the test (#425).
			holder := h.command([]string{"sh", "-c", fmt.Sprintf(": > '%s'; exec sleep 30", started)}, env...)
			holder.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // its own group, as a terminal's job
			if err := holder.Start(); err != nil {
				t.Fatal(err)
			}
			h.holders = append(h.holders, holder)
			waitFor(t, "the command", func() bool { return exists(started) })
			want(t, calls(), []string{slotSet})
			record := fmt.Sprintf("lane-heavy-%d", holder.Process.Pid)
			want(t, records(), [][]string{{"working", "lane-heavy", record, "heavy: slot 1/1"}})
			if c.group {
				syscall.Kill(-holder.Process.Pid, c.signum)
			} else {
				holder.Process.Signal(c.signum)
			}
			waitDone(t, holder, 10*time.Second)
			status, _ := holder.ProcessState.Sys().(syscall.WaitStatus)
			want(t, status.Signal(), c.signum)
			want(t, calls(), []string{slotSet, slotClear})
			want(t, records(), [][]string{{"working", "lane-heavy", record, "heavy: slot 1/1"}, {"clear", "", record, ""}})
			want(t, h.busy(), 0)
		})
	}
}

// blockHerdr makes the fake herdr wait, on its call whose arguments contain call, until unblock exists (at most
// 10 s); blocked exists once it waits.
func blockHerdr(t *testing.T, h *heavyCase, call string) (blocked, unblock string) {
	blocked, unblock = filepath.Join(h.base, "herdr-blocked"), filepath.Join(h.base, "herdr-unblock")
	script := fmt.Sprintf("#!/bin/sh\necho \"herdr $*\" >> \"$FAKE_LOG\"\ncase \"$*\" in *'%s'*) touch '%s'; n=0; "+
		"while [ ! -e '%s' ] && [ $n -lt 200 ]; do sleep 0.05; n=$((n+1)); done;; esac\n", call, blocked, unblock)
	if err := os.WriteFile(filepath.Join(h.base, "bin", "herdr"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return blocked, unblock
}

// #361 review: a signal while the badge is being set, before the command starts, is not swallowed: the command never
// starts, the badge is cleared, the slot released, and lane-heavy dies of it (QUIT, a crash signal: exit 131).
func TestASignalWhileTheSlotBadgeIsSetStopsTheCommandAndClearsIt(t *testing.T) {
	for _, c := range []struct {
		signum syscall.Signal
		died   bool
	}{{syscall.SIGTERM, true}, {syscall.SIGHUP, true}, {syscall.SIGINT, true}, {syscall.SIGQUIT, false}} {
		t.Run(c.signum.String(), func(t *testing.T) {
			h := newHeavy(t)
			env, calls, records := slotBadges(t, h)
			blocked, unblock := blockHerdr(t, h, "--title heavy: slot")
			started := filepath.Join(h.base, "started")
			heavy, out, errs := h.start([]string{"--", "sh", "-c", fmt.Sprintf("touch '%s'", started)}, env...)
			waitFor(t, "the slot badge being set", func() bool { return exists(blocked) })
			heavy.Process.Signal(c.signum)
			os.WriteFile(unblock, nil, 0o644)
			waitDone(t, heavy, 10*time.Second)
			done := finished(heavy, out, errs)
			if c.died {
				want(t, done.signal, c.signum)
			} else {
				want(t, []any{done.signal, done.code}, []any{0, 128 + int(c.signum)})
			}
			if exists(started) {
				t.Fatal("the command started")
			}
			want(t, calls(), []string{slotSet, slotClear})
			record := fmt.Sprintf("lane-heavy-%d", heavy.Process.Pid)
			want(t, records(), [][]string{{"working", "lane-heavy", record, "heavy: slot 1/1"}, {"clear", "", record, ""}})
			want(t, h.busy(), 0)
			if exists(filepath.Join(h.dir, "slot-1.json")) {
				t.Fatal("the slot record is left")
			}
		})
	}
}

// #361 review: a signal while the badge is being cleared, after the command ended, is still caught: the clear
// finishes and lane-heavy ends as the command did.
func TestASignalWhileTheSlotBadgeIsClearedLetsTheClearFinish(t *testing.T) {
	for _, signum := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT} {
		t.Run(signum.String(), func(t *testing.T) {
			h := newHeavy(t)
			env, calls, records := slotBadges(t, h)
			blocked, unblock := blockHerdr(t, h, "--clear-title")
			heavy, out, errs := h.start([]string{"--", "sh", "-c", "exit 3"}, env...)
			waitFor(t, "the slot badge being cleared", func() bool { return exists(blocked) })
			heavy.Process.Signal(signum)
			os.WriteFile(unblock, nil, 0o644)
			waitDone(t, heavy, 10*time.Second)
			done := finished(heavy, out, errs)
			want(t, []any{done.signal, done.code}, []any{0, 3})
			want(t, calls(), []string{slotSet, slotClear})
			record := fmt.Sprintf("lane-heavy-%d", heavy.Process.Pid)
			want(t, records(), [][]string{{"working", "lane-heavy", record, "heavy: slot 1/1"}, {"clear", "", record, ""}})
			want(t, h.busy(), 0)
		})
	}
}

// With two slots, each holder shows its own slot ("heavy: slot 1/2", "heavy: slot 2/2") as its own Rex record, and
// the first to end clears only its own (on Herdr, in its own pane: one pane has one lane-heavy badge).
func TestEachHolderShowsItsOwnSlotOfTwo(t *testing.T) {
	h := newHeavy(t)
	env, calls, records := slotBadges(t, h)
	env = append(env, "LANE_HEAVY_MAX=2")
	first, second := filepath.Join(h.base, "release-1"), filepath.Join(h.base, "release-2")
	holders := []*exec.Cmd{h.hold(h.holdCommand(first), env...)}
	holders = append(holders, h.hold(h.holdCommand(second), append(env, "HERDR_PANE_ID=w1:p8")...))
	ids := []string{fmt.Sprintf("lane-heavy-%d", holders[0].Process.Pid), fmt.Sprintf("lane-heavy-%d", holders[1].Process.Pid)}
	set := func(pane, badge string) string {
		return "herdr pane report-metadata " + pane + " --source lane-heavy --title " + badge + " --state-label working=" + badge
	}
	clear := func(pane string) string {
		return "herdr pane report-metadata " + pane + " --source lane-heavy --clear-title --clear-state-labels"
	}
	byPane := func() map[string][]string { // each pane's calls in order (the two processes' calls interleave)
		panes := map[string][]string{}
		for _, line := range calls() {
			fields := strings.Fields(line)
			if len(fields) < 4 {
				t.Fatalf("herdr call %q", line)
			}
			panes[fields[3]] = append(panes[fields[3]], line)
		}
		return panes
	}
	byRecord := map[string][][]string{}
	read := func() { // each record's states in order
		byRecord = map[string][][]string{}
		for _, row := range records() {
			byRecord[row[2]] = append(byRecord[row[2]], []string{row[0], row[3]})
		}
	}
	waitFor(t, "both slot badges", func() bool { read(); return len(calls()) == 2 && len(byRecord) == 2 })
	want(t, byPane(), map[string][]string{"w1:p7": {set("w1:p7", "heavy: slot 1/2")}, "w1:p8": {set("w1:p8", "heavy: slot 2/2")}})
	want(t, byRecord, map[string][][]string{ids[0]: {{"working", "heavy: slot 1/2"}}, ids[1]: {{"working", "heavy: slot 2/2"}}})
	os.WriteFile(first, nil, 0o644)
	waitDone(t, holders[0], 10*time.Second)
	read()
	want(t, byPane(), map[string][]string{"w1:p7": {set("w1:p7", "heavy: slot 1/2"), clear("w1:p7")},
		"w1:p8": {set("w1:p8", "heavy: slot 2/2")}})
	want(t, byRecord, map[string][][]string{ids[0]: {{"working", "heavy: slot 1/2"}, {"clear", ""}},
		ids[1]: {{"working", "heavy: slot 2/2"}}})
	want(t, h.busy("LANE_HEAVY_MAX=2"), 1)
	os.WriteFile(second, nil, 0o644)
	waitDone(t, holders[1], 10*time.Second)
	read()
	want(t, byPane()["w1:p8"], []string{set("w1:p8", "heavy: slot 2/2"), clear("w1:p8")})
	want(t, byRecord[ids[1]], [][]string{{"working", "heavy: slot 2/2"}, {"clear", ""}})
	want(t, h.busy("LANE_HEAVY_MAX=2"), 0)
}

func TestANestedLaneHeavyKeepsTheOuterSlotBadge(t *testing.T) {
	h := newHeavy(t)
	env, calls, records := slotBadges(t, h)
	self, _ := os.Executable()
	done := h.run([]string{"--", self, "--", "sh", "-c", "echo inner; exit 4"}, env...)
	want(t, []any{done.code, done.stdout, done.stderr}, []any{4, "inner\n", ""})
	want(t, calls(), []string{slotSet, slotClear})
	got := records()
	if len(got) != 2 || got[0][2] != got[1][2] || !strings.HasPrefix(got[0][2], "lane-heavy-") {
		t.Fatal(got)
	}
	want(t, got, [][]string{{"working", "lane-heavy", got[0][2], "heavy: slot 1/1"}, {"clear", "", got[0][2], ""}})
}
