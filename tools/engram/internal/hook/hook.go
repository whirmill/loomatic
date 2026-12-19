// Package hook is `loomem hook <harness>` (formerly agent-memory-hook, still a name of loomem for one release), Engram
// recall and compaction checkpoints for the Claude Code, Codex and Antigravity hooks (the port of
// tools/engram/hooks/agent-memory-hook).
//
// SessionStart injects the memory protocol plus a bounded recall (the branch checkpoint by reference, with an excerpt
// only on a resume) as additionalContext. PostCompact (Claude Code) saves compact_summary as the branch checkpoint.
// Antigravity (argument `antigravity`) registers the hook for SessionStart only, sends no event name or cwd
// (workspacePaths instead), takes the context as an injected system message and expects a JSON object on every exit.
// Silent outside Git, before install, when memory is disabled or on any failure: a memory problem never blocks the
// session. The memory CLI is this same binary, re-run as `loomem` (--as=loomem) with the 20 s timeout of one run.
package hook

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// Timeout bounds one CLI run.
const Timeout = 20 * time.Second

var sources = []string{"startup", "resume", "clear", "compact", "fork"}

// Deps are one run's seams; the zero value is the real process.
type Deps struct {
	Self           string    // the loomem binary the hook re-runs as the memory CLI (os.Executable(), links resolved)
	Environ        []string  // the environment the CLI inherits (os.Environ())
	Stdin          io.Reader // the hook payload (os.Stdin)
	Stdout, Stderr io.Writer // os.Stdout, os.Stderr
}

type object = *jsonvalue.Object

func get(o object, key string) any {
	value, _ := o.Get(key)
	return value
}

// As is the first argument with which the hook re-runs its binary as the memory CLI, whatever name it was run by (a
// former name's link included: agent-memory-hook would run the hook again).
const As = "--as=loomem"

// self is the binary the hook re-runs: deps.Self, else this executable with its links resolved.
func self(deps Deps) string {
	if deps.Self != "" {
		return deps.Self
	}
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// cli runs the memory CLI; its JSON object, nil on a failure or any other output (err: it could not run at all, or
// timed out).
func cli(binary string, environ []string, args []string, cwd *string, stdin string) (object, error) {
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	command := exec.CommandContext(ctx, binary, append([]string{As}, args...)...)
	command.Env = environ
	if cwd != nil {
		command.Dir = *cwd
		if _, err := os.Stat(*cwd); err != nil {
			return nil, err
		}
	}
	command.Stdin = strings.NewReader(stdin)
	var stdout bytes.Buffer
	command.Stdout, command.Stderr = &stdout, io.Discard
	command.WaitDelay = time.Second
	err := command.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	value, err := jsonvalue.Decode(stdout.Bytes())
	if err != nil {
		return nil, nil
	}
	reply, _ := value.(object)
	return reply, nil
}

func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case jsonvalue.Number:
		return v.Float64() != 0
	case []any:
		return len(v) > 0
	case object:
		return v.Len() > 0
	}
	return true
}

func isSpace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r == ' ', r >= 0x1c && r <= 0x1f, r == 0x85, r == 0xa0, r == 0x1680,
		r >= 0x2000 && r <= 0x200a, r == 0x2028, r == 0x2029, r == 0x202f, r == 0x205f, r == 0x3000:
		return true
	}
	return false
}

// handle is the hook's JSON reply, or nil for silence.
func handle(binary string, environ []string, harness string, payload any) (any, error) {
	data, ok := payload.(object)
	if !ok {
		return nil, nil
	}
	if info, err := os.Stat(binary); binary == "" || err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	var event any
	var cwd *string
	if harness == "antigravity" {
		event = "SessionStart"
		if workspaces, ok := get(data, "workspacePaths").([]any); ok && len(workspaces) > 0 {
			if first, ok := workspaces[0].(string); ok {
				cwd = &first
			}
		}
	} else {
		event = get(data, "hook_event_name")
		if value, ok := get(data, "cwd").(string); ok {
			cwd = &value
		}
	}
	switch event {
	case "SessionStart":
		// Claude Code and Codex name the start; Antigravity does not, so it gets a fresh start's recall.
		source := "startup"
		if value, ok := get(data, "source").(string); ok {
			for _, known := range sources {
				if value == known {
					source = value
				}
			}
		}
		recall, err := cli(binary, environ, []string{"recall", "--source", source}, cwd, "")
		if err != nil || recall == nil || !truthy(get(recall, "enabled")) {
			return nil, err
		}
		context, ok := get(recall, "context").(string) // the memory CLI owns the protocol and the empty-store fallback
		if !ok || strings.TrimFunc(context, isSpace) == "" {
			return nil, nil
		}
		if harness == "antigravity" {
			return jsonvalue.NewObject("injectSteps", []any{jsonvalue.NewObject("systemMessage",
				jsonvalue.NewObject("systemMessage", context))}), nil
		}
		return jsonvalue.NewObject("hookSpecificOutput", jsonvalue.NewObject("hookEventName", "SessionStart",
			"additionalContext", context)), nil
	case "PostCompact":
		summary := ""
		if value := get(data, "compact_summary"); truthy(value) {
			summary = strings.TrimFunc(jsonvalue.Str(value), isSpace)
		}
		if summary != "" {
			_, err := cli(binary, environ, []string{"checkpoint"}, cwd, summary)
			return nil, err
		}
	}
	return nil, nil
}

// Main runs the hook for the harness named by argv[0] (claude by default); it always exits 0.
func Main(argv []string, deps Deps) int {
	environ, stdin, stdout := deps.Environ, deps.Stdin, deps.Stdout
	if environ == nil {
		environ = os.Environ()
	}
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	harness := "claude"
	if len(argv) > 0 {
		harness = argv[0]
	}
	var payload any
	if data, err := io.ReadAll(stdin); err == nil && utf8.Valid(data) {
		payload, _ = jsonvalue.Decode(data)
	}
	reply, err := handle(self(deps), environ, harness, payload)
	if err != nil {
		reply = nil
	}
	if reply == nil && harness == "antigravity" {
		reply = jsonvalue.NewObject()
	}
	if reply != nil {
		text, _ := jsonvalue.Dumps(reply, jsonout.Options{})
		io.WriteString(stdout, text+"\n")
	}
	return 0
}
