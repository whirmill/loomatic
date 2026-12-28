package hconfig_test

// Claude Code's managed status line (#542): a sync writes the status line helper (`loomux --as=claude-status-line`),
// which records a lane's rate-limit windows and prints nothing, when the user has no status line; a user's own command
// status line is chained after it, its command kept as written, its other keys untouched, and the chain gives the user's
// command Claude Code's input unchanged, its output and exit status the status line's, in a lane or outside one, with
// loomux, without it or with an older one; any other status line is left exactly as it is, and reported.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/claudecfg"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// statusInput stands for Claude Code's status line input: what the user's command must read unchanged.
const statusInput = `{"session_id": "s1", "rate_limits": {"five_hour": {"used_percentage": 100, "resets_at": 1738425600}}}` +
	"\n\x00tail without newline"

// runStatusLine runs a status line command as Claude Code does (sh -c, the input on stdin) with these variables: its
// stdout, stderr and exit code.
func runStatusLine(t *testing.T, home, command string, env ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + gokit.SystemPath()}, env...)
	cmd.Stdin = strings.NewReader(statusInput)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return stdout.String(), stderr.String(), code
}

// syncedStatusLine syncs the claude component twice on home: the statusLine written and what the sync reported.
func syncedStatusLine(t *testing.T, home string) (any, string) {
	t.Helper()
	var reported bytes.Buffer
	saved := hconfig.Warnings
	hconfig.Warnings = &reported
	defer func() { hconfig.Warnings = saved }()
	settings := filepath.Join(home, ".claude/settings.json")
	syncTwice(t, home, "claude")
	first, _ := os.ReadFile(settings)
	syncTwice(t, home, "claude")
	if again, _ := os.ReadFile(settings); !bytes.Equal(again, first) {
		t.Error("a repeat sync rewrote settings.json")
	}
	return must(hconfig.ReadSettings(settings)).Value("statusLine"), reported.String()
}

// fakeHelper installs home's loomux as a stand-in for the helper: with --tee it passes its input through, as the Go
// helper does (claudestatus' own tests), and marks that it ran; anything else exits 2, as an older loomux does.
func fakeHelper(t *testing.T, home string) string {
	mark := filepath.Join(home, "helper-ran")
	executable(t, filepath.Join(home, hconfig.Loomux), "#!/bin/sh\n[ \"$*\" = '"+hconfig.StatusLineArgs+
		" --tee' ] || [ \"$*\" = '"+hconfig.StatusLineArgs+"' ] || exit 2\n: > '"+mark+"'\n"+
		"[ \"$2\" = --tee ] && exec cat\ncat >/dev/null\n")
	return mark
}

func TestAClaudeSyncWritesTheStatusLineHelperWhenTheUserHasNone(t *testing.T) {
	h := newHygiene(t)
	statusLine, reported := syncedStatusLine(t, h.home)
	alone := must(hconfig.StatusLineCommand(h.home))
	if !py.Equal(statusLine, py.NewObject("type", "command", "command", alone)) || reported != "" {
		t.Fatalf("%s %q", py.Repr(statusLine), reported)
	}
	mark := fakeHelper(t, h.home)
	for _, env := range [][]string{{"LOOMATIC_LANE=demo"}, nil} {
		os.Remove(mark)
		if out, errText, code := runStatusLine(t, h.home, alone, env...); out != "" || errText != "" || code != 0 {
			t.Errorf("%v: %q %q %d", env, out, errText, code)
		}
		if _, err := os.Stat(mark); (err == nil) != (env != nil) {
			t.Errorf("%v: helper ran: %v", env, err == nil)
		}
	}
	executable(t, filepath.Join(h.home, hconfig.Loomux), "#!/bin/sh\necho older >&2\nexit 2\n")
	if out, errText, code := runStatusLine(t, h.home, alone, "LOOMATIC_LANE=demo"); out != "" || errText != "" ||
		code != 0 {
		t.Errorf("an older loomux: %q %q %d", out, errText, code)
	}
}

func TestAClaudeSyncChainsTheUsersStatusLineWithItsOutputUnchanged(t *testing.T) {
	h := newHygiene(t)
	user := "printf 'line %s|' \"$(od -An -c | tr -s ' ' | tr -d '\\n')\"; echo to-stderr >&2; exit 3 # a comment"
	writeJSON(t, filepath.Join(h.home, ".claude/settings.json"), py.NewObject("statusLine",
		py.NewObject("type", "command", "command", user, "padding", int64(2), "refreshInterval", int64(5))))
	statusLine, reported := syncedStatusLine(t, h.home)
	prefix, suffix := must2(hconfig.ChainedStatusLine(h.home))
	if !py.Equal(statusLine, py.NewObject("type", "command", "command", prefix+user+suffix, "padding", int64(2),
		"refreshInterval", int64(5))) || !strings.Contains(reported, "your status line command now runs after") {
		t.Fatalf("%s %q", py.Repr(statusLine), reported)
	}
	chained := py.Str(py.Get(statusLine, "command"))
	wantOut, wantErr, wantCode := runStatusLine(t, h.home, user)
	if wantCode != 3 || !strings.HasPrefix(wantOut, "line ") || wantErr != "to-stderr\n" {
		t.Fatalf("the user's own: %q %q %d", wantOut, wantErr, wantCode)
	}
	mark := filepath.Join(h.home, "helper-ran")
	for _, scene := range []struct {
		name   string
		loomux string // "": none; "helper": the fake helper
		env    []string
		ran    bool
	}{
		{"a lane with the helper", "helper", []string{"LOOMATIC_LANE=demo"}, true},
		{"outside a lane", "helper", nil, false},
		{"a lane without loomux", "", []string{"LOOMATIC_LANE=demo"}, false},
		{"a lane with an older loomux", "#!/bin/sh\necho unknown >&2\nexit 2\n", []string{"LOOMATIC_LANE=demo"}, false},
	} {
		os.Remove(filepath.Join(h.home, hconfig.Loomux))
		os.Remove(mark)
		switch scene.loomux {
		case "":
		case "helper":
			fakeHelper(t, h.home)
		default:
			executable(t, filepath.Join(h.home, hconfig.Loomux), scene.loomux)
		}
		out, errText, code := runStatusLine(t, h.home, chained, scene.env...)
		if out != wantOut || errText != wantErr || code != wantCode {
			t.Errorf("%s: %q %q %d, want %q %q %d", scene.name, out, errText, code, wantOut, wantErr, wantCode)
		}
		if _, err := os.Stat(mark); (err == nil) != scene.ran {
			t.Errorf("%s: helper ran: %v", scene.name, err == nil)
		}
	}
	// the user changes their command inside the chain: kept as they left it
	edited := prefix + "echo mine" + suffix
	writeJSON(t, filepath.Join(h.home, ".claude/settings.json"), py.NewObject("statusLine",
		py.NewObject("type", "command", "command", edited)))
	if statusLine, reported := syncedStatusLine(t, h.home); py.Str(py.Get(statusLine, "command")) != edited ||
		reported != "" {
		t.Errorf("edited inside the chain: %s %q", py.Repr(statusLine), reported)
	}
}

func TestAClaudeSyncLeavesAnyOtherStatusLineAsItIsAndSaysSo(t *testing.T) {
	for _, test := range []struct {
		name       string
		statusLine any
		why        string
	}{
		{"not an object", "echo hi", "not a command status line"},
		{"another type", py.NewObject("type", "static", "text", "hi"), "not a command status line"},
		{"no command", py.NewObject("type", "command"), "not a command status line"},
		{"an empty command", py.NewObject("type", "command", "command", " "), "not a command status line"},
		{"the helper by hand", py.NewObject("type", "command", "command", "my-wrapper loomux "+
			hconfig.StatusLineArgs+" --tee | my-line"), "in a form no sync wrote"},
	} {
		h := newHygiene(t)
		settings := filepath.Join(h.home, ".claude/settings.json")
		writeJSON(t, settings, py.NewObject("statusLine", test.statusLine))
		statusLine, reported := syncedStatusLine(t, h.home)
		if !py.Equal(statusLine, test.statusLine) || !strings.Contains(reported, test.why) ||
			!strings.Contains(reported, "left as it is") {
			t.Errorf("%s: %s %q", test.name, py.Repr(statusLine), reported)
		}
	}
	if _, err := claudecfg.WithStatusLine(py.NewObject(), "/home/it's", nil); err == nil {
		t.Error("a home the command cannot quote")
	}
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}
