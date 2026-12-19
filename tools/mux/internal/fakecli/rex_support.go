package fakecli

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// osc7501 is a program status report (OSC 7501, ST or BEL terminated).
var osc7501 = regexp.MustCompile("\x1b\\]7501;([^\x1b\x07]*)(?:\x1b\\\\|\x07)")

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true}

var epoch = time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)

// register notes a pid ("pid N") or a process group ("pgid N") in FAKE_REX_REGISTRY, for the suite's cleanups.
func register(line string) {
	path := os.Getenv("FAKE_REX_REGISTRY")
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintln(file, line)
}

// guard ends a long-lived fake with its test: registered, and gone with its state file, its parent or its owner (the
// suite process, FAKE_REX_OWNER); a write to a closed stdout ends it too (Go's default SIGPIPE on fd 1).
func guard(state string) {
	parent := os.Getppid()
	owner, _ := strconv.Atoi(os.Getenv("FAKE_REX_OWNER"))
	register(fmt.Sprintf("pid %d", os.Getpid()))
	go func() {
		for {
			_, err := os.Stat(state)
			gone := err != nil || os.Getppid() != parent
			if !gone && owner > 0 && syscall.Kill(owner, 0) == syscall.ESRCH {
				gone = true
			}
			if gone {
				os.Exit(0)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}()
}

// strictScope is Rex's session scoping (FAKE_REX_STRICT_SESSION=0 disables it): argv without its -s, and 3 for a
// block outside the scope (-1: in it).
func strictScope(argv []string, blocks map[string]any, home string) ([]string, int) {
	if os.Getenv("FAKE_REX_STRICT_SESSION") == "0" {
		return argv, -1
	}
	rest := append([]string{}, argv...)
	scope, scoped := "", false
	if prefix(rest, "-s") && len(rest) > 1 {
		scope, scoped, rest = rest[1], true, rest[2:]
	}
	blockCall := prefix(rest, "block", "inspect") || prefix(rest, "block", "close") || prefix(rest, "block", "rename") ||
		prefix(rest, "block", "call") || prefix(rest, "capture") || prefix(rest, "send-key") ||
		prefix(rest, "api", "call", "block.event")
	if !blockCall {
		return rest, -1
	}
	for index, word := range rest {
		if word == "-s" && index+1 < len(rest) {
			scope, scoped = rest[index+1], true
			rest = append(append([]string{}, rest[:index]...), rest[index+2:]...)
			break
		}
	}
	target := ""
	switch {
	case prefix(rest, "api", "call", "block.event") && len(rest) > 3:
		var request map[string]any
		decode(rest[3], &request)
		target = str(request["block_id"])
	case has(rest, "-b"):
		target, _ = option(rest, "-b")
	default:
		for _, word := range rest[min(2, len(rest)):] {
			if strings.HasPrefix(word, "block:") {
				target = word
				break
			}
		}
		if target == "" && len(rest) > 2 {
			target = rest[2]
		}
	}
	session := ""
	switch {
	case !scoped:
		caller := os.Getenv("REX_BLOCK")
		switch {
		case caller != "":
			session = str(object(blocks[caller])["session"])
			if session == "" {
				session = home
			}
		case os.Getenv("REX_SESSION") != "":
			session = os.Getenv("REX_SESSION")
		default:
			return rest, -1
		}
	case strings.HasPrefix(scope, "block:"):
		if _, ok := blocks[scope]; !ok {
			fmt.Fprintf(os.Stderr, "Error: block target %q not found\n", scope)
			return rest, 3
		}
		session = str(object(blocks[scope])["session"])
	default:
		session = scope
	}
	if row, ok := blocks[target]; ok && str(object(row)["session"]) != session {
		fmt.Fprintf(os.Stderr, "Error: block target %q not found\n", target)
		return rest, 3
	}
	return rest, -1
}

// reports are every program status report in the block's output (clear included).
func reports(block map[string]any) []map[string]string {
	out := str(block["out"])
	if out == "" {
		return nil
	}
	data, err := os.ReadFile(out)
	if err != nil {
		return nil
	}
	var found []map[string]string
	for _, match := range osc7501.FindAllStringSubmatch(strings.ToValidUTF8(string(data), "�"), -1) {
		pairs := map[string]string{}
		for _, pair := range strings.Split(match[1], ":") {
			if key, value, ok := strings.Cut(pair, "="); ok {
				pairs[key] = value
			}
		}
		if message, ok := pairs["msg"]; ok {
			decoded, _ := base64.StdEncoding.DecodeString(message)
			pairs["msg"] = string(decoded)
		}
		found = append(found, pairs)
	}
	return found
}

// stamp is updated_at as Rex writes it: RFC 3339 with an offset, monotonic in the block's report count.
func stamp(count int, at string) string {
	moment := epoch.Add(time.Duration(count) * time.Second)
	if at != "" {
		if seconds, err := strconv.ParseFloat(at, 64); err == nil {
			moment = time.UnixMicro(int64(seconds*1e6 + 0.5)).UTC().Add(time.Duration(count) * time.Microsecond)
		}
	}
	return moment.Format("2006-01-02T15:04:05.000000-07:00")
}

func record(block map[string]any) map[string]any {
	found := reports(block)
	if len(found) == 0 || found[len(found)-1]["state"] == "clear" {
		return nil
	}
	last := map[string]any{}
	for key, value := range found[len(found)-1] {
		if key != "t" {
			last[key] = value
		}
	}
	last["updated_at"] = stamp(len(found), found[len(found)-1]["t"])
	if _, ok := last["app"]; !ok {
		last["app"] = "fake"
	}
	last["effective_app"] = last["app"]
	return last
}

type proc struct {
	parent, group int
	name          string
}

// table is this machine's processes (ps).
func table() map[int]proc {
	out, _ := exec.Command("ps", "-A", "-o", "pid=,ppid=,pgid=,comm=").Output()
	procs := map[int]proc{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		parent, err2 := strconv.Atoi(fields[1])
		group, err3 := strconv.Atoi(fields[2])
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		name := strings.TrimLeft(filepath.Base(strings.Join(fields[3:], " ")), "-")
		procs[pid] = proc{parent, group, name}
	}
	return procs
}

// process is a block's process as `rex block call` reports it: child, foreground and last exit.
func process(block map[string]any) map[string]any {
	if truthy(block["starting"]) {
		return map[string]any{"child": nil, "foreground": nil, "last_exit": nil}
	}
	pid := number(block["pid"])
	procs := table()
	if _, ok := procs[pid]; pid == 0 || !ok {
		return map[string]any{"child": nil, "foreground": nil, "last_exit": map[string]any{"code": 0}}
	}
	child := map[string]any{"pid": pid, "name": procs[pid].name}
	front := child
	lowest := 0
	for candidate, row := range procs {
		if row.parent == pid && row.group == candidate && (lowest == 0 || candidate < lowest) {
			lowest = candidate
		}
	}
	if lowest != 0 {
		front = map[string]any{"pid": lowest, "name": procs[lowest].name}
	}
	return map[string]any{"child": child, "foreground": front, "last_exit": nil}
}

func sessionEvent(kind string, payload any) {
	printJSON(map[string]any{"type": "session_event", "payload": map[string]any{"session_id": "session:01-test",
		"event": map[string]any{"type": kind, "payload": payload}}})
}
