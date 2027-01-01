package lane

// The old peer of #650: the lane installed from main (testdata/oldpeer/SOURCE names its commit; testdata/oldpeer5 is
// the one of #649, a lane of interface 5), modeled by the
// request/response transcripts testdata/oldpeer/record.sh recorded from it, never by this version's code with another
// ForwardInterface. oldPeerMain replays them as `lane forwarded --interface N` on the saved machine (REMOTE_TOOL
// old-peer), rebinding the request's slots: its transport nonce, its start nonce and its lane's name.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	oldPeerNonce      = "abababababababababababababababab"
	oldPeerStartNonce = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
)

type oldPeerRequest struct {
	Interface int `json:"interface"`
	Match     struct {
		Command string `json:"command"`
		Seat    bool   `json:"seat"`
	} `json:"match"`
	Envelope map[string]any `json:"envelope"`
}

type oldPeerResponse struct {
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

// oldPeerDir is the transcripts' directory.
func oldPeerDir(t *testing.T) string {
	t.Helper()
	return oldPeerDirOf(t, "oldpeer")
}

// oldPeerDirOf is the transcripts' directory testdata/<name>: oldpeer (#650, a lane of interface 4) or oldpeer5 (#649,
// the lane of interface 5 from main before the class verbs).
func oldPeerDirOf(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil || !isDir(path) {
		t.Fatal("no old-peer transcripts", err)
	}
	return path
}

// installOldPeer puts the replaying old peer in bin: its REMOTE_TOOL is old-peer, and the runs need oldPeerEnv.
func installOldPeer(t *testing.T, bin string) string {
	t.Helper()
	return installOldPeerOf(t, bin, "oldpeer")
}

// installOldPeerOf is installOldPeer replaying testdata/<name>.
func installOldPeerOf(t *testing.T, bin, name string) string {
	t.Helper()
	writeScript(t, bin+"/old-peer", fakeWrapper("old-peer"))
	return "FAKE_OLD_PEER=" + oldPeerDirOf(t, name)
}

// oldPeerMain is the old peer's `forwarded --interface N`: the recorded answer of the request of that interface and
// that command (a start carrying a seat or not); a request of an interface above the old peer's is refused before it
// reads anything, as any envelope of it. Placement's probe (`locate --probe`), which no transcript records, is this
// version's answer at interface 4.
func oldPeerMain(args []string) int {
	if len(args) != 3 || args[0] != "forwarded" || args[1] != "--interface" {
		fmt.Fprintln(os.Stderr, "old peer: only `forwarded --interface N` is recorded", args)
		return 99
	}
	iface, _ := strconv.Atoi(args[2])
	line, _ := io.ReadAll(os.Stdin)
	envelope := map[string]any{}
	json.Unmarshal([]byte(strings.SplitN(string(line), "\n", 2)[0]), &envelope)
	argv, _ := envelope["argv"].([]any)
	command, lane := "", ""
	if len(argv) > 0 {
		command, _ = argv[0].(string)
	}
	if len(argv) > 1 {
		lane, _ = argv[1].(string)
	}
	start, _ := envelope["start"].(map[string]any)
	taken, _ := start["taken"].(map[string]any)
	_, seat := start["panel_seat"]
	if _, primary := taken["panel_primary"]; primary {
		seat = true
	}
	directory := os.Getenv("FAKE_OLD_PEER")
	found, _ := filepath.Glob(filepath.Join(directory, "requests", "*.json"))
	for _, path := range found {
		var request oldPeerRequest
		var response oldPeerResponse
		data, _ := os.ReadFile(path)
		json.Unmarshal(data, &request)
		data, err := os.ReadFile(filepath.Join(directory, "responses", filepath.Base(path)))
		if err != nil || json.Unmarshal(data, &response) != nil || request.Interface != iface {
			continue
		}
		refusedUnread := strings.Contains(response.Stdout, `"error":"interface"`)
		if !refusedUnread && (request.Match.Command != command || request.Match.Seat != seat) {
			continue
		}
		recorded, _ := request.Envelope["argv"].([]any)
		rebind := func(text string) string {
			if nonce, ok := envelope["nonce"].(string); ok {
				text = strings.ReplaceAll(text, oldPeerNonce, nonce)
			}
			if nonce, ok := start["nonce"].(string); ok {
				text = strings.ReplaceAll(text, oldPeerStartNonce, nonce)
			}
			if len(recorded) > 1 && lane != "" {
				name, _ := recorded[1].(string)
				text = strings.ReplaceAll(text, `"`+name+`"`, `"`+lane+`"`)
				text = strings.ReplaceAll(text, " "+name+" ", " "+lane+" ")
			}
			return text
		}
		fmt.Fprint(os.Stdout, rebind(response.Stdout))
		fmt.Fprint(os.Stderr, rebind(response.Stderr))
		return response.Exit
	}
	if command == "locate" { // placement's probe, never recorded: this version's answer, at the old peer's interface
		self, _ := os.Executable()
		child := exec.Command(self, args...)
		child.Env = append(os.Environ(), laneFakeEnv+"=lane-interface", "FAKE_INTERFACE=4")
		child.Stdin, child.Stdout, child.Stderr = bytes.NewReader(line), os.Stdout, os.Stderr
		if err := child.Run(); err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				return exit.ExitCode()
			}
			return 99
		}
		return 0
	}
	fmt.Fprintf(os.Stderr, "old peer: no transcript of %s (seat %v) at interface %d\n", command, seat, iface)
	return 99
}
