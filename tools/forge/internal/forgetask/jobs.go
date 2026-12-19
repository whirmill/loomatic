package forgetask

// finish's opt-in expected-jobs check: the path-filtered jobs a PR's changes call for passed on its head (the
// former Python's forge/jobs.py, removed by #307).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/tools/forge/internal/pyjson"
)

// classBody is what a [...] class may list: letters and digits, or ranges within a-z, A-Z or 0-9.
var classBody = regexp.MustCompile(`^(?:[a-z]-[a-z]|[A-Z]-[A-Z]|[0-9]-[0-9]|[A-Za-z0-9])+$`)

// compilePattern is one GitHub `paths` pattern (without its leading !) as a regular expression over a whole path.
// `*` matches within one path segment, `**` across segments (`**/` also matches no directory), `?` and `+` make the
// preceding character (or class) optional or repeated, `[...]` is a class, `\` escapes. Forms GitHub does not
// document (a quantifier after a wildcard or at the start, braces, `***`, an open class) are an error.
func compilePattern(pattern string) (*regexp.Regexp, error) {
	var out strings.Builder
	quantifiable := false
	for index := 0; index < len(pattern); {
		char := pattern[index]
		if char == '*' {
			stars := len(pattern) - index - len(strings.TrimLeft(pattern[index:], "*"))
			if stars > 2 {
				return nil, errors.New("more than two consecutive `*`")
			}
			if stars == 2 {
				atSegment := index == 0 || pattern[index-1] == '/'
				if atSegment && strings.HasPrefix(pattern[index+2:], "/") {
					out.WriteString("(?:.*/)?")
					index += 3
				} else {
					out.WriteString(".*")
					index += 2
				}
			} else {
				out.WriteString("[^/]*")
				index++
			}
			quantifiable = false
			continue
		}
		switch {
		case char == '?' || char == '+':
			if !quantifiable {
				return nil, fmt.Errorf("`%c` must follow a character or a class", char)
			}
			out.WriteByte(char)
			quantifiable = false
		case char == '[':
			end := strings.IndexByte(pattern[index+1:], ']')
			body := ""
			if end >= 0 {
				end += index + 1
				body = pattern[index+1 : end]
			}
			if !classBody.MatchString(body) {
				return nil, errors.New("a class lists letters, digits and ranges within a-z, A-Z or 0-9, and closes with ]")
			}
			out.WriteString("[" + body + "]")
			index = end
			quantifiable = true
		case char == '\\':
			if index+1 == len(pattern) {
				return nil, errors.New("a trailing `\\`")
			}
			index++
			out.WriteString(quoteRune(pattern[index:]))
			index += runeLen(pattern[index:]) - 1
			quantifiable = true
		case char == '{' || char == '}':
			return nil, errors.New("braces are not GitHub filter syntax")
		default:
			out.WriteString(quoteRune(pattern[index:]))
			index += runeLen(pattern[index:]) - 1
			quantifiable = true
		}
		index++
	}
	return regexp.Compile(`^(?:` + out.String() + `)$`)
}

// quoteRune is the first character of text as a literal (one group, so a following ? or + applies to all of it).
func quoteRune(text string) string {
	size := runeLen(text)
	quoted := regexp.QuoteMeta(text[:size])
	if size > 1 {
		return "(?:" + quoted + ")"
	}
	return quoted
}

func runeLen(text string) int {
	for index := range text {
		if index > 0 {
			return index
		}
	}
	return len(text)
}

type pathRule struct {
	negated bool
	regex   *regexp.Regexp
}

// matcher is (negated, regex) per pattern, in order (the patterns are validated already).
func matcher(patterns []string) []pathRule {
	rules := make([]pathRule, len(patterns))
	for index, pattern := range patterns {
		negated := strings.HasPrefix(pattern, "!")
		regex, err := compilePattern(strings.TrimPrefix(pattern, "!"))
		if err != nil {
			raise("ValueError", "%s", err)
		}
		rules[index] = pathRule{negated, regex}
	}
	return rules
}

// matches is GitHub's ordered rule: the last pattern that matches decides; a negated one excludes the path.
func matches(rules []pathRule, path string) bool {
	included := false
	for _, rule := range rules {
		if rule.regex.MatchString(path) {
			included = !rule.negated
		}
	}
	return included
}

// tableKeys is ", ".join(sorted(table)) for a table, else its type's name.
func tableKeys(value any) string {
	table, ok := value.(object)
	if !ok {
		return typeName(value)
	}
	keys := slices.Clone(table.Keys())
	slices.Sort(keys)
	return strings.Join(keys, ", ")
}

func hasExactly(value any, keys ...string) bool {
	table, ok := value.(object)
	if !ok || table.Len() != len(keys) {
		return false
	}
	for _, key := range keys {
		if !table.Has(key) {
			return false
		}
	}
	return true
}

// validPatterns checks a paths list's patterns: not only negations, each one supported.
func validPatterns(paths []string, where string) error {
	allNegated := true
	for _, path := range paths {
		allNegated = allNegated && strings.HasPrefix(path, "!")
	}
	if allNegated {
		return stopf("%s: paths needs a pattern without ! (a negation only excludes)", where)
	}
	for _, pattern := range paths {
		if _, err := compilePattern(strings.TrimPrefix(pattern, "!")); err != nil {
			return stopf("%s: unsupported path pattern %s: %s", where, repr(pattern), err)
		}
	}
	return nil
}

// parseExpectedJobs is the [[expected_jobs]] entries of a policy; none when the key is absent.
func parseExpectedJobs(data object) ([]ExpectedJobs, error) {
	entries, ok := data.Get("expected_jobs")
	if !ok {
		return nil, nil
	}
	where := configPath + ": [[expected_jobs]]"
	listed, isList := entries.([]any)
	if !isList || len(listed) == 0 {
		return nil, stopf("%s must be one or more tables with workflow, jobs and paths", where)
	}
	var parsed []ExpectedJobs
	for number, entry := range listed {
		if !hasExactly(entry, "workflow", "jobs", "paths") {
			return nil, stopf("%s entry %d needs exactly workflow, jobs and paths (got %s)", where, number+1,
				tableKeys(entry))
		}
		workflowValue := get(entry, "workflow")
		workflow, isText := workflowValue.(string)
		if !isText || !strings.HasPrefix(workflow, ".github/workflows/") {
			return nil, stopf("%s entry %d: workflow must be a file under .github/workflows/ (got %s)", where,
				number+1, repr(workflowValue))
		}
		jobs, valid := nonEmptyStrings(get(entry, "jobs"), true)
		if !valid {
			return nil, stopf("%s %s: jobs must be a non-empty list of distinct names", where, workflow)
		}
		paths, valid := nonEmptyStrings(get(entry, "paths"), true)
		if !valid {
			return nil, stopf("%s %s: paths must be a non-empty list of distinct names", where, workflow)
		}
		if err := validPatterns(paths, where+" "+workflow); err != nil {
			return nil, err
		}
		for _, earlier := range parsed {
			if earlier.Workflow == workflow {
				return nil, stopf("%s: %s is listed twice", where, workflow)
			}
		}
		parsed = append(parsed, ExpectedJobs{workflow, jobs, paths})
	}
	return parsed, nil
}

func undeterminable(format string, args ...any) error {
	return stopf("expected jobs (expected_jobs in %s): the affected set is undeterminable: %s; nothing was merged",
		configPath, fmt.Sprintf(format, args...))
}

// changedPaths is (merge base, paths changed between it and head), after checking that head contains the current
// base tip.
func (a *app) changedPaths(repo *Repo, pr any, head string) (string, []string, error) {
	base := itemStr(pr, "baseRefName")
	ref := "refs/remotes/" + repo.Remote + "/" + base
	fetched, err := a.run("", false, "git", "fetch", "--quiet", repo.Remote, "+refs/heads/"+base+":"+ref)
	if err != nil {
		return "", nil, err
	}
	if fetched.code != 0 {
		return "", nil, undeterminable("cannot fetch %s/%s: %s", repo.Remote, base, pyStrip(fetched.stderr))
	}
	have := func() (bool, error) {
		out, err := a.run("", false, "git", "cat-file", "-e", head+"^{commit}")
		return err == nil && out.code == 0, err
	}
	ok, err := have()
	if err != nil {
		return "", nil, err
	}
	if !ok {
		if _, err := a.run("", false, "git", "fetch", "--quiet", repo.Remote, "refs/heads/"+itemStr(pr, "headRefName")); err != nil {
			return "", nil, err
		}
		if ok, err = have(); err != nil {
			return "", nil, err
		}
	}
	if !ok {
		return "", nil, undeterminable("cannot read the head %s from %s", cut(head, 12), repo.Remote)
	}
	tipOut, err := a.run("", false, "git", "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", nil, err
	}
	tip := pyStrip(tipOut.stdout)
	if tip == "" {
		return "", nil, undeterminable("cannot read %s/%s", repo.Remote, base)
	}
	contained, err := a.run("", false, "git", "merge-base", "--is-ancestor", tip, head)
	if err != nil {
		return "", nil, err
	}
	if contained.code == 1 {
		return "", nil, stopf("the head %s does not contain the current %s tip %s: its runs did not test what the "+
			"merge would produce; update the branch, let its checks run and verify the new head", cut(head, 12), base,
			cut(tip, 12))
	}
	mergeBase, err := a.run("", false, "git", "merge-base", tip, head)
	if err != nil {
		return "", nil, err
	}
	if contained.code != 0 || mergeBase.code != 0 {
		return "", nil, undeterminable("cannot relate the head %s to %s at %s", cut(head, 12), base, cut(tip, 12))
	}
	point := pyStrip(mergeBase.stdout)
	diff, err := a.run("", false, "git", "diff", "--name-only", "--no-renames", "-z", point, head)
	if err != nil {
		return "", nil, err
	}
	if diff.code != 0 {
		return "", nil, undeterminable("git diff %s %s failed: %s", cut(point, 12), cut(head, 12), pyStrip(diff.stderr))
	}
	return point, nonEmpty(strings.Split(diff.stdout, "\x00")), nil
}

func nonEmpty(values []string) []string {
	var out []string
	for _, value := range values {
		if value != "" {
			out = append(out, value)
		}
	}
	return out
}

// decodePages reads one JSON document after another (gh api --paginate's output), as raw_decode in a loop.
func decodePages(text string) ([]any, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var pages []any
	for {
		var raw json.RawMessage
		err := decoder.Decode(&raw)
		if errors.Is(err, io.EOF) {
			return pages, nil
		}
		if err != nil {
			return nil, err
		}
		page, err := pyjson.Decode(bytes.Clone(raw))
		if err != nil {
			return nil, err
		}
		pages = append(pages, page)
	}
}

// listing is every item of a paginated GitHub list; a failed call or a listing whose items do not add up to its
// total_count (truncated, or moving under the read) stops.
func (a *app) listing(endpoint, key string) ([]any, error) {
	out, err := a.run("", false, "gh", "api", "--paginate", endpoint)
	if err != nil {
		return nil, err
	}
	if out.code != 0 {
		detail := out.stderr
		if detail == "" {
			detail = out.stdout
		}
		return nil, undeterminable("`gh api %s` failed: %s", endpoint, pyStrip(detail))
	}
	pages, err := decodePages(out.stdout)
	if err != nil {
		return nil, undeterminable("cannot read `gh api %s`: %s", endpoint, err)
	}
	var found []any
	totals := map[int64]bool{}
	for _, page := range pages {
		entries, isList := getIfObject(page, key).([]any)
		total, isInt := asInt(getIfObject(page, "total_count"))
		if _, isObject := page.(object); !isObject || !isList || !isInt {
			return nil, undeterminable("cannot read `gh api %s`: a page without %s and total_count", endpoint, key)
		}
		found = append(found, entries...)
		totals[total] = true
	}
	if len(totals) != 1 || !totals[int64(len(found))] {
		var counts []int64
		for total := range totals {
			counts = append(counts, total)
		}
		slices.Sort(counts)
		shown := make([]string, len(counts))
		for index, count := range counts {
			shown[index] = strconv.FormatInt(count, 10)
		}
		names := strings.Join(shown, ", ")
		if names == "" {
			names = "no"
		}
		return nil, undeterminable("`gh api %s` listed %d of %s %s (a truncated listing)", endpoint, len(found), names, key)
	}
	return found, nil
}

func getIfObject(value any, key string) any {
	if table, ok := value.(object); ok {
		found, _ := table.Get(key)
		return found
	}
	return nil
}

// jobState is "" when every job of that name passed on head, else the reason.
func jobState(found []any, head string) string {
	if len(found) == 0 {
		return "missing"
	}
	for _, job := range found {
		if sha := getOr(job, "head_sha", head); !pyEq(sha, head) {
			return fmt.Sprintf("stale (job for %s)", cut(str(get(job, "head_sha")), 12))
		}
		if !pyEq(get(job, "status"), "completed") {
			return fmt.Sprintf("pending (%s)", str(get(job, "status")))
		}
		if pyEq(get(job, "conclusion"), "skipped") {
			return "skipped"
		}
		if !pyEq(get(job, "conclusion"), "success") {
			return str(get(job, "conclusion"))
		}
	}
	return ""
}

// expectedJobsVerdict is the `Jobs` lines of a PR whose policy has [[expected_jobs]], or a Stop.
func (a *app) expectedJobsVerdict(repo *Repo, pr any, head string) ([]string, error) {
	point, changed, err := a.changedPaths(repo, pr, head)
	if err != nil {
		return nil, err
	}
	var affected []ExpectedJobs
	for _, entry := range repo.ExpectedJobs {
		rules := matcher(entry.Paths)
		if slices.ContainsFunc(changed, func(path string) bool { return matches(rules, path) }) {
			affected = append(affected, entry)
		}
	}
	lines := []string{fmt.Sprintf("Jobs     %d changed paths from %s to the head %s; %d of %d expected workflows affected",
		len(changed), cut(point, 12), cut(head, 12), len(affected), len(repo.ExpectedJobs))}
	if len(affected) == 0 {
		return lines, nil
	}
	runs, err := a.listing(fmt.Sprintf("repos/%s/actions/runs?head_sha=%s&event=pull_request&per_page=100", repo.Slug,
		head), "workflow_runs")
	if err != nil {
		return nil, err
	}
	var stale []string
	for _, run := range runs {
		if !pyEq(get(run, "head_sha"), head) {
			stale = append(stale, fmt.Sprintf("run %s of %s: head %s", str(get(run, "id")), str(get(run, "path")),
				cut(str(get(run, "head_sha")), 12)))
		}
	}
	if len(stale) > 0 {
		return nil, stopf("the head's workflow runs include runs of another head (not %s):\n  %s", cut(head, 12),
			strings.Join(stale, "\n  "))
	}
	var problems []string
	for _, entry := range affected {
		var mine []any
		for _, run := range runs {
			path, _, _ := strings.Cut(str(getOr(run, "path", "")), "@")
			if path == entry.Workflow && pyEq(get(run, "event"), "pull_request") {
				mine = append(mine, run)
			}
		}
		if len(mine) == 0 {
			for _, job := range entry.Jobs {
				problems = append(problems, fmt.Sprintf("%s / %s: missing (no run)", entry.Workflow, job))
			}
			continue
		}
		var latest any
		var latestID int64
		for _, run := range mine {
			id, ok := asInt(get(run, "id"))
			if !ok {
				return nil, undeterminable("a run of %s has no id", entry.Workflow)
			}
			if latest == nil || id > latestID {
				latest, latestID = run, id
			}
		}
		jobs, err := a.listing(fmt.Sprintf("repos/%s/actions/runs/%s/jobs?filter=latest&per_page=100", repo.Slug,
			str(item(latest, "id"))), "jobs")
		if err != nil {
			return nil, err
		}
		var failing []string
		for _, name := range entry.Jobs {
			var named []any
			for _, job := range jobs {
				if pyEq(get(job, "name"), name) {
					named = append(named, job)
				}
			}
			if state := jobState(named, head); state != "" {
				failing = append(failing, fmt.Sprintf("%s / %s: %s", entry.Workflow, name, state))
			}
		}
		problems = append(problems, failing...)
		if len(failing) == 0 {
			lines = append(lines, fmt.Sprintf("Jobs     %s run %s attempt %s: %s passed", entry.Workflow,
				str(item(latest, "id")), str(getOr(latest, "run_attempt", int64(1))), strings.Join(entry.Jobs, ", ")))
		}
	}
	if len(problems) > 0 {
		return nil, stopf("expected jobs (expected_jobs in %s) missing or not passing on the head %s:\n  %s", configPath,
			cut(head, 12), strings.Join(problems, "\n  "))
	}
	return lines, nil
}
