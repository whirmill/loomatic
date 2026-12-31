package lane

// Structured quota sources (#514, #480 step 2): after a quota failure, the harness's own usage data says which limit is
// spent and when it resets, absolutely, so a marker holds its route exactly until the reset the source states, without
// depending on the text of the message. Codex: the rate_limits its session records (per window: used_percent,
// window_minutes, resets_at); agy: `agy usage --json` (per model group, a weekly and a 5-hour bucket: remaining_fraction,
// reset_time), whose group lists its models (`agy models` names each model ID's); Claude: the rate-limit record the
// managed status line helper writes for the lane (claudestatus, #542: five_hour and seven_day, used_percentage and
// resets_at). Pi's providers have none lane reads: docs/orchestration.md's known limits.
//
// A source that is not here (no session recorded, no rate_limits in it, agy not installed) or cannot be read (a bad
// file, a failed command, an unexpected shape, a model its groups do not list) leaves the message to step 1's
// templates: its listed reset, else held until cleared. A source read that contradicts the message (no spent limit, a
// spent limit already reset: stale) holds the route until cleared, loudly, with the message kept. Never a duration from
// the exhaustion, never a reset beyond the limit's own window, never early.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/claudestatus"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// sourceLimit is one limit a structured source says is spent: its class, the reset it states (epoch seconds) and what
// it is, in the source's terms.
type sourceLimit struct {
	Class string
	Until float64
	What  string
}

// quotaSource is what a harness's structured source says of a quota failure: Missing (why) when it has none here or it
// cannot be read (step 1's templates decide), Closed (why) when what it says contradicts the message (held until
// cleared), else its spent Limits (at least one). Shared are the other route keys the source proves share them (agy:
// the routing table's routes whose model its group lists). Observed is when what it says was true (epoch seconds; 0:
// unknown): agy's usage when it was read, Codex's snapshot when Codex recorded it (#529 review round 2).
type quotaSource struct {
	Name            string
	Missing, Closed string
	Limits          []sourceLimit
	Group           string
	Shared          []string
	Observed        float64
	// KeepMessage: the message's own limit stays beside the source's (Claude's record may predate the failure, #542):
	// the reset its template states, or its hold until cleared when no limit of its class is in the source.
	KeepMessage bool
}

// sourceSlackS is how far past its own window a stated reset may lie (the source's clock against this one's).
const sourceSlackS = 120.0

// sourceTimeout bounds each command a source runs (`agy usage --json`, `agy models`); a test's own: a short one.
var sourceTimeout = 30 * time.Second

// agyQuotaPath is the agy this machine runs (a test's own: its fake, never the machine's); exec.ErrNotFound for none.
var agyQuotaPath = func() (string, error) { return exec.LookPath("agy") }

// agyQuotaRun runs `agy <args>` here for its standard output; exec.ErrNotFound when agy is not on PATH.
func agyQuotaRun(args ...string) ([]byte, error) {
	path, err := agyQuotaPath()
	if err != nil {
		return nil, exec.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(context.Background(), sourceTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, path, args...)
	// Its own process group, killed whole on the timeout, and never waited past it for a child that keeps its output
	// (#529 review, S1; as cloneGit).
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = 5 * time.Second
	var stdout bytes.Buffer
	command.Stdout = &stdout
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("timed out after %s", sourceTimeout)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// codexHome is Codex's home here: CODEX_HOME, else ~/.codex (Codex's own rule).
func codexHome() string {
	if home := os.Getenv("CODEX_HOME"); home != "" {
		return home
	}
	return filepath.Join(shared.Home(), ".codex")
}

// readQuotaSource is what kind's structured source says of a quota failure of the lane (record: its start record) on
// model, at at. Only a lane of this machine has one here: a lane on another machine is read there (its forwarded wait).
func readQuotaSource(lane string, record *jsonvalue.Object, kind, model string, at float64) quotaSource {
	switch kind {
	case "codex":
		source := quotaSource{Name: "Codex's rate_limits"}
		if record == nil || record.Len() == 0 || record.Truthy("machine") {
			source.Missing = "no start record of this lane here"
			return source
		}
		session := HookSessionOf(readJSON(StatePath(lane, ".session")), record)
		if session == "" {
			source.Missing = "no session of this lane's Codex recorded (the lane session hook)"
			return source
		}
		return codexSource(source, session, at)
	case "agy":
		source := quotaSource{Name: "agy usage --json"}
		if record != nil && record.Truthy("machine") {
			source.Missing = "the lane runs on another machine"
			return source
		}
		return agySource(source, model, RouteKey(kind, model), at)
	case "pi":
		route := PiRouteOf(model)
		if route == nil || strings.ToLower(route.Provider) != AgyACPProvider {
			return piSource(quotaSource{Name: "Pi's failure record"}, lane, record, at) // #644
		}
		// pi-agy-acp (#648): the same agy, the same login and its buckets.
		source := quotaSource{Name: "agy usage --json"}
		if record != nil && record.Truthy("machine") {
			source.Missing = "the lane runs on another machine"
			return source
		}
		return agySource(source, route.Model, RouteKey(kind, model), at)
	case "claude":
		source := quotaSource{Name: "Claude's status line record", KeepMessage: true}
		if record == nil || record.Len() == 0 || record.Truthy("machine") {
			source.Missing = "no start record of this lane here"
			return source
		}
		return claudeSource(source, lane, record, at)
	}
	return quotaSource{Missing: "no structured source of " + kind + " (docs/orchestration.md, known limits)"}
}

var codexSessionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// codexSource reads the rate_limits the session's own file last recorded.
func codexSource(source quotaSource, session string, at float64) quotaSource {
	if !codexSessionID.MatchString(session) {
		source.Missing = "its recorded session is no Codex session ID"
		return source
	}
	found, err := filepath.Glob(filepath.Join(globEscape(filepath.Join(codexHome(), "sessions")), "*", "*", "*",
		"rollout-*-"+session+".jsonl"))
	switch {
	case err != nil || len(found) == 0:
		source.Missing = "no session file of its session " + session
		return source
	case len(found) > 1:
		source.Missing = "more than one session file of its session " + session
		return source
	}
	snapshot, stamp, why := lastRateLimits(found[0], session)
	if why != "" {
		source.Missing = why
		return source
	}
	if moment, err := time.Parse(time.RFC3339Nano, stamp); err == nil { // none: what it says lifts no hold (liftedHolds)
		source.Observed = float64(moment.UnixNano()) / 1e9
	}
	if snapshot == nil {
		source.Missing = "its session records no rate_limits (a seat without them)"
		return source
	}
	var seen []string
	var limits []sourceLimit // the source's limits only once the whole snapshot is consistent (#529 review, B1)
	for _, name := range []string{"primary", "secondary"} {
		value, present := snapshot.Get(name)
		if !present || value == nil {
			continue
		}
		window, ok := value.(*jsonvalue.Object)
		used, usedOK := jsonvalue.Float(window.Value("used_percent"))
		minutes, minutesOK := jsonvalue.Float(window.Value("window_minutes"))
		reset, resetOK := jsonvalue.Float(window.Value("resets_at"))
		if !ok || !usedOK || !minutesOK || !resetOK || minutes <= 0 {
			source.Missing = "its rate_limits " + name + " has no used_percent, window_minutes and resets_at"
			return source
		}
		seen = append(seen, fmt.Sprintf("%s %s-min window %s%%", name, jsonvalue.FormatG(minutes),
			jsonvalue.FormatG(used)))
		if used < 100 {
			continue
		}
		if reset <= at {
			seen[len(seen)-1] += " (already reset)"
			continue
		}
		if reset-at > minutes*60+sourceSlackS {
			source.Closed = fmt.Sprintf("its %s window states a reset beyond its own %s-min window (inconsistent)", name,
				jsonvalue.FormatG(minutes))
			return source
		}
		limits = append(limits, sourceLimit{windowClass(minutes * 60), reset,
			fmt.Sprintf("%s %s-min window at %s%%", name, jsonvalue.FormatG(minutes), jsonvalue.FormatG(used))})
	}
	if len(seen) == 0 {
		source.Missing = "its rate_limits names no window"
		return source
	}
	source.Limits = limits
	if len(limits) == 0 {
		source.Closed = fmt.Sprintf("its latest rate_limits (%s) shows no spent window: %s (stale, or inconsistent with "+
			"the message)", stamp, strings.Join(seen, ", "))
	}
	return source
}

// lastRateLimits is the latest rate_limits object the session file records and that line's timestamp (nil: none);
// why it cannot be read otherwise. Its first record is the session's own (session_meta with this ID).
func lastRateLimits(path, session string) (*jsonvalue.Object, string, string) {
	file, err := os.Open(path)
	if err != nil {
		return nil, "", "its session file cannot be read: " + osErrorText(err)
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 1<<16)
	var latest *jsonvalue.Object
	stamp, first := "", true
	for {
		line, err := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			if first {
				first = false
				meta, _ := jsonvalue.Decode(line)
				object, _ := meta.(*jsonvalue.Object)
				if object == nil || !jsonvalue.Eq(object.Value("type"), "session_meta") ||
					!jsonvalue.Eq(jsonvalue.Get(object.Value("payload"), "id"), session) {
					return nil, "", "its session file does not begin with its session's session_meta"
				}
			} else if bytes.Contains(line, []byte(`"rate_limits"`)) {
				value, decodeErr := jsonvalue.Decode(line) // a line being written is not one yet: the latest whole one counts
				if object, ok := value.(*jsonvalue.Object); ok && decodeErr == nil {
					limits, ok := jsonvalue.Get(object.Value("payload"), "rate_limits").(*jsonvalue.Object)
					if ok && jsonvalue.Eq(object.Value("type"), "event_msg") &&
						jsonvalue.Eq(jsonvalue.Get(object.Value("payload"), "type"), "token_count") {
						latest, stamp = limits, jsonvalue.Str(object.Value("timestamp"))
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", "its session file cannot be read: " + osErrorText(err)
		}
	}
	if first { // an empty file: not its session's either (#529 review, N3)
		return nil, "", "its session file does not begin with its session's session_meta"
	}
	return latest, stamp, ""
}

// windowClass is a limit's class by its window: a day at most a window, a week at most weekly, else monthly.
func windowClass(seconds float64) string {
	switch {
	case seconds <= 86_400:
		return Window
	case seconds <= 7*86_400:
		return Weekly
	}
	return Monthly
}

// agyWindows are agy's bucket windows: their class and length.
var agyWindows = map[string]struct {
	Class   string
	Seconds float64
}{"5h": {Window, 5 * 3_600}, "weekly": {Weekly, 7 * 86_400}}

var (
	agyGroupModels = regexp.MustCompile(`^Models within this group: (.+)$`)
	agyModelRow    = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\t(.+)$`)
	agyEffort      = regexp.MustCompile(`^(.+) \((?:Low|Medium|High|XHigh)\)$`) // agy models' efforts
)

// agyBucket is one of agy's usage buckets.
type agyBucket struct {
	ID, Window string
	Remaining  float64
	Reset      *time.Time
}

// agyGroup is one of agy's model groups: its name, the models its description lists, its buckets.
type agyGroup struct {
	Name    string
	Models  []string
	Buckets []agyBucket
}

// agySource reads `agy usage --json` and `agy models`: model's group (model: an agy model ID), and its buckets spent;
// self is the failed route's key.
func agySource(source quotaSource, model, self string, at float64) quotaSource {
	if model == "" {
		source.Missing = "the lane recorded no --model, so no group of agy's can be told"
		return source
	}
	out, err := agyQuotaRun("usage", "--json")
	if errors.Is(err, exec.ErrNotFound) {
		source.Missing = "agy is not on PATH here"
		return source
	}
	if err != nil {
		source.Missing = "agy usage --json failed: " + errText(err)
		return source
	}
	groups, why := agyGroups(out)
	if why != "" {
		source.Missing = "agy usage --json " + why
		return source
	}
	listing, err := agyQuotaRun("models")
	if err != nil {
		source.Missing = "agy models failed: " + errText(err)
		return source
	}
	names := agyModelNames(listing)
	group, why := agyGroupOf(groups, names, model)
	if why != "" {
		source.Missing = why
		return source
	}
	source.Group, source.Observed = group.Name, at
	// The group's routes share what it says, a hold until cleared too (#529 review, S2).
	source.Shared = agySharedRoutes(groups, group, names, self)
	var seen []string
	var limits []sourceLimit // the source's limits only once every bucket of the group is consistent (B1)
	for _, bucket := range group.Buckets {
		seen = append(seen, fmt.Sprintf("%s %s%% remaining", bucket.ID,
			jsonvalue.FormatG(jsonvalue.Round(bucket.Remaining*100, 2))))
		if bucket.Remaining > 0 {
			continue
		}
		window, known := agyWindows[bucket.Window]
		if !known || bucket.Reset == nil {
			source.Closed = fmt.Sprintf("its spent bucket %s states no reset in a known window (%s)", bucket.ID,
				jsonvalue.Quote(bucket.Window))
			return source
		}
		reset := float64(bucket.Reset.UnixNano()) / 1e9
		if reset <= at {
			seen[len(seen)-1] += " (already reset)"
			continue
		}
		if reset-at > window.Seconds+sourceSlackS {
			source.Closed = fmt.Sprintf("its spent bucket %s states a reset beyond its own %s window (inconsistent)",
				bucket.ID, bucket.Window)
			return source
		}
		limits = append(limits, sourceLimit{window.Class, reset,
			fmt.Sprintf("%s, bucket %s (%s) spent", group.Name, bucket.ID, bucket.Window)})
	}
	if len(limits) == 0 {
		source.Closed = fmt.Sprintf("it shows no spent bucket of %s: %s (stale, or inconsistent with the message)",
			jsonvalue.Quote(group.Name), strings.Join(seen, ", "))
		return source
	}
	source.Limits = limits
	return source
}

// agyGroups are the groups `agy usage --json` reports; why its output cannot be read otherwise.
func agyGroups(out []byte) ([]agyGroup, string) {
	value, err := jsonvalue.Decode(bytes.TrimSpace(out))
	data, ok := value.(*jsonvalue.Object)
	if err != nil || !ok {
		return nil, "printed no JSON object"
	}
	if !jsonvalue.Eq(data.Value("status"), "SUCCESS") || !jsonvalue.Eq(jsonvalue.Get(data.Value("command"), "name"),
		"usage") {
		return nil, "reported no successful usage command"
	}
	items, listed := jsonvalue.List(jsonvalue.Get(jsonvalue.Get(data.Value("command"), "data"), "groups"))
	if !listed || len(items) == 0 {
		return nil, "lists no groups"
	}
	var groups []agyGroup
	for _, item := range items {
		object, ok := item.(*jsonvalue.Object)
		if !ok || !isString(object.Value("name")) {
			return nil, "has a group without a name"
		}
		group := agyGroup{Name: object.Str("name")}
		if found := agyGroupModels.FindStringSubmatch(object.Str("description")); found != nil {
			group.Models = strings.Split(found[1], ", ")
		}
		buckets, listed := jsonvalue.List(object.Value("buckets"))
		if !listed || len(buckets) == 0 {
			return nil, "has a group without buckets: " + jsonvalue.Quote(group.Name)
		}
		for _, entry := range buckets {
			bucket, ok := entry.(*jsonvalue.Object)
			remaining, numeric := jsonvalue.Float(jsonvalue.Get(entry, "remaining_fraction"))
			if !ok || !numeric || !isString(bucket.Value("id")) || !isString(bucket.Value("window")) {
				return nil, "has a bucket without id, window and remaining_fraction in " + jsonvalue.Quote(group.Name)
			}
			read := agyBucket{ID: bucket.Str("id"), Window: bucket.Str("window"), Remaining: remaining}
			switch reset := bucket.Value("reset_time").(type) {
			case nil:
			case string:
				moment, err := time.Parse(time.RFC3339, reset)
				if err != nil {
					return nil, "has a bucket whose reset_time is no RFC 3339 time: " + jsonvalue.Quote(read.ID)
				}
				read.Reset = &moment
			default:
				return nil, "has a bucket whose reset_time is no time: " + jsonvalue.Quote(read.ID)
			}
			group.Buckets = append(group.Buckets, read)
		}
		groups = append(groups, group)
	}
	return groups, ""
}

// agyModelNames is `agy models`'s table: each model ID's display name.
func agyModelNames(listing []byte) map[string]string {
	names := map[string]string{}
	for _, line := range strings.Split(string(listing), "\n") {
		if found := agyModelRow.FindStringSubmatch(strings.TrimRight(line, "\r")); found != nil {
			names[found[1]] = found[2]
		}
	}
	return names
}

// agyGroupOf is the one group whose description lists model's display name (as `agy models` names it, or without its
// effort in parentheses); why none can be told otherwise.
func agyGroupOf(groups []agyGroup, names map[string]string, model string) (agyGroup, string) {
	display, known := names[model]
	if !known {
		return agyGroup{}, "agy models does not list " + jsonvalue.Quote(model)
	}
	var matched []agyGroup
	for _, group := range groups {
		if agyListed(group, display) {
			matched = append(matched, group)
		}
	}
	if len(matched) != 1 {
		return agyGroup{}, fmt.Sprintf("%d groups of agy usage list %s (%s): its group cannot be told", len(matched),
			jsonvalue.Quote(model), jsonvalue.Quote(display))
	}
	return matched[0], ""
}

// agyListed is whether the group's description lists this display name, as it is or without its effort.
func agyListed(group agyGroup, display string) bool {
	candidates := []string{display}
	if found := agyEffort.FindStringSubmatch(display); found != nil {
		candidates = append(candidates, found[1])
	}
	for _, listed := range group.Models {
		for _, candidate := range candidates {
			if listed == candidate {
				return true
			}
		}
	}
	return false
}

// agySharedRoutes are the routing table's other routes on agy whose model the same group alone lists (they share its
// buckets: agy's own description says so of a group's models), as route keys: agy routes and pi-agy-acp's
// (`pi` on `agy-acp/<model>`, #648: the same agy and login); self is the failed route's key; none when the table
// cannot be read.
func agySharedRoutes(groups []agyGroup, group agyGroup, names map[string]string, self string) []string {
	chains, err := LoadTable(TablePath())
	if err != nil {
		return nil
	}
	seen := map[string]bool{self: true}
	var keys []string
	for _, role := range chains.Known() {
		for _, route := range chains.Get(role) {
			model := agyModelOf(route)
			key := RouteKey(route.Kind, route.Model)
			if model == "" || seen[key] {
				continue
			}
			seen[key] = true
			if other, why := agyGroupOf(groups, names, model); why == "" && other.Name == group.Name {
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	return keys
}

// agyModelOf is the agy model ID a route runs on: an agy route's model, a pi-agy-acp route's (`agy-acp/<model>`);
// "" for any other route or none.
func agyModelOf(route Route) string {
	switch route.Kind {
	case "agy":
		return route.Model
	case "pi":
		if pi := PiRouteOf(route.Model); pi != nil && strings.ToLower(pi.Provider) == AgyACPProvider {
			return pi.Model
		}
	}
	return ""
}

// claudeWindows are the rate-limit windows of Claude Code's status line (rate_limits.<name>): their class and length.
var claudeWindows = map[string]struct {
	Class   string
	Seconds float64
}{"five_hour": {Window, 5 * 3_600}, "seven_day": {Weekly, 7 * 86_400}}

// claudeSource reads the rate-limit record the managed status line helper wrote for the lane's own Claude Code
// (claudestatus, #542): each window at used_percentage 100 or more is a spent limit until its resets_at. Claude Code
// runs its status line at each answer, so the record may be of a moment before the failure: a record of another start
// of the lane (its generation), dated after now, or showing no spent window leaves the message to the templates
// (Missing: stale), and the message's own limit stays beside it (KeepMessage). A window without a numeric
// used_percentage and resets_at voids the whole record (Missing); a spent window without a reset, or whose reset lies
// beyond its own length from when it was recorded, contradicts it (Closed: held until cleared).
func claudeSource(source quotaSource, lane string, record *jsonvalue.Object, at float64) quotaSource {
	data := readJSON(StatePath(lane, claudestatus.Suffix))
	switch {
	case data == nil:
		source.Missing = "no status line record of this lane's Claude Code (the managed status line helper)"
		return source
	case !jsonvalue.Eq(data.Value("v"), 1):
		source.Missing = "its status line record is of an unknown version"
		return source
	case !jsonvalue.Eq(data.Value("generation"), record.Value("generation")):
		source.Missing = "its status line record is of another start of this lane (stale)"
		return source
	}
	observed, ok := jsonvalue.Float(data.Value("at"))
	if !ok || observed <= 0 {
		source.Missing = "its status line record has no time"
		return source
	}
	if observed > at+sourceSlackS {
		source.Missing = "its status line record is dated after now (stale)"
		return source
	}
	source.Observed = observed
	var seen []string
	var limits []sourceLimit // the record's limits only once all of it is consistent (as Codex's, #529 review, B1)
	// The record counts only whole (#529 review B1, #609 review): one window that cannot be read voids the others'
	// resets (Missing), and a spent one without a reset, or with one beyond its own length, holds (Closed); the first
	// such Closed wins over any Missing, never only the other window's shorter reset.
	missing, closed := "", ""
	for _, name := range claudestatus.Windows {
		value, present := data.Get(name)
		if !present {
			continue
		}
		_, ok := value.(*jsonvalue.Object)
		reset, resetOK := jsonvalue.Float(jsonvalue.Get(value, "resets_at"))
		used, usedOK := jsonvalue.Float(jsonvalue.Get(value, "used_percentage"))
		resetOK = resetOK && reset > 0
		length := claudeWindows[name]
		switch {
		case ok && usedOK && used >= 100 && !resetOK:
			if closed == "" {
				closed = "its status line record's " + name + " is spent but states no reset"
			}
			continue
		case !ok || !usedOK || !resetOK:
			if missing == "" {
				missing = "its status line record's " + name + " has no numeric used_percentage and resets_at"
			}
			continue
		}
		seen = append(seen, fmt.Sprintf("%s %s%%", name, jsonvalue.FormatG(used)))
		if used < 100 {
			continue
		}
		if reset <= at {
			seen[len(seen)-1] += " (already reset)"
			continue
		}
		if reset-observed > length.Seconds+sourceSlackS {
			if closed == "" {
				closed = fmt.Sprintf("its status line record's %s states a reset beyond its own window (inconsistent)",
					name)
			}
			continue
		}
		limits = append(limits, sourceLimit{length.Class, reset, fmt.Sprintf("%s at %s%%", name, jsonvalue.FormatG(used))})
	}
	switch {
	case closed != "":
		source.Closed = closed
		return source
	case missing != "":
		source.Missing = missing
		return source
	}
	if len(seen) == 0 {
		source.Missing = "its status line record names no rate-limit window"
		return source
	}
	if len(limits) == 0 {
		source.Missing = fmt.Sprintf("its status line record shows no spent window: %s (stale: recorded before the "+
			"failure)", strings.Join(seen, ", "))
		return source
	}
	source.Limits = limits
	return source
}
