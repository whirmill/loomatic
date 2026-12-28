package hconfig_test

// Claude Code's managed status line (#542): a sync writes the status line helper (`loomux --as=claude-status-line`),
// which records a lane's rate-limit windows and prints the rate-limit usage (`5h 42% · 7d 18%`, the owner's decision),
// when the user has no status line; a user's own command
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
	"github.com/whirmill/loomatic/tools/installer/internal/app"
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
		"[ \"$2\" = --tee ] && exec cat\ncat >/dev/null\necho '5h 1% · 7d 2%'\n")
	return mark
}

func TestAClaudeSyncWritesTheStatusLineHelperWhenTheUserHasNone(t *testing.T) {
	h := newHygiene(t)
	statusLine, reported := syncedStatusLine(t, h.home)
	alone := must(hconfig.StatusLineCommand(h.home))
	if !py.Equal(statusLine, py.NewObject("type", "command", "command", alone)) || reported != "" {
		t.Fatalf("%s %q", py.Repr(statusLine), reported)
	}
	// the helper runs in a lane and outside one, and its usage line is the status line (#542, the owner's decision)
	mark := fakeHelper(t, h.home)
	for _, env := range [][]string{{"LOOMATIC_LANE=demo"}, nil} {
		os.Remove(mark)
		if out, errText, code := runStatusLine(t, h.home, alone, env...); out != "5h 1% · 7d 2%\n" || errText != "" ||
			code != 0 {
			t.Errorf("%v: %q %q %d", env, out, errText, code)
		}
		if _, err := os.Stat(mark); err != nil {
			t.Errorf("%v: the helper did not run", env)
		}
	}
	os.Remove(filepath.Join(h.home, hconfig.Loomux))
	if out, errText, code := runStatusLine(t, h.home, alone); out != "" || errText != "" || code != 0 {
		t.Errorf("without loomux: %q %q %d", out, errText, code)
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
		"refreshInterval", int64(5))) || strings.Count(reported, "note: Claude statusLine: your status line command now "+
		"runs after") != 1 || strings.Contains(reported, "warning:") {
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
	if _, err := claudecfg.WithStatusLine(py.NewObject(), "/home/it's", nil, nil); err == nil {
		t.Error("a home the command cannot quote")
	}
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// The chain gives the user's command Claude Code's input unchanged and keeps its output and exit status, whatever shell
// it is written in: quotes, several lines, its own brace group, a heredoc, a subshell's exit, a command that reads
// nothing (with more input than a pipe holds), each compared with the command run alone, in a lane with the helper.
func TestAChainedStatusLineRunsAnyCommandAsItRunsAlone(t *testing.T) {
	h := newHygiene(t)
	prefix, suffix := must2(hconfig.ChainedStatusLine(h.home))
	fakeHelper(t, h.home)
	for _, user := range []string{
		`printf '%s|' "it's \"quoted\"" 'single $HOME'; wc -c`,
		"if read -r line; then\n  printf 'first: %.12s\\n' \"$line\"\nfi\nexit 5",
		"{ read -r a; echo \"group ${#a}\"; } 2>&1",
		"cat <<'EOF'\nliteral $HOME }\nEOF\nwc -c",
		"cat <<EOF\nexpanded ${HOME:+yes}\nEOF",
		"(exit 7)",
		"echo reads-nothing",
		"echo spaced   \\\n  continued",
		"tr -d '\\000' | od -An -c | tail -n 2 # trailing comment",
	} {
		chained := prefix + user + suffix
		for _, input := range []string{statusInput, statusInput + strings.Repeat(" ", 200<<10)} {
			want := runWith(t, h.home, user, input)
			for _, env := range [][]string{{"LOOMATIC_LANE=demo"}, nil} { // the helper's copy, and cat's outside a lane
				if got := runWith(t, h.home, chained, input, env...); got != want {
					t.Errorf("%q (%d bytes, %v): chained %+v, alone %+v", user, len(input), env, got, want)
				}
			}
		}
	}
}

type ran struct {
	out, err string
	code     int
}

// runWith is runStatusLine with this input.
func runWith(t *testing.T, home, command, input string, env ...string) ran {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + gokit.SystemPath()}, env...)
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return ran{stdout.String(), stderr.String(), code}
}

// A form a sync wrote in another home is taken back and written in this home's, the chain's command kept; an emptied
// chain becomes the standalone helper (an empty brace group is a syntax error); a command the chain would break
// (only comments, a trailing backslash) is never chained, and is taken back out of a chain it is in.
func TestAClaudeSyncTakesBackEveryFormItWroteAndNeverChainsABrokenOne(t *testing.T) {
	other := "/elsewhere/user"
	otherAlone := must(hconfig.StatusLineCommand(other))
	otherPrefix, otherSuffix := must2(hconfig.ChainedStatusLine(other))
	for _, test := range []struct {
		name, command, want, reported string // want "" : this home's standalone helper; "=": the command unchanged
	}{
		{"another home's standalone helper", otherAlone, "", ""},
		{"the lane-only standalone helper before the usage line", `[ -n "${LOOMATIC_LANE:-}" ] && ` + otherAlone, "", ""},
		{"another home's chain", otherPrefix + "echo mine" + otherSuffix, "chain:echo mine", ""},
		{"an emptied chain", otherPrefix + otherSuffix, "", "note: Claude statusLine: the command inside its chain is empty"},
		{"a chain emptied to its braces", otherPrefix + "}", "", "the command inside its chain is empty"},
		{"a blank chain", otherPrefix + "  \n\t" + otherSuffix, "", "the command inside its chain is empty"},
		{"comments only", "# disabled\n  # for now", "=", "warning: Claude statusLine: your command cannot run in the " +
			"chain: it holds no command"},
		{"a trailing backslash", "echo hi \\", "=", "it ends in a backslash"},
		{"a chained comment", otherPrefix + "# disabled" + otherSuffix, "# disabled", "restored as you wrote it"},
		{"a chained trailing backslash", otherPrefix + "echo hi \\" + otherSuffix, "echo hi \\", "restored as you wrote it"},
		{"an escaped backslash", "echo hi \\\\", "chain:echo hi \\\\", "now runs after"},
	} {
		h := newHygiene(t)
		writeJSON(t, filepath.Join(h.home, ".claude/settings.json"), py.NewObject("statusLine",
			py.NewObject("type", "command", "command", test.command)))
		statusLine, reported := syncedStatusLine(t, h.home)
		prefix, suffix := must2(hconfig.ChainedStatusLine(h.home))
		want := test.want
		switch {
		case want == "":
			want = must(hconfig.StatusLineCommand(h.home))
		case want == "=":
			want = test.command
		case strings.HasPrefix(want, "chain:"):
			want = prefix + strings.TrimPrefix(want, "chain:") + suffix
		}
		got := py.Str(py.Get(statusLine, "command"))
		if got != want || (test.reported == "") != (reported == "") || !strings.Contains(reported, test.reported) {
			t.Errorf("%s: %q, reported %q", test.name, got, reported)
			continue
		}
		if _, errText, code := runStatusLine(t, h.home, got, "LOOMATIC_LANE=demo"); code == 2 ||
			strings.Contains(errText, "syntax") {
			t.Errorf("%s: the status line does not run: %q %d", test.name, errText, code)
		}
	}
}

// A dry run writes nothing and says nothing of the chain it would write; the install that writes it says it once.
func TestTheChainNoticeComesOnlyFromTheInstallThatWritesIt(t *testing.T) {
	h := newHygiene(t)
	settings := filepath.Join(h.home, ".claude/settings.json")
	writeJSON(t, settings, py.NewObject("statusLine", py.NewObject("type", "command", "command", "echo mine")))
	var reported bytes.Buffer
	saved := hconfig.Warnings
	hconfig.Warnings = &reported
	defer func() { hconfig.Warnings = saved }()
	repo := fixtureRepo(t)
	manifest := must(app.LoadManifest(filepath.Join(repo, "installer/manifest.toml")))
	var out bytes.Buffer
	dry := must(app.New(repo, h.home, manifest, true, app.Deps{Stdout: &out, Stderr: &out}))
	if err := dry.ApplyInstall([]string{"claude"}, true); err != nil {
		t.Fatal(err)
	}
	if reported.Len() != 0 {
		t.Errorf("a dry run reported %q", reported.String())
	}
	if got := py.Str(py.Get(must(hconfig.ReadSettings(settings)).Value("statusLine"), "command")); got != "echo mine" {
		t.Errorf("a dry run wrote %q", got)
	}
	if err := newApp(t, h.home, nil).ApplyInstall([]string{"claude"}, true); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(reported.String(), "now runs after"); got != 1 {
		t.Errorf("the install reported it %d times: %q", got, reported.String())
	}
}
