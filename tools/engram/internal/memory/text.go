package memory

// Note text: secrets, limits and input (the Python's engram_app/text.py).

import (
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The Python's SECRET_PATTERNS are re.IGNORECASE str patterns, three with lookarounds RE2 lacks. Each is matched
// here exactly where the Python matches it: the plain ones translated to RE2 (a letter as the class re.IGNORECASE
// matches: i also İ and ı, s also ſ, k also K; \s, \S, \w as Python's Unicode classes), their leading \b checked on
// the original text before each anchored attempt at a word start; the JWT and URL-credential patterns, which only
// match at the start of a run of their characters, scanned run by run. Each finds its leftmost match, as re.search
// and re.sub do, in linear time.

// ci spells a pattern's ASCII letters as the classes re.IGNORECASE matches.
func ci(pattern string) string {
	var out strings.Builder
	inClass := false
	for index := 0; index < len(pattern); index++ {
		c := pattern[index]
		switch {
		case c == '\\' && index+1 < len(pattern):
			out.WriteByte(c)
			out.WriteByte(pattern[index+1])
			index++
			continue
		case c == '[':
			inClass = true
		case c == ']':
			inClass = false
		}
		lowerC := c | 0x20
		if lowerC < 'a' || lowerC > 'z' {
			out.WriteByte(c)
			continue
		}
		variants := string([]byte{lowerC, lowerC - 32})
		switch lowerC {
		case 'i':
			variants += "İı"
		case 's':
			variants += "ſ"
		case 'k':
			variants += "K"
		}
		if inClass {
			out.WriteString(variants)
		} else {
			out.WriteString("[" + variants + "]")
		}
	}
	return out.String()
}

// ciClassRange is [a-z] or [A-Z] inside a class under re.IGNORECASE.
const ciClassRange = `a-zA-Z\x{130}\x{131}\x{17f}\x{212a}`

// secretMatch is one match: [start, end) replaced by keep + "[redacted]".
type secretMatch struct {
	start, end int
	keep       string
}

// secretPattern finds the leftmost match at or after from in text.
type secretPattern func(text string, from int) (secretMatch, bool)

// anchored is an RE2 pattern tried at each position (or, with wordStart, each word start: the Python's leading \b)
// whose first character is in first.
func anchored(pattern, first string, wordStart bool) secretPattern {
	re := regexp.MustCompile(`^(?:` + pattern + `)`)
	return func(text string, from int) (secretMatch, bool) {
		for index := from; index < len(text); {
			r, size := utf8.DecodeRuneInString(text[index:])
			candidate := first == "" || strings.ContainsRune(first, r)
			if candidate && wordStart {
				before, _ := utf8.DecodeLastRuneInString(text[:index])
				candidate = index == 0 || !isWord(before)
			}
			if candidate {
				if loc := re.FindStringIndex(text[index:]); loc != nil {
					return secretMatch{start: index, end: index + loc[1]}, true
				}
			}
			index += size
		}
		return secretMatch{}, false
	}
}

// unanchored is an RE2 pattern without lookarounds or \b, searched as it is.
func unanchored(pattern string) secretPattern {
	re := regexp.MustCompile(pattern)
	return func(text string, from int) (secretMatch, bool) {
		loc := re.FindStringIndex(text[from:])
		if loc == nil {
			return secretMatch{}, false
		}
		return secretMatch{start: from + loc[0], end: from + loc[1]}, true
	}
}

func isJWTRune(r rune) bool { return r == '-' || isWord(r) }

// ciEqual compares an ASCII word case-insensitively (the letters e, y, j have no other folds).
func ciPrefix(text, word string) bool {
	return len(text) >= len(word) && strings.EqualFold(text[:len(word)], word)
}

// runEnd is the end of the run of chars in class starting at index.
func runEnd(text string, index int, class func(rune) bool) int {
	for index < len(text) {
		r, size := utf8.DecodeRuneInString(text[index:])
		if !class(r) {
			break
		}
		index += size
	}
	return index
}

// jwtPattern is `(?<![\w-])(?=[\w-]*\.eyJ[\w-]+\.[\w-])(?P<keep>[\w-]*?)\beyJ[\w-]+\.eyJ[\w-]+\.[\w-]+` (re.I): a
// match starts a [\w-] run that ends at ".eyJ<run>.<run>"; the token starts at the run's first "eyJ" at its start
// or after a "-" with at least one character before the dot; what precedes it is kept.
func jwtPattern(text string, from int) (secretMatch, bool) {
	for start := from; start < len(text); {
		r, size := utf8.DecodeRuneInString(text[start:])
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		if !isJWTRune(r) || (start > 0 && isJWTRune(before)) {
			start += size
			continue
		}
		end := runEnd(text, start, isJWTRune)
		if match, ok := jwtAt(text, start, end); ok {
			return match, true
		}
		start = end
	}
	return secretMatch{}, false
}

func jwtAt(text string, start, end int) (secretMatch, bool) {
	// The lookahead and the tail: ".eyJ" run "." run, after the whole first run.
	if end >= len(text) || text[end] != '.' || !ciPrefix(text[end+1:], "eyJ") {
		return secretMatch{}, false
	}
	second := end + 4
	secondEnd := runEnd(text, second, isJWTRune)
	if secondEnd == second || secondEnd >= len(text) || text[secondEnd] != '.' {
		return secretMatch{}, false
	}
	third := runEnd(text, secondEnd+1, isJWTRune)
	if third == secondEnd+1 {
		return secretMatch{}, false
	}
	for p := start; p < end; {
		_, size := utf8.DecodeRuneInString(text[p:])
		if (p == start || text[p-1] == '-') && ciPrefix(text[p:end], "eyJ") && p+3 < end {
			return secretMatch{start: start, end: third, keep: text[start:p]}, true
		}
		p += size
	}
	return secretMatch{}, false
}

// isSchemeRune is [a-z0-9+.-] under re.IGNORECASE.
func isSchemeRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '+' || r == '.' || r == '-' ||
		r == 0x130 || r == 0x131 || r == 0x17f || r == 0x212a
}

func isSchemeLetter(r rune) bool {
	return isSchemeRune(r) && !(r >= '0' && r <= '9' || r == '+' || r == '.' || r == '-')
}

// urlPattern is `(?<![a-z0-9+.-])(?P<keep>[0-9+.-]*)[a-z][a-z0-9+.-]*://[^\s/@:]+:[^\s/@]+@` (re.I): a match starts
// a run of scheme characters whose first letter starts the scheme (the digits and signs before it are kept), the
// run ends at "://", then a user without ":" and a password up to the "@".
func urlPattern(text string, from int) (secretMatch, bool) {
	for start := from; start < len(text); {
		r, size := utf8.DecodeRuneInString(text[start:])
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		if !isSchemeRune(r) || (start > 0 && isSchemeRune(before)) {
			start += size
			continue
		}
		end := runEnd(text, start, isSchemeRune)
		if match, ok := urlAt(text, start, end); ok {
			return match, true
		}
		start = end
	}
	return secretMatch{}, false
}

func urlAt(text string, start, end int) (secretMatch, bool) {
	letter := runEnd(text, start, func(r rune) bool { return isSchemeRune(r) && !isSchemeLetter(r) })
	if letter >= end || !strings.HasPrefix(text[end:], "://") {
		return secretMatch{}, false
	}
	user := end + 3
	userEnd := runEnd(text, user, func(r rune) bool { return !isSpace(r) && r != '/' && r != '@' && r != ':' })
	if userEnd == user || userEnd >= len(text) || text[userEnd] != ':' {
		return secretMatch{}, false
	}
	password := userEnd + 1
	passwordEnd := runEnd(text, password, func(r rune) bool { return !isSpace(r) && r != '/' && r != '@' })
	if passwordEnd == password || passwordEnd >= len(text) || text[passwordEnd] != '@' {
		return secretMatch{}, false
	}
	return secretMatch{start: start, end: passwordEnd + 1, keep: text[start:letter]}, true
}

// privatePattern is `</?private\b` (re.I).
func privatePattern(text string, from int) (secretMatch, bool) {
	re := privateTag
	for from < len(text) {
		loc := re.FindStringIndex(text[from:])
		if loc == nil {
			return secretMatch{}, false
		}
		start, end := from+loc[0], from+loc[1]
		after, _ := utf8.DecodeRuneInString(text[end:])
		if end == len(text) || !isWord(after) {
			return secretMatch{start: start, end: end}, true
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		from = start + size
	}
	return secretMatch{}, false
}

var privateTag = regexp.MustCompile("</?" + ci("private"))

// secretPatterns are the Python's SECRET_PATTERNS, in order.
var secretPatterns = []secretPattern{
	unanchored(ci(`-----BEGIN [`) + ciClassRange + ` ]*` + ci(`PRIVATE KEY-----`)),
	anchored(ci(`gh`)+`[pPoOuUsSſrR]_[`+ciClassRange+`0-9_]{20,}|`+ci(`github_pat_`)+`[`+ciClassRange+`0-9_]{20,}|`+
		ci(`glpat-`)+`[`+wordClass+`-]{20,}`, "gG", true),
	anchored(ci(`sk-`)+`[`+ciClassRange+`0-9_-]{20,}|(?:`+ci(`AKIA`)+`|`+ci(`ASIA`)+`)[`+ciClassRange+`0-9]{16}|`+
		ci(`npm_`)+`[`+ciClassRange+`0-9]{30,}`, "sSſaAnN", true),
	anchored(ci(`xox`)+`[bBaApPrRsSſ]-[`+ciClassRange+`0-9-]{10,}`, "xX", true),
	jwtPattern,
	anchored(`(?:`+ci(`authorization`)+`[`+spaceClass+`]*[:=][`+spaceClass+`]*|`+ci(`bearer`)+`[`+spaceClass+`]+|(?:`+
		ci(`api`)+`[_-]?`+ci(`key`)+`|`+ci(`token`)+`|`+ci(`secret`)+`|`+ci(`password`)+`)[`+spaceClass+`]*[:=][`+
		spaceClass+`]*)[^`+spaceClass+`]+`, "aAbBtTsSſpP", true),
	urlPattern,
	privatePattern,
}

// credentialName is the Python's KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL (re.I) on a variable's name.
var credentialName = regexp.MustCompile(ci(`KEY`) + `|` + ci(`TOKEN`) + `|` + ci(`SECRET`) + `|` + ci(`PASSWORD`) + `|` +
	ci(`PASSWD`) + `|` + ci(`CREDENTIAL`))

// credentials are the environment's values of credential-named variables of at least 8 characters, in order.
func (a *app) credentials() []string {
	var values []string
	for _, entry := range a.environ {
		name, value, _ := strings.Cut(entry, "=")
		if credentialName.MatchString(name) && utf8.RuneCountInString(value) >= 8 {
			values = append(values, value)
		}
	}
	return values
}

// rejectSecrets refuses text holding likely secret material or a known credential of the environment.
func (a *app) rejectSecrets(text string) error {
	for _, pattern := range secretPatterns {
		if _, found := pattern(text, 0); found {
			return valueError("Possible secret/private material rejected; use its variable name, not the value")
		}
	}
	for _, value := range a.credentials() {
		if strings.Contains(text, value) {
			return valueError("Known environment credential rejected")
		}
	}
	return nil
}

// redact masks likely secrets in mechanical checkpoints instead of rejecting them.
func (a *app) redact(text string) string {
	for _, pattern := range secretPatterns {
		var out strings.Builder
		position := 0
		for position <= len(text) {
			match, found := pattern(text, position)
			if !found {
				break
			}
			out.WriteString(text[position:match.start])
			out.WriteString(match.keep + "[redacted]")
			if match.end == match.start {
				if match.end < len(text) {
					_, size := utf8.DecodeRuneInString(text[match.end:])
					out.WriteString(text[match.end : match.end+size])
					position = match.end + size
					continue
				}
				position = len(text) + 1
				break
			}
			position = match.end
		}
		if position <= len(text) {
			out.WriteString(text[position:])
		}
		text = out.String()
	}
	for _, value := range a.credentials() {
		text = strings.ReplaceAll(text, value, "[redacted]")
	}
	return text
}

// clip is the text cut to limit UTF-8 bytes (a partial character dropped, then trailing whitespace) and marker.
func clip(text string, limit int, marker string) string {
	if len(text) <= limit {
		return text
	}
	// decode(errors="ignore"): an incomplete character at the cut is dropped, not replaced.
	cut := text[:limit]
	for !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return rstrip(cut) + marker
}

// CheckpointLimit bounds a checkpoint's body; RecallBudget a recall's text.
const (
	CheckpointLimit  = 8000
	RecallBudget     = 2000
	CheckpointPrefix = "sessions/"
	CheckpointType   = "session_summary"
)

// condense keeps the sections of a compaction summary that matter for a later session.
func condense(summary string, limit int) string {
	sections := map[string]string{}
	trimmed := strip(summary)
	for _, block := range splitSections(trimmed) {
		heading := ""
		if strings.HasPrefix(block, "## ") {
			heading = lower(strip(splitlines(block)[0][3:]))
		}
		if _, seen := sections[heading]; !seen {
			sections[heading] = strip(block)
		}
	}
	wanted := []string{"goal", "original request", "key decisions", "decisions", "constraints & preferences",
		"constraints", "next steps", "progress", "progress so far", "critical context"}
	var chosen []string
	for _, name := range wanted {
		if block, ok := sections[name]; ok {
			chosen = append(chosen, block)
		}
	}
	if len(chosen) == 0 {
		return clip(trimmed, limit, "\n[...]")
	}
	share := max(400, limit/len(chosen))
	parts := make([]string, len(chosen))
	for index, block := range chosen {
		parts[index] = clip(block, share, "\n[...]")
	}
	return clip(strings.Join(parts, "\n\n"), limit, "\n[...]")
}

// splitSections is re.split(r"(?m)^(?=## )", text): a cut before every line that starts with "## " (a leading
// empty piece when the text starts with one).
func splitSections(text string) []string {
	var pieces []string
	start := 0
	for index := 0; index <= len(text); index++ {
		atLine := index == 0 || text[index-1] == '\n'
		if atLine && strings.HasPrefix(text[index:], "## ") {
			pieces = append(pieces, text[start:index])
			start = index
		}
	}
	return append(pieces, text[start:])
}

var branchJunk = regexp.MustCompile(`[^a-z0-9/_-]+`)

// branchTopic is the checkpoint topic of a branch (sessions/<slug>, "detached" without one).
func branchTopic(branch *string) string {
	name := "detached"
	if branch != nil && *branch != "" {
		name = *branch
	}
	slug := strings.Trim(branchJunk.ReplaceAllString(lower(name), "-"), "-/")
	if slug == "" {
		slug = "detached"
	}
	return CheckpointPrefix + clipRunes(slug, 100)
}

// firstLine is the first line with text (stripped of " -*#"), clipped to limit bytes.
func firstLine(text string, limit int) string {
	for _, line := range splitlines(text) {
		line = strings.Trim(line, " -*#")
		if line != "" {
			return clip(line, limit, " …")
		}
	}
	return ""
}

// bounded refuses blank text, text over limit UTF-8 bytes and text with a NUL.
func bounded(value, label string, limit int) error {
	if strip(value) == "" || len(value) > limit || strings.Contains(value, "\x00") {
		return valueError("Invalid %s: nonblank text of at most %d UTF-8 bytes, no NUL (got %d bytes)", label, limit, len(value))
	}
	return nil
}

// MissingText is save's refusal of an empty note body.
const MissingText = "Missing note text: pipe the curated note on stdin or pass --text-file PATH; " +
	"--evidence is only its source (max 1000 bytes)"

// saveText reads the note body from --text-file or stdin; 4001 bytes are enough to detect overflow.
func (a *app) saveText(textFile string) (string, error) {
	var data []byte
	if textFile != "" && textFile != "-" {
		path := textFile
		if !strings.HasPrefix(path, "/") {
			path = a.cwd + "/" + path
		}
		handle, err := os.Open(path)
		if err == nil {
			data, err = readUpTo(handle, 4001)
			handle.Close()
		}
		if err != nil {
			return "", valueError("Cannot read --text-file: %s", strerror(err))
		}
	} else {
		if a.stdinTTY {
			return "", valueError("Supply the curated note on stdin or with --text-file PATH, not an interactive transcript")
		}
		var err error
		if data, err = readUpTo(a.stdin, 4001); err != nil {
			return "", err
		}
	}
	if !utf8.Valid(data) {
		return "", valueError("Invalid text: note body must be UTF-8")
	}
	text := string(data)
	if strip(text) == "" {
		return "", valueError(MissingText)
	}
	return text, nil
}

// readUpTo reads at most limit bytes.
func readUpTo(reader io.Reader, limit int64) ([]byte, error) {
	if reader == nil {
		return nil, nil
	}
	return io.ReadAll(io.LimitReader(reader, limit))
}

// strerror is an OSError's strerror: the C library's message for its errno.
func strerror(err error) string {
	var errno interface{ Error() string }
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		errno = pathErr.Err
	} else {
		errno = err
	}
	message := errno.Error()
	if message == "" {
		return message
	}
	return strings.ToUpper(message[:1]) + message[1:]
}
