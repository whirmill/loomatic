package lane

// Result files: their RESULT: line and next step (results.py).

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

var fenceLine = regexp.MustCompile("^(```|~~~)\\S*$")

// ResultLineOf is the file's final RESULT: line ("" when it ends with none).
func ResultLineOf(path string) string {
	line, _ := ReadResult(path)
	return line
}

// ReadResult is the file's final RESULT: line ("" for none) and the digest of the same bytes ("" for no file).
func ReadResult(path string) (string, string) {
	data, err := readFile(path)
	if err != nil {
		return "", ""
	}
	sum := sha256.Sum256(data)
	text := strings.TrimPrefix(replaceInvalid(data), "\uFEFF")
	return LineOf(text), hex.EncodeToString(sum[:])
}

// LineOf is the text's final RESULT: line ("" for none).
func LineOf(text string) string {
	var lines []string
	for _, line := range splitLines(text) {
		line = strings.TrimSpace(line)
		if line != "" && !fenceLine.MatchString(line) {
			lines = append(lines, line)
		}
	}
	if len(lines) > 0 && ResultLine.MatchString(lines[len(lines)-1]) {
		return lines[len(lines)-1]
	}
	return ""
}

// BeforeSend is whether the result file's content sha is no result of the marker's send.
func BeforeSend(marker *pyjson.Object, sha string) bool {
	return sha != "" && (pyjson.Eq(sha, marker.Value("at_send")) || pyjson.Eq(sha, marker.Value("answered")))
}

// LaneResult is the result file, here where the lane runs: its final RESULT: line (and text).
func LaneResult(path string, withText bool) *pyjson.Object {
	result := pyjson.NewObject("file", path, "exists", exists(path), "line", strOrNone(ResultLineOf(path)))
	if withText {
		if text := ResultText(path); text != nil {
			result.Set("text", *text)
		} else {
			result.Set("text", nil)
		}
	}
	return result
}

// ResultText is the result file's text (at most ResultTextMax bytes), nil when it is no file.
func ResultText(path string) *string {
	if !isFile(path) {
		return nil
	}
	noteRead(path)
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, ResultTextMax))
	if err != nil {
		return nil
	}
	text := replaceInvalid(data)
	return &text
}

// ResultStep is the commands that follow a final RESULT: line.
func ResultStep(lane, line string, closeOnDone bool) string {
	read := fmt.Sprintf("Read it: %s result %s.", Tool, lane)
	if !DoneLine.MatchString(line) {
		return fmt.Sprintf("%s Relay the answer: %s send %s.", read, Tool, lane)
	}
	closing := ""
	if !closeOnDone {
		closing = fmt.Sprintf(" Once accepted: %s close %s.", Tool, lane)
	}
	return fmt.Sprintf("%s%s Open lanes: %s status.", read, closing, Tool)
}

// RouteOf is a start record's or start event's `route`; a legacy `fallback` read as entry 2 of 2; nil for entry 1.
func RouteOf(record *pyjson.Object) *pyjson.Object {
	if route, ok := record.Value("route").(*pyjson.Object); ok {
		return route
	}
	legacy, ok := record.Value("fallback").(*pyjson.Object)
	if !ok {
		return nil
	}
	primary, ok := legacy.Value("primary").(*pyjson.Object)
	if !ok {
		primary = pyjson.NewObject()
	}
	reason := orDefault(legacy.Str("reason"), "?")
	if reason == "--fallback" {
		return pyjson.NewObject("index", 2, "of", 2, "skipped", []any{}, "by", reason)
	}
	return pyjson.NewObject("index", 2, "of", 2, "skipped",
		[]any{pyjson.NewObject("route", primary, "reason", reason)})
}

// RouteText is a record's route, as status and result say it.
func RouteText(role any, route *pyjson.Object) string {
	var skipped []*pyjson.Object
	for _, item := range objects(route.Value("skipped")) {
		skipped = append(skipped, item)
	}
	how := orDefault(route.Str("by"), "?")
	if len(skipped) > 0 {
		var parts []string
		for _, item := range skipped {
			var values []string
			if entry, ok := item.Value("route").(*pyjson.Object); ok {
				for _, key := range entry.Keys() {
					if value := entry.Value(key); pyjson.Truthy(value) {
						values = append(values, pyjson.Str(value))
					}
				}
			}
			parts = append(parts, fmt.Sprintf("%s (%s)", orDefault(strings.Join(values, " / "), "?"),
				orDefault(item.Str("reason"), "?")))
		}
		how = "skipped " + strings.Join(parts, "; ")
	}
	index, of := "?", "?"
	if value, ok := route.Get("index"); ok {
		index = pyjson.Str(value)
	}
	if value, ok := route.Get("of"); ok {
		of = pyjson.Str(value)
	}
	roleText := "?"
	if pyjson.Truthy(role) {
		roleText = pyjson.Str(role)
	}
	return fmt.Sprintf("FALLBACK of role %s: route %s/%s, %s", roleText, index, of, how)
}

// ArchivedNote is where a closed lane's files are; "" for a lane with no archive here.
func ArchivedNote(lane, path string) string {
	found := Archived(lane)
	if len(found) == 0 {
		return ""
	}
	note := fmt.Sprintf("lane %s is closed: its files are archived in %s", lane, found[0])
	if path != "" {
		if relative, ok := relativeTo(path, LaneDir(lane)); ok {
			moved := filepath.Join(found[0], relative)
			if isFile(moved) {
				return fmt.Sprintf("%s; its result file: %s result %s --file %s", note, Tool, lane, moved)
			}
		}
	}
	return fmt.Sprintf("%s (%s result %s --file <a file there> reads one)", note, Tool, lane)
}

// ShowResult is `lane result`: the lane's result file read on its machine.
func ShowResult(lane, path string, lines int) error {
	record := UseLaneRecord(lane)
	var start *pyjson.Object
	if record.Len() > 0 {
		start = record
	}
	found := ViewOf(lane, DeliveryCaller(nil), start, true)
	if path == "" {
		path = found.ResultPath()
	}
	if record.Len() == 0 && (path == "" || !exists(path)) {
		if note := ArchivedNote(lane, path); note != "" {
			return Fail("%s", note)
		}
	}
	if path == "" {
		return Fail("lane %s has no recorded result file (send --new-result or --brief records it): pass --file PATH",
			lane)
	}
	seen := LaneResult(path, true)
	where := ""
	if record.Truthy("coordinator_machine") && record.Truthy("machine_label") {
		where = " on " + pyjson.Str(record.Value("machine_label"))
	}
	line := textOf(seen.Value("line"))
	header := "in progress: no final RESULT: line yet"
	switch {
	case !seen.Truthy("exists"):
		header = "missing (not written yet)"
	case line != "":
		header = "complete: ends with " + pyjson.Quote(cut(line, 160))
	}
	fmt.Fprintf(stdout, "%s%s: %s\n", path, where, header)
	if route := RouteOf(record); route != nil {
		fmt.Fprintf(stdout, "route: %s\n", RouteText(record.Value("role"), route))
	}
	rows := splitLines(textOf(seen.Value("text")))
	if len(rows) > lines {
		fmt.Fprintf(stdout, "[... %d earlier lines; --lines N shows more]\n", len(rows)-lines)
		rows = lastN(rows, lines)
	}
	if len(rows) > 0 {
		fmt.Fprintln(stdout, strings.Join(rows, "\n"))
	}
	if line != "" {
		if sha := Digest(path); sha != "" {
			DeliveryRead(found, sha, line, path)
		}
	}
	return nil
}
