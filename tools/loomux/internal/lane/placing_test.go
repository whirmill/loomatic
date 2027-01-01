package lane

// Placement (#407, PR 3): review and ops lanes spread over this machine and box2 by weight, the brake, --arch and the
// missing-secrets guard, on the Herdr forwarding fixture (box2 with its own home, so its own ~/Sources and health) and
// on a Rex host. Every run seals Git: SOURCES_ROOT= (each side's ~/Sources) and GIT_ALLOW_PROTOCOL=file.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

type placed struct {
	*forward
	here, there string // the clones of example-repo here and on box2
}

const placementTable = "backend = \"herdr\"\n[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = 1\n" +
	"[placement.machines.box2]\nweight = 2\n"

// opsRoles routes ops (read) and writer lanes to Claude.
const opsRoles = "[roles.ops]\nclass = \"read\"\nkind = \"claude\"\n\n[roles.writer]\nclass = \"write\"\nkind = \"claude\"\n"

// healthy is a health file: arch, the 1-minute load on 10 cores, macOS's memory pressure level.
func healthJSON(arch string, load float64, pressure int) string {
	data, _ := json.Marshal(map[string]any{"os": "darwin", "arch": arch, "cores": 10, "load1": load, "memory_pressure": pressure})
	return string(data)
}

func newPlaced(t *testing.T, table string) *placed {
	f := newForward(t)
	writeScript(t, f.bin+"/wt", fakeWT)
	forge(t, f.base, f.base+"/home", f.peerHome)
	p := &placed{forward: f, here: f.base + "/home/Sources/example-user/example-repo",
		there: f.peerHome + "/Sources/example-user/example-repo"}
	for _, path := range []string{p.here, p.there} {
		gitIn(t, "clone", "-q", f.base+"/forge/example-repo.git", path)
		gitIn(t, "-C", path, "remote", "set-url", "origin", exampleOrigin)
		os.WriteFile(path+"/.git/info/exclude", []byte(".env\n.env.local\n"), 0o644)
	}
	os.WriteFile(p.here+"/.env", []byte("SECRET=never-travels\n"), 0o600)
	os.WriteFile(p.there+"/.env", []byte("SECRET=its-own\n"), 0o600)
	os.MkdirAll(f.base+"/config/loomux", 0o755)
	os.WriteFile(f.base+"/config/loomux/config.toml", []byte(table), 0o644)
	os.WriteFile(f.base+"/config/loomux/routing.toml", []byte(opsRoles), 0o644)
	p.health(false, healthJSON("arm64", 1, 1))
	p.health(true, healthJSON("amd64", 1, 1))
	f.constants["mux_lane.placing.HEALTH"] = "health.json"
	return p
}

// health writes this machine's (or box2's) health file.
func (p *placed) health(there bool, text string) {
	home := p.base + "/home"
	if there {
		home = p.peerHome
	}
	os.WriteFile(home+"/health.json", []byte(text), 0o644)
}

// start starts an ops lane on branch in the clone here.
func (p *placed) start(lane, branch string, flags ...string) laneRun {
	p.t.Helper()
	args := append([]string{"start", lane, "--role", "ops", "--cwd", p.here, "--wt-branch", branch}, flags...)
	return p.lane(args, p.sealed()...)
}

// sealed is every placement run's environment: Git sealed, the wt fake's directory, the lanes here counted live.
func (p *placed) sealed(extra ...string) []string {
	return append([]string{"SOURCES_ROOT=", "GIT_ALLOW_PROTOCOL=file", "FAKE_WT_DIR=" + p.base, "FAKE_LOCAL_ALSO=w1:p2"},
		extra...)
}

var placementLine = regexp.MustCompile(`(?m)^PLACEMENT: (\S+) on (\S+) \((.*?)\)(; skipped (.*))?$`)

// placedOn is the machine the run's PLACEMENT line names, and the line ("" for none).
func placedOn(run laneRun) (string, string) {
	found := placementLine.FindStringSubmatch(run.stdout)
	if found == nil {
		return "", ""
	}
	return found[2], found[0]
}

func (p *placed) sshCalls() int { return strings.Count(fileText(p.calls), "ssh me@box") }

func TestPlacementSplitsOpsLanesByWeightFirstHereThenBox2(t *testing.T) {
	p := newPlaced(t, placementTable)
	var machines []string
	for index, lane := range []string{"pl-a", "pl-b", "pl-c", "pl-d", "pl-e"} {
		before := p.sshCalls()
		done := p.start(lane, "feat/"+lane)
		machine, line := placedOn(done)
		if done.code != 0 || machine == "" {
			t.Fatal(lane, done)
		}
		machines = append(machines, machine)
		t.Log(lane, line)
		if machine == "mac" {
			if p.sshCalls() != before {
				t.Fatal("a lane placed here first and healthy asks no other machine", lane, fileText(p.calls))
			}
			if record := readMap(t, p.lanes+"/"+lane+"/.meta/lane.json"); record["placement"] == nil {
				t.Fatal("the record keeps its PLACEMENT", record)
			}
			continue
		}
		pointer := p.pointer(lane)
		placement, _ := pointer["placement"].(map[string]any)
		if placement["machine"] != "box2" || pointer["origin"] != "github.com/example-user/example-repo" ||
			pointer["branch"] != "feat/"+lane {
			t.Fatal(index, line, pointer)
		}
		if record := p.peerRecord(lane); !strings.HasPrefix(record["cwd"].(string), p.base+"/wt-feat-") {
			t.Fatal("the worktree is made from box2's clone", record)
		}
		if !strings.Contains(fileText(p.calls), "wt -C "+p.there+" switch --create feat/"+lane) {
			t.Fatal("not in box2's clone", fileText(p.calls))
		}
	}
	if strings.Join(machines, ",") != "mac,box2,box2,mac,box2" {
		t.Fatal("weights 1:2 split 2+3 at five, the first here", machines)
	}
	rows := 0
	for _, line := range strings.Split(fileText(p.state+"/lane/events.jsonl"), "\n") {
		if strings.Contains(line, `"ev":"place"`) {
			rows++
		}
	}
	if rows != 5 {
		t.Fatal("every PLACEMENT is in the usage log", fileText(p.state+"/lane/events.jsonl"))
	}
}

func TestAStartPlacementNeverMovesStaysHereWithoutSSH(t *testing.T) {
	p := newPlaced(t, placementTable)
	gitIn(t, "-C", p.here, "branch", "feat/mine")
	cases := []struct {
		lane  string
		flags []string
		why   string
	}{
		{"st-local", []string{"--local"}, "here: --local"},
		{"st-branch", nil, "here: branch feat/mine is here"},
		{"st-ws", []string{"--workspace", "w9"}, "here: --workspace"},
	}
	for _, item := range cases {
		branch := "feat/" + item.lane
		if item.lane == "st-branch" {
			branch = "feat/mine"
		}
		done := p.start(item.lane, branch, item.flags...)
		machine, line := placedOn(done)
		if done.code != 0 || machine != "mac" || !strings.Contains(line, item.why) {
			t.Fatal(item, done)
		}
	}
	// writers are placed too (#407, PR 4 part B): one of a branch that is here stays here
	gitIn(t, "-C", p.here, "branch", "feat/w")
	writer := p.lane([]string{"start", "st-writer", "--role", "writer", "--cwd", p.here, "--wt-branch", "feat/w"},
		p.sealed()...)
	if machine, line := placedOn(writer); writer.code != 0 || machine != "mac" ||
		!strings.Contains(line, "here: branch feat/w is here") {
		t.Fatal(writer)
	}
	noRole := p.lane([]string{"start", "st-norole", "--kind", "claude", "--cwd", p.here, "--wt-branch", "feat/nr"},
		p.sealed()...)
	if machine, line := placedOn(noRole); noRole.code != 0 || machine != "mac" ||
		!strings.Contains(line, "here: no role: review, read and write classes are placed") {
		t.Fatal(noRole)
	}
	noBranch := p.lane([]string{"start", "st-plain", "--role", "ops", "--cwd", p.here}, p.sealed()...)
	if machine, line := placedOn(noBranch); noBranch.code != 0 || machine != "mac" || !strings.Contains(line, "no --wt-branch") {
		t.Fatal(noBranch)
	}
	if p.sshCalls() != 0 {
		t.Fatal("a start that stays here makes no SSH call", fileText(p.calls))
	}
	// no table: as before, no PLACEMENT line and no SSH
	os.WriteFile(p.base+"/config/loomux/config.toml", []byte("backend = \"herdr\"\n"), 0o644)
	off := p.start("st-off", "feat/off")
	if machine, _ := placedOn(off); off.code != 0 || machine != "" || p.sshCalls() != 0 {
		t.Fatal(off)
	}
}

func TestTheBrakeSkipsAMachineInDistressAndAllInDistressTakeTheWeightedOrder(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // memory pressure warning here
	first := p.start("br-a", "feat/br-a")
	if machine, line := placedOn(first); first.code != 0 || machine != "box2" ||
		!strings.Contains(line, "skipped mac (memory pressure warning)") {
		t.Fatal(first)
	}
	p.health(true, healthJSON("amd64", 16, 1)) // load 1.6 per core there
	both := p.start("br-b", "feat/br-b")
	if machine, line := placedOn(both); both.code != 0 || machine != "mac" ||
		!strings.Contains(line, "all in distress: the weighted order decides") ||
		!strings.Contains(line, "box2 (load 1.60 per core > 1.5)") {
		t.Fatal(both)
	}
}

func TestArchUsesOnlyThatArchitectureAndIsRefusedWhenNoneIs(t *testing.T) {
	p := newPlaced(t, placementTable)
	first := p.start("ar-a", "feat/ar-a", "--arch", "x86_64")
	if machine, _ := placedOn(first); first.code != 0 || machine != "box2" {
		t.Fatal("--arch amd64 skips this arm64 machine even for the first lane", first)
	}
	if here := p.start("ar-b", "feat/ar-b", "--arch", "aarch64"); here.code != 0 {
		t.Fatal(here)
	} else if machine, _ := placedOn(here); machine != "mac" {
		t.Fatal(here)
	}
	if bad := p.start("ar-c", "feat/ar-c", "--arch", "riscv64"); bad.code != 2 || !strings.Contains(bad.stderr, "--arch 'riscv64' is not one of amd64, arm64") {
		t.Fatal(bad)
	}
	local := p.start("ar-d", "feat/ar-d", "--arch", "amd64", "--local")
	if local.code != 1 || !strings.Contains(local.stderr, "--arch amd64: ar-d runs on this machine (--local), which is arm64: never "+
		"emulated; nothing was started") || exists(p.lanes+"/ar-d/.meta/lane.json") {
		t.Fatal(local)
	}
	p.health(true, healthJSON("arm64", 1, 1))
	none := p.start("ar-e", "feat/ar-e", "--arch", "amd64")
	if none.code != 1 || !strings.Contains(none.stderr, "--arch amd64: no machine of that architecture is available") ||
		!strings.Contains(none.stderr, "box2: not amd64 (arm64)") || exists(p.lanes+"/ar-e/.meta/lane.json") ||
		exists(p.lanes+"/ar-e/.meta/forward.json") {
		t.Fatal(none)
	}
	pinned := p.lane([]string{"start", "ar-f", "--kind", "claude", "--cwd", p.there, "--machine", "box2", "--arch", "amd64"},
		p.sealed()...)
	if pinned.code == 0 || !strings.Contains(pinned.stderr, "--arch amd64: ar-f runs on this machine (a start forwarded here), "+
		"which is arm64") || exists(p.peer+"/ar-f/.meta/lane.json") {
		t.Fatal("the target refuses another architecture", pinned)
	}
	os.WriteFile(p.base+"/config/loomux/config.toml", []byte(placementTable+"arch = \"arm64\"\n"), 0o644)
	conflict := p.lane([]string{"start", "ar-g", "--kind", "claude", "--cwd", p.there, "--machine", "box2", "--arch", "amd64"}, p.sealed()...)
	if conflict.code != 1 || !strings.Contains(conflict.stderr, "--arch amd64 conflicts with --machine box2, which [placement] says is arm64") {
		t.Fatal(conflict)
	}
}

func TestMissingSecretFilesKeepTheStartHereAndStatusCountsThem(t *testing.T) {
	p := newPlaced(t, placementTable)
	os.Remove(p.there + "/.env")
	os.WriteFile(p.here+"/.env.local", []byte("TOKEN=also-never\n"), 0o600)
	os.WriteFile(p.there+"/.env.local", []byte("TOKEN=there\n"), 0o600)
	if first := p.start("se-a", "feat/se-a"); first.code != 0 {
		t.Fatal(first)
	}
	held := p.start("se-b", "feat/se-b")
	if machine, line := placedOn(held); held.code != 0 || machine != "mac" ||
		!strings.Contains(line, "skipped box2 (missing secret files: .env)") {
		t.Fatal(held)
	}
	if exists(p.peer+"/se-b/.meta/lane.json") || exists(p.lanes+"/se-b/.meta/forward.json") {
		t.Fatal("nothing started there")
	}
	status := p.lane([]string{"status"}, p.sealed()...)
	if !strings.Contains(status.stdout+status.stderr, "placement: starts held here for missing secret files (repository role "+
		"count, from the usage log): github.com/example-user/example-repo ops 1") {
		t.Fatal(status)
	}
	os.WriteFile(p.there+"/.env", []byte("SECRET=its-own\n"), 0o600)
	if moved := p.start("se-c", "feat/se-c"); moved.code != 0 {
		t.Fatal(moved)
	} else if machine, _ := placedOn(moved); machine != "box2" {
		t.Fatal("present by name is enough: values are never compared", moved)
	}
	everything := fileText(p.calls) + fileText(p.state+"/lane/events.jsonl") + held.stdout + held.stderr + status.stdout + status.stderr
	for _, value := range []string{"never-travels", "also-never", "its-own", "TOKEN=there"} {
		if strings.Contains(everything, value) {
			t.Fatal("a value of a .env file was read out", value)
		}
	}
	if !exists(p.here+"/.env") || exists(p.base+"/wt-feat-se-c/.env") {
		t.Fatal("placement copies no .env file")
	}
}

func TestAPlacedStartThatCreatedNothingThereStartsHere(t *testing.T) {
	p := newPlaced(t, placementTable)
	if first := p.start("fb-a", "feat/fb-a"); first.code != 0 {
		t.Fatal(first)
	}
	// box2's login answers "logged out": refused there before anything is made, so the start runs here on route 1,
	// never on a later route there
	done := p.lane([]string{"start", "fb-b", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/fb-b"},
		p.sealed("FAKE_PEER_LOGGED_OUT=1")...)
	lines := placementLine.FindAllStringSubmatch(done.stdout, -1)
	if done.code != 0 || len(lines) != 2 || lines[0][2] != "box2" || lines[1][2] != "mac" ||
		!strings.Contains(lines[1][0], "fallback: nothing was created on box2") {
		t.Fatal(done)
	}
	if exists(p.lanes+"/fb-b/.meta/forward.json") || exists(p.lanes+"/fb-b/.meta/forward-pending.json") ||
		!exists(p.lanes+"/fb-b/.meta/lane.json") || exists(p.peer+"/fb-b/.meta/lane.json") {
		t.Fatal("it runs here, nothing is left there")
	}
}

func TestPlacementSendsAStartToTheMachineHoldingItsBranch(t *testing.T) {
	p := newPlaced(t, placementTable)
	pending := p.lanes + "/hold-a/.meta/forward-pending.json"
	os.MkdirAll(filepath.Dir(pending), 0o755)
	writeJSONFile(t, pending, map[string]any{"machine": "box2", "nonce": "n1", "branch": "feat/held", "cwd": p.there,
		"origin": "github.com/example-user/example-repo", "pending": nowSeconds()})
	refused := p.start("hold-b", "feat/held")
	if machine, line := placedOn(refused); refused.code == 0 || machine != "box2" ||
		!strings.Contains(line, "holds branch feat/held: the unconfirmed start of hold-a") ||
		!strings.Contains(refused.stderr, "is held by the unconfirmed start of hold-a (its pending pointer): one writer per branch") ||
		exists(p.lanes+"/hold-b/.meta/lane.json") {
		t.Fatal("the holder's machine takes it, and refuses a second start there", refused)
	}
}

func TestConcurrentPlacedStartsSplitLikeSequentialOnes(t *testing.T) {
	p := newPlaced(t, placementTable)
	answers := parallel([]string{"cc-a", "cc-b", "cc-c"}, func(lane string) laneRun { return p.start(lane, "feat/"+lane) })
	count := map[string]int{}
	for lane, run := range answers {
		machine, _ := placedOn(run)
		if run.code != 0 || machine == "" {
			t.Fatal(lane, run)
		}
		count[machine]++
	}
	if count["mac"] != 1 || count["box2"] != 2 {
		t.Fatal("three lanes at 1:2 split 1+2", count, answers)
	}
}

// newPlacedRex is a Rex coordinator here and the Rex host box2, each with its clone of example-repo (here: this
// one's) and the placement table; env: every placement run's environment.
func newPlacedRex(t *testing.T) (r *remoteRex, here string, env []string) {
	r = newForwardedRex(t)
	peerSources, localSources := r.tmp+"/peer-src", r.tmp+"/local-src"
	writeScript(t, r.bin+"/zsh", strings.Replace(rexHostZsh, "FAKE_ON_PEER=1", "FAKE_ON_PEER=1 SOURCES_ROOT=\"$FAKE_PEER_SOURCES\"", 1))
	writeScript(t, r.bin+"/wt", fakeWT)
	forge(t, r.tmp, r.home)
	here, there := localSources+"/example-user/example-repo", peerSources+"/example-user/example-repo"
	for _, path := range []string{here, there} {
		gitIn(t, "clone", "-q", r.tmp+"/forge/example-repo.git", path)
		gitIn(t, "-C", path, "remote", "set-url", "origin", exampleOrigin)
		os.WriteFile(path+"/.git/info/exclude", []byte(".env\n"), 0o644)
		os.WriteFile(path+"/.env", []byte("A=1\n"), 0o600)
	}
	os.WriteFile(r.configHome+"/loomux/config.toml", []byte(strings.Replace(placementTable, "herdr", "rex", 1)), 0o644)
	os.WriteFile(r.configHome+"/loomux/routing.toml", []byte(opsRoles), 0o644)
	os.WriteFile(r.home+"/health.json", []byte(healthJSON(runtimeArch(), 0.1, 1)), 0o644)
	r.constants["mux_lane.placing.HEALTH"] = "health.json"
	env = []string{"SOURCES_ROOT=" + localSources, "FAKE_PEER_SOURCES=" + peerSources, "GIT_ALLOW_PROTOCOL=file",
		"FAKE_WT_DIR=" + r.tmp}
	return r, here, env
}

func TestARexHostTakesThePlacedLaneFromItsOwnClone(t *testing.T) {
	r, here, env := newPlacedRex(t)
	first := r.lane([]string{"start", "rx-a", "--role", "ops", "--cwd", here, "--wt-branch", "feat/rx-a"}, env...)
	if machine, _ := placedOn(first); first.code != 0 || machine != "mac" || strings.Contains(fileText(r.sshLog), "ssh ") {
		t.Fatal("the first lane runs here with no SSH", first, fileText(r.sshLog))
	}
	second := r.lane([]string{"start", "rx-b", "--role", "ops", "--cwd", here, "--wt-branch", "feat/rx-b"}, env...)
	if machine, _ := placedOn(second); second.code != 0 || machine != "box2" || !strings.Contains(second.stdout, "forwarded to box2 (Rex)") {
		t.Fatal(second)
	}
	record := readMap(t, r.peerLanes+"/rx-b/.meta/lane.json")
	pointer := readMap(t, r.lanes+"/rx-b/.meta/forward.json")
	if record["backend"] != "rex" || record["cwd"] != r.tmp+"/wt-feat-rx-b" || pointer["placement"] == nil ||
		!strings.Contains(fileText(r.log)+fileText(r.peerLog)+fileText(r.sshLog), "lane forwarded --interface "+strconv.Itoa(ClassInterface)) {
		t.Fatal(record, pointer)
	}
}

func TestAPlacedStartChecksThisMachinesBillingBeforeAnythingIsForwarded(t *testing.T) {
	p := newPlaced(t, placementTable)
	peerConfig := p.base + "/peer-config"
	os.MkdirAll(peerConfig+"/loomux", 0o755)
	os.WriteFile(peerConfig+"/loomux/config.toml", []byte("backend = \"herdr\"\n"), 0o644)
	metered := "[roles.ops]\nclass = \"read\"\nkind = \"pi\"\nmodel = \"openrouter/vendor-x/model-y\"\n"
	os.WriteFile(peerConfig+"/loomux/routing.toml", []byte("[billing]\nmetered = \"allow\"\n\n"+metered), 0o644)
	os.WriteFile(p.base+"/config/loomux/routing.toml", []byte("[billing]\nmetered = \"deny\"\n\n"+metered), 0o644)
	p.health(false, healthJSON("arm64", 1, 2)) // this machine in distress: box2 comes first
	done := p.lane([]string{"start", "bl-b", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/bl-b"},
		p.sealed("FAKE_PEER_CONFIG="+peerConfig)...)
	if machine, _ := placedOn(done); done.code == 0 || machine != "box2" || !strings.Contains(done.stderr, "metered") ||
		exists(p.peer+"/bl-b/.meta/lane.json") || exists(p.lanes+"/bl-b/.meta/forward.json") ||
		strings.Contains(fileText(p.calls), "lane forwarded --interface 3' start") {
		t.Fatal("placement never loosens this machine's [billing]", done)
	}
	for _, argv := range p.sshArgvs() {
		if strings.Contains(strings.Join(argv, " "), "start bl-b") {
			t.Fatal("forwarded", argv)
		}
	}
}

// runtimeArch is this machine's Go architecture (the Rex host shares this machine's health file).
func runtimeArch() string { return runtime.GOARCH }

func TestABaseOnlyHereStaysHereAndABaseOnOriginTravelsAsItsCommit(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // this machine in distress: box2 comes first
	gitIn(t, "-C", p.here, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "only here")
	gitIn(t, "-C", p.here, "branch", "local-only")
	gitIn(t, "-C", p.here, "reset", "-q", "--hard", "origin/main")
	here := p.start("bs-a", "feat/bs-a", "--base", "local-only")
	if machine, line := placedOn(here); here.code != 0 || machine != "mac" ||
		!strings.Contains(line, "here: --base local-only is not on origin") || p.sshCalls() != 0 {
		t.Fatal("a review or ops lane's commit only here stays here (a writer's travels in a bundle)", here)
	}
	tip, err := gitOutput(p.here, "rev-parse", "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, "-C", p.here, "branch", "on-origin", "origin/main")
	there := p.start("bs-b", "feat/bs-b", "--base", "on-origin")
	if machine, _ := placedOn(there); there.code != 0 || machine != "box2" {
		t.Fatal(there)
	}
	for _, argv := range p.sshArgvs() {
		if joined := strings.Join(argv, " "); strings.Contains(joined, "bs-b") && strings.Contains(joined, "on-origin") {
			t.Fatal("a ref here never travels by name", joined)
		}
	}
	if !strings.Contains(fileText(p.calls), "wt -C "+p.there+" switch --create feat/bs-b --base "+tip) {
		t.Fatal("the base travels as its commit", fileText(p.calls))
	}
	origin := p.start("bs-c", "feat/bs-c", "--base", "origin/main")
	if machine, _ := placedOn(origin); origin.code != 0 || machine != "box2" ||
		!strings.Contains(fileText(p.calls), "wt -C "+p.there+" switch --create feat/bs-c --base origin/main") {
		t.Fatal("origin/<ref> is fetched there", origin)
	}
}
