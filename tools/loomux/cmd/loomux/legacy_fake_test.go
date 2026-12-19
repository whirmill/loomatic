package main

// test_mux_herdr_provider.py's SERVICE_HERDR, a child mode of this test binary (NEUTRAL_FAKE=legacy-herdr): the herdr
// CLI the LegacyServicePaneTests run herdr-service against. Its state (FAKE_STATE) is changed under a lock beside it;
// every call is logged (FAKE_LOG, one line of its words); FAKE_* variables inject replacements, lock probes, failures
// and the panes' answers.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

func legacyFail(code string) int {
	data, _ := json.Marshal(obj{"error": obj{"code": code}})
	fmt.Fprintln(os.Stderr, string(data))
	return 1
}

func appendLog(line string) {
	if file, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		file.WriteString(line + "\n")
		file.Close()
	}
}

// withFlock runs fn holding path's flock (how; LOCK_NB with a failure when it is held).
func withFlock(path string, how int, fn func() error) error {
	handle, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer handle.Close()
	if err := syscall.Flock(int(handle.Fd()), how); err != nil {
		return err
	}
	return fn()
}

func normWorkspaces(state map[string]any) []any {
	raw, ok := state["workspaces"].([]any)
	if !ok {
		raw = []any{obj{"workspace_id": "w1", "label": "work"}, obj{"workspace_id": "w7"}}
	}
	rows := []any{}
	for _, row := range raw {
		if id, ok := row.(string); ok {
			rows = append(rows, obj{"workspace_id": id})
		} else {
			copied := obj{}
			for key, value := range row.(map[string]any) {
				copied[key] = value
			}
			rows = append(rows, copied)
		}
	}
	return rows
}

func option(args []string, flag string) string {
	if index := slices.Index(args, flag); index >= 0 && index+1 < len(args) {
		return args[index+1]
	}
	return ""
}

func fakeLegacyHerdr(args []string) int {
	path := os.Getenv("FAKE_STATE")
	appendLog(strings.Join(args, " "))
	if len(args) < 2 {
		return legacyFail("unexpected")
	}
	group, verb := args[0], args[1]
	call := group + " " + verb
	services := filepath.Join(os.Getenv("XDG_STATE_HOME"), "herdr-service")
	if call == os.Getenv("FAKE_REPLACE_ON") {
		err := withFlock(filepath.Join(services, ".lock"), syscall.LOCK_EX|syscall.LOCK_NB, func() error {
			return os.WriteFile(filepath.Join(services, "web.json"), []byte(os.Getenv("FAKE_REPLACEMENT")), 0o644)
		})
		if err != nil { // no global lock across an RPC: Python's BlockingIOError
			fmt.Fprintln(os.Stderr, "BlockingIOError:", err)
			return 1
		}
	}
	if call == os.Getenv("FAKE_LOCK_PROBE_ON") { // is herdr-service's global record lock held across this call?
		held := "free"
		if withFlock(filepath.Join(services, ".lock"), syscall.LOCK_EX|syscall.LOCK_NB, func() error { return nil }) != nil {
			held = "held"
		}
		appendLog(fmt.Sprintf("probe: lock %s during %s", held, call))
	}
	if call == os.Getenv("FAKE_FAIL_ON") {
		return legacyFail("injected_failure")
	}
	if call == "workspace create" && os.Getenv("FAKE_WS_CREATE_DELAY") != "" {
		var seconds float64
		fmt.Sscan(os.Getenv("FAKE_WS_CREATE_DELAY"), &seconds)
		time.Sleep(time.Duration(seconds * float64(time.Second)))
	}
	var created any
	code := 0
	withFlock(path+".lock", syscall.LOCK_EX, func() error {
		created, code = legacyLocked(path, args)
		return nil
	})
	if code != 0 || created == nil {
		return code
	}
	if old := os.Getenv("FAKE_CLOSED_DURING_CREATE"); old != "" {
		closing := exec.Command(os.Getenv("FAKE_SERVICE_TOOL"), "closed", old)
		closing.Env = os.Environ()
		var cleaned []string
		for _, entry := range closing.Env {
			if !strings.HasPrefix(entry, fakeMarker+"=") {
				cleaned = append(cleaned, entry)
			}
		}
		closing.Env = cleaned
		if closing.Run() != nil {
			return 1
		}
	}
	printJSON(obj{"result": created})
	return 0
}

// legacyLocked answers one call over the state (the lock held); a tab create's result comes back to print after it.
func legacyLocked(path string, args []string) (any, int) {
	var state map[string]any
	data, _ := os.ReadFile(path)
	if json.Unmarshal(data, &state) != nil {
		return nil, 3
	}
	panes, _ := state["panes"].(map[string]any)
	pane := func(id string) map[string]any { found, _ := panes[id].(map[string]any); return found }
	save := func() {
		data, _ := json.Marshal(state)
		scratch := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
		os.WriteFile(scratch, data, 0o644)
		os.Rename(scratch, path)
	}
	out := func(result any, persist bool) (any, int) {
		if persist {
			save()
		}
		printJSON(obj{"result": result})
		return nil, 0
	}
	rows := normWorkspaces(state)
	known := map[string]bool{}
	for _, row := range rows {
		known[fmt.Sprint(row.(obj)["workspace_id"])] = true
	}
	switch args[0] + " " + args[1] {
	case "workspace list":
		return out(obj{"workspaces": rows}, false)
	case "workspace create":
		label := option(args, "--label")
		serial, _ := state["ws_serial"].(float64)
		serial++
		state["ws_serial"] = serial
		id := fmt.Sprintf("ws%d", int(serial))
		idle := id + ":idle"
		row := obj{"workspace_id": id}
		if label != "" {
			row["label"] = label
		}
		state["workspaces"] = append(rows, row)
		panes[idle] = obj{"fg": []any{}, "tab": id + ":t0", "shell": 9000 + int(serial)}
		workspace := any(row)
		if os.Getenv("FAKE_BAD_WS_SHAPE") == "1" {
			workspace = obj{}
		}
		return out(obj{"workspace": workspace, "tab": obj{"tab_id": id + ":t0"}, "root_pane": obj{"pane_id": idle}}, true)
	case "pane list":
		ids := make([]string, 0, len(panes))
		for id := range panes {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		listed := []any{}
		for _, id := range ids {
			listed = append(listed, obj{"pane_id": id, "label": pane(id)["label"], "tab_id": pane(id)["tab"]})
		}
		return out(obj{"panes": listed}, false)
	case "pane get":
		if pane(args[2]) == nil {
			return nil, legacyFail("pane_not_found")
		}
		return out(obj{"pane": obj{"pane_id": args[2], "label": pane(args[2])["label"]}}, false)
	case "notification show":
		return out(obj{}, true)
	case "tab create":
		if !known[option(args, "--workspace")] {
			return nil, legacyFail("workspace_not_found")
		}
		list, _ := state["created"].([]any)
		n := len(list) + 1
		id := fmt.Sprintf("w1:p%d", n)
		state["created"] = append(list, id)
		panes[id] = obj{"fg": []any{}, "tab": fmt.Sprintf("w1:t%d", n), "shell": 1000 + n}
		save()
		return obj{"tab": obj{"tab_id": fmt.Sprintf("w1:t%d", n)}, "root_pane": obj{"pane_id": id}}, 0
	case "pane rename":
		pane(args[2])["label"] = args[3]
		return out(obj{}, true)
	case "pane send-keys":
		if os.Getenv("FAKE_STUBBORN") != "1" {
			pane(args[2])["fg"] = []any{}
		}
		return out(obj{}, true)
	case "pane run":
		if os.Getenv("FAKE_RUN_IDLE") != "1" { // 1: the typed command never begins
			pane(args[2])["fg"] = []any{101}
		}
		return out(obj{}, true)
	case "pane wait-output":
		switch {
		case os.Getenv("FAKE_READY") == "never":
			return nil, legacyFail("timeout")
		case os.Getenv("FAKE_MATCHED_RUNNER") != "": // the first match: a line of the runner's header
			var record map[string]any
			data, _ := os.ReadFile(filepath.Join(os.Getenv("XDG_STATE_HOME"), "herdr-service",
				os.Getenv("FAKE_MATCHED_RUNNER")+".json"))
			json.Unmarshal(data, &record)
			return out(obj{"matched_line": fmt.Sprintf("herdr-service web (%v): restart policy: runs once", record["token"])}, false)
		}
		return out(obj{}, false)
	case "pane process-info":
		id := option(args, "--pane")
		info := pane(id)
		if info == nil {
			return nil, legacyFail("pane_not_found")
		}
		var shell any = 999
		if value, ok := info["shell"]; ok {
			shell = value
		}
		if os.Getenv("FAKE_NO_SHELL_PID") != "" {
			shell = nil
		}
		foreground := []any{obj{"pid": shell}}
		fg, _ := info["fg"].([]any)
		for _, pid := range fg {
			foreground = append(foreground, obj{"pid": pid})
		}
		return out(obj{"process_info": obj{"shell_pid": shell, "foreground_processes": foreground}}, false)
	case "pane read":
		outputs, _ := state["output"].(map[string]any)
		lines, _ := outputs[args[2]].([]any)
		if len(lines) == 0 {
			lines = []any{"Traceback: port 8000 already in use"}
		}
		var text []string
		for _, line := range lines {
			text = append(text, fmt.Sprint(line))
		}
		fmt.Println(strings.Join(text, "\n"))
		return nil, 0
	case "pane close":
		delete(panes, args[2])
		return out(obj{}, true)
	}
	return nil, legacyFail("unexpected")
}
