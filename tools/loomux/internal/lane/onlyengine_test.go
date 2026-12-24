package lane

// tools/mux/tests/lane/test_lane_only_engine.py: `lane` is the only lane engine name (#74 PR 3): the forwarding wire
// (#220), the target side, the retired remote protocol.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// sshCaptureMain is FAKE_SSH_CAPTURE: it logs its argv and the envelope line on its stdin, then prints
// FAKE_SSH_STDOUT (else sentinel-stop) and exits FAKE_SSH_EXIT.
func sshCaptureMain(argv []string) int {
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	data, _ := json.Marshal(map[string]any{"argv": argv, "stdin": line})
	appendLine(os.Getenv("FAKE_SSH_LOG"), string(data))
	fmt.Println(orDefault(os.Getenv("FAKE_SSH_STDOUT"), "sentinel-stop"))
	code := 0
	fmt.Sscan(os.Getenv("FAKE_SSH_EXIT"), &code)
	return code
}

// stripAutostart rebuilds "$@" without the --autostart= flags.
const stripAutostart = "for a do shift; case \"$a\" in --autostart=*) ;; *) set -- \"$@\" \"$a\" ;; esac; done\n"

const fakeWireRex = "#!/bin/sh\n" + stripAutostart + `case "$1 $2" in
  "hosts --json") echo '{"hosts": [{"label": "box2", "endpoints": ["ssh://me@box"]}]}' ;;
  "whoami --json") echo '{"block_id": "block:00", "window_id": "window:00", "session_id": "session:01"}' ;;
  "block inspect") echo '{"block": {"block_id": "block:00", "window_id": "window:00", "session_id": "session:01"}}' ;;
  *) echo '{}' ;;
esac
`

const fakeWireHerdr = `#!/bin/sh
case "$1 $2" in
  "machine list") echo '[{"id": "m1", "label": "box2", "target": "me@box", "enabled": true, "session": "default"}]' ;;
  "pane list") echo '{"result": {"panes": [{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1"}]}}' ;;
  "workspace list") echo '{"result": {"workspaces": [{"workspace_id": "w1", "label": "proj", "number": 1}]}}' ;;
  "agent get") echo '{"error": {"code": "agent_not_found"}}' >&2; exit 1 ;;
  *) echo '{"result": {}}' ;;
esac
`

const fakeClaudeLoggedIn = "#!/bin/sh\nif [ \"$1\" = auth ] && [ \"$2\" = status ]; then echo '{\"loggedIn\": true}'; fi\nexit 0\n"

const fakeReadRex = "#!/bin/sh\n" + stripAutostart + "if [ \"$1\" = capture ]; then echo screen-from-rex; exit 0; fi\nexit 1\n"

const fakeReadHerdr = "#!/bin/sh\nif [ \"$1\" = --session ]; then shift 2; fi\n" +
	"if [ \"$1 $2\" = \"agent read\" ]; then echo screen-from-herdr; exit 0; fi\nexit 1\n"

// cleanEnv is the suite's clean_env: a home of its own, system PATH after bins, the test binary acting as `lane`
// through the launcher's backend choice.
func cleanEnv(t *testing.T, home string, bins []string, extra ...string) []string {
	base := []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home + "/.config", "XDG_STATE_HOME=" + home + "/.local/state",
		"PATH=" + gokit.SystemPath(bins...), "LANG=C.UTF-8", "LC_ALL=C.UTF-8", fmt.Sprintf("FAKE_SHELL_PID=%d", shellStandIn()),
		testChildEnv + "=1"}
	return gokit.With(withoutKeys(gokit.Env(t), "LOOMUX_BACKEND", "REX_BLOCK", "HERDR_PANE_ID", "HERDR_ENV", backendEnv), append(base, extra...)...)
}

// runInput runs program with args in environ, input on its stdin.
func runInput(t *testing.T, program string, args, environ []string, input string) laneRun {
	t.Helper()
	command := exec.Command(program, args...)
	command.Env, command.Stdin = environ, strings.NewReader(input)
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return laneRun{code, out.String(), errOut.String()}
}

func remoteWords(t *testing.T, argv []any) []string {
	outer, _ := shared.Split(argv[len(argv)-1].(string), false)
	if len(outer) != 3 || outer[0] != "zsh" || outer[1] != "-lc" {
		t.Fatalf("unexpected remote wrapper: %q", argv[len(argv)-1])
	}
	words, _ := shared.Split(outer[2], false)
	return words
}

func TestForwardedWireRunsLaneForwardedWithItsInterfaceAndBackend(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	for _, backend := range []string{"rex", "herdr"} {
		t.Run(backend, func(t *testing.T) {
			root, _ := filepath.EvalSymlinks(t.TempDir())
			home, bin, sshLog := root+"/home", root+"/bin", root+"/ssh.jsonl"
			os.MkdirAll(home, 0o755)
			laneBin := installLane(t, bin)
			self, _ := os.Executable()
			writeScript(t, bin+"/ssh", "#!/bin/sh\n"+laneFakeEnv+"=ssh-capture exec '"+self+"' \"$@\"\n")
			writeScript(t, bin+"/rex", fakeWireRex)
			writeScript(t, bin+"/herdr", fakeWireHerdr)
			base := []string{"LOOMUX_BACKEND=" + backend, "FAKE_SSH_LOG=" + sshLog}
			if backend == "rex" {
				base = append(base, "REX_BLOCK=block:00", "LANE_REX="+bin+"/rex")
			} else {
				base = append(base, "HERDR_PANE_ID=w1:p1")
			}
			forwarded := func(extra ...string) ([]string, map[string]any) {
				os.Remove(sshLog)
				os.RemoveAll(home + "/.local/state/lane/demo") // the capture never answers: each call's pending pointer (#407)
				environ := cleanEnv(t, home, []string{bin}, append(base, extra...)...)
				done := runProgram(t, laneBin, []string{"start", "demo", "--kind", "claude", "--cwd", "/remote/work", "--machine", "box2"}, environ)
				lines := strings.Split(strings.TrimSpace(fileText(sshLog)), "\n")
				if len(lines) != 1 || lines[0] == "" {
					t.Fatalf("ssh calls %q: %s", lines, done)
				}
				call := map[string]any{}
				json.Unmarshal([]byte(lines[0]), &call)
				envelope := map[string]any{}
				json.Unmarshal([]byte(call["stdin"].(string)), &envelope)
				return remoteWords(t, call["argv"].([]any)), envelope
			}
			words, envelope := forwarded()
			argv := stringsOf(envelope["argv"])
			if strings.Join(words, " ") != "lane forwarded --interface "+strconv.Itoa(startInterface()) || envelope["backend"] != backend || argv[0] != "start" || argv[1] != "demo" {
				t.Fatal(words, envelope)
			}
			constants, _ := gokit.Constants(nil, map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "/custom/bin/lane-wrapper --flag"})
			if words, _ = forwarded(constants...); strings.Join(words, " ") != "/custom/bin/lane-wrapper --flag forwarded --interface "+strconv.Itoa(startInterface()) {
				t.Fatal(words)
			}
			if words, _ = forwarded(legacyLaneEnv + "REMOTE_TOOL=/stale/" + legacyLane); words[0] != "lane" || words[1] != "forwarded" {
				t.Error(words)
			}
		})
	}
}

// runForwarded is `lane forwarded --interface N` (this version's) with envelope on its stdin: the run and its trailer.
func runForwarded(t *testing.T, laneBin string, environ []string, envelope map[string]any) (laneRun, map[string]any) {
	envelope["nonce"] = strings.Repeat("0", 32)
	data, _ := json.Marshal(envelope)
	done := runInput(t, laneBin, []string{"forwarded", "--interface", strconv.Itoa(ForwardInterface())}, environ, string(data)+"\n")
	return done, forwardedTrailer(t, done)
}

func forwardedTrailer(t *testing.T, done laneRun) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimRight(done.stdout, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "\x1elane-forwarded ") {
		t.Fatalf("no trailer: %s", done)
	}
	trailer := map[string]any{}
	json.Unmarshal([]byte(strings.TrimPrefix(last, "\x1elane-forwarded ")), &trailer)
	return trailer
}

func TestForwardedCommandOnAnUnchosenMachineDrivesALaneThroughItsRecordsBackend(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	for _, test := range [][3]string{{"rex", "herdr", "screen-from-rex\n"}, {"herdr", "rex", "screen-from-herdr\n"}} {
		t.Run(test[0], func(t *testing.T) {
			root, _ := filepath.EvalSymlinks(t.TempDir())
			home, bin := root+"/home", root+"/bin"
			pane := map[string]string{"rex": "block:42", "herdr": "w1:p2"}[test[0]]
			os.MkdirAll(home+"/.local/state/lane/demo/.meta", 0o755)
			writeJSONFile(t, home+"/.local/state/lane/demo/.meta/lane.json", map[string]any{"lane": "demo", "backend": test[0], "pane_id": pane,
				"session": "default", "generation": "g1", "coordinator": "w9:p1", "coordinator_machine": "mac"})
			laneBin := installLane(t, bin)
			writeScript(t, bin+"/rex", fakeReadRex)
			writeScript(t, bin+"/herdr", fakeReadHerdr)
			writeScript(t, bin+"/claude", fakeClaudeLoggedIn)
			if exists(home + "/.config/loomux/config.toml") {
				t.Fatal("a mux config")
			}
			environ := cleanEnv(t, home, []string{bin}, "LANE_REX="+bin+"/rex")
			read, trailer := runForwarded(t, laneBin, environ, map[string]any{"argv": []string{"read", "demo"}, "backend": test[1],
				"caller": map[string]any{"machine": "mac", "pane": "w9:p1", "target": "box2"}})
			if read.code != 0 || trailer["code"] != 0.0 || strings.Split(read.stdout, "\n")[0]+"\n" != test[2] {
				t.Error(read, trailer)
			}
		})
	}
}

func TestARetiredRemoteCallIsToldToSync(t *testing.T) {
	osTest(t, "it starts a real child process (runProgram)")
	root := t.TempDir()
	home := root + "/home"
	os.MkdirAll(home, 0o755)
	laneBin := installLane(t, root+"/bin")
	for _, op := range []string{"version", "preflight", "watch"} {
		done := runProgram(t, laneBin, []string{"remote", op, "--protocol", "6", "--backend", "rex", "--lane", "x"}, cleanEnv(t, home, nil))
		if done.code != 0 || strings.TrimSpace(done.stdout) != `{"error": "protocol", "protocol": 7}` {
			t.Errorf("%s: %s", op, done)
		}
	}
	if listing, _ := os.ReadDir(home + "/.local/state/lane"); len(listing) != 0 {
		t.Error(listing)
	}
}

func TestRemotePauseResumeAndStatusAreNeverTakenForTheRetiredProtocol(t *testing.T) {
	osTest(t, "it starts a real child process (cleanEnv)")
	root := t.TempDir()
	home := root + "/home"
	os.MkdirAll(home, 0o755)
	laneBin := installLane(t, root+"/bin")
	remote := func(args ...string) laneRun {
		return runProgram(t, laneBin, append([]string{"remote"}, args...), cleanEnv(t, home, nil, "LOOMUX_BACKEND=herdr"))
	}
	if shown := remote("status", "--json"); strings.TrimSpace(shown.stdout) != "null" {
		t.Fatal(shown)
	}
	if paused := remote("pause", "cutover"); paused.code != 0 || !strings.Contains(remote("status", "--json").stdout, `"reason": "cutover"`) {
		t.Fatal(paused)
	}
	for _, retired := range [][]string{{"status", "--protocol", "6"}, {"status-batch", "--protocol", "6"}, {"version"}} {
		if done := remote(retired...); strings.TrimSpace(done.stdout) != `{"error": "protocol", "protocol": 7}` {
			t.Errorf("%v: %s", retired, done)
		}
	}
	if resumed := remote("resume"); resumed.code != 0 || strings.TrimSpace(remote("status", "--json").stdout) != "null" {
		t.Fatal(resumed)
	}
	if wrong := remote("pase"); wrong.code != 2 || !strings.Contains(wrong.stderr, "invalid choice: 'pase'") {
		t.Error(wrong)
	}
}
