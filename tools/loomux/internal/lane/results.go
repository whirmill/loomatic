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

	"github.com/whirmill/loomatic/internal/jsonvalue"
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
func BeforeSend(marker *jsonvalue.Object, sha string) bool {
	return sha != "" && (jsonvalue.Eq(sha, marker.Value("at_send")) || jsonvalue.Eq(sha, marker.Value("answered")))
}

// LaneResult is the result file, here where the lane runs: its final RESULT: line (and text).
func LaneResult(path string, withText bool) *jsonvalue.Object {
	result := jsonvalue.NewObject("file", path, "exists", exists(path), "line", strOrNone(ResultLineOf(path)))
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
func RouteOf(record *jsonvalue.Object) *jsonvalue.Object {
	if route, ok := record.Value("route").(*jsonvalue.Object); ok {
		return route
	}
	legacy, ok := record.Value("fallback").(*jsonvalue.Object)
	if !ok {
		return nil
	}
	primary, ok := legacy.Value("primary").(*jsonvalue.Object)
	if !ok {
		primary = jsonvalue.NewObject()
	}
	reason := orDefault(legacy.Str("reason"), "?")
	if reason == "--fallback" {
		return jsonvalue.NewObject("index", 2, "of", 2, "skipped", []any{}, "by", reason)
	}
	return jsonvalue.NewObject("index", 2, "of", 2, "skipped",
		[]any{jsonvalue.NewObject("route", primary, "reason", reason)})
}

// RouteText is a record's route, as status and result say it.
func RouteText(role any, route *jsonvalue.Object) string {
	skipped := skippedOf(route)
	how := orDefault(route.Str("by"), "?")
	if len(skipped) > 0 {
		how = "skipped " + strings.Join(skipped, "; ")
	}
	if route.Value("same_vendor_fallback") == true {
		if len(skipped) == 0 && !route.Truthy("by") {
			how = sameVendorWhy // as the FALLBACK: line says it: nothing skipped before it
		} else {
			how += "; " + sameVendorWhy
		}
	}
	roleText := "?"
	if jsonvalue.Truthy(role) {
		roleText = jsonvalue.Str(role)
	}
	return fmt.Sprintf("FALLBACK of role %s: %s, %s", roleText, routeNumber(route), how)
}

// skippedOf are a recorded route's skips, each `kind / model / effort (why)`.
func skippedOf(route *jsonvalue.Object) []string {
	var parts []string
	for _, item := range objects(route.Value("skipped")) {
		var values []string
		if entry, ok := item.Value("route").(*jsonvalue.Object); ok {
			for _, key := range entry.Keys() {
				if value := entry.Value(key); jsonvalue.Truthy(value) {
					values = append(values, jsonvalue.Str(value))
				}
			}
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", orDefault(strings.Join(values, " / "), "?"),
			orDefault(item.Str("reason"), "?")))
	}
	return parts
}

// routeNumber is a recorded route's `route <index>/<of>` in its role's chain.
func routeNumber(route *jsonvalue.Object) string {
	index, of := "?", "?"
	if value, ok := route.Get("index"); ok {
		index = jsonvalue.Str(value)
	}
	if value, ok := route.Get("of"); ok {
		of = jsonvalue.Str(value)
	}
	return "route " + index + "/" + of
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

// ShowResult is `lane result`: the lane's result file read on its machine; noDeliver (an advisor's read, #470): a
// complete one is delivered to nobody (no record, cursor or usage-log write).
func ShowResult(lane, path string, lines int, noDeliver bool) error {
	record := UseLaneRecord(lane)
	var start *jsonvalue.Object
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
		where = " on " + jsonvalue.Str(record.Value("machine_label"))
	}
	line := textOf(seen.Value("line"))
	header := "in progress: no final RESULT: line yet"
	switch {
	case !seen.Truthy("exists"):
		header = "missing (not written yet)"
	case line != "":
		header = "complete: ends with " + jsonvalue.Quote(cut(line, 160))
	}
	fmt.Fprintf(stdout, "%s%s: %s\n", path, where, header)
	if route := RouteOf(record); route != nil {
		fmt.Fprintf(stdout, "route: %s\n", RecordedRouteText(record.Value("role"), route, PanelSeatOf(record)))
	}
	if sameVendorSeat(PanelSeatOf(record)) {
		fmt.Fprintln(stdout, "NOTE: "+sameVendorSeatNote)
	}
	rows := splitLines(textOf(seen.Value("text")))
	if len(rows) > lines {
		fmt.Fprintf(stdout, "[... %d earlier lines; --lines N shows more]\n", len(rows)-lines)
		rows = lastN(rows, lines)
	}
	if len(rows) > 0 {
		fmt.Fprintln(stdout, strings.Join(rows, "\n"))
	}
	if line != "" && !noDeliver {
		if sha := Digest(path); sha != "" {
			var told *jsonvalue.Object
			if currentResult(found, path, sha) { // never an older result's: the send's checkpoints are not its
				told = untoldCheckpoints(found)
			}
			DeliveryRead(found, sha, line, path, told)
		}
	}
	return nil
}

// untoldCheckpoints prints the checkpoints the caller was not told since the send, as a wait's result does
// ("Checkpoints since the send"), and is the counts its cursor takes with the result (#476: a later wait or watch never
// tells them again); nil for none, for an advisor lane, whose own told cursor counts them (#470), and for a caller with
// no cursor (DefaultCaller, a forwarded read's too): it could not keep them told, so it tells none.
func untoldCheckpoints(found *View) *jsonvalue.Object {
	spec, ok := found.Marker().Value("checkpoints").(*jsonvalue.Object)
	if !ok || spec.Len() == 0 || AdviseLane(found.Target) || found.Who == DefaultCaller {
		return nil
	}
	var counts *jsonvalue.Object
	func() {
		defer recoverLane()
		news := CheckpointNews(spec)
		if texts, _ := jsonvalue.List(news.Value("texts")); len(texts) > 0 {
			fmt.Fprintf(stdout, "Checkpoints since the send: %s.\n", CheckpointText(found.Target, texts))
			counts = merge(spec, jsonvalue.NewObject("log", orZero(news.Value("log")), "lines", orZero(news.Value("lines"))))
		}
	}()
	return counts
}

// currentResult is whether path, of digest sha, is the current send's result: the assignment's result file, written
// since that send (not BeforeSend).
func currentResult(found *View, path, sha string) bool {
	recorded := found.ResultPath()
	return recorded != "" && filepath.Clean(expandUser(path)) == filepath.Clean(expandUser(recorded)) &&
		!BeforeSend(found.Marker(), sha)
}
