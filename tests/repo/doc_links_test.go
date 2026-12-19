package repo

// The port of test_doc_links.py (#312): repository Markdown links stay valid without depending on a renderer or
// network.
//
// The checker reads the Markdown sources (docs, the root documents, skills, tool and Pi package READMEs) and checks
// every inline link or image ([text](dest), ![alt](dest)) and every reference definition ([label]: dest) whose
// destination is relative: the target must exist inside the repository, and a fragment must name an anchor of the
// target. Anchors of a Markdown target: ATX headings slugged as github-slugger does and <a id|name="...">; a fragment
// on any other file: #L<n> or #L<n>-L<m> when the lines exist; any other fragment there, and any fragment on a
// directory, is an error. Not checked: http, https and mailto URLs, scheme-relative // URLs, absolute / paths. The
// known limits are the Python's (its docstring): fences open at any indentation, code spans and links are matched
// within a paragraph, reference uses are not checked against the definitions, raw HTML links and setext headings are
// not read. Offsets are bytes here where the Python's are characters: every syntax character is ASCII, so the two
// agree; a word character is a Unicode letter, number or underscore (Python's \w).

import (
	"bytes"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

var (
	docFence              = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})(.*)$")
	docHeading            = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
	docExplicitAnchor     = regexp.MustCompile(`(?i)<a\b[^>]*\b(?:id|name)\s*=\s*(?:"([^"]*?)"|'([^']*?)')`)
	docReferenceDef       = regexp.MustCompile(`^ {0,3}\[((?:[^\]\\]|\\.)+)\]:(.*)$`)
	docLineFragment       = regexp.MustCompile(`^L(\d+)(?:-L(\d+))?$`)
	docEscaped            = regexp.MustCompile("\\\\([!-/:-@\\[-`{-~])")
	docHeadingLink        = regexp.MustCompile(`!?\[([^\[\]]*)\](?:\([^()]*\)|\[[^\[\]]*\])`)
	docTag                = regexp.MustCompile(`<[^>]+>`)
	docExternalSchemes    = []string{"http", "https", "mailto"}
	docEscapedUnderscore  = ""
	docMarkdownSuffixes   = []string{".md", ".markdown"}
	docSkippedDirectories = []string{"node_modules"}
)

// markdownSources is the checked Markdown under root, without vendored or hidden directories.
func markdownSources(t testing.TB, root string) []string {
	t.Helper()
	var found []string
	add := func(path string) {
		if isFile(path) {
			found = append(found, path)
		}
	}
	walk := func(dir string, keep func(relative string) bool) {
		if !isDir(dir) {
			return
		}
		for _, path := range walkFiles(t, dir, nil) {
			if keep(rel(t, dir, path)) {
				add(path)
			}
		}
	}
	walk(filepath.Join(root, "docs"), func(relative string) bool { return strings.HasSuffix(relative, ".md") })
	walk(filepath.Join(root, "skills"), func(relative string) bool { return strings.HasSuffix(relative, ".md") })
	walk(filepath.Join(root, "tools"), func(relative string) bool { return filepath.Base(relative) == "README.md" })
	for _, name := range []string{"README.md", "AGENTS.md", "CONTRIBUTING.md"} {
		add(filepath.Join(root, name))
	}
	for _, path := range glob(t, root, "pi-packages/*/README.md") {
		add(path)
	}
	var sources []string
	for _, path := range found {
		parts := strings.Split(rel(t, root, path), "/")
		if !slices.ContainsFunc(parts[:len(parts)-1], func(part string) bool {
			return slices.Contains(docSkippedDirectories, part) || strings.HasPrefix(part, ".")
		}) {
			sources = append(sources, path)
		}
	}
	slices.Sort(sources)
	return slices.Compact(sources)
}

// withoutFencedCode blanks fenced blocks, keeping one (empty) line per original line so line numbers stay exact.
func withoutFencedCode(text string) string {
	lines := pySplitLines(text)
	fence := ""
	for index, line := range lines {
		match := docFence.FindStringSubmatch(line)
		if fence == "" {
			if match != nil && !(match[1][0] == '`' && strings.Contains(match[2], "`")) {
				fence = match[1]
				lines[index] = ""
			}
			continue
		}
		if match != nil && match[1][0] == fence[0] && len(match[1]) >= len(fence) && strings.TrimSpace(match[2]) == "" {
			fence = ""
		}
		lines[index] = ""
	}
	return strings.Join(lines, "\n")
}

// pySplitLines is Python's str.splitlines for the line endings Markdown sources use (\n, \r\n, \r).
func pySplitLines(text string) []string {
	lines := splitLines(text)
	if lines == nil {
		return []string{}
	}
	return lines
}

type codeSegment struct {
	code bool
	raw  string
}

// closingRun is the end of the first backtick run of exactly n backticks at or after from, or -1.
func closingRun(text string, from, n int) int {
	for index := from; index < len(text); {
		if text[index] != '`' || (index > 0 && text[index-1] == '`') {
			index++
			continue
		}
		end := index
		for end < len(text) && text[end] == '`' {
			end++
		}
		if end-index == n {
			return end
		}
		index = end
	}
	return -1
}

// codeSpanSegments splits text into (code, raw) segments; a backtick run opens a span only if a run of equal length
// closes it.
func codeSpanSegments(text string) []codeSegment {
	var segments []codeSegment
	plainStart, index := 0, 0
	for index < len(text) {
		if text[index] == '\\' {
			index += 2
			continue
		}
		if text[index] != '`' {
			index++
			continue
		}
		runEnd := index
		for runEnd < len(text) && text[runEnd] == '`' {
			runEnd++
		}
		closing := closingRun(text, runEnd, runEnd-index)
		if closing < 0 {
			index = runEnd
			continue
		}
		segments = append(segments, codeSegment{false, text[plainStart:index]}, codeSegment{true, text[index:closing]})
		plainStart, index = closing, closing
	}
	segments = append(segments, codeSegment{false, text[min(plainStart, len(text)):]})
	var found []codeSegment
	for _, segment := range segments {
		if segment.raw != "" {
			found = append(found, segment)
		}
	}
	return found
}

// maskCodeSpans replaces code spans with spaces, keeping offsets and newlines.
func maskCodeSpans(text string) string {
	var out strings.Builder
	for _, segment := range codeSpanSegments(text) {
		if !segment.code {
			out.WriteString(segment.raw)
			continue
		}
		for index := 0; index < len(segment.raw); index++ {
			if segment.raw[index] == '\n' {
				out.WriteByte('\n')
			} else {
				out.WriteByte(' ')
			}
		}
	}
	return out.String()
}

func isAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

func isWordRune(r rune) bool { return isAlnum(r) || r == '_' }

// dropEdgeUnderscores removes the underscore runs Python's (?<![^\W_])_+|_+(?![^\W_]) matches: every run but a
// single underscore between two letters or numbers.
func dropEdgeUnderscores(text string) string {
	runes := []rune(text)
	var out []rune
	for index := 0; index < len(runes); {
		if runes[index] != '_' {
			out = append(out, runes[index])
			index++
			continue
		}
		end := index
		for end < len(runes) && runes[end] == '_' {
			end++
		}
		if end-index == 1 && index > 0 && isAlnum(runes[index-1]) && end < len(runes) && isAlnum(runes[end]) {
			out = append(out, '_')
		}
		index = end
	}
	return string(out)
}

// headingText is the rendered text of a heading's inline Markdown.
func headingText(heading string) string {
	var parts []string
	for _, segment := range codeSpanSegments(heading) {
		if segment.code {
			content := strings.Trim(segment.raw, "`")
			if len(content) > 1 && content[0] == ' ' && content[len(content)-1] == ' ' && strings.TrimSpace(content) != "" {
				content = content[1 : len(content)-1]
			}
			parts = append(parts, content)
			continue
		}
		plain := docEscaped.ReplaceAllStringFunc(segment.raw, func(match string) string {
			if match[1:] == "_" {
				return docEscapedUnderscore
			}
			return match[1:]
		})
		for previous := ""; previous != plain; {
			previous = plain
			plain = docHeadingLink.ReplaceAllString(plain, "$1")
		}
		plain = html.UnescapeString(docTag.ReplaceAllString(plain, ""))
		plain = dropEdgeUnderscores(plain)
		parts = append(parts, strings.ReplaceAll(plain, docEscapedUnderscore, "_"))
	}
	return strings.Join(parts, "")
}

// githubSlug applies github-slugger's rule to a heading's rendered text (before duplicate suffixes).
func githubSlug(heading string) string {
	var out strings.Builder
	for _, r := range strings.ToLower(headingText(heading)) {
		if isWordRune(r) || r == '-' || r == ' ' {
			out.WriteRune(r)
		}
	}
	return strings.ReplaceAll(out.String(), " ", "-")
}

// pyUnquote is urllib.parse.unquote: %XX sequences decoded, invalid ones kept, the bytes read as UTF-8 with
// replacement.
func pyUnquote(text string) string {
	if !strings.Contains(text, "%") {
		return text
	}
	var out []byte
	for index := 0; index < len(text); index++ {
		if text[index] == '%' && index+3 <= len(text) {
			if value, err := strconv.ParseUint(text[index+1:index+3], 16, 8); err == nil && !strings.ContainsAny(text[index+1:index+3], "+-_") {
				out = append(out, byte(value))
				index += 2
				continue
			}
		}
		out = append(out, text[index])
	}
	return strings.ToValidUTF8(string(out), "�")
}

// docAnchors is the GitHub heading IDs and explicit HTML anchors of one Markdown file.
func docAnchors(t testing.TB, path string) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	occurrences := map[string]int{}
	for _, line := range strings.Split(withoutFencedCode(readFile(t, path)), "\n") {
		if heading := docHeading.FindStringSubmatch(line); heading != nil {
			if slug := githubSlug(heading[2]); slug != "" {
				unique := slug
				for {
					if _, taken := occurrences[unique]; !taken {
						break
					}
					occurrences[slug]++
					unique = fmt.Sprintf("%s-%d", slug, occurrences[slug])
				}
				occurrences[unique] = 0
				found[unique] = true
			}
		}
		for _, match := range docExplicitAnchor.FindAllStringSubmatch(maskCodeSpans(line), -1) {
			found[pyUnquote(match[1]+match[2])] = true
		}
	}
	return found
}

// escapedAt reports whether text[index] follows an odd number of backslashes.
func escapedAt(text string, index int) bool {
	backslashes := 0
	for index-backslashes > 0 && text[index-backslashes-1] == '\\' {
		backslashes++
	}
	return backslashes%2 == 1
}

// hasLinkText reports whether the ] at close balances an unescaped [ before it.
func hasLinkText(text string, close int) bool {
	depth := 0
	for index := close; index >= 0; index-- {
		if (text[index] == '[' || text[index] == ']') && !escapedAt(text, index) {
			if text[index] == ']' {
				depth++
			} else {
				depth--
			}
			if depth == 0 {
				return true
			}
		}
	}
	return false
}

func skipSpace(text string, index int) int {
	for index < len(text) && (text[index] == ' ' || text[index] == '\t' || text[index] == '\n') {
		index++
	}
	return index
}

// isSpaceAt reports whether the character at index is whitespace (Python's str.isspace).
func isSpaceAt(text string, index int) bool {
	r, _ := utf8.DecodeRuneInString(text[index:])
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// linkDestination parses `dest "title")` from index: the destination and the offset after ), or ok false.
func linkDestination(text string, index int) (string, int, bool) {
	index = skipSpace(text, index)
	var destination string
	if index < len(text) && text[index] == '<' {
		end := strings.IndexByte(text[index+1:], '>')
		if end < 0 || strings.Contains(text[index+1:index+1+end], "\n") {
			return "", 0, false
		}
		destination, index = text[index+1:index+1+end], index+1+end+1
	} else {
		start, depth := index, 0
		for index < len(text) && !isSpaceAt(text, index) {
			if text[index] == '\\' {
				index += 2
				continue
			}
			if text[index] == '(' {
				depth++
			} else if text[index] == ')' {
				if depth == 0 {
					break
				}
				depth--
			}
			index++
		}
		if depth != 0 {
			return "", 0, false
		}
		destination = text[start:min(index, len(text))]
	}
	index = skipSpace(text, index)
	if index < len(text) && strings.IndexByte(`"'(`, text[index]) >= 0 {
		closing := text[index]
		if closing == '(' {
			closing = ')'
		}
		index++
		for index < len(text) && text[index] != closing {
			if text[index] == '\\' {
				index += 2
			} else {
				index++
			}
		}
		if index >= len(text) {
			return "", 0, false
		}
		index = skipSpace(text, index+1)
	}
	if index < len(text) && text[index] == ')' {
		return docEscaped.ReplaceAllString(destination, "$1"), index + 1, true
	}
	return "", 0, false
}

type docLink struct {
	line        int
	destination string
}

// inlineLinks is the (offset, destination) of every inline link and image of a paragraph whose code spans are
// masked.
func inlineLinks(paragraph string) [][2]any {
	var links [][2]any
	index := 0
	for {
		found := strings.Index(paragraph[index:], "](")
		if found < 0 {
			return links
		}
		close := index + found
		index = close + 2
		if escapedAt(paragraph, close) || !hasLinkText(paragraph, close) {
			continue
		}
		if destination, next, ok := linkDestination(paragraph, close+2); ok {
			links = append(links, [2]any{close, destination})
			index = next
		}
	}
}

func referenceDestination(rest string) string {
	if strings.HasPrefix(rest, "<") {
		inner, _, _ := strings.Cut(rest[1:], ">")
		return docEscaped.ReplaceAllString(inner, "$1")
	}
	return docEscaped.ReplaceAllString(strings.Fields(rest)[0], "$1")
}

// markdownLinks is the (line number, destination) of every inline link, image and reference definition outside
// code, sorted.
func markdownLinks(text string) []docLink {
	lines := strings.Split(withoutFencedCode(text), "\n")
	var links []docLink
	for start := 0; start < len(lines); {
		if strings.TrimSpace(lines[start]) == "" {
			start++
			continue
		}
		end := start
		for end < len(lines) && strings.TrimSpace(lines[end]) != "" {
			end++
		}
		paragraph := maskCodeSpans(strings.Join(lines[start:end], "\n"))
		for _, link := range inlineLinks(paragraph) {
			offset := link[0].(int)
			links = append(links, docLink{start + 1 + strings.Count(paragraph[:offset], "\n"), link[1].(string)})
		}
		paragraphLines := strings.Split(paragraph, "\n")
		for index, line := range paragraphLines {
			definition := docReferenceDef.FindStringSubmatch(line)
			if definition == nil || strings.HasPrefix(definition[1], "^") {
				continue
			}
			rest := strings.TrimSpace(definition[2])
			if rest == "" && index+1 < len(paragraphLines) {
				rest = strings.TrimSpace(paragraphLines[index+1])
			}
			if rest != "" {
				links = append(links, docLink{start + 1 + index, referenceDestination(rest)})
			}
		}
		start = end
	}
	slices.SortFunc(links, func(a, b docLink) int {
		if a.line != b.line {
			return a.line - b.line
		}
		return strings.Compare(a.destination, b.destination)
	})
	return links
}

// splitURL is urllib.parse.urlsplit's scheme, path and fragment of a link destination.
func splitURL(destination string) (scheme, path, fragment string) {
	rest := destination
	if colon := strings.IndexByte(destination, ':'); colon > 0 && isASCIILetter(destination[0]) &&
		strings.Trim(destination[:colon], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+-.") == "" {
		scheme, rest = strings.ToLower(destination[:colon]), destination[colon+1:]
	}
	if strings.HasPrefix(rest, "//") {
		end := strings.IndexAny(rest[2:], "/?#")
		if end < 0 {
			rest = ""
		} else {
			rest = rest[2+end:]
		}
	}
	rest, fragment, _ = strings.Cut(rest, "#")
	path, _, _ = strings.Cut(rest, "?")
	return scheme, path, fragment
}

func isASCIILetter(char byte) bool {
	return (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z')
}

// destinationError is why a link destination in source (under root) is broken, or "".
func destinationError(t testing.TB, root, source, destination string) string {
	t.Helper()
	if destination == "" {
		return "empty link destination"
	}
	scheme, path, rawFragment := splitURL(destination)
	if slices.Contains(docExternalSchemes, scheme) || strings.HasPrefix(destination, "//") {
		return ""
	}
	targetName := pyUnquote(path)
	if strings.HasPrefix(targetName, "/") {
		return ""
	}
	target := source
	if targetName != "" {
		target = filepath.Clean(filepath.Join(filepath.Dir(source), targetName))
	}
	if relative, err := filepath.Rel(root, target); err != nil || !filepath.IsLocal(relative) && relative != "." {
		return "target escapes the repository"
	}
	info, err := os.Stat(target)
	if err != nil {
		return "target does not exist"
	}
	fragment := pyUnquote(rawFragment)
	if fragment == "" {
		return ""
	}
	if info.IsDir() {
		return "fragment on a directory"
	}
	if slices.Contains(docMarkdownSuffixes, strings.ToLower(filepath.Ext(target))) {
		if docAnchors(t, target)[fragment] {
			return ""
		}
		return "anchor does not exist"
	}
	lines := docLineFragment.FindStringSubmatch(fragment)
	if lines == nil {
		return "fragment on a non-Markdown target (only #L<n> or #L<n>-L<m>)"
	}
	first, _ := strconv.Atoi(lines[1])
	last := first
	if lines[2] != "" {
		last, _ = strconv.Atoi(lines[2])
	}
	data, _ := os.ReadFile(target)
	count := len(bytesSplitLines(data))
	if !(1 <= first && first <= last && last <= count) {
		return "line anchor out of range"
	}
	return ""
}

// bytesSplitLines is Python's bytes.splitlines (\n, \r\n and \r).
func bytesSplitLines(data []byte) [][]byte {
	data = bytes.ReplaceAll(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), []byte("\r"), []byte("\n"))
	if len(data) == 0 {
		return nil
	}
	return bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
}

// linkErrors is the source:line -> target diagnostics of a Markdown source's broken relative links and anchors.
func linkErrors(t testing.TB, root, source string) []string {
	t.Helper()
	relative := rel(t, root, source)
	var errors []string
	for _, link := range markdownLinks(readFile(t, source)) {
		if problem := destinationError(t, root, source, link.destination); problem != "" {
			shown := link.destination
			if shown == "" {
				shown = "()"
			}
			errors = append(errors, fmt.Sprintf("%s:%d -> %s: %s", relative, link.line, shown, problem))
		}
	}
	return errors
}

func TestEveryRelativeMarkdownLinkAndAnchorResolves(t *testing.T) {
	root := repoRoot(t)
	sources := markdownSources(t, root)
	if len(sources) < 20 {
		t.Fatalf("only %d Markdown sources", len(sources))
	}
	var errors []string
	for _, source := range sources {
		errors = append(errors, linkErrors(t, root, source)...)
	}
	if len(errors) > 0 {
		t.Error(strings.Join(errors, "\n"))
	}
}

// The checker's own rules, one case per input of the review of #139.

func linkRepo(t *testing.T) string {
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func errorsIn(t *testing.T, root, text, name string) []string {
	t.Helper()
	source := filepath.Join(root, name)
	writeFile(t, source, text)
	return linkErrors(t, root, source)
}

func expectLinkErrors(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestHeadingAnchorFollowsGitHubSlugs(t *testing.T) {
	for _, check := range [][3]string{
		{"## `lane_wait`", "lane_wait", "lanewait"},
		{"### Orchestrator and lanes (`pi_aliases`)", "orchestrator-and-lanes-pi_aliases", "orchestrator-and-lanes-pialiases"},
		{"## Foo & Bar", "foo--bar", "foo-bar"},
		{"## Install / sync", "install--sync", "install-sync"},
		{"## Foo 🚀 Bar", "foo--bar", "foo-bar"},
		{"## 🚀 Launch", "-launch", "launch"},
		{"## See [docs](b.md)", "see-docs", "see-docsbmd"},
		{"## ![logo](b.md) Name", "logo-name", "logob.md-name"},
		{"## <span>Tagged</span> heading", "tagged-heading", "spantaggedspan-heading"},
		{"## _Note_ on **bold**", "note-on-bold", "_note_-on-bold"},
		{"## C# ##", "c", "c-"},
	} {
		root := linkRepo(t)
		writeFile(t, filepath.Join(root, "b.md"), "")
		text := check[0] + "\n\n[ok](#" + check[1] + ")\n[wrong](#" + check[2] + ")\n"
		expectLinkErrors(t, errorsIn(t, root, text, "a.md"), "a.md:4 -> #"+check[2]+": anchor does not exist")
	}
}

func TestLineNumbersSurviveFencedCode(t *testing.T) {
	text := "```sh\necho 1\necho 2\necho 3\n```\n[broken](missing.md)\n"
	expectLinkErrors(t, errorsIn(t, linkRepo(t), text, "a.md"), "a.md:6 -> missing.md: target does not exist")
}

func TestEmptyDestinationIsReported(t *testing.T) {
	expectLinkErrors(t, errorsIn(t, linkRepo(t), "[empty]() and [angle](<>)\n", "a.md"),
		"a.md:1 -> (): empty link destination", "a.md:1 -> (): empty link destination")
}

func TestFragmentOnDirectoryIsReported(t *testing.T) {
	root := linkRepo(t)
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	expectLinkErrors(t, errorsIn(t, root, "[sub](sub/) [readme](sub/#readme)\n", "a.md"),
		"a.md:1 -> sub/#readme: fragment on a directory")
}

func TestFragmentOnBinaryFileIsReported(t *testing.T) {
	root := linkRepo(t)
	if err := os.WriteFile(filepath.Join(root, "img.png"), []byte("\x89PNG\r\n\x1a\n\xff\xfe"), 0o644); err != nil {
		t.Fatal(err)
	}
	expectLinkErrors(t, errorsIn(t, root, "![img](img.png) [top](img.png#top)\n", "a.md"),
		"a.md:1 -> img.png#top: fragment on a non-Markdown target (only #L<n> or #L<n>-L<m>)")
}

func TestLineAnchorsOnNonMarkdownFiles(t *testing.T) {
	root := linkRepo(t)
	writeFile(t, filepath.Join(root, "foo.py"), "# comment\nx = 1\n")
	text := "[a](foo.py#L1) [b](foo.py#L1-L2)\n[c](foo.py#L3)\n[d](foo.py#comment)\n"
	expectLinkErrors(t, errorsIn(t, root, text, "a.md"), "a.md:2 -> foo.py#L3: line anchor out of range",
		"a.md:3 -> foo.py#comment: fragment on a non-Markdown target (only #L<n> or #L<n>-L<m>)")
}

func TestReferenceDefinitionsAreChecked(t *testing.T) {
	root := linkRepo(t)
	writeFile(t, filepath.Join(root, "ok.md"), "# Top\n")
	text := "See [guide][g], [missing][] and [fine][f].[^1]\n\n" +
		"[g]: missing.md\n[missing]: <nope.md> \"title\"\n[f]: ok.md#top\n[^1]: a footnote, not a link\n"
	expectLinkErrors(t, errorsIn(t, root, text, "a.md"), "a.md:3 -> missing.md: target does not exist",
		"a.md:4 -> nope.md: target does not exist")
}

func TestTargetOutsideTheRepositoryIsAnError(t *testing.T) {
	root := linkRepo(t)
	writeFile(t, filepath.Join(filepath.Dir(root), "outside.md"), "# Outside\n")
	expectLinkErrors(t, errorsIn(t, root, "[out](../../outside.md)\n", "docs/a.md"),
		"docs/a.md:1 -> ../../outside.md: target escapes the repository")
}

func TestNestedToolReadmesAndDocsAreSources(t *testing.T) {
	root := linkRepo(t)
	for _, name := range []string{"docs/a.md", "docs/sub/b.md", "tools/gpu/README.md", "tools/gpu/catalog/README.md",
		"tools/gpu/node_modules/x/README.md", "pi-packages/pi-loomatic-core/README.md"} {
		writeFile(t, filepath.Join(root, name), "")
	}
	var found []string
	for _, path := range markdownSources(t, root) {
		found = append(found, rel(t, root, path))
	}
	want := []string{"docs/a.md", "docs/sub/b.md", "pi-packages/pi-loomatic-core/README.md", "tools/gpu/README.md",
		"tools/gpu/catalog/README.md"}
	if !slices.Equal(found, want) {
		t.Errorf("got %v", found)
	}
}

func TestFencesAndCodeSpans(t *testing.T) {
	for _, check := range []struct {
		text string
		want []string
	}{
		{"```inline `code` ```\n\n[broken](missing.md)\n", []string{"a.md:3 -> missing.md: target does not exist"}},
		{"```markdown\n```sh\n# [example](not-real.md)\n```\n````\n", nil},
		{"````markdown\n```sh\n# [example](not-real.md)\n```\n````\n", nil},
		{"Run `foo\n[not-a-link](missing.md)` now.\n", nil},
		{"Literal \\` [broken](missing.md) and \\` end.\n", []string{"a.md:1 -> missing.md: target does not exist"}},
	} {
		expectLinkErrors(t, errorsIn(t, linkRepo(t), check.text, "a.md"), check.want...)
	}
}

func TestInlineLinkDestinations(t *testing.T) {
	for _, check := range []struct {
		text string
		want []string
	}{
		{"[broken](missing.md \"see (note\")\n", []string{"a.md:1 -> missing.md: target does not exist"}},
		{"[broken](<missing).md>)\n", []string{"a.md:1 -> missing).md: target does not exist"}},
		{"[broken](\nmissing.md\n)\n", []string{"a.md:1 -> missing.md: target does not exist"}},
		{"[a\nb](missing.md)\n", []string{"a.md:2 -> missing.md: target does not exist"}},
		{"Prose ends a parenthesis](missing.md) without brackets.\n", nil},
		{"Escaped \\[text](missing.md) is no link.\n", nil},
		{"[ok](b.md 'title') [ok](b%20c.md?plain=1#top) ![ok](b.md) [ok](foo(1).md)\n", nil},
	} {
		root := linkRepo(t)
		writeFile(t, filepath.Join(root, "b.md"), "")
		writeFile(t, filepath.Join(root, "b c.md"), "# Top\n")
		writeFile(t, filepath.Join(root, "foo(1).md"), "")
		expectLinkErrors(t, errorsIn(t, root, check.text, "a.md"), check.want...)
	}
}

func TestAnchorExtraction(t *testing.T) {
	for _, check := range []struct {
		text, anchor string
		valid        bool
	}{
		{"`# fake heading`\n", "fake-heading", false},
		{"Use `<a id=\"fake\"></a>` here.\n", "fake", false},
		{"<a id=\"real\"></a>\n", "real", true},
		{"## Foo\n## Foo 1\n## Foo\n", "foo-2", true},
		{"```\n# Not a heading\n```\n", "not-a-heading", false},
	} {
		root := linkRepo(t)
		writeFile(t, filepath.Join(root, "b.md"), check.text)
		var want []string
		if !check.valid {
			want = []string{"a.md:1 -> b.md#" + check.anchor + ": anchor does not exist"}
		}
		expectLinkErrors(t, errorsIn(t, root, "[x](b.md#"+check.anchor+")\n", "a.md"), want...)
	}
}
