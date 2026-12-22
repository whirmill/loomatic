package lane

// RemoteRexTestCase of tools/mux/tests/lane/test_lane_sub_coordinator_tree.py: the Rex fixture with a Rex host box2
// (its own fake Rex state and lane state directory) reached through fake_forwarding.py's REX_HOST_SSH and
// REX_HOST_ZSH, ssh dropping the caller's pane and lane variables as sshd does.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const (
	rexHostSSH = "#!/bin/sh\nfor last; do :; done\ntarget=\"\"\nwhile [ $# -gt 1 ]; do case \"$1\" in -o) shift 2 ;; *) target=\"$1\"; shift ;; esac; done\n" +
		"echo \"ssh $target: $last\" >> \"$FAKE_SSH_LOG\"\n" +
		"if [ -n \"$FAKE_SSH_DOWN\" ]; then echo \"ssh: connect to host box2.lan port 22: Connection refused\" >&2; exit 255; fi\n" +
		"if [ -n \"$FAKE_SSH_DROP\" ] && [ -e \"$FAKE_SSH_DROP\" ]; then rm -f \"$FAKE_SSH_DROP\"; sh -c \"$last\" > /dev/null; " +
		"echo \"Connection to box2.lan closed by remote host.\" >&2; exit 255; fi\nexec sh -c \"$last\"\n"
	rexHostZsh = "#!/bin/sh\n# zsh -lc '<command>': run it with sh, as the host (its state directory).\n[ \"$1\" = \"-lc\" ] || exit 2\n" +
		"export XDG_STATE_HOME=\"$FAKE_PEER_XDG\" FAKE_ON_PEER=1\nif [ -n \"$FAKE_HANG\" ]; then exec sleep 60; fi\nexec sh -c \"$2\"\n"
	// sshStripLaneEnv is SSH_STRIP_LANE_ENV_WRAPPER: never forward the caller's lane or pane variables, as sshd.
	sshStripLaneEnv = "#!/bin/sh\nfor name in $(env | sed -nE 's/^((LOOMATIC_LANE|DOTFILES_LANE)[^=]*)=.*/\\1/p'); do unset \"$name\"; done\n" +
		"unset REX_BLOCK HERDR_PANE_ID HERDR_ENV CLAUDE_CODE_SESSION_ID CODEX_THREAD_ID ANTIGRAVITY_CONVERSATION_ID\n" +
		"exec \"$(dirname \"$0\")/ssh-real\" \"$@\"\n"
)

type remoteRex struct {
	*rexSub
	peerState, peerHome, peerLanes, peerDir, peerLog, sshLog string
}

func newRemoteRex(t *testing.T) *remoteRex {
	s := newRexSub(t)
	r := &remoteRex{rexSub: s, peerState: s.tmp + "/rex-peer-state.json", peerHome: s.tmp + "/peer-state", peerDir: s.tmp + "/peer",
		peerLog: s.tmp + "/rex-peer-calls.jsonl", sshLog: s.tmp + "/ssh-calls.log"}
	r.peerLanes = r.peerHome + "/lane"
	self, _ := os.Executable()
	writeScript(t, s.bin+"/rex", "#!/bin/sh\n"+laneFakeEnv+"=rex-route REX_ROUTE_STATE='"+s.state+"' REX_ROUTE_PEER='"+r.peerState+"' exec '"+self+"' \"$@\"\n")
	writeScript(t, s.bin+"/ssh-real", rexHostSSH)
	writeScript(t, s.bin+"/ssh", sshStripLaneEnv)
	writeScript(t, s.bin+"/zsh", rexHostZsh)
	os.MkdirAll(r.peerDir, 0o755)
	os.WriteFile(r.peerLog, nil, 0o644)
	s.writeJSON(r.peerState, map[string]any{"session": nil, "sessions": []any{}, "prefix": "p", "serial": 0, "windows": []any{}, "pids": []any{},
		"dir": r.peerDir, "log": r.peerLog, "blocks": map[string]any{}})
	s.fixed = append(s.fixed, "FAKE_REX_PEER_STATE="+r.peerState, "FAKE_PEER_XDG="+r.peerHome, "FAKE_SSH_LOG="+r.sshLog)
	t.Cleanup(func() { // the host's fake agents this test started: their process groups, by the PIDs its state recorded
		state := map[string]any{}
		json.Unmarshal([]byte(fileText(r.peerState)), &state)
		for _, pid := range anyList(state["pids"]) {
			if number, ok := pid.(float64); ok && number > 1 {
				syscall.Kill(-int(number), syscall.SIGKILL)
			}
		}
	})
	return r
}

// nameResult is lane name's assignment record on its machine (the host's, or here for a lane started here), naming
// path; the cursors kept here go too.
func (r *remoteRex) nameResult(name, path string) string {
	local := exists(r.lanes + "/" + name + "/.meta/lane.json")
	for _, meta := range []string{r.peerLanes + "/" + name + "/.meta", r.lanes + "/" + name + "/.meta"} {
		found, _ := filepath.Glob(globEscape(meta) + "/cursor-*")
		for _, cursor := range found {
			os.Remove(cursor)
		}
	}
	directory := r.peerLanes
	if local {
		directory = r.lanes
	}
	assign(r.t, directory, name, nowSeconds(), path, fmt.Sprintf("send-%s-%d", name, time.Now().UnixNano()), nil)
	return path
}

// wrapExecutable is wrap_executable: bin/name moved to bin/real, body written in its place.
func (r *remoteRex) wrapExecutable(name, real, body string) {
	os.Rename(r.bin+"/"+name, r.bin+"/"+real)
	writeScript(r.t, r.bin+"/"+name, body)
}
