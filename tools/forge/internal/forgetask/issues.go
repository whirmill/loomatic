package forgetask

// Issues and the draft PR that links them (the former Python's forge/issues.py, removed by #307).

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func (a *app) viewIssue(repo *Repo, number int) (any, error) {
	return a.ghJSON("issue", "view", strconv.Itoa(number), "-R", repo.Slug, "--json",
		"id,number,title,url,state,body,milestone")
}

// pyInt is int() of an issue or PR number gh printed (a ValueError when it is none).
func pyInt(value any) int {
	if number, ok := asInt(value); ok {
		return int(number)
	}
	if text, ok := value.(string); ok {
		if number, err := strconv.Atoi(pyStrip(text)); err == nil {
			return number
		}
		raise("ValueError", "invalid literal for int() with base 10: %s", repr(text))
	}
	raise("TypeError", "int() argument must be a string, a bytes-like object or a real number, not '%s'",
		typeName(value))
	return 0
}

// lastLine is out.strip().splitlines()[-1] (an IndexError when gh printed nothing).
func lastLine(out string) string {
	lines := pySplitLines(pyStrip(out))
	if len(lines) == 0 {
		raise("IndexError", "list index out of range")
	}
	return lines[len(lines)-1]
}

// findOrCreate is issue N, or the open issue with exactly this title, or a new one; a reused body is left as it is.
func (a *app) findOrCreate(repo *Repo, args *Args, create ...string) (any, string, error) {
	if args.Issue != 0 {
		issue, err := a.viewIssue(repo, args.Issue)
		if err != nil {
			return nil, "", err
		}
		if state := itemStr(issue, "state"); state != "OPEN" {
			return nil, "", stopf("issue #%d is %s; reopen it deliberately or create a new one", args.Issue,
				strings.ToLower(state))
		}
		return issue, "reused", nil
	}
	if args.Title == "" || !args.BodyFileGiven {
		return nil, "", stopf("a new issue needs --title and --body-file")
	}
	// Every open issue, compared exactly: a search query would read the title as search syntax (a Conventional
	// Commit scope, quotes, qualifiers) and miss the issue.
	found, err := a.ghJSON("issue", "list", "-R", repo.Slug, "--state", "open", "--json", "number,title",
		"--limit", strconv.Itoa(a.openIssuesLimit))
	if err != nil {
		return nil, "", err
	}
	listed := list(found)
	var match any
	for _, issue := range listed {
		if pyEq(item(issue, "title"), args.Title) {
			match = issue
			break
		}
	}
	if match == nil && len(listed) >= a.openIssuesLimit {
		return nil, "", stopf("%s has at least %d open issues, so an open issue with this title cannot be ruled out; "+
			"pass --issue N, or close stale issues", repo.Slug, a.openIssuesLimit)
	}
	if match != nil {
		issue, err := a.viewIssue(repo, pyInt(item(match, "number")))
		return issue, "reused (same title)", err
	}
	argv := append([]string{"gh", "issue", "create", "-R", repo.Slug, "--title", args.Title, "--body-file",
		pathStr(args.BodyFile)}, create...)
	out, err := a.run("", true, argv...)
	if err != nil {
		return nil, "", err
	}
	url := strings.TrimRight(lastLine(out.stdout), "/")
	number := pyInt(url[strings.LastIndex(url, "/")+1:])
	issue, err := a.viewIssue(repo, number)
	return issue, "created", err
}

func (a *app) start(repo *Repo, args *Args) ([]string, error) {
	issue, how, err := a.findOrCreate(repo, args)
	if err != nil {
		return nil, err
	}
	project, err := a.linkedProject(repo)
	if err != nil {
		return nil, err
	}
	status := "no linked Project"
	if project != nil {
		start, _ := repo.Status.get("start")
		if status, err = a.setStatus(project, str(item(issue, "id")), start); err != nil {
			return nil, err
		}
	}
	return []string{fmt.Sprintf("Issue    #%s %s: %s", str(item(issue, "number")), how, str(item(issue, "url"))),
		"Project  " + status}, nil
}

func (a *app) openMilestone(repo *Repo, title string) (string, error) {
	out, err := a.run("", true, "gh", "api", "--paginate", "repos/"+repo.Slug+"/milestones?state=open&per_page=100",
		"--jq", ".[].title")
	if err != nil {
		return "", err
	}
	titles := pySplitLines(out.stdout)
	for _, open := range titles {
		if open == title {
			return title, nil
		}
	}
	open := strings.Join(titles, ", ")
	if open == "" {
		open = "none"
	}
	return "", stopf("%s has no open milestone %s (open: %s); milestones are never created here", repo.Slug,
		repr(title), open)
}

func (a *app) track(repo *Repo, args *Args) ([]string, error) {
	// Everything that can stop is checked before an issue is created.
	milestone := ""
	if args.Milestone != "" {
		var err error
		if milestone, err = a.openMilestone(repo, args.Milestone); err != nil {
			return nil, err
		}
	}
	planned, hasPlanned := repo.Status.get("planned")
	project, err := a.linkedProject(repo)
	if err != nil {
		return nil, err
	}
	if project != nil && hasPlanned {
		if _, err := statusOption(project, planned); err != nil {
			return nil, err
		}
	}
	var create []string
	if milestone != "" {
		create = []string{"--milestone", milestone}
	}
	issue, how, err := a.findOrCreate(repo, args, create...)
	if err != nil {
		return nil, err
	}
	number := pyInt(item(issue, "number"))
	lines := []string{fmt.Sprintf("Issue    #%d %s: %s", number, how, str(item(issue, "url")))}
	if milestone != "" {
		current := ""
		if value := get(issue, "milestone"); truthy(value) {
			if title := get(value, "title"); title != nil {
				current = str(title)
			}
		}
		if how == "created" || current == milestone {
			lines = append(lines, fmt.Sprintf("Issue    #%d in milestone %s", number, milestone))
		} else {
			if _, err := a.run("", true, "gh", "issue", "edit", strconv.Itoa(number), "-R", repo.Slug, "--milestone",
				milestone); err != nil {
				return nil, err
			}
			was := current
			if was == "" {
				was = "none"
			}
			lines = append(lines, fmt.Sprintf("Issue    #%d moved to milestone %s (was %s)", number, milestone, was))
		}
	}
	if project == nil {
		return append(lines, "Project  no linked Project"), nil
	}
	inProject, current, err := a.itemStatus(repo, project, number)
	if err != nil {
		return nil, err
	}
	title := str(item(project, "title"))
	switch {
	case current != "":
		same := hasPlanned && casefold(current) == casefold(planned)
		line := fmt.Sprintf("Project  %s: already %s", title, current)
		if !same {
			line += "; track never moves an issue that has a Status (use status)"
		}
		lines = append(lines, line)
	case hasPlanned:
		status, err := a.setStatus(project, str(item(issue, "id")), planned)
		if err != nil {
			return nil, err
		}
		lines = append(lines, "Project  "+status)
	default:
		if !inProject {
			if _, err := a.addItem(project, str(item(issue, "id"))); err != nil {
				return nil, err
			}
		}
		done := "already in it"
		if !inProject {
			done = "added"
		}
		lines = append(lines, fmt.Sprintf("Project  %s: %s without a Status (no `planned` status in %s)", title, done,
			configPath))
	}
	return lines, nil
}

func (a *app) moveStatus(repo *Repo, args *Args) ([]string, error) {
	if casefold(args.Step) == "done" {
		return nil, stopf("`done` belongs to the release; forge-task never sets it")
	}
	target, ok := repo.Status.get(args.Step)
	if !ok {
		return nil, stopf("no `%s` step in [status] of %s (configured: %s)", args.Step, configPath,
			strings.Join(repo.Status.keys, ", "))
	}
	project, err := a.linkedProject(repo)
	if err != nil {
		return nil, err
	}
	if project == nil {
		return nil, stopf("%s links no Project, so there is no status to move (owner and org Projects are never "+
			"searched)", repo.Slug)
	}
	option, err := statusOption(project, target)
	if err != nil {
		return nil, err
	}
	issue, err := a.viewIssue(repo, args.IssueNumber)
	if err != nil {
		return nil, err
	}
	inProject, current, err := a.itemStatus(repo, project, args.IssueNumber)
	if err != nil {
		return nil, err
	}
	lines := []string{fmt.Sprintf("Issue    #%s: %s", str(item(issue, "number")), str(item(issue, "url")))}
	name := itemStr(option, "name")
	title := str(item(project, "title"))
	if current != "" && casefold(current) == casefold(name) {
		line := fmt.Sprintf("Project  %s: already %s; nothing done", title, current)
		if args.CommentGiven && args.Comment != "" {
			line += " (no comment)"
		}
		return append(lines, line), nil
	}
	was := current
	if was == "" {
		was = "not in the Project"
		if inProject {
			was = "no Status"
		}
	}
	status, err := a.setStatus(project, str(item(issue, "id")), name)
	if err != nil {
		return nil, err
	}
	lines = append(lines, fmt.Sprintf("Project  %s (was %s)", status, was))
	if args.CommentGiven && args.Comment != "" {
		if _, err := a.run("", true, "gh", "issue", "comment", strconv.Itoa(args.IssueNumber), "-R", repo.Slug,
			"--body", fmt.Sprintf("Status %s: %s", name, args.Comment)); err != nil {
			return nil, err
		}
		lines = append(lines, fmt.Sprintf("Issue    #%d commented", args.IssueNumber))
	}
	return lines, nil
}

func (a *app) openPR(repo *Repo, args *Args) ([]string, error) {
	branch, err := a.git("", "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return nil, err
	}
	view, err := a.ghJSON("repo", "view", repo.Slug, "--json", "defaultBranchRef")
	if err != nil {
		return nil, err
	}
	defaultBranch := itemStr(items(view, "defaultBranchRef"), "name")
	// The configured develop branch when the repository has one (a promotion PR into main is opened by hand).
	base := args.Base
	if base == "" {
		base = repo.Develop
	}
	if base == "" {
		base = defaultBranch
	}
	if branch == "HEAD" || branch == defaultBranch || (repo.Develop != "" && branch == repo.Develop) || branch == base {
		return nil, stopf("run open from the task branch, not %s", branch)
	}
	issue, err := a.viewIssue(repo, args.Issue)
	if err != nil {
		return nil, err
	}
	head, err := a.git("", "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	remote, err := a.run("", true, "git", "ls-remote", repo.Remote, "refs/heads/"+branch)
	if err != nil {
		return nil, err
	}
	if fields := strings.Fields(remote.stdout); len(fields) == 0 || fields[0] != head {
		return nil, stopf("%s/%s is not at HEAD %s; push the branch first (git-publish-workflow)", repo.Remote, branch,
			cut(head, 12))
	}
	existing, err := a.ghJSON("pr", "list", "-R", repo.Slug, "--head", branch, "--base", base, "--state", "open",
		"--json", "number,url,isDraft")
	if err != nil {
		return nil, err
	}
	// The issue's `start` on the Project (#520): its Status option is checked before the PR is created.
	project, err := a.startProject(repo)
	if err != nil {
		return nil, err
	}
	if truthy(existing) {
		pr := list(existing)[0]
		state := "ready"
		if truthy(item(pr, "isDraft")) {
			state = "draft"
		}
		return []string{fmt.Sprintf("PR       #%s reused (%s): %s", str(item(pr, "number")), state,
			str(item(pr, "url"))), fmt.Sprintf("Issue    #%d not commented again", args.Issue),
			a.markStart(repo, project, issue)}, nil
	}
	link := "Refs"
	if args.Closes {
		link = "Closes"
	}
	link = fmt.Sprintf("%s #%d", link, args.Issue)
	// Path.read_text(): relative to the working directory, universal newlines.
	bodyPath := pathStr(args.BodyFile)
	if !filepath.IsAbs(bodyPath) && a.dir != "" {
		bodyPath = filepath.Join(a.dir, bodyPath)
	}
	data, readErr := os.ReadFile(bodyPath)
	if readErr != nil {
		raise(osErrorKind(readErr), "%s", pyOSError(readErr))
	}
	body := translateNewlines(string(data))
	// First, where it is never code: linkLineNumbers always reads the first line.
	if first, _, _ := strings.Cut(body, "\n"); first != link {
		body = link + "\n\n" + body
	}
	handle, createErr := os.CreateTemp(a.tempDir(), "tmp*.md")
	if createErr != nil {
		raise(osErrorKind(createErr), "%s", pyOSError(createErr))
	}
	_, writeErr := handle.WriteString(body)
	closeErr := handle.Close()
	defer os.Remove(handle.Name())
	if writeErr != nil || closeErr != nil {
		raise("OSError", "cannot write %s", handle.Name())
	}
	out, err := a.run("", true, "gh", "pr", "create", "-R", repo.Slug, "--draft", "--title", args.Title, "--body-file",
		handle.Name(), "--head", branch, "--base", base)
	if err != nil {
		return nil, err
	}
	url := lastLine(out.stdout)
	if _, err := a.run("", true, "gh", "issue", "comment", strconv.Itoa(args.Issue), "-R", repo.Slug, "--body",
		"Draft PR: "+url); err != nil {
		return nil, err
	}
	return []string{fmt.Sprintf("PR       draft created into %s with `%s`: %s", base, link, url),
		fmt.Sprintf("Issue    #%s commented with the PR link", str(item(issue, "number"))),
		a.markStart(repo, project, issue)}, nil
}

// tempDir is tempfile.gettempdir(): TMPDIR, TEMP or TMP when set to a directory, else /tmp.
func (a *app) tempDir() string {
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		if dir := a.getenv(key); dir != "" {
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				return dir
			}
		}
	}
	return "/tmp"
}

func closingNumbers(repo *Repo, pr any) []int {
	var numbers []int
	for _, issue := range list(item(pr, "closingIssuesReferences")) {
		repository := item(issue, "repository")
		slug := itemStr(item(repository, "owner"), "login") + "/" + itemStr(repository, "name")
		if strings.EqualFold(slug, repo.Slug) {
			numbers = append(numbers, pyInt(item(issue, "number")))
		}
	}
	return numbers
}

var checkbox = regexp.MustCompile(`(?m)^\s*[-*] \[( |x|X)\]`)

func (a *app) closeIssues(repo *Repo, pr any, merged string) ([]string, error) {
	numbers := closingNumbers(repo, pr)
	if len(numbers) == 0 {
		return []string{"Issue    no closing issue on the PR"}, nil
	}
	project, err := a.linkedProject(repo)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, number := range numbers {
		issue, err := poll(a, func() (any, error) { return a.viewIssue(repo, number) },
			func(issue any) bool { return pyEq(item(issue, "state"), "CLOSED") })
		if err != nil {
			return nil, err
		}
		how := "closed by the merge"
		if !pyEq(item(issue, "state"), "CLOSED") {
			boxes := checkbox.FindAllStringSubmatch(itemStr(issue, "body"), -1)
			unchecked := false
			for _, box := range boxes {
				unchecked = unchecked || box[1] == " "
			}
			if len(boxes) == 0 || unchecked {
				which := "has unchecked boxes"
				if len(boxes) == 0 {
					which = "has no checkboxes"
				}
				return nil, stopf("issue #%d is still open and %s; verify its acceptance criteria and close it by hand, "+
					"then rerun finish to continue", number, which)
			}
			if _, err := a.run("", true, "gh", "issue", "close", strconv.Itoa(number), "-R", repo.Slug, "--reason",
				"completed", "--comment", fmt.Sprintf("Completed by %s (merge %s).", str(item(pr, "url")),
					pyFields(merged)[0])); err != nil {
				return nil, err
			}
			again, err := a.viewIssue(repo, number)
			if err != nil {
				return nil, err
			}
			if !pyEq(item(again, "state"), "CLOSED") {
				return nil, stopf("issue #%d does not read back closed", number)
			}
			how = "closed (all boxes checked)"
		}
		status := "no linked Project"
		if project != nil {
			mergedStatus, _ := repo.Status.get("merged")
			if status, err = a.setStatus(project, str(item(issue, "id")), mergedStatus); err != nil {
				return nil, err
			}
		}
		lines = append(lines, fmt.Sprintf("Issue    #%d %s; %s", number, how, status))
	}
	return lines, nil
}

// osErrorKind is the Python OSError subclass of err.
func osErrorKind(err error) string {
	switch {
	case os.IsNotExist(err):
		return "FileNotFoundError"
	case os.IsPermission(err):
		return "PermissionError"
	}
	return "OSError"
}
