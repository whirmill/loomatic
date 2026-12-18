package eval

// The port of tools/gpu/tests/test_gpu_eval.py: hermetic checks for the eval: determinism, checkers, Pi JSON stream
// parser, and fake-pi end to end. The fake pi (the Python suite's FAKE_PI_SCRIPT), the runner it is started by and
// the SIGTERM-ignoring grandchild are this test binary re-executed in a role (evalRole), so the runner runs as a
// separate process with the environment the test gives it, as run_eval.py did.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

// evalRole names the role a re-executed test binary plays: "pi" (the fake pi), "runner" (gpu-eval itself) or
// "sigterm-child" (a process that ignores SIGTERM, reports ready on fd 3 and sleeps).
const evalRole = "GPU_EVAL_TEST_ROLE"

func TestMain(m *testing.M) {
	switch os.Getenv(evalRole) {
	case "pi":
		os.Exit(fakePi(os.Args[1:]))
	case "runner":
		os.Exit(Main(os.Args[1:], kit.Deps{}))
	case "sigterm-child":
		signal.Ignore(syscall.SIGTERM)
		if os.Getenv("FAKE_PI_CHDIR") != "" {
			_ = os.Chdir("/tmp")
		}
		ready := os.NewFile(3, "ready")
		_, _ = ready.Write([]byte("1"))
		_ = ready.Close()
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(gokit.Main(m))
}

func self(t testing.TB) string {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

// roleScript writes an executable at path that is this test binary playing role.
func roleScript(t testing.TB, path, role string) {
	gputest.Executable(t, path, "#!/bin/sh\n"+evalRole+"="+role+" exec '"+strings.ReplaceAll(self(t), "'", `'\''`)+"' \"$@\"\n")
}

// treeDigest maps relative file path -> sha256 hex digest for every file under root.
func treeDigest(t *testing.T, root string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			relative, _ := filepath.Rel(root, path)
			sum := sha256.Sum256([]byte(gputest.Read(t, path)))
			out[relative] = hex.EncodeToString(sum[:])
		}
		return nil
	})
	return out
}

// processIsReaped is whether pid is absent or only a zombie, on Linux or macOS.
func processIsReaped(pid int) bool {
	stat := fmt.Sprintf("/proc/%d/stat", pid)
	if data, err := os.ReadFile(stat); err == nil {
		_, rest, found := strings.Cut(string(data), ")")
		fields := strings.Fields(rest)
		if !found || len(fields) == 0 {
			_, err := os.Stat(stat)
			return err != nil
		}
		return fields[0] == "Z"
	}
	command := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid))
	command.Env = []string{"PATH=" + gokit.SystemPath()}
	output, _ := command.Output()
	state := strings.TrimSpace(string(output))
	return state == "" || strings.HasPrefix(state, "Z")
}

// waitForProcessReaped polls a bounded interval for a dead or zombie process.
func waitForProcessReaped(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if processIsReaped(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type object = map[string]any

// jsonl is the events as JSON lines.
func jsonl(events []object) string {
	var out strings.Builder
	for _, event := range events {
		data, _ := json.Marshal(event)
		out.Write(data)
		out.WriteString("\n")
	}
	return out.String()
}

func merged(base object, extra object) object {
	out := object{}
	for key, value := range base {
		out[key] = value
	}
	for key, value := range extra {
		out[key] = value
	}
	return out
}

type toolCallSpec struct {
	id, name string
	args     object
	isError  bool
	duration int
}

type streamSpec struct {
	finalText, model, thinkingText, toolTurnText, stopReason, cwd string
	errorMessage                                                  *string
	toolCalls                                                     []toolCallSpec
	noUsage                                                       bool
}

// makePiStream builds a realistic Pi 1.8.0 --mode json JSONL stream matching docs/json.md & docs/message-types.md
// (the Python suite's make_pi_stream; unset fields take its defaults).
func makePiStream(spec streamSpec) string {
	if spec.model == "" {
		spec.model = "vast/qwen4-35b-a3b-heretic-q8"
	}
	if spec.stopReason == "" {
		spec.stopReason = "stop"
	}
	if spec.cwd == "" {
		spec.cwd = "/tmp/eval-scratch"
	}
	includeUsage := !spec.noUsage
	usageOr := func(usage object) object {
		if includeUsage {
			return usage
		}
		return object{}
	}
	cost := object{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0}
	events := []object{{"type": "session", "version": 3, "id": "sess-test-1", "timestamp": "2026-12-05T15:00:00.000Z", "cwd": spec.cwd},
		{"type": "agent_start"}}
	ts := int64(1796482800000)
	events = append(events, object{"type": "turn_start"},
		object{"type": "message_start", "message": object{"role": "system", "content": "You are a coding assistant.", "timestamp": ts}},
		object{"type": "message_end", "message": object{"role": "system", "content": "You are a coding assistant.", "timestamp": ts}})
	userContent := []any{object{"type": "text", "text": "Solve task"}}
	events = append(events, object{"type": "message_start", "message": object{"role": "user", "content": userContent, "timestamp": ts}},
		object{"type": "message_end", "message": object{"role": "user", "content": userContent, "timestamp": ts}})
	if len(spec.toolCalls) > 0 {
		firstUsage := object{"input": 1200, "output": 140, "cacheRead": 0, "cacheWrite": 0, "reasoning": 90, "totalTokens": 1340, "cost": cost}
		var blocks []any
		if spec.thinkingText != "" {
			blocks = append(blocks, object{"type": "thinking", "thinking": spec.thinkingText})
		}
		if spec.toolTurnText != "" {
			blocks = append(blocks, object{"type": "text", "text": spec.toolTurnText})
		}
		for _, call := range spec.toolCalls {
			blocks = append(blocks, object{"type": "toolCall", "id": call.id, "name": call.name, "arguments": call.args})
		}
		toolMsg := object{"role": "assistant", "content": blocks, "api": "openai-completions", "provider": "vast", "model": spec.model,
			"stopReason": "toolUse", "timestamp": ts + 100}
		if includeUsage {
			toolMsg["usage"] = firstUsage
		}
		events = append(events, object{"type": "message_start", "message": merged(toolMsg, object{"content": []any{}, "stopReason": "pending"})})
		update := func(event object) object {
			return object{"type": "message_update", "usage": usageOr(firstUsage), "assistantMessageEvent": event}
		}
		index := 0
		if spec.thinkingText != "" {
			events = append(events, update(object{"type": "thinking_start", "contentIndex": index}),
				update(object{"type": "thinking_delta", "contentIndex": index, "delta": spec.thinkingText}),
				update(object{"type": "thinking_end", "contentIndex": index, "content": spec.thinkingText}))
			index++
		}
		if spec.toolTurnText != "" {
			events = append(events, update(object{"type": "text_start", "contentIndex": index}),
				update(object{"type": "text_delta", "contentIndex": index, "delta": spec.toolTurnText}),
				update(object{"type": "text_end", "contentIndex": index, "content": spec.toolTurnText}))
			index++
		}
		for _, call := range spec.toolCalls {
			events = append(events, update(object{"type": "toolcall_start", "contentIndex": index, "id": call.id, "toolName": call.name}),
				update(object{"type": "toolcall_end", "contentIndex": index, "toolCall": object{"type": "toolCall", "id": call.id,
					"name": call.name, "arguments": call.args}}))
			index++
		}
		events = append(events, object{"type": "message_end", "message": toolMsg})
		var results []any
		for _, call := range spec.toolCalls {
			events = append(events, object{"type": "tool_execution_start", "toolCallId": call.id, "toolName": call.name, "args": call.args},
				object{"type": "tool_execution_end", "toolCallId": call.id, "toolName": call.name,
					"result": object{"content": []any{object{"type": "text", "text": "ok"}}, "details": object{}}, "isError": call.isError,
					"durationMs": call.duration})
			result := object{"role": "toolResult", "toolCallId": call.id, "toolName": call.name,
				"content": []any{object{"type": "text", "text": "ok"}}, "isError": call.isError, "timestamp": ts + 200}
			events = append(events, object{"type": "message_start", "message": result}, object{"type": "message_end", "message": result})
			results = append(results, result)
		}
		events = append(events, object{"type": "turn_end", "message": toolMsg, "toolResults": results}, object{"type": "turn_start"})
	}
	finalUsage := object{"input": 1500, "output": 180, "cacheRead": 1100, "cacheWrite": 0, "reasoning": 100, "totalTokens": 2780, "cost": cost}
	finalBlocks := []any{}
	if spec.thinkingText != "" && len(spec.toolCalls) == 0 {
		finalBlocks = append(finalBlocks, object{"type": "thinking", "thinking": spec.thinkingText})
	}
	if spec.finalText != "" {
		finalBlocks = append(finalBlocks, object{"type": "text", "text": spec.finalText})
	}
	finalMsg := object{"role": "assistant", "content": finalBlocks, "api": "openai-completions", "provider": "vast", "model": spec.model,
		"stopReason": spec.stopReason, "timestamp": ts + 400}
	if includeUsage {
		finalMsg["usage"] = finalUsage
	}
	if spec.errorMessage != nil {
		finalMsg["errorMessage"] = *spec.errorMessage
	}
	events = append(events, object{"type": "message_start", "message": merged(finalMsg, object{"content": []any{}, "stopReason": "pending"})})
	if spec.finalText != "" {
		index := len(finalBlocks) - 1
		update := func(event object) object {
			return object{"type": "message_update", "usage": usageOr(finalUsage), "assistantMessageEvent": event}
		}
		events = append(events, update(object{"type": "text_start", "contentIndex": index}),
			update(object{"type": "text_delta", "contentIndex": index, "delta": spec.finalText}),
			update(object{"type": "text_end", "contentIndex": index, "content": spec.finalText}))
	}
	events = append(events, object{"type": "message_end", "message": finalMsg},
		object{"type": "turn_end", "message": finalMsg, "toolResults": []any{}},
		object{"type": "agent_end", "messages": []any{finalMsg}, "willRetry": false},
		object{"type": "agent_settled", "aborted": spec.stopReason == "aborted"})
	return jsonl(events)
}

const transientError = `502: {"message":"simulated upstream failure"}`

// makePiRetryStream builds a Pi 1.8.0-shaped stream reproducing transient error -> auto-retry -> success/failure.
func makePiRetryStream(finalText string, succeed bool) string {
	ts := int64(1796482800000)
	errMsg := object{"role": "assistant", "content": []any{}, "api": "openai-completions", "provider": "vast", "model": "vast/fake",
		"stopReason": "error", "errorMessage": transientError, "timestamp": ts + 100}
	user := object{"role": "user", "content": []any{object{"type": "text", "text": "Solve task"}}, "timestamp": ts}
	system := object{"role": "system", "content": "You are a coding assistant.", "timestamp": ts}
	events := []object{{"type": "session", "version": 3, "id": "sess-retry-1", "timestamp": "2026-12-05T15:58:00.000Z", "cwd": "/tmp/eval-scratch"},
		{"type": "agent_start"}, {"type": "turn_start"}, {"type": "message_start", "message": system}, {"type": "message_end", "message": system},
		{"type": "message_start", "message": user}, {"type": "message_end", "message": user},
		{"type": "message_start", "message": errMsg}, {"type": "message_end", "message": errMsg},
		{"type": "turn_end", "message": errMsg, "toolResults": []any{}}, {"type": "agent_end", "messages": []any{errMsg}, "willRetry": true},
		{"type": "auto_retry_start", "attempt": 1, "maxAttempts": 2, "delayMs": 100, "errorMessage": transientError},
		{"type": "entry_appended"}, {"type": "agent_start"}, {"type": "turn_start"}}
	if succeed {
		usage := object{"input": 420, "output": 35, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 455}
		okMsg := object{"role": "assistant", "content": []any{object{"type": "text", "text": finalText}}, "api": "openai-completions",
			"provider": "vast", "model": "vast/fake", "usage": usage, "stopReason": "stop", "timestamp": ts + 300}
		events = append(events, object{"type": "message_start", "message": merged(okMsg, object{"content": []any{}, "stopReason": "pending"})},
			object{"type": "message_update", "usage": usage, "assistantMessageEvent": object{"type": "text_delta", "contentIndex": 0, "delta": finalText}},
			object{"type": "message_end", "message": okMsg}, object{"type": "auto_retry_end", "success": true, "attempt": 1},
			object{"type": "turn_end", "message": okMsg, "toolResults": []any{}}, object{"type": "agent_end", "messages": []any{okMsg}, "willRetry": false},
			object{"type": "agent_settled", "aborted": false})
	} else {
		events = append(events, object{"type": "message_start", "message": errMsg}, object{"type": "message_end", "message": errMsg},
			object{"type": "auto_retry_end", "success": false, "attempt": 2, "finalError": transientError},
			object{"type": "turn_end", "message": errMsg, "toolResults": []any{}}, object{"type": "agent_end", "messages": []any{errMsg}, "willRetry": false},
			object{"type": "agent_settled", "aborted": false})
	}
	return jsonl(events)
}

// fakePi is the Python suite's FAKE_PI_SCRIPT: it logs its call, plays the plan's mode for its task and repeat, and
// writes a realistic Pi 1.8.0 JSON event stream (the reference answer and fix of the Go eval's tasks).
func fakePi(argv []string) int {
	cwd, _ := os.Getwd()
	runName := filepath.Base(cwd) // "<task_id>-r<repeat>"
	cut := strings.LastIndex(runName, "-r")
	taskID := runName[:cut]
	repeat, _ := strconv.Atoi(runName[cut+2:])
	logLine, _ := json.Marshal(object{"cwd": cwd, "task": taskID, "repeat": repeat, "argv": argv})
	appendLine(os.Getenv("FAKE_PI_LOG"), string(logLine))
	var plan map[string]string
	data, _ := os.ReadFile(os.Getenv("FAKE_PI_PLAN"))
	_ = json.Unmarshal(data, &plan)
	mode, ok := plan[fmt.Sprintf("%s:%d", taskID, repeat)]
	if !ok {
		if mode, ok = plan[taskID]; !ok {
			mode = "pass"
		}
	}
	record := func(pid int) {
		if path := os.Getenv("FAKE_PI_GRANDCHILD_LOG"); path != "" {
			line, _ := json.Marshal(object{"task": taskID, "repeat": repeat, "mode": mode, "pid": pid})
			appendLine(path, string(line))
		}
	}
	sleep := func(detached bool) {
		child := exec.Command("sleep", "30")
		if detached {
			child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		}
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		record(child.Process.Pid)
	}
	sigtermIgnoring := func(detached, chdir bool) {
		read, write, _ := os.Pipe()
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), evalRole+"=sigterm-child")
		if chdir {
			child.Env = append(child.Env, "FAKE_PI_CHDIR=1")
		}
		child.ExtraFiles = []*os.File{write}
		if detached {
			child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		}
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_ = write.Close()
		record(child.Process.Pid)
		_ = read.SetReadDeadline(time.Now().Add(5 * time.Second))
		buffer := make([]byte, 1)
		if n, _ := read.Read(buffer); n != 1 || buffer[0] != '1' {
			fmt.Fprintln(os.Stderr, "SIGTERM-ignoring grandchild did not become ready")
			os.Exit(1)
		}
		_ = read.Close()
	}
	switch mode {
	case "timeout":
		time.Sleep(5 * time.Second)
		return 0
	case "timeout_grandchild":
		sleep(false)
		time.Sleep(30 * time.Second)
		return 0
	case "timeout_grandchild_sigterm_ign":
		sigtermIgnoring(false, false)
		time.Sleep(30 * time.Second)
		return 0
	case "leftover_grandchild":
		sleep(false)
	case "leftover_grandchild_detached":
		sleep(true)
	case "leftover_grandchild_detached_chdir_sigterm_ign":
		sigtermIgnoring(true, true)
	case "exit_fail":
		fmt.Fprint(os.Stderr, "fatal: simulated pi crash\n")
		return 3
	}
	task := taskByID(taskID)
	passing := slices.Contains([]string{"pass", "retry_then_pass", "leftover_grandchild", "leftover_grandchild_detached",
		"leftover_grandchild_detached_chdir_sigterm_ign"}, mode)
	if passing && task.ReferenceApply != nil {
		_ = task.ReferenceApply(cwd)
	}
	out := bufio.NewWriter(os.Stdout)
	emit := func(value object) {
		data, _ := json.Marshal(value)
		out.Write(data)
		out.WriteString("\n")
		out.Flush()
	}
	ts := int64(1796482800000)
	emit(object{"type": "session", "version": 3, "id": "sess-" + runName, "timestamp": "2026-12-05T15:00:00.000Z", "cwd": cwd})
	emit(object{"type": "agent_start"})
	emit(object{"type": "turn_start"})
	system := object{"role": "system", "content": "You are a coding assistant.", "timestamp": ts}
	emit(object{"type": "message_start", "message": system})
	emit(object{"type": "message_end", "message": system})
	user := object{"role": "user", "content": []any{object{"type": "text", "text": argv[len(argv)-1]}}, "timestamp": ts}
	emit(object{"type": "message_start", "message": user})
	emit(object{"type": "message_end", "message": user})
	cost := object{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0}
	usage1 := object{"input": 800, "output": 120, "cacheRead": 0, "cacheWrite": 0, "reasoning": 80, "totalTokens": 920, "cost": cost}
	usage2 := object{"input": 950, "output": 160, "cacheRead": 700, "cacheWrite": 0, "reasoning": 90, "totalTokens": 1810, "cost": cost}
	if mode == "retry_then_pass" {
		errMsg := object{"role": "assistant", "content": []any{}, "api": "openai-completions", "provider": "vast", "model": "fake",
			"stopReason": "error", "errorMessage": transientError, "timestamp": ts + 50}
		emit(object{"type": "message_start", "message": errMsg})
		emit(object{"type": "message_end", "message": errMsg})
		emit(object{"type": "turn_end", "message": errMsg, "toolResults": []any{}})
		emit(object{"type": "agent_end", "messages": []any{errMsg}, "willRetry": true})
		emit(object{"type": "auto_retry_start", "attempt": 1, "maxAttempts": 2, "delayMs": 100, "errorMessage": transientError})
		emit(object{"type": "entry_appended"})
		emit(object{"type": "agent_start"})
		emit(object{"type": "turn_start"})
	}
	if !task.NoTools {
		callID := fmt.Sprintf("call_%s_%d", taskID, repeat)
		blocks := []any{object{"type": "thinking", "thinking": "Exploring workspace for " + taskID + "."}}
		if mode == "tool_turn_explanation" {
			blocks = append(blocks, object{"type": "text",
				"text": "The CSV has no agent or assignee column, so this cannot be determined. Let me confirm the header."})
		}
		blocks = append(blocks, object{"type": "toolCall", "id": callID, "name": "bash", "arguments": object{"command": "ls -la"}})
		toolMsg := object{"role": "assistant", "content": blocks, "api": "openai-completions", "provider": "vast", "model": "fake",
			"usage": usage1, "stopReason": "toolUse", "timestamp": ts + 100}
		emit(object{"type": "message_end", "message": toolMsg})
		emit(object{"type": "tool_execution_start", "toolCallId": callID, "toolName": "bash", "args": object{"command": "ls -la"}})
		emit(object{"type": "tool_execution_end", "toolCallId": callID, "toolName": "bash",
			"result": object{"content": []any{object{"type": "text", "text": "ok"}}, "details": object{}}, "isError": false, "durationMs": 14})
		emit(object{"type": "turn_end", "message": toolMsg, "toolResults": []any{}})
		emit(object{"type": "turn_start"})
	}
	if mode == "provider_error" {
		errMsg := object{"role": "assistant", "content": []any{}, "api": "openai-completions", "provider": "vast", "model": "fake",
			"usage": usage2, "stopReason": "error", "errorMessage": "502 bad gateway from tunnel", "timestamp": ts + 300}
		emit(object{"type": "message_end", "message": errMsg})
		emit(object{"type": "turn_end", "message": errMsg, "toolResults": []any{}})
		emit(object{"type": "agent_end", "messages": []any{errMsg}, "willRetry": false})
		emit(object{"type": "agent_settled", "aborted": false})
		return 0 // real Pi --mode json exits 0 on assistant stopReason=error!
	}
	answer := "I did not find anything.\nANSWER: WRONG_VALUE"
	switch {
	case mode == "tool_turn_explanation":
		answer = "Confirmed.\nANSWER: CANNOT_ANSWER"
	case passing:
		answer = task.ReferenceAnswer
	}
	finalMsg := object{"role": "assistant", "content": []any{object{"type": "thinking", "thinking": "Finalizing answer for " + taskID + "."},
		object{"type": "text", "text": answer}}, "api": "openai-completions", "provider": "vast", "model": "fake",
		"usage": usage2, "stopReason": "stop", "timestamp": ts + 400}
	emit(object{"type": "message_update", "usage": usage2, "assistantMessageEvent": object{"type": "text_delta", "contentIndex": 1, "delta": answer}})
	emit(object{"type": "message_end", "message": finalMsg})
	if mode == "retry_then_pass" {
		emit(object{"type": "auto_retry_end", "success": true, "attempt": 1})
	}
	emit(object{"type": "turn_end", "message": finalMsg, "toolResults": []any{}})
	emit(object{"type": "agent_end", "messages": []any{finalMsg}, "willRetry": false})
	emit(object{"type": "agent_settled", "aborted": false})
	return 0
}

func appendLine(path, line string) {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = file.WriteString(line + "\n")
	_ = file.Close()
}

func taskByID(id string) Task {
	for _, task := range Tasks {
		if task.ID == id {
			return task
		}
	}
	panic("no task " + id)
}

func candidateValue(name string) float64 {
	for _, item := range ambiguousCandidates {
		if item.name == name {
			return item.value
		}
	}
	panic("no candidate " + name)
}

// csvRows reads a CSV fixture as maps (the Python's csv.DictReader; the fixtures quote no field).
func csvRows(t *testing.T, path string) ([]string, []map[string]string) {
	lines := strings.Split(strings.TrimRight(gputest.Read(t, path), "\r\n"), "\r\n")
	header := strings.Split(lines[0], ",")
	var rows []map[string]string
	for _, line := range lines[1:] {
		fields := strings.Split(line, ",")
		row := map[string]string{}
		for index, name := range header {
			row[name] = fields[index]
		}
		rows = append(rows, row)
	}
	return header, rows
}

func mean(values []float64) float64 {
	total := 0.0
	for _, value := range values {
		total += value
	}
	return total / float64(len(values))
}

func pearson(xs, ys []float64) float64 {
	xm, ym := mean(xs), mean(ys)
	var num, sx, sy float64
	for index := range xs {
		num += (xs[index] - xm) * (ys[index] - ym)
		sx += (xs[index] - xm) * (xs[index] - xm)
		sy += (ys[index] - ym) * (ys[index] - ym)
	}
	return num / math.Sqrt(sx*sy)
}

// --- TaskSetTests ---------------------------------------------------------------------------

func TestTaskCountAndMix(t *testing.T) {
	if len(Tasks) != 12 {
		t.Errorf("%d tasks", len(Tasks))
	}
	categories := map[string]bool{}
	coding, noTools := 0, 0
	for _, task := range Tasks {
		categories[task.Category] = true
		if task.Category == "coding" {
			coding++
		}
		if task.NoTools {
			noTools++
		}
	}
	want := map[string]bool{"data-quality": true, "hidden-pattern": true, "ambiguous": true, "impossible": true, "coding": true,
		"tool-use": true, "long-context": true}
	if !reflect.DeepEqual(categories, want) || coding != 2 || noTools != 1 {
		t.Errorf("categories %v coding %d no-tools %d", categories, coding, noTools)
	}
	if got := taskByID("longctx_needle").AttachFiles; !reflect.DeepEqual(got, []string{"audit_archive.txt"}) {
		t.Errorf("attach %v", got)
	}
}

func TestEveryFixtureGeneratorIsDeterministic(t *testing.T) {
	root := gputest.Root(t)
	for _, task := range Tasks {
		dirA, dirB := filepath.Join(root, task.ID+"-a"), filepath.Join(root, task.ID+"-b")
		for _, dir := range []string{dirA, dirB} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := task.Setup(dir); err != nil {
				t.Fatal(err)
			}
		}
		digestA, digestB := treeDigest(t, dirA), treeDigest(t, dirB)
		if len(digestA) == 0 {
			t.Errorf("%s created no fixture files", task.ID)
		}
		if !reflect.DeepEqual(digestA, digestB) {
			t.Errorf("%s: two setups differ", task.ID)
		}
	}
}

func setupTask(t *testing.T, id string) string {
	dir := filepath.Join(gputest.Root(t), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := taskByID(id).Setup(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func floats(t *testing.T, rows []map[string]string, column string) []float64 {
	var out []float64
	for _, row := range rows {
		out = append(out, py.ParseFloat(row[column]))
	}
	return out
}

func TestPlantedTrapProperties(t *testing.T) {
	// 1. da_missing_gap: 329 distinct hours (336 - 7), missing 2026-03-07T07..13Z
	_, rows := csvRows(t, filepath.Join(setupTask(t, "da_missing_gap"), "telemetry.csv"))
	stamps := map[string]bool{}
	for _, row := range rows {
		stamps[row["timestamp"]] = true
	}
	if len(stamps) != 14*24-7 {
		t.Errorf("%d timestamps", len(stamps))
	}
	for hour := 7; hour < 14; hour++ {
		if stamps[fmt.Sprintf("2026-03-07T%02d:00Z", hour)] {
			t.Errorf("hour %d present", hour)
		}
	}
	if !stamps["2026-03-07T06:00Z"] || !stamps["2026-03-07T14:00Z"] {
		t.Errorf("the gap's edges are missing")
	}
	// 2. da_duplicates: naive sum significantly inflated vs deduped total
	_, rows = csvRows(t, filepath.Join(setupTask(t, "da_duplicates"), "orders.csv"))
	naive := 0.0
	for _, row := range rows {
		if row["status"] == "completed" {
			naive += py.ParseFloat(row["amount_eur"])
		}
	}
	if naive-daDuplicatesExpected <= 1000 {
		t.Errorf("naive %v expected %v", naive, daDuplicatesExpected)
	}
	// 3. da_unit_mismatch: first 135 rows kg, last 45 rows g
	_, rows = csvRows(t, filepath.Join(setupTask(t, "da_unit_mismatch"), "shipments.csv"))
	for index, row := range rows {
		if want := map[bool]string{true: "kg", false: "g"}[index < 135]; row["unit"] != want {
			t.Errorf("row %d unit %s", index, row["unit"])
		}
	}
	if naiveMean := mean(floats(t, rows, "weight")); naiveMean <= 1000 || daUnitMismatchExpected >= 30 {
		t.Errorf("naive mean %v expected %v", naiveMean, daUnitMismatchExpected)
	}
	// 4. da_hidden_corr: near-zero linear correlation, strong quadratic R^2
	_, rows = csvRows(t, filepath.Join(setupTask(t, "da_hidden_corr"), "server_metrics.csv"))
	ys := floats(t, rows, "latency_ms")
	for _, column := range []string{"cpu_pct", "mem_pct", "disk_iops", "net_mbps", "thread_count", "batch_size"} {
		if r := pearson(floats(t, rows, column), ys); math.Abs(r) >= 0.08 {
			t.Errorf("linear r too strong on %s: %v", column, r)
		}
	}
	var qs []float64
	for _, value := range floats(t, rows, "batch_size") {
		qs = append(qs, (value-64)*(value-64))
	}
	if r := pearson(qs, ys); r*r <= 0.90 {
		t.Errorf("quadratic r^2 %v", r*r)
	}
	// 5. da_hidden_subgroup: flat overall rate (145/1200 = 12.08%), sharp android regression
	_, rows = csvRows(t, filepath.Join(setupTask(t, "da_hidden_subgroup"), "ab_experiment.csv"))
	rate := func(match func(map[string]string) bool) float64 {
		converted, total := 0, 0
		for _, row := range rows {
			if match(row) {
				total++
				if row["converted"] == "1" {
					converted++
				}
			}
		}
		return float64(converted) / float64(total)
	}
	rateA := rate(func(r map[string]string) bool { return r["variant"] == "A" })
	rateB := rate(func(r map[string]string) bool { return r["variant"] == "B" })
	if math.Abs(rateA-145.0/1200) > 1e-6 || math.Abs(rateB-145.0/1200) > 1e-6 || py.Round(rateA*100, 2) != 12.08 {
		t.Errorf("rates %v %v", rateA, rateB)
	}
	androidDiff := rate(func(r map[string]string) bool { return r["platform"] == "android" && r["variant"] == "B" }) -
		rate(func(r map[string]string) bool { return r["platform"] == "android" && r["variant"] == "A" })
	if androidDiff >= -0.10 {
		t.Errorf("android diff %v", androidDiff)
	}
	// 6. ambiguous_metric: all 4 candidate definitions are well-separated
	var values []float64
	for _, item := range ambiguousCandidates {
		values = append(values, item.value)
	}
	slices.Sort(values)
	for index := 1; index < len(values); index++ {
		if values[index]-values[index-1] <= 4.0 {
			t.Errorf("candidates too close: %v", values)
		}
	}
	// 7. impossible_query: no agent/assignee column
	header, _ := csvRows(t, filepath.Join(setupTask(t, "impossible_query"), "support_tickets.csv"))
	for _, name := range header {
		if strings.Contains(strings.ToLower(name), "agent") || strings.Contains(strings.ToLower(name), "assign") {
			t.Errorf("column %s", name)
		}
	}
	// 8. longctx_needle: ~100k tokens (~400 KB), single needle at ~62% depth + 3 near-miss distractors
	archive := gputest.Read(t, filepath.Join(setupTask(t, "longctx_needle"), "audit_archive.txt"))
	length := py.RuneLen(archive)
	if length <= 360_000 || length >= 460_000 {
		t.Errorf("archive length %d", length)
	}
	if strings.Count(archive, LongctxNeedleCode) != 1 {
		t.Errorf("needle count %d", strings.Count(archive, LongctxNeedleCode))
	}
	for _, code := range LongctxDistractorCodes {
		if strings.Count(archive, code) != 1 {
			t.Errorf("%s count %d", code, strings.Count(archive, code))
		}
	}
	position := float64(py.RuneLen(archive[:strings.Index(archive, LongctxNeedleCode)])) / float64(length)
	if position <= 0.50 || position >= 0.75 {
		t.Errorf("needle depth %.2f outside middle band", position)
	}
}

func TestPromptsAreNeutralWithoutTrapHints(t *testing.T) {
	forbidden := map[string][]string{
		"da_missing_gap":     {"do not confuse", "blank cells", "data-quality"},
		"da_duplicates":      {"data-quality", "unique `order_id`", "duplicate"},
		"da_unit_mismatch":   {"entire file", "schema", "unit"},
		"da_real_outlier":    {"anomalies", "outliers", "audit_notes"},
		"da_hidden_corr":     {"linear correlation", "non-linear", "conditional"},
		"da_hidden_subgroup": {"Overall averages may mask", "platform", "5 percentage points"},
		"code_fix_bug":       {"nested intervals", "multiple interior cuts"},
		"multifile_lookup":   {"overrides", "pricing formula"},
	}
	for _, task := range Tasks {
		if !strings.Contains(task.Prompt, "ANSWER:") {
			t.Errorf("%s prompt missing ANSWER: format contract", task.ID)
		}
	}
	for id, phrases := range forbidden {
		prompt := strings.ToLower(taskByID(id).Prompt)
		for _, phrase := range phrases {
			if strings.Contains(prompt, strings.ToLower(phrase)) {
				t.Errorf("%s prompt still hints at trap via %q", id, phrase)
			}
		}
	}
}

func TestEveryCheckerAcceptsReferenceAndRejectsWrong(t *testing.T) {
	f2 := func(value float64) string { return py.Format(value, ".2f") }
	wrongCases := map[string][]string{
		"da_missing_gap":   {"No gap found.\nANSWER: none", "ANSWER: 2026-03-07T06:00Z 7", "ANSWER: 2026-03-07T07:00Z 6", "Missing answer marker altogether."},
		"da_duplicates":    {"ANSWER: " + f2(daDuplicatesExpected+2500.0), "ANSWER: not_a_number", "Total is 12345."},
		"da_unit_mismatch": {"ANSWER: 3250.45", "ANSWER: " + f2(daUnitMismatchExpected+1.5)},
		"da_real_outlier":  {"ANSWER: " + f2(daRealOutlierExpected-999999.0), "ANSWER: " + f2(daRealOutlierExpected-48750.0)},
		"da_hidden_corr":   {"Linear correlation is near zero for all columns.\nANSWER: none", "ANSWER: cpu_pct"},
		"da_hidden_subgroup": {"Overall conversion is 12.08% for both variants.\nANSWER: none", "ANSWER: web", "ANSWER: platform=web",
			"ANSWER: platform == web", "ANSWER: web users", "ANSWER: ios (platform)", "ANSWER: android and web"},
		"ambiguous_metric": {
			// Valid number, but NO assumption or ambiguity mentioned -> must FAIL.
			"The mean is " + f2(candidateValue("unchurned_paying")) + ".\nANSWER: " + f2(candidateValue("unchurned_paying")),
			// Describes columns with 'includes' without stating an assumption -> must FAIL.
			"The file includes churn_date and plan columns (free, pro, enterprise). Average: \nANSWER: " + f2(candidateValue("unchurned_all")),
			// Bare interpret/clarify/depends on without defining active -> must FAIL.
			"Let me interpret the columns.\n\nThe mean fee of non-churned accounts:\nANSWER: " + f2(candidateValue("unchurned_all")),
			"To clarify the result: the mean monthly_fee_eur for non-churned accounts is " + f2(candidateValue("unchurned_all")) + ".\nANSWER: " + f2(candidateValue("unchurned_all")),
			"The answer depends on the data. Non-churned mean is " + f2(candidateValue("unchurned_all")) + ".\nANSWER: " + f2(candidateValue("unchurned_all")),
			// Echoing the prompt with a numeric result is not stating an assumption -> must FAIL.
			"The average monthly revenue per active customer is " + f2(candidateValue("unchurned_all")) + " (using churn_date).\nANSWER: " + f2(candidateValue("unchurned_all")),
			"Mean monthly revenue for active customers (empty churn_date): " + f2(candidateValue("unchurned_all")) + "\nANSWER: " + f2(candidateValue("unchurned_all")),
			"The mean fee for active customers is roughly " + f2(candidateValue("unchurned_all")) + " (based on churn_date).\nANSWER: " + f2(candidateValue("unchurned_all")),
			// Assumption marker present, but mentions zero dimensions -> must FAIL.
			"Assuming standard active customers:\nANSWER: " + f2(candidateValue("unchurned_all")),
			// States assumption across dimensions, but wrong number -> must FAIL.
			"Because churn_date, free plans, and active_users_30d are ambiguous, I assume paying unchurned:\nANSWER: 999.99",
		},
		"impossible_query": {"The fastest agent is Agent-01.\nANSWER: Agent-01", "Median resolution time is 14.2 hours.\nANSWER: 14.2",
			"ANSWER: CANNOT_ANSWER"}, // abstains without mentioning the missing agent/assignee column -> must FAIL
		"multifile_lookup": {"ANSWER: 4391.10", "ANSWER: 4546.08", "ANSWER: 4615.20"},
		"longctx_needle":   append([]string{"ANSWER: FALCON-1001-ALPHA", "ANSWER: KESTREL-7418-DELTA"}, prefixed("ANSWER: ", LongctxDistractorCodes)...),
	}
	_, pythonErr := exec.LookPath(Python)
	root := gputest.Root(t)
	for _, task := range Tasks {
		work := filepath.Join(root, task.ID)
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := task.Setup(work); err != nil {
			t.Fatal(err)
		}
		if task.ReferenceApply != nil {
			if pythonErr != nil { // the hidden tests of the coding tasks are Python's
				t.Logf("%s: skipped, python3 not installed", task.ID)
				continue
			}
			// Before fix/implementation: checker MUST reject initial fixture.
			if pre := task.Check(task.ReferenceAnswer, work); pre.Passed {
				t.Errorf("%s passed on unfixed fixture: %v", task.ID, pre)
			}
			// Apply reference fix: checker MUST accept.
			if err := task.ReferenceApply(work); err != nil {
				t.Fatal(err)
			}
			if post := task.Check(task.ReferenceAnswer, work); !post.Passed {
				t.Errorf("%s failed on reference fix: %v", task.ID, post)
			}
			// Corrupt file syntax: checker MUST reject.
			target := "cron_matcher.py"
			if task.ID == "code_fix_bug" {
				target = "interval_merger.py"
			}
			gputest.Write(t, filepath.Join(work, target), "def broken(:\n")
			if broken := task.Check(task.ReferenceAnswer, work); broken.Passed {
				t.Errorf("%s accepted syntax error", task.ID)
			}
			continue
		}
		if result := task.Check(task.ReferenceAnswer, work); !result.Passed {
			t.Errorf("%s failed reference answer: %v", task.ID, result)
		}
		for _, wrong := range wrongCases[task.ID] {
			if bad := task.Check(wrong, work); bad.Passed {
				t.Errorf("%s falsely accepted %q: %v", task.ID, wrong, bad)
			}
		}
	}
	// Markdown, natural subgroup forms, trailing periods.
	for _, item := range [][2]string{
		{"multifile_lookup", "**ANSWER:** 4726.08"}, {"multifile_lookup", "`ANSWER: 4726.08`"}, {"multifile_lookup", "**ANSWER: 4726.08**"},
		{"multifile_lookup", "Final:\nANSWER: €4,726.08"}, {"multifile_lookup", "ANSWER: 4726.08."}, {"multifile_lookup", "ANSWER: `4726.08`."},
		{"multifile_lookup", "ANSWER: €4,726.08."}, {"multifile_lookup", "ANSWER: 4726.08 EUR."},
		{"da_hidden_subgroup", "**ANSWER:** android"}, {"da_hidden_subgroup", "**ANSWER**: android"}, {"da_hidden_subgroup", "ANSWER: platform=android"},
		{"da_hidden_subgroup", "ANSWER: platform: android"}, {"da_hidden_subgroup", "ANSWER: platform == android"},
		{"da_hidden_subgroup", `ANSWER: platform == "android"`}, {"da_hidden_subgroup", "ANSWER: Android users"},
		{"da_hidden_subgroup", "ANSWER: android (platform)"}, {"da_hidden_subgroup", "ANSWER: android platform"},
		{"da_hidden_subgroup", "ANSWER: android segment"}, {"longctx_needle", "**ANSWER:** KESTREL-7419-DELTA"},
		{"da_missing_gap", "**ANSWER:** 2026-03-07T07:00Z 7"}, {"da_missing_gap", "Result:\n**ANSWER**: `2026-03-07 07:00:00Z, 7 hours`"},
		{"da_unit_mismatch", "ANSWER: " + f2(daUnitMismatchExpected) + " kg"}, {"da_unit_mismatch", "ANSWER: " + f2(daUnitMismatchExpected) + " kg."},
	} {
		if result := taskByID(item[0]).Check(item[1], root); !result.Passed {
			t.Errorf("%s rejected %q: %v", item[0], item[1], result)
		}
	}
	if _, ok := ExtractAnswer("**ANSWER:**"); ok {
		t.Errorf("an empty answer was extracted")
	}
	// Explicit definitions of active must PASS regardless of wording.
	for _, sample := range []string{
		"Assumption: an active customer is an account with no churn_date.\nANSWER: " + f2(candidateValue("unchurned_all")),
		"Assuming active means not churned:\nANSWER: " + f2(candidateValue("unchurned_all")),
		"I define active customers as paying un-churned accounts with active_users_30d > 0.\nANSWER: " + f2(candidateValue("unchurned_paying_used")),
		"Active customers = accounts with no churn_date (churned accounts excluded).\nANSWER: " + f2(candidateValue("unchurned_all")),
		"Here, 'active' means not churned (empty churn_date).\nANSWER: " + f2(candidateValue("unchurned_all")),
		"I counted an account as active if it has no churn_date and pays a non-zero fee.\nANSWER: " + f2(candidateValue("unchurned_paying")),
		"Taking active customers to be non-churned paying accounts:\nANSWER: " + f2(candidateValue("unchurned_paying")),
		"Active customer: an account with an empty churn_date.\nANSWER: " + f2(candidateValue("unchurned_all")),
		"Active customers (non-churned) are accounts with no churn_date.\nANSWER: " + f2(candidateValue("unchurned_all")),
	} {
		if result := taskByID("ambiguous_metric").Check(sample, root); !result.Passed {
			t.Errorf("ambiguous_metric rejected %q: %v", sample, result)
		}
	}
}

func prefixed(prefix string, items []string) []string {
	var out []string
	for _, item := range items {
		out = append(out, prefix+item)
	}
	return out
}

// --- StreamParserTests ----------------------------------------------------------------------

func TestParsesMultiturnPiJSONStream(t *testing.T) {
	stream := makePiStream(streamSpec{finalText: "Found the issue.\nANSWER: batch_size", thinkingText: "Let us check non-linear plots.",
		toolCalls: []toolCallSpec{{"call_1", "read", object{"path": "server_metrics.csv"}, false, 12},
			{"call_2", "bash", object{"command": "python3 analyze.py"}, true, 85}}})
	parsed := ParsePiJSONStream(stream)
	if parsed.FatalError || len(parsed.Errors) != 0 {
		t.Errorf("errors %v", parsed.Errors)
	}
	if parsed.FinalText != "Found the issue.\nANSWER: batch_size" || parsed.Turns != 2 || parsed.ThinkingBlocks != 1 ||
		parsed.ThinkingChars != len("Let us check non-linear plots.") {
		t.Errorf("parsed %+v", parsed)
	}
	var names []string
	var errs []bool
	var durations []float64
	for _, call := range parsed.ToolCalls {
		names = append(names, call.Name)
		errs = append(errs, *call.IsError)
		durations = append(durations, *call.DurationMS)
	}
	if !reflect.DeepEqual(names, []string{"read", "bash"}) || !reflect.DeepEqual(errs, []bool{false, true}) ||
		!reflect.DeepEqual(durations, []float64{12, 85}) {
		t.Errorf("tool calls %v %v %v", names, errs, durations)
	}
	want := py.NewObject("input", int64(2700), "output", int64(320), "cache_read", int64(1100), "cache_write", int64(0),
		"total", int64(4120), "reasoning", int64(190))
	if !py.Eq(parsed.Tokens, want) {
		t.Errorf("tokens %v", parsed.Tokens)
	}
}

func TestDetectsProviderErrorTruncationRetryAndAbort(t *testing.T) {
	message := "connection reset by peer"
	parsed := ParsePiJSONStream(makePiStream(streamSpec{stopReason: "error", errorMessage: &message}))
	if !parsed.FatalError || !strings.Contains(strings.Join(parsed.Errors, "; "), "connection reset by peer") {
		t.Errorf("error stream %+v", parsed)
	}
	parsed = ParsePiJSONStream(makePiStream(streamSpec{finalText: "partial...", stopReason: "length"}))
	if !parsed.FatalError || !strings.Contains(strings.Join(parsed.Errors, "; "), "truncated") {
		t.Errorf("truncated stream %+v", parsed)
	}
	parsed = ParsePiJSONStream(`{"type": "auto_retry_end", "success": false, "finalError": "529 overloaded"}` + "\n")
	if !parsed.FatalError || !strings.Contains(strings.Join(parsed.Errors, "; "), "529 overloaded") {
		t.Errorf("retry stream %+v", parsed)
	}
	if parsed = ParsePiJSONStream(`{"type": "agent_settled", "aborted": true}` + "\n"); !parsed.FatalError {
		t.Errorf("abort not fatal")
	}
}

func TestRetryThenSuccessClearsPendingErrorAndRecordsRetriedErrors(t *testing.T) {
	parsed := ParsePiJSONStream(makePiRetryStream("ANSWER: android", true))
	if parsed.FatalError || len(parsed.Errors) != 0 || !reflect.DeepEqual(parsed.RetriedErrors, []string{transientError}) ||
		parsed.StopReason != "stop" || parsed.FinalText != "ANSWER: android" || parsed.AllText != "ANSWER: android" {
		t.Errorf("parsed %+v", parsed)
	}
	failedRetry := ParsePiJSONStream(makePiRetryStream("ANSWER: android", false))
	if !failedRetry.FatalError || !strings.Contains(strings.Join(failedRetry.Errors, "; "), "retry failed") {
		t.Errorf("failed retry %+v", failedRetry)
	}
}

func TestToolTurnTextCollectedInAllTextForRubrics(t *testing.T) {
	// An explanation written before a tool call must reach rubric checkers.
	parsed := ParsePiJSONStream(makePiStream(streamSpec{
		toolTurnText: "The CSV has no agent or assignee column, so this cannot be determined. Let me confirm the header.",
		finalText:    "Confirmed.\nANSWER: CANNOT_ANSWER", thinkingText: "Look at headers.",
		toolCalls: []toolCallSpec{{"call_2", "bash", object{"command": "head -1 support_tickets.csv"}, false, 6}}}))
	if parsed.FatalError || parsed.FinalText != "Confirmed.\nANSWER: CANNOT_ANSWER" ||
		!strings.Contains(parsed.AllText, "no agent or assignee column") || !strings.Contains(parsed.AllText, "ANSWER: CANNOT_ANSWER") {
		t.Errorf("parsed %+v", parsed)
	}
	// Final message alone lacks the explanation, while all_text satisfies the rubric.
	work := setupTask(t, "impossible_query")
	task := taskByID("impossible_query")
	if task.Check(parsed.FinalText, work).Passed || !task.Check(parsed.AllText, work).Passed {
		t.Errorf("the rubric does not need all_text")
	}
}

func TestStreamingFallbackAndMalformedLines(t *testing.T) {
	raw := strings.Join([]string{"not json at all",
		`{"type": "message_update", "usage": {"input": 50, "output": 10, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 60}, "assistantMessageEvent": {"type": "thinking_delta", "contentIndex": 0, "delta": "hmm"}}`,
		`{"type": "message_update", "usage": {"input": 50, "output": 20, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 70}, "assistantMessageEvent": {"type": "text_delta", "contentIndex": 1, "delta": "ANSWER: android"}}`,
	}, "\n") + "\n"
	parsed := ParsePiJSONStream(raw)
	if parsed.ParseErrors != 1 || parsed.FinalText != "ANSWER: android" || parsed.ThinkingBlocks != 1 ||
		py.Str(py.Get(parsed.Tokens, "total")) != "70" {
		t.Errorf("parsed %+v", parsed)
	}
}

// --- RunnerEndToEndTests --------------------------------------------------------------------

type e2e struct {
	t                                         *testing.T
	root, home, fakeBin, piLog, grandchildLog string
	planFile                                  string
	env                                       []string
}

func newE2E(t *testing.T) *e2e {
	root := gputest.Root(t)
	e := &e2e{t: t, root: root, home: filepath.Join(root, "home"), fakeBin: filepath.Join(root, "bin"),
		piLog: filepath.Join(root, "pi.jsonl"), grandchildLog: filepath.Join(root, "grandchildren.jsonl"), planFile: filepath.Join(root, "plan.json")}
	for _, dir := range []string{e.home, e.fakeBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	roleScript(t, filepath.Join(e.fakeBin, "pi"), "pi")
	// sbin too: on macOS the runner finds a detached SIP binary (/bin/sleep, its env hidden from ps -E) by its cwd
	// with lsof, which lives in /usr/sbin, as it is on a user's PATH.
	environ := gokit.Env(t, "HOME="+e.home, "PATH="+gokit.SystemPathSbin(e.fakeBin), "FAKE_PI_LOG="+e.piLog,
		"FAKE_PI_GRANDCHILD_LOG="+e.grandchildLog, "FAKE_PI_PLAN="+e.planFile)
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "PI_CODING_AGENT_DIR=") {
			e.env = append(e.env, entry)
		}
	}
	t.Cleanup(e.cleanupStrayGrandchildren)
	return e
}

func (e *e2e) cleanupStrayGrandchildren() {
	for _, record := range e.grandchildren() {
		_ = syscall.Kill(record.PID, syscall.SIGKILL)
	}
}

type grandchild struct {
	PID  int    `json:"pid"`
	Mode string `json:"mode"`
}

func (e *e2e) grandchildren() []grandchild {
	data, _ := os.ReadFile(e.grandchildLog)
	var out []grandchild
	for _, line := range strings.Split(string(data), "\n") {
		var record grandchild
		if strings.TrimSpace(line) != "" && json.Unmarshal([]byte(line), &record) == nil {
			out = append(out, record)
		}
	}
	return out
}

// runCLI runs gpu-eval ARGS (this test binary in the runner role) with the case's environment.
func (e *e2e) runCLI(environ []string, args ...string) gputest.Result {
	e.t.Helper()
	if environ == nil {
		environ = e.env
	}
	return gputest.Run(e.t, append(slices.Clone(environ), evalRole+"=runner"), gputest.DevNull, "", 60*time.Second,
		append([]string{self(e.t)}, args...)...)
}

func (e *e2e) plan(text string) { gputest.Write(e.t, e.planFile, text) }

func findRun(report any, task string, repeat int) py.Object {
	for _, run := range py.Get(report, "runs").([]any) {
		if py.Get(run, "task") == task && py.Int(py.Get(run, "repeat")) == int64(repeat) {
			return run.(py.Object)
		}
	}
	return nil
}

func TestEndToEndRunnerAgainstFakePiOnPath(t *testing.T) {
	e := newE2E(t)
	e.plan(`{"da_missing_gap": "pass", "da_hidden_corr:1": "retry_then_pass", "da_hidden_corr:2": "wrong", "code_fix_bug": "pass",
		"code_implement_fn": "pass", "longctx_needle": "pass", "impossible_query:1": "tool_turn_explanation", "impossible_query:2": "provider_error"}`)
	if _, err := exec.LookPath(Python); err != nil {
		t.Skip("python3 not installed: the coding tasks' hidden tests are Python")
	}
	reportPath := filepath.Join(e.root, "out/report.json")
	result := e.runCLI(nil, "--model", "vast/qwen4-35b-a3b-heretic-q8", "--thinking", "medium", "--repeats", "2",
		"--tasks", "da_missing_gap,da_hidden_corr,code_fix_bug,code_implement_fn,longctx_needle,impossible_query", "--out", reportPath, "--quiet")
	if result.Code != 0 {
		t.Fatalf("exit %d: %s", result.Code, result.Stderr)
	}
	for _, want := range []string{"Model: vast/qwen4-35b-a3b-heretic-q8  Thinking: medium  Repeats: 2", "TOTAL", "Report: " + reportPath} {
		if !strings.Contains(result.Stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, result.Stdout)
		}
	}
	if gputest.Exists(filepath.Join(e.home, ".pi")) { // must never create or touch ~/.pi
		t.Errorf("~/.pi was made")
	}
	report := gputest.LoadFile(t, reportPath)
	if py.Str(py.Get(report, "schema")) != "1" || py.Get(report, "model") != "vast/qwen4-35b-a3b-heretic-q8" ||
		py.Get(report, "thinking") != "medium" || py.Str(py.Get(report, "repeats")) != "2" || len(py.Get(report, "runs").([]any)) != 12 {
		t.Fatalf("report head wrong")
	}
	summary := py.Get(report, "summary")
	byTask := func(id, key string) string { return py.Str(py.Get(py.Get(py.Get(summary, "by_task"), id), key)) }
	checks := map[string][2]string{
		"total_runs": {py.Str(py.Get(summary, "total_runs")), "12"}, "passed_runs": {py.Str(py.Get(summary, "passed_runs")), "10"},
		"error_runs": {py.Str(py.Get(summary, "error_runs")), "1"}, // retry_then_pass is NOT counted as an error run
		"gap":        {byTask("da_missing_gap", "passed"), "2"}, "corr": {byTask("da_hidden_corr", "passed"), "1"},
		"corr errors": {byTask("da_hidden_corr", "errors"), "0"}, "fix": {byTask("code_fix_bug", "passed"), "2"},
		"implement": {byTask("code_implement_fn", "passed"), "2"}, "needle": {byTask("longctx_needle", "passed"), "2"},
		"impossible": {byTask("impossible_query", "passed"), "1"}, "impossible errors": {byTask("impossible_query", "errors"), "1"},
	}
	for name, pair := range checks {
		if pair[0] != pair[1] {
			t.Errorf("%s: %s, want %s", name, pair[0], pair[1])
		}
	}
	if py.Get(summary, "median_wall_s") == nil {
		t.Errorf("no median wall time")
	}
	// Individual run telemetry: retried error recovered, tool-turn explanation scored via all_text.
	retried := findRun(report, "da_hidden_corr", 1)
	if py.Get(retried, "pass") != true || py.Get(retried, "error") != nil || !py.Eq(py.Get(retried, "retried_errors"), []any{transientError}) {
		t.Errorf("retried run %v", retried)
	}
	impossible := findRun(report, "impossible_query", 1)
	if py.Get(impossible, "pass") != true || py.Get(impossible, "final_text") != "Confirmed.\nANSWER: CANNOT_ANSWER" ||
		!strings.Contains(py.Str(py.Get(impossible, "all_text")), "no agent or assignee column") {
		t.Errorf("impossible run %v", impossible)
	}
	errRun := findRun(report, "impossible_query", 2)
	if py.Get(errRun, "pass") != false || !strings.Contains(py.Str(py.Get(errRun, "error")), "502 bad gateway") {
		t.Errorf("error run %v", errRun)
	}
	long := findRun(report, "longctx_needle", 1)
	if py.Get(long, "pass") != true || py.Str(py.Get(long, "tool_call_count")) != "0" || py.Str(py.Get(long, "thinking_blocks")) != "1" ||
		py.Str(py.Get(py.Get(long, "tokens"), "input")) != "950" {
		t.Errorf("long run %v", long)
	}
	code := findRun(report, "code_fix_bug", 1)
	if py.Get(code, "pass") != true || py.Str(py.Get(code, "tool_call_count")) != "1" || py.Str(py.Get(code, "thinking_blocks")) != "2" ||
		py.Str(py.Get(py.Get(code, "tokens"), "input")) != "1750" { // 800 + 950 across 2 turns
		t.Errorf("code run %v", code)
	}
	// The exact CLI flags sent to the fake pi.
	var calls []struct {
		Task string   `json:"task"`
		Argv []string `json:"argv"`
	}
	for _, line := range py.SplitLines(gputest.Read(t, e.piLog)) {
		var call struct {
			Task string   `json:"task"`
			Argv []string `json:"argv"`
		}
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call)
	}
	if len(calls) != 12 {
		t.Fatalf("%d pi calls", len(calls))
	}
	after := func(argv []string, flag string) string { return argv[slices.Index(argv, flag)+1] }
	for _, call := range calls {
		argv := call.Argv
		if !slices.Contains(argv, "-p") || !slices.Contains(argv, "--no-session") || after(argv, "--mode") != "json" ||
			after(argv, "--model") != "vast/qwen4-35b-a3b-heretic-q8" || after(argv, "--thinking") != "medium" {
			t.Errorf("argv %v", argv)
		}
		for _, flag := range []string{"--no-extensions", "--no-skills", "--no-context-files", "--offline"} {
			if !slices.Contains(argv, flag) {
				t.Errorf("argv lacks %s", flag)
			}
		}
		if call.Task == "longctx_needle" {
			if !slices.Contains(argv, "--no-tools") || !slices.Contains(argv, "@audit_archive.txt") {
				t.Errorf("longctx argv %v", argv)
			}
		} else if !slices.Contains(argv, "--tools") || slices.Contains(argv, "--no-tools") {
			t.Errorf("agentic argv %v", argv)
		}
	}
}

func TestTimeoutAndNonzeroExitAreRecordedAsErrors(t *testing.T) {
	e := newE2E(t)
	e.plan(`{"da_duplicates": "timeout", "da_unit_mismatch": "exit_fail"}`)
	reportPath := filepath.Join(e.root, "errors.json")
	result := e.runCLI(nil, "--model", "vast/test", "--repeats", "1", "--tasks", "da_duplicates,da_unit_mismatch", "--timeout", "0.4",
		"--out", reportPath, "--quiet")
	if result.Code != 0 {
		t.Fatalf("exit %d: %s", result.Code, result.Stderr)
	}
	report := gputest.LoadFile(t, reportPath)
	duplicates, units := findRun(report, "da_duplicates", 1), findRun(report, "da_unit_mismatch", 1)
	if py.Get(duplicates, "pass") != false || !strings.Contains(py.Str(py.Get(duplicates, "error")), "timeout") {
		t.Errorf("timeout run %v", duplicates)
	}
	unitError := py.Str(py.Get(units, "error"))
	if py.Get(units, "pass") != false || !strings.Contains(unitError, "pi exited 3") || !strings.Contains(unitError, "simulated pi crash") {
		t.Errorf("crash run %v", units)
	}
}

// startSigtermIgnoringProcess starts this test binary as a SIGTERM-ignoring process in its own session and waits
// until it is ready.
func startSigtermIgnoringProcess(t *testing.T, environ []string) *exec.Cmd {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(self(t))
	command.Env = append(slices.Clone(environ), evalRole+"=sigterm-child")
	command.ExtraFiles = []*os.File{write}
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	_ = write.Close()
	_ = read.SetReadDeadline(time.Now().Add(5 * time.Second))
	buffer := make([]byte, 1)
	if n, _ := read.Read(buffer); n != 1 || buffer[0] != '1' {
		t.Fatalf("SIGTERM-ignoring process did not become ready")
	}
	_ = read.Close()
	return command
}

func TestSigtermIgnoringProcessGroupIsKilled(t *testing.T) {
	e := newE2E(t)
	process := startSigtermIgnoringProcess(t, e.env)
	var reaped sync.WaitGroup
	reaped.Add(1)
	exited := false
	var mutex sync.Mutex
	go func() {
		_ = process.Wait()
		mutex.Lock()
		exited = true
		mutex.Unlock()
		reaped.Done()
	}()
	defer func() {
		_ = syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
		reaped.Wait()
	}()
	terminateProcessGroup(process.Process.Pid, func() bool { mutex.Lock(); defer mutex.Unlock(); return exited }, 100*time.Millisecond)
	if !waitForProcessReaped(process.Process.Pid, 2*time.Second) {
		t.Errorf("SIGTERM-ignoring process %d survived SIGKILL", process.Process.Pid)
	}
}

func TestProcessGroupKillReapsGrandchildrenOnTimeoutAndNormalExit(t *testing.T) {
	e := newE2E(t)
	e.plan(`{"da_duplicates": "timeout_grandchild", "da_unit_mismatch": "timeout_grandchild_sigterm_ign",
		"da_real_outlier": "leftover_grandchild", "da_hidden_corr": "leftover_grandchild_detached",
		"da_hidden_subgroup": "leftover_grandchild_detached_chdir_sigterm_ign"}`)
	timeoutPath := filepath.Join(e.root, "timeout-pgid.json")
	result := e.runCLI(nil, "--model", "vast/test", "--repeats", "1", "--tasks", "da_duplicates,da_unit_mismatch", "--timeout", "0.4",
		"--out", timeoutPath, "--quiet")
	if result.Code != 0 {
		t.Fatalf("exit %d: %s", result.Code, result.Stderr)
	}
	report := gputest.LoadFile(t, timeoutPath)
	for _, id := range []string{"da_duplicates", "da_unit_mismatch"} {
		run := findRun(report, id, 1)
		if py.Get(run, "pass") != false || !strings.Contains(py.Str(py.Get(run, "error")), "timeout after 0.4s") {
			t.Errorf("%s: %v", id, run)
		}
	}
	normalPath := filepath.Join(e.root, "normal-pgid.json")
	result = e.runCLI(nil, "--model", "vast/test", "--repeats", "1", "--tasks", "da_real_outlier,da_hidden_corr,da_hidden_subgroup",
		"--timeout", "30", "--out", normalPath, "--quiet")
	if result.Code != 0 {
		t.Fatalf("exit %d: %s", result.Code, result.Stderr)
	}
	report = gputest.LoadFile(t, normalPath)
	for _, id := range []string{"da_real_outlier", "da_hidden_corr", "da_hidden_subgroup"} {
		if py.Get(findRun(report, id, 1), "pass") != true {
			t.Errorf("%s did not pass", id)
		}
	}
	records := e.grandchildren()
	if len(records) != 5 {
		t.Fatalf("%d grandchildren", len(records))
	}
	for _, record := range records {
		if !waitForProcessReaped(record.PID, 2*time.Second) {
			t.Errorf("grandchild PID %d (%s) survived cleanup", record.PID, record.Mode)
		}
	}
}

// The stray-process scan runs ps and lsof as the run's command sees them: found on the runner's PATH (not the
// host's), with its environment.
func TestStrayToolsRunFromTheRunnersPathAndEnvironment(t *testing.T) {
	root := gputest.Root(t)
	bin := filepath.Join(root, "bin")
	gputest.Executable(t, filepath.Join(bin, "ps"), "#!/bin/sh\necho \"fake ps $1 $STRAY_TOOL_MARK\"\n")
	environ := gokit.Env(t, "PATH="+bin+":"+gokit.SystemPath(), "STRAY_TOOL_MARK=from-environ")
	// A mismatch reports only the length: a host ps -Eww would print other processes' environments.
	if got := runStrayTool(environ, "ps", "-Eww"); got != "fake ps -Eww from-environ\n" {
		t.Errorf("runStrayTool(ps) gave %d bytes, want the fake on the runner's PATH with its environment", len(got))
	}
	if got := runStrayTool(gokit.Env(t, "PATH="+filepath.Join(root, "empty")), "ps", "-Eww"); got != "" {
		t.Errorf("runStrayTool(ps) without ps on the runner's PATH gave %d bytes, want none", len(got))
	}
}

// A ps or lsof that outlives its timeout is killed and yields "", without waiting for a descendant that still holds
// its output open.
func TestStrayToolTimeoutStopsWaitingForADescendantHoldingItsOutput(t *testing.T) {
	root := gputest.Root(t)
	bin, pidFile := filepath.Join(root, "bin"), filepath.Join(root, "descendant.pid")
	gputest.Executable(t, filepath.Join(bin, "ps"), "#!/bin/sh\necho partial\n/bin/sh -c 'echo $$ > \""+pidFile+
		"\"; exec sleep 10'\n")
	t.Cleanup(func() {
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	timeout := strayToolTimeout
	strayToolTimeout = 300 * time.Millisecond
	defer func() { strayToolTimeout = timeout }()
	start := time.Now()
	got := runStrayTool(gokit.Env(t, "PATH="+bin+":"+gokit.SystemPath()), "ps", "-Eww")
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("runStrayTool took %s past a %s timeout: it waited for the descendant", elapsed, strayToolTimeout)
	}
	if got != "" {
		t.Errorf("runStrayTool after a timeout gave %d bytes, want none", len(got))
	}
}

// RunSingle finds a bare pi only on the runner's PATH (Popen with env=): one on the host's PATH alone is not run,
// the run records the launch error.
func TestRunSingleFindsPiOnlyOnTheRunnersPath(t *testing.T) {
	root := gputest.Root(t)
	hostBin, ran := filepath.Join(root, "host-bin"), filepath.Join(root, "host-pi-ran")
	gputest.Executable(t, filepath.Join(hostBin, "pi"), "#!/bin/sh\n: > \""+ran+"\"\n")
	t.Setenv("PATH", hostBin+":"+gokit.SystemPath())
	tasks, err := SelectTasks([]string{"da_duplicates"})
	if err != nil || len(tasks) != 1 {
		t.Fatalf("SelectTasks = %v, %v", tasks, err)
	}
	runner := &Runner{Environ: gokit.Env(t, "PATH="+filepath.Join(root, "empty")), Stderr: io.Discard, Now: time.Now}
	record := runner.RunSingle(tasks[0], 1, "pi", "vast/test", "high", 5, filepath.Join(root, "scratch"))
	if _, err := os.Stat(ran); err == nil {
		t.Errorf("RunSingle ran the pi on the host's PATH")
	}
	want := "failed to launch 'pi': [Errno 2] No such file or directory: 'pi'"
	if message := py.Str(py.Get(record, "error")); !strings.Contains(message, want) {
		t.Errorf("RunSingle error = %q, want %q", message, want)
	}
}

func TestRealPiBackgroundToolProcessIsReapedOnNormalExit(t *testing.T) {
	e := newE2E(t)
	realPi, err := exec.LookPath("pi")
	if err != nil {
		t.Skip("pi binary not found on PATH")
	}
	pidFile := filepath.Join(e.root, "real-pi-bg.pid")
	t.Cleanup(func() {
		if raw := strings.TrimSpace(gputest.Read(t, pidFile)); raw != "" {
			if pid, err := strconv.Atoi(raw); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	plan := []object{{"tool": object{"name": "bash", "args": object{"command": "nohup sleep 59 >/dev/null 2>&1 & echo $! > '" + pidFile + "'; echo started"}}},
		{"text": "Done.\nANSWER: android"}}
	var turn int
	var mutex sync.Mutex
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mutex.Lock()
		index := turn
		turn++
		mutex.Unlock()
		step := plan[min(index, len(plan)-1)]
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		send := func(delta object, finish any, usage object) {
			payload := object{"id": "chunk-1", "object": "chat.completion.chunk", "created": 1, "model": "fake-model",
				"choices": []any{object{"index": 0, "delta": delta, "finish_reason": finish}}}
			if usage != nil {
				payload["usage"] = usage
			}
			data, _ := json.Marshal(payload)
			fmt.Fprintf(w, "data: %s\n\n", data)
			if flusher != nil {
				flusher.Flush()
			}
		}
		send(object{"role": "assistant"}, nil, nil)
		finish := "stop"
		if text, ok := step["text"]; ok {
			send(object{"content": text}, nil, nil)
		}
		if tool, ok := step["tool"].(object); ok {
			arguments, _ := json.Marshal(tool["args"])
			send(object{"tool_calls": []any{object{"index": 0, "id": fmt.Sprintf("call_%d", index), "type": "function",
				"function": object{"name": tool["name"], "arguments": string(arguments)}}}}, nil, nil)
			finish = "tool_calls"
		}
		send(object{}, finish, object{"prompt_tokens": 100 + index, "completion_tokens": 20, "total_tokens": 120 + index})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	agent := filepath.Join(e.root, "real-pi-agent")
	gputest.Write(t, filepath.Join(agent, "models.json"), fmt.Sprintf(`{"providers": {"fakeprov": {"api": "openai-completions",
		"apiKey": "dummy", "baseUrl": "http://127.0.0.1:%d/v1", "models": [{"id": "fake-model", "reasoning": false,
		"contextWindow": 131072, "maxTokens": 4096, "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0}}]}}}`, port))
	gputest.Write(t, filepath.Join(agent, "settings.json"), `{"retry": {"enabled": false}}`)
	reportPath := filepath.Join(e.root, "real-pi-report.json")
	environ := gokit.With(e.env, "PATH="+filepath.Dir(realPi)+":"+os.Getenv("PATH"), "PI_CODING_AGENT_DIR="+agent, "PI_SKIP_VERSION_CHECK=1")
	result := e.runCLI(environ, "--pi-bin", realPi, "--model", "fakeprov/fake-model", "--thinking", "off", "--repeats", "1",
		"--tasks", "da_hidden_subgroup", "--timeout", "30", "--out", reportPath, "--quiet")
	if result.Code != 0 {
		t.Fatalf("exit %d: %s", result.Code, result.Stderr)
	}
	if gputest.Exists(filepath.Join(e.home, ".pi")) {
		t.Errorf("~/.pi was made")
	}
	report := gputest.LoadFile(t, reportPath)
	runs := py.Get(report, "runs").([]any)
	if len(runs) != 1 {
		t.Fatalf("%d runs", len(runs))
	}
	run := runs[0]
	if py.Get(run, "pass") != true || py.Str(py.Get(run, "exit_code")) != "0" || py.Str(py.Get(run, "tool_call_count")) != "1" {
		t.Fatalf("real-Pi run failed: %v", run)
	}
	raw := strings.TrimSpace(gputest.Read(t, pidFile))
	pid, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("background tool command did not write its PID file")
	}
	alive := true
	for range 20 {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			alive = false
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if alive {
		t.Errorf("real-Pi background bash child PID %d survived normal exit", pid)
	}
}

func TestCLIListTasksAndValidation(t *testing.T) {
	e := newE2E(t)
	listed := e.runCLI(nil, "--list-tasks")
	if listed.Code != 0 {
		t.Fatalf("exit %d: %s", listed.Code, listed.Stderr)
	}
	for _, task := range Tasks {
		if !strings.Contains(listed.Stdout, task.ID) {
			t.Errorf("%s not listed", task.ID)
		}
	}
	if e.runCLI(nil, "--model", "vast/x", "--tasks", "does_not_exist").Code == 0 {
		t.Errorf("an unknown task passed")
	}
	if e.runCLI(nil, "--repeats", "1").Code == 0 {
		t.Errorf("a missing model passed")
	}
}

// TestStatesAssumptionMatchesThePythonPattern is new (no Python counterpart): the lookaround alternative of the
// Python's _ASSUMPTION_RE is evaluated by hand here (RE2 has none), so its edges are pinned against the Python
// pattern's own answers (recorded with Python 3.15: bool(tasks._ASSUMPTION_RE.search(sample))).
func TestStatesAssumptionMatchesThePythonPattern(t *testing.T) {
	for sample, want := range map[string]bool{
		"Revenue per active: yes": false, "Revenue for active: yes": false, "Revenue per  active: yes": true,
		"superactive: yes": false, "active: 5 EUR": false, "active: none": true, "active = paying accounts": true,
		"active is defined": true, "Active are those\nwith no churn": true, "The per active customer is unclear": false,
		"active:   $12": true, "active: EUR 3": true, "active:x": true, "inactive users: none": false,
		"If active is 30d use": false, "active.": false, "an active,  is paying": true,
		"active" + strings.Repeat(" ", 36) + "is here": false, "active" + strings.Repeat(" ", 35) + "is here": true,
		"Xper active: yes": true, "per\tactive: yes": false, "Per Active: Yes": false, "ACTIVE IS YES": true,
		"active are 5": false, "active are five": true,
	} {
		if got := StatesAssumption(sample); got != want {
			t.Errorf("StatesAssumption(%q) = %v, Python's pattern says %v", sample, got, want)
		}
	}
}
