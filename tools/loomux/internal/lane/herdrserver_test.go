package lane

// FAKE_HERDR_SERVER of tools/mux/tests/fakes/fake_mux_fixtures.py: a Herdr over the JSON state in FAKE_STATE (panes,
// agents on them, dialogs), each call logged to FAKE_LOG; this test binary's mode (LANE_TEST_FAKE=herdr-server).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type herdrServer struct {
	path  string
	state map[string]any
	args  []string
}

// save replaces the state whole (a sibling file renamed over it): a concurrent reader never sees it truncated.
func (s *herdrServer) save() {
	if s.path == "" {
		return // no state file: nothing to save, and no scratch file left in the working directory
	}
	data, _ := json.Marshal(s.state)
	scratch := fmt.Sprintf("%s.%d.tmp", s.path, os.Getpid())
	if os.WriteFile(scratch, data, 0o644) == nil {
		os.Rename(scratch, s.path)
	}
}

// lockedHerdrServer is herdrServerMain under the state's lock (<state>.lock beside it): each call reads, changes and
// saves the state with no other call in between, so concurrent calls (a watch's polls beside the test's own) never
// read a half-written state or save over each other's changes.
func lockedHerdrServer(args []string) int {
	state := os.Getenv("FAKE_STATE")
	if state == "" {
		return herdrServerMain(args)
	}
	lock, err := os.OpenFile(strings.TrimSuffix(state, filepath.Ext(state))+".lock", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		panic(err)
	}
	defer lock.Close()
	syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	return herdrServerMain(args)
}

func (s *herdrServer) out(result any) int {
	s.save()
	data, _ := json.Marshal(map[string]any{"result": result})
	fmt.Println(string(data))
	return 0
}

func (s *herdrServer) fail(code string) int {
	data, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code}})
	fmt.Fprintln(os.Stderr, string(data))
	return 1
}

func (s *herdrServer) panes() []map[string]any {
	var found []map[string]any
	for _, item := range anyList(s.state["panes"]) {
		found = append(found, item.(map[string]any))
	}
	return found
}

func (s *herdrServer) setPanes(panes []map[string]any) {
	list := []any{}
	for _, pane := range panes {
		list = append(list, pane)
	}
	s.state["panes"] = list
}

func (s *herdrServer) pane(id string) map[string]any {
	for _, pane := range s.panes() {
		if pane["pane_id"] == id {
			return pane
		}
	}
	return nil
}

func (s *herdrServer) option(flag string) string {
	for index, word := range s.args[:max(0, len(s.args)-1)] {
		if word == flag {
			return s.args[index+1]
		}
	}
	return ""
}

func (s *herdrServer) has(word string) bool { return contains(s.args, word) }

// mutateRecord is FAKE_RECORD_HOOK's change of lane-r's start record at point (reserve, start, wait, close, file-wait).
func (s *herdrServer) mutateRecord(point string) {
	phase, action, _ := strings.Cut(os.Getenv("FAKE_RECORD_HOOK"), ":")
	if phase != point {
		return
	}
	record := filepath.Join(os.Getenv("XDG_STATE_HOME"), "lane", "lane-r", ".meta", "lane.json")
	switch action {
	case "empty":
		if fileText(record) != "" {
			panic("start did not reserve with an empty file")
		}
		os.Remove(record)
		os.WriteFile(record, nil, 0o644)
	case "remove":
		os.Remove(record)
	case "replace":
		data := map[string]any{}
		json.Unmarshal([]byte(fileText(record)), &data)
		data["generation"], data["coordinator"] = "foreign-generation", "someone-else"
		if point == "close" {
			data["pane_id"] = "w2:p4"
			s.state["panes"] = append(anyList(s.state["panes"]), map[string]any{"pane_id": "w2:p4", "label": "lane-r",
				"agent": "lane-r", "status": "idle"})
		}
		out, _ := json.Marshal(data)
		scratch := strings.TrimSuffix(record, ".json") + ".test-scratch"
		os.WriteFile(scratch, out, 0o644)
		os.Rename(scratch, record)
	}
}

func herdrServerMain(args []string) int {
	s := &herdrServer{path: os.Getenv("FAKE_STATE"), state: map[string]any{}, args: args}
	json.Unmarshal([]byte(fileText(s.path)), &s.state)
	appendLine(os.Getenv("FAKE_LOG"), "herdr "+strings.Join(args, " "))
	if prefixed(args, "agent", "start") {
		data, _ := json.Marshal(args)
		appendLine(os.Getenv("FAKE_LOG")+".argv", string(data))
	}
	if len(args) < 2 {
		return s.fail("unexpected")
	}
	start := os.Getenv("FAKE_START")
	switch group, verb := args[0], args[1]; {
	case group == "pane" && verb == "list":
		return s.out(map[string]any{"panes": orEmptyList(anyList(s.state["panes"]))})
	case group == "tab" && verb == "create":
		s.mutateRecord("reserve")
		if os.Getenv("FAKE_RECORD_HOOK") == "reserve:empty" {
			return s.fail("tab_create_failed")
		}
		n := len(s.panes()) + 1
		env := map[string]any{}
		for index, word := range args[:len(args)-1] {
			if word == "--env" {
				key, value, _ := strings.Cut(args[index+1], "=")
				env[key] = value
			}
		}
		pane := map[string]any{"pane_id": fmt.Sprintf("w1:p%d", n), "tab_id": fmt.Sprintf("w1:t%d", n),
			"workspace_id": s.option("--workspace"), "label": nil, "agent_session": map[string]any{}, "env": env}
		if s.has("--cwd") {
			pane["cwd"] = s.option("--cwd")
		}
		s.state["panes"] = append(anyList(s.state["panes"]), pane)
		return s.out(map[string]any{"tab": map[string]any{"tab_id": pane["tab_id"]},
			"root_pane": map[string]any{"pane_id": pane["pane_id"]}})
	case group == "pane" && verb == "split":
		anchor := s.pane(args[2])
		if anchor == nil {
			return s.fail("pane_not_found")
		}
		if os.Getenv("FAKE_SPLIT_FAILS") != "" {
			return s.fail("injected_failure")
		}
		n := len(s.panes()) + 1
		for s.pane(fmt.Sprintf("w1:p%d", n)) != nil {
			n++
		}
		env := map[string]any{}
		for index, word := range args[:len(args)-1] {
			if word == "--env" {
				key, value, _ := strings.Cut(args[index+1], "=")
				env[key] = value
			}
		}
		pane := map[string]any{"pane_id": fmt.Sprintf("w1:p%d", n), "tab_id": anchor["tab_id"],
			"workspace_id": anchor["workspace_id"], "label": nil, "agent_session": map[string]any{}, "env": env,
			"cwd": s.option("--cwd"), "anchor": args[2], "side": s.option("--direction"), "focused": !s.has("--no-focus")}
		s.state["panes"] = append(anyList(s.state["panes"]), pane)
		return s.out(map[string]any{"type": "pane_info", "pane": pane})
	case group == "workspace" && verb == "list":
		workspaces := anyList(s.state["workspaces"])
		if len(workspaces) == 0 {
			workspaces = []any{map[string]any{"workspace_id": "w1", "label": "project", "number": 1},
				map[string]any{"workspace_id": "w2", "label": "other", "number": 2}}
		}
		return s.out(map[string]any{"workspaces": workspaces})
	case group == "pane" && verb == "rename":
		s.pane(args[2])["label"] = args[3]
		return s.out(map[string]any{"pane": map[string]any{}})
	case group == "agent" && verb == "start" && (start == "agy-trust" || start == "codex-trust"):
		return s.trustStart(start)
	case group == "agent" && verb == "start":
		pane := s.pane(s.option("--pane"))
		if start == "dialog" || start == "trust" {
			pane["agent"], pane["status"], pane["dialog"] = args[2], "blocked", 0.0
			s.save()
			return s.fail("agent_not_ready")
		}
		if start == "broken" {
			s.mutateRecord("start")
			return s.fail("agent_launch_failed")
		}
		if _, ok := s.state["busy"]; !ok {
			var busy float64
			fmt.Sscan(orDefault(os.Getenv("FAKE_BUSY"), "0"), &busy)
			s.state["busy"] = busy
		}
		if busy := s.state["busy"].(float64); busy > 0 {
			s.state["busy"] = busy - 1
			s.save()
			return s.fail("agent_pane_busy")
		}
		pane["agent"], pane["kind"] = args[2], s.option("--kind")
		pane["status"] = orDefault(os.Getenv("FAKE_STATUS"), "idle")
		return s.out(map[string]any{"agent": map[string]any{"name": args[2], "pane_id": pane["pane_id"]}})
	case group == "agent" && verb == "get":
		for _, pane := range s.panes() {
			agent, _ := pane["agent"].(string)
			unnamed := pyTruthy(pane["unnamed"])
			if agent != "" && (args[2] == pane["pane_id"] || (args[2] == agent && !unnamed)) {
				var name any = agent
				if unnamed {
					name = nil
				}
				return s.out(map[string]any{"agent": map[string]any{"name": name, "pane_id": pane["pane_id"],
					"agent_status": pane["status"]}})
			}
		}
		return s.fail("agent_not_found")
	case group == "notification" && verb == "show":
		return s.out(map[string]any{"type": "ok"})
	case group == "agent" && verb == "prompt":
		return s.out(map[string]any{"agent": map[string]any{"agent_status": "working"}})
	case group == "agent" && verb == "wait":
		return s.wait()
	case group == "agent" && verb == "read" && s.dialogPane() != nil:
		s.printDialog(s.dialogPane())
		return 0
	case group == "agent" && verb == "send-keys":
		return s.sendKeys()
	case group == "agent" && verb == "read" && os.Getenv("FAKE_SCREEN") == "error":
		fmt.Println("● Working on it\n■ stream error: unexpected status 401 Unauthorized\n› Ask Codex to do anything")
		return 0
	case group == "agent" && verb == "read" && os.Getenv("FAKE_SCREEN") == "banner" && s.bannerHere():
		fmt.Println("● Working on it\n" + os.Getenv("FAKE_BANNER") + "\n› Ask Codex to do anything")
		return 0
	case group == "agent" && verb == "read":
		if os.Getenv("FAKE_SCREEN") == "pi" {
			fmt.Println("0.0%/1.0M (auto)" + strings.Repeat(" ", 200) + "(zai) glm-5.3-flash • high")
		} else {
			fmt.Println("  Opus 5.5 · Claude Max")
		}
		return 0
	case group == "pane" && verb == "close":
		if args[2] == "w1:p2" {
			s.mutateRecord("close")
			if os.Getenv("FAKE_CLOSE") == "fail" {
				return s.fail("refused")
			}
		}
		var kept []map[string]any
		for _, pane := range s.panes() {
			if pane["pane_id"] != args[2] {
				kept = append(kept, pane)
			}
		}
		s.setPanes(kept)
		return s.out(map[string]any{"type": "ok"})
	case group == "pane" && verb == "run":
		if _, ok := s.state["send_refusals"]; !ok {
			var refusals float64
			fmt.Sscan(orDefault(os.Getenv("FAKE_SEND_FAIL"), "0"), &refusals)
			s.state["send_refusals"] = refusals
		}
		if refusals := s.state["send_refusals"].(float64); refusals > 0 {
			s.state["send_refusals"] = refusals - 1
			s.save()
			return s.fail(orDefault(os.Getenv("FAKE_SEND_CODE"), "pane_send_failed"))
		}
		pane := s.pane(args[2])
		pane["typed"] = append(anyList(pane["typed"]), args[3])
		env, _ := pane["env"].(map[string]any)
		_, marked := env["LOOMATIC_LANE"]
		pane["marked"] = append(anyList(pane["marked"]), marked)
		s.save()
		return 0
	case group == "agent" && verb == "rename":
		delete(s.pane(args[2]), "unnamed")
		return s.out(map[string]any{"type": "ok"})
	case group == "session" && verb == "list" && os.Getenv("FAKE_NO_SESSIONS") == "":
		var sessions []any
		for _, name := range []string{"default", "work"} {
			sessions = append(sessions, map[string]any{"name": name, "default": name == "default", "running": true,
				"socket_path": "/fake/" + name + ".sock"})
		}
		data, _ := json.Marshal(map[string]any{"sessions": sessions})
		fmt.Println(string(data))
		return 0
	case group == "pane" && verb == "process-info" && os.Getenv("FAKE_SHELL_PID") != "":
		var pid int
		fmt.Sscan(os.Getenv("FAKE_SHELL_PID"), &pid)
		return s.out(map[string]any{"process_info": map[string]any{"shell_pid": pid}})
	}
	return s.fail("unexpected")
}

func pyTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	}
	return true
}
