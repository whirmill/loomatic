package lane

// The fakes of test_lane_forwarding.py (tools/mux/tests/fakes/fake_forwarding.py's FAKE_HERDR, FAKE_CODEX and
// OTHER_INTERFACE), run as this test binary (LANE_TEST_FAKE): a Herdr that answers as this machine or as the saved
// machine box2 (FAKE_ON_PEER), a Codex queue that logs where it ran, and a lane engine speaking another forwarding
// interface (FAKE_INTERFACE). The ssh and zsh fakes stay shell scripts (forwardSSH, forwardZsh).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var forwardFakes = map[string]func([]string) int{
	"herdr-forward":  herdrForwardMain,
	"codex-log":      codexLogMain,
	"lane-interface": laneInterfaceMain,
	"old-peer":       oldPeerMain,
}

func forwardOut(result any) int {
	data, _ := json.Marshal(map[string]any{"result": result})
	fmt.Println(string(data))
	return 0
}

func forwardFail(code string) int {
	data, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code}})
	fmt.Fprintln(os.Stderr, string(data))
	return 1
}

// herdrForwardMain is FAKE_HERDR of fake_forwarding.py.
func herdrForwardMain(args []string) int {
	where := "local"
	if os.Getenv("FAKE_ON_PEER") != "" {
		where = "box2"
	}
	saved := orDefault(os.Getenv("FAKE_SAVED_SESSION"), "default")
	session := "default"
	if len(args) > 1 && args[0] == "--machine" {
		where, args, session = args[1], args[2:], saved
	} else if len(args) > 1 && args[0] == "--session" {
		session, args = args[1], args[2:]
	}
	appendLine(os.Getenv("FAKE_LOG"), where+": herdr "+strings.Join(args, " "))
	appendLine(os.Getenv("FAKE_ROUTE_LOG"), where+"/"+session+": "+strings.Join(args, " "))
	dir := os.Getenv("FAKE_DIR")
	sessionFile := func(name string) string {
		if session != "default" {
			name += "." + session
		}
		return filepath.Join(dir, name)
	}
	gone := exists(sessionFile("gone"))
	pane := orDefault(os.Getenv("FAKE_PANE"), "w1:p2")
	cmd := strings.Join(args[:min(2, len(args))], " ")
	arg := func(index int) string {
		if index < len(args) {
			return args[index]
		}
		return ""
	}
	if gate := os.Getenv("FAKE_AGENT_GET_GATE"); cmd == "agent get" && where == "local" && gate != "" {
		// Once a start of the name is in flight here (its admission entry), its check waits for the gate (30 s at most).
		found, _ := filepath.Glob(globEscape(os.Getenv("XDG_STATE_HOME")) + "/lane/.admission/" + arg(2) + ".*.json")
		for deadline := time.Now().Add(30 * time.Second); len(found) > 0 && !exists(gate) && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond) // sleep poll: until the gate exists (30 s at most)
		}
	}
	if (cmd == "workspace create" || cmd == "tab create") && os.Getenv("FAKE_CREATE_DELAY") != "" {
		// sleep fake: the fake herdr's scripted slow create (FAKE_CREATE_DELAY)
		time.Sleep(time.Duration(envSeconds("FAKE_CREATE_DELAY") * float64(time.Second)))
	}
	trusted := exists(dir + "/trusted")
	startedAny, _ := filepath.Glob(globEscape(dir) + "/" + filepath.Base(sessionFile("started-")) + "*")
	switch {
	case cmd == "machine list":
		box := map[string]any{"id": "abc", "label": "box2", "target": orDefault(os.Getenv("FAKE_SAVED_TARGET"), "me@box"), "enabled": true}
		if os.Getenv("FAKE_NO_SAVED_SESSION") == "" {
			box["session"] = saved
		}
		hosts := []any{box, map[string]any{"id": "def", "label": "off", "target": "me@off", "enabled": false, "session": "default"}}
		if os.Getenv("FAKE_BOX3") != "" { // a third saved machine: box2's peer, reached as me@box3 (placement, #407)
			hosts = append(hosts, map[string]any{"id": "ghi", "label": "box3", "target": "me@box3", "enabled": true, "session": saved})
		}
		if os.Getenv("FAKE_SAVED_LOCAL") != "" { // a saved machine labeled like this one's reserved name
			hosts = append(hosts, map[string]any{"id": "jkl", "label": "Local", "target": "me@local", "enabled": true, "session": saved})
		}
		data, _ := json.Marshal(hosts)
		fmt.Println(string(data))
		return 0
	case cmd == "pane list":
		if os.Getenv("FAKE_PANE_LIST_FAIL") != "" && os.Getenv("FAKE_ON_PEER") != "" { // box2's Herdr does not answer
			fmt.Fprintln(os.Stderr, "herdr: cannot reach the server")
			return 1
		}
		if os.Getenv("FAKE_BAD_PANE_LIST") != "" && os.Getenv("FAKE_ON_PEER") != "" {
			return forwardOut(map[string]any{})
		}
		var rows []any
		if !(gone && where != "local") {
			id := "w9:p1"
			if where != "local" {
				id = pane
			}
			var label any
			if value, ok := os.LookupEnv("FAKE_PANE_LABEL"); ok {
				label = value
			}
			var session any
			if value := os.Getenv("FAKE_PANE_SESSION"); where == "local" && value != "" { // the agent session of the caller's pane
				session = map[string]any{"value": value}
			}
			rows = append(rows, map[string]any{"pane_id": id, "workspace_id": "w9", "agent_session": session, "label": label})
		}
		if also := os.Getenv("FAKE_PEER_ALSO"); where != "local" && also != "" {
			rows = append(rows, map[string]any{"pane_id": also, "workspace_id": "w9", "agent_session": nil})
		}
		if also := os.Getenv("FAKE_LOCAL_ALSO"); where == "local" && also != "" { // the lanes started here (their pane)
			rows = append(rows, map[string]any{"pane_id": also, "workspace_id": "w9", "agent_session": nil})
		}
		return forwardOut(map[string]any{"panes": orEmptyList(rows)})
	case cmd == "workspace list":
		if where == "local" {
			return forwardOut(map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w9", "label": "example-repo", "number": 3}}})
		}
		rows := []any{map[string]any{"workspace_id": "w2", "label": "~", "number": 1}}
		if os.Getenv("FAKE_NO_PROJECT") == "" || exists(dir+"/project") {
			rows = append(rows, map[string]any{"workspace_id": "w1", "label": "example-repo", "number": 2})
		}
		return forwardOut(map[string]any{"workspaces": rows})
	case cmd == "workspace create":
		os.WriteFile(dir+"/project", nil, 0o644)
		return forwardOut(map[string]any{"workspace": map[string]any{"workspace_id": "w1"}, "tab": map[string]any{"tab_id": "w1:t1"},
			"root_pane": map[string]any{"pane_id": "w1:p2"}})
	case cmd == "tab rename":
		return forwardOut(map[string]any{})
	case cmd == "tab create":
		return forwardOut(map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	case cmd == "agent get" && !(exists(sessionFile("started-"+arg(2))) || (strings.Contains(arg(2), ":") && len(startedAny) > 0)):
		return forwardFail("agent_not_found")
	case cmd == "agent start" && os.Getenv("FAKE_TRUST") != "" && !trusted:
		os.WriteFile(sessionFile("started-"+arg(2)), nil, 0o644)
		return forwardFail("agent_not_ready")
	case cmd == "agent read" && os.Getenv("FAKE_TRUST") == "agy" && !trusted:
		fmt.Println("Accessing workspace:\n/remote/worktree\nDo you trust the contents of this project?\n> Yes, I trust this folder\n  No, exit\n↑/↓ Navigate · enter Confirm")
		return 0
	case cmd == "agent read" && os.Getenv("FAKE_TRUST") != "" && !trusted:
		cursor := exists(dir + "/cursor")
		no, yes := " ❯", "  "
		if cursor {
			no, yes = "  ", " ❯"
		}
		fmt.Println(" Accessing workspace:\n /remote/worktree\n Quick safety check: Is this a project you created or one you trust? (Like your own code.)\n" +
			" Security guide\n" + no + " No, exit\n" + yes + " Yes, I trust this folder\n Enter to confirm · Esc to cancel")
		return 0
	case cmd == "agent send-keys":
		for _, key := range args[min(3, len(args)):] {
			if key == "down" {
				os.WriteFile(dir+"/cursor", nil, 0o644)
			} else if key == "enter" && (exists(dir+"/cursor") || os.Getenv("FAKE_TRUST") == "agy") {
				os.WriteFile(dir+"/trusted", nil, 0o644)
			}
		}
		return forwardOut(map[string]any{"type": "ok"})
	case cmd == "agent read" && os.Getenv("FAKE_BANNER") != "" && where != "local" && exists(sessionFile("started-"+arg(2))) &&
		fileText(sessionFile("started-"+arg(2))) == os.Getenv("FAKE_BANNER_KIND"):
		fmt.Println("Opus 5.5 · Claude Max\n" + os.Getenv("FAKE_BANNER"))
		return 0
	case cmd == "pane rename" || cmd == "agent start" || cmd == "pane close":
		if cmd == "agent start" {
			if os.Getenv("FAKE_START_FAIL") != "" {
				return forwardFail("agent_launch_failed")
			}
			kind := ""
			for index, word := range args {
				if word == "--kind" && index+1 < len(args) {
					kind = args[index+1]
					break
				}
			}
			os.WriteFile(sessionFile("started-"+arg(2)), []byte(kind), 0o644)
			if os.Getenv("FAKE_RESTARTS") != "" {
				os.Remove(sessionFile("gone"))
			}
		}
		if cmd == "pane close" {
			os.WriteFile(sessionFile("gone"), nil, 0o644)
		}
		return forwardOut(map[string]any{})
	case cmd == "pane run":
		return 0
	case cmd == "agent read":
		fmt.Println("Opus 5.5 · Claude Max")
		return 0
	case cmd == "agent get":
		status := orDefault(os.Getenv("FAKE_STATE"), "idle")
		if exists(sessionFile("settled")) {
			status = "idle"
		}
		if gone {
			return forwardFail("agent_not_found")
		}
		agent := map[string]any{"pane_id": pane, "name": nil, "agent_status": status}
		if reported := os.Getenv("FAKE_AGENT_SESSION"); reported != "" && !strings.Contains(arg(2), ":") {
			agent["name"] = arg(2)
			agent["agent_session"] = map[string]any{"source": "herdr:claude", "agent": "claude", "kind": "id", "value": reported}
		}
		return forwardOut(map[string]any{"agent": agent})
	case cmd == "agent wait":
		var until []string
		for index, word := range args {
			if word == "--until" && index+1 < len(args) {
				until = append(until, args[index+1])
			}
		}
		if len(until) == 1 && until[0] == "blocked" {
			return forwardFail("timeout")
		}
		if len(until) > 0 && until[0] == "working" {
			return forwardOut(map[string]any{"agent": map[string]any{"agent_status": "working"}})
		}
		if os.Getenv("FAKE_SETTLE_ON_CLOSE") != "" {
			os.WriteFile(sessionFile("settled"), nil, 0o644)
			return forwardOut(map[string]any{"agent": map[string]any{"agent_status": "idle"}})
		}
		return forwardOut(map[string]any{"agent": map[string]any{"agent_status": orDefault(os.Getenv("FAKE_STATE"), "idle")}})
	case cmd == "agent prompt":
		return forwardOut(map[string]any{"agent": map[string]any{"agent_status": "working"}})
	case cmd == "session list" && os.Getenv("FAKE_NO_SESSIONS") == "":
		var rows []any
		for _, name := range []string{"default", "review"} {
			rows = append(rows, map[string]any{"name": name, "default": name == "default", "running": true,
				"socket_path": "/fake/" + where + "/" + name + ".sock"})
		}
		data, _ := json.Marshal(map[string]any{"sessions": rows})
		fmt.Println(string(data))
		return 0
	case cmd == "pane process-info" && os.Getenv("FAKE_SHELL_PID") != "":
		var pid int
		fmt.Sscan(os.Getenv("FAKE_SHELL_PID"), &pid)
		return forwardOut(map[string]any{"process_info": map[string]any{"shell_pid": pid}})
	}
	return forwardFail("unexpected")
}

// codexLogMain is FAKE_CODEX: the queue logs where it ran and its argv.
func codexLogMain(args []string) int {
	data, _ := json.Marshal(map[string]any{"peer": os.Getenv("FAKE_ON_PEER") != "", "argv": args})
	appendLine(os.Getenv("FAKE_DIR")+"/codex.log", string(data))
	return 0
}

// laneInterfaceMain is OTHER_INTERFACE: the lane engine (launched for Herdr) speaking forwarding interface
// FAKE_INTERFACE, as a checkout of another version would.
func laneInterfaceMain(args []string) int {
	var number int
	fmt.Sscan(os.Getenv("FAKE_INTERFACE"), &number)
	ForwardInterface = func() int { return number }
	os.Unsetenv(laneFakeEnv) // the lanes it runs (box2's, through ssh) are this version's
	return Main(args, "herdr")
}
