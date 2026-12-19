package eval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

// Schema is the report's schema version.
const Schema = 1

// The runner's defaults.
const (
	DefaultThinking = "high"
	DefaultRepeats  = 3
	DefaultTimeout  = 300.0
	agenticTools    = "read,bash,edit,write"
	// RunMarker is the environment variable that marks every process of one run (stray processes are found by it).
	RunMarker = "GPU_EVAL_RUN"
)

// ThinkingLevels are Pi's --thinking choices.
var ThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// ToolCall is one tool call of a run.
type ToolCall struct {
	ID         string
	Name       string
	IsError    *bool
	DurationMS *float64
}

func (t *ToolCall) object() py.Object {
	var isError, duration any
	if t.IsError != nil {
		isError = *t.IsError
	}
	if t.DurationMS != nil {
		duration = *t.DurationMS
	}
	return py.NewObject("id", t.ID, "name", t.Name, "is_error", isError, "duration_ms", duration)
}

// Parsed is the telemetry of a run parsed from Pi's --mode json stream.
type Parsed struct {
	FinalText      string
	AllText        string
	ToolCalls      []*ToolCall
	ThinkingBlocks int
	ThinkingChars  int
	Turns          int
	Tokens         py.Object // nil when no usage was reported
	Errors         []string
	RetriedErrors  []string
	FatalError     bool
	StopReason     any // a str, or nil
	EventCount     int
	ParseErrors    int
}

func unique(items []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

// ParsePiJSONStream parses Pi's --mode json JSONL output (docs/json.md, docs/message-types.md): lines split on LF
// (a trailing CR stripped), message_end preferred over message_update deltas, the final text and every assistant
// turn's text, tool calls enriched by tool_execution_start/end, usage summed, transient errors a retry recovered kept
// apart, and a run fatal only when an error stays unrecovered, a retry fails, the agent settles aborted or the final
// stop reason is error, aborted or length.
func ParsePiJSONStream(raw string) *Parsed {
	parsed := &Parsed{}
	toolMap := map[string]*ToolCall{}
	var toolOrder []string
	ensureTool := func(id, name string) *ToolCall {
		record, ok := toolMap[id]
		if !ok {
			record = &ToolCall{ID: id, Name: name}
			toolMap[id] = record
			toolOrder = append(toolOrder, id)
		} else if name != "" && record.Name == "" {
			record.Name = name
		}
		return record
	}
	// Fallback accumulators used only if message_end never arrives (a crash mid-stream).
	textBlocks := map[int64]string{}
	var textOrder []int64
	thinkingBlocks := map[int64]string{}
	var thinkingOrder []int64
	setBlock := func(blocks map[int64]string, order *[]int64, index int64, value string) {
		if _, ok := blocks[index]; !ok {
			*order = append(*order, index)
		}
		blocks[index] = value
	}
	var streamUsage any
	streamUsageSet := false
	sawAssistantEnd := false
	assistantEnds := 0
	var assistantTexts, pending, retried, hardFatal []string
	resolvePending := func() {
		retried = append(retried, pending...)
		pending = nil
	}
	totals := map[string]int64{}
	sawUsage, sawReasoning := false, false
	addUsage := func(usage any) {
		object, ok := usage.(py.Object)
		if !ok {
			return
		}
		any := false
		for _, key := range []string{"input", "output", "cacheRead", "cacheWrite", "totalTokens", "reasoning"} {
			if py.IsNumber(py.Get(object, key)) {
				any = true
			}
		}
		if !any {
			return
		}
		sawUsage = true
		value := func(key string) int64 { return py.Int(py.Or(py.Get(object, key), 0)) }
		totals["input"] += value("input")
		totals["output"] += value("output")
		totals["cache_read"] += value("cacheRead")
		totals["cache_write"] += value("cacheWrite")
		totals["total"] += value("totalTokens")
		if py.IsNumber(py.Get(object, "reasoning")) {
			sawReasoning = true
			totals["reasoning"] += py.Int(py.Get(object, "reasoning"))
		}
	}
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if py.Strip(line) == "" {
			continue
		}
		value, err := jsonvalue.Loads(line)
		if err != nil {
			parsed.ParseErrors++
			message := err.Error()
			var decodeError *jsonvalue.DecodeError
			if errors.As(err, &decodeError) {
				message = decodeError.Msg
			}
			parsed.Errors = append(parsed.Errors, "malformed JSON event: "+message)
			continue
		}
		event, ok := value.(py.Object)
		if !ok {
			continue
		}
		parsed.EventCount++
		switch py.Get(event, "type") {
		case "message_update":
			if usage := py.Get(event, "usage"); py.IsDict(usage) {
				streamUsage, streamUsageSet = usage, true
			}
			ame, ok := py.Get(event, "assistantMessageEvent").(py.Object)
			if !ok {
				continue
			}
			kind := py.Get(ame, "type")
			var index int64
			if py.IsIntOrBool(py.Get(ame, "contentIndex")) {
				index = py.Int(py.GetOr(ame, "contentIndex", 0))
			}
			delta, deltaIsText := py.Get(ame, "delta").(string)
			content, contentIsText := py.Get(ame, "content").(string)
			switch {
			case kind == "text_delta" && deltaIsText:
				setBlock(textBlocks, &textOrder, index, textBlocks[index]+delta)
			case kind == "text_end" && contentIsText:
				setBlock(textBlocks, &textOrder, index, content)
			case kind == "thinking_delta" && deltaIsText:
				setBlock(thinkingBlocks, &thinkingOrder, index, thinkingBlocks[index]+delta)
			case kind == "thinking_end" && contentIsText:
				setBlock(thinkingBlocks, &thinkingOrder, index, content)
			case kind == "toolcall_start":
				ensureTool(py.Str(py.Or(py.Get(ame, "id"), fmt.Sprintf("idx_%d", index))), py.Str(py.Or(py.Get(ame, "toolName"), "")))
			case kind == "toolcall_end" && py.IsDict(py.Get(ame, "toolCall")):
				call := py.Get(ame, "toolCall")
				ensureTool(py.Str(py.Or(py.Get(call, "id"), fmt.Sprintf("idx_%d", index))), py.Str(py.Or(py.Get(call, "name"), "")))
			case kind == "error":
				reason := py.Or(py.Get(ame, "reason"), "error")
				errorValue := py.Get(ame, "error")
				var message any
				if py.IsDict(errorValue) {
					message = py.Get(errorValue, "errorMessage")
				} else {
					message = py.Str(py.Or(errorValue, reason))
				}
				pending = append(pending, fmt.Sprintf("stream error (%s): %s", py.Str(reason), py.Str(message)))
			}
		case "message_end":
			msg, ok := py.Get(event, "message").(py.Object)
			if !ok || !py.Eq(py.Get(msg, "role"), "assistant") {
				continue
			}
			sawAssistantEnd = true
			assistantEnds++
			textBlocks, textOrder = map[int64]string{}, nil
			thinkingBlocks, thinkingOrder = map[int64]string{}, nil
			streamUsage, streamUsageSet = nil, false
			addUsage(py.Get(msg, "usage"))
			var parts []string
			switch content := py.Get(msg, "content").(type) {
			case []any:
				for index, block := range content {
					if !py.IsDict(block) {
						continue
					}
					switch py.Get(block, "type") {
					case "text":
						if text, ok := py.Get(block, "text").(string); ok {
							parts = append(parts, text)
						}
					case "thinking":
						parsed.ThinkingBlocks++
						if text, ok := py.Get(block, "thinking").(string); ok {
							parsed.ThinkingChars += py.RuneLen(text)
						}
					case "toolCall":
						ensureTool(py.Str(py.Or(py.Get(block, "id"), fmt.Sprintf("call_%d_%d", assistantEnds, index))),
							py.Str(py.Or(py.Get(block, "name"), "")))
					}
				}
			case string:
				parts = append(parts, content)
			}
			stopReason := py.Get(msg, "stopReason")
			var kept []string
			for _, part := range parts {
				if part != "" {
					kept = append(kept, part)
				}
			}
			joined := strings.Join(kept, "\n")
			if joined != "" {
				parsed.FinalText = joined
				if !py.Eq(stopReason, "error") {
					assistantTexts = append(assistantTexts, joined)
				}
			}
			if reason, ok := stopReason.(string); ok {
				parsed.StopReason = reason
				switch reason {
				case "error", "aborted":
					text := py.Or(py.Get(msg, "errorMessage"), "assistant stopped with stopReason="+reason)
					pending = append(pending, py.Str(text))
				case "length":
					pending = append(pending, "response truncated (stopReason=length)")
				default:
					resolvePending()
				}
			}
		case "tool_execution_start":
			ensureTool(py.Str(py.Or(py.Get(event, "toolCallId"), fmt.Sprintf("exec_%d", len(toolOrder)))),
				py.Str(py.Or(py.Get(event, "toolName"), "")))
		case "tool_execution_end":
			record := ensureTool(py.Str(py.Or(py.Get(event, "toolCallId"), fmt.Sprintf("exec_%d", len(toolOrder)))),
				py.Str(py.Or(py.Get(event, "toolName"), "")))
			if value, ok := py.Get(event, "isError").(bool); ok {
				record.IsError = &value
			}
			if duration := py.Get(event, "durationMs"); py.IsNumber(duration) {
				value := py.Round(py.Float(duration), 2)
				record.DurationMS = &value
			}
		case "turn_end":
			parsed.Turns++
		case "auto_retry_end":
			switch py.Get(event, "success") {
			case true:
				resolvePending()
			case false:
				final := py.Or(py.Get(event, "finalError"), "auto-retry exhausted")
				hardFatal = append(hardFatal, "retry failed: "+py.Str(final))
			}
		case "agent_settled":
			if py.Get(event, "aborted") == true {
				hardFatal = append(hardFatal, "agent settled as aborted")
			}
		}
	}
	if !sawAssistantEnd {
		if len(textOrder) > 0 {
			sorted := slices.Clone(textOrder)
			slices.Sort(sorted)
			var texts []string
			for _, index := range sorted {
				if textBlocks[index] != "" {
					texts = append(texts, textBlocks[index])
				}
			}
			fallback := strings.Join(texts, "\n")
			parsed.FinalText = fallback
			if fallback != "" {
				assistantTexts = append(assistantTexts, fallback)
			}
		}
		if len(thinkingOrder) > 0 {
			parsed.ThinkingBlocks = len(thinkingOrder)
			parsed.ThinkingChars = 0
			for _, index := range thinkingOrder {
				parsed.ThinkingChars += py.RuneLen(thinkingBlocks[index])
			}
		}
		if streamUsageSet {
			addUsage(streamUsage)
		}
	}
	parsed.AllText = strings.Join(assistantTexts, "\n\n")
	parsed.RetriedErrors = unique(retried)
	if parsed.RetriedErrors == nil {
		parsed.RetriedErrors = []string{}
	}
	stop := py.Str(parsed.StopReason)
	if len(pending) > 0 || len(hardFatal) > 0 || parsed.StopReason != nil && (stop == "error" || stop == "aborted" || stop == "length") {
		parsed.Errors = append(append(parsed.Errors, pending...), hardFatal...)
		parsed.FatalError = true
	}
	parsed.Errors = unique(parsed.Errors)
	if parsed.Turns == 0 && assistantEnds > 0 {
		parsed.Turns = assistantEnds
	}
	for _, id := range toolOrder {
		parsed.ToolCalls = append(parsed.ToolCalls, toolMap[id])
	}
	if sawUsage {
		total := totals["total"]
		if total == 0 {
			total = totals["input"] + totals["output"] + totals["cache_read"] + totals["cache_write"]
		}
		parsed.Tokens = py.NewObject("input", totals["input"], "output", totals["output"], "cache_read",
			totals["cache_read"], "cache_write", totals["cache_write"], "total", total)
		if sawReasoning {
			parsed.Tokens.Set("reasoning", totals["reasoning"])
		}
	}
	return parsed
}

// BuildPiCommand is the isolated pi invocation of one task run.
func BuildPiCommand(piBin, model, thinking string, task Task) []string {
	command := []string{piBin, "-p", "--no-session", "--mode", "json", "--model", model, "--thinking", thinking,
		"--no-extensions", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files", "--offline"}
	if task.NoTools {
		command = append(command, "--no-tools")
	} else {
		command = append(command, "--tools", agenticTools)
	}
	for _, file := range task.AttachFiles {
		command = append(command, "@"+file)
	}
	return append(command, task.Prompt)
}

// signalGroup sends sig to a process group; ok is false when the group is gone or not ours.
func signalGroup(pgid int, sig syscall.Signal) error { return syscall.Kill(-pgid, sig) }

// terminateProcessGroup ends a process group started as a new session: SIGTERM, a grace period, then SIGKILL.
func terminateProcessGroup(pgid int, exited func() bool, grace time.Duration) {
	if err := signalGroup(pgid, syscall.SIGTERM); err != nil {
		return
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		err := signalGroup(pgid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if errors.Is(err, syscall.EPERM) && exited() { // macOS: EPERM when only a zombie remains in the group
			if err := signalGroup(pgid, 0); err != nil {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = signalGroup(pgid, syscall.SIGKILL)
}

// strayToolTimeout bounds each ps and lsof run (the Python's timeout=5.0; a variable for tests).
var strayToolTimeout = 5 * time.Second

// runStrayTool is subprocess.run([name, *args], timeout=5.0, check=False).stdout with the environment the run's
// command sees: the tool found on environ's PATH, its output, or "" when it cannot start or times out. A timeout kills
// it through its context, and WaitDelay stops waiting for a descendant that still holds its output open.
func runStrayTool(environ []string, name string, args ...string) string {
	path, err := lookPath(name, envValue(environ, "PATH"))
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), strayToolTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, path, args...)
	command.Args[0] = name
	command.Env = environ
	command.WaitDelay = time.Second
	output, err := command.Output()
	if ctx.Err() != nil {
		return ""
	}
	var exitError *exec.ExitError
	if err != nil && !errors.As(err, &exitError) {
		return ""
	}
	return py.DecodeReplace(output)
}

// findRunStrayPIDs finds this user's processes a run left behind: its environment marker or a working directory in
// its scratch directory (/proc on Linux; ps -Eww and lsof -d cwd, found on environ's PATH, elsewhere).
func findRunStrayPIDs(environ []string, marker, workdir string) map[int]bool {
	self, uid := os.Getpid(), os.Getuid()
	token := RunMarker + "=" + marker
	resolved := ""
	if real, err := filepath.EvalSymlinks(workdir); err == nil {
		resolved = real
	}
	pids := map[int]bool{}
	within := func(path string) bool {
		return resolved != "" && (path == resolved || strings.HasPrefix(path, resolved+string(os.PathSeparator)))
	}
	if info, err := os.Stat("/proc"); err == nil && info.IsDir() {
		entries, _ := os.ReadDir("/proc")
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid <= 1 || pid == self {
				continue
			}
			info, err := os.Stat(filepath.Join("/proc", entry.Name()))
			if err != nil {
				continue
			}
			if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != uid {
				continue
			}
			matched := false
			if environ, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ")); err == nil {
				matched = slices.Contains(strings.Split(string(environ), "\x00"), token)
			}
			if !matched {
				if cwd, err := os.Readlink(filepath.Join("/proc", entry.Name(), "cwd")); err == nil && within(cwd) {
					matched = true
				}
			}
			if matched {
				pids[pid] = true
			}
		}
		return pids
	}
	// macOS / BSD: ps -Eww (non-SIP processes, even after a chdir) and lsof -d cwd (SIP binaries hide their env).
	run := func(name string, args ...string) string { return runStrayTool(environ, name, args...) }
	for _, line := range py.SplitLines(run("ps", "-Eww", "-u", strconv.Itoa(uid), "-o", "pid=,command=")) {
		if !strings.Contains(line, token) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 {
			if pid, err := strconv.Atoi(fields[0]); err == nil && pid > 1 && pid != self {
				pids[pid] = true
			}
		}
	}
	if resolved != "" {
		current := 0
		for _, line := range py.SplitLines(run("lsof", "-n", "-P", "-a", "-u", strconv.Itoa(uid), "-d", "cwd", "-F", "pn")) {
			switch {
			case strings.HasPrefix(line, "p"):
				if pid, err := strconv.Atoi(line[1:]); err == nil {
					current = pid
				}
			case strings.HasPrefix(line, "n") && current != 0:
				if within(line[1:]) && current > 1 && current != self {
					pids[current] = true
				}
			}
		}
	}
	return pids
}

// terminateRunProcesses ends the detached processes a run left behind: SIGTERM, a grace period, then SIGKILL.
func terminateRunProcesses(environ []string, marker, workdir string, grace time.Duration) {
	self, ownGroup := os.Getpid(), syscall.Getpgrp()
	collect := func() map[int]int {
		targets := map[int]int{}
		for pid := range findRunStrayPIDs(environ, marker, workdir) {
			if pid <= 1 || pid == self {
				continue
			}
			pgid, err := syscall.Getpgid(pid)
			if err != nil || pgid == ownGroup {
				continue
			}
			targets[pid] = pgid
		}
		return targets
	}
	send := func(targets map[int]int, sig syscall.Signal) {
		groups := map[int]bool{}
		for pid, pgid := range targets {
			_ = syscall.Kill(pid, sig)
			if pgid > 1 && pgid != ownGroup {
				groups[pgid] = true
			}
		}
		for pgid := range groups {
			_ = syscall.Kill(-pgid, sig)
		}
	}
	targets := collect()
	if len(targets) == 0 {
		return
	}
	send(targets, syscall.SIGTERM)
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		alive := false
		for pid := range targets {
			err := syscall.Kill(pid, 0)
			switch {
			case err == nil:
				alive = true
			case errors.Is(err, syscall.ESRCH):
				delete(targets, pid)
			}
		}
		if !alive {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	for pid, pgid := range collect() {
		targets[pid] = pgid
	}
	if len(targets) > 0 {
		send(targets, syscall.SIGKILL)
	}
}

func exitStatus(err *exec.ExitError) int {
	if status, ok := err.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal())
	}
	return err.ExitCode()
}

func newMarker() string {
	var data [16]byte
	_, _ = rand.Read(data[:])
	data[6] = data[6]&0x0f | 0x40 // a version 4 UUID, as uuid.uuid4().hex
	data[8] = data[8]&0x3f | 0x80
	return hex.EncodeToString(data[:])
}

// Runner holds the seams of one eval run.
type Runner struct {
	Environ []string
	Stderr  io.Writer
	Now     func() time.Time
}

// RunSingle runs one (task, repeat) in a fresh scratch directory and returns its scored record.
func (r *Runner) RunSingle(task Task, repeat int, piBin, model, thinking string, timeout float64, scratch string) py.Object {
	workdir := filepath.Join(scratch, fmt.Sprintf("%s-r%d", task.ID, repeat))
	if err := os.MkdirAll(workdir, 0o777); err != nil {
		common.OSError(err)
	}
	if err := task.Setup(workdir); err != nil {
		common.OSError(err)
	}
	command := BuildPiCommand(piBin, model, thinking, task)
	marker := newMarker()
	start := time.Now()
	var exitCode any
	timedOut := false
	var stdout, stderr strings.Builder
	launchError := ""
	cmd := exec.Command(command[0], command[1:]...)
	if !strings.Contains(command[0], "/") { // Popen(env=...) finds a bare name on that environment's PATH only
		cmd.Path, cmd.Err = lookPath(command[0], envValue(r.Environ, "PATH"))
	}
	cmd.Dir = workdir
	cmd.Env = append(append([]string{}, r.Environ...), RunMarker+"="+marker)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	outPipe, _ := cmd.StdoutPipe()
	errPipe, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		launchError = fmt.Sprintf("failed to launch %s: %s", py.Repr(piBin), launchErrorText(err, command[0]))
	} else {
		var mutex sync.Mutex
		var readers sync.WaitGroup
		drain := func(pipe io.Reader, into *strings.Builder) {
			defer readers.Done()
			buffer := make([]byte, 32*1024)
			for {
				n, err := pipe.Read(buffer)
				mutex.Lock()
				into.Write(buffer[:n])
				mutex.Unlock()
				if err != nil {
					return
				}
			}
		}
		readers.Add(2)
		go drain(outPipe, &stdout)
		go drain(errPipe, &stderr)
		exited := make(chan error, 1)
		done := make(chan struct{})
		var reaped atomic.Bool
		go func() {
			readers.Wait()
			err := cmd.Wait()
			reaped.Store(true)
			exited <- err
			close(done)
		}()
		var waitErr error
		finished := false
		pgid := cmd.Process.Pid
		hasExited := reaped.Load
		select {
		case <-done:
			waitErr, finished = <-exited, true
		case <-time.After(time.Duration(timeout * float64(time.Second))):
			timedOut = true
			terminateProcessGroup(pgid, hasExited, 500*time.Millisecond)
			terminateRunProcesses(r.Environ, marker, workdir, 500*time.Millisecond)
			select {
			case <-done:
				waitErr, finished = <-exited, true
			case <-time.After(2 * time.Second):
			}
		}
		terminateProcessGroup(pgid, hasExited, 500*time.Millisecond)
		if !finished {
			select {
			case <-done:
				waitErr, finished = <-exited, true
			case <-time.After(time.Second):
			}
		}
		if finished && !timedOut {
			exitCode = 0
			var exitError *exec.ExitError
			if errors.As(waitErr, &exitError) {
				exitCode = exitStatus(exitError)
			}
		}
		mutex.Lock()
		defer mutex.Unlock()
	}
	terminateRunProcesses(r.Environ, marker, workdir, 500*time.Millisecond)
	wall := py.Round(time.Since(start).Seconds(), 3)
	rawStdout := py.UniversalNewlines(py.DecodeReplace([]byte(stdout.String())))
	rawStderr := py.UniversalNewlines(py.DecodeReplace([]byte(stderr.String())))
	parsed := ParsePiJSONStream(rawStdout)
	errs := slices.Clone(parsed.Errors)
	fatal := parsed.FatalError
	if launchError != "" {
		errs = append(errs, launchError)
		fatal = true
	}
	if timedOut {
		errs = append(errs, "timeout after "+py.G(timeout)+"s")
		fatal = true
	} else if code, ok := exitCode.(int); ok && code != 0 {
		tail := py.Slice(strings.Join(py.Split(py.Strip(rawStderr)), " "), -240, py.NoEnd)
		message := fmt.Sprintf("pi exited %d", code)
		if tail != "" {
			message += ": " + tail
		}
		errs = append(errs, message)
		fatal = true
	}
	var summary any
	if len(errs) > 0 {
		summary = strings.Join(unique(errs), "; ")
	}
	var passed bool
	var reason string
	if fatal {
		reason = "execution error"
		if summary != nil {
			reason = summary.(string)
		}
	} else {
		result := task.Check(parsed.AllText, workdir)
		passed, reason = result.Passed, result.Detail
	}
	calls := []any{}
	for _, call := range parsed.ToolCalls {
		calls = append(calls, call.object())
	}
	var tokens any
	if parsed.Tokens != nil {
		tokens = parsed.Tokens
	}
	retried := []any{}
	for _, item := range parsed.RetriedErrors {
		retried = append(retried, item)
	}
	return py.NewObject("task", task.ID, "category", task.Category, "repeat", repeat, "pass", passed, "reason", reason,
		"wall_s", wall, "exit_code", exitCode, "turns", parsed.Turns, "tool_calls", calls,
		"tool_call_count", len(parsed.ToolCalls), "thinking_blocks", parsed.ThinkingBlocks,
		"thinking_chars", parsed.ThinkingChars, "tokens", tokens, "stop_reason", parsed.StopReason,
		"final_text", parsed.FinalText, "all_text", parsed.AllText, "error", summary, "retried_errors", retried)
}

func launchErrorText(err error, name string) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("[Errno %d] %s: %s", int(errno), common.Strerror(errno), py.Repr(name))
	}
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Sprintf("[Errno 2] No such file or directory: %s", py.Repr(name))
	}
	return err.Error()
}

func envValue(environ []string, name string) string {
	value := ""
	for _, entry := range environ {
		if key, rest, ok := strings.Cut(entry, "="); ok && key == name {
			value = rest
		}
	}
	return value
}

// lookPath is shutil.which on the given PATH (os.defpath when it is unset).
func lookPath(name, path string) (string, error) {
	if path == "" {
		path = "/bin:/usr/bin"
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && syscall.Access(candidate, 1) == nil {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

// median is statistics.median.
func median(values []float64) float64 {
	sorted := slices.Clone(values)
	sort.Float64s(sorted)
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// medianInts is statistics.median of ints: an int for an odd count, the mean of the middle two for an even one.
func medianInts(values []int64) float64 {
	floats := make([]float64, len(values))
	for index, value := range values {
		floats[index] = float64(value)
	}
	return median(floats)
}

// SummarizeRuns computes aggregate scores and median timings per task, per category, and overall.
func SummarizeRuns(tasks []Task, runs []py.Object) py.Object {
	byTask := py.NewObject()
	byCategoryRuns := py.NewObject()
	rate := func(passed, total int) float64 {
		if total == 0 {
			return 0.0
		}
		return py.Round(float64(passed)/float64(total), 4)
	}
	medians := func(selected []py.Object) (any, any) {
		if len(selected) == 0 {
			return nil, nil
		}
		var walls []float64
		var tools []int64
		for _, run := range selected {
			walls = append(walls, py.Float(py.Item(run, "wall_s")))
			tools = append(tools, py.Int(py.Item(run, "tool_call_count")))
		}
		return py.Round(median(walls), 3), py.Round(medianInts(tools), 2)
	}
	for _, task := range tasks {
		var taskRuns []py.Object
		for _, run := range runs {
			if py.Eq(py.Item(run, "task"), task.ID) {
				taskRuns = append(taskRuns, run)
			}
		}
		passed, errorsCount := 0, 0
		for _, run := range taskRuns {
			if py.Truthy(py.Item(run, "pass")) {
				passed++
			}
			if py.Truthy(py.Item(run, "error")) {
				errorsCount++
			}
		}
		wall, tools := medians(taskRuns)
		byTask.Set(task.ID, py.NewObject("category", task.Category, "passed", passed, "total", len(taskRuns),
			"pass_rate", rate(passed, len(taskRuns)), "median_wall_s", wall, "median_tool_calls", tools,
			"errors", errorsCount, "expected", task.ExpectedDoc))
		existing, _ := byCategoryRuns.Get(task.Category)
		list, _ := existing.([]py.Object)
		byCategoryRuns.Set(task.Category, append(list, taskRuns...))
	}
	byCategory := py.NewObject()
	for _, category := range byCategoryRuns.Keys() {
		value, _ := byCategoryRuns.Get(category)
		list, _ := value.([]py.Object)
		passed := 0
		for _, run := range list {
			if py.Truthy(py.Item(run, "pass")) {
				passed++
			}
		}
		byCategory.Set(category, py.NewObject("passed", passed, "total", len(list), "pass_rate", rate(passed, len(list))))
	}
	passed, errorRuns, allPassed := 0, 0, 0
	for _, run := range runs {
		if py.Truthy(py.Item(run, "pass")) {
			passed++
		}
		if py.Truthy(py.Item(run, "error")) {
			errorRuns++
		}
	}
	for _, id := range byTask.Keys() {
		info, _ := byTask.Get(id)
		total := py.Int(py.Item(info, "total"))
		if total > 0 && py.Int(py.Item(info, "passed")) == total {
			allPassed++
		}
	}
	wall, tools := medians(runs)
	return py.NewObject("total_runs", len(runs), "passed_runs", passed, "pass_rate", rate(passed, len(runs)),
		"tasks_all_passed", allPassed, "tasks_total", len(tasks), "median_wall_s", wall, "median_tool_calls", tools,
		"error_runs", errorRuns, "by_category", byCategory, "by_task", byTask)
}

// FormatSummaryTable is the compact aligned summary table for the terminal.
func FormatSummaryTable(report py.Object, outPath string) string {
	summary := py.Item(report, "summary")
	lines := []string{
		fmt.Sprintf("Model: %s  Thinking: %s  Repeats: %s", py.Str(py.Item(report, "model")),
			py.Str(py.Item(report, "thinking")), py.Str(py.Item(report, "repeats"))),
		"",
		strings.Join([]string{py.Format("Task", "<20"), py.Format("Category", "<14"), py.Format("Score", ">7"),
			py.Format("Rate", ">6"), py.Format("Med s", ">8"), py.Format("Tools", ">6"), py.Format("Err", ">4")}, " "),
		strings.Repeat("-", 71),
	}
	row := func(name, category, score string, passRate any, wall, tools any, errs any) string {
		rateText := py.Format(py.Float(passRate)*100, "5.0f") + "%"
		wallText := "       -"
		if wall != nil {
			wallText = py.Format(wall, "7.1f") + "s"
		}
		toolsText := "     -"
		if tools != nil {
			toolsText = py.Format(tools, "6.1f")
		}
		return strings.Join([]string{py.Format(name, "<20"), py.Format(category, "<14"), py.Format(score, ">7"),
			py.Format(rateText, ">6"), py.Format(wallText, ">8"), py.Format(toolsText, ">6"), py.Format(errs, ">4")}, " ")
	}
	byTask := py.Item(summary, "by_task").(py.Object)
	for _, id := range byTask.Keys() {
		info, _ := byTask.Get(id)
		score := py.Str(py.Item(info, "passed")) + "/" + py.Str(py.Item(info, "total"))
		lines = append(lines, row(id, py.Str(py.Item(info, "category")), score, py.Item(info, "pass_rate"),
			py.Item(info, "median_wall_s"), py.Item(info, "median_tool_calls"), py.Item(info, "errors")))
	}
	lines = append(lines, strings.Repeat("-", 71))
	score := py.Str(py.Item(summary, "passed_runs")) + "/" + py.Str(py.Item(summary, "total_runs"))
	lines = append(lines, row("TOTAL", "", score, py.Item(summary, "pass_rate"), py.Item(summary, "median_wall_s"),
		py.Item(summary, "median_tool_calls"), py.Item(summary, "error_runs")), "")
	var parts []string
	byCategory := py.Item(summary, "by_category").(py.Object)
	for _, category := range byCategory.Keys() {
		info, _ := byCategory.Get(category)
		parts = append(parts, fmt.Sprintf("%s %s/%s", category, py.Str(py.Item(info, "passed")), py.Str(py.Item(info, "total"))))
	}
	lines = append(lines, "Categories: "+strings.Join(parts, " | "), "Report: "+outPath)
	return strings.Join(lines, "\n")
}

var slugUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// DefaultReportPath is <tmp>/gpu-eval-<model slug>-<UTC stamp>.json.
func DefaultReportPath(environ map[string]string, model string, now time.Time) string {
	slug := strings.Trim(slugUnsafe.ReplaceAllString(model, "-"), "-")
	if slug == "" {
		slug = "model"
	}
	return filepath.Join(common.TempDir(environ), "gpu-eval-"+slug+"-"+now.UTC().Format("20060102T150405Z")+".json")
}

// RunEval executes the suite and writes the JSON report; it returns the report and its path.
func (r *Runner) RunEval(model, thinking string, repeats int, tasks []Task, timeout float64, piBin, outPath string,
	quiet bool) (py.Object, string) {
	if repeats < 1 {
		common.ValueError("repeats must be >= 1, got %d", repeats)
	}
	if timeout <= 0 {
		common.ValueError("timeout must be > 0, got %s", py.FloatStr(timeout))
	}
	environ := kit.Deps{Environ: r.Environ}.Env()
	started := isoSeconds(r.Now())
	var runs []py.Object
	scratch, err := os.MkdirTemp(common.TempDir(environ), "gpu-eval-work-")
	if err != nil {
		common.OSError(err)
	}
	func() {
		defer os.RemoveAll(scratch)
		for _, task := range tasks {
			for repeat := 1; repeat <= repeats; repeat++ {
				if !quiet {
					fmt.Fprintf(r.Stderr, "[gpu-eval] %s (run %d/%d)...\n", task.ID, repeat, repeats)
				}
				record := r.RunSingle(task, repeat, piBin, model, thinking, timeout, scratch)
				runs = append(runs, record)
				if !quiet {
					status := "FAIL"
					if py.Truthy(py.Item(record, "pass")) {
						status = "PASS"
					}
					fmt.Fprintf(r.Stderr, "[gpu-eval] %s #%d: %s (%ss, tools=%s): %s\n", task.ID, repeat, status,
						py.Format(py.Item(record, "wall_s"), ".1f"), py.Str(py.Item(record, "tool_call_count")),
						py.Str(py.Item(record, "reason")))
				}
			}
		}
	}()
	finished := isoSeconds(r.Now())
	runList := []any{}
	for _, run := range runs {
		runList = append(runList, run)
	}
	report := py.NewObject("schema", Schema, "started_at", started, "finished_at", finished, "model", model,
		"thinking", thinking, "repeats", repeats, "timeout_s", timeout, "summary", SummarizeRuns(tasks, runs),
		"runs", runList)
	target := outPath
	if target == "" {
		target = DefaultReportPath(environ, model, r.Now())
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		common.OSError(err)
	}
	data := common.DumpsWith(report, jsonout.Options{Indent: 2, UTF8: true}) + "\n"
	if err := os.WriteFile(target, []byte(data), 0o666); err != nil {
		common.OSError(err)
	}
	return report, target
}

func isoSeconds(now time.Time) string { return now.UTC().Format("2006-01-02T15:04:05+00:00") }

const description = "Run the GPU kits' agentic quality eval against a Pi model ID (any provider)."

// Args are the parsed command line.
type Args struct {
	Model, Thinking, Out, PiBin string
	Repeats                     int
	Timeout                     float64
	Tasks                       []string
	Quiet, ListTasks            bool
}

func parsePositiveInt(text string) (int, error) {
	var number int64
	if err := py.Catch(func() { number = py.Int(text) }); err != nil {
		return 0, fmt.Errorf("expected positive integer, got %s", py.Repr(text))
	}
	if number < 1 {
		return 0, fmt.Errorf("expected >= 1, got %s", py.Repr(text))
	}
	return int(number), nil
}

func parsePositiveFloat(text string) (float64, error) {
	var number float64
	if err := py.Catch(func() { number = py.ParseFloat(text) }); err != nil {
		return 0, fmt.Errorf("expected positive number, got %s", py.Repr(text))
	}
	if number <= 0 {
		return 0, fmt.Errorf("expected > 0, got %s", py.Repr(text))
	}
	return number, nil
}

func buildParser(a *Args) *cli.Parser {
	p := cli.New(progName, description)
	p.String(&a.Model, "Pi model ID (e.g. vast/qwen4-35b-a3b-heretic-q8, azure/..., colab/...)", "--model")
	p.String(&a.Thinking, "Pi thinking level (default: "+DefaultThinking+")", "--thinking").Choices(ThinkingLevels...)
	cli.Func(p, &a.Repeats, parsePositiveInt, fmt.Sprintf("Runs per task (default: %d)", DefaultRepeats), "--repeats")
	p.Append(&a.Tasks, "Task IDs to run (comma-separated or repeatable; default: all)", "--tasks")
	p.String(&a.Out, "Path to write the JSON report (default: temporary file in TMPDIR)", "--out")
	cli.Func(p, &a.Timeout, parsePositiveFloat, "Per-run timeout in seconds (default: "+py.G(DefaultTimeout)+")", "--timeout")
	p.String(&a.PiBin, "Pi executable name or path (default: pi on PATH)", "--pi-bin")
	p.Flag(&a.Quiet, "Suppress per-run progress lines on stderr", "--quiet")
	p.Flag(&a.ListTasks, "List all eval tasks with categories and expected answers, then exit", "--list-tasks")
	return p
}

// Main runs loomgpu eval (formerly gpu-eval) with argv (without the program name): its exit code.
func Main(argv []string, deps kit.Deps) int {
	deps = deps.Fill()
	return kit.Run(deps.Stderr, nil, func() int { return run(argv, deps) })
}

func run(argv []string, deps kit.Deps) int {
	a := &Args{Thinking: DefaultThinking, Repeats: DefaultRepeats, Timeout: DefaultTimeout, PiBin: "pi"}
	p := buildParser(a)
	p.Stdout, p.Stderr = deps.Stdout, deps.Stderr
	if code, ok := p.Run(argv); !ok {
		return code
	}
	if a.ListTasks {
		for _, t := range Tasks {
			mode := "agentic"
			if t.NoTools {
				mode = "no-tools"
			}
			fmt.Fprintf(deps.Stdout, "%s [%s] (%s)  expected: %s\n", py.Format(t.ID, "<20"), py.Format(t.Category, "<14"),
				mode, t.ExpectedDoc)
			fmt.Fprintf(deps.Stdout, "  %s\n", t.Description)
		}
		return 0
	}
	if a.Model == "" {
		p.PrintError("--model is required unless --list-tasks is passed")
		return cli.ExitUsage
	}
	selected, err := SelectTasks(a.Tasks)
	if err != nil {
		p.PrintError(err.Error())
		return cli.ExitUsage
	}
	environ := deps.Env()
	found := false
	if strings.Contains(a.PiBin, "/") {
		info, err := os.Stat(a.PiBin)
		found = err == nil && !info.IsDir() && (syscall.Access(a.PiBin, 1) == nil || info.Mode().IsRegular())
	} else {
		_, err := lookPath(a.PiBin, environ["PATH"])
		found = err == nil
	}
	if !found {
		fmt.Fprintf(deps.Stderr, "[gpu-eval] error: Pi executable %s not found on PATH\n", py.Repr(a.PiBin))
		return 2
	}
	runner := &Runner{Environ: deps.Environ, Stderr: deps.Stderr, Now: deps.Now}
	report, out := runner.RunEval(a.Model, a.Thinking, a.Repeats, selected, a.Timeout, a.PiBin, a.Out, a.Quiet)
	fmt.Fprintln(deps.Stdout, FormatSummaryTable(report, out))
	return 0
}

// progName is the program name in the usage (argparse's prog was the script's name, run_eval.py; the command's is
// loomgpu eval, formerly gpu-eval, #334).
var progName = "loomgpu eval"
