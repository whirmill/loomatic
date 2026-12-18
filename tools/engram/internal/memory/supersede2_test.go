package memory

// tools/engram/tests/test_engram_supersede.py, part 2: SaveSupersedeTests' refusals and partial failures, and
// SaveSupersedeSyncTests (a supersede across machines).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var zeros = strings.Repeat("0", 64)

// test_refuse_stale_wrong_unknown_and_soft_deleted_refs_atomically
func TestRefuseStaleWrongUnknownAndSoftDeletedRefsAtomically(t *testing.T) {
	s := newSup(t)
	s.save("Note one v1", "a/one", "one v1", supOptions{})
	s.save("Note two", "a/two", "two body", supOptions{})
	s.save("Soft deleted note", "a/soft", "soft body", supOptions{})
	v1, r2, soft := s.readTopic("a/one", "project"), s.readTopic("a/two", "project"), s.readTopic("a/soft", "project")
	s.save("Note one v2", "a/one", "one v2", supOptions{replace: one(v1, "ref"), hashes: one(v1, "hash")})
	v2 := s.readTopic("a/one", "project")
	sqlExec(t, s.database("project"), "UPDATE observations SET deleted_at = '2026-01-01 00:00:00' WHERE topic_key = 'a/soft'")
	s.save("Personal seed", "prefs/seed", "personal seed", supOptions{scope: "personal", kind: "preference"})
	seed := s.readTopic("prefs/seed", "personal")
	ref := func(note m) string { return note["ref"].(string) }
	hash := func(note m) string { return note["hash"].(string) }
	before := s.state("")
	for _, test := range []struct {
		label, scope string
		refs, hashes []string
	}{
		{"wrong hash", "project", []string{ref(r2)}, []string{zeros}},
		{"stale pre-replacement ref", "project", []string{ref(v1)}, []string{hash(v1)}},
		{"current ref with old hash", "project", []string{ref(v2)}, []string{hash(v1)}},
		{"unknown ref", "project", []string{"project:999"}, []string{zeros}},
		{"soft-deleted ref", "project", []string{ref(soft)}, []string{hash(soft)}},
		{"valid first pair + bad second hash", "project", []string{ref(r2), ref(v2)}, []string{hash(r2), zeros}},
		{"valid first pair + unknown second ref", "project", []string{ref(r2), "project:999"}, []string{hash(r2), zeros}},
		{"cross-scope valid project + bad personal hash", "personal", []string{ref(r2), ref(seed)}, []string{hash(r2), zeros}},
		{"cross-scope valid personal + bad project hash", "personal", []string{ref(seed), ref(r2)}, []string{hash(seed), zeros}},
		{"cross-scope valid project + unknown personal", "personal", []string{ref(r2), "personal:999"}, []string{hash(r2), zeros}},
	} {
		s.save("Atomic failure", "a/never-created", "must not persist", supOptions{scope: test.scope, supersede: test.refs,
			supersHashes: test.hashes, fails: true})
		if s.state("") != before {
			t.Fatalf("%s: changed", test.label)
		}
	}
}

// test_refuse_malformed_refs
func TestRefuseMalformedRefs(t *testing.T) {
	s := newSup(t)
	s.save("Seed note", "a/seed", "seed body", supOptions{})
	before := s.state("")
	for _, ref := range []string{"invalid", "project:0", "project:-1", "other:1", "../personal:1", "project:abc", ""} {
		s.save("Bad ref save", "a/new", "body", supOptions{supersede: []string{ref}, supersHashes: []string{zeros}, fails: true})
		if s.state("") != before {
			t.Fatalf("%q: changed", ref)
		}
	}
}

// test_refuse_same_topic_and_replace_ref_overlap
func TestRefuseSameTopicAndReplaceRefOverlap(t *testing.T) {
	s := newSup(t)
	s.save("Target topic", "a/target", "target body", supOptions{})
	s.save("Other topic", "a/other", "other body", supOptions{})
	s.save("Personal target", "prefs/target", "personal body", supOptions{scope: "personal", kind: "preference"})
	target, other, personal := s.readTopic("a/target", "project"), s.readTopic("a/other", "project"), s.readTopic("prefs/target", "personal")
	before := s.state("")
	for _, o := range []supOptions{
		{supersede: one(target, "ref"), supersHashes: one(target, "hash")},
		{replace: one(target, "ref"), hashes: one(target, "hash"), supersede: one(target, "ref"), supersHashes: one(target, "hash")},
		{replace: one(target, "ref"), hashes: one(target, "hash"), supersede: []string{other["ref"].(string), target["ref"].(string)},
			supersHashes: []string{other["hash"].(string), target["hash"].(string)}},
	} {
		o.fails = true
		s.save("Target topic", "a/target", "updated", o)
		if s.state("") != before {
			t.Fatalf("%+v: changed", o)
		}
	}
	s.save("Personal target", "prefs/target", "updated personal", supOptions{scope: "personal", kind: "preference",
		supersede: one(personal, "ref"), supersHashes: one(personal, "hash"), fails: true})
	if s.state("") != before {
		t.Fatal("personal: changed")
	}
}

// test_refuse_checkpoint_ref
func TestRefuseCheckpointRef(t *testing.T) {
	s := newSup(t)
	if cp := s.invoke(s.repo, "## Goal\nPreserve checkpoint.\n", true, "checkpoint"); cp["topic"] != "sessions/main" {
		t.Fatal(cp)
	}
	checkpoint := s.readTopic("sessions/main", "project")
	before := s.state("")
	s.save("Try supersede checkpoint", "a/new", "body", supOptions{supersede: one(checkpoint, "ref"),
		supersHashes: one(checkpoint, "hash"), fails: true})
	s.save("Try personal supersede checkpoint", "prefs/new", "body", supOptions{scope: "personal",
		supersede: one(checkpoint, "ref"), supersHashes: one(checkpoint, "hash"), fails: true})
	if s.state("") != before || s.invoke(s.repo, "", true, "read", checkpoint["ref"].(string))["hash"] != checkpoint["hash"] {
		t.Fatal("changed")
	}
}

// test_refuse_missing_confirm_secret_invalid_input_bad_replace_and_disabled_repo
func TestRefuseMissingConfirmSecretInvalidInputBadReplaceAndDisabledRepo(t *testing.T) {
	s := newSup(t)
	s.save("Keep note", "a/keep", "keep body", supOptions{})
	s.save("Old note", "a/old", "old body", supOptions{kind: "discovery"})
	keep, old := s.readTopic("a/keep", "project"), s.readTopic("a/old", "project")
	absorb := supOptions{supersede: one(old, "ref"), supersHashes: one(old, "hash"), fails: true}
	before := s.state("")
	check := func(label string) {
		t.Helper()
		if s.state("") != before {
			t.Fatalf("%s: changed", label)
		}
	}
	noConfirm := absorb
	noConfirm.noConfirm = true
	s.save("No confirm", "a/new", "body", noConfirm)
	check("no confirm")
	secret := "token=synthetic-secret-value"
	if refused := s.save("Secret note", "a/new", secret, absorb); strings.Contains(refused["error"].(string), secret) {
		t.Fatal("the secret was echoed")
	}
	check("secret")
	for _, topic := range []string{"Bad/Topic", "sessions/manual"} {
		s.save("Bad topic", topic, "body", absorb)
		check(topic)
	}
	badHash := absorb
	badHash.replace, badHash.hashes = one(keep, "ref"), []string{zeros}
	s.save("Keep note", "a/keep", "body", badHash)
	check("bad replace hash")
	typed := absorb
	typed.replace, typed.hashes, typed.kind = one(keep, "ref"), one(keep, "hash"), "pattern"
	s.save("Keep note", "a/keep", "body", typed)
	check("type mismatch")
	s.invoke(s.repo, "", true, "disable", "--confirm")
	s.save("Disabled project", "a/new", "body", absorb)
	personal := absorb
	personal.scope = "personal"
	s.save("Disabled personal", "prefs/new", "body", personal)
	check("disabled")
}

// test_cross_repository_isolation
func TestCrossRepositoryIsolation(t *testing.T) {
	s := newSup(t)
	s.save("Repo A secret", "a/only", "repo a body", supOptions{})
	note := s.readTopic("a/only", "project")
	beforeA, beforeB := s.state(s.repo), s.state(s.other)
	s.save("Repo B attempt", "b/new", "body", supOptions{cwd: s.other, supersede: one(note, "ref"), supersHashes: one(note, "hash"), fails: true})
	s.save("Personal from B", "prefs/from-b", "body", supOptions{scope: "personal", cwd: s.other, supersede: one(note, "ref"),
		supersHashes: one(note, "hash"), fails: true})
	if s.state(s.repo) != beforeA || s.state(s.other) != beforeB {
		t.Fatal("changed")
	}
}

// test_partial_delete_failure_preserves_new_note_and_names_refs
func TestPartialDeleteFailurePreservesNewNoteAndNamesRefs(t *testing.T) {
	s := newSup(t)
	s.save("Old project note", "a/old", "old body", supOptions{})
	old := s.readTopic("a/old", "project")
	marker := filepath.Join(filepath.Dir(s.database("project")), "fail-delete")
	write(t, marker, "")
	refused := s.save("New project note", "a/new", "new preserved body", supOptions{supersede: one(old, "ref"),
		supersHashes: one(old, "hash"), fails: true})
	os.Remove(marker)
	fresh := s.readTopic("a/new", "project")
	if !strings.Contains(fresh["observation"].(m)["content"].(string), "new preserved body") ||
		s.invoke(s.repo, "", true, "read", old["ref"].(string))["hash"] != old["hash"] ||
		!contains(refused["error"].(string), fresh["ref"].(string), old["ref"].(string)) {
		t.Fatalf("same scope: %v", refused)
	}
	write(t, marker, "")
	refused = s.save("New personal note", "prefs/new", "personal preserved body", supOptions{scope: "personal",
		supersede: one(old, "ref"), supersHashes: one(old, "hash"), fails: true})
	os.Remove(marker)
	personal := s.readTopic("prefs/new", "personal")
	if !strings.Contains(personal["observation"].(m)["content"].(string), "personal preserved body") ||
		s.invoke(s.repo, "", true, "read", old["ref"].(string))["hash"] != old["hash"] ||
		!contains(refused["error"].(string), personal["ref"].(string), old["ref"].(string)) {
		t.Fatalf("cross scope: %v", refused)
	}
}

// test_supersede_propagates_new_note_and_tombstone_across_machines
func TestSupersedePropagatesNewNoteAndTombstoneAcrossMachines(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.cli("mac", true, "old synced body", "save", "--title", "Old decision", "--topic", "a/old", "--evidence", "test",
		"--type", "decision", "--confirm")
	s.ok("mac", "sync")
	s.ok("linux", "sync")
	if !strings.Contains(s.ok("linux", "read", "--topic", "a/old")["observation"].(m)["content"].(string), "old synced body") {
		t.Fatal("linux lacks the old note")
	}
	old := s.ok("mac", "read", "--topic", "a/old")
	saved := s.cli("mac", true, "new synced body", "save", "--title", "New decision", "--topic", "b/new", "--evidence", "test",
		"--type", "decision", "--supersede-ref", old["ref"].(string), "--supersede-hash", old["hash"].(string), "--confirm")
	if str2(saved["superseded"]) != `["`+old["ref"].(string)+`"]` {
		t.Fatalf("saved: %v", saved)
	}
	s.ok("mac", "sync")
	s.ok("linux", "sync")
	if !strings.Contains(s.ok("linux", "read", "--topic", "b/new")["observation"].(m)["content"].(string), "new synced body") {
		t.Fatal("linux lacks the new note")
	}
	s.cli("linux", false, "", "read", "--topic", "a/old")
}

// test_project_to_personal_promotion_propagates_across_machines
func TestProjectToPersonalPromotionPropagatesAcrossMachines(t *testing.T) {
	s := newSyncKit(t)
	both(s)
	s.cli("mac", true, "project rule body", "save", "--title", "Project rule", "--topic", "proj/rule", "--evidence", "test",
		"--type", "pattern", "--confirm")
	s.ok("mac", "sync")
	s.ok("linux", "sync")
	if !strings.Contains(s.ok("linux", "read", "--topic", "proj/rule")["observation"].(m)["content"].(string), "project rule body") {
		t.Fatal("linux lacks the project note")
	}
	old := s.ok("mac", "read", "--topic", "proj/rule")
	promoted := s.cli("mac", true, "promoted personal body", "save", "--scope", "personal", "--title", "Personal rule",
		"--topic", "prefs/rule", "--evidence", "test", "--type", "preference", "--supersede-ref", old["ref"].(string),
		"--supersede-hash", old["hash"].(string), "--confirm")
	if str2(promoted["superseded"]) != `["`+old["ref"].(string)+`"]` {
		t.Fatalf("promoted: %v", promoted)
	}
	s.ok("mac", "sync")
	s.ok("linux", "sync")
	if !strings.Contains(s.ok("linux", "read", "--topic", "prefs/rule", "--scope", "personal")["observation"].(m)["content"].(string), "promoted personal body") {
		t.Fatal("linux lacks the personal note")
	}
	s.cli("linux", false, "", "read", "--topic", "proj/rule", "--scope", "project")
}
