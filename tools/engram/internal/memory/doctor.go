package memory

// A strictly read-only report on a repository's notes: dead cited paths, cited commits this repository lacks, stale
// topics, near-duplicate titles (the Python's engram_app/doctor.py). It reads each store through listing without a
// lock: no root lock (operation.lock), no initialize, no core run, no temporary export.

import (
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	StaleDays  = 90   // a topic not updated for this long is reported as stale
	similar    = 0.85 // title similarity reported as a near duplicate
	commonWord = 50   // a title word shared by more titles than this pairs none of them
	textLimit  = 40   // findings of each kind the text report lists
)

// DoctorGitTimeout bounds the one commit check.
const DoctorGitTimeout = 10 * time.Second

var extension = regexp.MustCompile(`^\.[a-z0-9]{1,8}$`)

func isCheckpoint(n note) bool { return strings.HasPrefix(topicText(n.row), CheckpointPrefix) }

func (n note) ref() string { return refOf(n.scope, n.row) }

// doctor is the report (the JSON form; report() is its text).
func (a *app) doctor(root string, repo *Repo, scope string, staleDays int) (object, error) {
	if staleDays < 1 {
		return nil, valueError("--stale-days must be at least 1")
	}
	if repo == nil {
		return newObject("enabled", false, "reason", "not in a Git repository"), nil
	}
	if !exists(root) {
		return newObject("enabled", false, "reason", "no memory home yet; nothing to check"), nil
	}
	on, err := enabled(root, repo)
	if err != nil {
		return nil, err
	}
	if !on {
		return newObject("enabled", false, "reason", "memory is disabled for this repository"), nil
	}
	scopes := []string{scope}
	if scope == "both" {
		scopes = []string{"project", "personal"}
	}
	counts := newObject()
	var notes []note
	notice := ""
	for _, selected := range scopes {
		store := storeInfo(root, repo, selected, false)
		if selected == "project" {
			notice = formerKeyNotice(store, repo)
		}
		rows := &Listing{app: a}
		if exists(store.Dir) {
			if rows, err = a.listing(root, store, nil); err != nil {
				return nil, err
			}
			defer rows.Close()
		}
		counts.Set(selected, len(rows.Rows))
		for _, row := range rows.Rows {
			notes = append(notes, note{selected, rows, row})
		}
	}
	dead, err := a.deadPaths(notes, repo.Worktree)
	if err != nil {
		return nil, err
	}
	commits, err := a.unknownCommits(notes, repo.Worktree)
	if err != nil {
		return nil, err
	}
	result := newObject("enabled", true, "read_only", true, "repository", repo.Name, "worktree", repo.Worktree,
		"notes", counts, "stale_days", staleDays, "dead_paths", dead, "unknown_commits", commits,
		"stale_topics", staleTopics(notes, staleDays, a.now()), "near_duplicates", nearDuplicates(notes))
	if notice != "" {
		result.Set("notice", notice)
	}
	return result, nil
}

// pureParts is PurePosixPath(path).parts.
func pureParts(path string) []string {
	var parts []string
	if strings.HasPrefix(path, "/") {
		parts = append(parts, "/")
	}
	for _, part := range strings.Split(path, "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return parts
}

// deadPaths are the paths notes cite that this checkout lacks: relative, no "..", the first part a directory at the
// worktree root, and an extension or a trailing slash. Checkpoints are skipped.
func (a *app) deadPaths(notes []note, worktree string) ([]any, error) {
	found := []any{}
	for _, n := range notes {
		if isCheckpoint(n) {
			continue
		}
		content, err := n.listing.Content(n.row)
		if err != nil {
			return nil, err
		}
		for _, cited := range citedPaths(content) {
			parts := pureParts(cited.path)
			dotted := false
			for _, part := range parts {
				dotted = dotted || part == ".."
			}
			if len(parts) < 2 || dotted || !(cited.directory || extension.MatchString(suffix(strings.Join(parts, "/")))) ||
				!isDir(filepath.Join(worktree, parts[0])) || lexists(worktree+"/"+cited.path) {
				continue
			}
			found = append(found, newObject("ref", n.ref(), "title", get(n.row, "title"), "path", cited.path))
		}
	}
	return found, nil
}

func isHex(r byte) bool { return r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' }

// isCommitWordRune is [0-9a-z_] under re.IGNORECASE.
func isCommitWordRune(r rune) bool {
	return r >= '0' && r <= '9' || r == '_' || isSchemeLetter(r)
}

// citedCommits are the commits a body cites, lowercase, in order, once: a full SHA-1 anywhere (not glued to a word
// character), or 7-40 hex digits with a digit and a letter among them after "commit", "commits" or "Commit:" on the
// same line, optionally in backticks, not followed by a word character or "-".
func citedCommits(body string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(sha string) {
		sha = strings.ToLower(sha)
		if !seen[sha] {
			seen[sha] = true
			out = append(out, sha)
		}
	}
	for position := 0; position < len(body); {
		before, _ := utf8.DecodeLastRuneInString(body[:position])
		if position == 0 || !isCommitWordRune(before) {
			if end := hexRun(body, position); end-position == 40 {
				after, _ := utf8.DecodeRuneInString(body[end:])
				if end == len(body) || !isCommitWordRune(after) {
					add(body[position:end])
					position = end
					continue
				}
			} else if end-position > 40 {
				// 40 digits followed by a 41st: the lookahead fails, as for any longer run.
			}
		}
		if (position == 0 || !isWord(before)) && position < len(body) {
			if sha, end, ok := commitAfterWord(body, position); ok {
				add(sha)
				position = end
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(body[position:])
		position += size
	}
	return out
}

func hexRun(text string, index int) int {
	for index < len(text) && isHex(text[index]) {
		index++
	}
	return index
}

// commitAfterWord matches `commits?:?[ \t]+`?(?=[a-f]*[0-9])(?=[0-9]*[a-f])([0-9a-f]{7,40})`?(?![0-9a-z_-])` (re.I)
// at start.
func commitAfterWord(text string, start int) (string, int, bool) {
	index := start
	for _, letter := range "commit" {
		r, size := utf8.DecodeRuneInString(text[index:])
		if index >= len(text) || !ciLetter(r, letter) {
			return "", 0, false
		}
		index += size
	}
	if r, size := utf8.DecodeRuneInString(text[index:]); index < len(text) && ciLetter(r, 's') {
		index += size
	}
	if index < len(text) && text[index] == ':' {
		index++
	}
	spaces := index
	for index < len(text) && (text[index] == ' ' || text[index] == '\t') {
		index++
	}
	if index == spaces {
		return "", 0, false
	}
	if index < len(text) && text[index] == '`' {
		index++
	}
	firstNonLetter, firstNonDigit := index, index
	for firstNonLetter < len(text) && isHexLetter(text[firstNonLetter]) {
		firstNonLetter++
	}
	for firstNonDigit < len(text) && text[firstNonDigit] >= '0' && text[firstNonDigit] <= '9' {
		firstNonDigit++
	}
	if firstNonLetter >= len(text) || !(text[firstNonLetter] >= '0' && text[firstNonLetter] <= '9') ||
		firstNonDigit >= len(text) || !isHexLetter(text[firstNonDigit]) {
		return "", 0, false
	}
	end := hexRun(text, index)
	if end-index < 7 || end-index > 40 {
		return "", 0, false
	}
	after, _ := utf8.DecodeRuneInString(text[end:])
	if end < len(text) && after != '`' && (isCommitWordRune(after) || after == '-') {
		return "", 0, false
	}
	stop := end
	if end < len(text) && text[end] == '`' {
		next, _ := utf8.DecodeRuneInString(text[end+1:])
		if end+1 == len(text) || !(isCommitWordRune(next) || next == '-') {
			stop = end + 1
		}
	}
	return text[index:end], stop, true
}

func isHexLetter(c byte) bool { return c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// ciLetter is a lowercase ASCII letter of a pattern matched under re.IGNORECASE.
func ciLetter(r, letter rune) bool {
	switch {
	case r == letter || r == letter-32:
		return true
	case letter == 'i':
		return r == 0x130 || r == 0x131
	case letter == 's':
		return r == 0x17f
	case letter == 'k':
		return r == 0x212a
	}
	return false
}

// missingCommits are the commits this repository does not have, from one read-only batch check; ok false when Git
// fails.
func (a *app) missingCommits(worktree string, commits []string) (map[string]bool, bool) {
	if len(commits) == 0 {
		return map[string]bool{}, true
	}
	var input strings.Builder
	for _, commit := range commits {
		input.WriteString(commit + "\n")
	}
	done, err := a.run(withoutGit(a.environ), "", input.String(), DoctorGitTimeout, "git", "--no-optional-locks", "-c",
		"core.disambiguate=commit", "-C", worktree, "cat-file", "--batch-check")
	if err != nil || done.timedOut {
		return nil, false
	}
	answers := splitlines(universalNewlines(done.stdout))
	if done.code != 0 || len(answers) != len(commits) {
		return nil, false
	}
	missing := map[string]bool{}
	for index, commit := range commits {
		answer := answers[index]
		fields := strings.Split(answer, " ")
		if answer != commit+" ambiguous" && !(len(fields) > 1 && fields[1] == "commit") {
			missing[commit] = true
		}
	}
	return missing, true
}

// unknownCommits are project notes citing a commit this repository lacks (nil, None, when the check could not run).
func (a *app) unknownCommits(notes []note, worktree string) (any, error) {
	type cite struct {
		n      note
		commit string
	}
	var cited []cite
	var commits []string
	seen := map[string]bool{}
	for _, n := range notes {
		if n.scope != "project" || isCheckpoint(n) {
			continue
		}
		content, err := n.listing.Content(n.row)
		if err != nil {
			return nil, err
		}
		for _, commit := range citedCommits(content) {
			cited = append(cited, cite{n, commit})
			if !seen[commit] {
				seen[commit] = true
				commits = append(commits, commit)
			}
		}
	}
	missing, ok := a.missingCommits(worktree, commits)
	if !ok {
		return nil, nil
	}
	found := []any{}
	for _, c := range cited {
		if missing[c.commit] {
			found = append(found, newObject("ref", c.n.ref(), "title", get(c.n.row, "title"), "commit", c.commit))
		}
	}
	return found, nil
}

// staleTopics are the notes (checkpoints included) not updated for days days, oldest first.
func staleTopics(notes []note, days int, now time.Time) []any {
	type stale struct {
		days int64
		item object
	}
	var found []stale
	for _, n := range notes {
		stamp := getStr(n.row, "updated_at")
		then, ok := parseStamp(stamp)
		if !ok {
			continue
		}
		age := int64(math.Floor(now.Sub(then).Seconds() / 86400))
		if age >= int64(days) {
			found = append(found, stale{age, newObject("ref", n.ref(), "title", get(n.row, "title"), "topic",
				get(n.row, "topic_key"), "type", get(n.row, "type"), "updated_at", stamp, "days", age)})
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].days > found[j].days })
	out := []any{}
	for _, item := range found {
		out = append(out, item.item)
	}
	return out
}

// round2 is round(value, 2) as a float.
func round2(value float64) float64 {
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(value, 'f', 2, 64), 64)
	return rounded
}

// nearDuplicates are the pairs of notes (checkpoints excluded) whose titles are identical once normalized or at
// least `similar` alike; only pairs sharing a title word are compared, and a word of more than commonWord titles
// pairs none.
func nearDuplicates(notes []note) []any {
	var durable []note
	for _, n := range notes {
		if !isCheckpoint(n) {
			durable = append(durable, n)
		}
	}
	titles := make([]string, len(durable))
	index := map[string][]int{}
	same := map[string][]int{}
	var wordOrder, titleOrder []string
	for position, n := range durable {
		titles[position] = normalized(get(n.row, "title"))
		if titles[position] != "" {
			if _, ok := same[titles[position]]; !ok {
				titleOrder = append(titleOrder, titles[position])
			}
			same[titles[position]] = append(same[titles[position]], position)
		}
		for word := range longWords(titles[position]) {
			if _, ok := index[word]; !ok {
				wordOrder = append(wordOrder, word)
			}
			index[word] = append(index[word], position)
		}
	}
	pairs := map[[2]int]bool{}
	addGroup := func(group []int) {
		for i, a := range group {
			for _, b := range group[i+1:] {
				pairs[[2]int{a, b}] = true
			}
		}
	}
	for _, title := range titleOrder {
		addGroup(same[title])
	}
	for _, word := range wordOrder {
		if len(index[word]) <= commonWord {
			addGroup(index[word])
		}
	}
	ordered := make([][2]int, 0, len(pairs))
	for pair := range pairs {
		ordered = append(ordered, pair)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i][0] != ordered[j][0] {
			return ordered[i][0] < ordered[j][0]
		}
		return ordered[i][1] < ordered[j][1]
	})
	type duplicate struct {
		similarity float64
		item       object
	}
	var found []duplicate
	for _, pair := range ordered {
		a, b := pair[0], pair[1]
		value := 1.0
		if titles[a] != titles[b] {
			value = ratio(titles[a], titles[b])
		}
		if value >= similar {
			rounded := round2(value)
			found = append(found, duplicate{rounded, newObject("refs", []any{durable[a].ref(), durable[b].ref()},
				"titles", []any{get(durable[a].row, "title"), get(durable[b].row, "title")}, "similarity", rounded)})
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].similarity > found[j].similarity })
	out := []any{}
	for _, item := range found {
		out = append(out, item.item)
	}
	return out
}

// report is the doctor's result as plain text.
func report(result object) string {
	if !truthy(get(result, "enabled")) {
		return fmt.Sprintf("Engram doctor: %s.", str(get(result, "reason")))
	}
	counts := get(result, "notes").(object)
	var parts []string
	for _, scope := range counts.Keys() {
		count, _ := counts.Get(scope)
		parts = append(parts, str(count)+" "+scope)
	}
	lines := []string{fmt.Sprintf("Engram doctor (read-only) for %s: %s notes.", str(get(result, "repository")),
		strings.Join(parts, ", "))}
	if result.Has("notice") {
		lines = append(lines, "Note: "+str(get(result, "notice"))+".")
	}
	field := func(item any, key string) string { return str(get(item.(object), key)) }
	sections := []struct {
		key, heading string
		line         func(any) string
	}{
		{"dead_paths", "Cited paths missing from this checkout", func(item any) string {
			return "- " + field(item, "ref") + " " + field(item, "title") + ": " + field(item, "path")
		}},
		{"unknown_commits", "Cited commits missing from this repository", func(item any) string {
			return "- " + field(item, "ref") + " " + field(item, "title") + ": " + clipRunes(field(item, "commit"), 12)
		}},
		{"stale_topics", fmt.Sprintf("Topics not updated for %s days or more", str(get(result, "stale_days"))), func(item any) string {
			return fmt.Sprintf("- %s %s (%s): %s, %sd", field(item, "ref"), field(item, "topic"), field(item, "type"),
				field(item, "updated_at"), field(item, "days"))
		}},
		{"near_duplicates", "Near-duplicate titles", func(item any) string {
			o := item.(object)
			var refs, titles []string
			for _, ref := range get(o, "refs").([]any) {
				refs = append(refs, str(ref))
			}
			for _, title := range get(o, "titles").([]any) {
				titles = append(titles, str(title))
			}
			return fmt.Sprintf("- %s (%s): %s", strings.Join(refs, " ~ "), str(get(o, "similarity")), strings.Join(titles, " | "))
		}},
	}
	for _, section := range sections {
		value := get(result, section.key)
		if value == nil {
			lines = append(lines, "\n"+section.heading+": not checked (Git failed).")
			continue
		}
		items := value.([]any)
		if len(items) > 0 {
			lines = append(lines, fmt.Sprintf("\n%s (%d):", section.heading, len(items)))
		} else {
			lines = append(lines, "\n"+section.heading+": none.")
		}
		for _, item := range items[:min(textLimit, len(items))] {
			lines = append(lines, section.line(item))
		}
		if len(items) > textLimit {
			lines = append(lines, fmt.Sprintf("- … %d more (--json lists all)", len(items)-textLimit))
		}
	}
	lines = append(lines, "\nA report only: nothing was changed. Dead paths and commits are checked against this checkout only.")
	return strings.Join(lines, "\n")
}
