package fakecli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func decode(text string, target any) error {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	return decoder.Decode(target)
}

// Rex is FAKE_REX: argv as rex gets it.
func Rex(argv []string) int {
	if raw := os.Getenv("FAKE_REX_RAW_LOG"); raw != "" {
		if file, err := os.OpenFile(raw, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			data, _ := json.Marshal(argv)
			file.Write(append(data, '\n'))
			file.Close()
		}
	}
	var words []string
	for _, word := range argv {
		if word != "--autostart=false" {
			words = append(words, word)
		}
	}
	host := "local"
	if os.Getenv("FAKE_ON_PEER") != "" {
		host = "box2"
	}
	if prefix(words, "-S") && len(words) > 1 {
		host, words = words[1], words[2:]
		if host != "box2" || os.Getenv("FAKE_REX_HOST_DOWN") != "" {
			fmt.Fprintf(os.Stderr, "Error: connecting to Rex server %s timed out after 1s; increase --timeout\n", host)
			return 4
		}
	}
	var kept []string
	for _, word := range words {
		if !strings.HasPrefix(word, "--timeout=") {
			kept = append(kept, word)
		}
	}
	if os.Getenv("FAKE_REX_PEER_LS_FAIL") != "" && host != "local" && len(kept) > 0 && kept[0] == "ls" {
		fmt.Fprintln(os.Stderr, "Error: the Rex server did not answer") // box2's listing fails (a fail-closed check)
		return 4
	}
	if os.Getenv("FAKE_REX_PEER_BAD_LS") != "" && host != "local" && len(kept) > 1 && kept[0] == "ls" && kept[1] == "--json" {
		fmt.Println("{}") // box2's listing exits 0 without a session list (a fail-closed check)
		return 0
	}
	statePath := os.Getenv("FAKE_REX_STATE")
	if host != "local" {
		statePath = os.Getenv("FAKE_REX_PEER_STATE")
	}
	r := &rex{path: statePath, host: host}
	return r.run(kept)
}

type rex struct {
	path, host string
}

func missing(block string) int {
	fmt.Fprintf(os.Stderr, "Error: block target %q not found\n", block)
	return 3
}

func (r *rex) run(argv []string) int {
	state := load(r.path)
	logCall(state, argv)
	blocks := object(state["blocks"])
	if prefix(argv, "events") {
		return r.events()
	}
	argv, code := strictScope(argv, blocks, str(state["session"]))
	if code >= 0 {
		return code
	}
	switch {
	case prefix(argv, "whoami", "--json"):
		answer := map[string]any{"session_id": state["session"], "endpoint": "unix:///fake/rex/server.sock"}
		if !truthy(state["no_host_id"]) {
			answer["host_id"] = "fake-host-1"
		}
		answer["instance_id"] = "fake-instance-1"
		if id, ok := state["instance_id"]; ok {
			answer["instance_id"] = id
		}
		printJSON(answer)
		return 0
	case prefix(argv, "window", "new") || prefix(argv, "new"):
		return r.newWindow(state, argv)
	case prefix(argv, "split"):
		return r.split(state, argv)
	case prefix(argv, "block", "inspect") && len(argv) > 2:
		block := argv[2]
		row := object(blocks[block])
		if row == nil {
			return missing(block)
		}
		session := row["session"]
		if _, ok := object(state["stale_inspect"])[block]; ok {
			session = locked(r.path, func(state State) any {
				stale := object(state["stale_inspect"])
				value := stale[block]
				delete(stale, block)
				return value
			})
		}
		printJSON(map[string]any{"block": map[string]any{"block_id": block, "window_id": row["window_id"],
			"label": row["label"]}, "session_id": session})
		return 0
	case prefix(argv, "ls", "--json"):
		sessions := state["sessions"]
		if sessions == nil {
			sessions = []any{map[string]any{"session_id": state["session"], "label": "test"}}
		}
		printJSON(map[string]any{"sessions": sessions})
		return 0
	case prefix(argv, "hosts", "--json"):
		var hosts []any
		if raw := os.Getenv("FAKE_REX_HOSTS"); raw != "" {
			decode(raw, &hosts)
		} else {
			hosts = []any{map[string]any{"id": "host:1", "label": "box2", "endpoints": []any{"ssh://me@box2.lan"}}}
		}
		var rows []any
		for _, host := range hosts {
			rows = append(rows, map[string]any{"host": host, "from": "home", "held": false})
		}
		printJSON(map[string]any{"home": map[string]any{"label": "", "endpoint": "unix:///x", "this_machine": true},
			"hosts": rows})
		return 0
	case prefix(argv, "window", "ls"):
		session, _ := option(argv, "-s")
		windows := []any{}
		for _, item := range list(state["windows"]) {
			window := object(item)
			if str(window["session"]) != session {
				continue
			}
			copied := map[string]any{}
			for key, value := range window {
				copied[key] = value
			}
			ids := []any{}
			for _, name := range sortedKeys(blocks) {
				if str(object(blocks[name])["window_id"]) == str(window["window_id"]) {
					ids = append(ids, name)
				}
			}
			copied["block_ids"] = ids
			windows = append(windows, copied)
		}
		printJSON(map[string]any{"windows": windows})
		return 0
	case prefix(argv, "block", "ls"):
		session, ok := option(argv, "-s")
		if !ok || session == "" {
			fmt.Fprintln(os.Stderr, "Error: rex block ls --json requires one session. Pass -s SESSION")
			return 2
		}
		rows := []any{}
		for _, name := range sortedKeys(blocks) {
			if str(object(blocks[name])["session"]) == session {
				rows = append(rows, map[string]any{"block_id": name, "label": object(blocks[name])["label"]})
			}
		}
		printJSON(map[string]any{"blocks": rows})
		return 0
	case prefix(argv, "block", "rename") && len(argv) > 3:
		block, label := argv[2], argv[3]
		if blocks[block] == nil {
			return missing(block)
		}
		locked(r.path, func(state State) any { object(object(state["blocks"])[block])["label"] = label; return nil })
		return 0
	case prefix(argv, "block", "call"):
		return r.blockCall(blocks, argv)
	case prefix(argv, "capture"):
		block, _ := option(argv, "-b")
		if blocks[block] == nil {
			return missing(block)
		}
		text := ""
		if data, err := os.ReadFile(str(object(blocks[block])["out"])); err == nil {
			text = strings.ToValidUTF8(string(data), "�")
		}
		fmt.Println(strings.TrimRight(osc7501.ReplaceAllString(text, ""), "\n"))
		return 0
	case prefix(argv, "api", "call", "block.event") && len(argv) > 3:
		var request map[string]any
		decode(argv[3], &request)
		block := str(request["block_id"])
		row := object(blocks[block])
		if row == nil || (truthy(request["session_id"]) && str(row["session"]) != str(request["session_id"])) {
			return missing(block)
		}
		text := str(object(object(request["event"])["payload"])["text"])
		appendFile(str(row["in"]), text)
		return 0
	case prefix(argv, "send-key"):
		block, _ := option(argv, "-b")
		row := object(blocks[block])
		if row == nil {
			return missing(block)
		}
		var typed strings.Builder
		for _, key := range argv[1:] {
			if key == "-b" || key == block {
				continue
			}
			if key == "enter" {
				typed.WriteString("\n")
			} else {
				typed.WriteString("KEY:" + key + "\n")
			}
		}
		appendFile(str(row["in"]), typed.String())
		return 0
	case prefix(argv, "block", "close") && len(argv) > 2:
		block := argv[2]
		row := object(blocks[block])
		if row == nil {
			return missing(block)
		}
		if pid := number(row["pid"]); pid > 0 {
			syscall.Kill(-pid, syscall.SIGHUP)
		}
		locked(r.path, func(state State) any {
			all := object(state["blocks"])
			window := str(object(all[block])["window_id"])
			delete(all, block)
			for _, other := range all { // a window lives as long as one of its blocks
				if str(object(other)["window_id"]) == window {
					return nil
				}
			}
			var kept []any
			for _, item := range list(state["windows"]) {
				if str(object(item)["window_id"]) != window {
					kept = append(kept, item)
				}
			}
			state["windows"] = orEmpty(kept)
			return nil
		})
		return 0
	}
	data, _ := json.Marshal(argv)
	fmt.Fprintf(os.Stderr, "fake rex: unexpected %s\n", data)
	return 2
}

func orEmpty(items []any) []any {
	if items == nil {
		return []any{}
	}
	return items
}

// sortedKeys are a state object's keys in the order the fakes made them (Python's dicts keep insertion order): by
// the number that ends each (a block's or a pane's serial), then by name.
func sortedKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	serial := func(key string) int {
		end := len(key)
		for end > 0 && key[end-1] >= '0' && key[end-1] <= '9' {
			end--
		}
		number, _ := strconv.Atoi(key[end:])
		return number
	}
	sort.Slice(keys, func(a, b int) bool {
		if serial(keys[a]) != serial(keys[b]) {
			return serial(keys[a]) < serial(keys[b])
		}
		return keys[a] < keys[b]
	})
	return keys
}

func appendFile(path, text string) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer file.Close()
	file.WriteString(text)
}

func (r *rex) blockCall(blocks map[string]any, argv []string) int {
	block, _ := option(argv, "-b")
	row := object(blocks[block])
	if row == nil {
		return missing(block)
	}
	method := ""
	for _, word := range argv[2:] {
		if !strings.HasPrefix(word, "-") && word != block {
			method = word
			break
		}
	}
	switch method {
	case "program_status":
		records := []any{}
		if process(row)["child"] != nil {
			if found := record(row); found != nil {
				records = append(records, found)
			}
		}
		printJSON(map[string]any{"records": records})
	case "pwd":
		var pwd any
		if cwd := str(row["cwd"]); cwd != "" {
			pwd = "file://localhost" + cwd
		}
		printJSON(map[string]any{"pwd": pwd})
	case "program_resume_records":
		name := str(object(process(row)["foreground"])["name"])
		records := []any{}
		if name != "" && !shells[name] {
			records = orEmpty(list(row["resume_records"]))
		}
		printJSON(map[string]any{"records": records})
	default:
		printJSON(process(row))
	}
	return 0
}

// split is `rex split -b BLOCK --split DIRECTION`: a block in its anchor's window, which keeps its anchor, side and focus
// for a test to read. Like Rex, its answer names the new block and the anchor but no window.
func (r *rex) split(state State, argv []string) int {
	anchor, _ := option(argv, "-b")
	row := object(object(state["blocks"])[anchor])
	if session, scoped := option(argv, "-s"); row == nil || (scoped && session != str(row["session"])) {
		return missing(anchor)
	}
	if os.Getenv("FAKE_REX_SPLIT_FAILS") != "" {
		fmt.Fprintln(os.Stderr, "Error: injected split failure")
		return 1
	}
	return r.newWindow(state, argv)
}

// newWindow opens a block running its command: in a window of its own (`window new`, `new`) or its anchor's (`split`).
func (r *rex) newWindow(state State, argv []string) int {
	split := -1
	for index, word := range argv {
		if word == "--" {
			split = index
			break
		}
	}
	start := 2
	if argv[0] == "new" || argv[0] == "split" {
		start = 1
	}
	options, command := argv[start:split], argv[split+1:]
	session, _ := option(options, "-s")
	cwd, _ := option(options, "-c")
	first, _ := option(options, "--window")
	if argv[0] == "window" && session != "" {
		known := list(state["sessions"])
		if known == nil {
			known = []any{map[string]any{"session_id": state["session"]}}
		}
		found := false
		for _, row := range known {
			found = found || str(object(row)["session_id"]) == session
		}
		if !found {
			fmt.Fprintf(os.Stderr, "Error: session target %q not found\n", session)
			return 3
		}
	}
	env := map[string]string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	if r.host != "local" {
		env["XDG_STATE_HOME"] = os.Getenv("FAKE_PEER_XDG")
	}
	var rest []string
	for index := 0; index < len(options); index++ {
		if options[index] == "--env" && index+1 < len(options) {
			key, value, _ := strings.Cut(options[index+1], "=")
			env[key] = value
			index++
			continue
		}
		rest = append(rest, options[index])
	}
	named := ""
	for _, word := range rest {
		if !strings.HasPrefix(word, "-") && word != session && word != cwd && word != first {
			named = word
			break
		}
	}
	label := named
	if argv[0] == "new" {
		label = first
	}
	if cwd != "" {
		if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
			cwd = os.Getenv("HOME")
		}
	}
	if has(options, "--interactive") && os.Getenv("FAKE_REX_SHELL_STARTUP_S") != "" {
		// The test fake's startup delay: the script interpolates only the test-set FAKE_REX_SHELL_STARTUP_S; the
		// command runs as its arguments, never parsed.
		// nosemgrep: subprocess-shell-true-go
		command = append([]string{"/bin/sh", "-c", fmt.Sprintf(`sleep %s; exec "$@"`,
			os.Getenv("FAKE_REX_SHELL_STARTUP_S")), "sh"}, command...)
	}
	made := locked(r.path, func(state State) any {
		serial := number(state["serial"]) + 1
		state["serial"] = serial
		prefixText := str(state["prefix"])
		block := fmt.Sprintf("block:%s%02d", prefixText, serial)
		window := fmt.Sprintf("window:%s%02d", prefixText, serial)
		if argv[0] == "new" {
			session = fmt.Sprintf("session:%s%02d", prefixText, serial)
			state["sessions"] = append(list(state["sessions"]), map[string]any{"session_id": session, "label": named})
		}
		directory := str(state["dir"])
		out := filepath.Join(directory, block+".out")
		in := filepath.Join(directory, block+".in")
		os.WriteFile(in, nil, 0o644)
		env["REX_BLOCK"] = block
		env["FAKE_INPUT"] = in
		pid := spawn(command, cwd, env, out)
		register(fmt.Sprintf("pgid %d", pid))
		here, _ := os.Getwd()
		where := cwd
		if where == "" {
			where = here
		}
		blocksNow := object(state["blocks"])
		if argv[0] == "split" {
			anchor, _ := option(options, "-b")
			side, _ := option(options, "--split")
			label, _ := option(options, "--label")
			beside := object(blocksNow[anchor])
			blocksNow[block] = map[string]any{"window_id": beside["window_id"], "session": beside["session"], "pid": pid,
				"out": out, "in": in, "label": label, "cwd": where, "anchor": anchor, "side": side,
				"focused": !has(options, "--focus=false")}
			state["pids"] = append(list(state["pids"]), pid)
			return map[string]any{"anchor_id": anchor, "block_ids": []any{block},
				"split_ids": []any{fmt.Sprintf("split:%s%02d", prefixText, serial)}, "revision": serial}
		}
		blocksNow[block] = map[string]any{"window_id": window, "session": session, "pid": pid, "out": out, "in": in,
			"label": "shell", "cwd": where}
		state["windows"] = append(list(state["windows"]), map[string]any{"window_id": window, "label": label,
			"session": session})
		state["pids"] = append(list(state["pids"]), pid)
		result := map[string]any{"window_id": window, "block_ids": []any{block}, "revision": serial}
		if argv[0] == "new" {
			return map[string]any{"session_id": session, "initial_windows": []any{result}}
		}
		return result
	})
	printJSON(made)
	return 0
}

// spawn starts command in its own session, its output appended to out; 0 when it could not start (its error is in
// out, as a shell would say it).
func spawn(command []string, cwd string, env map[string]string, out string) int {
	handle, err := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return 0
	}
	defer handle.Close()
	var environ []string
	for key, value := range env {
		environ = append(environ, key+"="+value)
	}
	child := exec.Command(command[0], command[1:]...)
	child.Dir, child.Env = cwd, environ
	child.Stdout, child.Stderr = handle, handle
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		fmt.Fprintf(handle, "%s: %v\n", command[0], err)
		return 0
	}
	pid := child.Process.Pid
	child.Process.Release()
	return pid
}

func (r *rex) events() int {
	if os.Getenv("FAKE_REX_NO_EVENTS") != "" {
		fmt.Fprintln(os.Stderr, "Error: events unavailable")
		return 1
	}
	guard(r.path)
	if os.Getenv("FAKE_REX_EVENTS_HANG") != "" {
		for {
			if _, err := os.Stat(r.path); err != nil {
				return 0
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	sessionEvent("client_connected", map[string]any{"client_id": "client:x"})
	die, _ := strconv.ParseFloat(os.Getenv("FAKE_REX_EVENTS_DIE_AFTER"), 64)
	began := time.Now()
	initial := object(load(r.path)["blocks"])
	seen := map[string]int{}
	known := map[string]bool{}
	for name, block := range initial {
		seen[name] = len(reports(object(block)))
		known[name] = true
	}
	fronts := map[string]any{}
	for {
		if die > 0 && time.Since(began).Seconds() > die {
			return 0
		}
		blocks := object(load(r.path)["blocks"])
		var closed []string
		for name := range known {
			if _, ok := blocks[name]; !ok {
				closed = append(closed, name)
			}
		}
		sort.Strings(closed)
		for _, name := range closed {
			sessionEvent("block_closed", map[string]any{"block_id": name})
		}
		known = map[string]bool{}
		for _, name := range sortedKeys(blocks) {
			known[name] = true
			block := object(blocks[name])
			found := reports(block)
			for count := seen[name] + 1; count <= len(found); count++ {
				item := found[count-1]
				var payload map[string]any
				if item["state"] == "clear" {
					payload = map[string]any{"block_id": name, "name": "program_status_removed",
						"payload": map[string]any{"ids": []any{""}, "reason": "clear"}}
				} else {
					rec := map[string]any{}
					for key, value := range item {
						if key != "t" {
							rec[key] = value
						}
					}
					rec["updated_at"] = stamp(count, item["t"])
					app, ok := item["app"]
					if !ok {
						app = "fake"
					}
					rec["effective_app"] = app
					payload = map[string]any{"block_id": name, "name": "program_status_changed",
						"payload": map[string]any{"id": "", "record": rec, "reason": "report"}}
				}
				sessionEvent("block_event", payload)
			}
			seen[name] = len(found)
			front := object(process(block)["foreground"])["pid"]
			if previous, ok := fronts[name]; ok && fmt.Sprint(previous) != fmt.Sprint(front) {
				sessionEvent("block_event", map[string]any{"block_id": name, "name": "process_changed",
					"payload": map[string]any{"foreground": nil}})
			}
			fronts[name] = front
		}
		time.Sleep(50 * time.Millisecond)
	}
}
