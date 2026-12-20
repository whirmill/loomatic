package main

// test_mux_neutral_env.py's fakes, as child modes of this test binary (NEUTRAL_FAKE names one; a wrapper script in a
// test's bin directory runs it under the CLI's name): FAKE_SERVICE_REX, FAKE_SERVICE_HERDR (its tabs run a real shell
// that evals the line `pane run` types), FAKE_JOB_HERDR, FAKE_ENV_DUMP_TOOL and FAKE_REX_ENV_DUMP.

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
	"testing"
)

const fakeMarker = "NEUTRAL_FAKE"

// installFake writes bin/<name>: a wrapper running this test binary as the fake kind.
func installFake(t *testing.T, bin, name, kind string) string {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(bin, name)
	script := fmt.Sprintf("#!/bin/sh\n%s=%s NEUTRAL_FAKE_NAME=%s exec '%s' \"$@\"\n", fakeMarker, kind, name, self)
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// runFake runs the fake NEUTRAL_FAKE names; ok false without one.
func runFake() (int, bool) {
	kind := os.Getenv(fakeMarker)
	if kind == "" {
		return 0, false
	}
	args := os.Args[1:]
	switch kind {
	case "rex-service":
		return fakeServiceRex(args), true
	case "herdr-service":
		return fakeServiceHerdr(args), true
	case "herdr-job":
		return fakeJobHerdr(args), true
	case "env-dump":
		return envDump(), true
	case "rex-env-dump":
		return rexEnvDump(args), true
	case "legacy-herdr":
		return fakeLegacyHerdr(args), true
	}
	return 2, true
}

func printJSON(value any) {
	data, _ := json.Marshal(value)
	fmt.Println(string(data))
}

func logArgs(variable string, args []string) {
	if path := os.Getenv(variable); path != "" {
		if file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			data, _ := json.Marshal(args)
			file.Write(append(data, '\n'))
			file.Close()
		}
	}
}

func prefix(args []string, words ...string) bool {
	return len(args) >= len(words) && slices.Equal(args[:len(words)], words)
}

type obj = map[string]any

func fakeServiceRex(args []string) int {
	if prefix(args, "--autostart=false") {
		args = args[1:]
	}
	logArgs("FAKE_REX_LOG", args)
	switch {
	case prefix(args, "ls", "--json"):
		printJSON(obj{"sessions": []any{obj{"session_id": "s:1", "label": "services"}}})
	case prefix(args, "window", "ls"):
		printJSON(obj{"windows": []any{}})
	case prefix(args, "window", "new"):
		printJSON(obj{"window_id": "w:1", "block_ids": []any{"b:1"}})
	case prefix(args, "block", "inspect") && len(args) > 2:
		printJSON(obj{"session_id": "s:1", "block": obj{"block_id": args[2], "window_id": "w:1"}})
	case prefix(args, "block", "call") && args[len(args)-1] == "process":
		foreground := []any{obj{"pid": 101}}
		if os.Getenv("FAKE_REX_IDLE") == "1" {
			foreground = []any{}
		}
		printJSON(obj{"foreground": foreground})
	case prefix(args, "send-key"), prefix(args, "block", "close"):
		fmt.Println("{}")
	case prefix(args, "capture"):
		fmt.Println("")
	case prefix(args, "whoami", "--json"):
		block := os.Getenv("REX_BLOCK")
		if block == "" {
			block = "b:0"
		}
		printJSON(obj{"session_id": "s:1", "block_id": block})
	default:
		fmt.Fprintf(os.Stderr, "fake rex: unexpected %v\n", args)
		return 2
	}
	return 0
}

func fakeServiceHerdr(args []string) int {
	recordEnv()
	logArgs("FAKE_HERDR_LOG", args)
	path := os.Getenv("FAKE_HERDR_STATE")
	var state map[string]any
	data, _ := os.ReadFile(path)
	if json.Unmarshal(data, &state) != nil {
		return 3
	}
	panes, _ := state["panes"].(map[string]any)
	save := func() {
		data, _ := json.Marshal(state)
		os.WriteFile(path, data, 0o644)
	}
	ok := func(result any) { printJSON(obj{"result": result}) }
	pane := func(id string) map[string]any { found, _ := panes[id].(map[string]any); return found }
	switch {
	case prefix(args, "machine", "list", "--json"):
		printJSON([]any{obj{"label": "box2", "target": "me@box", "enabled": true}})
	case prefix(args, "workspace", "list"):
		ok(obj{"workspaces": []any{obj{"workspace_id": "w1", "label": "services"}}})
	case prefix(args, "pane", "list"):
		rows := []any{}
		ids := make([]string, 0, len(panes))
		for id := range panes {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			rows = append(rows, obj{"pane_id": id, "tab_id": pane(id)["tab_id"], "label": pane(id)["label"]})
		}
		ok(obj{"panes": rows})
	case prefix(args, "pane", "get"):
		info := pane(args[2])
		if info == nil {
			printJSON(obj{"error": obj{"code": "pane_not_found"}})
			return 1
		}
		ok(obj{"pane": obj{"pane_id": args[2], "tab_id": info["tab_id"], "label": info["label"]}})
	case prefix(args, "tab", "create"):
		serial, _ := state["serial"].(float64)
		serial++
		state["serial"] = serial
		id, tab := fmt.Sprintf("w1:p%d", int(serial)), fmt.Sprintf("w1:t%d", int(serial))
		// The tab's shell: it reads the line `pane run` types and evals it.
		fifo := filepath.Join(filepath.Dir(path), fmt.Sprintf("fifo-%d-%d", os.Getpid(), int(serial)))
		syscall.Mkfifo(fifo, 0o600)
		shell := exec.Command("sh", "-c", `IFS= read -r line < "$FAKE_FIFO"; eval "$line"`)
		var env []string // the pane's shell runs this binary as the tool again: never as this fake
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, fakeMarker+"=") && !strings.HasPrefix(entry, "NEUTRAL_FAKE_NAME=") {
				env = append(env, entry)
			}
		}
		shell.Env = append(env, "HERDR_PANE_ID="+id, "FAKE_FIFO="+fifo)
		shell.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		shell.Start()
		panes[id] = obj{"tab_id": tab, "label": nil, "busy": false, "shell": shell.Process.Pid, "fifo": fifo}
		save()
		ok(obj{"tab": obj{"tab_id": tab}, "root_pane": obj{"pane_id": id}})
	case prefix(args, "pane", "rename"):
		pane(args[2])["label"] = args[3]
		save()
		ok(obj{})
	case prefix(args, "pane", "run"):
		info := pane(args[2])
		info["busy"] = true
		save()
		if fifo, _ := info["fifo"].(string); fifo != "" {
			if typed, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
				typed.WriteString(args[3] + "\n")
				typed.Close()
			}
		}
		ok(obj{})
	case prefix(args, "pane", "send-keys"):
		if os.Getenv("FAKE_HERDR_STUBBORN") != "1" {
			pane(args[2])["busy"] = false
			save()
		}
		ok(obj{})
	case prefix(args, "pane", "close"):
		closed := pane(args[2])
		delete(panes, args[2])
		save()
		if shell, _ := closed["shell"].(float64); shell > 0 {
			syscall.Kill(-int(shell), syscall.SIGKILL)
		}
		ok(obj{})
	case prefix(args, "pane", "process-info"):
		id := args[slices.Index(args, "--pane")+1]
		info := pane(id)
		if info == nil {
			printJSON(obj{"error": obj{"code": "pane_not_found"}})
			return 1
		}
		shell, has := info["shell"]
		if !has {
			shell = 1001
		}
		foreground := []any{obj{"pid": shell}}
		if busy, _ := info["busy"].(bool); busy {
			foreground = append(foreground, obj{"pid": 101})
		}
		ok(obj{"process_info": obj{"pane_id": id, "shell_pid": shell, "foreground_processes": foreground}})
	case prefix(args, "pane", "read"):
		fmt.Println("fake output")
	case prefix(args, "notification", "show"):
		ok(obj{})
	default:
		fmt.Fprintf(os.Stderr, "fake herdr: unexpected %v\n", args)
		return 2
	}
	return 0
}

func fakeJobHerdr(args []string) int {
	recordEnv()
	if marker := os.Getenv("FAKE_HERDR_MARKER"); marker != "" {
		if file, err := os.OpenFile(marker, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			file.WriteString(os.Getenv("NEUTRAL_FAKE_NAME") + "\n")
			file.Close()
		}
	}
	logArgs("FAKE_HERDR_LOG", args)
	ok := func(result any) { printJSON(obj{"id": "cli", "result": result}) }
	switch {
	case prefix(args, "workspace", "list"):
		ok(obj{"workspaces": []any{obj{"workspace_id": "w1", "label": "work"}}})
	case prefix(args, "pane", "list"):
		ok(obj{"panes": []any{}})
	case prefix(args, "pane", "get"):
		ok(obj{"pane": obj{"pane_id": args[2], "workspace_id": "w1", "tab_id": "w1:t1", "label": ""}})
	case prefix(args, "tab", "create"):
		ok(obj{"tab": obj{"tab_id": "w1:t2"}, "root_pane": obj{"pane_id": "w1:p2", "tab_id": "w1:t2"}})
	case prefix(args, "pane", "rename"):
		ok(obj{"type": "ok"})
	case prefix(args, "pane", "process-info"):
		ok(obj{"process_info": obj{"pane_id": args[slices.Index(args, "--pane")+1], "shell_pid": 2002}})
	case prefix(args, "pane", "run"), prefix(args, "pane", "close"), prefix(args, "pane", "report-metadata"),
		prefix(args, "notification", "show"):
		ok(obj{"type": "ok"})
	default:
		fmt.Fprintf(os.Stderr, "fake job herdr: unexpected %v\n", args)
		return 2
	}
	return 0
}

// dumped is this process's HERDR_/LOOMUX_/LANE_ variables, the test's own markers left out.
func dumped() map[string]string {
	found := map[string]string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if key == childMarker {
			continue
		}
		if strings.HasPrefix(key, "HERDR_") || strings.HasPrefix(key, "LOOMUX_") || strings.HasPrefix(key, "LANE_") {
			found[key] = value
		}
	}
	return found
}

func envDump() int {
	fmt.Println("tool=" + os.Getenv("NEUTRAL_FAKE_NAME"))
	env := dumped()
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Printf("env=%s=%s\n", key, env[key])
	}
	return 0
}

// recordEnv writes, with FAKE_ENV_DUMP set, the variables this fake CLI was called with (dumped) to that file.
func recordEnv() {
	if path := os.Getenv("FAKE_ENV_DUMP"); path != "" {
		data, _ := json.Marshal(dumped())
		os.WriteFile(path, data, 0o644)
	}
}

func rexEnvDump(args []string) int {
	recordEnv()
	if prefix(args, "--autostart=false") {
		args = args[1:]
	}
	switch {
	case prefix(args, "block", "inspect"):
		printJSON(obj{"session_id": "s:1", "block": obj{"block_id": args[2], "window_id": "w:1"}})
	case prefix(args, "whoami", "--json"):
		printJSON(obj{"session_id": "s:1", "block_id": os.Getenv("REX_BLOCK")})
	default:
		fmt.Fprintf(os.Stderr, "fake env-dump rex: unexpected %v\n", args)
		return 2
	}
	return 0
}
