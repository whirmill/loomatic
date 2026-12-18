package memory

// tools/engram/tests/test_engram_supersede.py (SaveSupersedeTests), part 1: --supersede-ref absorbs other notes.

import (
	"fmt"
	"strings"
	"testing"
)

type sup struct {
	*box
}

func newSup(t *testing.T) *sup {
	b := newBox(t)
	b.invoke(b.other, "", true, "enable", "--confirm")
	return &sup{b}
}

type supOptions struct {
	scope, kind, cwd        string
	noConfirm, fails        bool
	replace, hashes         []string
	supersede, supersHashes []string
}

// save is the suite's save: JSON from the stream, a failure's error a non-empty string.
func (s *sup) save(title, topic, text string, o supOptions) m {
	s.t.Helper()
	args := []string{"save", "--title", title, "--topic", topic, "--evidence", "Synthetic test case", "--type",
		or(o.kind, "decision"), "--scope", or(o.scope, "project")}
	if !o.noConfirm {
		args = append(args, "--confirm")
	}
	for _, pair := range []struct {
		flag   string
		values []string
	}{{"--replace-ref", o.replace}, {"--if-hash", o.hashes}, {"--supersede-ref", o.supersede}, {"--supersede-hash", o.supersHashes}} {
		for _, value := range pair.values {
			args = append(args, pair.flag, value)
		}
	}
	value := s.invoke(or(o.cwd, s.repo), text, !o.fails, args...)
	if o.fails && strings.TrimSpace(str2(value["error"])) == "" {
		s.t.Fatalf("%q: %v", args, value)
	}
	return value
}

func (s *sup) readTopic(topic, scope string) m {
	s.t.Helper()
	return s.invoke(s.repo, "", true, "read", "--topic", topic, "--scope", scope)
}

// snapshot is a store's rows, or "<none>" without a database.
func (s *sup) snapshot(scope, cwd string) string {
	s.t.Helper()
	database := strings.TrimSuffix(storeInfo(s.root, s.repository(cwd, false), scope, false).Dir, "/") + "/data/engram.db"
	if !exists(database) {
		return "<none>"
	}
	return fmt.Sprint(sqlRows(s.t, database, "SELECT id, project, scope, type, title, content, topic_key, revision_count, "+
		"updated_at, deleted_at FROM observations ORDER BY id"))
}

func (s *sup) state(cwd string) string {
	return s.snapshot("project", or(cwd, s.repo)) + "\n" + s.snapshot("personal", or(cwd, s.repo))
}

func (s *sup) superseded(result m, expected ...string) {
	s.t.Helper()
	list, ok := result["superseded"].([]any)
	if !ok || len(list) != len(expected) {
		s.t.Fatalf("superseded: %v", result)
	}
	var got []string
	for _, ref := range list {
		got = append(got, ref.(string))
	}
	if set(got...) != set(expected...) {
		s.t.Fatalf("superseded %v, want %v", got, expected)
	}
}

func (s *sup) hardDeleted(ref, topic, cwd string) {
	s.t.Helper()
	scope, id, _ := strings.Cut(ref, ":")
	cwd = or(cwd, s.repo)
	s.invoke(cwd, "", false, "read", ref)
	if topic != "" {
		s.invoke(cwd, "", false, "read", "--topic", topic, "--scope", scope)
	}
	database := storeInfo(s.root, s.repository(cwd, false), scope, false).Dir + "/data/engram.db"
	for _, row := range sqlRows(s.t, database, "SELECT id FROM observations") {
		if fmt.Sprint(row[0]) == id {
			s.t.Fatalf("%s is still a row", ref)
		}
	}
}

func relatedRefs(result m) string {
	var out []string
	for _, item := range result["related"].([]any) {
		out = append(out, item.(m)["ref"].(string))
	}
	return "," + strings.Join(out, ",") + ","
}

func one(note m, key string) []string { return []string{note[key].(string)} }

// test_cross_topic_supersede_on_new_topic_type_freedom_and_related_exclusion
func TestCrossTopicSupersedeOnNewTopicTypeFreedomAndRelatedExclusion(t *testing.T) {
	s := newSup(t)
	s.save("Shell prompt layout", "zsh/old", "old prompt body", supOptions{kind: "discovery"})
	sibling := s.save("Shell alias rules", "zsh/sibling", "sibling body", supOptions{})
	old := s.readTopic("zsh/old", "project")
	saved := s.save("Shell prompt layout", "zsh/new", "new consolidated prompt body", supOptions{supersede: one(old, "ref"),
		supersHashes: one(old, "hash")})
	if saved["scope"] != "project" || !strings.HasPrefix(saved["ref"].(string), "project:") || saved["ref"] == old["ref"] {
		t.Fatalf("saved: %v", saved)
	}
	s.superseded(saved, old["ref"].(string))
	byRef := s.invoke(s.repo, "", true, "read", saved["ref"].(string))["observation"].(m)
	if byRef["topic_key"] != "zsh/new" || byRef["type"] != "decision" || byRef["title"] != "Shell prompt layout" ||
		!strings.Contains(byRef["content"].(string), "new consolidated prompt body") || s.readTopic("zsh/new", "project")["ref"] != saved["ref"] {
		t.Fatalf("read: %v", byRef)
	}
	s.hardDeleted(old["ref"].(string), "zsh/old", "")
	if related := relatedRefs(saved); strings.Contains(related, ","+old["ref"].(string)+",") || !strings.Contains(related, ","+sibling["ref"].(string)+",") {
		t.Fatalf("related: %s", related)
	}
}

// test_multiple_supersede_pairs_into_new_topic
func TestMultipleSupersedePairsIntoNewTopic(t *testing.T) {
	s := newSup(t)
	s.save("Old config", "area/old-one", "body one", supOptions{kind: "config"})
	s.save("Old pattern", "other/old-two", "body two", supOptions{kind: "pattern"})
	r1, r2 := s.readTopic("area/old-one", "project"), s.readTopic("other/old-two", "project")
	saved := s.save("Unified architecture", "arch/unified", "combined body", supOptions{supersede: []string{r1["ref"].(string), r2["ref"].(string)},
		supersHashes: []string{r1["hash"].(string), r2["hash"].(string)}})
	s.superseded(saved, r1["ref"].(string), r2["ref"].(string))
	if fresh := s.readTopic("arch/unified", "project"); fresh["ref"] != saved["ref"] || !strings.Contains(fresh["observation"].(m)["content"].(string), "combined body") {
		t.Fatalf("fresh: %v", fresh)
	}
	s.hardDeleted(r1["ref"].(string), "area/old-one", "")
	s.hardDeleted(r2["ref"].(string), "other/old-two", "")
}

// test_merge_combines_replace_ref_and_multiple_supersede_refs
func TestMergeCombinesReplaceRefAndMultipleSupersedeRefs(t *testing.T) {
	s := newSup(t)
	s.save("Core orchestration", "orch/keep", "initial core body", supOptions{})
	s.save("Orchestration amendment", "orch/part1", "part one body", supOptions{kind: "discovery"})
	s.save("Routing addendum", "routing/part2", "part two body", supOptions{kind: "pattern"})
	sibling := s.save("Orchestration timeout", "orch/sibling", "untouched sibling", supOptions{})
	keep, p1, p2 := s.readTopic("orch/keep", "project"), s.readTopic("orch/part1", "project"), s.readTopic("routing/part2", "project")
	merged := s.save("Core orchestration", "orch/keep", "merged body covering keep + part1 + part2", supOptions{
		replace: one(keep, "ref"), hashes: one(keep, "hash"), supersede: []string{p1["ref"].(string), p2["ref"].(string)},
		supersHashes: []string{p1["hash"].(string), p2["hash"].(string)}})
	if merged["ref"] == keep["ref"] || str2(merged["replaced"]) != `["`+keep["ref"].(string)+`"]` {
		t.Fatalf("merged: %v", merged)
	}
	s.superseded(merged, p1["ref"].(string), p2["ref"].(string))
	if current := s.readTopic("orch/keep", "project"); current["ref"] != merged["ref"] ||
		!strings.Contains(current["observation"].(m)["content"].(string), "merged body covering keep + part1 + part2") {
		t.Fatalf("current: %v", current)
	}
	s.hardDeleted(keep["ref"].(string), "", "")
	s.hardDeleted(p1["ref"].(string), "orch/part1", "")
	s.hardDeleted(p2["ref"].(string), "routing/part2", "")
	related := relatedRefs(merged)
	for _, gone := range []m{keep, p1, p2, merged} {
		if strings.Contains(related, ","+gone["ref"].(string)+",") {
			t.Fatalf("related %s holds %v", related, gone["ref"])
		}
	}
	if !strings.Contains(related, ","+sibling["ref"].(string)+",") {
		t.Fatalf("related %s", related)
	}
}

// test_cross_scope_project_to_personal_promotion_and_merge
func TestCrossScopeProjectToPersonalPromotionAndMerge(t *testing.T) {
	s := newSup(t)
	s.save("General coding habit", "proj/habit", "project-scoped habit", supOptions{kind: "pattern"})
	project := s.readTopic("proj/habit", "project")
	promoted := s.save("General coding habit", "prefs/habit", "curated personal habit", supOptions{scope: "personal",
		kind: "preference", supersede: one(project, "ref"), supersHashes: one(project, "hash")})
	if promoted["scope"] != "personal" || !strings.HasPrefix(promoted["ref"].(string), "personal:") {
		t.Fatalf("promoted: %v", promoted)
	}
	s.superseded(promoted, project["ref"].(string))
	personal := s.readTopic("prefs/habit", "personal")
	content := personal["observation"].(m)["content"].(string)
	if personal["ref"] != promoted["ref"] || !strings.Contains(content, "curated personal habit") ||
		strings.Contains(content, "Repository:") || strings.Contains(content, "Branch:") {
		t.Fatalf("personal: %v", personal)
	}
	s.hardDeleted(project["ref"].(string), "proj/habit", "")
	s.save("Use uv for Python", "tools/uv", "project uv note", supOptions{kind: "config"})
	projectUV := s.readTopic("tools/uv", "project")
	sameTopic := s.save("Use uv for Python", "tools/uv", "personal uv note", supOptions{scope: "personal", kind: "preference",
		supersede: one(projectUV, "ref"), supersHashes: one(projectUV, "hash")})
	s.superseded(sameTopic, projectUV["ref"].(string))
	if s.readTopic("tools/uv", "personal")["ref"] != sameTopic["ref"] {
		t.Fatal("same topic")
	}
	s.hardDeleted(projectUV["ref"].(string), "tools/uv", "")
	s.save("Extra personal habit", "prefs/extra", "extra personal", supOptions{scope: "personal", kind: "preference"})
	s.save("Extra project habit", "proj/extra", "extra project", supOptions{kind: "discovery"})
	keep, extra, extraProject := s.readTopic("prefs/habit", "personal"), s.readTopic("prefs/extra", "personal"), s.readTopic("proj/extra", "project")
	merged := s.save("General coding habit", "prefs/habit", "all habits merged", supOptions{scope: "personal", kind: "preference",
		replace: one(keep, "ref"), hashes: one(keep, "hash"), supersede: []string{extra["ref"].(string), extraProject["ref"].(string)},
		supersHashes: []string{extra["hash"].(string), extraProject["hash"].(string)}})
	if str2(merged["replaced"]) != `["`+keep["ref"].(string)+`"]` {
		t.Fatalf("merged: %v", merged)
	}
	s.superseded(merged, extra["ref"].(string), extraProject["ref"].(string))
	s.hardDeleted(keep["ref"].(string), "", "")
	s.hardDeleted(extra["ref"].(string), "prefs/extra", "")
	s.hardDeleted(extraProject["ref"].(string), "proj/extra", "")
	if related := relatedRefs(merged); strings.Contains(related, ","+extra["ref"].(string)+",") || strings.Contains(related, ","+keep["ref"].(string)+",") {
		t.Fatalf("related: %s", related)
	}
}

// test_refuse_personal_ref_from_project_save
func TestRefusePersonalRefFromProjectSave(t *testing.T) {
	s := newSup(t)
	s.save("Global preference", "prefs/global", "applies to every repo", supOptions{scope: "personal", kind: "preference"})
	s.save("Existing project note", "proj/keep", "project note", supOptions{})
	personal := s.readTopic("prefs/global", "personal")
	before := s.state("")
	s.save("Narrowed note", "proj/narrow", "trying to absorb personal into project", supOptions{supersede: one(personal, "ref"),
		supersHashes: one(personal, "hash"), fails: true})
	if s.state("") != before || s.invoke(s.repo, "", true, "read", personal["ref"].(string))["hash"] != personal["hash"] {
		t.Fatal("changed")
	}
	s.invoke(s.repo, "", false, "read", "--topic", "proj/narrow")
}

// test_refuse_mismatched_pairs_wrong_order_and_duplicate_refs
func TestRefuseMismatchedPairsWrongOrderAndDuplicateRefs(t *testing.T) {
	s := newSup(t)
	s.save("First note", "a/one", "body one", supOptions{})
	s.save("Second note", "a/two", "body two", supOptions{})
	r1, r2 := s.readTopic("a/one", "project"), s.readTopic("a/two", "project")
	ref1, ref2, hash1, hash2 := r1["ref"].(string), r2["ref"].(string), r1["hash"].(string), r2["hash"].(string)
	before := s.state("")
	for _, test := range []struct {
		label        string
		refs, hashes []string
	}{
		{"missing hash", []string{ref1}, nil},
		{"orphan hash", nil, []string{hash1}},
		{"fewer hashes than refs", []string{ref1, ref2}, []string{hash1}},
		{"more hashes than refs", []string{ref1}, []string{hash1, hash2}},
		{"swapped hash order", []string{ref1, ref2}, []string{hash2, hash1}},
		{"duplicate ref", []string{ref1, ref1}, []string{hash1, hash1}},
	} {
		s.save("Should fail", "a/new", "body", supOptions{supersede: test.refs, supersHashes: test.hashes, fails: true})
		if s.state("") != before {
			t.Fatalf("%s: changed", test.label)
		}
	}
}
