package memory

// tools/engram/tests/test_pi_engram_memory.py (MemoryPackageTests), part 2: recall, replacement, backups.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (p *pkg) storeDir(cwd, scope string) string {
	return storeInfo(p.root, p.repository(cwd, false), scope, false).Dir
}

// test_recall_is_bounded_and_prefers_branch_checkpoint
func TestRecallIsBoundedAndPrefersBranchCheckpoint(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	for index := range 60 {
		p.save(p.a, fmt.Sprintf("decision %d", index), fmt.Sprintf("durable marker %d\nsecond line", index), "project", true,
			"topic", fmt.Sprintf("area/topic-%d", index))
	}
	p.save(p.a, "personal pref", "personal marker", "personal", true, "topic", "prefs/one")
	p.invoke(p.a, "<analysis>\n## Goal\nbranch goal marker\n## Progress\nexcerpt marker", true, "checkpoint")
	result := p.invoke(p.a, "", true, "recall")
	text := result["text"].(string)
	if result["enabled"] != true || result["checkpoint"] != true || len(text) > RecallBudget+8 {
		t.Fatalf("recall: %v", result)
	}
	// A fresh start gets the checkpoint by reference: its first line and the read command, no body.
	if !strings.HasPrefix(text, "Last checkpoint for this branch (project:") ||
		!strings.Contains(text, "): branch goal marker\nFull text: `agent-memory read project:") || strings.Contains(text, "excerpt marker") {
		t.Fatalf("pointer: %q", text)
	}
	resumed := p.invoke(p.a, "", true, "recall", "--source", "resume")["text"].(string)
	if !contains(resumed, "branch goal marker", "\nexcerpt marker\n") || strings.Contains(resumed, "Session checkpoint. Repository") {
		t.Fatalf("resumed: %q", resumed)
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var ages []string
	for _, stamp := range []string{"2026-12-01 11:15:00", "2026-11-30 09:00:00", "2026-11-20 12:00:00", "fixture-001"} {
		ages = append(ages, age(stamp, now))
	}
	if strings.Join(ages, "|") != "45m ago|27h ago|11d ago|" {
		t.Fatalf("ages: %q", ages)
	}
	compacted := p.invoke(p.a, "", true, "recall", "--source", "compact")["text"].(string)
	if strings.Contains(compacted, "branch goal marker") || !strings.Contains(compacted, "Full text: `agent-memory read project:") {
		t.Fatalf("compacted: %q", compacted)
	}
	if !strings.Contains(text, "decision 59 (project:") || strings.Contains(text, "second line") {
		t.Fatalf("notes: %q", text)
	}
	notes := strings.Split(strings.SplitN(text, "newest first", 2)[1], "\n")[1:]
	for _, line := range notes {
		if !strings.HasPrefix(line, "- [") {
			t.Fatalf("note line %q", line)
		}
	}
	if len(notes) == 0 || result["notes"] != 61.0 {
		t.Fatalf("notes %d, count %v", len(notes), result["notes"])
	}
	other := p.invoke(p.b, "", true, "recall")
	if other["notes"] != 1.0 || strings.Contains(other["text"].(string), "decision 59") || !strings.Contains(other["text"].(string), "personal pref") {
		t.Fatalf("other: %v", other) // only the shared personal note
	}
}

// test_full_read_and_stale_topic_replacement
func TestFullReadAndStaleTopicReplacement(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	if first := p.save(p.a, "project fact", "Long marker "+strings.Repeat("x", 1000), "project", true); first["ref"] != "project:1" {
		t.Fatalf("first: %v", first)
	}
	row := p.invoke(p.a, "", true, "read", "project:1")
	if !strings.Contains(row["observation"].(m)["content"].(string), strings.Repeat("x", 1000)) {
		t.Fatal("full read")
	}
	if str2(p.invoke(p.a, "", true, "read", "--topic", "fixture/topic")) != str2(row) {
		t.Fatal("read by topic differs")
	}
	existing := errorOf(p.invoke(p.a, "new", false, "save", "--title", "new", "--topic", "fixture/topic", "--evidence",
		"fixture", "--type", "decision", "--confirm"))
	if !strings.Contains(existing, "Topic fixture/topic exists (project:1)") {
		t.Fatalf("existing: %q", existing)
	}
	// A replacement is a new observation (it reaches other machines): a new ref.
	ref, hash := row["ref"].(string), row["hash"].(string)
	updated := p.save(p.a, "project fact", "Updated marker", "project", true, "replace_ref", ref, "if_hash", hash)
	if updated["ref"] != "project:2" || str2(updated["replaced"]) != `["project:1"]` {
		t.Fatalf("replacement: %v", updated)
	}
	if !strings.Contains(errorOf(p.invoke(p.a, "", false, "read", "project:1")), "refs change when a note is replaced") {
		t.Fatal("old ref")
	}
	current := p.invoke(p.a, "", true, "read", "--topic", "fixture/topic")
	if current["ref"] != "project:2" || !strings.Contains(current["observation"].(m)["content"].(string), "Updated marker") {
		t.Fatalf("current: %v", current)
	}
	if !strings.Contains(str2(p.invoke(p.a, "", true, "search", "fixture/topic", "--scope", "project")), "#2") {
		t.Fatal("search")
	}
	// The old ref and hash are stale: refused, named, never matched by topic alone.
	stale := errorOf(p.save(p.a, "project fact", "stale", "project", false, "replace_ref", ref, "if_hash", hash))
	if !strings.Contains(stale, "--replace-ref project:1 is not a current note of topic fixture/topic (now project:2)") {
		t.Fatalf("stale: %q", stale)
	}
	changed := errorOf(p.save(p.a, "project fact", "stale", "project", false, "replace_ref", current["ref"].(string), "if_hash", hash))
	if !strings.Contains(changed, "--if-hash does not match project:2") {
		t.Fatalf("changed: %q", changed)
	}
	typed := errorOf(p.invoke(p.a, "typed", false, "save", "--title", "t", "--topic", "fixture/topic", "--evidence", "fixture",
		"--type", "pattern", "--replace-ref", current["ref"].(string), "--if-hash", current["hash"].(string), "--confirm"))
	if !strings.Contains(typed, "a replacement keeps the type") {
		t.Fatalf("typed: %q", typed)
	}
	gone := errorOf(p.save(p.a, "project fact", "x", "project", false, "topic", "fixture/gone", "replace_ref", "project:9", "if_hash", "0"))
	if !strings.Contains(gone, "holds no note any more") {
		t.Fatalf("gone: %q", gone)
	}
	p.invoke(p.a, "", false, "read", "../personal:1")
	if !strings.Contains(errorOf(p.invoke(p.a, "", false, "read", "--topic", "fixture/none")), "No project note has topic") {
		t.Fatal("missing topic")
	}
}

// test_an_interrupted_replacement_keeps_both_versions_and_the_next_one_replaces_them
func TestAnInterruptedReplacementKeepsBothVersionsAndTheNextOneReplacesThem(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "project fact", "version one", "project", true)
	row := p.invoke(p.a, "", true, "read", "--topic", "fixture/topic")
	// The new version is saved first, then the old one deleted: a run killed in between loses nothing.
	directory := p.storeDir(p.a, "project")
	if err := os.MkdirAll(filepath.Join(directory, "work/replace-killed/store"), 0o700); err != nil { // a kill's scratch store
		t.Fatal(err)
	}
	write(t, filepath.Join(directory, "data/fail-delete"), "")
	message := errorOf(p.save(p.a, "project fact", "version two", "project", false, "replace_ref", row["ref"].(string),
		"if_hash", row["hash"].(string)))
	if !strings.Contains(message, "The new version is saved as project:2, but removing project:1 failed") {
		t.Fatalf("killed: %q", message)
	}
	os.Remove(filepath.Join(directory, "data/fail-delete"))
	if entries, _ := os.ReadDir(filepath.Join(directory, "work")); len(entries) != 0 {
		t.Fatalf("work not cleared: %v", entries) // removed, and this run's own too
	}
	both := p.invoke(p.a, "", true, "read", "--topic", "fixture/topic")["notes"].([]any)
	var refs, firsts []string
	for _, item := range both {
		refs = append(refs, item.(m)["ref"].(string))
		firsts = append(firsts, strings.Split(item.(m)["observation"].(m)["content"].(string), "\n")[0])
	}
	if strings.Join(refs, ",") != "project:1,project:2" || strings.Join(firsts, ",") != "version one,version two" {
		t.Fatalf("both: %v %v", refs, firsts)
	}
	several := errorOf(p.save(p.a, "project fact", "three", "project", false, "replace_ref", "project:2",
		"if_hash", both[1].(m)["hash"].(string)))
	if !strings.Contains(several, "holds 2 notes (project:1, project:2)") {
		t.Fatalf("several: %q", several)
	}
	args := []string{"save", "--title", "t", "--topic", "fixture/topic", "--evidence", "fixture", "--type", "decision"}
	for _, item := range both {
		args = append(args, "--replace-ref", item.(m)["ref"].(string), "--if-hash", item.(m)["hash"].(string))
	}
	done := p.invoke(p.a, "version three", true, append(args, "--confirm")...)
	if str2(done["replaced"]) != `["project:1","project:2"]` {
		t.Fatalf("done: %v", done)
	}
	last := p.invoke(p.a, "", true, "read", "--topic", "fixture/topic")
	if last["ref"] != done["ref"] || !strings.HasPrefix(last["observation"].(m)["content"].(string), "version three") {
		t.Fatalf("last: %v", last)
	}
}

// Not a ported Python test (PR #317 review, finding 2): the never-deleting-notes guard's second half. A core that
// reports a successful import but wrote nothing must leave the old version in place: the replacement is refused
// before any delete.
func TestAReplacementThatDidNotImportDeletesNothing(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "project fact", "version one", "project", true)
	row := p.invoke(p.a, "", true, "read", "--topic", "fixture/topic")
	marker := filepath.Join(p.storeDir(p.a, "project"), "data/skip-import")
	write(t, marker, "")
	message := errorOf(p.save(p.a, "project fact", "version two", "project", false, "replace_ref", row["ref"].(string),
		"if_hash", row["hash"].(string)))
	if !strings.Contains(message, "The replacement did not import; nothing replaced") {
		t.Fatalf("not imported: %q", message)
	}
	os.Remove(marker)
	kept := p.invoke(p.a, "", true, "read", "--topic", "fixture/topic")
	if kept["ref"] != row["ref"] || kept["hash"] != row["hash"] ||
		!strings.HasPrefix(kept["observation"].(m)["content"].(string), "version one") {
		t.Fatalf("the old version was not kept: %v", kept)
	}
}

// test_backup_restore_is_consistent_scoped_and_non_overwriting
func TestBackupRestoreIsConsistentScopedAndNonOverwriting(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "project fact", "project-only marker", "project", true)
	saved := p.invoke(p.a, "", true, "backup")
	if info, err := os.Stat(saved["path"].(string)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup file: %v %v", info, err)
	}
	id := saved["backup_id"].(string)
	p.invoke(p.a, "", false, "restore", id, "--confirm")
	p.invoke(p.b, "", true, "enable", "--confirm")
	p.invoke(p.b, "", false, "restore", id, "--confirm")
	p.invoke(p.a, "", false, "restore", id, "--scope", "personal", "--confirm")
	os.Remove(filepath.Join(p.storeDir(p.a, "project"), "data/engram.db")) // disposable fixture only
	p.invoke(p.a, "", false, "restore", id)
	p.invoke(p.a, "", true, "restore", id, "--confirm")
	if p.invoke(p.a, "", true, "read", "project:1")["observation"].(m)["title"] != "project fact" {
		t.Fatal("restored read")
	}
}

// test_portable_copy_and_no_credentials_forwarded: the CLI forwards no foreign Engram endpoint or credential to the
// core (the fixture core asserts it). The installed binary's own layout: cmd/agent-memory's test.
func TestPortableCopyAndNoCredentialsForwarded(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	env := p.with("ENGRAM_URL=https://foreign.invalid", "OPENAI_API_KEY=never-forward-987", "ENGRAM_CLOUD_AUTOSYNC=1") // gitleaks:allow (synthetic test value)
	p.invokeEnv(env, p.a, "project-only marker", true, "save", "--title", "project fact", "--topic", "fixture/topic",
		"--evidence", "Explicit synthetic user request", "--type", "decision", "--confirm")
	p.invokeEnv(env, p.a, "", true, "context")
	if exists(filepath.Join(p.root, "personal")) {
		t.Fatal("the personal store was created")
	}
}
