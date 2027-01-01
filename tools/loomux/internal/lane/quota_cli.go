package lane

// Quota recovery, the markers a wait, a watch or a start sets, and `lane quota` (quota.py).

import (
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// chainLength is how many routes the role's chain holds (0: none); why not when the table cannot be read.
func chainLength(role string) (int, string) {
	chains, err := LoadTable(TablePath())
	if err != nil {
		return 0, errText(err)
	}
	return len(chains.Get(role)), ""
}

// fallbackLeft is the same-vendor fallback routes (1-based) before the route (1-based index) a review ran on, which
// its own walk deferred and `lane reroute` walks back to (#415); "" for none.
func fallbackLeft(role string, record *jsonvalue.Object, index int) string {
	authors := textList(record.Value("authors"))
	if len(authors) == 0 {
		return ""
	}
	chains, err := LoadTable(TablePath())
	if err != nil {
		return ""
	}
	var numbers []string
	for _, entry := range deferredBefore(chains.Get(role), authors, index) {
		numbers = append(numbers, fmt.Sprint(entry+1))
	}
	if len(numbers) == 0 {
		return ""
	}
	if len(numbers) == 1 {
		return "route " + numbers[0]
	}
	return "routes " + strings.Join(numbers, ", ")
}

// unrouted is a coordinator- or advise-class role with no route here (it starts on explicit --kind, --model and
// --effort).
func unrouted(role string) bool {
	path := TablePath()
	if !isFile(path) {
		return ExplicitOnly(DefaultClasses[role])
	}
	chains, err := LoadTable(path)
	if err != nil {
		return false
	}
	class, _ := chains.ClassOf(role)
	return ExplicitOnly(class) && !chains.Has(role)
}

// recordedMachine is the saved machine a lane of another machine runs on, by its pointer there or its own record here
// (a start forwarded in); "" for a lane its coordinator's own machine runs.
func recordedMachine(record *jsonvalue.Object) string {
	machine := record.Str("machine")
	if machine == "" && record.Truthy("coordinator_machine") {
		machine = record.Str("machine_label")
	}
	return machine
}

// Recovery is the one command that restarts a failed lane on its role's chain (`lane reroute`), with what it does.
func Recovery(lane string, record *jsonvalue.Object) string {
	role := record.Str("role")
	manual := "Never restarted automatically: close it and start the work on another route yourself, or wait for " +
		"the reset."
	if seat := PanelSeatOf(record); seat != nil {
		vendor := orDefault(seat.Str("vendor"), "?")
		where := ""
		if machine := recordedMachine(record); machine != "" {
			where = fmt.Sprintf(", on %s, its own machine", machine) // its exact recorded target (#686)
		}
		return fmt.Sprintf(" %s is a panel seat of vendor %s. Recovery, never automatic: %s reroute %s (it closes %s and "+
			"starts it again as a seat of vendor %s on that vendor's next subscription route of role %s%s; with none left "+
			"it is refused before the close), or %s, or wait for the reset.", lane, vendor, Tool, lane, lane, vendor,
			orDefault(role, "?"), where, panelRestart(seat))
	}
	if role == "" {
		return fmt.Sprintf(" %s was started without --role: no route chain applies to it. %s", lane, manual)
	}
	if unrouted(role) {
		return fmt.Sprintf(" Role %s has no route ([roles.%s]) in %s: %s was started on explicit --kind, --model and "+
			"--effort, so no route chain applies to it. %s", role, role, TablePath(), lane, manual)
	}
	length, unreadable := chainLength(role)
	taken := RouteOf(record)
	index := 1
	if taken != nil {
		if number, ok := jsonvalue.Int(taken.Value("index")); ok {
			if _, isBool := taken.Value("index").(bool); !isBool {
				index = int(number)
			}
		}
	}
	if unreadable == "" && length == 0 {
		return fmt.Sprintf(" Role %s has no route ([roles.%s]) in %s any more, so no chain can restart %s: close it and "+
			"start the work again on explicit --kind, --model and --effort, or once [[roles.%s.routes]] is back in the "+
			"table; or wait for the reset. Never restarted automatically.", role, role, TablePath(), lane, role)
	}
	if unreadable == "" && length == 1 {
		return fmt.Sprintf(" Role %s declares one route in %s (no fallback in [[roles.%s.routes]]). %s", role,
			TablePath(), role, manual)
	}
	of, ofKnown := length, unreadable == ""
	if !ofKnown && taken != nil {
		if number, ok := jsonvalue.Int(taken.Value("of")); ok {
			of, ofKnown = int(number), true
		}
	}
	left := ""
	if ofKnown {
		left = fallbackLeft(role, record, index)
	}
	if ofKnown && index >= of && left == "" {
		when := ""
		if unreadable != "" {
			when = " when it started (the routing table cannot be read here)"
		}
		return fmt.Sprintf(" %s ran on route %d/%d, the last of role %s's chain%s: there is no further one. %s", lane,
			index, of, role, when, manual)
	}
	note := ""
	if unreadable != "" {
		note = fmt.Sprintf(" The routing table cannot be read here, so a restart by --role would be refused until it "+
			"is fixed (%s); %s route %s checks it.", unreadable, Tool, role)
	}
	start := []string{Tool, "start", lane, "--role", role, "--cwd", orDefault(record.Str("cwd"), "<cwd>")}
	if authors := textList(record.Value("authors")); len(authors) > 0 {
		start = append(start, "--author", strings.Join(authors, ","))
	}
	if record.Truthy("branch") {
		start = append(start, "--wt-branch", jsonvalue.Str(record.Value("branch")))
	}
	if machine := recordedMachine(record); machine != "" {
		start = append(start, "--machine", machine)
	}
	send := fmt.Sprintf("has no brief to resend (none from %s brief): send its prompt again yourself", Tool)
	if record.Truthy("brief") && record.Truthy("brief_result") {
		send = fmt.Sprintf("resends its existing brief (%s, result %s)", jsonvalue.Str(record.Value("brief")),
			jsonvalue.Str(record.Value("brief_result")))
	}
	walk := fmt.Sprintf("walking the chain from route %d on", index+1)
	switch {
	case left != "" && index >= of:
		walk = fmt.Sprintf("walking back to %s, the same-vendor fallback its walk deferred", left)
	case left != "":
		walk += fmt.Sprintf(", with %s, the same-vendor fallback its walk deferred, before any metered route", left)
	}
	return fmt.Sprintf("%s Recovery, never automatic: %s reroute %s (it closes %s, runs %s %s, and %s).", note, Tool,
		lane, lane, shared.Join(start), walk, send)
}

// QuotaOnFailure is a wait or watch told that lane failed with detail: the route's marker when that error is a quota
// error of its harness. (text added to the outcome, fields for its event)
func QuotaOnFailure(lane string, detail any, via string) (string, *jsonvalue.Object) {
	record := StartRecord(lane)
	text, ok := detail.(string)
	if !ok {
		return "", jsonvalue.NewObject()
	}
	source := SourceOf(namedRecord(record, lane), text)
	if source == "" {
		return "", jsonvalue.NewObject()
	}
	kind := jsonvalue.Str(record.Value("kind"))
	found := piTyped(lane, kind, Classify(kind, source, text)) // a Pi failure's typed class first (#644)
	if found == nil || found.Class == Throttle {
		return "", jsonvalue.NewObject()
	}
	model := textOf(record.Value("model"))
	if kind == "pi" && !record.Truthy("model") {
		return fmt.Sprintf(" QUOTA: %s reports %s; no marker set: the lane recorded no --model, so no route of a role "+
				"names it (%s quota mark <role|key> sets one by hand).", kind, found.Label, Tool) + Recovery(lane, record),
			jsonvalue.NewObject("quota", jsonvalue.NewObject("key", nil, "error", "no model recorded"))
	}
	at := now()
	limits, reading := quotaLimits(lane, record, kind, model, found, text, at)
	key := RouteKey(kind, model)
	class := latestClass(limits)
	fields := []any{"source", via, "origin", found.Source, "cls", class, "lane", lane, "machine",
		record.Value("machine"), "line", cut(text, 1000), "structured", sourceField(reading)}
	data, how, err := WriteLimits(kind, model, limits, at, fields...)
	if err != nil {
		return fmt.Sprintf(" QUOTA: %s reports %s, but its marker could not be written (%s): set it with %s quota "+
				"mark %s.", key, found.Label, osErrorText(err), Tool, key) + Recovery(lane, record),
			jsonvalue.NewObject("quota", jsonvalue.NewObject("key", key, "error", osErrorText(err)))
	}
	until := markerUntil(data) // its other limits' resets included (WriteLimits)
	then := "until then"
	var untilValue any
	if until == nil {
		then = "until it is cleared"
	} else {
		untilValue = jsonvalue.Round(*until, 3)
	}
	event := jsonvalue.NewObject("key", key, "until", untilValue, "how", how, "class", class, "origin",
		found.Source)
	shared := shareLimits(key, reading, limits, at, fields...)
	if state := jsonvalue.Get(sourceField(reading), "state"); state == "read" || state == "closed" {
		event.Set("structured", reading.Name)
	}
	if len(reading.Shared) > 0 {
		event.Set("shared", stringsAny(reading.Shared))
	}
	return fmt.Sprintf(" QUOTA: %s reports %s; marker set until %s (%s, from its %s error): a %s start --role skips "+
			"that route in its role's chain %s (%s quota clear %s lifts it).%s", key, found.Label,
			UntilText(untilOrNil(until), &at), how, found.Source, Tool, then, Tool, key, shared) + Recovery(lane, record),
		jsonvalue.NewObject("quota", event)
}

// quotaLimits are the limits a quota failure of the lane (record: its start record) records on its route, and the
// structured source read: each spent limit its harness's structured source states, with that reset (#514); held until
// cleared when what the source says contradicts the message (stale or inconsistent: fail closed, the message kept);
// without a source here, or one that cannot be read, the reset its message states in a listed template (step 1), else
// held until cleared.
func quotaLimits(lane string, record *jsonvalue.Object, kind, model string, found *QuotaMatch, text string,
	at float64) ([]*jsonvalue.Object, quotaSource) {
	message := QuotaLine(kind, found.Source, text)
	source := readQuotaSource(lane, record, kind, model, at)
	if source.Closed != "" { // before any limit it read (#529 review, B1): its own class, never a window's (B2)
		return []*jsonvalue.Object{observed(quotaLimit(SourceHold, nil, "held until cleared: "+source.Name+": "+
			source.Closed, message, at).Set("source", source.Name), source)}, source
	}
	until, how := Expiry(kind, found.Source, text, at, found.Class)
	if source.Missing == "" && len(source.Limits) > 0 {
		var limits []*jsonvalue.Object
		covered := false
		for _, spent := range source.Limits {
			spentUntil := spent.Until
			limits = append(limits, observed(quotaLimit(spent.Class, &spentUntil, "the reset "+source.Name+" states: "+
				spent.What, "", at).Set("source", source.Name), source))
			covered = covered || spent.Class == found.Class
		}
		// A source that may predate the failure (Claude's record) never cuts short the reset its message states, nor
		// drops the message's own limit when it shows none of its class (#542): the later of the two holds.
		if source.KeepMessage && (until != nil || !covered) {
			limits = append(limits, quotaLimit(found.Class, until, how, message, at))
		}
		return limits, source
	}
	return []*jsonvalue.Object{quotaLimit(found.Class, until, how, message, at)}, source
}

// observed is the limit with when its source's reading was true (none when unknown).
func observed(limit *jsonvalue.Object, source quotaSource) *jsonvalue.Object {
	if source.Observed > 0 {
		limit.Set("observed", jsonvalue.Round(source.Observed, 3))
	}
	return limit
}

// latestClass is the class of the limit that holds longest among these (the message's own class for its one limit).
func latestClass(limits []*jsonvalue.Object) string {
	latest := limits[0]
	for _, limit := range limits[1:] {
		if !later(latest, limit) {
			latest = limit
		}
	}
	return jsonvalue.Str(latest.Value("cls"))
}

// sourceField is what a marker records of its structured source: its name and whether it gave the limits, contradicted
// the message (closed) or was not there or not readable (missing, its templates decided); nil for a harness without one.
func sourceField(source quotaSource) any {
	switch {
	case source.Name == "":
		return nil
	case source.Closed != "":
		return jsonvalue.NewObject("name", source.Name, "state", "closed", "why", source.Closed)
	case source.Missing == "" && len(source.Limits) > 0:
		return jsonvalue.NewObject("name", source.Name, "state", "read")
	}
	return jsonvalue.NewObject("name", source.Name, "state", "missing", "why", source.Missing)
}

// shareLimits records the same limits on the routes the source proves share them (agy: its group's routes in the
// routing table), each merged with its own marker; the text that says so ("" for none).
func shareLimits(key string, source quotaSource, limits []*jsonvalue.Object, at float64, fields ...any) string {
	if len(source.Shared) == 0 {
		return ""
	}
	var set, failed []string
	for _, other := range source.Shared {
		kind, model, err := SplitKey(other)
		if err == nil {
			var copies []*jsonvalue.Object
			for _, limit := range limits {
				copies = append(copies, limit.Copy())
			}
			_, _, err = WriteLimits(kind, model, copies, at, append(append([]any{}, fields...), "shared_from", key)...)
		}
		if err != nil {
			failed = append(failed, other+" ("+errText(err)+")")
			continue
		}
		set = append(set, other)
	}
	text := fmt.Sprintf(" Its group %s shares these limits (%s lists their models in it): the same marker is set on %s.",
		jsonvalue.Quote(source.Group), source.Name, strings.Join(set, ", "))
	if len(set) == 0 {
		text = ""
	}
	if len(failed) > 0 {
		text += fmt.Sprintf(" Not written on %s: set them with %s quota mark.", strings.Join(failed, ", "), Tool)
	}
	return text
}

// markerUntil is a marker's until (nil: until cleared).
func markerUntil(data *jsonvalue.Object) *float64 {
	if value := data.Value("until"); value != nil {
		number := floatOf(value)
		return &number
	}
	return nil
}

func untilOrNil(until *float64) any {
	if until == nil {
		return nil
	}
	return *until
}

// QuotaOnStartup is a start's harness that came up on detail: its route's marker when that is a quota error; the
// skip a chain walk records, "" for any other error.
func QuotaOnStartup(lane, kind, model, backend, detail, machine string) string {
	record := jsonvalue.NewObject("kind", kind)
	if backend != "" {
		record.Set("backend", backend)
	}
	if start := StartRecord(lane); start != nil {
		record = namedRecord(record.Set("generation", start.Value("generation")), lane) // its failure record's (#644)
	}
	source := SourceOf(record, detail)
	if source == "" {
		return ""
	}
	found := piTyped(lane, kind, Classify(kind, source, detail)) // a Pi failure's typed class first (#644)
	if found == nil || found.Class == Throttle {
		return ""
	}
	line := cut(collapseSpaces(detail), 200)
	if kind == "pi" && model == "" {
		return fmt.Sprintf("startup quota error: %s reports %s (%s); no marker set: no --model recorded", kind,
			found.Label, line)
	}
	at := now()
	limits, reading := quotaLimits(lane, StartRecord(lane), kind, model, found, detail, at)
	key := RouteKey(kind, model)
	fields := []any{"source", "start", "origin", found.Source, "cls", latestClass(limits), "lane", lane, "machine",
		strOrNone(machine), "line", cut(detail, 1000), "structured", sourceField(reading)}
	data, how, err := WriteLimits(kind, model, limits, at, fields...)
	if err != nil {
		return fmt.Sprintf("startup quota error: %s reports %s (%s); its marker could not be written (%s): set it with "+
			"%s quota mark %s", key, found.Label, line, osErrorText(err), Tool, key)
	}
	until := markerUntil(data)
	return fmt.Sprintf("startup quota error: %s reports %s (%s); marker set until %s (%s; %s quota clear %s lifts it)%s",
		key, found.Label, line, UntilText(untilOrNil(until), &at), how, Tool, key, shareLimits(key, reading, limits, at,
			fields...))
}

// TargetKey is `quota mark|clear <role|key>`: a role's primary route (a role the table declares; an undeclared
// explicit-only anchor has none; a role is never named like a harness), else a route key.
func TargetKey(target string) (string, string, error) {
	path := TablePath()
	_, harness := Access[target]
	if RoleName.MatchString(target) && !harness && (contains(Roles, target) || isFile(path)) {
		chains, err := LoadTable(path)
		if err != nil {
			return "", "", err
		}
		if _, known := chains.Declared(target); known {
			chain := chains.Get(target)
			if len(chain) == 0 {
				return "", "", Fail("%s has no [roles.%s]", path, target)
			}
			return chain[0].Kind, chain[0].Model, nil
		}
	}
	kind, model, err := SplitKey(target)
	if err != nil {
		return "", "", err
	}
	if kind == "pi" && model == "" {
		return "", "", Fail("a pi key names its model: pi/<provider>/<model>")
	}
	return kind, model, nil
}

// QuotaArgs are `lane quota`'s arguments.
type QuotaArgs struct {
	Action, Target string
	Hours          *float64
	Until          *string
	UntilCleared   bool
	JSON           bool
}

func (a QuotaArgs) timed() []string {
	var given []string
	if a.Hours != nil {
		given = append(given, "--hours")
	}
	if a.Until != nil {
		given = append(given, "--until")
	}
	if a.UntilCleared {
		given = append(given, "--until-cleared")
	}
	return given
}

// untilArg is `--until <ISO time>`: that time, QuotaMinS..QuotaMaxS from now.
func untilArg(text string, at float64) (float64, error) {
	moment, err := parseISO(text)
	if err != nil {
		return 0, Fail("--until %s is no ISO time (2026-12-18T09:30, with an optional +01:00)", jsonvalue.Quote(text))
	}
	until := float64(moment.UnixNano()) / 1e9
	if left := float64(jsonvalue.RoundInt(until - at)); left < QuotaMinS || left > QuotaMaxS {
		return 0, Fail("--until must be between %s min and %s days from now", jsonvalue.FormatG(QuotaMinS/60),
			jsonvalue.FormatG(QuotaMaxS/86_400))
	}
	return until, nil
}

// markUntil is `quota mark`'s (until, how).
func markUntil(args QuotaArgs, at float64) (*float64, string, error) {
	if given := args.timed(); len(given) > 1 {
		return nil, "", Fail("quota mark takes one of --hours, --until and --until-cleared, not %s",
			strings.Join(given, " and "))
	}
	if args.UntilCleared {
		return nil, "until cleared, by hand", nil
	}
	if args.Until != nil {
		until, err := untilArg(*args.Until, at)
		if err != nil {
			return nil, "", err
		}
		return &until, "until " + time.Unix(0, int64(until*1e9)).Format("2006-01-02 15:04") + ", by hand", nil
	}
	hours := WindowS() / 3600
	if args.Hours != nil {
		hours = *args.Hours
	}
	if math.IsInf(hours, 0) || math.IsNaN(hours) || float64(jsonvalue.RoundInt(hours*3600)) < QuotaMinS ||
		float64(jsonvalue.RoundInt(hours*3600)) > QuotaMaxS {
		return nil, "", Fail("--hours must be between %s (%s min) and %s (%s days)",
			pythonG(QuotaMinS/3600, 4), jsonvalue.FormatG(QuotaMinS/60), jsonvalue.FormatG(QuotaMaxS/3600),
			jsonvalue.FormatG(QuotaMaxS/86_400))
	}
	until := at + hours*3600
	return &until, jsonvalue.FormatG(hours) + " h by hand", nil
}

// pythonG is format(value, ".Ng").
func pythonG(value float64, digits int) string {
	text := fmt.Sprintf("%.*g", digits, value)
	if strings.Contains(text, "e") {
		return text
	}
	return text
}

// QuotaMain is `lane quota [list|mark|clear]`.
func QuotaMain(args QuotaArgs) error {
	action := orDefault(args.Action, "list")
	timed := args.timed()
	switch action {
	case "list":
		if args.Target != "" || len(timed) > 0 {
			return Fail("quota list takes no key and no --hours, --until or --until-cleared")
		}
		rows := Markers()
		at := now()
		if args.JSON {
			out := []any{}
			for _, row := range rows {
				out = append(out, merge(row, jsonvalue.NewObject("expired", expiredMarker(row, at))))
			}
			fmt.Fprintln(stdout, jsonvalue.DumpIndent(out, 2, false))
			return nil
		}
		if len(rows) == 0 {
			fmt.Fprintf(stdout, "no quota markers (%s)\n", QuotaDir())
		}
		for _, row := range rows {
			state := "expired"
			if !expiredMarker(row, at) {
				state = "until " + UntilText(row.Value("until"), &at)
			}
			origin := orDefault(row.Str("source"), "?")
			if row.Truthy("lane") {
				origin += " on lane " + jsonvalue.Str(row.Value("lane"))
			}
			if row.Truthy("machine") {
				origin += " (" + jsonvalue.Str(row.Value("machine")) + ")"
			}
			if row.Truthy("origin") {
				origin += ", from its " + jsonvalue.Str(row.Value("origin")) + " error"
			}
			if row.Truthy("cls") {
				origin += " (" + jsonvalue.Str(row.Value("cls")) + ")"
			}
			how := ""
			if row.Truthy("how") {
				how = ": " + jsonvalue.Str(row.Value("how"))
			}
			fmt.Fprintf(stdout, "%s  %s  set by %s%s\n", jsonvalue.Str(row.Value("key")), state, origin, how)
			limits := markerLimits(row, at)
			if len(limits) > 1 { // a short window and a weekly limit spent (#480)
				for _, limit := range limits {
					fmt.Fprintf(stdout, "  limit %s: until %s (%s)\n", jsonvalue.Str(limit.Value("cls")),
						UntilText(limit.Value("until"), &at), jsonvalue.Str(limit.Value("how")))
				}
			}
			for _, limit := range limits { // held until cleared: the harness's own words (#480)
				if message := limit.Str("message"); limit.Value("until") == nil && message != "" && limit.Truthy("source") {
					fmt.Fprintf(stdout, "  held until cleared (%s, %s): %s\n", jsonvalue.Str(limit.Value("cls")),
						jsonvalue.Str(limit.Value("how")), message) // its structured source contradicted the message (#514)
				} else if limit.Value("until") == nil && message != "" {
					fmt.Fprintf(stdout, "  held until cleared (%s, no reset stated): %s\n", jsonvalue.Str(limit.Value("cls")),
						message)
				}
			}
			if row.Truthy("line") || row.Truthy("error") {
				line := row.Value("line")
				if !jsonvalue.Truthy(line) {
					line = row.Value("error")
				}
				fmt.Fprintf(stdout, "  line: %s\n", jsonvalue.Str(line))
			}
		}
		return nil
	case "mark":
		if args.Target == "" {
			return Fail("quota mark needs a role or a route key")
		}
		kind, model, err := TargetKey(args.Target)
		if err != nil {
			return err
		}
		at := now()
		until, how, err := markUntil(args, at)
		if err != nil {
			return err
		}
		data, err := WriteMarker(kind, model, until, "source", "mark", "how", how)
		if err != nil {
			return err
		}
		then := "until then"
		if data.Value("until") == nil {
			then = "until it is cleared"
		}
		fmt.Fprintf(stdout, "%s: marked out of quota until %s: %s start --role skips that route in its role's chain "+
			"%s (%s quota clear %s)\n", jsonvalue.Str(data.Value("key")), UntilText(data.Value("until"), &at), Tool, then,
			Tool, jsonvalue.Str(data.Value("key")))
		return nil
	}
	if len(timed) > 0 {
		return Fail("quota clear takes no --hours, --until or --until-cleared")
	}
	if args.Target != "" {
		kind, model, err := TargetKey(args.Target)
		if err != nil {
			return err
		}
		key := RouteKey(kind, model)
		if err := os.Remove(MarkerPath(key)); err != nil {
			if os.IsNotExist(err) {
				return Fail("no quota marker for %s (%s quota lists them)", key, Tool)
			}
			return err
		}
		fmt.Fprintf(stdout, "%s: quota marker cleared\n", key)
		return nil
	}
	rows := Markers()
	for _, row := range rows {
		os.Remove(jsonvalue.Str(row.Value("path")))
	}
	if len(rows) > 0 {
		fmt.Fprintf(stdout, "cleared %d quota marker(s)\n", len(rows))
	} else {
		fmt.Fprintln(stdout, "no quota markers to clear")
	}
	return nil
}
