package forgetask

// tools/forge/tests/test_forge_task.py's ForgeTaskTests, one to one: start, track, status, the policy source, ready,
// the merge author and status keys, the merge queue and open.

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func statusOf(f *fixture) jsonMap { return f.state()["status"].(jsonMap) }

func TestStartCreatesIssueAndSetsProjectStatusByName(t *testing.T) {
	f := newFixture(t)
	result := f.runTool("start", "--title", "New task", "--body-file", f.bodyFile(""))
	code(t, result, 0)
	contains(t, result.stdout, "#20 created")
	equal(t, statusOf(f), jsonMap{"ITEM_I_20": "opt_prog"})
	contains(t, result.stdout, "Work: In progress")
	truth(t, strings.HasPrefix(result.stdout, "Config   origin/main@"+f.initial[:12]+"\n"), result.stdout)
	notContains(t, result.stderr, "warning")
}

func TestStartReusesGivenIssueOrSameTitle(t *testing.T) {
	f := newFixture(t)
	for _, args := range [][]string{{"--issue", "7"}, {"--title", "Task", "--body-file", f.bodyFile("")}} {
		result := f.runTool(append([]string{"start"}, args...)...)
		code(t, result, 0)
		contains(t, result.stdout, "#7 reused")
	}
	truth(t, !f.called("issue", "create"))
	truth(t, !f.called("issue", "edit"))
}

func TestStartReusesAnExactTitleWithSearchSyntaxInIt(t *testing.T) {
	f := newFixture(t)
	for _, entry := range []struct {
		number int
		title  string
	}{{8, `fix(forge): reuse "quoted" titles label:x is:pr -word`},
		{11, "chore(nvim): bump tree-sitter CLI archive pin to 0.27.2"}} {
		key := strconv.Itoa(entry.number)
		f.edit(func(state jsonMap) {
			copied := jsonMap{}
			for k, v := range issue(state, "7") {
				copied[k] = v
			}
			copied["id"], copied["number"], copied["title"] = "I_"+key, entry.number, entry.title
			copied["url"] = "https://github.com/o/r/issues/" + key
			state["issues"].(jsonMap)[key] = copied
		})
		result := f.runTool("start", "--title", entry.title, "--body-file", f.bodyFile(""))
		code(t, result, 0)
		contains(t, result.stdout, "#"+key+" reused (same title)")
	}
	truth(t, !f.called("issue", "create"))
	listed := f.callsWith("issue", "list")
	truth(t, len(listed) > 0, listed)
	for _, call := range listed {
		truth(t, !slices.Contains(call, "--search") && slices.Contains(call, "--limit"), call)
	}
}

func copyIssue(state jsonMap, key, title string) {
	copied := jsonMap{}
	for k, v := range issue(state, "7") {
		copied[k] = v
	}
	number, _ := strconv.Atoi(key)
	copied["id"], copied["number"], copied["title"] = "I_"+key, number, title
	copied["url"] = "https://github.com/o/r/issues/" + key
	state["issues"].(jsonMap)[key] = copied
}

func TestStartStopsWhenOpenIssuesReachTheListingBound(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { copyIssue(state, "8", "Other") })
	f.setenv("FORGE_TASK_OPEN_ISSUES_LIMIT", "2")
	stopped := f.runTool("start", "--title", "Brand new", "--body-file", f.bodyFile(""))
	code(t, stopped, 1)
	contains(t, stopped.stderr, "at least 2 open issues")
	truth(t, !f.called("issue", "create"))
	reused := f.runTool("start", "--title", "Other", "--body-file", f.bodyFile(""))
	contains(t, reused.stdout, "#8 reused (same title)")
	f.setenv("FORGE_TASK_OPEN_ISSUES_LIMIT", "3")
	created := f.runTool("start", "--title", "Brand new", "--body-file", f.bodyFile(""))
	contains(t, created.stdout, "#20 created")
}

func TestStartWithoutProjectAndClosedIssue(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"projects": []any{}})
	result := f.runTool("start", "--issue", "7")
	contains(t, result.stdout, "no linked Project")
	truth(t, !f.anyCall(func(c []string) bool { return strings.Contains(joined(c), "addProjectV2ItemById") }))
	f.edit(func(state jsonMap) { issue(state, "7")["state"] = "CLOSED" })
	code(t, f.runTool("start", "--issue", "7"), 1)
}

func TestTrackNewIssuePlannedWithMilestone(t *testing.T) {
	f := newFixture(t)
	f.config("[status]\nplanned = \"Backlog\"\n", false, "")
	f.update(jsonMap{"milestones": []any{"M1", "M2"}})
	result := f.runTool("track", "--title", "Later", "--body-file", f.bodyFile(""), "--milestone", "M2")
	code(t, result, 0)
	contains(t, result.stdout, "#20 created")
	contains(t, result.stdout, "#20 in milestone M2")
	contains(t, result.stdout, "Project  Work: Backlog")
	equal(t, issue(f.state(), "20")["milestone"], jsonMap{"title": "M2"})
	equal(t, statusOf(f), jsonMap{"ITEM_I_20": "opt_back"})
}

func TestTrackNewIssueWithoutPlannedOrMilestone(t *testing.T) {
	f := newFixture(t)
	result := f.runTool("track", "--title", "Later", "--body-file", f.bodyFile(""))
	code(t, result, 0)
	contains(t, result.stdout, "#20 created")
	contains(t, result.stdout, "Work: added without a Status (no `planned` status in .agents/forge.toml)")
	equal(t, statusOf(f), jsonMap{"ITEM_I_20": nil})
	equal(t, issue(f.state(), "20")["milestone"], any(nil))
	truth(t, !f.anyCall(func(c []string) bool { return strings.Contains(joined(c), "updateProjectV2ItemFieldValue") }))
	truth(t, !f.called("api", "--paginate"))
}

func TestTrackReusedIssueKeepsBodyAndMovesMilestone(t *testing.T) {
	f := newFixture(t)
	f.config("[status]\nplanned = \"Backlog\"\n", false, "")
	f.update(jsonMap{"milestones": []any{"M2"}})
	body := issue(f.state(), "7")["body"]
	var result run
	for _, args := range [][]string{{"--issue", "7"}, {"--title", "Task", "--body-file", f.bodyFile("other\n")}} {
		result = f.runTool(append(append([]string{"track"}, args...), "--milestone", "M2")...)
		code(t, result, 0)
		contains(t, result.stdout, "#7 reused")
	}
	contains(t, result.stdout, "#7 in milestone M2")
	equal(t, f.callsWith("issue", "edit"), [][]string{{"issue", "edit", "7", "-R", "o/r", "--milestone", "M2"}})
	truth(t, !f.called("issue", "create"))
	equal(t, issue(f.state(), "7")["body"], body)
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_back"})
	contains(t, result.stdout, "Work: already Backlog")
}

func TestTrackReusedIssueWithoutPlannedAndOneWithAStatus(t *testing.T) {
	f := newFixture(t)
	result := f.runTool("track", "--issue", "7")
	code(t, result, 0)
	contains(t, result.stdout, "#7 reused")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": nil})
	truth(t, !f.called("issue", "edit"))
	f.config("[status]\nplanned = \"Backlog\"\n", false, "")
	f.update(jsonMap{"status": jsonMap{"ITEM_I_7": "opt_prog"}})
	result = f.runTool("track", "--issue", "7")
	code(t, result, 0)
	contains(t, result.stdout, "already In progress; track never moves an issue that has a Status")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_prog"})
}

func TestTrackStopsBeforeCreatingOnMissingStatusOrMilestone(t *testing.T) {
	f := newFixture(t)
	f.config("[status]\nplanned = \"Someday\"\n", false, "")
	result := f.runTool("track", "--title", "Later", "--body-file", f.bodyFile(""))
	code(t, result, 1)
	contains(t, result.stderr, "needs a human: Project 'Work' has no Status option 'Someday' (available: Backlog, "+
		"In progress, Review, Ready to release, Done)")
	f.config("[status]\nplanned = \"Backlog\"\n", false, "")
	result = f.runTool("track", "--title", "Later", "--body-file", f.bodyFile(""), "--milestone", "M9")
	code(t, result, 1)
	contains(t, result.stderr, "no open milestone 'M9' (open: none)")
	truth(t, !f.called("issue", "create"))
	equal(t, statusOf(f), jsonMap{})
}

func TestTrackWithoutProject(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"projects": []any{}})
	result := f.runTool("track", "--issue", "7")
	code(t, result, 0)
	contains(t, result.stdout, "Project  no linked Project")
}

func TestStatusMovesToAConfiguredStepAndCommentsOnlyWhenAsked(t *testing.T) {
	f := newFixture(t)
	f.config("[status]\nplanned = \"Backlog\"\nverify = \"Ready to release\"\n", false, "")
	result := f.runTool("status", "7", "planned")
	code(t, result, 0)
	contains(t, result.stdout, "Project  Work: Backlog (was not in the Project)")
	equal(t, f.state()["comments"], []any{})
	result = f.runTool("status", "7", "verify", "--comment", "waiting for the release")
	code(t, result, 0)
	contains(t, result.stdout, "Work: Ready to release (was Backlog)")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_rel"})
	equal(t, f.state()["comments"], []any{[]any{"7", "Status Ready to release: waiting for the release"}})
}

func TestStatusAlreadySetDoesNothing(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"status": jsonMap{"ITEM_I_7": "opt_prog"}})
	result := f.runTool("status", "7", "start", "--comment", "again")
	code(t, result, 0)
	contains(t, result.stdout, "Work: already In progress; nothing done (no comment)")
	equal(t, f.state()["comments"], []any{})
	truth(t, !f.anyCall(func(c []string) bool { return strings.Contains(joined(c), "updateProjectV2ItemFieldValue") }))
	truth(t, !f.anyCall(func(c []string) bool { return strings.Contains(joined(c), "addProjectV2ItemById") }))
}

func TestStatusRefusesMissingKeyDoneAndMissingOption(t *testing.T) {
	f := newFixture(t)
	for _, entry := range [][2]string{
		{"planned", "no `planned` step in [status] of .agents/forge.toml (configured: start, merged)"},
		{"done", "`done` belongs to the release"}, {"Done", "`done` belongs to the release"}} {
		result := f.runTool("status", "7", entry[0])
		code(t, result, 1)
		contains(t, result.stderr, entry[1])
	}
	f.config("[status]\ndone = \"Done\"\nplanned = \"Icebox\"\n", false, "")
	contains(t, f.runTool("status", "7", "done").stderr, "`done` belongs to the release")
	result := f.runTool("status", "7", "planned")
	code(t, result, 1)
	contains(t, result.stderr, "needs a human: Project 'Work' has no Status option 'Icebox' (available: Backlog, "+
		"In progress, Review, Ready to release, Done); Status options are never created here")
	equal(t, statusOf(f), jsonMap{})
	f.update(jsonMap{"projects": []any{}})
	contains(t, f.runTool("status", "7", "start").stderr, "links no Project")
}

func TestPolicyComesFromMainNotFromAWorktreeWithoutConfig(t *testing.T) {
	f := newFixture(t)
	f.config("[status]\nstart = \"Backlog\"\n", false, "")
	f.git(f.feat, "rm", "-q", ".agents/forge.toml")
	f.git(f.feat, "commit", "-qm", "drop config")
	result := f.runTool("start", "--issue", "7")
	code(t, result, 0)
	main := f.git(f.main, "rev-parse", "origin/main")
	contains(t, result.stdout, "Config   origin/main@"+main[:12])
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_back"})
}

func TestADifferentWorktreeConfigWarnsAndMainWins(t *testing.T) {
	f := newFixture(t)
	f.write(filepath.Join(f.feat, ".agents/forge.toml"), "required_checks = [\"gate\"]\n"+config+
		"[status]\nstart = \"Review\"\n")
	result := f.runTool("start", "--issue", "7")
	code(t, result, 0)
	contains(t, result.stderr, "warning: this worktree's .agents/forge.toml differs from origin/main in "+
		"required_checks, status.start; using origin/main")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_prog"})
}

func TestMainWithoutConfigUsesTheDefaults(t *testing.T) {
	f := newFixture(t)
	f.git(f.main, "rm", "-q", ".agents/forge.toml")
	f.git(f.main, "commit", "-qm", "drop config")
	f.git(f.main, "push", "-q", "origin", "main")
	main := f.git(f.main, "rev-parse", "HEAD")
	result := f.runTool("-R", "o/r", "start", "--issue", "7")
	code(t, result, 0)
	contains(t, result.stdout, "Config   defaults (no .agents/forge.toml on origin/main@"+main[:12]+")")
	contains(t, result.stderr, "differs from origin/main")
	noSlug := f.runTool("start", "--issue", "7")
	code(t, noSlug, 1)
	contains(t, noSlug.stderr, "cannot tell the GitHub repository from remote origin")
}

func TestAnUnreachableRemoteStopsWithoutTheWorktreeConfig(t *testing.T) {
	f := newFixture(t)
	f.git(f.main, "remote", "set-url", "origin", filepath.Join(f.base, "gone.git"))
	result := f.runTool("start", "--issue", "7")
	code(t, result, 1)
	contains(t, result.stderr, "needs a human: cannot read the default branch of origin")
	contains(t, result.stderr, "never used instead")
	notContains(t, result.stdout, "Config")
	equal(t, len(f.calls()), 0)
}

func TestFinishConfigFromHeadOnAPRThatChangesIt(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"checks": []any{jsonMap{"name": "gate", "state": "SUCCESS", "bucket": "pass"},
		jsonMap{"name": "frontend", "state": "SKIPPED", "bucket": "skipping"}}})
	f.config("required_checks = [\"gate\"]\n", true, "")
	blocked := f.finish()
	code(t, blocked, 1) // the PR cannot loosen its own policy without the flag
	contains(t, blocked.stderr, "frontend: skipping")
	contains(t, blocked.stderr, "differs from origin/main in required_checks")
	result := f.finish("--config-from-head")
	code(t, result, 0)
	truth(t, strings.HasPrefix(result.stdout, "Config   feat/x@"+f.head[:12]+" (PR head, --config-from-head)\n"),
		result.stdout)
	equal(t, strings.Count(result.stdout, "Config   "), 1, result.stdout)
	contains(t, result.stdout, "required gate passed; other checks: 0 passed, 1 skipped")
	equal(t, pr(f.state())["state"], "MERGED")
}

func TestFinishConfigFromHeadRefusedWhenThePRLeavesIt(t *testing.T) {
	f := newFixture(t)
	result := f.finish("--config-from-head")
	code(t, result, 1)
	contains(t, result.stderr, "--config-from-head: PR #9 does not change .agents/forge.toml")
	truth(t, !f.called("pr", "merge"))
	truth(t, !f.called("pr", "ready"))
	f.config("", true, strings.Replace(config, `"o/r"`, `"o/other"`, 1))
	result = f.finish("--config-from-head")
	code(t, result, 1)
	contains(t, result.stderr, "the PR head names o/other via origin")
	truth(t, !f.called("pr", "merge"))
}

func TestReadyMarksThePRAndMovesClosingAndReferencedIssues(t *testing.T) {
	f := newFixture(t)
	f.config("[status]\nready = \"Review\"\n", false, "")
	f.edit(func(state jsonMap) {
		copyIssue(state, "8", "Task")
		pr(state)["body"] = "Work.\n\nRefs #8\n"
	})
	result := f.runTool("ready", "9")
	code(t, result, 0)
	equal(t, pr(f.state())["isDraft"], false)
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_rev", "ITEM_I_8": "opt_rev"})
	comments := f.state()["comments"].([]any)
	var numbers []string
	for _, comment := range comments {
		numbers = append(numbers, comment.([]any)[0].(string))
	}
	slices.Sort(numbers)
	equal(t, numbers, []string{"7", "8"})
	contains(t, comments[0].([]any)[1].(string), "Ready for review: https://github.com/o/r/pull/9")
}

// commented is the issues ready commented on #9's run, in order of number.
func commented(f *fixture) []string {
	var numbers []string
	for _, comment := range f.state()["comments"].([]any) {
		numbers = append(numbers, comment.([]any)[0].(string))
	}
	slices.Sort(numbers)
	return numbers
}

func TestReadyOnADevelopPRReadsOnlyLinkLines(t *testing.T) {
	// GitHub lists no closing issue on a PR into a non-default branch, so the body's link lines are all there is.
	for name, c := range map[string]struct {
		body string
		want []string
	}{
		"closes on the first line":        {"Closes #8\n\nWork.\n", []string{"8"}},
		"closes in the ending run":        {"Work.\n\nCloses #8\n", []string{"8"}},
		"inside a fence":                  {"Work.\n\n```\nRefs #8\n```\n", nil},
		"ending run after a closed fence": {"Work.\n\n```\nx\n```\n\nRefs #8\n", nil},
		"extra text on the line":          {"Refs #8 (PR 1 of 2)\n\nWork.\n", nil},
		"the middle of the body":          {"Work.\n\nRefs #8\n\nMore.\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.config("develop = \"develop\"\n", false, "")
			f.edit(func(state jsonMap) {
				copyIssue(state, "8", "Task")
				pr(state)["baseRefName"] = "develop"
				pr(state)["closingIssuesReferences"] = []any{}
				pr(state)["body"] = c.body
			})
			result := f.runTool("ready", "9")
			code(t, result, 0)
			equal(t, commented(f), c.want, c.body)
		})
	}
}

func TestReadyIntoTheDefaultBranchReadsRefsAnywhereAndOnlyGitHubsClosing(t *testing.T) {
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	f.edit(func(state jsonMap) {
		copyIssue(state, "8", "Task")
		copyIssue(state, "9", "Other")
		pr(state)["body"] = "Work, Refs #8 (PR 1 of 2).\n\nCloses #9\n"
	})
	result := f.runTool("ready", "9")
	code(t, result, 0)
	equal(t, commented(f), []string{"7", "8"})
}

func TestReadySkipsZeroAndOverRangeNumbers(t *testing.T) {
	for _, base := range []string{"main", "develop"} {
		t.Run(base, func(t *testing.T) {
			f := newFixture(t)
			f.config("develop = \"develop\"\n", false, "")
			f.edit(func(state jsonMap) {
				copyIssue(state, "8", "Task")
				pr(state)["baseRefName"] = base
				pr(state)["body"] = "Refs #12345678901234567890\n\nRefs #0\n\nRefs #98765432109876543210\nRefs #8\n"
			})
			result := f.runTool("ready", "9")
			code(t, result, 0)
			equal(t, commented(f), []string{"7", "8"})
		})
	}
}

func TestReadyWithoutAReadyStatusOnlyComments(t *testing.T) {
	f := newFixture(t)
	result := f.runTool("ready", "9")
	code(t, result, 0)
	contains(t, result.stdout, "no `ready` status configured")
	equal(t, statusOf(f), jsonMap{})
	equal(t, len(f.state()["comments"].([]any)), 1)
}

func TestMergeAuthorGitPassesTheCheckoutEmailToTheMerge(t *testing.T) {
	f := newFixture(t)
	f.config("merge_author = \"git\"\n", false, "")
	for _, checkout := range []string{f.main, f.feat} {
		f.git(checkout, "config", "user.email", "owner@example.invalid")
	}
	result := f.finish()
	code(t, result, 0)
	truth(t, f.called("pr", "merge", "9", "-R", "o/r", "--merge", "--match-head-commit", f.head, "--author-email",
		"owner@example.invalid"), f.calls())
}

func TestMergeAuthorOnlyAcceptsGit(t *testing.T) {
	f := newFixture(t)
	f.config("merge_author = \"me@example.invalid\"\n", false, "")
	contains(t, f.runTool("ready", "9").stderr, `merge_author must be "git"`)
}

func TestWithoutMergeAuthorTheMergeNamesNoAuthor(t *testing.T) {
	f := newFixture(t)
	code(t, f.finish(), 0)
	merges := f.callsWith("pr", "merge")
	truth(t, len(merges) > 0, merges)
	for _, call := range merges {
		truth(t, !slices.Contains(call, "--author-email"), call)
	}
}

func TestAConfiguredMergedStatusAndFurtherKeys(t *testing.T) {
	f := newFixture(t)
	f.config("[status]\nshipped = \"\"\n", false, "")
	contains(t, f.runTool("ready", "9").stderr, "[status] values must be Project Status names (shipped)")
	f.config("[status]\nmerged = \"Ready to release\"\nshipped = \"Done\"\n", false, "")
	result := f.finish()
	code(t, result, 0)
	equal(t, statusOf(f)["ITEM_I_7"], "opt_rel")
}

func TestAMergeQueueStopsAsQueuedThenResumes(t *testing.T) {
	f := newFixture(t)
	f.config("merge_queue = true\n", false, "")
	before := f.git(f.main, "rev-parse", "HEAD")
	f.update(jsonMap{"merge_result": "QUEUED"})
	queued := f.finish()
	code(t, queued, 1)
	contains(t, queued.stderr, "queued: PR #9 is in the merge queue")
	merges := f.callsWith("pr", "merge")
	equal(t, len(merges), 1)
	for _, flag := range []string{"--merge", "--squash", "--rebase"} {
		truth(t, !slices.Contains(merges[0], flag), merges[0])
	}
	equal(t, f.git(f.main, "rev-parse", "HEAD"), before, "nothing after the merge ran")
	again := f.finish() // still queued: no second enqueue
	contains(t, again.stderr, "queued")
	equal(t, len(f.callsWith("pr", "merge")), 1)
	f.update(jsonMap{"merge_result": "MERGED", "queued": false})
	gh := runCommand(t, f.env, f.feat, "gh", "pr", "merge", "9", "--match-head-commit", f.head)
	equal(t, gh, 0)
	done := f.finish()
	code(t, done, 0)
	contains(t, done.stdout, "already merged")
}

func TestOpenDraftWithRefsAndIssueComment(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { delete(state["prs"].(jsonMap), "9") })
	result := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""))
	code(t, result, 0)
	opened := f.state()["prs"].(jsonMap)["20"].(jsonMap)
	equal(t, opened["isDraft"], true)
	equal(t, opened["body"], "Refs #7\n\n## Outcome\n\nDo it.\n")
	equal(t, opened["closingIssuesReferences"], []any{})
	equal(t, f.state()["comments"], []any{[]any{"7", "Draft PR: https://github.com/o/r/pull/20"}})
	// The PR is never added to the Project; its issue is, In progress (#520).
	adds := 0
	for _, call := range f.calls() {
		if strings.Contains(joined(call), "addProjectV2ItemById") {
			adds++
			truth(t, slices.Contains(call, "content=I_7"), call)
		}
	}
	equal(t, adds, 1)
	equal(t, f.state()["status"], jsonMap{"ITEM_I_7": "opt_prog"})
	contains(t, result.stdout, "Project  Work: In progress (was not in the Project)\n")
}

func TestOpenWritesTheLinkAsTheFirstLine(t *testing.T) {
	for name, c := range map[string]struct {
		body  string
		flags []string
		want  string
	}{
		"refs":                          {"## Outcome\n\nDo it.\n", nil, "Refs #7\n\n## Outcome\n\nDo it.\n"},
		"closes":                        {"## Outcome\n\nDo it.\n", []string{"--closes"}, "Closes #7\n\n## Outcome\n\nDo it.\n"},
		"the first line already is it":  {"Refs #7\n\nDo it.\n", nil, "Refs #7\n\nDo it.\n"},
		"the first line already closes": {"Closes #7\n\nDo it.\n", []string{"--closes"}, "Closes #7\n\nDo it.\n"},
		"the whole body is it":          {"Refs #7", nil, "Refs #7"},
		"the first line only starts with it": {"Refs #7 (PR 1 of 2)\n\nDo it.\n", nil,
			"Refs #7\n\nRefs #7 (PR 1 of 2)\n\nDo it.\n"},
		"another line starts with it": {"Do it.\n\nRefs #7 (PR 1 of 2)\n", nil,
			"Refs #7\n\nDo it.\n\nRefs #7 (PR 1 of 2)\n"},
		"a later line is exactly it": {"Do it.\n\nRefs #7\n", nil, "Refs #7\n\nDo it.\n\nRefs #7\n"},
		"the other keyword is first": {"Refs #7\n\nDo it.\n", []string{"--closes"}, "Closes #7\n\nRefs #7\n\nDo it.\n"},
		"a longer number is first":   {"Refs #70\n", nil, "Refs #7\n\nRefs #70\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.edit(func(state jsonMap) { delete(state["prs"].(jsonMap), "9") })
			args := []string{"open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(c.body)}
			code(t, f.runTool(append(args, c.flags...)...), 0)
			equal(t, f.state()["prs"].(jsonMap)["20"].(jsonMap)["body"], c.want)
		})
	}
}

// open reads --body-file as Path.read_text() reads it: relative to the working directory, with universal newlines.
func TestOpenReadsARelativeBodyFileWithUniversalNewlines(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { delete(state["prs"].(jsonMap), "9") })
	f.write(filepath.Join(f.feat, "notes/body.md"), "## Outcome\r\n\r\nDo it.\rRefs #7\r\n")
	result := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", "notes/body.md")
	code(t, result, 0)
	equal(t, f.state()["prs"].(jsonMap)["20"].(jsonMap)["body"], "Refs #7\n\n## Outcome\n\nDo it.\nRefs #7\n")
}

func TestOpenClosesAndReuseAndUnpushed(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { delete(state["prs"].(jsonMap), "9") })
	result := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""), "--closes")
	code(t, result, 0)
	contains(t, f.state()["prs"].(jsonMap)["20"].(jsonMap)["body"].(string), "Closes #7")
	again := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""))
	contains(t, again.stdout, "#20 reused")
	equal(t, len(f.state()["comments"].([]any)), 1)
	f.write(filepath.Join(f.feat, "more.txt"), "x\n")
	f.git(f.feat, "add", "more.txt")
	f.git(f.feat, "commit", "-qm", "more")
	unpushed := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""))
	code(t, unpushed, 1)
	contains(t, unpushed.stderr, "push the branch first")
}

func TestOpenTargetsTheConfiguredDevelopBranchUnlessBaseIsGiven(t *testing.T) {
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	f.edit(func(state jsonMap) { delete(state["prs"].(jsonMap), "9") })
	result := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""))
	code(t, result, 0)
	equal(t, f.state()["prs"].(jsonMap)["20"].(jsonMap)["baseRefName"], "develop")
	contains(t, result.stdout, "PR       draft created into develop with `Refs #7`")
	f.edit(func(state jsonMap) { state["prs"].(jsonMap)["20"].(jsonMap)["state"] = "CLOSED" })
	override := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""), "--base", "main")
	code(t, override, 0)
	equal(t, f.state()["prs"].(jsonMap)["21"].(jsonMap)["baseRefName"], "main")
	f.git(f.feat, "checkout", "-q", "-b", "develop")
	refused := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""))
	code(t, refused, 1)
	contains(t, refused.stderr, "run open from the task branch, not develop")
}

func TestOpenWithoutDevelopTargetsTheDefaultBranch(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { delete(state["prs"].(jsonMap), "9") })
	result := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""))
	code(t, result, 0)
	equal(t, f.state()["prs"].(jsonMap)["20"].(jsonMap)["baseRefName"], "main")
}

func TestDevelopMustNameAnotherBranch(t *testing.T) {
	f := newFixture(t)
	for _, value := range []string{`"main"`, `""`, "3"} {
		f.config("develop = "+value+"\n", false, "")
		result := f.runTool("ready", "9")
		code(t, result, 1)
		contains(t, result.stderr, "develop must be a branch name other than the default branch main")
	}
}

func TestDevelopRefusesWhitespaceAndALeadingDash(t *testing.T) {
	f := newFixture(t)
	for _, value := range []string{`" develop"`, `"develop "`, `"dev elop"`, `"dev\telop"`, `"-x"`} {
		f.config("develop = "+value+"\n", false, "")
		result := f.runTool("ready", "9")
		code(t, result, 1)
		contains(t, result.stderr, "develop must be a branch name other than the default branch main "+
			"(no whitespace, no leading -")
	}
}

func TestOpenReusesOnlyAnOpenPRIntoTheSameBase(t *testing.T) {
	f := newFixture(t)
	f.config("develop = \"develop\"\n", false, "")
	f.edit(func(state jsonMap) { delete(state["prs"].(jsonMap), "9") })
	first := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""))
	code(t, first, 0)
	again := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""))
	contains(t, again.stdout, "#20 reused")
	other := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""), "--base", "main")
	code(t, other, 0)
	notContains(t, other.stdout, "reused")
	contains(t, other.stdout, "PR       draft created into main")
	equal(t, f.state()["prs"].(jsonMap)["21"].(jsonMap)["baseRefName"], "main")
}

func TestARetiredTestsTableIsIgnoredWithAWarning(t *testing.T) {
	f := newFixture(t)
	f.config("[tests]\npolicy = \"required\"\ntest_paths = [\"tests/**\"]\n", false, "")
	f.edit(func(state jsonMap) { pr(state)["body"] = "Work, with no test-authoring section.\n" })
	warning := "[tests] is retired and ignored; remove it"
	ready := f.runTool("ready", "9")
	code(t, ready, 0)
	equal(t, strings.Count(ready.stderr, warning), 1, ready.stderr)
	equal(t, pr(f.state())["isDraft"], false)
	result := f.finish()
	code(t, result, 0)
	equal(t, strings.Count(result.stderr, warning), 1, result.stderr)
	equal(t, pr(f.state())["state"], "MERGED")
}

// runCommand runs name with env in cwd and returns its exit status.
func runCommand(t *testing.T, env []string, cwd, name string, args ...string) int {
	t.Helper()
	path, err := lookPath(name, env)
	must(t, err)
	process, err := os.StartProcess(path, append([]string{name}, args...), &os.ProcAttr{Dir: cwd, Env: env,
		Files: []*os.File{nil, os.Stderr, os.Stderr}})
	must(t, err)
	state, err := process.Wait()
	must(t, err)
	return state.ExitCode()
}
