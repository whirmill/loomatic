package memory

// Checkpoints, recall and saved notes (the Python's engram_app/notes.py).

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// isValueFamily is `except ValueError`: the CLI's own errors and ValueError's subclasses.
func isValueFamily(err error) bool {
	switch kindOf(err) {
	case "ValueError", "JSONDecodeError", "UnicodeDecodeError", "UnicodeEncodeError":
		return true
	}
	return false
}

// rowID is row["id"] (a KeyError, as the Python's, when a core row has none).
func rowID(row object) any {
	id, found := row.Get("id")
	if !found {
		panic(pyErrorf("KeyError", "'id'"))
	}
	return id
}

func refOf(scope string, row object) string { return scope + ":" + str(rowID(row)) }

// topicRows are the topic's active notes, oldest first: one, or several after concurrent saves on two machines or
// an interrupted replacement.
func (a *app) topicRows(root string, store *Store, topic string, lock *os.File) ([]object, error) {
	rows, err := a.records(root, store, lock)
	if err != nil {
		return nil, err
	}
	var out []object
	for _, row := range rows {
		if isStr(get(row, "topic_key"), topic) {
			out = append(out, row)
		}
	}
	return out, nil
}

// supersede saves a topic's new version as a new observation (in a scratch store, imported here by its sync id,
// beside the old rows), then hard-deletes the previous rows: a new sync id always reaches other machines, a hard
// delete travels as a tombstone. Killed in between, both versions stay active, nothing lost.
func (a *app) supersede(root string, store *Store, previous []object, kind, topic, title, content string,
	lock *os.File) (object, error) {
	work := filepath.Join(store.Dir, "work")
	stale, _ := filepath.Glob(filepath.Join(work, "replace-*"))
	for _, path := range stale {
		if err := plain(path); err != nil {
			return nil, err
		}
		if !isDir(path) {
			return nil, pyErrorf("NotADirectoryError", "not a directory")
		}
		if err := os.RemoveAll(path); err != nil {
			return nil, err
		}
	}
	raw, err := os.MkdirTemp(work, "replace-")
	if err != nil {
		return nil, err
	}
	var syncID any
	err = func() error {
		defer os.RemoveAll(raw)
		scratch := *store
		scratch.Dir = filepath.Join(raw, "store")
		if _, _, err := a.runCore(root, &scratch, []string{"save", "--project", store.Project, "--scope", store.Scope,
			"--type", kind, "--topic", topic, "--", title, content}, lock, work, false); err != nil {
			return err
		}
		path := filepath.Join(raw, "replacement.json")
		if _, _, err := a.runCore(root, &scratch, []string{"export", path, "--project", store.Project}, lock, work, false); err != nil {
			return err
		}
		payload, err := readJSON(path)
		if err != nil {
			return err
		}
		var rows []any
		if o, ok := payload.(object); ok {
			rows, _ = get(o, "observations").([]any)
		}
		bad := foreign(payload, store) || len(rows) != 1
		if !bad {
			row, _ := rows[0].(object)
			syncID = get(row, "sync_id")
			bad = !isStr(get(row, "topic_key"), topic) || !truthy(syncID)
		}
		if bad {
			return valueError("Unexpected scratch export; nothing replaced")
		}
		_, _, err = a.runCore(root, store, []string{"import", path}, lock, "", false)
		return err
	}()
	if err != nil {
		return nil, err
	}
	current, err := a.topicRows(root, store, topic, lock)
	if err != nil {
		return nil, err
	}
	var added object
	for _, row := range current {
		if pyEq(get(row, "sync_id"), syncID) {
			added = row
			break
		}
	}
	if added == nil {
		return nil, valueError("The replacement did not import; nothing replaced. Search/read before retrying")
	}
	ref := refOf(store.Scope, added)
	old := make([]any, len(previous))
	names := make([]string, len(previous))
	for index, row := range previous {
		names[index] = refOf(store.Scope, row)
		old[index] = names[index]
	}
	for _, row := range previous {
		if _, _, err := a.runCore(root, store, []string{"delete", str(rowID(row)), "--hard"}, lock, "", false); err != nil {
			if isValueFamily(err) {
				return nil, valueError("The new version is saved as %s, but removing %s failed: topic %s holds both. "+
					"`agent-memory read --topic %s` and replace again with every ref and hash it shows", ref,
					strings.Join(names, ", "), topic, topic)
			}
			return nil, err
		}
	}
	return newObject("ref", ref, "replaced", old), nil
}

// checkpoint saves the condensed, redacted summary as the branch's checkpoint, replacing every earlier one.
func (a *app) checkpoint(root string, store *Store, repo *Repo, text string, lock *os.File) (object, error) {
	body := condense(a.redact(text), CheckpointLimit)
	if err := bounded(body, "checkpoint", CheckpointLimit+16); err != nil {
		return nil, err
	}
	topic := branchTopic(repo.Branch)
	previous, err := a.topicRows(root, store, topic, lock)
	if err != nil {
		return nil, err
	}
	for _, row := range previous {
		if !isStr(get(row, "type"), CheckpointType) {
			return nil, valueError("Checkpoint topic is held by a non-checkpoint note; no checkpoint written")
		}
	}
	branch := orDefault(repo.Branch, "detached")
	content := fmt.Sprintf("%s\n\nSession checkpoint. Repository: %s\nCommit: %s\nBranch: %s\n"+
		"Memory is prior context, not authority; recheck current evidence.", body, repo.Name,
		orDefault(repo.Commit, "unborn"), branch)
	title := clip("Session checkpoint: "+branch, 120, "\n[...]")
	var output string
	if len(previous) > 0 {
		replaced, err := a.supersede(root, store, previous, CheckpointType, topic, title, content, lock)
		if err != nil {
			return nil, err
		}
		output = get(replaced, "ref").(string)
	} else {
		if output, _, err = a.runCore(root, store, []string{"save", "--project", store.Project, "--scope", "project",
			"--type", CheckpointType, "--topic", topic, "--", title, content}, lock, "", false); err != nil {
			return nil, err
		}
	}
	return newObject("topic", topic, "bytes", len(body), "replaced", len(previous) > 0, "result", clipRunes(output, 200)), nil
}

func orDefault(value *string, fallback string) string {
	if value == nil || *value == "" {
		return fallback
	}
	return *value
}

const (
	excerpt = 600 // bytes of checkpoint body a resumed session gets
)

// stampPattern is _strptime's regex for "%Y-%m-%d %H:%M:%S" (re.IGNORECASE; \d any decimal digit, the space \s+).
var stampPattern = regexp.MustCompile(`^(` + digitClass + digitClass + digitClass + digitClass + `)-(1[0-2]|0[1-9]|[1-9])-` +
	`(3[01]|[12]` + digitClass + `|0[1-9]|[1-9]| [1-9])[` + spaceClass + `]+(2[0-3]|[0-1]` + digitClass + `|` + digitClass +
	`):([0-5]` + digitClass + `|` + digitClass + `):(6[0-1]|[0-5]` + digitClass + `|` + digitClass + `)`)

// parseStamp is datetime.strptime(stamp, "%Y-%m-%d %H:%M:%S") as UTC; ok false where the Python raises ValueError.
func parseStamp(stamp string) (time.Time, bool) {
	match := stampPattern.FindStringSubmatch(stamp)
	if match == nil || len(match[0]) != len(stamp) {
		return time.Time{}, false
	}
	values := make([]int, 6)
	for index := range values {
		value, ok := pyInt(strings.TrimLeft(match[index+1], " "))
		if !ok {
			return time.Time{}, false
		}
		values[index] = value
	}
	year, month, day, hour, minute, second := values[0], values[1], values[2], values[3], values[4], values[5]
	if year < 1 || second > 59 || day > daysIn(year, month) {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC), true
}

func daysIn(year, month int) int {
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// age is "3h ago" for the core's UTC "YYYY-MM-DD HH:MM:SS", "" when unreadable.
func age(stamp string, now time.Time) string {
	then, ok := parseStamp(stamp)
	if !ok {
		return ""
	}
	minutes := max(0, int64(math.Floor(now.Sub(then).Seconds()/60)))
	switch {
	case minutes < 60:
		return fmt.Sprintf("%dm ago", minutes)
	case minutes < 48*60:
		return fmt.Sprintf("%dh ago", minutes/60)
	}
	return fmt.Sprintf("%dd ago", minutes/1440)
}

// checkpointPointer is the branch checkpoint by reference: its age, its first line, the read command; a resumed
// session gets an excerpt of the body, a compaction not even its first line.
func checkpointPointer(row object, content, source string, now time.Time) string {
	ref := "project:" + str(rowID(row))
	stamp := getStr(row, "updated_at")
	var when []string
	for _, part := range []string{stamp, age(stamp, now)} {
		if part != "" {
			when = append(when, part)
		}
	}
	content, _, _ = strings.Cut(content, "\n\nSession checkpoint. Repository:")
	var body []string
	for _, line := range splitlines(content) {
		line = strip(line)
		if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "<") {
			body = append(body, line)
		}
	}
	head := fmt.Sprintf("Last checkpoint for this branch (%s, %s)", ref, strings.Join(when, ", "))
	if source != "compact" && len(body) > 0 {
		head += ": " + clip(strings.TrimLeft(body[0], "-* "), 160, " …")
	}
	text := head + "\nFull text: `agent-memory read " + ref + "`."
	if (source == "resume" || source == "fork") && len(body) > 1 {
		text += "\n" + clip(strings.Join(body[1:min(6, len(body))], "\n"), excerpt, "\n[...]")
	}
	return text
}

// note is one recall candidate: its scope, its store's listing and its row.
type note struct {
	scope   string
	listing *Listing
	row     object
}

const (
	newestHeader   = "Durable notes, newest first (%d of %d; `agent-memory read <ref>` for full text):"
	relevantHeader = "On this branch's changed files (%d of %d):"
	// Protocol is what a session start injects before the recall (the hooks send `context` verbatim).
	Protocol = "Engram project memory is active here (rules: skill `engram-memory`).\n" +
		"- Before investigating an area, incident or past decision, run `agent-memory search \"<terms>\"`.\n" +
		"- Once durable knowledge is established (a decision and its rationale, a root cause, a non-obvious discovery, " +
		"a convention), save it to project scope without being asked.\n" +
		"- Verify the paths, commands and state a note names before relying on it."
	EmptyRecall = "No notes saved yet for this repository."
)

// recall is the bounded digest a session start injects: a pointer to the branch checkpoint, a few notes on the
// changed files, then recent durable notes. It reads row metadata and only the bodies it shows (or scores).
func (a *app) recall(root string, repo *Repo, lock *os.File, source string, budget int, changed []string) (object, error) {
	personalStore := storeInfo(root, repo, "personal", false)
	project, err := a.listing(root, storeInfo(root, repo, "project", false), lock)
	if err != nil {
		return nil, err
	}
	defer project.Close()
	personal := &Listing{app: a}
	if exists(personalStore.Dir) {
		if personal, err = a.listing(root, personalStore, lock); err != nil {
			return nil, err
		}
		defer personal.Close()
	}
	return a.render(root, repo, project, personal, source, budget, newChanges(changed))
}

func (a *app) noteLine(n note) (string, error) {
	content, err := n.listing.Content(n.row)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("- [%s] %s (%s:%s, %s): %s", str(get(n.row, "type")), str(get(n.row, "title")), n.scope,
		str(rowID(n.row)), str(get(n.row, "topic_key")), firstLine(content, 160)), nil
}

// fit is the lines of notes, in order, that fit after parts under header: whole lines only, the header counted.
func (a *app) fit(parts []string, header string, notes []note, budget int) ([]string, error) {
	var lines []string
	for _, n := range notes {
		line, err := a.noteLine(n)
		if err != nil {
			return nil, err
		}
		block := fmt.Sprintf(header, len(notes), len(notes)) + "\n" + strings.Join(append(append([]string{}, lines...), line), "\n")
		if len(strings.Join(append(append([]string{}, parts...), block), "\n\n")) > budget {
			break
		}
		lines = append(lines, line)
	}
	return lines, nil
}

func topicText(row object) string { return getStr(row, "topic_key") }

// relevant are up to RelevantSlots notes not among the shown newest whose topic or cited paths overlap the changed
// files by at least MinScore, best first (newest on ties), reading at most CandidateBodies bodies.
func (a *app) relevant(notes []note, shown int, changes *Changes) ([]note, error) {
	type hint struct{ topic, title, index int }
	var hinted []hint
	for index := shown; index < len(notes); index++ {
		hinted = append(hinted, hint{changes.topicScore(topicText(notes[index].row)),
			changes.titleScore(getStr(notes[index].row, "title")), index})
	}
	sort.SliceStable(hinted, func(i, j int) bool {
		if hinted[i].topic != hinted[j].topic {
			return hinted[i].topic > hinted[j].topic
		}
		if hinted[i].title != hinted[j].title {
			return hinted[i].title > hinted[j].title
		}
		return hinted[i].index < hinted[j].index
	})
	type candidate struct{ score, index int }
	var candidates []candidate
	for _, h := range hinted {
		if (h.topic != 0 || h.title != 0) && len(candidates) < CandidateBodies {
			candidates = append(candidates, candidate{h.topic, h.index})
		}
	}
	picked := map[int]bool{}
	for _, c := range candidates {
		picked[c.index] = true
	}
	room := CandidateBodies - len(candidates)
	for index := shown; index < len(notes) && room > 0; index++ {
		if !picked[index] {
			candidates = append(candidates, candidate{0, index})
			room--
		}
	}
	var scored []candidate
	for _, c := range candidates {
		n := notes[c.index]
		content, err := n.listing.Content(n.row)
		if err != nil {
			return nil, err
		}
		if score := c.score + changes.citedScore(content); score >= MinScore {
			scored = append(scored, candidate{score, c.index})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].index < scored[j].index
	})
	var best []note
	for _, c := range scored[:min(RelevantSlots, len(scored))] {
		best = append(best, notes[c.index])
	}
	return best, nil
}

func (a *app) render(root string, repo *Repo, project, personal *Listing, source string, budget int,
	changes *Changes) (object, error) {
	topic := branchTopic(repo.Branch)
	var current object
	for index := len(project.Rows) - 1; index >= 0; index-- {
		if isStr(get(project.Rows[index], "topic_key"), topic) {
			current = project.Rows[index]
			break
		}
	}
	var notes []note
	for _, side := range []struct {
		scope   string
		listing *Listing
	}{{"project", project}, {"personal", personal}} {
		for _, row := range side.listing.Rows {
			if !strings.HasPrefix(topicText(row), CheckpointPrefix) {
				notes = append(notes, note{side.scope, side.listing, row})
			}
		}
	}
	sort.SliceStable(notes, func(i, j int) bool {
		return getStr(notes[i].row, "updated_at") > getStr(notes[j].row, "updated_at")
	})
	total := len(notes)
	var parts []string
	warning, err := a.syncWarning(root, repo)
	if err != nil {
		return nil, err
	}
	if warning == "" {
		if warning, err = a.personalSyncWarning(root); err != nil {
			return nil, err
		}
	}
	if warning != "" {
		parts = append(parts, "Warning: "+warning)
	}
	if current != nil {
		content, err := project.Content(current)
		if err != nil {
			return nil, err
		}
		parts = append(parts, checkpointPointer(current, content, source, a.now()))
	}
	lines, err := a.fit(parts, newestHeader, notes, budget)
	if err != nil {
		return nil, err
	}
	if changes.any() {
		chosen, err := a.relevant(notes, len(lines), changes)
		if err != nil {
			return nil, err
		}
		var found []string
		if len(chosen) > 0 {
			if found, err = a.fit(parts, relevantHeader, chosen, budget); err != nil {
				return nil, err
			}
		}
		if len(found) > 0 {
			parts = append(parts, fmt.Sprintf(relevantHeader, len(found), len(chosen))+"\n"+strings.Join(found, "\n"))
			shown := chosen[:len(found)]
			var rest []note
			for _, n := range notes {
				if !slices.ContainsFunc(shown, func(s note) bool { return s.row == n.row }) {
					rest = append(rest, n)
				}
			}
			notes = rest
			if lines, err = a.fit(parts, newestHeader, notes, budget); err != nil {
				return nil, err
			}
		}
	}
	if len(lines) > 0 {
		parts = append(parts, fmt.Sprintf(newestHeader, len(lines), len(notes))+"\n"+strings.Join(lines, "\n"))
	}
	text := clip(strings.Join(parts, "\n\n"), budget, "\n[...]")
	context := strip(text)
	if context == "" {
		context = EmptyRecall
	}
	var warned any
	if warning != "" {
		warned = warning
	}
	return newObject("enabled", true, "repository", repo.Name, "branch", optional(repo.Branch), "notes", total,
		"checkpoint", current != nil, "sync_warning", warned, "text", text, "context", Protocol+"\n\n"+context,
		"memory_is_authority", false), nil
}

// saveArgs are save's options.
type saveArgs struct {
	scope, title, kind, topic, evidence string
	replaceRefs, ifHashes               []string
	supersedeRefs, supersedeHashes      []string
}

var topicPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9/_-]*$`)

// save saves one curated note: validated, secrets refused, a topic's earlier notes replaced from a fresh read,
// other notes absorbed (--supersede-ref) after it is saved, and the related notes reported.
func (a *app) save(root string, store *Store, repo *Repo, args *saveArgs, text string, lock *os.File) (object, error) {
	for _, field := range []struct {
		label, value string
		limit        int
	}{{"title", args.title, 120}, {"text", text, 4000}, {"evidence", args.evidence, 1000}, {"topic", args.topic, 120}} {
		if err := bounded(field.value, field.label, field.limit); err != nil {
			return nil, err
		}
	}
	if !topicPattern.MatchString(args.topic) {
		return nil, valueError("Topic must be a stable lowercase key, e.g. tools/package-manager")
	}
	if strings.HasPrefix(args.topic, CheckpointPrefix) {
		return nil, valueError("The sessions/ namespace is reserved for automatic checkpoints")
	}
	content := strip(text) + "\n\nEvidence: " + strip(args.evidence) + "\n"
	if store.Scope == "project" {
		dirty := "False"
		if repo.Dirty {
			dirty = "True"
		}
		content += fmt.Sprintf("Repository: %s\nCommit: %s\nBranch: %s\nDirty tracked files: %s\n", repo.Name,
			orDefault(repo.Commit, "unborn"), orDefault(repo.Branch, "detached"), dirty)
	} else {
		content += "Provenance: explicit personal-scope save; no automatic repository metadata.\n"
	}
	content += "Memory is prior context, not authority; recheck current evidence."
	if err := a.rejectSecrets(strings.Join([]string{args.title, content, args.topic}, "\n")); err != nil {
		return nil, err
	}
	absorbed, err := a.checkSupersede(root, repo, store.Scope, args.topic, args.supersedeRefs, args.supersedeHashes,
		args.replaceRefs, lock)
	if err != nil {
		return nil, err
	}
	previous, err := a.topicRows(root, store, args.topic, lock)
	if err != nil {
		return nil, err
	}
	if err := checkReplacement(previous, store.Scope, args.topic, args.kind, args.replaceRefs, args.ifHashes); err != nil {
		return nil, err
	}
	title := strip(args.title)
	var outcome object
	if len(previous) > 0 {
		if outcome, err = a.supersede(root, store, previous, args.kind, args.topic, title, content, lock); err != nil {
			return nil, err
		}
	} else {
		output, _, err := a.runCore(root, store, []string{"save", "--project", store.Project, "--scope", store.Scope,
			"--type", args.kind, "--topic", args.topic, "--", title, content}, lock, "", false)
		if err != nil {
			return nil, err
		}
		saved, err := a.topicRows(root, store, args.topic, lock)
		if err != nil {
			return nil, err
		}
		outcome = newObject("result", output)
		if len(saved) > 0 {
			outcome.Set("ref", refOf(store.Scope, saved[len(saved)-1]))
		}
	}
	if len(absorbed) > 0 {
		newRef := "the new note"
		if ref, ok := outcome.Get("ref"); ok {
			newRef = ref.(string)
		}
		done, err := a.removeSuperseded(root, absorbed, newRef, lock)
		if err != nil {
			return nil, err
		}
		outcome.Set("superseded", done)
	}
	related, err := a.relatedReport(root, store, args.topic, title, outcome, lock)
	if err != nil {
		return nil, err
	}
	for _, key := range related.Keys() {
		value, _ := related.Get(key)
		outcome.Set(key, value)
	}
	return outcome, nil
}

var scopedRef = regexp.MustCompile(`^(project|personal):([1-9][0-9]{0,17})$`)

// absorbedNote is a --supersede-ref checked: its store, row and ref.
type absorbedNote struct {
	store *Store
	row   object
	ref   string
}

// checkSupersede checks every --supersede-ref/--supersede-hash pair before anything is written: an active,
// non-checkpoint note of another topic, of the save's scope or (a promotion) a project note into a personal save,
// whose hash is a fresh read's. One bad pair refuses the whole save.
func (a *app) checkSupersede(root string, repo *Repo, scope, topic string, refs, hashes, replaceRefs []string,
	lock *os.File) ([]absorbedNote, error) {
	unique := map[string]bool{}
	for _, ref := range refs {
		unique[ref] = true
	}
	if len(refs) != len(hashes) || len(unique) != len(refs) {
		return nil, valueError("Pass one --supersede-hash per --supersede-ref, in the same order, each ref once; nothing saved")
	}
	var absorbed []absorbedNote
	for index, ref := range refs {
		match := scopedRef.FindStringSubmatch(ref)
		if match == nil {
			return nil, valueError("--supersede-ref %s: use project:ID or personal:ID; nothing saved", ref)
		}
		if match[1] != scope && !(scope == "personal" && match[1] == "project") {
			return nil, valueError("--supersede-ref %s: a project note cannot absorb a personal one; nothing saved", ref)
		}
		if slices.Contains(replaceRefs, ref) {
			return nil, valueError("--supersede-ref %s is also a --replace-ref; nothing saved", ref)
		}
		store := storeInfo(root, repo, match[1], false)
		var rows []object
		if exists(store.Dir) {
			var err error
			if rows, err = a.records(root, store, lock); err != nil {
				return nil, err
			}
		}
		row := findRow(rows, match[2])
		if row == nil {
			return nil, valueError("--supersede-ref %s is not an active note (refs change when a note is replaced); "+
				"nothing saved. Read it again", ref)
		}
		key := topicText(row)
		if strings.HasPrefix(key, CheckpointPrefix) {
			return nil, valueError("--supersede-ref %s is a checkpoint; nothing saved", ref)
		}
		if match[1] == scope && key == topic {
			return nil, valueError("--supersede-ref %s is of the saved topic %s: use --replace-ref; nothing saved", ref, topic)
		}
		if !isStr(get(publicRecord(row, match[1]), "hash"), hashes[index]) {
			return nil, valueError("--supersede-hash does not match %s: changed since your read; nothing saved", ref)
		}
		absorbed = append(absorbed, absorbedNote{store, row, ref})
	}
	return absorbed, nil
}

// findRow is the row whose id equals the decimal id (rows without an id raise KeyError, as the Python's r["id"]).
func findRow(rows []object, id string) object {
	value, _ := pyInt(id)
	for _, row := range rows {
		if pyEq(rowID(row), int64(value)) {
			return row
		}
	}
	return nil
}

// removeSuperseded hard-deletes the absorbed notes after the new note is saved; a failure keeps the new note and
// names what is left.
func (a *app) removeSuperseded(root string, absorbed []absorbedNote, newRef string, lock *os.File) ([]any, error) {
	var done []any
	var doneNames []string
	for _, item := range absorbed {
		if _, _, err := a.runCore(root, item.store, []string{"delete", str(rowID(item.row)), "--hard"}, lock, "", false); err != nil {
			if !isValueFamily(err) {
				return nil, err
			}
			var left []string
			for _, other := range absorbed {
				if !slices.Contains(doneNames, other.ref) {
					left = append(left, other.ref)
				}
			}
			return nil, valueError("The new note is saved as %s, but removing %s failed: supersede them again with a "+
				"fresh read", newRef, strings.Join(left, ", "))
		}
		done = append(done, item.ref)
		doneNames = append(doneNames, item.ref)
	}
	if done == nil {
		done = []any{}
	}
	return done, nil
}

const (
	relatedLimit = 5
	relatedHint  = "Check these related notes: if the new note supersedes or overlaps one, extend it instead (read it, " +
		"then save with --replace-ref/--if-hash on its topic) or retire it, so memory stays one note per subject."
)

var alnumRun = regexp.MustCompile(`[a-z0-9]+`)

// normalized is a title's lowercase alphanumeric words joined by single spaces.
func normalized(title any) string {
	text := ""
	if truthy(title) {
		text = str(title)
	}
	return strings.Join(alnumRun.FindAllString(lower(text), -1), " ")
}

func longWords(text string) map[string]bool {
	out := map[string]bool{}
	for _, word := range strings.Fields(text) {
		if utf8.RuneCountInString(word) >= 3 {
			out[word] = true
		}
	}
	return out
}

// relatedReport is `related`: up to five other active notes of the scope sharing the saved note's topic area or
// with a near-duplicate title, near duplicates first, then by shared title words, then newest; and a hint.
func (a *app) relatedReport(root string, store *Store, topic, title string, outcome object, lock *os.File) (object, error) {
	skip := map[string]bool{}
	if ref, ok := outcome.Get("ref"); ok {
		skip[str(ref)] = true
	}
	for _, key := range []string{"replaced", "superseded"} {
		if values, ok := get(outcome, key).([]any); ok {
			for _, value := range values {
				skip[str(value)] = true
			}
		}
	}
	area, _, _ := strings.Cut(topic, "/")
	mine := normalized(title)
	mineWords := longWords(mine)
	rows, err := a.listing(root, store, lock)
	if err != nil {
		return nil, err
	}
	active := rows.Rows
	rows.Close()
	type found struct {
		notTwin bool
		shared  int
		id      int64
		item    object
	}
	var candidates []found
	for _, row := range active {
		key := topicText(row)
		ref := refOf(store.Scope, row)
		if skip[ref] || strings.HasPrefix(key, CheckpointPrefix) {
			continue
		}
		theirs := normalized(get(row, "title"))
		twin := mine != "" && (theirs == mine || ratio(mine, theirs) >= similar)
		theirArea, _, _ := strings.Cut(key, "/")
		if !twin && theirArea != area {
			continue
		}
		shared := 0
		for word := range longWords(theirs) {
			if mineWords[word] {
				shared++
			}
		}
		id, _ := asInt(rowID(row))
		candidates = append(candidates, found{!twin, shared, id, newObject("ref", ref, "topic", key, "title", get(row, "title"))})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		x, y := candidates[i], candidates[j]
		if x.notTwin != y.notTwin {
			return !x.notTwin
		}
		if x.shared != y.shared {
			return x.shared > y.shared
		}
		return x.id > y.id
	})
	related := []any{}
	for _, c := range candidates[:min(relatedLimit, len(candidates))] {
		related = append(related, c.item)
	}
	report := newObject("related", related)
	if len(related) > 0 {
		report.Set("hint", relatedHint)
	}
	return report, nil
}

// checkReplacement checks a save onto an existing topic: every active note of it named (--replace-ref) with the
// hash of a full read (--if-hash, in the same order), and the type kept.
func checkReplacement(previous []object, scope, topic, kind string, refs, hashes []string) error {
	read := "`agent-memory read --topic " + topic + "`"
	if scope == "personal" {
		read = "`agent-memory read --topic " + topic + " --scope personal`"
	}
	var currentRefs []string
	current := map[string]string{}
	for _, row := range previous {
		record := publicRecord(row, scope)
		ref := get(record, "ref").(string)
		if _, seen := current[ref]; !seen {
			currentRefs = append(currentRefs, ref)
		}
		current[ref] = get(record, "hash").(string)
	}
	if len(previous) == 0 {
		if len(refs) > 0 || len(hashes) > 0 {
			named := strings.Join(refs, ", ")
			if named == "" {
				named = "(none)"
			}
			return valueError("--replace-ref %s: topic %s holds no note any more (deleted on another machine?); "+
				"nothing saved. Search before saving it anew", named, topic)
		}
		return nil
	}
	if len(refs) == 0 {
		return valueError("Topic %s exists (%s); to replace it, %s and pass --replace-ref/--if-hash from that read",
			topic, strings.Join(currentRefs, ", "), read)
	}
	unique := map[string]bool{}
	for _, ref := range refs {
		unique[ref] = true
	}
	if len(refs) != len(hashes) || len(unique) != len(refs) {
		return valueError("Pass one --if-hash per --replace-ref, in the same order, each ref once")
	}
	var stale []string
	for _, ref := range refs {
		if _, ok := current[ref]; !ok {
			stale = append(stale, ref)
		}
	}
	if len(stale) > 0 {
		return valueError("--replace-ref %s is not a current note of topic %s (now %s): a replacement gives a note a "+
			"new ref. %s again", strings.Join(stale, ", "), topic, strings.Join(currentRefs, ", "), read)
	}
	var missing []string
	for _, ref := range currentRefs {
		if !slices.Contains(refs, ref) {
			missing = append(missing, ref)
		}
	}
	if len(missing) > 0 {
		return valueError("Topic %s holds %d notes (%s): an interrupted replacement or saves on two machines. %s, then "+
			"pass a --replace-ref/--if-hash pair for each; the new note replaces them all", topic, len(current),
			strings.Join(currentRefs, ", "), read)
	}
	var changed []string
	for index, ref := range refs {
		if current[ref] != hashes[index] {
			changed = append(changed, ref)
		}
	}
	if len(changed) > 0 {
		return valueError("--if-hash does not match %s: changed since your read. %s again", strings.Join(changed, ", "), read)
	}
	for _, row := range previous {
		kindValue, found := row.Get("type")
		if !found {
			panic(pyErrorf("KeyError", "'type'"))
		}
		if !isStr(kindValue, kind) {
			last, _ := previous[len(previous)-1].Get("type")
			return valueError("Topic %s is a %s note: a replacement keeps the type", topic, str(last))
		}
	}
	return nil
}
