package memory

// Which notes concern the files the current branch changes, and the paths notes cite (the Python's
// engram_app/relevance.py).

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	RelevantSlots   = 2   // recall lines reserved, within the same budget, for notes on the changed files
	MinScore        = 2   // a slot needs more than a shared top-level directory or one shared word
	CandidateBodies = 24  // most note bodies relevance reads
	ChangedLimit    = 200 // changed paths considered
)

// RelevanceGitTimeout bounds all of changedFiles' read-only git calls together.
const RelevanceGitTimeout = 3 * time.Second

// generic are path parts too common to say what a note is about.
var generic = map[string]bool{}

func init() {
	for _, word := range strings.Fields("src lib libs bin scripts script docs doc test tests spec cli app apps main " +
		"index init readme config configs util utils common core package packages py md ts js mjs json toml yaml yml " +
		"sh txt lock the and for") {
		generic[word] = true
	}
}

// readGit is the NUL-separated output of one read-only git call, or nil (ok false) on any failure or once the
// deadline has passed.
func (a *app) readGit(worktree string, deadline time.Time, args ...string) ([]string, bool) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return nil, false
	}
	done, err := a.run(withoutGit(a.environ), "", "", remaining, "git", append([]string{"--no-optional-locks", "-C", worktree}, args...)...)
	if err != nil || done.timedOut || done.code != 0 {
		return nil, false
	}
	var items []string
	for _, item := range strings.Split(strings.ToValidUTF8(done.stdout, "�"), "\x00") {
		if item != "" {
			items = append(items, item)
		}
	}
	return items, true
}

var fallbackBranches = []string{"refs/remotes/origin/main", "refs/remotes/origin/master", "refs/heads/main", "refs/heads/master"}

// firstCommit is the first of names that resolves to a commit ("" for none).
func (a *app) firstCommit(worktree string, names []string, deadline time.Time) string {
	for _, name := range names {
		if found, ok := a.readGit(worktree, deadline, "rev-parse", "--verify", "--quiet", name+"^{commit}"); ok && len(found) > 0 {
			return name
		}
	}
	return ""
}

// defaultBranch is origin's HEAD, else origin/main, origin/master, main or master: the first that resolves.
func (a *app) defaultBranch(worktree string, deadline time.Time) string {
	var names []string
	if head, ok := a.readGit(worktree, deadline, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); ok && len(head) > 0 {
		names = append(names, strip(head[0]))
	}
	return a.firstCommit(worktree, append(names, fallbackBranches...), deadline)
}

// branchChanges is `git diff --name-only -z base...HEAD` against the default branch; nil without one or on failure.
// A recall's repository already knows origin/HEAD's target: its diff runs at once and doubles as the check that it
// names a commit.
func (a *app) branchChanges(worktree string, repo *Repo, deadline time.Time) []string {
	var base string
	if !repo.HasOriginHead {
		base = a.defaultBranch(worktree, deadline)
	} else {
		head := repo.OriginHead
		var names []string
		if head != nil && *head != "" {
			if found, ok := a.readGit(worktree, deadline, "diff", "--name-only", "-z", *head+"...HEAD"); ok {
				return found
			}
			names = append(names, *head)
		}
		base = a.firstCommit(worktree, append(names, fallbackBranches...), deadline)
		if head != nil && *head != "" && base == *head {
			return nil
		}
	}
	if base == "" {
		return nil
	}
	found, _ := a.readGit(worktree, deadline, "diff", "--name-only", "-z", base+"...HEAD")
	return found
}

// changedFiles are the paths the branch changes against its default branch, plus uncommitted and untracked ones:
// repository-relative, at most ChangedLimit, empty on any Git trouble.
func (a *app) changedFiles(repo *Repo) []string {
	if repo == nil || repo.Worktree == "" {
		return nil
	}
	timeout := RelevanceGitTimeout
	if a.seams.relevanceTimeout != nil {
		timeout = *a.seams.relevanceTimeout
	}
	deadline := time.Now().Add(timeout)
	var found []string
	seen := map[string]bool{}
	calls := [][]string{nil, {"diff", "--name-only", "-z", "HEAD"}, {"ls-files", "-z", "--others", "--exclude-standard", "--directory"}}
	for _, call := range calls {
		var paths []string
		if call == nil {
			paths = a.branchChanges(repo.Worktree, repo, deadline)
		} else {
			paths, _ = a.readGit(repo.Worktree, deadline, call...)
		}
		for _, path := range paths {
			path = strip(path)
			if !seen[path] {
				seen[path] = true
				found = append(found, path)
			}
			if len(found) >= ChangedLimit {
				return found
			}
		}
	}
	return found
}

var wordSplit = regexp.MustCompile(`[-_.` + spaceClass + `]+`)

// words are a text's words of three characters or more that are not generic.
func words(text string) map[string]bool {
	out := map[string]bool{}
	for _, word := range wordSplit.Split(lower(text), -1) {
		if utf8.RuneCountInString(word) >= 3 && !generic[word] {
			out[word] = true
		}
	}
	return out
}

// splitExt is posixpath.splitext of a name, as Python 3.14's PurePath.stem and suffix split it: at the last dot,
// unless only dots come before it.
func splitExt(name string) (string, string) {
	index := strings.LastIndex(name, ".")
	if index > 0 && strings.Trim(name[:index], ".") != "" {
		return name[:index], name[index:]
	}
	return name, ""
}

// stem is PurePath(path).stem.
func stem(path string) string {
	base, _ := splitExt(pathName(path))
	return base
}

// suffix is PurePath(path).suffix.
func suffix(path string) string {
	_, ext := splitExt(pathName(path))
	return ext
}

// Changes are the changed paths in the forms notes refer to them by.
type Changes struct {
	paths, tops, parts, words, names map[string]bool
}

func newChanges(paths []string) *Changes {
	c := &Changes{paths: map[string]bool{}, tops: map[string]bool{}, parts: map[string]bool{}, words: map[string]bool{},
		names: map[string]bool{}}
	for _, path := range paths {
		if trimmed := strings.Trim(path, "/"); trimmed != "" {
			c.paths[trimmed] = true
		}
	}
	for path := range c.paths {
		segments := strings.Split(path, "/")
		if strings.Contains(path, "/") {
			if top := lower(segments[0]); !generic[top] {
				c.tops[top] = true
			}
		}
		for _, part := range segments[1:] {
			if part := lower(part); !generic[part] {
				c.parts[part] = true
			}
		}
		if s := lower(stem(path)); !generic[s] {
			c.parts[s] = true
		}
		for _, part := range segments {
			for word := range words(part) {
				c.words[word] = true
			}
		}
		if !generic[lower(stem(path))] {
			c.names[pathName(path)] = true
		}
	}
	return c
}

func (c *Changes) any() bool { return c != nil && len(c.paths) > 0 }

// topicScore is 2 for each topic segment naming a changed directory below the top level or a file stem, 1 for one
// naming a top-level directory, 1 for each further shared word.
func (c *Changes) topicScore(topic string) int {
	score, matched := 0, map[string]bool{}
	for _, segment := range strings.Split(lower(topic), "/") {
		if segment != "" && (c.parts[segment] || c.tops[segment]) {
			if c.parts[segment] {
				score += 2
			} else {
				score++
			}
			for word := range words(segment) {
				matched[word] = true
			}
		}
	}
	for word := range words(strings.ReplaceAll(topic, "/", " ")) {
		if !matched[word] && c.words[word] {
			score++
		}
	}
	return score
}

// titleScore counts the title's words that are words of the changed paths: it only picks which bodies to read.
func (c *Changes) titleScore(title string) int {
	score := 0
	for word := range words(title) {
		if c.words[word] {
			score++
		}
	}
	return score
}

// citedScore is 4 for each changed path a body cites, 3 for a cited directory or suffix of one, 1 for a file name.
func (c *Changes) citedScore(body string) int {
	score := 0
	seen := map[string]bool{}
	for _, item := range findCited(body) {
		cited := clean(item)
		if cited == "" || seen[cited] {
			continue
		}
		seen[cited] = true
		switch {
		case c.paths[cited]:
			score += 4
		case strings.Contains(cited, "/") && c.directoryOrSuffix(cited):
			score += 3
		case c.names[cited]:
			score++
		}
	}
	return score
}

func (c *Changes) directoryOrSuffix(cited string) bool {
	for path := range c.paths {
		if strings.HasPrefix(path, cited+"/") || strings.HasSuffix(path, "/"+cited) {
			return true
		}
	}
	return false
}

// isCitedRune is [\w.-]; isCitedStart [\w-].
func isCitedRune(r rune) bool  { return r == '.' || r == '-' || isWord(r) }
func isCitedStart(r rune) bool { return r == '-' || isWord(r) }

// findCited is CITED.findall: `(?<![\w.:/@~$-])(?:\./)?(?:\.?[\w-][\w.-]*/)+[\w.-]*` (a path of two or more parts)
// or `(?<![\w./@~$-])[\w-][\w.-]*\.[A-Za-z]\w{0,7}\b` (a file name with an extension), scanned left to right.
func findCited(text string) []string {
	var found []string
	for position := 0; position < len(text); {
		before, _ := utf8.DecodeLastRuneInString(text[:position])
		hasBefore := position > 0
		if !hasBefore || !(isWord(before) || strings.ContainsRune(".:/@~$-", before)) {
			if end, ok := citedPath(text, position); ok {
				found = append(found, text[position:end])
				position = end
				continue
			}
		}
		if !hasBefore || !(isWord(before) || strings.ContainsRune("./@~$-", before)) {
			if end, ok := citedFile(text, position); ok {
				found = append(found, text[position:end])
				position = end
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(text[position:])
		position += size
	}
	return found
}

// citedPath is the path alternative at start: an optional "./", one or more `.?[\w-][\w.-]*/` segments (each
// deterministic: its run then the slash), then a run of [\w.-].
func citedPath(text string, start int) (int, bool) {
	index := start
	if strings.HasPrefix(text[index:], "./") {
		index += 2
	}
	segments := 0
	for {
		at := index
		if at < len(text) && text[at] == '.' {
			if next, _ := utf8.DecodeRuneInString(text[at+1:]); at+1 < len(text) && isCitedStart(next) {
				at++
			}
		}
		r, size := utf8.DecodeRuneInString(text[at:])
		if at >= len(text) || !isCitedStart(r) {
			break
		}
		end := runEnd(text, at+size, isCitedRune)
		if end >= len(text) || text[end] != '/' {
			break
		}
		index = end + 1
		segments++
	}
	if segments == 0 {
		return 0, false
	}
	return runEnd(text, index, isCitedRune), true
}

// citedFile is the file-name alternative at start: [\w-] then [\w.-]* backtracking to the last "." followed by an
// ASCII letter whose word run (the extension) is at most 8 characters and ends at a word boundary.
func citedFile(text string, start int) (int, bool) {
	r, size := utf8.DecodeRuneInString(text[start:])
	if start >= len(text) || !isCitedStart(r) {
		return 0, false
	}
	runStart := start + size
	end := runEnd(text, runStart, isCitedRune)
	for dot := end - 1; dot >= runStart; dot-- {
		if text[dot] != '.' || dot+1 >= len(text) {
			continue
		}
		letter := text[dot+1]
		if !(letter >= 'a' && letter <= 'z' || letter >= 'A' && letter <= 'Z') {
			continue
		}
		wordEnd := runEnd(text, dot+1, isWord)
		if utf8.RuneCountInString(text[dot+1:wordEnd]) <= 8 {
			return wordEnd, true
		}
	}
	return 0, false
}

var lineSuffix = regexp.MustCompile(`:` + `[` + digitClass + `]+(?::[` + digitClass + `]+)?$`)

// trim is a cited token without surrounding whitespace and trailing punctuation.
func trim(cited string) string { return strings.TrimRight(strip(cited), ".,;:)`'\"") }

// clean is a cited path without a leading ./, a trailing :line or punctuation, or a trailing slash.
func clean(cited string) string {
	cited = strings.TrimPrefix(lineSuffix.ReplaceAllString(trim(cited), ""), "./")
	return strings.TrimRight(cited, "/")
}

// citedPath is every path-like token a body cites, cleaned, in order, once, each with whether it was written as a
// directory (a trailing slash).
type citedEntry struct {
	path      string
	directory bool
}

func citedPaths(body string) []citedEntry {
	var out []citedEntry
	index := map[string]int{}
	for _, item := range findCited(body) {
		cited := clean(item)
		if cited == "" {
			continue
		}
		directory := strings.HasSuffix(trim(item), "/")
		if at, seen := index[cited]; seen {
			out[at].directory = out[at].directory || directory
			continue
		}
		index[cited] = len(out)
		out = append(out, citedEntry{cited, directory})
	}
	return out
}
