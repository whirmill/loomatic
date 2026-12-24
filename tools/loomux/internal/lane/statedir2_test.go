package lane

// tools/mux/tests/lane/test_lane_state_dir_and_wakes.py, part 2: the wake paths and the repository guard.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// piWaitScript is the suite's Node script: it registers pi-loomatic-core with stubbed Pi modules, runs lane_wait and
// prints the wake's customType and content and the invoked log.
const piWaitScript = `
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { pathToFileURL } from "node:url";

const aiStub = ` + "`" + `
export const Type = {
  Object: (p) => p,
  Array: (i, o) => ({ i, o }),
  Union: (xs, o) => ({ xs, o }),
  String: (o) => o,
  Number: (o) => o,
  Boolean: (o) => o,
  Optional: (x) => x,
};` + "`" + `;
const agentStub = ` + "`export const defineTool = (x) => x;`" + `;
registerHooks({
  resolve(specifier, context, next) {
    if (specifier === "@earendil-works/pi-ai") return { url: ` + "`data:text/javascript,${encodeURIComponent(aiStub)}`" + `, shortCircuit: true };
    if (specifier === "@earendil-works/pi-coding-agent") return { url: ` + "`data:text/javascript,${encodeURIComponent(agentStub)}`" + `, shortCircuit: true };
    return next(specifier, context);
  },
});

const { default: register } = await import(pathToFileURL(process.env.INDEX_TS).href);
const tools = new Map();
const sent = [];
const pi = {
  registerTool(tool) { tools.set(tool.name, tool); },
  on() {},
  events: { emit() {} },
  sendMessage(message, options) { sent.push({ message, options }); },
};
register(pi);
const laneWait = tools.get("lane_wait");
assert.ok(laneWait, "lane_wait tool not registered");
const ctx = { isIdle: () => true };
await laneWait.execute("call-1", { lane: "demo", timeout_minutes: 1 }, undefined, undefined, ctx);
const deadline = Date.now() + 10_000;
while (sent.length === 0 && Date.now() < deadline) {
  await new Promise((resolve) => setTimeout(resolve, 25));
}
assert.equal(sent.length, 1, ` + "`expected 1 wake, got ${sent.length}`" + `);
console.log(JSON.stringify({
  customType: sent[0].message.customType,
  content: sent[0].message.content,
  log: readFileSync(process.env.INVOKED_LOG, "utf8").trim(),
}));
`

func TestPiLaneWaitRunsLocalLaneAndWakesWithCustomTypeLane(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is not on PATH: the Pi lane_wait test requires Node >= 23.6")
	}
	fakeLane := "#!/bin/sh\necho \"$0 $*\" >> \"$INVOKED_LOG\"\necho \"Lane demo: RESULT: done\"\n"
	decoy := "#!/bin/sh\necho \"DECOY:$0 $*\" >> \"$INVOKED_LOG\"\nexit 99\n"
	index := gokit.RepoPath(t, "pi-packages/pi-loomatic-core/index.ts")
	run := func(home string, bins []string, log string) map[string]any {
		os.WriteFile(log, nil, 0o644)
		environ := cleanEnv(t, home, append(bins, filepath.Dir(node)), "INDEX_TS="+index, "INVOKED_LOG="+log)
		done := runProgram(t, node, []string{"--input-type=module", "-e", piWaitScript}, environ)
		result := map[string]any{}
		if done.code != 0 || json.Unmarshal([]byte(done.stdout), &result) != nil {
			t.Fatal(done)
		}
		return result
	}
	root := t.TempDir()
	home := root + "/home"
	os.MkdirAll(home+"/.local/bin", 0o755)
	writeScript(t, home+"/.local/bin/lane", fakeLane)
	writeScript(t, home+"/.local/bin/"+legacyLane, decoy)
	result := run(home, nil, root+"/invoked.log")
	if result["customType"] != "lane" || !strings.HasPrefix(result["log"].(string), home+"/.local/bin/lane") || strings.Contains(result["log"].(string), "DECOY:") {
		t.Fatal(result)
	}
	root = t.TempDir()
	home = root + "/home"
	os.MkdirAll(home+"/.local/bin", 0o755)
	os.MkdirAll(root+"/path-bin", 0o755)
	writeScript(t, home+"/.local/bin/"+legacyLane, decoy)
	writeScript(t, root+"/path-bin/lane", fakeLane)
	result = run(home, []string{root + "/path-bin"}, root+"/invoked.log")
	if result["customType"] != "lane" || strings.Contains(result["log"].(string), "DECOY:") || !strings.Contains(result["log"].(string), "wait demo") {
		t.Error(result)
	}
}

func TestProcessScanAndLaneguardArmLaneWaitWatchAndRemoteLanes(t *testing.T) {
	osTest(t, "it starts a real child process")
	for _, command := range []string{"python3 /Users/u/.local/bin/lane wait demo --foreground",
		"python3 /Users/u/.local/bin/lane watch alpha demo --foreground", "python3 /Users/u/.local/bin/lane forwarded --interface 1"} {
		if !WaitsOn(command, "demo") {
			t.Errorf("WaitsOn did not recognize an armed process: %q", command)
		}
	}
	h := newGuardHook(t)
	os.RemoveAll(h.lanes + "/fix-auth")
	writeDemoRecord(t, h.lanes, map[string]any{"pane_id": "w1:p4", "kind": "codex"}, false)
	if baseline := h.fire("w1:p4", "blocked", "", "herdr"); !strings.Contains(strings.Join(baseline, "\n"), "Lane demo is blocked") {
		t.Fatal("the baseline notice did not fire", baseline)
	}
	markers := map[string]string{".pid": "pid", ".watch": "watch", ".remote-pid": "remote-pid"}
	for _, armed := range []struct {
		suffix string
		argv   []string
	}{{".pid", []string{"lane", "wait", "demo", "--foreground"}}, {".watch", []string{"lane", "watch", "alpha", "demo", "--foreground"}},
		{".remote-pid", []string{"lane", "forwarded", "--interface", "1"}}} {
		for _, name := range markers {
			os.Remove(h.lanes + "/demo/.meta/" + name)
		}
		sleeper := exec.Command("sh", append([]string{"-c", "sleep 60; :"}, armed.argv...)...)
		if err := sleeper.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { sleeper.Process.Kill(); sleeper.Wait() })
		writeJSONFile(t, h.lanes+"/demo/.meta/"+markers[armed.suffix], map[string]any{"pid": sleeper.Process.Pid, "lane": "demo"})
		if notices := h.fire("w1:p4", "blocked", "", "herdr notification show"); len(notices) != 0 {
			t.Errorf("notified despite an armed %v: %q", armed.argv, notices)
		}
	}
}

func TestLaneguardHintsNameLaneWatchAndWait(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardHook)")
	h := newGuardHook(t)
	os.RemoveAll(h.lanes + "/fix-auth")
	writeDemoRecord(t, h.lanes, map[string]any{"pane_id": "w1:p4", "coordinator": "w1:p1", "kind": "codex"}, false)
	os.WriteFile(h.agents+"/demo", []byte("working"), 0o644)
	os.WriteFile(h.agents+"/w1:p1", []byte("idle"), 0o644)
	idle := strings.Join(h.fire("w1:p1", "idle", "", "herdr"), "\n")
	if !strings.Contains(idle, "lane watch demo") || strings.Contains(idle, legacyLane) {
		t.Fatal(idle)
	}
	os.WriteFile(h.agents+"/demo", []byte("blocked"), 0o644)
	blocked := strings.Join(h.fire("w1:p4", "blocked", "", "herdr"), "\n")
	if !strings.Contains(blocked, "lane wait demo") || strings.Contains(blocked, legacyLane) {
		t.Error(blocked)
	}
}

// repoGuardAllowlist is the Python test's REPO_GUARD_ALLOWLIST, its Go paths (the Python files it named went with
// the switchover, #310).
var repoGuardAllowlist = map[string]bool{
	"docs/cleanup.md": true, "tools/loomux/internal/heavy/only_test.go": true,
	"tools/loomux/cmd/loomux/neutral_test.go": true, "tools/loomux/cmd/loomux/neutral_jobs_test.go": true,
}

// legacyName is the Python test's LEGACY_LANE_RE (Go's regexp has no lookahead: the excluded continuations are
// checked by hand): the retired lane, heavy, service, job and call names, the plugin's kept names excepted.
func legacyName(text string) bool {
	plain := []string{legacyLaneEnv, "state/" + legacyLane, legacyHeavy, legacyHeavyEnv, "/tmp/" + legacyHeavy, "HERDR" + "_JOB_",
		"HERDR" + "_CALL_S"}
	for _, name := range plain {
		if strings.Contains(text, name) {
			return true
		}
	}
	excepted := []struct{ name, unless string }{{legacyLane, "-wait"}, {"herdr" + "_lane", "guard"}, {"HERDR" + "_SERVICE_", "BIN"}}
	for _, rule := range excepted {
		for at := 0; ; {
			index := strings.Index(text[at:], rule.name)
			if index < 0 {
				break
			}
			rest := text[at+index+len(rule.name):]
			allowed := strings.HasPrefix(rest, rule.unless)
			if allowed && rule.unless == "BIN" { // BIN\b: a word boundary after it
				after := strings.TrimPrefix(rest, "BIN")
				allowed = after == "" || !isWordByte(after[0])
			}
			if !allowed {
				return true
			}
			at += index + len(rule.name)
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b >= 0x80
}

func TestNoLegacyHerdrLaneNamesInTrackedFiles(t *testing.T) {
	osTest(t, "it starts a real child process")
	repo := gokit.RepoPath(t, ".")
	listed, err := exec.Command("git", "-C", repo, "ls-files", "-z").Output()
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	for _, rel := range strings.Split(string(listed), "\x00") {
		if rel == "" || repoGuardAllowlist[rel] {
			continue
		}
		if legacyName(rel) {
			bad = append(bad, rel)
		}
		path := filepath.Join(repo, rel)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil || !utf8Valid(string(data)) {
			continue
		}
		for number, line := range strings.Split(string(data), "\n") {
			if legacyName(line) {
				bad = append(bad, rel+":"+strconv.Itoa(number+1)+": "+cut(strings.TrimSpace(line), 120))
			}
		}
	}
	if len(bad) > 0 {
		t.Errorf("legacy herdr names remain in tracked files (%d):\n%s", len(bad), strings.Join(bad[:min(len(bad), 50)], "\n"))
	}
}
