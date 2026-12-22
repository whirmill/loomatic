package lane

// Placement of writers (#407, PR 4 part B): a writer lane with --wt-branch is placed like a review or ops lane; its
// worktree is made on the chosen machine from --base (origin, else a bundle of its --cwd clone here); its branch comes
// back with `lane fetch`; a reroute keeps it on its machine; the missing-secrets guard keeps it here. On the Herdr
// forwarding fixture and on a Rex host, Git sealed (SOURCES_ROOT=, GIT_ALLOW_PROTOCOL=file).

import (
	"os"
	"strings"
	"testing"
)

// writerRoutes is a writer role of two routes (a reroute walks to the second) beside the ops role.
const writerRoutes = "[roles.ops]\nclass = \"read\"\nkind = \"claude\"\n\n[roles.writer]\nclass = \"write\"\n\n" +
	"[[roles.writer.routes]]\nkind = \"claude\"\nmodel = \"claude-a\"\n\n[[roles.writer.routes]]\nkind = \"pi\"\n" +
	"model = \"openai-codex/gpt-x\"\n"

// writer starts a writer lane on branch in the clone here.
func (p *placed) writer(lane, branch string, flags ...string) laneRun {
	p.t.Helper()
	args := append([]string{"start", lane, "--role", "writer", "--cwd", p.here, "--wt-branch", branch}, flags...)
	return p.lane(args, p.sealed()...)
}

// worktreeThere makes the fake wt's directory of branch on box2 a real worktree of box2's clone: its path.
func (p *placed) worktreeThere(branch string) string {
	p.t.Helper()
	path := p.base + "/wt-" + strings.ReplaceAll(branch, "/", "-")
	gitIn(p.t, "-C", p.there, "worktree", "add", "-q", "-b", branch, path)
	return path
}

func TestAPlacedWriterRunsOnBox2AndItsBranchComesBackWithFetch(t *testing.T) {
	p := newPlaced(t, placementTable)
	if first := p.writer("wr-a", "feat/wr-a"); first.code != 0 {
		t.Fatal(first)
	} else if machine, _ := placedOn(first); machine != "mac" {
		t.Fatal("the first writer runs here", first)
	}
	second := p.writer("wr-b", "feat/wr-b")
	machine, line := placedOn(second)
	if second.code != 0 || machine != "box2" || !strings.Contains(line, "balanced, weight 2") {
		t.Fatal("a writer is placed like a review or ops lane", second)
	}
	pointer := p.pointer("wr-b")
	placement, _ := pointer["placement"].(map[string]any)
	if placement["class"] != "write" || placement["role"] != "writer" || pointer["branch"] != "feat/wr-b" ||
		pointer["origin"] != placedOrigin || exists(p.lanes+"/wr-b/.meta/lane.json") {
		t.Fatal(pointer)
	}
	if !strings.Contains(fileText(p.calls), "wt -C "+p.there+" switch --create feat/wr-b") {
		t.Fatal("its worktree is made from box2's clone", fileText(p.calls))
	}
	tree := p.worktreeThere("feat/wr-b")
	commit := commitIn(t, tree, "work there")
	fetched := p.lane([]string{"fetch", "wr-b", "--repo", p.here}, p.sealed()...)
	if fetched.code != 0 || revOf(t, p.here, "refs/heads/feat/wr-b") != commit {
		t.Fatal("its branch comes back fast-forward with lane fetch", fetched)
	}
	// fetched here, its branch is still held by the lane on box2: another writer of it never starts here
	again := p.writer("wr-c", "feat/wr-b")
	if again.code == 0 || !strings.Contains(again.stderr, "--wt-branch feat/wr-b is held by lane wr-b: one holder per branch") ||
		exists(p.lanes+"/wr-c/.meta/lane.json") || exists(p.peer+"/wr-c/.meta/lane.json") {
		t.Fatal("a second writer of a held branch never starts", again)
	}
}

func TestAPlacedWritersUnpushedBaseTravelsInABundleAndOnlyAWritersDoes(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // this machine in distress: box2 comes first
	gitIn(t, "-C", p.here, "checkout", "-q", "-b", "local-only")
	tip := fileCommit(t, p.here, "local.txt", "local\n", "only here")
	gitIn(t, "-C", p.here, "checkout", "-q", "main")
	ops := p.start("bw-ops", "feat/bw-ops", "--base", "local-only")
	if machine, line := placedOn(ops); ops.code != 0 || machine != "mac" ||
		!strings.Contains(line, "here: --base local-only is not on origin: a review or ops lane's base travels only from origin") ||
		p.sshCalls() != 0 || hasObject(p.there, tip) {
		t.Fatal("a review or ops lane's base only here keeps it here", ops)
	}
	done := p.writer("bw-a", "feat/bw-a", "--base", "local-only")
	if machine, _ := placedOn(done); done.code != 0 || machine != "box2" ||
		!strings.Contains(done.stdout, "base local-only ("+tip[:12]+") is not on origin: it travels to box2 in a bundle (1 commit, ") {
		t.Fatal("a writer's base origin lacks travels in a bundle", done)
	}
	if !hasObject(p.there, tip) || !strings.Contains(fileText(p.calls), "wt -C "+p.there+" switch --create feat/bw-a --base "+tip) {
		t.Fatal("its worktree is made there from the bundle's commit", fileText(p.calls))
	}
	if left := gitOut(p.here, "for-each-ref", "refs/loomatic/"); left != "" {
		t.Fatal("the bundle's ref is left here", left)
	}
	if left := gitOut(p.there, "for-each-ref", "refs/loomatic/"); left != "" {
		t.Fatal("the private ref is left there", left)
	}
	for _, argv := range p.sshArgvs() {
		if joined := strings.Join(argv, " "); strings.Contains(joined, "push") || strings.Contains(joined, "remote add") {
			t.Fatal("nothing is pushed and no remote added", joined)
		}
	}
}

func TestAPlacedWritersBaseThatCannotTravelKeepsItHere(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // this machine in distress: box2 would come first
	gitIn(t, "-C", p.here, "checkout", "-q", "-b", "local-only")
	tip := fileCommit(t, p.here, "local.txt", "local\n", "only here")
	gitIn(t, "-C", p.here, "checkout", "-q", "main")
	p.constants["mux_lane.bundles.BUNDLE_MAX"] = 10
	done := p.writer("bc-a", "feat/bc-a", "--base", "local-only")
	if machine, line := placedOn(done); done.code != 0 || machine != "mac" ||
		!strings.Contains(line, "here: --base local-only is not on origin and cannot travel in a bundle: its bundle is above "+
			"the 10-byte bound") || p.sshCalls() != 0 || hasObject(p.there, tip) || !exists(p.lanes+"/bc-a/.meta/lane.json") {
		t.Fatal("a base that cannot travel keeps the writer here, with no SSH", done)
	}
}

func TestAPlacedWriterWhoseTargetRefusesItsBundleStartsHere(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // this machine in distress: box2 comes first
	gitIn(t, "-C", p.here, "checkout", "-q", "-b", "local-only")
	tip := fileCommit(t, p.here, "local.txt", "local\n", "only here")
	gitIn(t, "-C", p.here, "checkout", "-q", "main")
	// box2 cannot say which repository --cwd is (its `locate --start-cwd` fails): the bundle never leaves
	writeScript(t, p.bin+"/no-start-cwd-lane", "#!/bin/sh\nIFS= read -r line\ncase \"$line\" in *--start-cwd*) "+
		"echo 'lane: error: no such option' >&2; exit 2 ;; esac\nprintf '%s\\n' \"$line\" | exec lane \"$@\"\n")
	p.constants["mux_lane.forwarding.REMOTE_TOOL"] = "no-start-cwd-lane"
	done := p.writer("bt-a", "feat/bt-a", "--base", "local-only")
	lines := placementLine.FindAllStringSubmatch(done.stdout, -1)
	if done.code != 0 || len(lines) != 2 || lines[0][2] != "box2" || lines[1][2] != "mac" ||
		!strings.Contains(lines[1][0], "fallback: nothing was created on box2") ||
		!strings.Contains(lines[1][0], "its base cannot travel there in a bundle") {
		t.Fatal("a target that refuses the bundle created nothing: the writer starts here", done)
	}
	if hasObject(p.there, tip) || exists(p.lanes+"/bt-a/.meta/forward-pending.json") ||
		exists(p.lanes+"/bt-a/.meta/forward.json") || !exists(p.lanes+"/bt-a/.meta/lane.json") ||
		exists(p.peer+"/bt-a/.meta/lane.json") {
		t.Fatal("nothing of it is left there", done)
	}
}

func TestAPlacedWriterIsHeldHereForMissingSecretFiles(t *testing.T) {
	p := newPlaced(t, placementTable)
	os.Remove(p.there + "/.env")
	if first := p.writer("ws-a", "feat/ws-a"); first.code != 0 {
		t.Fatal(first)
	}
	held := p.writer("ws-b", "feat/ws-b")
	if machine, line := placedOn(held); held.code != 0 || machine != "mac" ||
		!strings.Contains(line, "skipped box2 (missing secret files: .env)") || exists(p.lanes+"/ws-b/.meta/forward.json") {
		t.Fatal(held)
	}
	status := p.lane([]string{"status"}, p.sealed()...)
	if !strings.Contains(status.stdout+status.stderr, "from the usage log): github.com/example-user/example-repo writer 1") {
		t.Fatal("the writers held here are counted per repository and role", status)
	}
}

func TestARerouteOfAPlacedWriterRestartsItOnItsMachineWithItsBranch(t *testing.T) {
	p := newPlaced(t, placementTable)
	os.WriteFile(p.base+"/config/loomux/routing.toml", []byte(writerRoutes), 0o644)
	if first := p.writer("wh-a", "feat/wh-a"); first.code != 0 {
		t.Fatal(first)
	}
	if placedThere := p.writer("fix-x", "feat/rr"); placedThere.code != 0 {
		t.Fatal(placedThere)
	} else if machine, _ := placedOn(placedThere); machine != "box2" {
		t.Fatal(placedThere)
	}
	tree := p.worktreeThere("feat/rr")
	commit := commitIn(t, tree, "work there")
	p.health(true, healthJSON("amd64", 16, 1)) // box2 in distress now: placement would choose this machine
	p.failedThere("claude/claude-a", "⎿ Usage limit reached")
	before := len(p.sshArgvs())
	done := p.lane([]string{"reroute", "fix-x"}, p.sealed("FAKE_RESTARTS=1")...)
	if done.code != 0 || !strings.Contains(done.stdout, "route 2/2 pi / openai-codex/gpt-x") {
		t.Fatal(done)
	}
	if machine, _ := placedOn(done); machine != "" {
		t.Fatal("a reroute keeps its lane's machine: no placement decides it", done)
	}
	record, pointer := p.peerRecord("fix-x"), p.pointer("fix-x")
	if pointer["machine"] != "box2" || pointer["branch"] != "feat/rr" || record["kind"] != "pi" || record["branch"] != "feat/rr" ||
		exists(p.lanes+"/fix-x/.meta/lane.json") || len(leftBehindHere(t, p.lanes)) != 0 {
		t.Fatal("restarted on box2 with its branch; its pointer replaces the close's record", record, pointer,
			leftBehindHere(t, p.lanes))
	}
	if revOf(t, p.there, "refs/heads/feat/rr") != commit {
		t.Fatal("its branch is kept as it was")
	}
	for _, argv := range p.sshArgvs()[before:] {
		if strings.Contains(strings.Join(argv, " "), "--probe") {
			t.Fatal("a reroute probes no machine", argv)
		}
	}
}

func TestARexHostTakesAPlacedWriter(t *testing.T) {
	r, here, env := newPlacedRex(t)
	first := r.lane([]string{"start", "rw-a", "--role", "writer", "--cwd", here, "--wt-branch", "feat/rw-a"}, env...)
	if machine, _ := placedOn(first); first.code != 0 || machine != "mac" {
		t.Fatal(first)
	}
	second := r.lane([]string{"start", "rw-b", "--role", "writer", "--cwd", here, "--wt-branch", "feat/rw-b"}, env...)
	if machine, _ := placedOn(second); second.code != 0 || machine != "box2" ||
		!strings.Contains(second.stdout, "forwarded to box2 (Rex)") {
		t.Fatal(second)
	}
	record := readMap(t, r.peerLanes+"/rw-b/.meta/lane.json")
	pointer := readMap(t, r.lanes+"/rw-b/.meta/forward.json")
	if record["backend"] != "rex" || record["branch"] != "feat/rw-b" || pointer["origin"] != placedOrigin ||
		pointer["placement"].(map[string]any)["class"] != "write" {
		t.Fatal(record, pointer)
	}
}
