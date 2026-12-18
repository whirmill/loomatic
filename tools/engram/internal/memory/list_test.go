package memory

// tools/engram/tests/test_engram_list.py: `agent-memory list`, black box over the fixture core.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// box is the black-box suites' world (list, delete, related, supersede): repositories a and b on main, the fixture
// core installed, memory enabled; success has an empty stderr and failure an empty stdout.
type box struct {
	*kit
	repo, other string
}

func newBox(t *testing.T) *box {
	t.Helper()
	k := newKit(t)
	b := &box{kit: k, repo: filepath.Join(k.base, "repo-a"), other: filepath.Join(k.base, "repo-b")}
	for _, repo := range []string{b.repo, b.other} {
		os.Mkdir(repo, 0o755)
		k.git(repo, "init", "-q")
		k.git(repo, "symbolic-ref", "HEAD", "refs/heads/main")
	}
	k.fakeInstall(k.root, "fixture")
	b.call(b.repo, "", true, "enable", "--confirm")
	return b
}

// call runs the CLI in cwd: its JSON object, the other stream empty.
func (b *box) call(cwd, stdin string, success bool, args ...string) m {
	b.t.Helper()
	done := b.run(cwd, stdin, args...)
	if (done.code == 0) != success {
		b.t.Fatalf("%q: exit %d\nstdout %s\nstderr %s", args, done.code, done.stdout, done.stderr)
	}
	if success && done.stderr != "" || !success && done.stdout != "" {
		b.t.Fatalf("%q: the other stream is not empty: %q %q", args, done.stdout, done.stderr)
	}
	stream := done.stdout
	if !success {
		stream = done.stderr
	}
	var value m
	if err := json.Unmarshal([]byte(stream), &value); err != nil {
		b.t.Fatalf("%q: no JSON object: %q", args, stream)
	}
	return value
}

func (b *box) ok(args ...string) m {
	b.t.Helper()
	return b.call(b.repo, "", true, args...)
}

type saveOptions struct {
	scope, kind, cwd string
	noConfirm, fails bool
	replace, hashes  []string
	extra            []string
}

func (b *box) save(title, topic, text string, options saveOptions) m {
	b.t.Helper()
	scope, kind, cwd := or(options.scope, "project"), or(options.kind, "decision"), or(options.cwd, b.repo)
	if text == "" {
		text = "synthetic durable note"
	}
	args := []string{"save", "--title", title, "--topic", topic, "--evidence", "Synthetic test case", "--type", kind, "--scope", scope}
	if !options.noConfirm {
		args = append(args, "--confirm")
	}
	for _, ref := range options.replace {
		args = append(args, "--replace-ref", ref)
	}
	for _, hash := range options.hashes {
		args = append(args, "--if-hash", hash)
	}
	return b.call(cwd, text, !options.fails, append(args, options.extra...)...)
}

func (b *box) database(scope string) string {
	return filepath.Join(storeInfo(b.root, b.repository(b.repo, false), scope, false).Dir, "data/engram.db")
}

func or(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// listed checks a list payload's shape and returns its notes.
func listed(t *testing.T, payload m, scope string) []m {
	t.Helper()
	notes, ok := payload["notes"].([]any)
	if payload["scope"] != scope || !ok || payload["count"] != float64(len(notes)) {
		t.Fatalf("shape: %v", payload)
	}
	var out []m
	for _, item := range notes {
		note := item.(m)
		for _, key := range []string{"ref", "topic", "type", "title", "updated_at", "hash"} {
			if _, ok := note[key].(string); !ok {
				t.Fatalf("%s: %v", key, note)
			}
		}
		for _, key := range []string{"content", "body", "observation"} {
			if _, ok := note[key]; ok {
				t.Fatalf("%s listed: %v", key, note)
			}
		}
		if !strings.HasPrefix(note["ref"].(string), scope+":") || note["updated_at"] == "" || note["hash"] == "" {
			t.Fatalf("note: %v", note)
		}
		out = append(out, note)
	}
	return out
}

func refs(notes []m) string {
	var out []string
	for _, note := range notes {
		out = append(out, note["ref"].(string))
	}
	return strings.Join(out, ",")
}

func refsOf(saved ...m) string {
	var out []string
	for _, note := range saved {
		out = append(out, note["ref"].(string))
	}
	return strings.Join(out, ",")
}

// test_empty_stores_return_empty_list_and_create_no_store_dirs
func TestEmptyStoresReturnEmptyListAndCreateNoStoreDirs(t *testing.T) {
	b := newBox(t)
	repo := b.repository(b.repo, false)
	project, personal := storeInfo(b.root, repo, "project", false), storeInfo(b.root, repo, "personal", false)
	for _, args := range [][]string{{"list"}, {"list", "--scope", "project"}} {
		if notes := listed(t, b.ok(args...), "project"); len(notes) != 0 {
			t.Fatal(notes)
		}
	}
	if notes := listed(t, b.ok("list", "--scope", "personal"), "personal"); len(notes) != 0 {
		t.Fatal(notes)
	}
	if exists(project.Dir) || exists(personal.Dir) {
		t.Fatal("a store was created")
	}
}

// test_list_schema_values_round_trip_hash_and_no_bodies
func TestListSchemaValuesRoundTripHashAndNoBodies(t *testing.T) {
	b := newBox(t)
	sentinels := map[string]string{"mux/a": "UNIQUE_BODY_SENTINEL_MUX_ALPHA", "git/b": "UNIQUE_BODY_SENTINEL_GIT_BETA",
		"zsh/c": "UNIQUE_BODY_SENTINEL_ZSH_GAMMA"}
	s1 := b.save("Mux lane policy", "mux/a", sentinels["mux/a"], saveOptions{})
	s2 := b.save("Git hook discovery", "git/b", sentinels["git/b"], saveOptions{kind: "discovery"})
	s3 := b.save("Zsh prompt bugfix", "zsh/c", sentinels["zsh/c"], saveOptions{kind: "bugfix"})
	raw := b.run(b.repo, "", "list")
	for _, sentinel := range sentinels {
		if strings.Contains(raw.stdout, sentinel) {
			t.Fatal("a body was listed")
		}
	}
	payload := b.ok("list")
	notes := listed(t, payload, "project")
	if payload["count"] != 3.0 || refs(notes) != refsOf(s3, s2, s1) {
		t.Fatalf("list: %v", payload)
	}
	byTopic := map[string]m{}
	for _, note := range notes {
		byTopic[note["topic"].(string)] = note
		full := b.ok("read", note["ref"].(string))
		observation := full["observation"].(m)
		if note["ref"] != full["ref"] || note["topic"] != observation["topic_key"] || note["type"] != observation["type"] ||
			note["title"] != observation["title"] || note["updated_at"] != observation["updated_at"] || note["hash"] != full["hash"] {
			t.Fatalf("%v != %v", note, full)
		}
	}
	old := byTopic["mux/a"]
	replaced := b.save("Mux lane policy v2", "mux/a", "UNIQUE_BODY_SENTINEL_MUX_V2", saveOptions{
		replace: []string{old["ref"].(string)}, hashes: []string{old["hash"].(string)}})
	after := b.ok("list")
	afterNotes := listed(t, after, "project")
	if after["count"] != 3.0 || strings.Contains(","+refs(afterNotes)+",", ","+old["ref"].(string)+",") ||
		!strings.Contains(refs(afterNotes), replaced["ref"].(string)) {
		t.Fatalf("after: %v", after)
	}
	for _, note := range afterNotes {
		if note["topic"] == "mux/a" && (note["title"] != "Mux lane policy v2" || note["hash"] == old["hash"]) {
			t.Fatalf("new mux: %v", note)
		}
	}
}

// test_newest_first_ordering_and_stable_ties
func TestNewestFirstOrderingAndStableTies(t *testing.T) {
	b := newBox(t)
	n1 := b.save("First saved but newest", "ord/one", "body 1", saveOptions{})
	n2 := b.save("Second saved and oldest", "ord/two", "body 2", saveOptions{})
	n3 := b.save("Third saved tied middle", "ord/three", "body 3", saveOptions{})
	n4 := b.save("Fourth saved tied middle", "ord/four", "body 4", saveOptions{})
	sqlExec(t, b.database("project"),
		"UPDATE observations SET updated_at = '2026-12-12 10:00:00' WHERE topic_key = 'ord/one'",
		"UPDATE observations SET updated_at = '2026-12-10 10:00:00' WHERE topic_key = 'ord/two'",
		"UPDATE observations SET updated_at = '2026-12-11 10:00:00' WHERE topic_key = 'ord/three'",
		"UPDATE observations SET updated_at = '2026-12-11 10:00:00' WHERE topic_key = 'ord/four'")
	first := listed(t, b.ok("list"), "project")
	order := strings.Split(refs(first), ",")
	middle := set(order[1], order[2])
	if len(order) != 4 || order[0] != n1["ref"] || middle != set(n3["ref"].(string), n4["ref"].(string)) || order[3] != n2["ref"] {
		t.Fatalf("order: %v", order)
	}
	if refs(listed(t, b.ok("list"), "project")) != refs(first) {
		t.Fatal("unstable")
	}
}

// test_scope_and_repository_isolation
func TestScopeAndRepositoryIsolation(t *testing.T) {
	b := newBox(t)
	a1 := b.save("Repo A note", "repo/a-one", "body a", saveOptions{})
	b1 := b.save("Repo B note", "repo/b-one", "body b", saveOptions{cwd: b.other})
	p1 := b.save("Personal pref", "prefs/editor", "body p", saveOptions{scope: "personal", kind: "preference"})
	if refs(listed(t, b.ok("list"), "project")) != a1["ref"] || refs(listed(t, b.ok("list", "--scope", "project"), "project")) != a1["ref"] ||
		refs(listed(t, b.call(b.other, "", true, "list", "--scope", "project"), "project")) != b1["ref"] {
		t.Fatal("project isolation")
	}
	fromA := listed(t, b.ok("list", "--scope", "personal"), "personal")
	fromB := listed(t, b.call(b.other, "", true, "list", "--scope", "personal"), "personal")
	if refs(fromA) != p1["ref"] || fmt.Sprint(fromA) != fmt.Sprint(fromB) {
		t.Fatal("personal")
	}
	for _, scope := range []string{"both", "bogus"} {
		if bad := b.run(b.repo, "", "list", "--scope", scope); bad.code == 0 || bad.stdout != "" {
			t.Fatalf("%s: %+v", scope, bad)
		}
	}
}

// test_filters_topic_prefix_type_title_contains_and_combinations
func TestFiltersTopicPrefixTypeTitleContainsAndCombinations(t *testing.T) {
	b := newBox(t)
	root := b.save("Mux root overview", "mux", "body only alpha", saveOptions{})
	lanes := b.save("OBSOLETE: old lane routing", "mux/lanes", "body lanes", saveOptions{})
	deep := b.save("Fix obsolete lock wait", "mux/sub/deep", "body deep", saveOptions{kind: "bugfix"})
	git := b.save("Git hook policy", "git/hooks", "OBSOLETE mentioned only in body", saveOptions{})
	other := b.save("Other note about mux", "other/mux", "body other", saveOptions{kind: "discovery"})
	pref := b.save("Personal Editor Preference", "prefs/editor", "body personal", saveOptions{scope: "personal", kind: "preference"})
	b.save("Personal Git Note", "git/personal", "body personal git", saveOptions{scope: "personal", kind: "config"})
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"--topic-prefix", "mux"}, refsOf(deep, lanes, root)},
		{[]string{"--topic-prefix", "mux/sub"}, refsOf(deep)},
		{[]string{"--type", "decision"}, refsOf(git, lanes, root)},
		{[]string{"--type", "bugfix"}, refsOf(deep)},
		{[]string{"--type", "discovery"}, refsOf(other)},
		{[]string{"--title-contains", "OBSOLETE"}, refsOf(deep, lanes)},
		{[]string{"--title-contains", "obsolete"}, refsOf(deep, lanes)},
		{[]string{"--topic-prefix", "mux", "--type", "decision", "--title-contains", "obsolete"}, refsOf(lanes)},
		{[]string{"--topic-prefix", "mux", "--type", "discovery"}, ""},
	} {
		if got := refs(listed(t, b.ok(append([]string{"list"}, test.args...)...), "project")); got != test.want {
			t.Errorf("%v: %s, want %s", test.args, got, test.want)
		}
	}
	if bad := b.run(b.repo, "", "list", "--type", "bogus"); bad.code == 0 || bad.stdout != "" {
		t.Fatalf("bogus type: %+v", bad)
	}
	personal := listed(t, b.ok("list", "--scope", "personal", "--topic-prefix", "prefs", "--type", "preference",
		"--title-contains", "editor"), "personal")
	if refs(personal) != pref["ref"] {
		t.Fatalf("personal: %v", personal)
	}
}

// test_checkpoints_excluded_by_default_and_included_with_flag
func TestCheckpointsExcludedByDefaultAndIncludedWithFlag(t *testing.T) {
	b := newBox(t)
	d1 := b.save("Durable note one", "ops/one", "durable body 1", saveOptions{})
	if cp := b.call(b.repo, "## Goal\nCheckpoint on main.\n", true, "checkpoint"); cp["topic"] != "sessions/main" {
		t.Fatal(cp)
	}
	b.git(b.repo, "checkout", "-q", "-b", "feat/list-check")
	if cp := b.call(b.repo, "## Goal\nCheckpoint on feature branch.\n", true, "checkpoint"); cp["topic"] != "sessions/feat/list-check" {
		t.Fatal(cp)
	}
	d2 := b.save("Durable note two", "ops/two", "durable body 2", saveOptions{})
	notes := listed(t, b.ok("list"), "project")
	if refs(notes) != refsOf(d2, d1) {
		t.Fatalf("default: %v", notes)
	}
	if len(listed(t, b.ok("list", "--topic-prefix", "sessions"), "project")) != 0 {
		t.Fatal("checkpoints without the flag")
	}
	all := listed(t, b.ok("list", "--include-checkpoints"), "project")
	var topics []string
	for _, note := range all {
		topics = append(topics, note["topic"].(string))
	}
	if set(topics...) != set("ops/one", "ops/two", "sessions/main", "sessions/feat/list-check") {
		t.Fatalf("topics: %v", topics)
	}
	only := listed(t, b.ok("list", "--include-checkpoints", "--topic-prefix", "sessions"), "project")
	if len(only) != 2 {
		t.Fatal(only)
	}
	for _, note := range only {
		full := b.ok("read", note["ref"].(string))
		if note["type"] != "session_summary" || note["hash"] != full["hash"] || note["topic"] != full["observation"].(m)["topic_key"] {
			t.Fatalf("%v / %v", note, full)
		}
	}
}

// test_soft_deleted_notes_excluded_and_multi_note_topics_listed
func TestSoftDeletedNotesExcludedAndMultiNoteTopicsListed(t *testing.T) {
	b := newBox(t)
	active := b.save("Active note", "state/active", "active body", saveOptions{})
	b.save("Soft deleted note", "state/deleted", "deleted body", saveOptions{})
	sqlExec(t, b.database("project"), "UPDATE observations SET deleted_at = '2026-01-01 00:00:00' WHERE topic_key = 'state/deleted'")
	if refs(listed(t, b.ok("list"), "project")) != active["ref"] {
		t.Fatal("soft delete listed")
	}
	current := b.ok("read", "--topic", "state/active")
	marker := filepath.Join(filepath.Dir(b.database("project")), "fail-delete")
	write(t, marker, "")
	b.save("Active note v2", "state/active", "active body v2", saveOptions{replace: []string{current["ref"].(string)},
		hashes: []string{current["hash"].(string)}, fails: true})
	os.Remove(marker)
	both := listed(t, b.ok("list"), "project")
	if len(both) != 2 || both[0]["topic"] != "state/active" || both[1]["topic"] != "state/active" || both[0]["ref"] == both[1]["ref"] {
		t.Fatalf("both: %v", both)
	}
}

// test_no_cap_below_500
func TestNoCapBelow500(t *testing.T) {
	b := newBox(t)
	b.save("Bulk note 000", "bulk/note-000", "bulk body 000", saveOptions{kind: "discovery"})
	database := b.database("project")
	sqlExec(t, database, "UPDATE observations SET updated_at = '2026-12-01 00:00:00' WHERE topic_key = 'bulk/note-000'")
	project := storeInfo(b.root, b.repository(b.repo, false), "project", false).Project
	var rows [][]any
	for i := 1; i < 500; i++ {
		rows = append(rows, []any{project, "project", "discovery", fmt.Sprintf("Bulk note %03d", i), fmt.Sprintf("bulk body %03d", i),
			fmt.Sprintf("bulk/note-%03d", i), 1, fmt.Sprintf("2026-12-01 %02d:%02d:00", i/60, i%60), nil, fmt.Sprintf("obs-bulk-%03d", i)})
	}
	sqlExecArgs(t, database, "INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,updated_at,"+
		"deleted_at,sync_id) VALUES(?,?,?,?,?,?,?,?,?,?)", rows...)
	payload := b.ok("list")
	notes := listed(t, payload, "project")
	distinct := map[string]bool{}
	for _, note := range notes {
		distinct[note["ref"].(string)] = true
	}
	if payload["count"] != 500.0 || len(distinct) != 500 || notes[0]["topic"] != "bulk/note-499" || notes[499]["topic"] != "bulk/note-000" {
		t.Fatalf("count %v, first %v, last %v", payload["count"], notes[0]["topic"], notes[len(notes)-1]["topic"])
	}
}

// fullSnapshot is every path under dir, a file with its size, mtime and bytes (the Python's snapshot: a directory by
// name only).
func fullSnapshot(t *testing.T, dir string) string {
	t.Helper()
	var out []string
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || path == dir {
			return nil
		}
		line := path
		if info.Mode().IsRegular() {
			data, _ := os.ReadFile(path)
			line += fmt.Sprintf(" %d %d %s", info.Size(), info.ModTime().UnixNano(), digest(data))
		}
		out = append(out, line)
		return nil
	})
	return strings.Join(out, "\n")
}

// test_read_only_leaves_stores_and_sync_state_unchanged
func TestReadOnlyLeavesStoresAndSyncStateUnchanged(t *testing.T) {
	b := newBox(t)
	b.save("Project readonly note", "ro/project", "project body", saveOptions{})
	b.save("Personal readonly note", "ro/personal", "personal body", saveOptions{scope: "personal"})
	project, personal := filepath.Dir(filepath.Dir(b.database("project"))), filepath.Dir(filepath.Dir(b.database("personal")))
	before := fullSnapshot(t, project) + fullSnapshot(t, personal)
	if !strings.Contains(before, "data/engram.db") {
		t.Fatal("no database")
	}
	for _, args := range [][]string{{"list"}, {"list", "--scope", "personal"}, {"list", "--include-checkpoints"},
		{"list", "--topic-prefix", "ro", "--type", "decision", "--title-contains", "readonly"}} {
		if b.ok(args...)["count"] != 1.0 {
			t.Fatalf("%v", args)
		}
	}
	if fullSnapshot(t, project)+fullSnapshot(t, personal) != before || exists(filepath.Join(b.root, "sync-state")) ||
		exists(filepath.Join(b.root, "sync.lock")) {
		t.Fatal("changed")
	}
}

// test_outside_git_and_uninitialized_home
func TestOutsideGitAndUninitializedHome(t *testing.T) {
	b := newBox(t)
	seed := b.save("Seed note", "edge/seed", "seed body", saveOptions{})
	if refs(listed(t, b.ok("list"), "project")) != seed["ref"] {
		t.Fatal("seed")
	}
	if _, ok := b.call(b.base, "", false, "list")["error"]; !ok {
		t.Fatal("outside Git")
	}
	fresh := filepath.Join(b.base, "fresh-engram-home")
	done := b.runEnv(b.with("PI_ENGRAM_HOME="+fresh), b.repo, "", "list")
	if exists(fresh) {
		t.Fatal("the home was created")
	}
	if done.code == 0 && (done.stderr != "" || strings.Contains(done.stdout, "Seed note")) || done.code != 0 && (done.stdout != "" || !strings.Contains(done.stderr, `"error"`)) {
		t.Fatalf("fresh home: %+v", done)
	}
}

// test_disabled_repo_and_foreign_scope_refusal
func TestDisabledRepoAndForeignScopeRefusal(t *testing.T) {
	b := newBox(t)
	seed := b.save("Visible project note", "safety/one", "safety body", saveOptions{})
	if refs(listed(t, b.ok("list"), "project")) != seed["ref"] {
		t.Fatal("seed")
	}
	b.ok("disable", "--confirm")
	disabled := b.run(b.repo, "", "list")
	if strings.Contains(disabled.stdout, "Visible project note") ||
		disabled.code == 0 && (disabled.stderr != "" || !strings.Contains(disabled.stdout, `"enabled": false`) || strings.Contains(disabled.stdout, `"notes"`)) ||
		disabled.code != 0 && (disabled.stdout != "" || !strings.Contains(disabled.stderr, `"error"`)) {
		t.Fatalf("disabled: %+v", disabled)
	}
	b.ok("enable", "--confirm")
	if b.ok("list")["count"] != 1.0 {
		t.Fatal("re-enabled")
	}
	project := storeInfo(b.root, b.repository(b.repo, false), "project", false).Project
	sqlExecArgs(t, b.database("project"), "INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,"+
		"updated_at,deleted_at,sync_id) VALUES(?,?,?,?,?,?,?,?,?,?)", []any{project, "personal", "decision", "FOREIGN_SCOPE_LEAK",
		"foreign body", "foreign/leak", 1, "2026-12-12 12:00:00", nil, "obs-foreign-1"})
	refused := b.run(b.repo, "", "list")
	if refused.code == 0 || refused.stdout != "" || !strings.Contains(refused.stderr, `"error"`) || strings.Contains(refused.stderr, "FOREIGN_SCOPE_LEAK") {
		t.Fatalf("foreign: %+v", refused)
	}
}
