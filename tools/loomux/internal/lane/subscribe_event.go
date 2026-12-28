package lane

// The event line of `lane subscribe` (#550): one event, one line, one write, at most EventLineMax bytes.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// EventLineMax is an event line's bytes at most, its newline included: under the smallest atomic pipe write (512, on
// macOS), so a listener killed as it writes leaves no half line.
const EventLineMax = 480

// EventMark begins a text event line.
const EventMark = "lane-event"

// eventCut ends a text cut to fit its line; the event's Next prints it in full.
const eventCut = " [cut]"

// event is one event of a caller's lanes. ID is the same whenever the same event is told again.
type event struct {
	ID, Kind, Lane string
	Machine        string // "" for this one
	Seen           bool
	Text, Next     string
}

// Line is the event as its reader gets it: a text line or, asJSON, a JSON object. The text is data: on one line, with
// no control character, quoted, so that nothing in it reads as another field.
func (e event) Line(asJSON bool) string {
	text := oneLine(e.Text)
	line := e.encode(text, asJSON)
	for keep := len(text); len(line) > EventLineMax && keep > 0; {
		keep = max(0, keep-(len(line)-EventLineMax))
		for keep > 0 && !utf8.RuneStart(text[keep]) {
			keep--
		}
		line = e.encode(text[:keep]+eventCut, asJSON)
	}
	return line
}

// oneLine is text on one line, with no control character.
func oneLine(text string) string {
	return collapseSpaces(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, strings.ToValidUTF8(text, "�")))
}

func (e event) encode(text string, asJSON bool) string {
	machine := "local"
	if e.Machine != "" {
		machine = cut(safeName(e.Machine), 64)
	}
	if asJSON {
		data := jsonvalue.NewObject("id", e.ID, "kind", e.Kind, "lane", strOrNone(e.Lane), "machine", machine)
		if e.Seen {
			data.Set("seen", true)
		}
		return jsonLine(data.Set("text", text).Set("next", e.Next)) + "\n"
	}
	seen := ""
	if e.Seen {
		seen = " seen"
	}
	return fmt.Sprintf("%s %s id=%s lane=%s machine=%s%s text=%s next: %s\n", EventMark, e.Kind, e.ID,
		orDefault(e.Lane, "-"), machine, seen, jsonLine(text), e.Next)
}

func jsonLine(value any) string {
	text, err := jsonvalue.Dumps(value, jsonout.Options{Compact: true, UTF8: true})
	if err != nil {
		panic(err)
	}
	return text
}

func eventID(lane, generation, kind, seq string) string {
	return strings.Join([]string{lane, generation, kind, seq}, ".")
}

func shortDigest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:12]
}

// generationOf tells the lane of a start record (or pointer) from another one of its name: the start's own mark and
// time.
func generationOf(record *jsonvalue.Object) string {
	return shortDigest(jsonvalue.Dump(jsonvalue.NewObject("generation", record.Value("generation"), "started",
		record.Value("started"), "pane", generationPane(record))))[:8]
}

// generationPane is the pane of a record with no mark of its start (a pane may move under a marked one).
func generationPane(record *jsonvalue.Object) any {
	if record.Truthy("generation") || record.Truthy("started") {
		return nil
	}
	return record.Value("pane_id")
}

// resultMark is a result event's sequence: its content's digest under the assignment it answers.
func resultMark(view *View, sha string) string {
	assignment := ""
	if view != nil && view.Assigned() {
		assignment = jsonvalue.Str(view.SendID())
	}
	return shortDigest(assignment, sha)
}

// checkpointEvent is a logged checkpoint's event kind and text: a decision or a message (each under its
// label), a question or an alert by its own kind, a summary as a checkpoint.
func checkpointEvent(row logged) (string, string) {
	if row.Kind == Summary {
		return "checkpoint", row.Text
	}
	return row.Kind, DecisionText(row.Text, row.Kind)
}

// stateText is a state outcome's event kind, text and next command; reported is the watch's message of it, whose quota
// note a harness error's text keeps. An outcome with no kind of its own is a notice that
// begins with its name (an alert is what a lane or an advisor wrote).
func stateText(tracker *Tracker, verdict Verdict, reported string) (string, string, string) {
	lane, read := tracker.Lane, Tool+" read "+tracker.Lane
	state := orDefault(tracker.State, "unknown")
	switch verdict.Kind {
	case OutcomeBlocked:
		if verdict.Detail == "" || verdict.Detail == "blocked" {
			return "blocked", "a dialog or question", read
		}
		return "blocked", verdict.Detail, read
	case OutcomeGone:
		return "gone", "no agent in its pane (its harness exited or the pane closed): read its result, then close it",
			Tool + " close " + lane
	case OutcomeFailed:
		text := "failed: " + cut(verdict.Detail, 120)
		if at := strings.Index(reported, " QUOTA: "); at >= 0 {
			text += reported[at:]
		}
		return "notice", text, read
	case OutcomeIdleOnJob:
		idle := 0.0
		if since := tracker.IdleS(laneNow()); since != nil {
			idle = *since
		}
		return "notice", fmt.Sprintf("job notice: %s for %.0f min on its own background job %s", state, idle/60,
			verdict.Job), read
	case OutcomeSettled:
		if line, sha := freshOf(tracker); line != "" && CallerDelivered(tracker.Marker, sha) {
			// #604: you have its result, so you may close it before you read this (a harness queues what it is pushed
			// until its turn ends): its next command is one that a closed lane does not fail
			return "notice", fmt.Sprintf("settled: %s, with no background job of its own, after the result you were told: "+
				"close it once you accept that result (nothing to do if you closed it already)", state), Tool + " status"
		}
		return "notice", fmt.Sprintf("settled: %s, with no background job of its own", state), read
	}
	return "notice", fmt.Sprintf("%s: %s for %s min without a RESULT: line; its screen ends with %s", verdict.Kind, state,
		jsonvalue.FormatG(IdleGraceS/60), jsonvalue.Quote(cut(verdict.Detail, 200))), read
}

func isBrokenPipe(err error) bool {
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}
