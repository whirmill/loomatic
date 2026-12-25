package forgetask

// #520: open marks the issue's `start` on the Project, audit reads the drift between the issues and the Project, and
// finish into the default branch audits first (every PR without a develop policy, the promotion PR with one).

import (
	"fmt"
	"strings"
	"testing"
)

// addIssue adds issue n to the state, in the given state ("OPEN" or "CLOSED").
func addIssue(state jsonMap, n int, issueState string) {
	state["issues"].(jsonMap)[fmt.Sprint(n)] = jsonMap{"id": fmt.Sprintf("I_%d", n), "number": n,
		"title": fmt.Sprintf("Issue %d", n), "url": fmt.Sprintf("https://github.com/o/r/issues/%d", n),
		"state": issueState, "body": "- [x] done\n"}
}

// board sets each issue's Project item: an option id, nil for an item without a Status.
func (f *fixture) board(items jsonMap) {
	f.edit(func(state jsonMap) {
		for key, value := range items {
			state["status"].(jsonMap)["ITEM_I_"+key] = value
		}
	})
}

func (f *fixture) openPR(extra ...string) run {
	f.edit(func(state jsonMap) { delete(state["prs"].(jsonMap), "9") })
	return f.runTool(append([]string{"open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile("")},
		extra...)...)
}

func TestOpenMarksTheIssueStartUnlessItIsAtStartOrLater(t *testing.T) {
	for name, c := range map[string]struct {
		planned string
		before  any // the issue's item: absent ("-"), nil (no Status) or an option id
		after   any
		line    string
	}{
		"not in the Project":       {"", "-", "opt_prog", "Project  Work: In progress (was not in the Project)"},
		"without a Status":         {"", nil, "opt_prog", "Project  Work: In progress (was no Status)"},
		"at planned":               {"planned = \"Backlog\"\n", "opt_back", "opt_prog", "Project  Work: In progress (was Backlog)"},
		"already at start":         {"", "opt_prog", "opt_prog", "Project  Work: already In progress\n"},
		"later: in review":         {"", "opt_rev", "opt_rev", "Project  Work: already Review; open never moves an issue past `planned` (use status)"},
		"later: done":              {"", "opt_done", "opt_done", "Project  Work: already Done; open never moves"},
		"Backlog not planned here": {"", "opt_back", "opt_back", "Project  Work: already Backlog; open never moves"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			if c.planned != "" {
				f.config("[status]\n"+c.planned, false, "")
			}
			if c.before != "-" {
				f.board(jsonMap{"7": c.before})
			}
			result := f.openPR()
			code(t, result, 0)
			contains(t, result.stdout, c.line)
			equal(t, statusOf(f), jsonMap{"ITEM_I_7": c.after})
		})
	}
}

func TestOpenMarksTheStartOnAReusedPRToo(t *testing.T) {
	f := newFixture(t)
	code(t, f.openPR(), 0)
	f.board(jsonMap{"7": nil})
	again := f.runTool("open", "--issue", "7", "--title", "Change", "--body-file", f.bodyFile(""))
	code(t, again, 0)
	contains(t, again.stdout, "#20 reused")
	contains(t, again.stdout, "Project  Work: In progress (was no Status)")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_prog"})
}

func TestOpenLeavesAClosedIssueAndWorksWithoutAProject(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { issue(state, "7")["state"] = "CLOSED" })
	f.board(jsonMap{"7": "opt_done"})
	closed := f.openPR()
	code(t, closed, 0)
	contains(t, closed.stdout, "Project  #7 is closed; Status left as it is")
	equal(t, statusOf(f), jsonMap{"ITEM_I_7": "opt_done"})

	g := newFixture(t)
	g.update(jsonMap{"projects": []any{}})
	none := g.openPR()
	code(t, none, 0)
	contains(t, none.stdout, "Project  no linked Project")
}

func TestOpenStopsBeforeCreatingThePRWhenTheProjectLacksTheStartStatus(t *testing.T) {
	f := newFixture(t)
	f.config("[status]\nstart = \"Doing\"\n", false, "")
	result := f.openPR()
	code(t, result, 1)
	contains(t, result.stderr, "Project 'Work' has no Status option 'Doing'")
	truth(t, !f.called("pr", "create"))
	equal(t, f.state()["comments"], []any{})
}

// driftBoard: issue 7 open In progress (in step); 8 open, not on the Project; 10 open without a Status; 11 and 16
// closed In progress; 12 closed Done; 13 closed without a Status; 14 closed in Review (no `ready` step by default);
// 15 closed, closed by PR 9, not on the Project; a pull request's item and another repository's closed issue In
// progress. Eight items: four pages of two.
func (f *fixture) driftBoard() {
	f.edit(func(state jsonMap) {
		addIssue(state, 8, "OPEN")
		addIssue(state, 10, "OPEN")
		for _, n := range []int{11, 12, 13, 14, 15, 16} {
			addIssue(state, n, "CLOSED")
		}
		closing := pr(state)["closingIssuesReferences"].([]any)
		pr(state)["closingIssuesReferences"] = append(closing, jsonMap{"id": "I_15", "number": 15,
			"repository": jsonMap{"name": "r", "owner": jsonMap{"login": "o"}}})
		state["extra_items"] = []any{
			jsonMap{"content": jsonMap{}, "fieldValueByName": jsonMap{"name": "In progress"}},
			jsonMap{"content": jsonMap{"number": 99, "state": "CLOSED", "repository": jsonMap{"nameWithOwner": "o/other"}},
				"fieldValueByName": jsonMap{"name": "In progress"}},
		}
	})
	f.board(jsonMap{"7": "opt_prog", "10": nil, "11": "opt_prog", "12": "opt_done", "13": nil, "14": "opt_rev",
		"16": "opt_prog"})
}

func TestAuditReportsEachDriftWithItsRepairAndExits1(t *testing.T) {
	f := newFixture(t)
	f.driftBoard()
	before := f.state()
	result := f.runIn(f.main, "audit", "--pr", "9")
	code(t, result, 1)
	contains(t, result.stderr, "forge-task audit: needs a human: the Project 'Work' has drifted from the issues (5):\n"+
		"  #8 open, not on the Project: forge-task status 8 start\n"+
		"  #10 open, on the Project without a Status: forge-task status 10 start\n"+
		"  #11 closed, Status In progress is before `merged`: forge-task status 11 merged\n"+
		"  #16 closed, Status In progress is before `merged`: forge-task status 16 merged\n"+
		"  #15, which PR #9 closes, is not on the Project (closed): forge-task status 15 merged\n"+
		"Run each repair command, then audit again.\n")
	notContains(t, result.stderr, "#99")
	notContains(t, result.stderr, "#14")
	// Read-only: the state is unchanged and no mutation was sent.
	equal(t, f.state(), before)
	truth(t, !f.anyCall(func(c []string) bool {
		text := joined(c)
		return strings.Contains(text, "mutation") || strings.HasPrefix(text, "issue comment") ||
			strings.HasPrefix(text, "issue edit") || strings.HasPrefix(text, "issue close")
	}), f.calls())
	// Without --pr the PR's closing issue is not read.
	plain := f.runIn(f.main, "audit")
	code(t, plain, 1)
	contains(t, plain.stderr, "has drifted from the issues (4):")
	notContains(t, plain.stderr, "#15")
}

// The repairs audit prints are forge-task's own commands, and they work on a repository without a develop policy.
func TestAuditRepairsWithStatusThenPasses(t *testing.T) {
	f := newFixture(t)
	f.driftBoard()
	for _, repair := range [][]string{{"8", "start"}, {"10", "start"}, {"11", "merged"}, {"16", "merged"},
		{"15", "merged"}} {
		code(t, f.runIn(f.main, "status", repair[0], repair[1]), 0)
	}
	result := f.runIn(f.main, "audit", "--pr", "9")
	code(t, result, 0)
	contains(t, result.stdout, "Audit    Work: no drift (3 open issues, each on it with a Status; 6 closed issues on "+
		"it, none before `merged`; PR #9 closes 2, all on it)\n")
}

// The Status names come from the policy: with `planned` the repair of an open issue is track, a closed issue in any
// configured step before `merged` drifts, and a Status no such step names does not.
func TestAuditReadsTheStepsFromThePolicy(t *testing.T) {
	f := newFixture(t)
	f.config("[status]\nplanned = \"Backlog\"\nready = \"Review\"\nmerged = \"Ready to release\"\n", false, "")
	f.edit(func(state jsonMap) {
		addIssue(state, 8, "OPEN")
		for _, n := range []int{11, 12, 13} {
			addIssue(state, n, "CLOSED")
		}
	})
	f.board(jsonMap{"7": "opt_back", "11": "opt_rev", "12": "opt_done", "13": "opt_rel"})
	result := f.runIn(f.main, "audit")
	code(t, result, 1)
	contains(t, result.stderr, "drifted from the issues (2):\n"+
		"  #8 open, not on the Project: forge-task track --issue 8\n"+
		"  #11 closed, Status Review is before `merged`: forge-task status 11 merged\n")
	code(t, f.runIn(f.main, "track", "--issue", "8"), 0)
	code(t, f.runIn(f.main, "status", "11", "merged"), 0)
	code(t, f.runIn(f.main, "audit"), 0)
}

func TestAuditWithoutALinkedProjectHasNothingToAudit(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"projects": []any{}})
	result := f.runIn(f.main, "audit")
	code(t, result, 0)
	contains(t, result.stdout, "Audit    no linked Project; nothing to audit\n")
}

func TestAuditStopsWhenTheOpenIssuesReachTheListingBound(t *testing.T) {
	f := newFixture(t)
	f.board(jsonMap{"7": "opt_prog"})
	f.setenv("FORGE_TASK_OPEN_ISSUES_LIMIT", "1")
	result := f.runIn(f.main, "audit")
	code(t, result, 1)
	contains(t, result.stderr, "o/r has at least 1 open issues, so the listing may be cut")
}

// Without a develop policy every finish into the default branch audits first: drift stops before anything changes.
func TestFinishWithoutDevelopAuditsEveryPRIntoTheDefaultBranch(t *testing.T) {
	f := newFixture(t)
	f.edit(func(state jsonMap) { addIssue(state, 8, "OPEN") })
	blocked := f.finish()
	code(t, blocked, 1)
	contains(t, blocked.stderr, "forge-task finish: needs a human: the Project 'Work' has drifted from the issues (1):\n"+
		"  #8 open, not on the Project: forge-task status 8 start\n"+
		"The merge into the default branch is blocked: run each repair command, then rerun finish.\n")
	truth(t, !f.called("pr", "ready"))
	truth(t, !f.called("pr", "merge"))
	equal(t, issue(f.state(), "7")["state"], "OPEN")
	code(t, f.runIn(f.main, "status", "8", "start"), 0)
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Audit    Work: no drift (2 open issues, each on it with a Status; 0 closed issues on "+
		"it, none before `merged`; PR #9 closes 1, all on it)\n")
	equal(t, statusOf(f)["ITEM_I_7"], "opt_done")
}

// With a develop policy a PR into develop is not audited; the promotion PR (head = develop) is.
func TestFinishWithDevelopAuditsOnlyThePromotion(t *testing.T) {
	f := newFixture(t)
	f.develop(false, "")
	f.edit(func(state jsonMap) { addIssue(state, 8, "OPEN") })
	feature := f.finish()
	code(t, feature, 0)
	notContains(t, feature.stdout, "Audit")
	truth(t, f.called("pr", "merge"))

	g := newFixture(t)
	g.config("develop = \"develop\"\n", false, "")
	dev := g.promotionPR()
	g.edit(func(state jsonMap) { addIssue(state, 8, "OPEN") })
	blocked := g.finish()
	code(t, blocked, 1)
	contains(t, blocked.stderr, "has drifted from the issues (1):\n  #8 open, not on the Project: forge-task status 8 "+
		"start\nThe merge into the default branch is blocked")
	truth(t, !g.called("pr", "ready"))
	truth(t, !g.called("pr", "merge"))
	equal(t, g.git(g.origin, "rev-parse", "refs/heads/develop"), g.head)
	truth(t, g.exists(dev))
	code(t, g.runIn(g.main, "status", "8", "start"), 0)
	result := g.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Audit    Work: no drift")
	truth(t, g.called("pr", "merge"))
}

// The promotion PR's open closing issues wait in develop: their repair is the integrated step when configured.
func TestAuditRepairsAPromotionsOpenClosingIssueWithIntegrated(t *testing.T) {
	f := newFixture(t)
	f.config("", false, "develop = \"develop\"\n"+config+"[status]\nintegrated = \"Ready to release\"\n")
	f.promotionPR()
	result := f.runIn(f.main, "audit", "--pr", "9")
	code(t, result, 1)
	contains(t, result.stderr, "  #7 open, not on the Project (PR #9 closes it): forge-task status 7 integrated\n")
}

// Round 2 (review of #524): the fail-closed paths, merged's own Status, and the develop PR's links.

// A Project that cannot be read stops finish into the default branch before anything changes.
func TestFinishStopsWhenTheProjectCannotBeRead(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"items_fail": true})
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "HTTP 502")
	truth(t, !f.called("pr", "ready"))
	truth(t, !f.called("pr", "merge"))
	equal(t, issue(f.state(), "7")["state"], "OPEN")
}

// itemsCalls is the Project-items queries sent.
func (f *fixture) itemsCalls() [][]string {
	var found [][]string
	for _, call := range f.calls() {
		if strings.Contains(joined(call), "pageInfo") {
			found = append(found, call)
		}
	}
	return found
}

// GraphQL's endCursor is a nullable String: more items with a null one stop, and no "None" cursor is ever sent.
func TestAuditStopsOnMoreItemsWithANullCursor(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"items_null_cursor": true})
	result := f.runIn(f.main, "audit")
	code(t, result, 1)
	contains(t, result.stderr, "forge-task audit: needs a human: the Project 'Work' reports more items without a cursor\n")
	equal(t, len(f.itemsCalls()), 1)
	truth(t, !f.anyCall(func(c []string) bool { return strings.Contains(joined(c), "cursor=") }), f.calls())
}

// A Project longer than the page bound stops rather than pass unread.
func TestAuditStopsAtThePageBound(t *testing.T) {
	f := newFixture(t)
	f.update(jsonMap{"items_endless": true})
	result := f.runIn(f.main, "audit")
	code(t, result, 1)
	contains(t, result.stderr, "the Project 'Work' has more than 10000 items; it cannot be read whole\n")
	equal(t, len(f.itemsCalls()), auditPages)
}

// An earlier step mapped to merged's own Status (a two-column board) never makes a closed issue drift: its repair
// would change nothing and block audit and finish for good.
func TestAuditNeverFlagsMergedsOwnStatus(t *testing.T) {
	for name, table := range map[string]string{
		"integrated is merged's":          "integrated = \"Done\"\nmerged = \"Done\"\n",
		"ready is merged's":               "ready = \"Done\"\nmerged = \"Done\"\n",
		"ready is merged.s, another case": "start = \"In progress\"\nready = \"DONE\"\nmerged = \"Done\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.config("[status]\n"+table, false, "")
			f.edit(func(state jsonMap) {
				addIssue(state, 11, "CLOSED")
				addIssue(state, 12, "CLOSED")
			})
			f.board(jsonMap{"7": "opt_prog", "11": "opt_done", "12": "opt_prog"})
			result := f.runIn(f.main, "audit")
			code(t, result, 1)
			contains(t, result.stderr, "drifted from the issues (1):\n"+
				"  #12 closed, Status In progress is before `merged`: forge-task status 12 merged\n")
			notContains(t, result.stderr, "#11")
			code(t, f.runIn(f.main, "status", "12", "merged"), 0)
			passed := f.runIn(f.main, "audit")
			code(t, passed, 0)
			contains(t, passed.stdout, "2 closed issues on it, none before `merged`")
		})
	}
}

// Into the develop branch the PR's issues are its links (Refs too): the lines say links, into the default branch
// closes.
func TestAuditOnADevelopPRSaysLinks(t *testing.T) {
	f := newFixture(t)
	f.develop(false, "")
	f.edit(func(state jsonMap) {
		addIssue(state, 15, "CLOSED")
		pr(state)["body"] = "Closes #7\n\nDo it.\n\nRefs #15\n"
	})
	result := f.runIn(f.main, "audit", "--pr", "9")
	code(t, result, 1)
	contains(t, result.stderr, "  #7 open, not on the Project (PR #9 links it): forge-task status 7 start\n"+
		"  #15, which PR #9 links, is not on the Project (closed): forge-task status 15 merged\n")
	notContains(t, result.stderr, "closes")
	code(t, f.runIn(f.main, "status", "7", "start"), 0)
	code(t, f.runIn(f.main, "status", "15", "merged"), 0)
	passed := f.runIn(f.main, "audit", "--pr", "9")
	code(t, passed, 0)
	contains(t, passed.stdout, "; PR #9 links 2, all on it)\n")
}
