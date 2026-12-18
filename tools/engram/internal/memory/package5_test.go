package memory

// tools/engram/tests/test_pi_engram_memory.py (MemoryPackageTests), part 5: relevance slots and the doctor.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// insert puts rows (title, topic, content, updated_at) straight into a store the CLI created; its data directory.
func (p *pkg) insert(repo *Repo, scope string, rows ...[4]string) string {
	p.t.Helper()
	store := storeInfo(p.root, repo, scope, false)
	var values [][]any
	for _, row := range rows {
		values = append(values, []any{store.Project, scope, "decision", row[0], row[2], row[1], row[3]})
	}
	sqlExecArgs(p.t, filepath.Join(store.Dir, "data/engram.db"), "INSERT INTO observations(project,scope,type,title,"+
		"content,topic_key,revision_count,updated_at) VALUES(?,?,?,?,?,?,1,?)", values...)
	return filepath.Join(store.Dir, "data")
}

// test_recall_relevance_slots_follow_changed_files
func TestRecallRelevanceSlotsFollowChangedFiles(t *testing.T) {
	p := newPkg(t)
	p.commitMain(p.a, map[string]string{"pkg/alpha.py": "a\n", "docs/beta.md": "b\n", "other.txt": "o\n"})
	p.git(p.a, "checkout", "-q", "-b", "feature")
	write(t, filepath.Join(p.a, "pkg/alpha.py"), "changed\n")
	p.git(p.a, "commit", "-q", "-am", "feature")
	write(t, filepath.Join(p.a, "docs/beta.md"), "uncommitted\n")
	write(t, filepath.Join(p.a, "new/gamma.toml"), "untracked\n")
	repo := p.repository(p.a, false)
	a := p.app()
	changed := a.changedFiles(repo)
	sorted := append([]string{}, changed...)
	sort.Strings(sorted)
	if strings.Join(sorted, ",") != "docs/beta.md,new/,pkg/alpha.py" {
		t.Fatalf("changed: %q", sorted)
	}
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "project fact", "project-only marker", "project", true)
	rows := [][4]string{{"alpha decision", "pkg/alpha", "About the alpha module", "2026-01-01 00:00:00"},
		{"beta caveat", "area/unrelated", "Edit `docs/beta.md:3` carefully", "2026-01-02 00:00:00"},
		{"zeta note", "area/zeta", "Nothing about this branch", "2026-01-03 00:00:00"},
		{"alpha thoughts", "area/thoughts", "A title hint, no path", "2026-01-04 00:00:00"}}
	for index := range 60 {
		rows = append(rows, [4]string{fmt.Sprintf("filler %d", index), fmt.Sprintf("filler/%d", index), "filler body",
			fmt.Sprintf("2026-06-%02d 00:%02d:00", 1+index%28, index)})
	}
	p.insert(repo, "project", rows...)
	plain := p.recallWith(p.app(), repo, "startup", RecallBudget, nil)
	if dumps(p.recallWith(p.app(), repo, "startup", RecallBudget, []string{})) != dumps(plain) {
		t.Fatal("no changes: today's output")
	}
	slotted := p.recallWith(p.app(), repo, "startup", RecallBudget, changed)
	exported := p.app()
	exported.seams.metadataSupported = func(*sqlConn) (bool, error) { return false, nil }
	if dumps(p.recallWith(exported, repo, "startup", RecallBudget, changed)) != dumps(slotted) {
		t.Fatal("the export fallback disagrees")
	}
	plainText, slottedText := get(plain, "text").(string), get(slotted, "text").(string)
	if len(plainText) > RecallBudget || len(slottedText) > RecallBudget {
		t.Fatal("over budget")
	}
	if strings.Contains(plainText, "alpha decision") || strings.Contains(plainText, "On this branch's changed files") ||
		get(slotted, "notes") != get(plain, "notes") {
		t.Fatalf("plain: %s", plainText)
	}
	parts := strings.SplitN(slottedText, "On this branch's changed files (2 of 2):\n", 2)
	if len(parts) != 2 {
		t.Fatalf("slotted: %s", slottedText)
	}
	section := strings.Split(strings.SplitN(parts[1], "\n\n", 2)[0], "\n")
	// beta cites docs/beta.md (4); alpha's topic pkg/alpha names the top-level pkg/ (1) and a stem (2).
	if len(section) != 2 || !strings.HasPrefix(section[0], "- [decision] beta caveat (") ||
		!strings.HasPrefix(section[1], "- [decision] alpha decision (") {
		t.Fatalf("section: %q", section)
	}
	if strings.Contains(slottedText, "zeta note") || strings.Contains(slottedText, "alpha thoughts") {
		t.Fatalf("unrelated or title-only notes in the slots: %s", slottedText)
	}
	var newest int
	for _, line := range strings.Split(strings.SplitN(slottedText, "newest first", 2)[1], "\n") {
		if strings.HasPrefix(line, "- [") {
			newest++
		}
	}
	if newest >= strings.Count(plainText, "\n- [") {
		t.Fatal("the slots take room from the newest-first list")
	}
	// The CLI computes the changed files itself.
	if p.invoke(p.a, "", true, "recall")["text"] != slottedText {
		t.Fatal("the CLI's recall differs")
	}
	// Clean branch, no Git, or a directory outside Git: no changes, so no slots.
	p.commitMain(p.b, map[string]string{"x.txt": "x\n"})
	if len(a.changedFiles(p.repository(p.b, false))) != 0 || len(a.changedFiles(nil)) != 0 {
		t.Fatal("changes on a clean branch")
	}
	os.Mkdir(filepath.Join(p.base, "plain"), 0o755)
	if len(a.changedFiles(&Repo{Worktree: filepath.Join(p.base, "plain")})) != 0 {
		t.Fatal("changes outside Git")
	}
	zero := time.Duration(0)
	a.seams.relevanceTimeout = &zero
	if len(a.changedFiles(repo)) != 0 {
		t.Fatal("past its deadline: nothing, not an error")
	}
}

// test_relevance_scores_topics_and_cited_paths
func TestRelevanceScoresTopicsAndCitedPaths(t *testing.T) {
	changes := newChanges([]string{"herdr/lib/herdr_backend_lane/api.py", "docs/pi-engram-memory.md", "README.md"})
	for _, test := range []struct {
		got, want int
		label     string
	}{
		{changes.topicScore("herdr/lane-api"), 3, "top-level herdr 1, the words lane, api 1 each"},
		{changes.topicScore("herdr_backend_lane/api"), 4, "a deeper directory and a stem: 2 each"},
		{changes.topicScore("pi/openrouter"), 0, "no changed path under pi/"},
		{changes.topicScore("tools/package-manager"), 0, "unrelated"},
		{changes.citedScore("see `herdr/lib/herdr_backend_lane/api.py:42`"), 4, "a changed path"},
		{changes.citedScore("in herdr/lib/ there"), 3, "a changed directory"},
		{changes.citedScore("absolute /herdr/lib/herdr_backend_lane/api.py, ~/x/api.py, https://h/herdr/lib/x"), 0, "not relative"},
		{changes.titleScore("Lane API seam for herdr"), 3, "lane, api, herdr"},
	} {
		if test.got != test.want {
			t.Errorf("%s: %d, want %d", test.label, test.got, test.want)
		}
	}
	if got := fmt.Sprint(citedPaths("./rel/y.sh, ../up/x.py and pkg/old/ or pkg/old.py.")); got != "[{rel/y.sh false} {pkg/old true} {pkg/old.py false}]" {
		t.Errorf("cited paths: %s", got)
	}
	if newChanges(nil).any() {
		t.Error("no paths is no changes")
	}
}
