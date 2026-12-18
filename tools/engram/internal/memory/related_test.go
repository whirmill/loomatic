package memory

// tools/engram/tests/test_engram_related.py: a save's `related` notes and its hint, black box over the fixture core.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// rel is one expected related note.
func rel(note m, topic, title string) m { return m{"ref": note["ref"], "topic": topic, "title": title} }

var relatedWord = regexp.MustCompile(`(?i)\brelated\b`)

func (b *box) assertRelated(result m, expected ...m) {
	b.t.Helper()
	related, ok := result["related"].([]any)
	if !ok || len(related) > 5 {
		b.t.Fatalf("related: %v", result)
	}
	for _, item := range related {
		if keys := item.(m); len(keys) != 3 || keys["ref"] == nil || keys["topic"] == nil || keys["title"] == nil {
			b.t.Fatalf("item: %v", item)
		}
	}
	if expected == nil {
		expected = []m{}
	}
	got, _ := json.Marshal(related)
	want, _ := json.Marshal(expected)
	if string(got) != string(want) {
		b.t.Fatalf("related:\n%s\nwant\n%s", got, want)
	}
	hint, has := result["hint"].(string)
	if len(expected) > 0 && (!has || !strings.Contains(hint, "--replace-ref") || !relatedWord.MatchString(hint)) {
		b.t.Fatalf("hint: %v", result)
	}
	if _, present := result["hint"]; len(expected) == 0 && present {
		b.t.Fatalf("a hint without related notes: %v", result)
	}
}

func (b *box) assertReadable(result m, topic, title, body, scope string) {
	b.t.Helper()
	ref, _ := result["ref"].(string)
	if !strings.HasPrefix(ref, scope+":") {
		b.t.Fatalf("ref %v", result["ref"])
	}
	byRef := b.invoke(b.repo, "", true, "read", ref)
	observation := byRef["observation"].(m)
	if byRef["ref"] != ref || observation["topic_key"] != topic || observation["title"] != title ||
		!strings.Contains(observation["content"].(string), body) {
		b.t.Fatalf("read: %v", byRef)
	}
	if b.invoke(b.repo, "", true, "read", "--topic", topic, "--scope", scope)["ref"] != ref {
		b.t.Fatal("by topic")
	}
}

// rs is the related suite's save: the text as given (an empty one too), JSON from the stream.
func (b *box) rs(title, topic, text string, options saveOptions) m {
	b.t.Helper()
	args := []string{"save", "--title", title, "--topic", topic, "--evidence", "Synthetic test case", "--type",
		or(options.kind, "decision"), "--scope", or(options.scope, "project")}
	if !options.noConfirm {
		args = append(args, "--confirm")
	}
	for _, ref := range options.replace {
		args = append(args, "--replace-ref", ref)
	}
	for _, hash := range options.hashes {
		args = append(args, "--if-hash", hash)
	}
	return b.invoke(b.repo, text, !options.fails, args...)
}

// test_empty_store_returns_empty_related_and_no_hint
func TestEmptyStoreReturnsEmptyRelatedAndNoHint(t *testing.T) {
	b := newBox(t)
	project := b.rs("Initial project note", "zsh/init", "project body", saveOptions{})
	b.assertRelated(project)
	b.assertReadable(project, "zsh/init", "Initial project note", "project body", "project")
	personal := b.rs("Initial personal note", "prefs/init", "personal body", saveOptions{scope: "personal"})
	b.assertRelated(personal)
	b.assertReadable(personal, "prefs/init", "Initial personal note", "personal body", "personal")
}

// test_same_area_matches_first_segment_and_slashless_topics
func TestSameAreaMatchesFirstSegmentAndSlashlessTopics(t *testing.T) {
	b := newBox(t)
	first := b.rs("Prompt layout", "zsh/a", "body a", saveOptions{})
	b.assertRelated(first)
	b.assertReadable(first, "zsh/a", "Prompt layout", "body a", "project")
	other := b.rs("Branch naming", "git/x", "body git", saveOptions{})
	b.assertRelated(other)
	second := b.rs("Alias cleanup", "zsh/b", "body b", saveOptions{kind: "discovery"})
	b.assertRelated(second, rel(first, "zsh/a", "Prompt layout"))
	b.assertReadable(second, "zsh/b", "Alias cleanup", "body b", "project")
	prefix := b.rs("Prefix mismatch", "zsh-extra/a", "body extra", saveOptions{})
	b.assertRelated(prefix) // a similar prefix is another area
	slashless := b.rs("Keybinding overview", "zsh", "body root", saveOptions{})
	b.assertRelated(slashless, rel(second, "zsh/b", "Alias cleanup"), rel(first, "zsh/a", "Prompt layout"))
	b.assertReadable(slashless, "zsh", "Keybinding overview", "body root", "project")
	nested := b.rs("Completion cache", "zsh/sub/deep", "body nested", saveOptions{})
	b.assertRelated(nested, rel(slashless, "zsh", "Keybinding overview"), rel(second, "zsh/b", "Alias cleanup"),
		rel(first, "zsh/a", "Prompt layout"))
	b.assertReadable(nested, "zsh/sub/deep", "Completion cache", "body nested", "project")
}

// test_near_duplicate_title_across_areas_and_dissimilar_excluded
func TestNearDuplicateTitleAcrossAreasAndDissimilarExcluded(t *testing.T) {
	b := newBox(t)
	release := b.rs("Release checklist for toolkit", "release/one", "release body", saveOptions{})
	b.assertRelated(release)
	uv := b.rs("Use uv for Python tooling", "tools/uv", "uv body", saveOptions{})
	b.assertRelated(uv)
	b.assertRelated(b.rs("Database migration rollback strategy", "docs/unrelated", "unrelated body", saveOptions{}))
	b.assertRelated(b.rs("Release process overview", "workflow/partial-word", "partial body", saveOptions{})) // ratio ~0.42
	near := b.rs("Release checklist for the toolkit", "deploy/checklist", "deploy body", saveOptions{})       // ~0.935
	b.assertRelated(near, rel(release, "release/one", "Release checklist for toolkit"))
	b.assertReadable(near, "deploy/checklist", "Release checklist for the toolkit", "deploy body", "project")
	exact := b.rs("Use UV for python tooling!", "python/uv-rule", "python uv body", saveOptions{})
	b.assertRelated(exact, rel(uv, "tools/uv", "Use uv for Python tooling"))
	b.assertReadable(exact, "python/uv-rule", "Use UV for python tooling!", "python uv body", "project")
}

// test_more_than_five_candidates_capped_at_five_in_spec_order
func TestMoreThanFiveCandidatesCappedAtFiveInSpecOrder(t *testing.T) {
	b := newBox(t)
	b.rs("Unrelated topic one", "ops/zero-shared", "body 1", saveOptions{})
	b.rs("Alpha config", "ops/one-old", "body 2", saveOptions{})
	c3 := b.rs("Deploy alpha beta gammas to db", "other/near-dup", "body 3", saveOptions{})
	c4 := b.rs("Alpha beta setup", "ops/two-old", "body 4", saveOptions{})
	c5 := b.rs("Gamma to db", "ops/one-new-short", "body 5", saveOptions{})
	c6 := b.rs("Beta gamma notes", "ops/two-new", "body 6", saveOptions{})
	c7 := b.rs("Deploy alpha beta gamma with extra unrelated rollout checklist notes", "ops/four-shared", "body 7", saveOptions{})
	b.rs("Completely orthogonal subject", "misc/unrelated", "body 8", saveOptions{})
	target := b.rs("Deploy alpha beta gamma to db", "ops/target", "target body", saveOptions{})
	b.assertRelated(target, rel(c3, "other/near-dup", "Deploy alpha beta gammas to db"),
		rel(c7, "ops/four-shared", "Deploy alpha beta gamma with extra unrelated rollout checklist notes"),
		rel(c6, "ops/two-new", "Beta gamma notes"), rel(c4, "ops/two-old", "Alpha beta setup"),
		rel(c5, "ops/one-new-short", "Gamma to db"))
	b.assertReadable(target, "ops/target", "Deploy alpha beta gamma to db", "target body", "project")
}

// test_replacement_excludes_replaced_notes_and_lists_sibling
func TestReplacementExcludesReplacedNotesAndListsSibling(t *testing.T) {
	b := newBox(t)
	first := b.rs("Shell prompt layout", "zsh/a", "version one", saveOptions{})
	b.assertRelated(first)
	sibling := b.rs("Shell alias cleanup", "zsh/b", "sibling body", saveOptions{})
	b.assertRelated(sibling, rel(first, "zsh/a", "Shell prompt layout"))
	current := b.ok("read", "--topic", "zsh/a")
	replaced := b.rs("Shell prompt layout", "zsh/a", "version two", saveOptions{replace: []string{current["ref"].(string)},
		hashes: []string{current["hash"].(string)}})
	if str2(replaced["replaced"]) != `["`+first["ref"].(string)+`"]` {
		t.Fatalf("replaced: %v", replaced)
	}
	b.assertRelated(replaced, rel(sibling, "zsh/b", "Shell alias cleanup"))
	b.assertReadable(replaced, "zsh/a", "Shell prompt layout", "version two", "project")
	solo := b.rs("Solo branch policy", "git/solo", "solo v1", saveOptions{})
	b.assertRelated(solo)
	soloRead := b.ok("read", "--topic", "git/solo")
	soloReplaced := b.rs("Solo branch policy", "git/solo", "solo v2", saveOptions{replace: []string{soloRead["ref"].(string)},
		hashes: []string{soloRead["hash"].(string)}})
	b.assertRelated(soloReplaced)
	b.assertReadable(soloReplaced, "git/solo", "Solo branch policy", "solo v2", "project")
	currentA := b.ok("read", "--topic", "zsh/a")
	marker := filepath.Join(filepath.Dir(b.database("project")), "fail-delete")
	write(t, marker, "")
	b.rs("Shell prompt layout", "zsh/a", "version three partial", saveOptions{replace: []string{currentA["ref"].(string)},
		hashes: []string{currentA["hash"].(string)}, fails: true})
	os.Remove(marker)
	var refsList, hashes []string
	for _, note := range b.ok("read", "--topic", "zsh/a")["notes"].([]any) {
		refsList = append(refsList, note.(m)["ref"].(string))
		hashes = append(hashes, note.(m)["hash"].(string))
	}
	if len(refsList) != 2 {
		t.Fatal(refsList)
	}
	merged := b.rs("Shell prompt layout", "zsh/a", "version three clean", saveOptions{replace: refsList, hashes: hashes})
	if want, _ := json.Marshal(refsList); str2(merged["replaced"]) != string(want) {
		t.Fatalf("merged: %v", merged)
	}
	b.assertRelated(merged, rel(sibling, "zsh/b", "Shell alias cleanup"))
	b.assertReadable(merged, "zsh/a", "Shell prompt layout", "version three clean", "project")
}

// test_scope_isolation_between_project_and_personal
func TestScopeIsolationBetweenProjectAndPersonal(t *testing.T) {
	b := newBox(t)
	projectOne := b.rs("Configure shell prompt", "zsh/proj-one", "project body 1", saveOptions{})
	b.assertRelated(projectOne)
	personalOne := b.rs("Configure shell prompt", "zsh/pers-one", "personal body 1", saveOptions{scope: "personal"})
	b.assertRelated(personalOne)
	b.assertReadable(personalOne, "zsh/pers-one", "Configure shell prompt", "personal body 1", "personal")
	personalTwo := b.rs("Personal alias list", "zsh/pers-two", "personal body 2", saveOptions{scope: "personal"})
	b.assertRelated(personalTwo, rel(personalOne, "zsh/pers-one", "Configure shell prompt"))
	projectTwo := b.rs("Project alias list", "zsh/proj-two", "project body 2", saveOptions{})
	b.assertRelated(projectTwo, rel(projectOne, "zsh/proj-one", "Configure shell prompt"))
	duplicate := b.rs("Configure shell prompt!", "editor/prompt", "personal dup body", saveOptions{scope: "personal"})
	b.assertRelated(duplicate, rel(personalOne, "zsh/pers-one", "Configure shell prompt"))
	b.assertReadable(duplicate, "editor/prompt", "Configure shell prompt!", "personal dup body", "personal")
}

// test_checkpoints_are_excluded_even_on_near_duplicate_title
func TestCheckpointsAreExcludedEvenOnNearDuplicateTitle(t *testing.T) {
	b := newBox(t)
	if cp := b.invoke(b.repo, "## Goal\nFinish issue 69.\n", true, "checkpoint"); cp["topic"] != "sessions/main" {
		t.Fatal(cp)
	}
	first := b.rs("Session checkpoint main", "ops/checkpoint-twin", "durable note 1", saveOptions{})
	b.assertRelated(first)
	b.git(b.repo, "checkout", "-q", "-b", "feat/check")
	if cp := b.invoke(b.repo, "## Goal\nBranch checkpoint.\n", true, "checkpoint"); cp["topic"] != "sessions/feat/check" {
		t.Fatal(cp)
	}
	second := b.rs("Session checkpoint feat check", "other/checkpoint-twin", "durable note 2", saveOptions{})
	b.assertRelated(second)
	sibling := b.rs("Ops sibling note", "ops/sibling", "durable note 3", saveOptions{})
	b.assertRelated(sibling, rel(first, "ops/checkpoint-twin", "Session checkpoint main"))
	b.assertReadable(sibling, "ops/sibling", "Ops sibling note", "durable note 3", "project")
}

// test_soft_deleted_notes_are_excluded
func TestSoftDeletedNotesAreExcluded(t *testing.T) {
	b := newBox(t)
	active := b.rs("Shell prompt active", "zsh/active", "active body", saveOptions{})
	b.assertRelated(active)
	b.rs("Shell prompt deleted", "zsh/deleted", "deleted body", saveOptions{})
	sqlExec(t, b.database("project"), "UPDATE observations SET deleted_at = '2026-01-01 00:00:00' WHERE topic_key = 'zsh/deleted'")
	fresh := b.rs("Shell prompt deleted", "zsh/fresh", "fresh body", saveOptions{})
	b.assertRelated(fresh, rel(active, "zsh/active", "Shell prompt active"))
	b.assertReadable(fresh, "zsh/fresh", "Shell prompt deleted", "fresh body", "project")
}

// test_failed_saves_have_no_related_or_hint
func TestFailedSavesHaveNoRelatedOrHint(t *testing.T) {
	b := newBox(t)
	seed := b.rs("Shell prompt setup", "zsh/seed", "seed body", saveOptions{})
	b.assertReadable(seed, "zsh/seed", "Shell prompt setup", "seed body", "project")
	for _, failure := range []m{
		b.rs("Shell prompt setup", "zsh/secret", "token=synthetic-secret-value", saveOptions{fails: true}),
		b.rs("Shell prompt setup", "Bad/Topic", "bad topic body", saveOptions{fails: true}),
		b.rs("Shell prompt setup", "sessions/manual", "reserved namespace body", saveOptions{fails: true}),
		b.rs("Shell prompt setup", "zsh/seed", "duplicate topic without replace", saveOptions{fails: true}),
		b.rs("Shell prompt setup", "zsh/no-confirm", "missing confirm", saveOptions{noConfirm: true, fails: true}),
		b.rs("Shell prompt setup", "zsh/empty-body", "", saveOptions{fails: true}),
	} {
		_, related := failure["related"]
		_, hint := failure["hint"]
		if _, ok := failure["error"]; !ok || related || hint {
			t.Fatalf("failure: %v", failure)
		}
	}
	b.assertRelated(seed)
}
