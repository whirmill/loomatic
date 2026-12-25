package forgetask

// The Project kept in step with the issues (#520): open marks the issue's `start`, audit reads the drift, and finish
// into the default branch runs the audit first (with a develop policy: the promotion PR; without one: every PR). Generic:
// the Project, its title and the Status names come from the repository and its policy (or the defaults).

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// projectItemsQuery reads one page of the Project's items: the issue each one holds and its Status.
const projectItemsQuery = `query($project:ID!,$cursor:String){node(id:$project){... on ProjectV2{items(first:100,after:$cursor){
pageInfo{hasNextPage endCursor} nodes{content{... on Issue{number state repository{nameWithOwner}}}
fieldValueByName(name:"Status"){... on ProjectV2ItemFieldSingleSelectValue{name}}}}}}}`

// auditPages bounds the Project's item pages read (100 items each): a longer Project stops rather than pass unread.
const auditPages = 100

// beforeStart is whether an issue with this Status (or none) is earlier than `start`: open moves only such an issue.
func beforeStart(repo *Repo, current string) bool {
	if current == "" {
		return true
	}
	planned, ok := repo.Status.get("planned")
	return ok && casefold(current) == casefold(planned)
}

// startProject is the linked Project open marks the issue's `start` on, checked before the PR is created: a missing
// Status option stops before anything is created.
func (a *app) startProject(repo *Repo) (any, error) {
	project, err := a.linkedProject(repo)
	if err != nil || project == nil {
		return nil, err
	}
	start, _ := repo.Status.get("start")
	if _, err := statusOption(project, start); err != nil {
		return nil, err
	}
	return project, nil
}

// markStart adds the issue to the Project if missing and sets the `start` Status unless it is already at `start` or
// later (any Status but `planned`): one line. The PR already exists, so a failure is reported in the line, never
// returned (rerunning open reuses the PR and repeats this step).
func (a *app) markStart(repo *Repo, project, issue any) string {
	if project == nil {
		return "Project  no linked Project"
	}
	number := pyInt(item(issue, "number"))
	if state := itemStr(issue, "state"); state != "OPEN" {
		return fmt.Sprintf("Project  #%d is %s; Status left as it is", number, strings.ToLower(state))
	}
	start, _ := repo.Status.get("start")
	inProject, current, err := a.itemStatus(repo, project, number)
	if err == nil && !beforeStart(repo, current) {
		line := fmt.Sprintf("Project  %s: already %s", str(item(project, "title")), current)
		if casefold(current) != casefold(start) {
			line += "; open never moves an issue past `planned` (use status)"
		}
		return line
	}
	var status string
	if err == nil {
		status, err = a.setStatus(project, str(item(issue, "id")), start)
	}
	if err != nil {
		return fmt.Sprintf("Project  Status %s not set: %s; rerun open, or forge-task status %d start", repr(start),
			cut(squash(err.Error()), 300), number)
	}
	was := current
	if was == "" {
		was = "not in the Project"
		if inProject {
			was = "no Status"
		}
	}
	return fmt.Sprintf("Project  %s (was %s)", status, was)
}

// boardIssue is an issue of this repository on the Project.
type boardIssue struct {
	state, status string
}

// boardIssues is every issue of this repository on the Project, by number, with its Status ("" for none).
func (a *app) boardIssues(repo *Repo, project any) (map[int]boardIssue, error) {
	board := map[int]boardIssue{}
	cursor := ""
	for page := 0; ; page++ {
		if page == auditPages {
			return nil, stopf("the Project %s has more than %d items; it cannot be read whole", repr(item(project, "title")),
				auditPages*100)
		}
		variables := []variable{{"project", str(item(project, "id"))}}
		if cursor != "" {
			variables = append(variables, variable{"cursor", cursor})
		}
		data, err := a.graphql(projectItemsQuery, variables...)
		if err != nil {
			return nil, err
		}
		connection := items(data, "node", "items")
		for _, node := range list(get(connection, "nodes")) {
			content := get(node, "content")
			if !truthy(content) || get(content, "number") == nil {
				continue // a pull request or a draft issue
			}
			if !strings.EqualFold(str(items(content, "repository", "nameWithOwner")), repo.Slug) {
				continue
			}
			status := ""
			if value := get(node, "fieldValueByName"); truthy(value) {
				if name := get(value, "name"); name != nil {
					status = asStr(name)
				}
			}
			board[pyInt(get(content, "number"))] = boardIssue{state: str(get(content, "state")), status: status}
		}
		pageInfo := get(connection, "pageInfo")
		if !truthy(get(pageInfo, "hasNextPage")) {
			return board, nil
		}
		// endCursor is a nullable String: null (or "") with more items is no cursor, never the text "None".
		cursor, _ = get(pageInfo, "endCursor").(string)
		if cursor == "" {
			return nil, stopf("the Project %s reports more items without a cursor", repr(item(project, "title")))
		}
	}
}

// auditClosing is the issues of this repository the PR closes (those GitHub lists) or, into the develop branch, those
// it links (GitHub's closing ones and its link lines, Refs included: GitHub lists none there).
func auditClosing(repo *Repo, pr any) []int {
	if pr == nil {
		return nil
	}
	if repo.Develop != "" && itemStr(pr, "baseRefName") == repo.Develop {
		return integratedNumbers(repo, pr)
	}
	numbers := closingNumbers(repo, pr)
	slices.Sort(numbers)
	return slices.Compact(numbers)
}

// boardDrift is the drift between the issues and the linked Project, one line each with its repair command: an open
// issue not on the Project or without a Status, a closed issue at a Status before `merged` (that of planned, start,
// ready or integrated), and an issue the PR (when given) closes that is not on the Project. Read-only. summary is the
// line printed when there is none.
func (a *app) boardDrift(repo *Repo, project, pr any) (drift []string, summary string, err error) {
	title := str(item(project, "title"))
	found, err := a.ghJSON("issue", "list", "-R", repo.Slug, "--state", "open", "--json", "number,title",
		"--limit", strconv.Itoa(a.openIssuesLimit))
	if err != nil {
		return nil, "", err
	}
	listed := list(found)
	if len(listed) >= a.openIssuesLimit {
		return nil, "", stopf("%s has at least %d open issues, so the listing may be cut; close stale issues or raise "+
			"FORGE_TASK_OPEN_ISSUES_LIMIT", repo.Slug, a.openIssuesLimit)
	}
	board, err := a.boardIssues(repo, project)
	if err != nil {
		return nil, "", err
	}
	closing := auditClosing(repo, pr)
	prNumber := 0
	if pr != nil {
		prNumber = pyInt(item(pr, "number"))
	}
	promotion := pr != nil && repo.Develop != "" && itemStr(pr, "headRefName") == repo.Develop
	// Into the develop branch the issues are the PR's link lines (Refs and Closes), not closing ones.
	verb := "closes"
	if pr != nil && repo.Develop != "" && itemStr(pr, "baseRefName") == repo.Develop {
		verb = "links"
	}
	// The repair of an open issue: track (planned) when configured, else status start; one the promotion PR closes
	// waits in develop (integrated).
	repair := func(number int) string {
		if slices.Contains(closing, number) {
			if _, ok := repo.Status.get("integrated"); ok && promotion {
				return fmt.Sprintf("forge-task status %d integrated", number)
			}
			return fmt.Sprintf("forge-task status %d start", number)
		}
		if _, ok := repo.Status.get("planned"); ok {
			return fmt.Sprintf("forge-task track --issue %d", number)
		}
		return fmt.Sprintf("forge-task status %d start", number)
	}
	byPR := func(number int) string {
		if slices.Contains(closing, number) {
			return fmt.Sprintf(" (PR #%d %s it)", prNumber, verb)
		}
		return ""
	}
	var open []int
	for _, issue := range listed {
		open = append(open, pyInt(item(issue, "number")))
	}
	slices.Sort(open)
	for _, number := range open {
		entry, on := board[number]
		switch {
		case !on:
			drift = append(drift, fmt.Sprintf("#%d open, not on the Project%s: %s", number, byPR(number), repair(number)))
		case entry.status == "":
			drift = append(drift, fmt.Sprintf("#%d open, on the Project without a Status%s: %s", number, byPR(number),
				repair(number)))
		}
	}
	early := map[string]bool{}
	for _, step := range []string{"planned", "start", "ready", "integrated"} {
		if name, ok := repo.Status.get(step); ok {
			early[casefold(name)] = true
		}
	}
	// A policy may give an earlier step merged's own Status (a two-column board): that Status is never before itself.
	if merged, ok := repo.Status.get("merged"); ok {
		delete(early, casefold(merged))
	}
	numbers := make([]int, 0, len(board))
	for number := range board {
		numbers = append(numbers, number)
	}
	slices.Sort(numbers)
	closed := 0
	for _, number := range numbers {
		entry := board[number]
		if entry.state == "OPEN" || slices.Contains(open, number) {
			continue
		}
		closed++
		if early[casefold(entry.status)] {
			drift = append(drift, fmt.Sprintf("#%d closed, Status %s is before `merged`: forge-task status %d merged",
				number, entry.status, number))
		}
	}
	for _, number := range closing {
		if _, on := board[number]; on || slices.Contains(open, number) {
			continue
		}
		drift = append(drift, fmt.Sprintf("#%d, which PR #%d %s, is not on the Project (closed): "+
			"forge-task status %d merged", number, prNumber, verb, number))
	}
	summary = fmt.Sprintf("Audit    %s: no drift (%d open issues, each on it with a Status; %d closed issues on it, none "+
		"before `merged`", title, len(open), closed)
	if pr != nil {
		summary += fmt.Sprintf("; PR #%d %s %d, all on it", prNumber, verb, len(closing))
	}
	summary += ")"
	return drift, summary, nil
}

// driftStop is the Stop that reports drift, one line each.
func driftStop(title string, drift []string, then string) error {
	return stopf("the Project %s has drifted from the issues (%d):\n  %s\n%s", repr(title), len(drift),
		strings.Join(drift, "\n  "), then)
}

func (a *app) audit(repo *Repo, args *Args) ([]string, error) {
	var pr any
	if args.PR != 0 {
		var err error
		if pr, err = a.viewPR(repo, args.PR); err != nil {
			return nil, err
		}
	}
	project, err := a.linkedProject(repo)
	if err != nil {
		return nil, err
	}
	if project == nil {
		return []string{"Audit    no linked Project; nothing to audit"}, nil
	}
	drift, summary, err := a.boardDrift(repo, project, pr)
	if err != nil {
		return nil, err
	}
	if len(drift) > 0 {
		return nil, driftStop(str(item(project, "title")), drift, "Run each repair command, then audit again.")
	}
	return []string{summary}, nil
}

// finishAudit is finish's audit of a PR into the default branch, before anything is changed: drift stops the merge.
func (a *app) finishAudit(repo *Repo, pr any) (string, error) {
	project, err := a.linkedProject(repo)
	if err != nil {
		return "", err
	}
	if project == nil {
		return "Audit    no linked Project; nothing to audit", nil
	}
	drift, summary, err := a.boardDrift(repo, project, pr)
	if err != nil {
		return "", err
	}
	if len(drift) > 0 {
		return "", driftStop(str(item(project, "title")), drift, "The merge into the default branch is blocked: run each "+
			"repair command, then rerun finish.")
	}
	return summary, nil
}
