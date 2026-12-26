package lane

// ForwardTestCase of tools/mux/tests/lane/test_lane_forwarding.py: a coordinator here (Herdr pane w9:p1 in workspace
// example-repo) and the saved Herdr machine box2 (me@box), whose lane runs here through the ssh and zsh fakes with
// its own state (peer-state), home and config.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// forwardSSH and forwardZsh are fake_forwarding.py's FORWARD_SSH and FORWARD_ZSH; forwardSSH's one addition: me@box3
// (FAKE_BOX3's saved machine, box2's peer) is never logged out, so a placement can find it after box2 (#407).
const forwardSSH = `#!/bin/sh
if [ -n "$FAKE_SSH_ARGV" ]; then printf '%s\037' "$@" >> "$FAKE_SSH_ARGV"; echo >> "$FAKE_SSH_ARGV"; fi
for last; do :; done
target=""
while [ $# -gt 1 ]; do case "$1" in -o) shift 2 ;; *) target="$1"; shift ;; esac; done
echo "ssh $target: $last" >> "$FAKE_LOG"
if [ -n "$FAKE_SSH_DOWN" ]; then echo "ssh: connect to host box port 22: Connection refused" >&2; exit 255; fi
if [ "$target" = "me@gone" ]; then echo "ssh: connect to host gone port 22: Connection refused" >&2; exit 255; fi
if [ "$target" = "me@box3" ]; then unset FAKE_PEER_LOGGED_OUT; fi
peer_home="${FAKE_PEER_HOME:-$HOME}"
peer_config="${FAKE_PEER_CONFIG:-$XDG_CONFIG_HOME}"
peer_depth="${FAKE_PEER_LANE_MAX_DEPTH:-${LANE_MAX_DEPTH:-}}"
if [ -n "$FAKE_SSH_DROP" ] && [ -e "$FAKE_SSH_DROP" ]; then # once: the command runs there, then the connection drops
  rm -f "$FAKE_SSH_DROP"
  env -u REX_BLOCK -u HERDR_PANE_ID -u HERDR_ENV -u LOOMATIC_LANE -u LOOMATIC_LANE_GENERATION \
    -u CLAUDE_CODE_SESSION_ID -u CODEX_THREAD_ID -u ANTIGRAVITY_CONVERSATION_ID -u CLAUDE_CONFIG_DIR -u LANE_MAX_DEPTH \
    ${peer_depth:+LANE_MAX_DEPTH=$peer_depth} HOME="$peer_home" XDG_CONFIG_HOME="$peer_config" XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1 sh -c "$last" > /dev/null
  echo "Connection to box closed by remote host." >&2; exit 255
fi
if [ -n "$FAKE_SSH_NOISY_DROP" ] && [ -e "$FAKE_SSH_NOISY_DROP" ]; then # once: it runs there and says so, then drops
  rm -f "$FAKE_SSH_NOISY_DROP"
  env -u REX_BLOCK -u HERDR_PANE_ID -u HERDR_ENV -u LOOMATIC_LANE -u LOOMATIC_LANE_GENERATION \
    -u CLAUDE_CODE_SESSION_ID -u CODEX_THREAD_ID -u ANTIGRAVITY_CONVERSATION_ID -u CLAUDE_CONFIG_DIR -u LANE_MAX_DEPTH \
    ${peer_depth:+LANE_MAX_DEPTH=$peer_depth} HOME="$peer_home" XDG_CONFIG_HOME="$peer_config" XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1 sh -c "$last" |
    grep -v "$(printf '\036')lane-forwarded "
  echo "me@box: Permission denied (publickey)." >&2; exit 255
fi
exec env -u REX_BLOCK -u HERDR_PANE_ID -u HERDR_ENV -u LOOMATIC_LANE -u LOOMATIC_LANE_GENERATION \
  -u CLAUDE_CODE_SESSION_ID -u CODEX_THREAD_ID -u ANTIGRAVITY_CONVERSATION_ID -u CLAUDE_CONFIG_DIR -u LANE_MAX_DEPTH \
  ${peer_depth:+LANE_MAX_DEPTH=$peer_depth} \
  HOME="$peer_home" XDG_CONFIG_HOME="$peer_config" XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1 sh -c "$last"
`

const forwardZsh = `#!/bin/sh
[ "$1" = "-lc" ] || exit 2
if [ -n "$FAKE_PEER_ENV" ]; then env > "$FAKE_PEER_ENV"; fi
if [ -n "$FAKE_HANG" ]; then exec sleep 60; fi
case "$2" in lane\ *) if [ -n "$FAKE_NO_LANE" ]; then echo "zsh:1: command not found: lane" >&2; exit 127; fi ;; esac
exec sh -c "$2"
`

const (
	fakeClaudePeer = "#!/bin/sh\nif [ -n \"$FAKE_ON_PEER\" ] && [ -n \"$FAKE_PEER_LOGGED_OUT\" ]; then echo '{\"loggedIn\": false}'; exit 1; fi\n" +
		"echo '{\"loggedIn\": true}'\n"
	fakePiPeer = "#!/bin/sh\nif [ -n \"$FAKE_ON_PEER\" ]; then where=box2; else where=local; fi\necho \"$where: pi $*\" >> \"$FAKE_DIR/pi.log\"\n" +
		"if [ -n \"$FAKE_ON_PEER\" ] && [ -n \"$FAKE_PEER_PI_LOGGED_OUT\" ]; then echo '{\"status\": \"not_ready\"}'; exit 1; fi\n" +
		"echo '{\"status\": \"ready\"}'\n"
	beforeForwarding = "#!/bin/sh\necho \"usage: lane [-h] <command> ...\" >&2\n" +
		"echo \"lane: error: argument <command>: invalid choice: 'forwarded' (choose from 'start', 'close', 'remote')\" >&2\nexit 2\n"
)

type forward struct {
	t                                                        *testing.T
	base, bin, calls, state, lanes, peer, peerHome, worktree string
	laneBin                                                  string
	constants                                                map[string]any
}

func newForward(t *testing.T) *forward {
	inOSLayer(t)
	base := gokit.Home(t)
	f := &forward{t: t, base: base, bin: base + "/bin", calls: base + "/calls.log", state: base + "/state", lanes: base + "/state/lane",
		peer: base + "/peer-state/lane", peerHome: base + "/peer-home", worktree: base + "/remote worktree $HOME"}
	for _, directory := range []string{f.bin, f.peerHome, f.worktree, base + "/home"} {
		os.MkdirAll(directory, 0o755)
	}
	for name, body := range map[string]string{"herdr": fakeWrapper("herdr-forward"), "ssh": forwardSSH, "zsh": forwardZsh, "claude": fakeClaudePeer,
		"pi": fakePiPeer, "codex": fakeWrapper("codex-log"), "other-lane": fakeWrapper("lane-interface"), "old-lane": beforeForwarding} {
		writeScript(t, f.bin+"/"+name, body)
	}
	f.laneBin = installLane(t, f.bin)
	writeScript(t, base+"/heavy-status", "#!/bin/sh\necho '{\"max\": 4, \"slots\": [], \"cores\": 16, \"lane_budget\": 10, \"load\": [0.5, 0.5, 0.5]}'\n")
	// AGY_BANNER_S: the fake screens name no agy model, so one read says so; modelline_test.go tests the real bound
	f.constants = map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "mac", "mux_lane.api.HEAVY_BIN": base + "/heavy-status",
		"mux_lane.starting.AGY_BANNER_S": 0.0}
	return f
}

func (f *forward) env(extra ...string) []string {
	environ := gokit.Env(f.t, "LOOMUX_BACKEND=herdr", "PATH="+gokit.SystemPath(f.bin), "HOME="+f.base+"/home", "XDG_STATE_HOME="+f.state,
		"XDG_CONFIG_HOME="+f.base+"/config", "FAKE_LOG="+f.calls, "FAKE_DIR="+f.base, "FAKE_ROUTE_LOG="+f.base+"/r.log",
		"FAKE_PEER_STATE="+filepath.Dir(f.peer), "FAKE_PEER_HOME="+f.peerHome, "FAKE_SSH_ARGV="+f.base+"/ssh-argv.log",
		"FAKE_PANE_LABEL=coordinator", "HERDR_SOCKET_PATH="+f.base+"/no.sock", "HERDR_PANE_ID=w9:p1", fmt.Sprintf("FAKE_SHELL_PID=%d", shellStandIn()), testChildEnv+"=1")
	var kept []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "LOOMATIC_LANE") || strings.HasPrefix(key, "DOTFILES_LANE") || strings.HasPrefix(key, "GIT_CONFIG_") ||
			strings.HasPrefix(key, "LANE_HEAVY_") || contains([]string{"CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CONFIG_DIR", "REX_BLOCK", "HERDR_ENV"}, key) {
			continue
		}
		kept = append(kept, entry)
	}
	kept, err := gokit.Constants(kept, f.constants)
	if err != nil {
		f.t.Fatal(err)
	}
	return gokit.With(kept, extra...)
}

// lane runs `lane args` here (bounded by 60 s); extra: KEY=VALUE entries. Its working directory is the test's home,
// no clone: a forwarded start's base bundle is made only from a clone there (#407), never from this repository.
func (f *forward) lane(args []string, extra ...string) laneRun {
	f.t.Helper()
	return f.laneIn(f.base, args, extra...)
}

// laneIn is lane run in the working directory dir.
func (f *forward) laneIn(dir string, args []string, extra ...string) laneRun {
	f.t.Helper()
	return runProgramIn(f.t, dir, f.laneBin, args, f.env(extra...))
}

func (f *forward) spawn(args []string, extra ...string) *spawned {
	f.t.Helper()
	// In its own session, so the test's end stops the forwarded start's ssh and peer processes with it (#425).
	return spawnProgram(f.t, f.laneBin, args, f.env(extra...))
}

// with is extra environment entries plus a constants override for one run.
func (f *forward) withConstants(overrides map[string]any, body func()) {
	saved := map[string]any{}
	for key, value := range f.constants {
		saved[key] = value
	}
	for key, value := range overrides {
		f.constants[key] = value
	}
	defer func() { f.constants = saved }()
	body()
}

func (f *forward) lines() []string {
	text := strings.TrimRight(fileText(f.calls), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func (f *forward) peerCalls() []string {
	var found []string
	for _, line := range f.lines() {
		if strings.HasPrefix(line, "box2: ") {
			found = append(found, line)
		}
	}
	return found
}

func (f *forward) sshArgvs() [][]string {
	var found [][]string
	for _, line := range strings.Split(strings.TrimRight(fileText(f.base+"/ssh-argv.log"), "\n"), "\n") {
		if line != "" {
			found = append(found, strings.Split(strings.TrimRight(line, "\x1f"), "\x1f"))
		}
	}
	return found
}

func readMap(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]any{}
	json.Unmarshal(data, &found)
	return found
}

func (f *forward) pointer(lane string) map[string]any {
	return readMap(f.t, f.lanes+"/"+lane+"/.meta/forward.json")
}

func (f *forward) peerRecord(lane string) map[string]any {
	return readMap(f.t, f.peer+"/"+lane+"/.meta/lane.json")
}

func assignmentOf(directory, lane string) map[string]any {
	found := map[string]any{}
	json.Unmarshal([]byte(fileText(directory+"/"+lane+"/.meta/assignment.json")), &found)
	return found
}

// nameResult is the lane's assignment record naming path, on its machine, every caller's cursor dropped.
func (f *forward) nameResult(lane, path string) string {
	local := exists(f.lanes + "/" + lane + "/.meta/lane.json")
	for _, meta := range []string{f.peer + "/" + lane + "/.meta", f.lanes + "/" + lane + "/.meta"} {
		found, _ := filepath.Glob(globEscape(meta) + "/cursor-*")
		for _, cursor := range found {
			os.Remove(cursor)
		}
	}
	directory := f.peer
	if local {
		directory = f.lanes
	}
	assign(f.t, directory, lane, nowSeconds(), path, fmt.Sprintf("send-%s-%d", lane, time.Now().UnixNano()), nil)
	return path
}

// start starts lane on box2 (claude in the worktree); it must succeed.
func (f *forward) start(lane string, flags []string, extra ...string) laneRun {
	f.t.Helper()
	done := f.lane(append([]string{"start", lane, "--kind", "claude", "--cwd", f.worktree, "--machine", "box2"}, flags...), extra...)
	if done.code != 0 {
		f.t.Fatal(done)
	}
	return done
}

// originRepo is a checkout whose origin is git@github.com:example-user/example-repo.git.
func (f *forward) originRepo() string {
	repo := f.base + "/git-origin"
	if !exists(repo) {
		gitRepo(f.t, repo, "git@github.com:example-user/example-repo.git")
	}
	return repo
}
