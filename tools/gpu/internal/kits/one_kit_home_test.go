package kits

// Ported from pi-packages/pi-gpu/test/test_one_kit_home.py (#309): the GPU kits' Pi package (pi-packages/pi-gpu) and
// its loomux-job runner reach a home that installs one kit. Each kit installs into a temporary home on its own (the kit
// planner the installers mirror; ~/.local/bin/loomgpu is this test binary in that role, as the kit component
// builds it); the pi-gpu entry's filter selects the one extension (index.ts, `/gpu <provider>`), which is then loaded
// with node from that home: it offers exactly the kit's provider, reattaches a recorded, finished job through the
// runner, and starts a job through a fake `loomux-job` that really runs the job's command (so the job's environment is
// the one the runner builds: an allowlist, never an unrelated exported secret). With no backend the kit refuses. No
// network, Azure, Vast, Colab, Rex, Herdr or real launcher call: loomux, loomux-job and the launchers are fakes.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/install"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

type oneKit struct {
	component, provider string
	loaded              []string
	state               string
	stem, run, job      string
	marker, notice      string
	cli, start, own     string
}

var oneKits = []oneKit{
	{"azure-llm", "azure", []string{"gpu"}, "azure-llm", "job", "azure-llm-1-2", "azure-llm", "azure-llm",
		"azure prepare: ready", "azure-llm", "prepare", "AZURE_LLM_POLL"},
	{"vast-llm", "vast", []string{"gpu"}, "vast-llm", "job", "vast-llm-1-2", "vast-llm", "vast-llm", "vast prepare: ready",
		"vast-llm", "prepare", "VAST_LLM_POLL"},
	{"colab-llm", "colab", []string{"gpu", "candor"}, "colab-llm", "job-llm", "colab-llm-llm-1-2", "colab-llm",
		"colab-llm", "colab prepare: done", "colab-llm", "start T4", "COLAB_LLM_WAIT_MIN"},
}

const oneKitSecret = "unrelated-secret-value-4711"

// oneKitMux answers `loomux backend --json`: FAKE_MUX_BACKEND (default rex; "none" for no choice).
const oneKitMux = `#!/usr/bin/env bash
[ "$*" = "backend --json" ] || { echo "unexpected loomux $*" >&2; exit 2; }
b=${FAKE_MUX_BACKEND:-rex}
if [ "$b" = none ]; then echo '{"backend": null}'; else printf '{"backend": "%s"}\n' "$b"; fi
`

// oneKitMuxJob's `run` runs the job in the foreground (its argv, NUL-separated, in <dir>/<name>.argv); `status`
// answers from the recorded state; `stop` marks it stopped. Every call is logged as "<LOOMUX_BACKEND> <action> <name>".
const oneKitMuxJob = `#!/usr/bin/env bash
dir=${FAKE_MUX_DIR:?}; mkdir -p "$dir"
echo "${LOOMUX_BACKEND:-} $1 $2" >>"$dir/calls"
action=$1 name=$2; shift 2
case "$action" in
  run)
    while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done; shift
    printf '%s\0' "$@" >"$dir/$name.argv"
    if [ -n "${FAKE_MUX_RUN_RC:-}" ]; then echo "${FAKE_MUX_RUN_ERR:-loomux-job run: refused}" >&2; exit "$FAKE_MUX_RUN_RC"; fi
    "$@" >"$dir/$name.out" 2>&1; echo $? >"$dir/$name.rc"; echo done >"$dir/$name.state" ;;
  status)
    [ -f "$dir/$name.state" ] || { echo "loomux-job status: no job named $name (loomux-job status lists them)" >&2; exit 1; }
    printf '{"jobs": [{"name": "%s", "state": "%s"}]}\n' "$name" "$(cat "$dir/$name.state")" ;;
  stop)
    [ -f "$dir/$name.state" ] || { echo "$name: no such job"; exit 1; }
    echo stopped >"$dir/$name.state"; echo "$name: stopped (exit 143)" ;;
  *) echo "unexpected loomux-job $action" >&2; exit 2 ;;
esac
`

// oneKitLauncher is the launcher a started job runs: its whole environment, one NAME=value per line, in
// $HOME/job-env.txt.
const oneKitLauncher = `#!/usr/bin/env bash
env >"$HOME/job-env.txt"
echo "fake launcher $*"
`

// oneKitDriver loads the installed /gpu extension with a recording Pi API; `reattach` follows the recorded job,
// `start <command>` runs one, `other <provider>` asks for another provider.
const oneKitDriver = `
import { pathToFileURL } from "node:url";
const [, , index, provider, mode, ...words] = process.argv;
const hooks = new Map();
const commands = new Map();
const notices = [];
const switches = [];
const pi = {
  on: (name, handler) => hooks.set(name, handler),
  registerCommand: (name, definition) => commands.set(name, definition),
  setModel: async (model) => { switches.push(model.id); },
};
const ctx = {
  hasUI: true,
  ui: { setWidget() {}, notify: (message, level = "info") => notices.push({ message, level }), confirm: async () => mode === "start" },
  modelRegistry: { find: (provider, id) => ({ provider, id }) },
};
const kit = await import(pathToFileURL(index).href);
kit.default(pi);
const completions = kit.completions("").map(item => item.value);
const subcommands = kit.completions(` + "`${provider} `" + `).map(item => item.value);
if (mode === "start") await commands.get("gpu").handler([provider, ...words].join(" "), ctx);
else if (mode === "other") await commands.get("gpu").handler(` + "`${words[0]} status`" + `, ctx);
else await hooks.get("session_start")({}, ctx);
const deadline = Date.now() + 20000;
while (notices.length === 0 && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 50));
await hooks.get("session_shutdown")({}, ctx);
if (mode === "reattach") await commands.get("gpu").handler(` + "`${provider} log`" + `, ctx);
process.stdout.write(JSON.stringify({ commands: [...commands.keys()], hooks: [...hooks.keys()], completions, subcommands, notices, switches }) + "\n");
process.exit(0);
`

type oneKitCase struct {
	t                         *testing.T
	node, root, fakes, driver string
	path                      string
}

type oneKitNotice struct{ Message, Level string }

type oneKitOutput struct {
	Commands, Hooks, Completions, Subcommands, Switches []string
	Notices                                             []oneKitNotice
}

func newOneKit(t *testing.T) *oneKitCase {
	node := nodeBinary(t)
	root := gputest.Root(t)
	c := &oneKitCase{t: t, node: node, root: root, fakes: filepath.Join(root, "fakes"), driver: filepath.Join(root, "drive.mjs")}
	gputest.Executable(t, filepath.Join(c.fakes, "loomux"), oneKitMux)
	gputest.Executable(t, filepath.Join(c.fakes, "loomux-job"), oneKitMuxJob)
	gputest.Write(t, c.driver, oneKitDriver)
	c.path = piPath(t, c.fakes, node)
	return c
}

// install installs component alone into home as the kit component does: its files and Pi entries (the kit planner,
// no credential: VAST_API_KEY empty), and its loomgpu in ~/.local/bin.
func (c *oneKitCase) install(home, component string) {
	h := &componentHome{c.t, home, map[string]string{"HOME": home, "PATH": systemPath(), "PI_CODING_AGENT_DIR": "",
		"VAST_API_KEY": "", "COLAB_LLM_SESSION": "llm", "COLAB_BIN": ""}}
	h.install(false, component)
	installedCommand(c.t, home, "loomgpu")
}

func (c *oneKitCase) drive(home, provider, mode string, words []string, extra ...string) oneKitOutput {
	c.t.Helper()
	env := append([]string{"HOME=" + home, "PATH=" + c.path,
		"COLAB_LLM_SESSION=llm", "FAKE_MUX_DIR=" + filepath.Join(c.root, "mux", provider)}, extra...)
	argv := append([]string{c.node, c.driver, filepath.Join(home, ".pi/agent/packages/pi-gpu/index.ts"), provider, mode}, words...)
	result := gputest.Run(c.t, env, "", "", 60*time.Second, argv...)
	if result.Code != 0 {
		c.t.Fatalf("exit %d: %s", result.Code, tail(result.Stderr, 2000))
	}
	var out oneKitOutput
	if err := json.Unmarshal([]byte(result.Stdout), &out); err != nil {
		c.t.Fatalf("%v: %s", err, result.Stdout)
	}
	return out
}

func tail(text string, n int) string { return text[max(0, len(text)-n):] }

func TestOneKitEachKitAloneInstallsLoadsOnlyGPUOffersItsProviderAndReattaches(t *testing.T) {
	c := newOneKit(t)
	for _, kit := range oneKits {
		t.Run(kit.component, func(t *testing.T) {
			c.t = t
			home := mkdir(t, filepath.Join(c.root, kit.component, "home with spaces"))
			c.install(home, kit.component)
			agent := filepath.Join(home, ".pi/agent")
			// The whole pi-gpu package, its runner included, and nothing else.
			entries, _ := os.ReadDir(filepath.Join(agent, "packages"))
			if len(entries) != 1 || entries[0].Name() != "pi-gpu" {
				t.Errorf("packages %v", entries)
			}
			for _, file := range install.PackageFiles {
				if gputest.Read(t, filepath.Join(agent, "packages/pi-gpu", file)) != gputest.Read(t, gputest.Path("pi-packages/pi-gpu/"+file)) {
					t.Errorf("%s differs", file)
				}
			}
			manifest := gputest.LoadFile(t, filepath.Join(agent, "packages/pi-gpu/package.json"))
			extensions := py.Get(py.Get(manifest, "pi"), "extensions").([]any)
			if slices.Contains(extensions, any("./gpu-job.ts")) {
				t.Error("the runner is an extension")
			}
			// The one extension loads: the entry's filter (Pi's exact package-relative paths) selects it.
			var gpu []any
			for _, item := range py.List(py.Get(gputest.LoadFile(t, filepath.Join(agent, "settings.json")), "packages")) {
				if py.IsDict(item) && py.Eq(py.Get(item, "source"), "./packages/pi-gpu") {
					gpu = append(gpu, item)
				}
			}
			if !py.Eq(gpu, []any{py.NewObject("source", "./packages/pi-gpu", "extensions", []any{"index.ts"})}) {
				t.Errorf("pi-gpu entries %v", gpu)
			}
			// The kit's launcher answers for /gpu (loomgpu provider), and no other provider's code came with it.
			if !gputest.IsFile(filepath.Join(home, ".local/share", kit.component, kit.component)) {
				t.Error("the kit's launcher is missing")
			}
			if names, _ := os.ReadDir(filepath.Join(home, ".local/share")); len(names) != 1 || names[0].Name() != kit.component {
				t.Errorf(".local/share holds %v", names)
			}

			jobs := mkdir(t, filepath.Join(home, ".local/state", kit.state))
			gputest.JSON(t, filepath.Join(jobs, kit.stem+".json"), py.NewObject("run", kit.run, "job", kit.job, "backend", "herdr",
				"command", "prepare", "args", []any{"prepare"}))
			gputest.Write(t, filepath.Join(jobs, kit.stem+".log"), "preparing\n["+kit.marker+"] exit 0\n")
			out := c.drive(home, kit.provider, "reattach", nil)
			if !reflect.DeepEqual(out.Commands, kit.loaded) || !reflect.DeepEqual(out.Hooks[:2], []string{"session_start", "session_shutdown"}) {
				t.Errorf("commands %v hooks %v", out.Commands, out.Hooks)
			}
			// A one-kit home offers exactly its provider.
			if !reflect.DeepEqual(out.Completions, []string{kit.provider}) || !slices.Contains(out.Subcommands, kit.provider+" status") {
				t.Errorf("completions %v, subcommands %v", out.Completions, out.Subcommands)
			}
			// The reattached job ends through the shared runner: notice, record removed, no model switch.
			if len(out.Notices) < 2 || out.Notices[0] != (oneKitNotice{kit.notice, "info"}) || len(out.Switches) != 0 {
				t.Fatalf("notices %v switches %v", out.Notices, out.Switches)
			}
			if gputest.Exists(filepath.Join(jobs, kit.stem+".json")) {
				t.Error("the record stayed")
			}
			if out.Notices[1].Message != "preparing\n["+kit.marker+"] exit 0" {
				t.Errorf("log notice %q", out.Notices[1].Message)
			}
			// Another provider is not offered: /gpu names the installed one, and nothing runs.
			for _, other := range []string{"azure", "colab", "vast"} {
				if other == kit.provider {
					continue
				}
				refused := c.drive(home, kit.provider, "other", []string{other})
				if refused.Notices[0].Level != "error" || !strings.HasPrefix(refused.Notices[0].Message, "Usage: /gpu <"+kit.provider+"> [command]") {
					t.Errorf("other %s: %v", other, refused.Notices)
				}
			}
			if gputest.Exists(filepath.Join(c.root, "mux", kit.provider, "calls")) {
				t.Error("mux-job was called")
			}
		})
	}
}

// fakeLaunch replaces the home's installed launcher with oneKitLauncher.
func fakeLaunch(t *testing.T, home, cli string) string {
	launcher := filepath.Join(home, ".local/bin", cli)
	if err := os.Remove(launcher); err != nil {
		t.Fatal(err)
	}
	gputest.Executable(t, launcher, oneKitLauncher)
	return filepath.Join(home, "job-env.txt")
}

func readEnvDump(t *testing.T, path string) map[string]string {
	seen := map[string]string{}
	for _, line := range strings.Split(gputest.Read(t, path), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			seen[key] = value
		}
	}
	return seen
}

func TestOneKitAStartedJobSeesOnlyItsAllowlist(t *testing.T) {
	c := newOneKit(t)
	for _, kit := range oneKits {
		t.Run(kit.component, func(t *testing.T) {
			c.t = t
			home := mkdir(t, filepath.Join(c.root, kit.component+"-start", "home"))
			c.install(home, kit.component)
			dump := fakeLaunch(t, home, kit.cli)
			exported := []string{"UNRELATED_SECRET=" + oneKitSecret, "ANTHROPIC_API_KEY=" + oneKitSecret, "VAST_API_KEY=" + oneKitSecret, // gitleaks:allow (synthetic test value)
				"HF_TOKEN=" + oneKitSecret, "SSH_AUTH_SOCK=/tmp/agent.sock", kit.own + "=7", "LC_TIME=C", "FAKE_ENV_DUMP=never passed"}
			out := c.drive(home, kit.provider, "start", strings.Fields(kit.start), exported...)
			if len(out.Notices) != 1 || out.Notices[0].Level != "info" {
				t.Fatalf("notices %v", out.Notices)
			}
			seen := readEnvDump(t, dump)
			for _, key := range []string{"UNRELATED_SECRET", "ANTHROPIC_API_KEY", "VAST_API_KEY", "HF_TOKEN", "SSH_AUTH_SOCK", "FAKE_ENV_DUMP", "FAKE_MUX_DIR"} {
				if _, ok := seen[key]; ok {
					t.Errorf("%s reached the job", key)
				}
			}
			if strings.Contains(gputest.Read(t, dump), oneKitSecret) {
				t.Error("the secret reached the job")
			}
			if seen["HOME"] != home || seen[kit.own] != "7" || seen["LC_TIME"] != "C" || !strings.HasPrefix(seen["PATH"], home+"/.local/bin:") {
				t.Errorf("HOME %q %s %q LC_TIME %q PATH %q", seen["HOME"], kit.own, seen[kit.own], seen["LC_TIME"], seen["PATH"])
			}
			if kit.component == "colab-llm" && !regexp.MustCompile(`/cancel-colab-llm-llm-\d+-\d+$`).MatchString(seen["COLAB_LLM_CANCEL_FILE"]) {
				t.Errorf("cancel file %q", seen["COLAB_LLM_CANCEL_FILE"])
			}
			// The snapshot is gone; only its path is in mux-job's command, never a value of it.
			state := filepath.Join(home, ".local/state", kit.state)
			if entries, _ := os.ReadDir(filepath.Join(state, "env")); len(entries) != 0 {
				t.Errorf("snapshots left: %v", entries)
			}
			if info, err := os.Stat(filepath.Join(state, "env")); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("env dir: %v %v", info, err)
			}
			mux := filepath.Join(c.root, "mux", kit.provider)
			argv := gputest.Read(t, filepath.Join(mux, kit.job+".argv"))
			if parts := strings.Split(argv, "\x00"); len(parts) < 2 || parts[0] != "env" || parts[1] != "-i" || strings.Contains(argv, oneKitSecret) {
				t.Errorf("argv %q", parts)
			}
			if first := strings.Split(gputest.Read(t, filepath.Join(mux, "calls")), "\n")[0]; first != "rex run "+kit.job {
				t.Errorf("first call %q", first)
			}
			log := gputest.Read(t, filepath.Join(state, kit.stem+".log"))
			if !strings.Contains(log, "["+kit.marker+"] exit 0") || strings.Contains(log, oneKitSecret) {
				t.Errorf("log %q", log)
			}
			if gputest.Exists(filepath.Join(state, kit.stem+".json")) {
				t.Error("the record stayed")
			}
		})
	}
}

func TestOneKitColabPassesTheHFTokenOnlyOnItsOptIn(t *testing.T) {
	c := newOneKit(t)
	home := mkdir(t, filepath.Join(c.root, "colab-hf", "home"))
	c.install(home, "colab-llm")
	dump := fakeLaunch(t, home, "colab-llm")
	c.drive(home, "colab", "start", []string{"start", "T4"}, "HF_TOKEN="+oneKitSecret, "COLAB_LLM_USE_HF_TOKEN=1")
	if !slices.Contains(strings.Split(gputest.Read(t, dump), "\n"), "HF_TOKEN="+oneKitSecret) {
		t.Error("the opted-in token did not reach the job")
	}
}

// A kit's job runs through loomux and loomux-job, with LOOMUX_BACKEND on every call; the former mux and mux-job
// (#310, its compatibility release was v0.2.0), alone on PATH, are never run: the kit says loomux is not installed.
func TestOneKitRunsItsJobThroughLoomuxJobAndNeverTheFormerNames(t *testing.T) {
	c := newOneKit(t)
	kit := oneKits[0]
	home := mkdir(t, filepath.Join(c.root, kit.component+"-loomux", "home"))
	c.install(home, kit.component)
	fakeLaunch(t, home, kit.cli)
	out := c.drive(home, kit.provider, "start", strings.Fields(kit.start), "FAKE_MUX_BACKEND=herdr")
	if len(out.Notices) != 1 || out.Notices[0].Level != "info" {
		t.Fatalf("notices %v", out.Notices)
	}
	calls := filepath.Join(c.root, "mux", kit.provider, "calls")
	for _, call := range py.SplitLines(gputest.Read(t, calls)) {
		if !strings.HasPrefix(call, "herdr ") {
			t.Errorf("a call without LOOMUX_BACKEND: %q", call)
		}
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	for current, former := range map[string]string{"loomux": "mux", "loomux-job": "mux-job"} {
		if err := os.Rename(filepath.Join(c.fakes, current), filepath.Join(c.fakes, former)); err != nil {
			t.Fatal(err)
		}
	}
	home = mkdir(t, filepath.Join(c.root, kit.component+"-former", "home"))
	c.install(home, kit.component)
	fakeLaunch(t, home, kit.cli)
	out = c.drive(home, kit.provider, "start", strings.Fields(kit.start), "FAKE_MUX_BACKEND=herdr")
	if len(out.Notices) != 1 || out.Notices[0].Level != "error" || !strings.Contains(out.Notices[0].Message, "loomux is not installed") {
		t.Fatalf("with the former names only: notices %v", out.Notices)
	}
	if gputest.Exists(calls) {
		t.Error("the former mux-job ran")
	}
}

// #334 (v0.4.0): Pi's /gpu runs loomgpu provider only: a home whose loomgpu is missing but whose former gpu-provider
// (an earlier sync's link or Go command) is still executable has no provider interface (no GPU kit installed), and
// gpu-provider never runs.
func TestOneKitNeverFallsBackToTheFormerGpuProvider(t *testing.T) {
	c := newOneKit(t)
	kit := oneKits[0]
	home := mkdir(t, filepath.Join(c.root, kit.component+"-gpu-provider", "home"))
	c.install(home, kit.component)
	uninstalledCommand(t, home, "loomgpu")
	ran := filepath.Join(c.root, "gpu-provider-ran")
	gputest.Executable(t, filepath.Join(home, ".local/bin/gpu-provider"),
		"#!/bin/sh\necho \"$*\" >> "+shellQuote(ran)+"\nexit 1\n")
	out := c.drive(home, kit.provider, "start", strings.Fields(kit.start), "FAKE_MUX_BACKEND=herdr")
	if len(out.Notices) != 1 || out.Notices[0].Level != "error" ||
		!strings.HasPrefix(out.Notices[0].Message, "No GPU kit installed") {
		t.Errorf("notices %v", out.Notices)
	}
	if gputest.Exists(ran) {
		t.Errorf("the former gpu-provider ran: %q", gputest.Read(t, ran))
	}
}

func TestOneKitNoBackendRefusesAndStartsNothing(t *testing.T) {
	c := newOneKit(t)
	for _, kit := range oneKits {
		t.Run(kit.component, func(t *testing.T) {
			c.t = t
			home := mkdir(t, filepath.Join(c.root, kit.component+"-none", "home"))
			c.install(home, kit.component)
			state := filepath.Join(home, ".local/state", kit.state)
			out := c.drive(home, kit.provider, "start", strings.Fields(kit.start), "FAKE_MUX_BACKEND=none")
			if len(out.Notices) != 1 || out.Notices[0].Level != "error" || !strings.Contains(out.Notices[0].Message, "mux backend set rex|herdr") {
				t.Fatalf("notices %v", out.Notices)
			}
			if gputest.Exists(filepath.Join(c.root, "mux", kit.provider, "calls")) || gputest.Exists(filepath.Join(state, kit.stem+".json")) {
				t.Error("loomux-job was called or a record written")
			}
			// loomux-job's own refusal (exit 2 with the hint) reads the same, and the snapshot goes.
			out = c.drive(home, kit.provider, "start", strings.Fields(kit.start), "FAKE_MUX_RUN_RC=2",
				"FAKE_MUX_RUN_ERR=loomux-job: no backend chosen; run `loomux backend set rex|herdr`")
			if !strings.Contains(out.Notices[0].Message, "loomux backend set rex|herdr") {
				t.Errorf("notices %v", out.Notices)
			}
			if entries, _ := os.ReadDir(filepath.Join(state, "env")); len(entries) != 0 {
				t.Errorf("snapshots left: %v", entries)
			}
			if gputest.Exists(filepath.Join(state, kit.stem+".json")) {
				t.Error("a record stayed")
			}
		})
	}
}
