package lane

// `lane remote pause|resume|status` (pausing.py): stop any new remote lane from being allocated while the machines
// are synced for a protocol change. One marker, state_dir()/.remote-pause/pause.json, with no expiry; only a missing
// marker is no pause (fail closed).

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// PauseMarkerPath is this machine's remote pause marker.
func PauseMarkerPath() string { return filepath.Join(StateDir(), ".remote-pause", "pause.json") }

// unreadablePause is a marker that is there but cannot be read, as a pause: its reason names the problem and the fix.
func unreadablePause(path, problem string) *jsonvalue.Object {
	return jsonvalue.NewObject("reason", fmt.Sprintf("an unreadable pause marker %s (%s): make it readable, or remove it "+
		"with `%s remote resume` (by hand if that cannot)", path, problem, Tool), "unreadable", problem)
}

// strerror is an OSError's strerror (its type name when it has none).
func strerror(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return shared.Strerror(errno)
	}
	return "OSError"
}

// pausedNow and readPauseMarker are Paused as RemoteMain calls it and the marker's read in Paused (seams: the Python
// tests patch pausing.paused and Path.read_bytes).
var (
	pausedNow       = Paused
	readPauseMarker = os.ReadFile
)

// Paused is the pause marker here, or nil when remote starts are not paused. Only a missing marker is no pause.
func Paused() *jsonvalue.Object {
	path := PauseMarkerPath()
	for range 3 {
		raw, err := readPauseMarker(path)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) || isNotDir(err) {
				return unreadablePause(path, strerror(err))
			}
			found, statErr := os.Lstat(path)
			if statErr != nil {
				if errors.Is(statErr, fs.ErrNotExist) && !isNotDir(statErr) {
					return nil // missing (the marker, its directory or the state directory)
				}
				return unreadablePause(path, strerror(statErr))
			}
			if found.Mode()&fs.ModeSymlink != 0 {
				return unreadablePause(path, "a dangling link")
			}
			continue // written since the read: read it again
		}
		value, err := jsonvalue.Decode(raw)
		if err != nil {
			if strings.TrimSpace(string(raw)) == "" {
				return unreadablePause(path, "empty")
			}
			return unreadablePause(path, "not JSON")
		}
		marker, ok := value.(*jsonvalue.Object)
		if !ok {
			return unreadablePause(path, "not a pause marker: no time")
		}
		if at, ok := marker.Value("time").(string); !ok || at == "" {
			return unreadablePause(path, "not a pause marker: no time")
		}
		return marker
	}
	return unreadablePause(path, "it kept appearing and vanishing")
}

// isNotDir is an ENOTDIR failure (Python's NotADirectoryError, not a FileNotFoundError).
func isNotDir(err error) bool { return errors.Is(err, syscall.ENOTDIR) }

// pausedBy is who paused, as the marker records it.
func pausedBy(marker *jsonvalue.Object) string {
	var parts []string
	if marker.Truthy("lane") {
		parts = append(parts, "by lane "+jsonvalue.Str(marker.Value("lane")))
	} else if marker.Truthy("pane") {
		parts = append(parts, "by pane "+jsonvalue.Str(marker.Value("pane")))
	}
	if marker.Truthy("machine") {
		parts = append(parts, "on "+jsonvalue.Str(marker.Value("machine")))
	}
	if len(parts) == 0 {
		return "by an unknown caller"
	}
	return strings.Join(parts, " ")
}

// DescribePause is one line: since when, by whom and why remote starts are paused.
func DescribePause(marker *jsonvalue.Object) string {
	reason := "no reason given"
	if marker.Truthy("reason") {
		reason = jsonvalue.Str(marker.Value("reason"))
	}
	since := ""
	if marker.Truthy("time") {
		since = " since " + jsonvalue.Str(marker.Value("time"))
	}
	return fmt.Sprintf("remote starts paused%s %s: %s", since, pausedBy(marker), reason)
}

// StartRefusal is why a remote start is refused here now ("" for none). forwardedFrom: the caller's machine of a
// start forwarded here ("" for a `start --machine` here); fallback: asked again before a later chain entry.
func StartRefusal(forwardedFrom string, fallback bool) string {
	marker := Paused()
	if marker == nil {
		return ""
	}
	if forwardedFrom == "" {
		done := "Nothing was started or asked over SSH"
		if fallback {
			done = "The fallback route was not forwarded"
		}
		return fmt.Sprintf("%s. A pause has no expiry: it lasts until `%s remote resume` on this machine; lanes that "+
			"already exist still answer. %s", DescribePause(marker), Tool, done)
	}
	return fmt.Sprintf("this machine has %s. A pause has no expiry: it lasts until `%s remote resume` on this machine; "+
		"a start forwarded from %s is refused before anything is made", DescribePause(marker), Tool, forwardedFrom)
}

// StatusNote is `lane status`'s one-line note while a pause holds here ("" for none).
func StatusNote() string {
	marker := Paused()
	if marker == nil {
		return ""
	}
	return fmt.Sprintf("note: %s; no expiry: `%s remote resume` lifts it", DescribePause(marker), Tool)
}

// RemoteMain is `lane remote pause [REASON...] | resume | status [--json]`. Pause and resume hold the state directory
// lock over their read and write.
func RemoteMain(argv []string) (int, error) {
	parser := cli.New(Tool+" remote", "Pause or resume new remote lanes on this machine (a cutover).")
	parser.Epilog, parser.RawDescription = ToolWords(CommandHelp["remote"]), true
	parser.CommandDest, parser.CommandMetavar = "op", "<op>"
	parser.Stdout, parser.Stderr = stdout, stderr
	var reason []string
	var asJSON bool
	parser.Command("pause", "refuse every new remote start here until resumed (no expiry)").
		Args(&reason, "reason", cli.Any, "why (recorded with who paused and when)")
	parser.Command("resume", "lift this machine's pause")
	parser.Command("status", "print this machine's pause, if any").
		Flag(&asJSON, "print the marker as JSON (null: not paused)", "--json")
	if code, ok := parser.Run(argv); !ok {
		return code, nil
	}
	op := parser.Chosen().Name()
	if op == "status" {
		marker := pausedNow()
		switch {
		case asJSON && marker == nil:
			fmt.Fprintln(stdout, "null")
		case asJSON:
			fmt.Fprintln(stdout, jsonvalue.Dump(marker))
		case marker != nil:
			fmt.Fprintln(stdout, DescribePause(marker))
		default:
			fmt.Fprintln(stdout, "remote starts are not paused on this machine")
		}
		return 0, nil
	}
	sub, err := StartRole(nil, "pauses or resumes remote starts")
	if err != nil {
		return 0, err
	}
	path := PauseMarkerPath()
	stateDir := filepath.Dir(filepath.Dir(path))
	timeout := lockTimeout()
	if op == "resume" {
		var marker *jsonvalue.Object
		err := RecordsLocked(&timeout, false, func() error {
			marker = pausedNow()
			if marker != nil {
				if err := syscall.Unlink(path); err != nil { // never os.Remove: Path.unlink removes no directory
					err = &os.PathError{Op: "unlink", Path: path, Err: err}
					return Fail("cannot remove the pause marker %s: %s; remove it by hand", path, osErrorText(err))
				}
			}
			return nil
		})
		var missing *errNotFound
		switch {
		case errors.As(err, &missing):
			if _, statErr := os.Lstat(stateDir); statErr == nil {
				return 0, Fail("cannot read the lane state directory %s; fix it by hand", stateDir)
			}
			marker = nil
		case err != nil && !isLane(err):
			return 0, Fail("cannot read the lane state directory %s: %s; fix it by hand", stateDir, osErrorText(err))
		case err != nil:
			return 0, err
		}
		if marker != nil {
			fmt.Fprintf(stdout, "resumed: %s (lifted)\n", DescribePause(marker))
		} else {
			fmt.Fprintln(stdout, "remote starts were not paused on this machine")
		}
		return 0, nil
	}
	text := strings.TrimSpace(strings.Join(reason, " "))
	var lane any
	if sub != nil {
		lane = sub.Name
	}
	marker := jsonvalue.NewObject("reason", strOrNone(text), "machine", ThisMachine(), "pane", strOrNone(CoordinatorPane()),
		"lane", lane, "time", time.Now().Format("2006-01-02T15:04:05-07:00"))
	var before *jsonvalue.Object
	err = RecordsLocked(&timeout, true, func() error {
		before = pausedNow()
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			return err
		}
		return writeJSON(path, marker)
	})
	if err != nil && !isLane(err) {
		return 0, Fail("cannot write the pause marker %s: %s", path, osErrorText(err))
	} else if err != nil {
		return 0, err
	}
	if before != nil {
		fmt.Fprintf(stdout, "replaced: %s\n", DescribePause(before))
	}
	fmt.Fprintf(stdout, "paused: %s. No expiry: `%s start --machine` here and starts forwarded here are refused until "+
		"`%s remote resume`; lanes that already exist still answer\n", DescribePause(marker), Tool, Tool)
	return 0, nil
}
