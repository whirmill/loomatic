package gitff

// test_git_ff_default.py: lane, service and pane holds, the record readers' mirror, and the git outcomes.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/entries"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// test_a_checkout_in_use_by_a_lane_or_service_is_skipped_before_any_fetch
func TestACheckoutInUseByALaneOrServiceIsSkippedBeforeAnyFetch(t *testing.T) {
	f := newFixture(t)
	before := f.git("rev-parse", "HEAD")
	f.advance(1)
	f.writePanes([]map[string]any{{"pane_id": "w1:p2", "label": "review-x", "cwd": f.home},
		{"pane_id": "w1:p4", "label": "svc-web", "cwd": "/"}})
	f.record("lane", "review-x/.meta/lane.json", obj{"pane_id": "w1:p2", "cwd": f.clone})
	f.record("lane", "remote/.meta/lane.json", obj{"pane_id": "w1:p2", "cwd": f.clone, "machine": "box2"})
	f.record("lane", "closed/.meta/lane.json", obj{"pane_id": "w1:p9", "cwd": f.clone})                  // its pane is gone
	f.record("herdr-service", "web.json", obj{"pane_id": "w9:p9", "cwd": filepath.Join(f.clone, "sub")}) // its label
	want(t, f.run(f.clone), "~/Sources/o/r: skipped (in use by lane review-x, service web; --force updates anyway)\n")
	want(t, f.git("rev-parse", "HEAD"), before)
	want(t, f.git("rev-parse", "origin/main"), before) // not even fetched
	contain(t, f.run("--force", f.clone), "main fast-forwarded 1 commit")
	// Without a Herdr server, records are stale; without an answer, they count.
	f.advance(1)
	os.Remove(f.panes)
	contain(t, f.run(f.clone), "main fast-forwarded 1 commit")
	f.advance(1)
	contain(t, f.tool("", []string{f.clone}, "FAKE_HERDR_DOWN=1").stdout, "skipped (in use by lane closed (Herdr did "+
		"not answer), lane review-x (Herdr did not answer), service web (Herdr did not answer);")
}

// test_rex_lane_and_service_records_hold_the_checkout_like_herdr_ones
func TestRexLaneAndServiceRecordsHoldTheCheckoutLikeHerdrOnes(t *testing.T) {
	f := newFixture(t)
	before := f.git("rev-parse", "HEAD")
	f.advance(1)
	f.record("lane", "rex-lane/.meta/lane.json", obj{"backend": "rex", "pane_id": "block:01a1-lane", "cwd": f.clone})
	f.record("lane", "rex-closed/.meta/lane.json", obj{"backend": "rex", "pane_id": "block:01a1-gone", "cwd": f.clone})
	f.record("lane", "rex-me/.meta/lane.json", obj{"backend": "rex", "pane_id": "block:01a1-me", "cwd": f.clone})
	f.record("loomux-service/rex", "web.json", obj{"block_id": "block:01a1-web", "cwd": filepath.Join(f.clone, "sub"),
		"command": []any{"serve"}})
	f.record("loomux-service/rex", "old.json", obj{"block_id": "block:01a1-web", "cwd": f.clone, "stopped_at": 1})
	f.installRex("", obj{"blocks": []any{rexBlock("block:01a1-lane", "rex-lane", ""), rexBlock("block:01a1-web", "web", ""),
		rexBlock("block:01a1-me", "shell", "")}, "pwd": obj{"block:01a1-web": obj{"pwd": f.clone}}})
	f.writePanes([]map[string]any{}) // a Herdr server that lists no pane never drops a Rex record
	want(t, f.tool("", []string{f.clone}, "REX_BLOCK=block:01a1-me").stdout,
		"~/Sources/o/r: skipped (in use by lane rex-lane, service web; --force updates anyway)\n")
	want(t, f.git("rev-parse", "origin/main"), before) // not even fetched
	// Rex does not answer: its records hold the checkout, as Herdr's do when Herdr does not answer.
	f.rex(obj{"exit": 4})
	contain(t, f.tool("", []string{f.clone}, "REX_BLOCK=block:01a1-me").stdout, "skipped (in use by lane rex-closed "+
		"(Rex did not answer), lane rex-lane (Rex did not answer), service web (Rex did not answer); --force updates "+
		"anyway); note: Rex did not answer")
	// Rex answers and lists none of their blocks: stale records, as without Rex at all.
	f.rex(obj{"blocks": []any{}})
	contain(t, f.run(f.clone), "main fast-forwarded 1 commit")
	f.advance(1)
	os.Remove(filepath.Join(f.home, ".local/bin/rex"))
	contain(t, f.run(f.clone), "main fast-forwarded 1 commit")
}

// test_a_stopped_spec_does_not_count_but_independent_live_panes_do
func TestAStoppedSpecDoesNotCountButIndependentLivePanesDo(t *testing.T) {
	f := newFixture(t)
	f.record("herdr-service", "web.json", obj{"cwd": f.clone, "command": []any{"serve"}, "stopped_at": 1})
	f.advance(1)
	contain(t, f.tool("", []string{f.clone}, "FAKE_HERDR_DOWN=1").stdout, "main fast-forwarded 1 commit")
	f.advance(1)
	f.writePanes([]map[string]any{{"pane_id": "w1:p9", "label": "svc-web", "cwd": f.clone}})
	out := f.run(f.clone)
	contain(t, out, "skipped (in use by pane w1:p9 (svc-web);")
	if strings.Contains(out, "service web") {
		t.Fatalf("a stopped spec counted: %q", out)
	}
	f.record("herdr-service", "uncertain.json", obj{"cwd": f.clone, "stopped_at": "unknown"})
	out = f.tool("", []string{f.clone}, "FAKE_HERDR_DOWN=1").stdout
	contain(t, out, "service uncertain (Herdr did not answer)")
	if strings.Contains(out, "service web") {
		t.Fatalf("a stopped spec counted: %q", out)
	}
}

// test_record_readers_mirror_herdr_backend_lane_and_herdr_service: users.of reads lane start records and
// herdr-service records like their owners do (this tool is installed on its own): same directories, same records.
func TestRecordReadersMirrorHerdrBackendLaneAndHerdrService(t *testing.T) {
	f := newFixture(t)
	top := f.clone
	for name, data := range map[string]string{
		"a/.meta/lane.json": `{"pane_id": "w1:p1", "cwd": "` + top + `"}`, "b/.meta/lane.json": `{"cwd": "` + top +
			`", "machine": "m"}`, "c/.meta/lane.json": "{broken", "d/.meta/lane.json": `["` + top + `"]`,
		"e/.meta/lane.json": `{"cwd": "/elsewhere"}`, "f/.meta/lane.json": `{"cwd": "` + top + `/sub"}`,
		"g.lane": `{"pane_id": "w1:p7", "cwd": "` + top + `"}`, ".pane/.meta/lane.json": `{"cwd": "` + top + `"}`,
		"Upper/.meta/lane.json": `{"cwd": "` + top + `"}`} {
		path := filepath.Join(f.state, "lane", name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(data), 0o644)
	}
	for name, data := range map[string]string{"web.json": `{"pane_id": "w1:p2", "cwd": "` + top + `/sub"}`,
		"bad.json": "x", "list.json": `["` + top + `"]`, "empty.json": `{}`, "away.json": `{"cwd": "/"}`} {
		path := filepath.Join(f.state, "herdr-service", name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(data), 0o644)
	}
	t.Setenv("XDG_STATE_HOME", f.state)
	t.Setenv("REX_BLOCK", "")
	u := &users{run: &run{infinite: true}, panesAsked: true, panesDown: true} // Herdr did not answer: every record counts
	var found []string
	for _, entry := range u.of(top, "") {
		found = append(found, strings.TrimSuffix(entry, " (Herdr did not answer)"))
	}
	env := shared.Env{"XDG_STATE_HOME": f.state, "HOME": f.home}
	var owners []string
	for _, record := range shared.LaneRecords(".lane", env) {
		data := shared.ReadJSON(record.Path)
		if data != nil && !data.Truthy("machine") && inside(data.Value("cwd"), top) {
			owners = append(owners, "lane "+record.Lane)
		}
	}
	store := entries.Service("herdr").Store
	for _, name := range store.Names() {
		if data := store.Read(name); data != nil && inside(data.Value("cwd"), top) {
			owners = append(owners, "service "+name)
		}
	}
	if !slices.Equal(found, owners) || !slices.Equal(found, []string{"lane a", "lane f", "service web"}) {
		t.Fatalf("users.of %v, the owners' readers %v", found, owners)
	}
	// Rex loomux-service's records: the directory its store keeps them in.
	if dir := entries.Service("rex").Store.Dir(); dir != filepath.Join(f.state, "loomux-service/rex") {
		t.Fatalf("Rex loomux-service's store %s", dir)
	}
	if !slices.ContainsFunc(recordFolders, func(r recordFolder) bool { return r.folder == "loomux-service/rex" }) {
		t.Fatal("git-ff-default does not read loomux-service/rex")
	}
}

// test_another_pane_in_the_checkout_counts_the_caller_never_does
func TestAnotherPaneInTheCheckoutCountsTheCallerNeverDoes(t *testing.T) {
	f := newFixture(t)
	worktree := filepath.Join(f.base, "r.feat")
	f.git("worktree", "add", "-q", "-b", "feat/x", worktree)
	f.advance(1)
	f.writePanes([]map[string]any{{"pane_id": "w1:p1", "cwd": f.clone}, // the caller's own pane
		{"pane_id": "w1:p3", "label": "notes", "cwd": f.home, "foreground_cwd": filepath.Join(f.clone, "a.txt")},
		{"pane_id": "w1:p5", "cwd": worktree}}) // in a linked worktree: not the primary checkout
	want(t, f.tool(f.clone, nil, "HERDR_PANE_ID=w1:p1").stdout,
		"~/Sources/o/r: skipped (in use by pane w1:p3 (notes); --force updates anyway)\n")
	f.writePanes([]map[string]any{{"pane_id": "w1:p1", "cwd": f.clone}})
	// A coordinator standing in the primary checkout starts a lane in a worktree: fresh main still works, and so
	// does the caller's own lane record.
	f.record("lane", "self/.meta/lane.json", obj{"pane_id": "w1:p1", "cwd": f.clone})
	want(t, f.tool(f.clone, []string{worktree}, "HERDR_PANE_ID=w1:p1").stdout,
		"~/Sources/o/r: main fast-forwarded 1 commit (origin/main)\n")
	f.advance(1)
	contain(t, f.tool(f.clone, nil, "HERDR_PANE_ID=w1:p1").stdout, "main fast-forwarded 1 commit")
}

// test_fast_forwards_main_and_reports_count
func TestFastForwardsMainAndReportsCount(t *testing.T) {
	f := newFixture(t)
	head := f.advance(3)
	done := f.tool("", []string{f.clone})
	if done.code != 0 {
		t.Fatalf("exit %d: %s", done.code, done.stderr)
	}
	want(t, done.stdout, "~/Sources/o/r: main fast-forwarded 3 commits (origin/main)\n")
	want(t, f.git("rev-parse", "HEAD"), head)
	want(t, f.run(f.clone), "~/Sources/o/r: main up to date (origin/main)\n")
}

// test_worktree_and_subdirectory_map_to_the_primary_once
func TestWorktreeAndSubdirectoryMapToThePrimaryOnce(t *testing.T) {
	f := newFixture(t)
	head := f.advance(1)
	worktree := filepath.Join(f.base, "r.feat")
	f.git("worktree", "add", "-q", "-b", "feat/x", worktree)
	os.Mkdir(filepath.Join(f.clone, "sub"), 0o755)
	done := f.tool("", []string{worktree, filepath.Join(f.clone, "sub"), "--timeout", "30"})
	if done.code != 0 {
		t.Fatalf("exit %d: %s", done.code, done.stderr)
	}
	want(t, done.stdout, "~/Sources/o/r: main fast-forwarded 1 commit (origin/main)\n")
	want(t, f.git("rev-parse", "HEAD"), head)
	if f.gitIn(worktree, "rev-parse", "HEAD") == head {
		t.Fatal("the worktree's branch moved")
	}
	want(t, f.tool(worktree, nil).stdout, "~/Sources/o/r: main up to date (origin/main)\n")
}

// test_another_branch_checked_out_is_skipped_without_touching_main
func TestAnotherBranchCheckedOutIsSkippedWithoutTouchingMain(t *testing.T) {
	f := newFixture(t)
	before := f.git("rev-parse", "main")
	f.git("switch", "-q", "-c", "feat/y")
	f.advance(1)
	done := f.tool("", []string{f.clone})
	if done.code != 0 {
		t.Fatalf("exit %d", done.code)
	}
	want(t, done.stdout, "~/Sources/o/r: skipped (on branch feat/y, default main)\n")
	want(t, f.git("rev-parse", "main"), before)
	f.git("switch", "-q", "--detach")
	contain(t, f.run(f.clone), "skipped (detached HEAD)")
}

// test_unrelated_dirty_files_are_fine_a_conflicting_change_is_refused
func TestUnrelatedDirtyFilesAreFineAConflictingChangeIsRefused(t *testing.T) {
	f := newFixture(t)
	head := f.advance(1)
	os.WriteFile(filepath.Join(f.clone, "local.txt"), []byte("mine\n"), 0o644)
	os.WriteFile(filepath.Join(f.clone, "a.txt"), []byte("dirty but untouched upstream\n"), 0o644)
	contain(t, f.run(f.clone), "main fast-forwarded 1 commit")
	want(t, f.git("rev-parse", "HEAD"), head)
	// Upstream now edits a.txt, which is dirty here: git refuses, nothing is stashed or reset.
	f.commit(f.upstream, "a.txt", "upstream edit\n")
	f.gitIn(f.upstream, "push", "-q", "origin", "main")
	done := f.tool("", []string{f.clone})
	if done.code != 0 {
		t.Fatalf("exit %d", done.code)
	}
	contain(t, done.stdout, "skipped (git refused the fast-forward: error: Your local changes")
	want(t, f.git("rev-parse", "HEAD"), head)
	if data, _ := os.ReadFile(filepath.Join(f.clone, "a.txt")); string(data) != "dirty but untouched upstream\n" {
		t.Fatalf("a.txt %q", data)
	}
	want(t, f.git("stash", "list"), "")
}

// test_diverged_and_ahead
func TestDivergedAndAhead(t *testing.T) {
	f := newFixture(t)
	mine := f.commit(f.clone, "mine.txt", "x\n")
	want(t, f.run(f.clone), "~/Sources/o/r: main up to date (origin/main, 1 local commit ahead)\n")
	f.advance(1)
	contain(t, f.run(f.clone), "skipped (main has diverged from origin/main: 1 local, 1 upstream)")
	want(t, f.git("rev-parse", "HEAD"), mine)
}

// test_default_from_remote_head_when_origin_head_is_missing
func TestDefaultFromRemoteHeadWhenOriginHeadIsMissing(t *testing.T) {
	f := newFixture(t)
	f.git("remote", "set-head", "origin", "-d")
	// Beyond the Python case: git 2.48+ fetch recreates origin/HEAD (remote.origin.followRemoteHEAD), which would answer the
	// default before the remote is asked; never, so the remote's HEAD is what names it.
	f.git("config", "remote.origin.followRemoteHEAD", "never")
	head := f.advance(1)
	contain(t, f.run(f.clone), "main fast-forwarded 1 commit")
	want(t, f.git("rev-parse", "HEAD"), head)
	if _, err := os.Stat(filepath.Join(f.clone, ".git/refs/remotes/origin/HEAD")); err == nil {
		t.Fatal("origin/HEAD came back: the remote's HEAD was not what named the default")
	}
}

// test_fetch_failure_and_non_repositories_are_skips_with_exit_zero
func TestFetchFailureAndNonRepositoriesAreSkipsWithExitZero(t *testing.T) {
	f := newFixture(t)
	f.git("remote", "set-url", "origin", filepath.Join(f.base, "gone.git"))
	f.git("remote", "set-head", "origin", "main")
	done := f.tool("", []string{f.clone, f.base, filepath.Join(f.base, "missing")})
	if done.code != 0 {
		t.Fatalf("exit %d: %s", done.code, done.stderr)
	}
	lines := strings.Split(strings.TrimRight(done.stdout, "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "~/Sources/o/r: skipped (fetch failed: ") ||
		lines[1] != f.base+": skipped (not a git repository)" ||
		lines[2] != filepath.Join(f.base, "missing")+": skipped (no such path)" {
		t.Fatalf("lines %q", lines)
	}
	f.git("remote", "remove", "origin")
	contain(t, f.run(f.clone), "skipped (no origin remote)")
}

// test_usage_error_exits_two
func TestUsageErrorExitsTwo(t *testing.T) {
	f := newFixture(t)
	if code := f.tool("", []string{"--timeout", "0"}).code; code != 2 {
		t.Fatalf("--timeout 0: %d", code)
	}
	if code := f.tool("", []string{"--bogus"}).code; code != 2 {
		t.Fatalf("--bogus: %d", code)
	}
}

// The loomux rename's state directories (#310): a Rex service recorded under the former mux-service/rex (started
// before the switch) holds the checkout beside records under loomux-service/rex; a name under both is counted once.
func TestAFormerRexServiceRecordHoldsTheCheckoutBesideLoomuxOnes(t *testing.T) {
	f := newFixture(t)
	before := f.git("rev-parse", "HEAD")
	f.advance(1)
	f.record("loomux-service/rex", "other.json", obj{"block_id": "block:01a1-other", "cwd": "/elsewhere"})
	f.record("mux-service/rex", "api.json", obj{"block_id": "block:01a1-api", "cwd": f.clone, "command": []any{"serve"}})
	f.record("mux-service/rex", "other.json", obj{"block_id": "block:01a1-api", "cwd": f.clone})
	f.installRex("", obj{"blocks": []any{rexBlock("block:01a1-api", "api", ""), rexBlock("block:01a1-me", "shell", "")},
		"pwd": obj{"block:01a1-api": obj{"pwd": f.clone}}})
	f.writePanes([]map[string]any{})
	want(t, f.tool("", []string{f.clone}, "REX_BLOCK=block:01a1-me").stdout,
		"~/Sources/o/r: skipped (in use by service api; --force updates anyway)\n")
	want(t, f.git("rev-parse", "origin/main"), before)
}
