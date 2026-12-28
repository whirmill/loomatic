// Package claudestatus is the managed Claude Code status line helper (#542): Claude Code runs it with its status line
// JSON on stdin (docs/claude-code.md), as `loomux --as=claude-status-line [--tee]`, from the lane's own Claude Code
// in the lane's environment. It records the rate-limit windows of that JSON, so that a quota failure of the lane can
// take the limit's kind and its absolute reset from them (lane's quota sources) instead of only from the message.
//
// It writes ${XDG_STATE_HOME:-~/.local/state}/lane/<lane>/.meta/rate-limits.json, 0600 (atomic replace):
// {"v": 1, "generation", "at", "five_hour", "seven_day"}, each window only {"used_percentage", "resets_at"} as numbers
// (a window present and not null is kept, with only its numeric fields: {} when it has none). Nothing else of
// the JSON is written: no transcript path, prompt, cwd, model, cost, session or workspace. It writes only when
// LOOMATIC_LANE names a lane whose start record here has this generation (LOOMATIC_LANE_GENERATION) and kind claude,
// the Claude Code is the lane's own (not one nested in it: CLAUDE_CODE_SESSION_ID, when set, is the JSON's session_id)
// and the JSON carries a rate_limits object (it has none before the session's first answer, nor for an API-key login).
//
// It never fails Claude's status line: every error is silent and it exits 0. Without --tee (the installer's form when
// the user has no status line of their own) it prints the rate-limit usage, `5h 42% · 7d 18%` (Usage: the owner's
// decision, #542), or nothing when Claude Code gives no rate_limits, and records in a lane only. With
// --tee (the installer chains the user's own status line command after it in a pipe) it first copies its stdin to its
// stdout byte for byte and closes it, so the user's command gets the same stdin and its output and exit status are
// the status line's, unchanged; then it records.
package claudestatus

import (
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Entry is the multi-call binary's entry name for the helper.
const Entry = "claude-status-line"

// Tee is the flag that passes stdin through to stdout before recording (a chained user status line).
const Tee = "--tee"

// Suffix is the lane file the helper writes (shared.LaneFiles: .meta/rate-limits.json).
const Suffix = ".rate-limits"

const version = 1

// Windows are the rate-limit windows recorded, as Claude Code's status line JSON names them (rate_limits.<name>).
var Windows = []string{"five_hour", "seven_day"}

// maxInput bounds what is read from stdin (Claude Code's JSON is a few kilobytes).
const maxInput = 1 << 20

var laneName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`) // the engine's LANE_NAME

// Deps are the helper's seams; the zero value is the process's own.
type Deps struct {
	Stdin  io.Reader
	Stdout io.Writer
	Env    shared.Env // nil: the process's
	Now    func() time.Time
}

// limits is the record of the payload's rate-limit windows; nil when it has none to record. Every window present and
// not null is recorded, with only its numeric fields ({} when it has none, or is no object): a window the reader cannot
// trust must reach it, so that it voids the record whole instead of leaving the other window's shorter reset alone
// (#529 review B1, #609 review). Nothing of stdin is copied but those numbers.
func limits(payload any) *jsonvalue.Object {
	object, ok := payload.(*jsonvalue.Object)
	if !ok {
		return nil
	}
	rates, ok := object.Value("rate_limits").(*jsonvalue.Object)
	if !ok {
		return nil
	}
	out := jsonvalue.NewObject()
	for _, name := range Windows {
		value, present := rates.Get(name)
		if !present || value == nil {
			continue
		}
		entry := jsonvalue.NewObject()
		for _, field := range []string{"used_percentage", "resets_at"} {
			if number, ok := jsonvalue.Float(jsonvalue.Get(value, field)); ok {
				entry.Set(field, number)
			}
		}
		out.Set(name, entry)
	}
	return out
}

// record writes the lane's rate-limit record from the status line JSON; the path written, "" when nothing was.
func record(raw []byte, env shared.Env, now time.Time) (string, error) {
	lane, generation := env.Get("LOOMATIC_LANE"), env.Get("LOOMATIC_LANE_GENERATION")
	if !laneName.MatchString(lane) || generation == "" {
		return "", nil
	}
	payload, err := jsonvalue.Decode(raw)
	if err != nil {
		return "", nil
	}
	if parent := env.Get("CLAUDE_CODE_SESSION_ID"); parent != "" &&
		!jsonvalue.Eq(jsonvalue.Get(payload, "session_id"), parent) {
		return "", nil // a Claude Code nested in the lane (started from its tool shell): never the lane's limits
	}
	windows := limits(payload)
	if windows == nil {
		return "", nil
	}
	start := shared.ReadJSON(shared.LaneFile(lane, ".lane", env))
	if start == nil || !jsonvalue.Eq(start.Value("generation"), generation) || !jsonvalue.Eq(start.Value("kind"), "claude") {
		return "", nil
	}
	path := shared.LaneFile(lane, Suffix, env)
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return "", err
	}
	entry := jsonvalue.NewObject("v", version, "generation", generation, "at",
		jsonvalue.Round(float64(now.UnixNano())/1e9, 3))
	for _, name := range windows.Keys() {
		entry.Set(name, windows.Value(name))
	}
	return path, shared.WritePrivate(path, []byte(jsonvalue.Dump(entry)), false)
}

// Main is the helper: argv is empty or --tee; any other argument records nothing and passes nothing through. It always
// exits 0.
func Main(argv []string, d Deps) (code int) {
	tee := len(argv) == 1 && argv[0] == Tee
	known := len(argv) == 0 || tee
	stdin, stdout := d.Stdin, d.Stdout
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	defer func() {
		recover() // a status line helper never fails Claude's status line
		code = 0
	}()
	if tee {
		// Byte for byte, unbounded: the chained command reads what Claude Code wrote, whatever its size.
		if stdout == os.Stdout {
			signal.Ignore(syscall.SIGPIPE) // a chained command that reads nothing: EPIPE, not the end of the record
		}
		var kept limitedBuffer
		_, err := io.Copy(&passThrough{out: stdout}, io.TeeReader(stdin, &kept)) // its writers never fail: a read error
		if closer, ok := stdout.(io.Closer); ok {
			closer.Close() // the chained command sees its end of input now, not after the record
		}
		if err == nil && !kept.over {
			record(kept.data, d.Env, now())
		}
		return 0
	}
	if !known {
		return 0
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, maxInput+1))
	if err == nil && len(raw) <= maxInput {
		if line := Usage(raw); line != "" {
			io.WriteString(stdout, line+"\n") // the whole line in one write, built before it: never a part of one
		}
		record(raw, d.Env, now())
	}
	return 0
}

// usageLabels are the windows' labels on the status line, in its order.
var usageLabels = [][2]string{{"five_hour", "5h"}, {"seven_day", "7d"}}

// Usage is the status line the helper prints when it runs alone (the owner's decision, #542): each window's used share,
// rounded to an integer, `5h 42% · 7d 18%`; a window without a numeric, non-negative used_percentage is left out, and
// with none (no rate_limits: an API-key login, before the session's first answer, a payload that is no JSON) it is "".
// Nothing of the input but those numbers is printed, and no colour: the line reads the same on any terminal and theme.
func Usage(raw []byte) string {
	payload, err := jsonvalue.Decode(raw)
	if err != nil {
		return ""
	}
	rates, ok := jsonvalue.Get(payload, "rate_limits").(*jsonvalue.Object)
	if !ok {
		return ""
	}
	var parts []string
	for _, window := range usageLabels {
		used, ok := jsonvalue.Float(jsonvalue.Get(rates.Value(window[0]), "used_percentage"))
		if !ok || used < 0 || math.IsInf(used, 0) || math.IsNaN(used) || used > 1e6 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %d%%", window[1], int64(math.Round(used))))
	}
	return strings.Join(parts, " · ")
}

// limitedBuffer keeps at most maxInput bytes of what is written to it (over: more came, and nothing is recorded); it
// never fails a write, so the copy it tees never stops.
type limitedBuffer struct {
	data []byte
	over bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if !b.over {
		if len(b.data)+len(p) > maxInput {
			b.over, b.data = true, nil
		} else {
			b.data = append(b.data, p...)
		}
	}
	return len(p), nil
}

// passThrough writes to out until a write fails (the chained command stopped reading), then drops the rest: the copy
// still reads all of stdin, for the record.
type passThrough struct {
	out    io.Writer
	failed bool
}

func (p *passThrough) Write(data []byte) (int, error) {
	if !p.failed {
		if _, err := p.out.Write(data); err != nil {
			p.failed = true
		}
	}
	return len(data), nil
}
