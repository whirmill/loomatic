package lane

// Placement of writers (#407, PR 4 part B): a writer lane with --wt-branch is placed like a review or ops lane; its
// worktree is made on the chosen machine from --base (origin, else a bundle of its --cwd clone here); its branch comes
// back with `lane fetch`; a reroute keeps it on its machine; the missing-secrets guard keeps it here. On the Herdr
// forwarding fixture and on a Rex host, Git sealed (SOURCES_ROOT=, GIT_ALLOW_PROTOCOL=file).

import (
	"encoding/json"
	"os"
	"os/exec"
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
	// fetched here, its branch is still held by the lane on box2: another writer of it follows that holder there (the
	// branch here is asked after the holder, as with no fetch), where one writer per worktree refuses it; it never
	// starts, here or there
	again := p.writer("wr-c", "feat/wr-b")
	if machine, line := placedOn(again); again.code == 0 || machine != "box2" ||
		!strings.Contains(line, "holds branch feat/wr-b: lane wr-b") ||
		!strings.Contains(again.stderr, "start on box2 failed (exit 1): lane wr-b already works in") ||
		!strings.Contains(again.stderr, "one writer per worktree") {
		t.Fatal("a second writer of a held branch never starts", again)
	}
	for _, path := range []string{p.lanes + "/wr-c/.meta/lane.json", p.peer + "/wr-c/.meta/lane.json",
		p.lanes + "/wr-c/.meta/forward.json", p.lanes + "/wr-c/.meta/forward-pending.json"} {
		if exists(path) {
			t.Fatal("a refused second writer leaves", path)
		}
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
	if placement, _ := pointer["placement"].(map[string]any); placement["machine"] != "box2" ||
		placement["role"] != "writer" || pointer["origin"] != placedOrigin {
		t.Fatal("its restart's pointer keeps its PLACEMENT record and origin", pointer)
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

// meteredWriter is a writer role whose route after claude-a is metered (OpenRouter, listed), behind billing; between them,
// with walk, a claude-b route a reroute takes first.
func meteredWriter(billing string, walk bool) string {
	between := ""
	if walk {
		between = "[[roles.writer.routes]]\nkind = \"claude\"\nmodel = \"claude-b\"\n\n"
	}
	return "[billing]\nmetered = \"" + billing + "\"\n\n[[billing.listed]]\nrole = \"writer\"\nprovider = \"openrouter\"\n" +
		"model = \"vendor-x/model-y\"\n\n[roles.ops]\nclass = \"read\"\nkind = \"claude\"\n\n" +
		"[roles.writer]\nclass = \"write\"\n\n[[roles.writer.routes]]\nkind = \"claude\"\nmodel = \"claude-a\"\n\n" +
		between + "[[roles.writer.routes]]\nkind = \"pi\"\nmodel = \"openrouter/vendor-x/model-y\"\n"
}

// meteredThere places writer fix-x on box2, whose [billing] allows the metered route this machine's denies, and
// fails it on its first route: the FAKE_PEER_CONFIG entry every later run there needs.
func (p *placed) meteredThere(walk bool) string {
	p.t.Helper()
	peerConfig := p.base + "/peer-config"
	os.MkdirAll(peerConfig+"/loomux", 0o755)
	os.WriteFile(peerConfig+"/loomux/config.toml", []byte("backend = \"herdr\"\n"), 0o644)
	os.WriteFile(peerConfig+"/loomux/routing.toml", []byte(meteredWriter("allow", walk)), 0o644)
	os.WriteFile(p.base+"/config/loomux/routing.toml", []byte(meteredWriter("deny", walk)), 0o644)
	entry := "FAKE_PEER_CONFIG=" + peerConfig
	if first := p.lane([]string{"start", "mw-a", "--role", "writer", "--cwd", p.here, "--wt-branch", "feat/mw-a"},
		p.sealed(entry)...); first.code != 0 {
		p.t.Fatal(first)
	}
	placedThere := p.lane([]string{"start", "fix-x", "--role", "writer", "--cwd", p.here, "--wt-branch", "feat/rr"},
		p.sealed(entry)...)
	if machine, _ := placedOn(placedThere); placedThere.code != 0 || machine != "box2" {
		p.t.Fatal(placedThere)
	}
	p.worktreeThere("feat/rr")
	p.failedThere("claude/claude-a", "⎿ Usage limit reached")
	return entry
}

// forwardedMetered is whether a run forwarded a start of the metered route.
func (p *placed) forwardedMetered() bool {
	for _, argv := range p.sshArgvs() {
		if strings.Contains(strings.Join(argv, " "), "openrouter/vendor-x/model-y") {
			return true
		}
	}
	return false
}

func TestARerouteOfAPlacedLaneToARouteThisMachinesBillingRefusesIsRefusedBeforeItsClose(t *testing.T) {
	p := newPlaced(t, placementTable)
	entry := p.meteredThere(false)
	done := p.lane([]string{"reroute", "fix-x"}, p.sealed(entry, "FAKE_RESTARTS=1")...)
	if done.code == 0 || !strings.Contains(done.stderr, "is refused: metered = \"deny\" ([billing] in "+p.base+"/config/") ||
		!strings.Contains(done.stderr, "this machine's [billing] decides a placed lane's routes: nothing was done") {
		t.Fatal("placement never loosens this machine's [billing], at a reroute neither", done)
	}
	if p.forwardedMetered() || p.peerRecord("fix-x")["kind"] != "claude" || p.pointer("fix-x")["machine"] != "box2" ||
		len(leftBehindHere(t, p.lanes)) != 0 {
		t.Fatal("refused before its close: the lane runs there as it was, nothing metered was forwarded", done,
			p.peerRecord("fix-x"), p.pointer("fix-x"))
	}
}

func TestARerouteOfAPlacedLaneChecksThisMachinesBillingOnEveryRouteItForwards(t *testing.T) {
	p := newPlaced(t, placementTable)
	entry := p.meteredThere(true)
	// claude-b passes the check before the close, then fails its login there: the walk moves on to the metered route,
	// which this machine's [billing] refuses before it is forwarded
	done := p.lane([]string{"reroute", "fix-x"}, p.sealed(entry, "FAKE_RESTARTS=1", "FAKE_PEER_LOGGED_OUT=1")...)
	if done.code == 0 || !strings.Contains(done.stderr, "claude / claude-b (login check failed: box2") ||
		!strings.Contains(done.stderr, "is refused: metered = \"deny\" ([billing] in "+p.base+"/config/") ||
		p.forwardedMetered() {
		t.Fatal("each route a placed lane's reroute forwards passes this machine's [billing]", done)
	}
	if exists(p.peer + "/fix-x/.meta/lane.json") { // closed before the walk: nothing runs there unless restarted
		t.Fatal("a route started there", p.peerRecord("fix-x"))
	}
}

func TestAPlacedStartsBaseOnOriginNeedsNoBundleOfTheWorkingDirectorysClone(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // this machine in distress: box2 comes first
	// lane start runs in another clone holding main's commit that knows no origin branch: a bundle of it is refused
	other := p.base + "/other"
	gitIn(t, "init", "-q", "-b", "main", other)
	gitIn(t, "-C", other, "fetch", "-q", "--update-head-ok", p.here, "main:refs/heads/main")
	gitIn(t, "-C", other, "remote", "add", "origin", exampleOrigin)
	for _, lane := range []struct{ name, role string }{{"ob-ops", "ops"}, {"ob-wr", "writer"}} {
		done := p.laneIn(other, []string{"start", lane.name, "--role", lane.role, "--cwd", p.here, "--wt-branch",
			"feat/" + lane.name, "--base", "main"}, p.sealed()...)
		if machine, _ := placedOn(done); done.code != 0 || machine != "box2" || strings.Contains(done.stdout, "in a bundle") ||
			!exists(p.peer+"/"+lane.name+"/.meta/lane.json") {
			t.Fatal("a base on origin in --cwd travels as its commit, with no bundle of lane start's own directory", done)
		}
	}
	if left := gitOut(other, "for-each-ref", "refs/loomatic/"); left != "" {
		t.Fatal("a ref was made in the working directory's clone", left)
	}
}

func TestAPlacedWritersBundleIsNotUnpackedWhereOriginHasItsBranchAlready(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2))                                    // this machine in distress: box2 comes first
	gitIn(t, "-C", p.base+"/forge/example-repo.git", "branch", "feat/bo", "main") // origin has the branch
	gitIn(t, "-C", p.here, "checkout", "-q", "-b", "local-only")
	tip := fileCommit(t, p.here, "local.txt", "local\n", "only here")
	gitIn(t, "-C", p.here, "checkout", "-q", "main")
	done := p.writer("bo-a", "feat/bo", "--base", "local-only")
	lines := placementLine.FindAllStringSubmatch(done.stdout, -1)
	if len(lines) != 2 || lines[0][2] != "box2" || lines[1][2] != "mac" ||
		!strings.Contains(lines[1][0], "fallback: nothing was created on box2") ||
		!strings.Contains(lines[1][0], "two candidate bases") {
		t.Fatal("box2 refuses the start, which created nothing there", done)
	}
	if hasObject(p.there, tip) || strings.Contains(done.stdout+done.stderr, "received in a bundle") ||
		gitOut(p.there, "for-each-ref", "refs/loomatic/") != "" || exists(p.peer+"/bo-a/.meta/lane.json") {
		t.Fatal("a refused start unpacks no bundle there", done)
	}
}

func TestAPlacedWritersBundleIsMadeOnlyWhenASavedMachineIsAsked(t *testing.T) {
	p := newPlaced(t, placementTable)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	log := p.base + "/git-bundle.log"
	writeScript(t, p.bin+"/git", "#!/bin/sh\ncase \" $* \" in *\" bundle create \"*) echo \"$*\" >> '"+log+"' ;; esac\n"+
		"exec '"+real+"' \"$@\"\n")
	gitIn(t, "-C", p.here, "checkout", "-q", "-b", "local-only")
	tip := fileCommit(t, p.here, "local.txt", "local\n", "only here")
	gitIn(t, "-C", p.here, "checkout", "-q", "main")
	first := p.writer("bm-a", "feat/bm-a", "--base", "local-only")
	if machine, _ := placedOn(first); first.code != 0 || machine != "mac" || p.sshCalls() != 0 {
		t.Fatal("the first writer runs here by weight", first)
	}
	if bundled := fileText(log); bundled != "" {
		t.Fatal("no bundle is made for a start this machine takes first", bundled)
	}
	second := p.writer("bm-c", "feat/bm-c", "--base", "local-only")
	if machine, _ := placedOn(second); second.code != 0 || machine != "box2" || !hasObject(p.there, tip) {
		t.Fatal("the second writer goes to box2 with its bundle", second)
	}
	if made := strings.Count(fileText(log), "bundle create"); made != 1 {
		t.Fatal("its bundle is made once, before box2 is asked", fileText(log))
	}
}

// writerLocalOnly makes a commit origin lacks on branch local-only here, a base whose bundle is above a 10-byte bound.
func (p *placed) writerLocalOnly() {
	p.t.Helper()
	gitIn(p.t, "-C", p.here, "checkout", "-q", "-b", "local-only")
	fileCommit(p.t, p.here, "local.txt", "local\n", "only here")
	gitIn(p.t, "-C", p.here, "checkout", "-q", "main")
	p.constants["mux_lane.bundles.BUNDLE_MAX"] = 10
}

const tooBigBase = "--base local-only is not on origin and cannot travel in a bundle: its bundle is above the 10-byte bound"

func TestAPlacedWriterWhoseBaseCannotTravelAfterThisMachineIsSkippedAtItsCapIsRefusedWithNoPlacement(t *testing.T) {
	p := newPlaced(t, placementTable)
	// one lane here, two on box2: a tie at 1:2, this machine first in the order
	for _, lane := range []string{"cb-a", "cb-b", "cb-c"} {
		if done := p.start(lane, "feat/"+lane); done.code != 0 {
			t.Fatal(done)
		}
	}
	if here, there := exists(p.lanes+"/cb-a/.meta/lane.json"), exists(p.peer+"/cb-c/.meta/lane.json"); !here || !there {
		t.Fatal("one lane here, two on box2", here, there)
	}
	p.capHere()
	p.writerLocalOnly()
	calls := p.sshCalls()
	done := p.lane([]string{"start", "cb-w", "--role", "writer", "--cwd", p.here, "--wt-branch", "feat/cb-w", "--base",
		"local-only"}, p.sealed("FAKE_HERE_BUDGET=1")...)
	if done.code != 1 || strings.Contains(done.stdout, "PLACEMENT:") || p.placeRows("cb-w") != 0 ||
		!strings.Contains(done.stderr, "of its cap 1") ||
		!strings.Contains(done.stderr, "placement: no other machine takes cb-w (mac: at its lane cap; box2: "+tooBigBase+")") ||
		exists(p.lanes+"/cb-w/.meta/lane.json") || p.sshCalls() != calls {
		t.Fatal("this machine's cap refuses the start no saved machine can take, with no PLACEMENT record", done)
	}
}

func TestAPlacedWriterWhoseBaseCannotTravelAfterThisMachineIsSkippedInDistressNeverListsItAsSkipped(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // this machine, first in the order, in distress: box2 is asked next
	p.writerLocalOnly()
	done := p.writer("bd-a", "feat/bd-a", "--base", "local-only")
	lines := placementLine.FindAllStringSubmatch(done.stdout, -1)
	if done.code != 0 || len(lines) != 1 || lines[0][2] != "mac" || lines[0][3] != "here: "+tooBigBase ||
		lines[0][4] != "" || p.sshCalls() != 0 || !exists(p.lanes+"/bd-a/.meta/lane.json") {
		t.Fatal("the line placing it here lists no machine as skipped, this one least of all", done)
	}
	record, _ := readMap(t, p.lanes+"/bd-a/.meta/lane.json")["placement"].(map[string]any)
	if skipped, ok := record["skipped"].([]any); !ok || len(skipped) != 0 {
		t.Fatal("its PLACEMENT record lists no machine as skipped", record)
	}
}

func TestARerouteOfALaneWhosePointersPlacementIsMalformedIsRefusedWhateverItsType(t *testing.T) {
	p := newPlaced(t, placementTable)
	entry := p.meteredThere(false)
	path := p.lanes + "/fix-x/.meta/forward.json"
	kept := fileText(path)
	for _, value := range []any{map[string]any{}, "", false, []any{}, 0, nil, "box2", []any{"box2"}, 1} {
		pointer := p.pointer("fix-x")
		pointer["placement"] = value
		data, _ := json.Marshal(pointer)
		os.WriteFile(path, data, 0o644)
		done := p.lane([]string{"reroute", "fix-x"}, p.sealed(entry, "FAKE_RESTARTS=1")...)
		if done.code == 0 || !strings.Contains(done.stderr, "fix-x: its pointer's PLACEMENT record is malformed; nothing was done") ||
			p.forwardedMetered() || p.peerRecord("fix-x")["kind"] != "claude" || len(leftBehindHere(t, p.lanes)) != 0 {
			t.Fatal("a malformed placement is refused, never read as an unplaced lane's", value, done, p.peerRecord("fix-x"))
		}
		os.WriteFile(path, []byte(kept), 0o644)
	}
}
