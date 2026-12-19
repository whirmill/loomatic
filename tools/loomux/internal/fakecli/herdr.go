package fakecli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// herdrShell is a new pane's shell: it reads one typed line (pane run) and evals it.
const herdrShell = `IFS= read -r line < "$FAKE_FIFO"; rm -f "$FAKE_FIFO"; eval "$line"`

// Herdr is FAKE_HERDR_PANES: argv as herdr gets it, the whole call under the state's lock.
func Herdr(argv []string) int {
	signal.Ignore(syscall.SIGHUP)
	path := os.Getenv("FAKE_HERDR_STATE")
	return locked(path, func(state State) int {
		logCall(state, argv)
		return herdrRun(state, argv)
	})
}

func herdrFail(code string) int {
	data, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code}})
	fmt.Fprintln(os.Stderr, string(data))
	return 1
}

func herdrOK(result any) int {
	printJSON(map[string]any{"result": result})
	return 0
}

func paneRow(id string, pane map[string]any) map[string]any {
	return map[string]any{"pane_id": id, "tab_id": pane["tab_id"], "workspace_id": pane["workspace_id"],
		"label": pane["label"]}
}

// foreground is the pane's foreground job: its shell's process group, zombies left out.
func foreground(pid int) []any {
	out, _ := exec.Command("ps", "-A", "-o", "pid=,pgid=,stat=").Output()
	found := []any{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		member, _ := strconv.Atoi(fields[0])
		group, _ := strconv.Atoi(fields[1])
		if group == pid && !strings.HasPrefix(fields[2], "Z") {
			found = append(found, map[string]any{"pid": member})
		}
	}
	return found
}

func newShell(state State, workspace, tab, cwd string) string {
	serial := number(state["serial"]) + 1
	state["serial"] = serial
	pane := fmt.Sprintf("%s:p%d", workspace, serial+1)
	directory := str(state["dir"])
	fifo := filepath.Join(directory, fmt.Sprintf("fifo-%d", serial))
	syscall.Mkfifo(fifo, 0o600)
	name := strings.ReplaceAll(pane, ":", "_")
	out := filepath.Join(directory, name+".out")
	in := filepath.Join(directory, name+".in")
	os.WriteFile(in, nil, 0o644)
	env := map[string]string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	env["HERDR_PANE_ID"], env["FAKE_FIFO"], env["FAKE_INPUT"] = pane, fifo, in
	pid := spawn([]string{"sh", "-c", herdrShell}, cwd, env, out)
	if tab == "" {
		tab = fmt.Sprintf("%s:t%d", workspace, serial+1)
	}
	object(state["panes"])[pane] = map[string]any{"tab_id": tab, "workspace_id": workspace, "label": nil, "pid": pid,
		"out": out, "in": in, "fifo": fifo}
	state["pids"] = append(list(state["pids"]), pid)
	return pane
}

func workspaceKnown(state State, id string) bool {
	for _, item := range list(state["workspaces"]) {
		if str(object(item)["workspace_id"]) == id {
			return true
		}
	}
	return false
}

func herdrRun(state State, argv []string) int {
	panes := object(state["panes"])
	alias := object(state["aliases"])
	byID := prefix(argv, "pane", "get") || prefix(argv, "pane", "close") || prefix(argv, "pane", "rename") ||
		prefix(argv, "pane", "run") || prefix(argv, "pane", "report-metadata")
	if byID && len(argv) > 2 && alias[argv[2]] != nil {
		argv = append([]string{argv[0], argv[1], str(alias[argv[2]])}, argv[3:]...)
	}
	if prefix(argv, "pane", "process-info") {
		if target, _ := option(argv, "--pane"); alias[target] != nil {
			argv = []string{"pane", "process-info", "--pane", str(alias[target])}
		}
	}
	switch {
	case prefix(argv, "machine", "list"):
		printJSON(orEmpty(list(state["machines"])))
		return 0
	case prefix(argv, "workspace", "list"):
		return herdrOK(map[string]any{"workspaces": state["workspaces"]})
	case prefix(argv, "workspace", "create"):
		label, _ := option(argv, "--label")
		cwd, _ := option(argv, "--cwd")
		workspace := fmt.Sprintf("w%d", len(list(state["workspaces"]))+1)
		for workspaceKnown(state, workspace) {
			workspace += "x"
		}
		row := map[string]any{"workspace_id": workspace}
		if label != "" {
			row["label"] = label
		}
		state["workspaces"] = append(list(state["workspaces"]), row)
		idle := newShell(state, workspace, "", cwd)
		var named any
		if label != "" {
			named = label
		}
		return herdrOK(map[string]any{"workspace": map[string]any{"workspace_id": workspace, "label": named},
			"tab": map[string]any{"tab_id": object(panes[idle])["tab_id"]}, "root_pane": map[string]any{"pane_id": idle}})
	case prefix(argv, "pane", "list"):
		rows := []any{}
		for _, id := range sortedKeys(panes) {
			rows = append(rows, paneRow(id, object(panes[id])))
		}
		return herdrOK(map[string]any{"panes": rows})
	case prefix(argv, "tab", "create"):
		workspace, _ := option(argv, "--workspace")
		label, labeled := option(argv, "--label")
		cwd, _ := option(argv, "--cwd")
		if !workspaceKnown(state, workspace) {
			return herdrFail("workspace_not_found")
		}
		if os.Getenv("FAKE_TAB_CREATE_FAILS") != "" {
			return herdrFail("injected_failure")
		}
		pane := newShell(state, workspace, "", cwd)
		tab := object(panes[pane])["tab_id"]
		var named any
		if labeled {
			named = label
		}
		return herdrOK(map[string]any{"tab": map[string]any{"tab_id": tab, "label": named},
			"root_pane": map[string]any{"pane_id": pane, "tab_id": tab}})
	}
	pane := ""
	if prefix(argv, "pane", "process-info") {
		pane, _ = option(argv, "--pane")
	} else if len(argv) > 2 {
		pane = argv[2]
	}
	if prefix(argv, "agent", "get") && panes[pane] == nil {
		for _, id := range sortedKeys(panes) {
			row := object(panes[id])
			if truthy(row["agent"]) && str(row["agent_name"]) == pane {
				pane = id
				break
			}
		}
	}
	for _, words := range [][]string{{"pane", "get"}, {"pane", "rename"}, {"pane", "process-info"}, {"pane", "run"},
		{"pane", "close"}, {"pane", "send-text"}, {"pane", "send-keys"}, {"pane", "read"}, {"pane", "report-metadata"},
		{"agent", "get"}} {
		if prefix(argv, words...) && panes[pane] == nil {
			if argv[0] == "agent" {
				return herdrFail("agent_not_found")
			}
			return herdrFail("pane_not_found")
		}
	}
	row := object(panes[pane])
	switch {
	case prefix(argv, "pane", "get"):
		return herdrOK(map[string]any{"pane": paneRow(pane, row)})
	case prefix(argv, "pane", "rename") && len(argv) > 3:
		row["label"] = argv[3]
		return herdrOK(map[string]any{"type": "ok"})
	case prefix(argv, "pane", "process-info"):
		if truthy(state["no_pid"]) {
			return herdrOK(map[string]any{"process_info": map[string]any{"pane_id": pane}})
		}
		return herdrOK(map[string]any{"process_info": map[string]any{"pane_id": pane, "shell_pid": row["pid"],
			"foreground_processes": foreground(number(row["pid"]))}})
	case prefix(argv, "pane", "run") && truthy(state["refuse_run"]):
		return herdrFail("command_too_long")
	case prefix(argv, "pane", "run") && len(argv) > 3:
		if fifo, err := os.OpenFile(str(row["fifo"]), os.O_WRONLY, 0); err == nil {
			fifo.WriteString(argv[3] + "\n")
			fifo.Close()
		}
		return herdrOK(map[string]any{"type": "ok"})
	case prefix(argv, "pane", "close"):
		syscall.Kill(-number(row["pid"]), syscall.SIGHUP)
		delete(panes, pane)
		return herdrOK(map[string]any{"type": "ok"})
	case prefix(argv, "pane", "send-text") && len(argv) > 3:
		appendFile(str(row["in"]), argv[3])
		return herdrOK(map[string]any{"type": "ok"})
	case prefix(argv, "pane", "send-keys"):
		var typed strings.Builder
		for _, key := range argv[3:] {
			if key == "enter" {
				typed.WriteString("\n")
			} else {
				typed.WriteString("KEY:" + key + "\n")
			}
		}
		appendFile(str(row["in"]), typed.String())
		if has(argv[3:], "ctrl+c") {
			syscall.Kill(-number(row["pid"]), syscall.SIGINT)
		}
		return herdrOK(map[string]any{"type": "ok"})
	case prefix(argv, "pane", "read"):
		data, _ := os.ReadFile(str(row["out"]))
		text := strings.ToValidUTF8(string(data), "�")
		lines, _ := option(argv, "--lines")
		if count, _ := strconv.Atoi(lines); count > 0 {
			all := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
			if text == "" {
				all = nil
			}
			text = strings.Join(all[max(0, len(all)-count):], "\n")
		}
		fmt.Print(text)
		return 0
	case prefix(argv, "agent", "get"):
		if !truthy(row["agent"]) {
			return herdrFail("agent_not_found")
		}
		return herdrOK(map[string]any{"agent": map[string]any{"pane_id": pane, "agent_status": row["agent"]}})
	case prefix(argv, "pane", "report-metadata"):
		var entry []any
		for _, word := range argv[2:] {
			entry = append(entry, word)
		}
		state["metadata"] = append(list(state["metadata"]), entry)
		return herdrOK(map[string]any{"type": "ok"})
	case prefix(argv, "notification", "show") && len(argv) > 2:
		body, bodied := option(argv, "--body")
		sound, sounded := option(argv, "--sound")
		entry := []any{argv[2], nil, nil}
		if bodied {
			entry[1] = body
		}
		if sounded {
			entry[2] = sound
		}
		state["notices"] = append(list(state["notices"]), entry)
		return herdrOK(map[string]any{"type": "ok"})
	}
	data, _ := json.Marshal(argv)
	fmt.Fprintf(os.Stderr, "fake herdr: unexpected %s\n", data)
	return 2
}
