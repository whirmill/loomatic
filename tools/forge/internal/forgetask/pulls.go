package forgetask

// Pull request state: checks, ready, merge (the former Python's forge/pulls.py, removed by #307).

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const queueQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){
pullRequest(number:$number){mergeQueueEntry{state position}}}}`

func checkLine(check any) string { return str(item(check, "name")) + ": " + str(item(check, "bucket")) }

// checksVerdict is the checks on a PR's head, or a Stop. A PR into the develop branch needs none (no CI runs there)
// and ignores required_checks (the promotion PR's), but any check that is pending, failed or canceled still stops.
func (a *app) checksVerdict(repo *Repo, number int, allowNone, develop bool) (string, error) {
	out, err := a.run("", false, "gh", "pr", "checks", strconv.Itoa(number), "-R", repo.Slug, "--json",
		"name,state,bucket")
	if err != nil {
		return "", err
	}
	none := strings.Contains(out.stderr+out.stdout, "no checks reported")
	if none && develop {
		return "none reported (none required into the develop branch)", nil
	}
	if none && len(repo.RequiredChecks) == 0 {
		if !allowNone {
			return "", stopf("the PR has no checks at all; the user decides (rerun with --allow-no-checks once accepted)")
		}
		return "none reported (accepted with --allow-no-checks)", nil
	}
	var checks []any
	if !none {
		value, err := jsonvalue.Decode([]byte(out.stdout))
		if err != nil {
			detail := out.stderr
			if detail == "" {
				detail = out.stdout
			}
			return "", stopf("cannot read checks: %s", pyStrip(detail))
		}
		checks = list(value)
	}
	bucket := func(check any) any { return item(check, "bucket") }
	if develop {
		var failing []string
		skipped := 0
		for _, check := range checks {
			if !pyEq(bucket(check), "pass") && !pyEq(bucket(check), "skipping") {
				failing = append(failing, checkLine(check))
			}
		}
		if len(failing) > 0 {
			return "", stopf("checks pending, failed or canceled (into the develop branch none is required, but none "+
				"may fail):\n  %s", strings.Join(failing, "\n  "))
		}
		for _, check := range checks {
			if pyEq(bucket(check), "skipping") {
				skipped++
			}
		}
		return fmt.Sprintf("none required into the develop branch; %d passed, %d skipped", len(checks)-skipped,
			skipped), nil
	}
	if len(repo.RequiredChecks) == 0 {
		var blocking []string
		for _, check := range checks {
			if !pyEq(bucket(check), "pass") {
				blocking = append(blocking, checkLine(check))
			}
		}
		if len(blocking) > 0 {
			return "", stopf("checks are not all passing (pending, failed, canceled and skipped block):\n  %s",
				strings.Join(blocking, "\n  "))
		}
		return fmt.Sprintf("%d passed", len(checks)), nil
	}
	// Path-filtered CI skips jobs on purpose and lets the required checks decide.
	// The Python's {c["name"] for c in checks}: only a str name can equal a required one ("123" is not 123).
	names := map[string]bool{}
	for _, check := range checks {
		switch name := item(check, "name").(type) {
		case string:
			names[name] = true
		case []any, object:
			raise("TypeError", "cannot use '%s' as a set element (unhashable type: '%s')", typeName(name), typeName(name))
		}
	}
	required := func(check any) bool {
		name, ok := item(check, "name").(string)
		return ok && slices.Contains(repo.RequiredChecks, name)
	}
	var notGreen, failing []string
	for _, name := range repo.RequiredChecks {
		if !names[name] {
			notGreen = append(notGreen, name+": missing")
		}
	}
	var others []any
	for _, check := range checks {
		if required(check) {
			if !pyEq(bucket(check), "pass") {
				notGreen = append(notGreen, checkLine(check))
			}
		} else {
			others = append(others, check)
		}
	}
	for _, check := range others {
		if !pyEq(bucket(check), "pass") && !pyEq(bucket(check), "skipping") {
			failing = append(failing, checkLine(check))
		}
	}
	var problems []string
	if len(notGreen) > 0 {
		problems = append(problems, fmt.Sprintf("required checks (required_checks in %s) missing or not passing:\n  %s",
			configPath, strings.Join(notGreen, "\n  ")))
	}
	if len(failing) > 0 {
		problems = append(problems, "non-required checks pending, failed or canceled (only skipped ones may be left):\n  "+
			strings.Join(failing, "\n  "))
	}
	if len(problems) > 0 {
		return "", stopf("%s", strings.Join(problems, "\n"))
	}
	skipped := 0
	for _, check := range others {
		if pyEq(bucket(check), "skipping") {
			skipped++
		}
	}
	return fmt.Sprintf("required %s passed; other checks: %d passed, %d skipped", strings.Join(repo.RequiredChecks, ", "),
		len(others)-skipped, skipped), nil
}

func (a *app) queued(repo *Repo, number int) (bool, error) {
	owner, name := splitSlug(repo.Slug)
	data, err := a.graphql(queueQuery, variable{"owner", owner}, variable{"name", name}, variable{"number", number})
	if err != nil {
		return false, err
	}
	return truthy(items(data, "repository", "pullRequest", "mergeQueueEntry")), nil
}

// authorArgs is `--author-email` for the merge commit when the policy says merge_author = "git": this checkout's
// user.email, so GitHub does not stamp the account's primary email.
func (a *app) authorArgs(repo *Repo) ([]string, error) {
	if repo.MergeAuthor != "git" {
		return nil, nil
	}
	out, err := a.run("", false, "git", "-C", repo.Top, "config", "user.email")
	if err != nil {
		return nil, err
	}
	email := pyStrip(out.stdout)
	if email == "" {
		return nil, stopf("%s: merge_author = \"git\" but this checkout has no user.email", configPath)
	}
	return []string{"--author-email", email}, nil
}

// merge merges at head; through the merge queue only when the policy has one and the PR targets the default branch
// (queue).
func (a *app) merge(repo *Repo, pr, settings any, head string, queue bool) (string, error) {
	number := pyInt(item(pr, "number"))
	readBack := func() (any, error) {
		return poll(a, func() (any, error) { return a.viewPR(repo, number) },
			func(p any) bool { return pyEq(item(p, "state"), "MERGED") })
	}
	if repo.MergeQueue && queue {
		// The queue picks the strategy and merges after its own checks.
		inQueue, err := a.queued(repo, number)
		if err != nil {
			return "", err
		}
		if !inQueue {
			if _, err := a.run("", true, "gh", "pr", "merge", strconv.Itoa(number), "-R", repo.Slug,
				"--match-head-commit", head); err != nil {
				return "", err
			}
		}
		after, err := readBack()
		if err != nil {
			return "", err
		}
		if pyEq(item(after, "state"), "MERGED") {
			return str(items(after, "mergeCommit", "oid")) + " (merge queue)", nil
		}
		if inQueue, err = a.queued(repo, number); err != nil {
			return "", err
		}
		where := "is in the merge queue"
		if !inQueue {
			where = fmt.Sprintf("reads back %s, not queued", str(item(after, "state")))
		}
		return "", stopf("queued: PR #%d %s; nothing after the merge was done. Rerun `forge-task finish %d --head %s` "+
			"once the queue has merged it", number, where, number, head)
	}
	var allowed []string
	for _, method := range methods {
		key := method + "MergeAllowed"
		if method == "merge" {
			key = "mergeCommitAllowed"
		}
		if truthy(item(settings, key)) {
			allowed = append(allowed, method)
		}
	}
	method := repo.MergeMethod
	if method == "" && len(allowed) > 0 {
		method = allowed[0]
	}
	if !slices.Contains(allowed, method) {
		shown := "None"
		if method != "" {
			shown = repr(method)
		}
		names := strings.Join(allowed, ", ")
		if names == "" {
			names = "none"
		}
		return "", stopf("merge method %s is not allowed by %s (allowed: %s)", shown, repo.Slug, names)
	}
	author, err := a.authorArgs(repo)
	if err != nil {
		return "", err
	}
	argv := append([]string{"gh", "pr", "merge", strconv.Itoa(number), "-R", repo.Slug, "--" + method,
		"--match-head-commit", head}, author...)
	if _, err := a.run("", true, argv...); err != nil {
		return "", err
	}
	after, err := readBack()
	if err != nil {
		return "", err
	}
	if !pyEq(item(after, "state"), "MERGED") {
		return "", stopf("PR #%d reads back %s, not MERGED (merge queue or auto-merge?); nothing after the merge was done",
			number, str(item(after, "state")))
	}
	return fmt.Sprintf("%s (%s)", str(items(after, "mergeCommit", "oid")), method), nil
}

func (a *app) viewPR(repo *Repo, number int) (any, error) {
	return a.ghJSON("pr", "view", strconv.Itoa(number), "-R", repo.Slug, "--json",
		"number,url,state,isDraft,headRefOid,headRefName,baseRefName,mergeCommit,"+
			"closingIssuesReferences,reviewDecision,mergeable,body")
}

var refsPattern = regexp.MustCompile(`\bRefs\s+#(\d+)`)

// linkLine is a whole body line that links an issue, as forge-task open writes it.
var linkLine = regexp.MustCompile(`(?i)^(?:refs|closes|close|closed|fixes|fix|fixed|resolves|resolve|resolved) #([1-9][0-9]*)$`)

// fenceRun is the backticks or tildes that start a line, however it is indented.
var fenceRun = regexp.MustCompile("^[ \\t]*(```+|~~~+)")

// integratedNumbers is the issues the integrated step moves: those GitHub links as closing and those the body's link
// lines name. GitHub links none from the body of a PR into a non-default branch; ready reads `Refs` there (#488).
func integratedNumbers(repo *Repo, pr any) []int {
	body := ""
	if value := get(pr, "body"); truthy(value) {
		body = asStr(value)
	}
	numbers := append(closingNumbers(repo, pr), linkLineNumbers(body)...)
	slices.Sort(numbers)
	return slices.Compact(numbers)
}

// linkLineNumbers reads the body's first line and the run of link lines that ends it, and nothing else: no Markdown is
// read, so prose, code and comments move no issue. A link written elsewhere is missed, its Status then set by hand.
func linkLineNumbers(body string) []int {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	end := len(lines)
	for end > 0 && pyStrip(lines[end-1]) == "" {
		end--
	}
	start := end
	for start > 0 && linkLine.MatchString(lines[start-1]) {
		start--
	}
	read := []string{lines[0]}
	if !leftOpen(lines[:start]) {
		read = append(read, lines[start:end]...)
	}
	var numbers []int
	for _, line := range read {
		if match := linkLine.FindStringSubmatch(line); match != nil {
			// Out of range: no issue, and nothing may stop after the merge.
			if number, err := strconv.Atoi(match[1]); err == nil {
				numbers = append(numbers, number)
			}
		}
	}
	return numbers
}

// leftOpen reports that lines may leave a fence, comment or <pre> open, which would make what follows code: a fence run
// seen an odd number of times, or an opener without its closer.
func leftOpen(lines []string) bool {
	fences := map[string]int{}
	for _, line := range lines {
		if match := fenceRun.FindStringSubmatch(line); match != nil {
			fences[match[1]]++
		}
	}
	for _, count := range fences {
		if count%2 == 1 {
			return true
		}
	}
	text := strings.ToLower(strings.Join(lines, "\n"))
	return unbalanced(text, "<!--", "-->") || unbalanced(text, "<pre", "</pre>")
}

// unbalanced: the counts differ, or the last opener follows the last closer.
func unbalanced(text, opener, closer string) bool {
	return strings.Count(text, opener) != strings.Count(text, closer) ||
		strings.LastIndex(text, opener) > strings.LastIndex(text, closer)
}

func (a *app) ready(repo *Repo, args *Args) ([]string, error) {
	pr, err := a.viewPR(repo, args.PR)
	if err != nil {
		return nil, err
	}
	if state := itemStr(pr, "state"); state != "OPEN" {
		return nil, stopf("PR #%d is %s", args.PR, strings.ToLower(state))
	}
	lines := []string{"PR       " + str(item(pr, "url"))}
	if truthy(item(pr, "isDraft")) {
		if _, err := a.run("", true, "gh", "pr", "ready", strconv.Itoa(args.PR), "-R", repo.Slug); err != nil {
			return nil, err
		}
		lines = append(lines, "Ready    marked ready for review")
	} else {
		lines = append(lines, "Ready    already ready for review")
	}
	numbers := closingNumbers(repo, pr)
	body := ""
	if value := get(pr, "body"); truthy(value) {
		body = asStr(value)
	}
	for _, match := range refsPattern.FindAllStringSubmatch(body, -1) {
		numbers = append(numbers, pyInt(match[1]))
	}
	var unique []int
	for _, number := range numbers {
		if !slices.Contains(unique, number) {
			unique = append(unique, number)
		}
	}
	status, hasStatus := repo.Status.get("ready")
	var project any
	if hasStatus {
		if project, err = a.linkedProject(repo); err != nil {
			return nil, err
		}
	}
	for _, number := range unique {
		issue, err := a.viewIssue(repo, number)
		if err != nil {
			return nil, err
		}
		moved := "no linked Project"
		if !hasStatus {
			moved = "no `ready` status configured"
		}
		if project != nil {
			if moved, err = a.setStatus(project, str(item(issue, "id")), status); err != nil {
				return nil, err
			}
		}
		if _, err := a.run("", true, "gh", "issue", "comment", strconv.Itoa(number), "-R", repo.Slug, "--body",
			"Ready for review: "+str(item(pr, "url"))); err != nil {
			return nil, err
		}
		lines = append(lines, fmt.Sprintf("Issue    #%d commented; %s", number, moved))
	}
	if len(unique) == 0 {
		lines = append(lines, "Issue    the PR closes or refers to no issue")
	}
	return lines, nil
}
