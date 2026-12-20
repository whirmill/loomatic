package heavy

// #147: while the command runs in a slot, the caller's pane shows the slot it holds ("heavy: slot N/M") beside it,
// through the provider's sidebar status as the queued wait does; set once the slot is taken, cleared when it is
// released on every exit path, and never by a nested lane-heavy (it runs in the outer one's slot).

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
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

func TestTheSlotBadgeIsClearedWhenTERMIsPassedOn(t *testing.T) {
	h := newHeavy(t)
	env, calls, records := slotBadges(t, h)
	holder := h.hold(nil, env...)
	waitFor(t, "the slot badge", func() bool { return len(calls()) > 0 })
	want(t, calls(), []string{slotSet})
	record := fmt.Sprintf("lane-heavy-%d", holder.Process.Pid)
	want(t, records(), [][]string{{"working", "lane-heavy", record, "heavy: slot 1/1"}})
	holder.Process.Signal(syscall.SIGTERM)
	waitDone(t, holder, 10*time.Second)
	status, _ := holder.ProcessState.Sys().(syscall.WaitStatus)
	want(t, status.Signal(), syscall.SIGTERM)
	want(t, calls(), []string{slotSet, slotClear})
	want(t, records(), [][]string{{"working", "lane-heavy", record, "heavy: slot 1/1"}, {"clear", "", record, ""}})
	want(t, h.busy(), 0)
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
