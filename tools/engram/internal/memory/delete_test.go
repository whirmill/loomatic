package memory

// tools/engram/tests/test_engram_delete.py: `agent-memory delete`, black box over the fixture core.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func newDeleteBox(t *testing.T) *box {
	b := newBox(t)
	b.env = b.with("HOME=" + filepath.Join(b.base, "home"))
	os.Mkdir(filepath.Join(b.base, "home"), 0o755)
	return b
}

// d is the delete suite's invoke: JSON on the stream, a failure's error a non-empty string.
func (b *box) d(success bool, args ...string) m {
	b.t.Helper()
	value := b.invoke(b.repo, "", success, args...)
	if !success && strings.TrimSpace(str2(value["error"])) == "" {
		b.t.Fatalf("%q: %v", args, value)
	}
	return value
}

func (b *box) read(ref string) m {
	b.t.Helper()
	return b.d(true, "read", ref)
}

func (b *box) saved(title, topic, text, scope string) m {
	b.t.Helper()
	return b.read(b.save(title, topic, text, saveOptions{scope: scope})["ref"].(string))
}

func (b *box) searchHas(query, needle, scope string) bool {
	b.t.Helper()
	for _, source := range b.d(true, "search", query, "--scope", scope)["sources"].([]any) {
		if strings.Contains(str2(source.(m)["preview"]), needle) {
			return true
		}
	}
	return false
}

func (b *box) sameHash(note m) {
	b.t.Helper()
	if got := b.read(note["ref"].(string))["hash"]; got != note["hash"] {
		b.t.Fatalf("%v changed", note["ref"])
	}
}

func (b *box) deleted(note m, topic, title string) {
	b.t.Helper()
	result := b.d(true, "delete", note["ref"].(string), "--if-hash", note["hash"].(string), "--confirm")
	if result["deleted"] != note["ref"] || result["topic"] != topic || result["title"] != title {
		b.t.Fatalf("delete: %v", result)
	}
}

// test_help_lists_delete_command
func TestHelpListsDeleteCommand(t *testing.T) {
	b := newDeleteBox(t)
	top := b.run(b.repo, "", "--help")
	match := regexp.MustCompile(`\{([^}]+)\}`).FindStringSubmatch(top.stdout)
	if top.code != 0 || match == nil || !strings.Contains(","+match[1]+",", ",delete,") {
		t.Fatalf("help: %s", top.stdout)
	}
	if sub := b.run(b.repo, "", "delete", "--help"); sub.code != 0 || !contains(sub.stdout, "--if-hash", "--confirm") {
		t.Fatalf("delete help: %s", sub.stdout)
	}
}

// test_delete_project_note_removes_note_and_preserves_sibling
func TestDeleteProjectNoteRemovesNoteAndPreservesSibling(t *testing.T) {
	b := newDeleteBox(t)
	target := b.saved("Temporary build rule", "tools/ephemeral", "Distinctive xylophone-project-token body", "project")
	sibling := b.saved("Permanent build rule", "tools/keeper", "Distinctive sibling-project-token body", "project")
	if !b.searchHas("xylophone-project-token", "xylophone-project-token", "project") {
		t.Fatal("not found before")
	}
	b.deleted(target, "tools/ephemeral", "Temporary build rule")
	b.d(false, "read", target["ref"].(string))
	b.d(false, "read", "--topic", "tools/ephemeral")
	if b.searchHas("xylophone-project-token", "xylophone-project-token", "project") ||
		b.searchHas("xylophone-project-token", "Temporary build rule", "both") {
		t.Fatal("found after")
	}
	b.sameHash(sibling)
	if b.d(true, "read", "--topic", "tools/keeper")["hash"] != sibling["hash"] {
		t.Fatal("sibling by topic")
	}
	b.d(false, "delete", target["ref"].(string), "--if-hash", target["hash"].(string), "--confirm")
	b.sameHash(sibling)
}

// test_delete_personal_note_removes_note_and_preserves_sibling
func TestDeletePersonalNoteRemovesNoteAndPreservesSibling(t *testing.T) {
	b := newDeleteBox(t)
	target := b.saved("Temporary editor preference", "prefs/ephemeral", "Distinctive marimba-personal-token body", "personal")
	sibling := b.saved("Permanent editor preference", "prefs/keeper", "Distinctive keeper-personal-token body", "personal")
	if !b.searchHas("marimba-personal-token", "marimba-personal-token", "personal") {
		t.Fatal("not found before")
	}
	b.deleted(target, "prefs/ephemeral", "Temporary editor preference")
	b.d(false, "read", target["ref"].(string))
	b.d(false, "read", "--topic", "prefs/ephemeral", "--scope", "personal")
	if b.searchHas("marimba-personal-token", "marimba-personal-token", "personal") ||
		b.searchHas("marimba-personal-token", "Temporary editor preference", "both") {
		t.Fatal("found after")
	}
	b.sameHash(sibling)
	if b.d(true, "read", "--topic", "prefs/keeper", "--scope", "personal")["hash"] != sibling["hash"] {
		t.Fatal("sibling by topic")
	}
}

func idOf(note m) string { return strings.SplitN(note["ref"].(string), ":", 2)[1] }

// test_cross_scope_isolation
func TestCrossScopeIsolation(t *testing.T) {
	b := newDeleteBox(t)
	one := b.saved("Project note one", "scope/proj-1", "proj body 1", "project")
	b.d(false, "delete", "personal:"+idOf(one), "--if-hash", one["hash"].(string), "--confirm")
	b.sameHash(one)
	personal := b.saved("Personal note one", "scope/pers-1", "pers body 1", "personal")
	two := b.saved("Project note two", "scope/proj-2", "proj body 2", "project")
	b.d(false, "delete", "personal:"+idOf(one), "--if-hash", one["hash"].(string), "--confirm")
	b.d(false, "delete", "project:"+idOf(personal), "--if-hash", personal["hash"].(string), "--confirm")
	b.d(false, "delete", "personal:"+idOf(two), "--if-hash", two["hash"].(string), "--confirm")
	b.sameHash(one)
	b.sameHash(personal)
	b.sameHash(two)
	if b.d(true, "delete", one["ref"].(string), "--if-hash", one["hash"].(string), "--confirm")["deleted"] != one["ref"] {
		t.Fatal("delete project:1")
	}
	b.d(false, "read", one["ref"].(string))
	b.sameHash(personal)
	b.d(false, "delete", "project:"+idOf(personal), "--if-hash", personal["hash"].(string), "--confirm")
	b.sameHash(personal)
	if b.d(true, "delete", personal["ref"].(string), "--if-hash", personal["hash"].(string), "--confirm")["deleted"] != personal["ref"] {
		t.Fatal("delete personal:1")
	}
	b.d(false, "read", personal["ref"].(string))
	b.sameHash(two)
}

// test_refusals_missing_flags_and_wrong_hash
func TestRefusalsMissingFlagsAndWrongHash(t *testing.T) {
	b := newDeleteBox(t)
	project := b.saved("Guarded project note", "guard/proj", "guarded project body", "project")
	personal := b.saved("Guarded personal note", "guard/pers", "guarded personal body", "personal")
	for _, note := range []m{project, personal} {
		b.d(false, "delete", note["ref"].(string), "--if-hash", note["hash"].(string)) // without --confirm
		b.d(false, "delete", note["ref"].(string), "--confirm")                        // without --if-hash
	}
	b.d(false, "delete", project["ref"].(string), "--if-hash", strings.Repeat("0", 64), "--confirm")
	b.d(false, "delete", project["ref"].(string), "--if-hash", "", "--confirm")
	b.d(false, "delete", personal["ref"].(string), "--if-hash", "wrong-hash", "--confirm")
	b.sameHash(project)
	b.sameHash(personal)
}

// test_refusals_stale_hash_and_replaced_ref
func TestRefusalsStaleHashAndReplacedRef(t *testing.T) {
	b := newDeleteBox(t)
	old := b.saved("Replaceable note", "ops/replaceable", "version one body", "project")
	replaced := b.save("Replaceable note", "ops/replaceable", "version two body", saveOptions{
		replace: []string{old["ref"].(string)}, hashes: []string{old["hash"].(string)}})
	current := b.read(replaced["ref"].(string))
	if old["ref"] == current["ref"] || old["hash"] == current["hash"] {
		t.Fatal("not replaced")
	}
	b.d(false, "delete", current["ref"].(string), "--if-hash", old["hash"].(string), "--confirm")
	b.d(false, "delete", old["ref"].(string), "--if-hash", old["hash"].(string), "--confirm")
	b.d(false, "delete", old["ref"].(string), "--if-hash", current["hash"].(string), "--confirm")
	b.sameHash(current)
	if b.d(true, "read", "--topic", "ops/replaceable")["hash"] != current["hash"] {
		t.Fatal("by topic")
	}
}

// test_refusals_unknown_and_malformed_refs
func TestRefusalsUnknownAndMalformedRefs(t *testing.T) {
	b := newDeleteBox(t)
	project := b.saved("Existing project note", "valid/proj", "project intact body", "project")
	personal := b.saved("Existing personal note", "valid/pers", "personal intact body", "personal")
	b.d(false, "delete", "project:999", "--if-hash", project["hash"].(string), "--confirm")
	b.d(false, "delete", "personal:999", "--if-hash", personal["hash"].(string), "--confirm")
	for _, ref := range []string{"project:abc", "foo:1", "project:0", "../personal:1", "1"} {
		b.d(false, "delete", ref, "--if-hash", project["hash"].(string), "--confirm")
	}
	b.sameHash(project)
	b.sameHash(personal)
}

// test_delete_one_note_from_multi_note_topic
func TestDeleteOneNoteFromMultiNoteTopic(t *testing.T) {
	b := newDeleteBox(t)
	first := b.saved("Multi note v1", "ops/multi", "Distinctive multi-alpha-token body", "project")
	marker := filepath.Join(filepath.Dir(b.database("project")), "fail-delete")
	write(t, marker, "")
	b.save("Multi note v2", "ops/multi", "Distinctive multi-beta-token body", saveOptions{replace: []string{first["ref"].(string)},
		hashes: []string{first["hash"].(string)}, fails: true})
	os.Remove(marker)
	notes := b.d(true, "read", "--topic", "ops/multi")["notes"].([]any)
	if len(notes) != 2 {
		t.Fatalf("notes: %v", notes)
	}
	one, two := notes[0].(m), notes[1].(m)
	b.deleted(one, "ops/multi", "Multi note v1")
	b.d(false, "read", one["ref"].(string))
	b.sameHash(two)
	remaining := b.d(true, "read", "--topic", "ops/multi")
	if _, several := remaining["notes"]; several || remaining["ref"] != two["ref"] || remaining["hash"] != two["hash"] {
		t.Fatalf("remaining: %v", remaining)
	}
	if b.searchHas("multi-alpha-token", "multi-alpha-token", "project") || !b.searchHas("multi-beta-token", "multi-beta-token", "project") {
		t.Fatal("search")
	}
}

// test_delete_checkpoint
func TestDeleteCheckpoint(t *testing.T) {
	b := newDeleteBox(t)
	sibling := b.saved("Durable sibling", "ops/durable", "durable-sibling-token", "project")
	if cp := b.invoke(b.repo, "## Goal\nFinish checkpoint-delete-token work.\n", true, "checkpoint"); cp["topic"] != "sessions/main" {
		t.Fatal(cp)
	}
	checkpoint := b.d(true, "read", "--topic", "sessions/main")
	if b.d(true, "recall")["checkpoint"] != true || !b.searchHas("checkpoint-delete-token", "checkpoint-delete-token", "project") {
		t.Fatal("before")
	}
	b.d(false, "delete", checkpoint["ref"].(string), "--if-hash", checkpoint["hash"].(string))
	b.d(false, "delete", checkpoint["ref"].(string), "--if-hash", "wrong-hash", "--confirm")
	b.sameHash(checkpoint)
	b.deleted(checkpoint, "sessions/main", checkpoint["observation"].(m)["title"].(string))
	b.d(false, "read", checkpoint["ref"].(string))
	b.d(false, "read", "--topic", "sessions/main")
	if b.searchHas("checkpoint-delete-token", "checkpoint-delete-token", "project") || b.d(true, "recall")["checkpoint"] != false {
		t.Fatal("after")
	}
	b.sameHash(sibling)
}
