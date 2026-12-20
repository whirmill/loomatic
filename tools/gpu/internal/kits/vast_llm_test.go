package kits

// The port of tools/gpu/tests/test_vast_llm.py: hermetic vast-llm checks with fake vastai/ssh/scp and a temporary
// HOME; no network, credentials or paid resources.

import (
	"encoding/json"
	"fmt"
	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/install"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/serving"
	"github.com/whirmill/loomatic/tools/gpu/internal/vast"
)

var (
	vastKit     = gputest.Path("tools/gpu/providers/vast")
	vastCatalog = gputest.Path("tools/gpu/catalog/catalog.json")
)

// fp8 is the profile with orchestrator and lane Pi aliases.
const fp8 = "qwen4-heretic-fp8-1m-1xpro6000"

const fakeVastai = `#!/usr/bin/env bash
# Logs every call; answers from $FAKE/responses/<subcommand>.json.
printf '%s\n' "$*" >> "$FAKE/vastai.log"
case "$1 $2" in
  "search offers") cat "$FAKE/responses/offers.json" ;;
  "create instance")
    if [ -n "${FAKE_CREATE_FAIL:-}" ]; then echo "${FAKE_CREATE_ERR:-Read timed out}" >&2; exit 1; fi
    cat "$FAKE/responses/create.json" ;;
  "show instance") cat "$FAKE/responses/instance.json" ;;
  "show instances")
    if [ -n "${FAKE_SHOW_INSTANCES_FAIL:-}" ]; then echo "API unreachable" >&2; exit 1; fi
    if [ -n "${FAKE_SHOW_INSTANCES_RAW:-}" ]; then printf '%s\n' "$FAKE_SHOW_INSTANCES_RAW"; exit 0; fi
    cat "$FAKE/responses/instances.json" ;;
  "destroy instance")
    if [ -n "${FAKE_DESTROY_FAIL:-}" ]; then echo "destroy API error" >&2; exit 1; fi
    echo '{"success": true}' ;;
  "attach ssh"*) echo '{"success": true}' ;;
  "ssh-url "*) echo 'ssh://root@ssh9.vast.example:41234' ;;
  *) echo "unexpected vastai call: $*" >&2; exit 9 ;;
esac
`

const fakeVastSSH = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/ssh.log"
case "$*" in
  *"bash /workspace/vast-llm/arm-guard.sh"*)
    # supervisorctl reports errors on stdout (first real run: no supervisord in SSH launch mode)
    if [ -n "${FAKE_ARM_FAIL:-}" ]; then echo "unix:///var/run/supervisor.sock no such file"; exit 7; fi ;;
  *probe.sh*) cat "$FAKE/responses/probe.txt" ;;
  *"guard.py"*"--status"*) exit "${FAKE_GUARD_RC:-0}" ;;
  *"v1/chat/completions"*) echo "200 11.234" ;;
  *"status vast_llm"*)  # one line of responses/sv-status.txt per call, the last one repeated
    if [ -f "$FAKE/responses/sv-status.txt" ]; then
      n=$(( $(cat "$FAKE/sv-calls" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$FAKE/sv-calls"
      total=$(wc -l < "$FAKE/responses/sv-status.txt")
      sed -n "$(( n < total ? n : total ))p" "$FAKE/responses/sv-status.txt"
    fi ;;
  *nvidia-smi*) cat "$FAKE/responses/snapshot.txt" 2>/dev/null || exit 255 ;;
  *"-f"*"-L"*)
    if [ -n "${FAKE_TUNNEL_STDERR:-}" ]; then echo "$FAKE_TUNNEL_STDERR" >&2; fi ;;
esac
exit 0
`

const fakeVastSCP = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/scp.log"
mkdir -p "$FAKE/pushed"
for arg in "$@"; do [ -f "$arg" ] && cp "$arg" "$FAKE/pushed/"; done
exit 0
`

const probeReady = "build=done\ndownload=done\nmodel_bytes=199707322304\nserver=ready\nguard=RUNNING\n"

// vastCase is the Python suite's KitTestCase: a temporary HOME, fake vastai/ssh/scp and helpers.
type vastCase struct {
	t                *testing.T
	root, home, fake string
	port             int
	env              []string
}

func newVast(t *testing.T) *vastCase {
	t.Helper()
	before := pycacheSnapshot(t)
	t.Cleanup(func() { checkNoBytecode(t, before) })
	root := gputest.Root(t)
	c := &vastCase{t: t, root: root, home: mkdir(t, filepath.Join(root, "home with spaces")), fake: filepath.Join(root, "fake")}
	mkdir(t, filepath.Join(c.fake, "responses"))
	python := shimDir(t, root)
	for name, body := range map[string]string{"vastai": fakeVastai, "ssh": fakeVastSSH, "scp": fakeVastSCP} {
		gputest.Executable(t, filepath.Join(c.fake, name), body)
	}
	c.respond("offers.json", `[{"id": 4242, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.5, `+
		`"inet_down": 2000, "reliability": 0.995, "cuda_max_good": 12.8, "geolocation": "US"}]`)
	c.respond("create.json", `{"success": true, "new_contract": 777}`)
	c.respond("instance.json", `{"id": 777, "actual_status": "running", "dph_total": 5.5}`)
	c.respond("instances.json", `[]`)
	gputest.Write(t, filepath.Join(c.fake, "responses/probe.txt"), probeReady)
	c.port = closedPort(t) // the tunnel's port: nothing listens until a test serves on its own
	c.env = []string{"HOME=" + c.home, "PATH=" + python + ":" + systemPath(), "FAKE=" + c.fake,
		"VAST_LLM_VASTAI=" + filepath.Join(c.fake, "vastai"), "VAST_LLM_SSH=" + filepath.Join(c.fake, "ssh"),
		"VAST_LLM_SCP=" + filepath.Join(c.fake, "scp"), "VAST_LLM_POLL=0", "VAST_LLM_PORT=" + strconv.Itoa(c.port)}
	return c
}

func (c *vastCase) respond(name, value string) {
	gputest.Write(c.t, filepath.Join(c.fake, "responses", name), value)
}

func (c *vastCase) run(args ...string) gputest.Result {
	c.t.Helper()
	return runLauncher(c.t, c.env, "", append([]string{filepath.Join(vastKit, "vast-llm")}, args...)...)
}

func (c *vastCase) runInput(stdin string, args ...string) gputest.Result {
	c.t.Helper()
	return runLauncher(c.t, c.env, stdin, append([]string{filepath.Join(vastKit, "vast-llm")}, args...)...)
}

func (c *vastCase) log(name string) string { return gputest.Read(c.t, filepath.Join(c.fake, name)) }

func (c *vastCase) state() map[string]string {
	return stateFile(c.t, filepath.Join(c.home, ".local/state/vast-llm/instance"))
}

func (c *vastCase) initKey() {
	c.t.Helper()
	ok(c.t, c.run("init-key"))
}

// vastLoad is vast_profiles.load(path[, catalog]).
func vastLoad(path string, catalog ...string) py.Object {
	if len(catalog) == 0 {
		catalog = []string{vastCatalog}
	}
	return serving.Load(path, catalog[0])
}

// vastDefault is vast_profiles.load(): the checkout's profiles.
func vastDefault() py.Object { return vast.Load(map[string]string{}, vast.KitPaths(vastKit)) }

func vastEnv(doc py.Object, name string, environ ...string) serving.Env {
	return serving.ProfileEnv(doc, name, kit.Deps{Environ: environ}.Env())
}

func readProfiles(t *testing.T) string {
	return gputest.Read(t, filepath.Join(vastKit, "profiles.json"))
}

// --- profiles -------------------------------------------------------------------------------

func TestVastRepositoryProfilesAreValidAndConsistent(t *testing.T) {
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	for _, name := range at(doc, "profiles").Keys() {
		env := vastEnv(doc, name)
		manifest := serving.Manifest(doc, name)
		var total int64
		var paths []string
		for _, item := range list(manifest, "files") {
			total += py.Int(py.Get(item, "bytes"))
			paths = append(paths, py.Str(py.Get(item, "path")))
		}
		if py.Int(env.Get("MODEL_BYTES")) != total {
			t.Errorf("%s: MODEL_BYTES %s, files %d", name, env.Get("MODEL_BYTES"), total)
		}
		if !slices.Contains(paths, env.Get("MODEL_ENTRY")) {
			t.Errorf("%s: entry %s not among %v", name, env.Get("MODEL_ENTRY"), paths)
		}
		if py.Int(env.Get("CTX"))%py.Int(env.Get("SLOTS")) != 0 {
			t.Errorf("%s: CTX %s not a multiple of SLOTS %s", name, env.Get("CTX"), env.Get("SLOTS"))
		}
	}
}

func TestVastInvalidProfilesFailClosed(t *testing.T) {
	c := newVast(t)
	good := readProfiles(t)
	goodCatalog := gputest.Read(t, vastCatalog)
	profile := at(gputest.Object(t, good), "profiles").Keys()[0]
	model := py.Str(py.Get(at(gputest.Object(t, good), "profiles", profile), "model"))
	catalogCases := map[string]func(py.Object){
		"unpinned revision":   func(c py.Object) { at(c, "models", model).Set("revision", "main") },
		"bad checksum":        func(c py.Object) { at(c, "models", model, "files", 0).Set("sha256", "x") },
		"path escape":         func(c py.Object) { at(c, "models", model, "files", 0).Set("path", "../etc/passwd") },
		"entry outside files": func(c py.Object) { at(c, "models", model).Set("entry", "other.gguf") },
		"no Pi name":          func(c py.Object) { at(c, "models", model, "pi").Delete("name") },
	}
	for label, mutate := range catalogCases {
		path := filepath.Join(c.root, "catalog.json")
		gputest.Write(t, path, mutated(t, goodCatalog, mutate))
		if !raises("ValueError", func() { vastLoad(filepath.Join(vastKit, "profiles.json"), path) }) {
			t.Errorf("catalog %s: no ValueError", label)
		}
	}
	p := func(d py.Object, name string) py.Object { return at(d, "profiles", name) }
	alias := func(d py.Object) py.Object { return at(d, "profiles", fp8, "pi_aliases", 1) }
	withoutKey := func(object py.Object, key string) py.Object {
		out := object.Copy()
		out.Delete(key)
		return out
	}
	cases := map[string]func(py.Object){
		"models outside the catalog": func(d py.Object) { d.Set("models", py.NewObject()) },
		"unknown model":              func(d py.Object) { p(d, profile).Set("model", "nope") },
		"reserved server flag": func(d py.Object) {
			p(d, profile).Set("server_args", append(list(p(d, profile), "server_args"), "--host", "0.0.0.0"))
		},
		"disk too small":  func(d py.Object) { p(d, profile).Set("disk_gb", number("10")) },
		"unknown runtime": func(d py.Object) { p(d, profile).Set("runtime", "nightly") },
		"bad arch list":   func(d py.Object) { p(d, profile).Set("cuda_arch", "86;foo") },
		"vllm reserved flag": func(d py.Object) {
			q := p(d, "huihui-nvfp4-1xa100")
			q.Set("server_args", append(list(q, "server_args"), "--max-model-len", "4096"))
		},
		"vllm without uv pin":  func(d py.Object) { at(d, "runtimes", "vllm-0.32.0").Delete("uv") },
		"unknown runtime kind": func(d py.Object) { at(d, "runtimes", "vllm-0.32.0").Set("kind", "tgi") },
		"server_env injection": func(d py.Object) {
			at(d, "profiles", "huihui-nvfp4-1m-1xa100-80", "server_env").Set("X", "1; rm -rf /")
		},
		"served name of two models": func(d py.Object) { p(d, "awq-1xa100").Set("served", "huihui-qwen3.8-abl-nvfp4") },
		"zero bandwidth floor":      func(d py.Object) { p(d, profile).Set("min_inet_down", number("0")) },
		"text bandwidth floor":      func(d py.Object) { p(d, profile).Set("min_inet_down", "2000") },
		"boolean bandwidth floor":   func(d py.Object) { p(d, profile).Set("min_inet_down", true) },
		"alias on llama.cpp": func(d py.Object) {
			p(d, "qwen4-heretic-q8-1m-1x80gb").Set("pi_aliases", []any{py.NewObject("suffix", "lane", "label", "lane",
				"context_window", number("262144"))})
		},
		"alias window above the slot": func(d py.Object) { alias(d).Set("context_window", number("1048577")) },
		"zero alias window":           func(d py.Object) { alias(d).Set("context_window", number("0")) },
		"boolean alias window":        func(d py.Object) { alias(d).Set("context_window", true) },
		"text alias window":           func(d py.Object) { alias(d).Set("context_window", "262144") },
		"uppercase alias suffix":      func(d py.Object) { alias(d).Set("suffix", "Lane") },
		"alias suffix with a space":   func(d py.Object) { alias(d).Set("suffix", "la ne") },
		"alias suffix with a dash":    func(d py.Object) { alias(d).Set("suffix", "la-ne") },
		"alias label injection":       func(d py.Object) { alias(d).Set("label", "lane; rm") },
		"alias without label":         func(d py.Object) { alias(d).Delete("label") },
		"alias extra key":             func(d py.Object) { alias(d).Set("id", "x") },
		"duplicate alias suffix":      func(d py.Object) { alias(d).Set("suffix", "orch") },
		"empty alias list":            func(d py.Object) { p(d, fp8).Set("pi_aliases", []any{}) },
		"alias list not a list":       func(d py.Object) { p(d, fp8).Set("pi_aliases", py.NewObject("suffix", "lane")) },
		"alias that is a served name of the same model": func(d py.Object) {
			copied := withoutKey(p(d, fp8), "pi_aliases")
			copied.Set("served", "qwen4-35b-a3b-heretic-fp8-1m-lane")
			at(d, "profiles").Set("fp8-lane-copy", copied)
		},
		"alias that is another model's served name": func(d py.Object) {
			q := p(d, "huihui-fp8v2-1m-1xpro6000")
			q.Set("served", "qwen4-35b-a3b-heretic-fp8")
			q.Set("pi_aliases", []any{py.NewObject("suffix", "1m", "label", "copy", "context_window", number("262144"))})
		},
		// Neon 1: an explicit null must not pass as "no aliases" and crash served_names() later.
		"null alias list": func(d py.Object) { p(d, fp8).Set("pi_aliases", nil) },
		// Neon 3: profiles sharing a served name declare identical pi_aliases (or none).
		"same served name, alias with another label": func(d py.Object) {
			copied := clone(t, p(d, fp8)).(py.Object)
			copied.Set("pi_aliases", []any{
				py.NewObject("suffix", "orch", "label", "orchestrator", "context_window", number("1048576")),
				py.NewObject("suffix", "lane", "label", "worker", "context_window", number("262144"))})
			at(d, "profiles").Set("fp8-copy", copied)
		},
		"same served name, alias with another window": func(d py.Object) {
			copied := clone(t, p(d, fp8)).(py.Object)
			copied.Set("pi_aliases", []any{
				py.NewObject("suffix", "orch", "label", "orchestrator", "context_window", number("1048576")),
				py.NewObject("suffix", "lane", "label", "lane", "context_window", number("131072"))})
			at(d, "profiles").Set("fp8-copy", copied)
		},
		"same served name without the aliases": func(d py.Object) {
			at(d, "profiles").Set("fp8-copy", withoutKey(p(d, fp8), "pi_aliases"))
		},
		// Neon 4: served must be a string; counts must be whole numbers, not booleans.
		"null served name":     func(d py.Object) { p(d, profile).Set("served", nil) },
		"numeric served name":  func(d py.Object) { p(d, profile).Set("served", number("7")) },
		"boolean disk_gb":      func(d py.Object) { p(d, profile).Set("disk_gb", true) },
		"boolean ctx_per_slot": func(d py.Object) { p(d, profile).Set("ctx_per_slot", true) },
		"boolean slots":        func(d py.Object) { p(d, profile).Set("slots", true) },
		// Neon 5: plain words separated by single spaces; a window Pi can show in k.
		"alias label with a trailing space": func(d py.Object) { alias(d).Set("label", "lane ") },
		"alias label with doubled spaces":   func(d py.Object) { alias(d).Set("label", "big  lane") },
		"alias label over 32 characters":    func(d py.Object) { alias(d).Set("label", strings.Repeat("l", 33)) },
		"alias window under 1024":           func(d py.Object) { alias(d).Set("context_window", number("1023")) },
		// Opus 1 / Neon 2: the container RAM floor is a positive whole number of GB.
		"zero container RAM":       func(d py.Object) { p(d, fp8).Set("min_container_ram_gb", number("0")) },
		"text container RAM":       func(d py.Object) { p(d, fp8).Set("min_container_ram_gb", "96") },
		"boolean container RAM":    func(d py.Object) { p(d, fp8).Set("min_container_ram_gb", true) },
		"fractional container RAM": func(d py.Object) { p(d, fp8).Set("min_container_ram_gb", number("95.5")) },
	}
	for label, mutate := range cases {
		path := filepath.Join(c.root, "profiles.json")
		gputest.Write(t, path, mutated(t, good, mutate))
		if !raises("ValueError", func() { vastLoad(path) }) {
			t.Errorf("%s: no ValueError", label)
		}
	}
}

func TestVastVllmNightlyWheelsRuntime(t *testing.T) {
	c := newVast(t)
	good := readProfiles(t)
	commit := "68a112a427a1fce0dfd9448b6ace7e43ba76e5d2"
	sha := "6e43a6dfb7d8d92cfcc504a7a2dbb6e6b87fbeb2e98e0717abdafde56b9ff413"
	nightly := func() py.Object {
		return py.NewObject("kind", "vllm", "version", "0.35.0rc1.dev305+g68a112a42", "wheels", commit,
			"wheels_sha256", sha, "uv", "0.13.0")
	}
	data := mutated(t, good, func(d py.Object) { at(d, "runtimes").Set("vllm-nightly", nightly()) })
	path := filepath.Join(c.root, "profiles.json")
	gputest.Write(t, path, data)
	doc := vastLoad(path)
	plain := vastEnv(doc, "huihui-nvfp4-1xa100")
	if plain.Get("VLLM_WHEELS") != "" || plain.Get("VLLM_WHEEL_SHA256") != "" {
		t.Errorf("plain runtime has wheels: %v", plain)
	}
	env := vastEnv(doc, "huihui-nvfp4-1xa100", "VAST_LLM_RUNTIME=vllm-nightly")
	if env.Get("VLLM_WHEELS") != commit || env.Get("VLLM_WHEEL_SHA256") != sha ||
		env.Get("VLLM_VERSION") != "0.35.0rc1.dev305+g68a112a42" {
		t.Errorf("nightly env %v", env)
	}
	badCases := map[string]func(py.Object){
		"short wheels commit":         func(r py.Object) { r.Set("wheels", "68a112a42") },
		"mismatched +g hash":          func(r py.Object) { r.Set("version", "0.35.0rc1.dev305+gdeadbeef0") },
		"missing version with wheels": func(r py.Object) { r.Delete("version") },
		"plain version with wheels":   func(r py.Object) { r.Set("version", "0.35.0") },
		"missing wheels_sha256":       func(r py.Object) { r.Delete("wheels_sha256") },
		"empty wheels_sha256":         func(r py.Object) { r.Set("wheels_sha256", "") },
		"short wheels_sha256":         func(r py.Object) { r.Set("wheels_sha256", sha[:63]) },
		"uppercase wheels_sha256":     func(r py.Object) { r.Set("wheels_sha256", strings.ToUpper(sha)) },
		"non-hex wheels_sha256":       func(r py.Object) { r.Set("wheels_sha256", strings.Repeat("z", 64)) },
	}
	for label, mutate := range badCases {
		gputest.Write(t, path, mutated(t, data, func(d py.Object) { mutate(at(d, "runtimes", "vllm-nightly")) }))
		if !raises("ValueError", func() { vastLoad(path) }) {
			t.Errorf("%s: no ValueError", label)
		}
	}
	for label, mutate := range map[string]func(py.Object){
		"missing version without wheels": func(d py.Object) { at(d, "runtimes", "vllm-0.32.0").Delete("version") },
		"wheels_sha256 without wheels":   func(d py.Object) { at(d, "runtimes", "vllm-0.32.0").Set("wheels_sha256", sha) },
		// Opus 3: the wheel pin is vLLM's; on llama.cpp it would only mislabel the runtime.
		"wheels on llama.cpp": func(d py.Object) {
			at(d, "runtimes", "llama.cpp-v1.1.1").Set("wheels", commit).Set("wheels_sha256", sha)
		},
		"wheels alone on llama.cpp":        func(d py.Object) { at(d, "runtimes", "llama.cpp-v1.1.1").Set("wheels", commit) },
		"wheels_sha256 alone on llama.cpp": func(d py.Object) { at(d, "runtimes", "llama.cpp-v1.1.1").Set("wheels_sha256", sha) },
	} {
		gputest.Write(t, path, mutated(t, good, mutate))
		if !raises("ValueError", func() { vastLoad(path) }) {
			t.Errorf("%s: no ValueError", label)
		}
	}
}

func TestVastRuntimeLabelFollowsTheRuntimeKindFirst(t *testing.T) {
	// Opus 3: a stray VLLM_WHEELS never turns a llama.cpp build into "nightly wheel".
	script := "source <(sed -n '/^runtime_label() {/,/^}/p' " + gputest.Quote(filepath.Join(vastKit, "vast-llm")) + "); " +
		"RUNTIME=r CUDA_ARCH='86;89'; " +
		"RUNTIME_KIND=llama.cpp VLLM_WHEELS=abcdef0123456789; runtime_label; " +
		"RUNTIME_KIND=vllm; runtime_label; VLLM_WHEELS=''; runtime_label"
	result := gputest.Bash(t, script)
	ok(t, result)
	want := []string{"r (build sm_86,sm_89)", "r (nightly wheel abcdef012345, prebuilt)", "r (pip, prebuilt)"}
	if got := py.SplitLines(result.Stdout); !reflect.DeepEqual(got, want) {
		t.Errorf("labels %q", got)
	}
}

func modelsByID(provider py.Object) (map[string]py.Object, []string) {
	out := map[string]py.Object{}
	var ids []string
	for _, model := range list(provider, "models") {
		id := py.Str(py.Get(model, "id"))
		out[id] = model.(py.Object)
		ids = append(ids, id)
	}
	return out, ids
}

func TestVastPiAliasesAreExtraServedNamesOfOneProfile(t *testing.T) {
	c := newVast(t)
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	var withAliases []string
	for _, name := range at(doc, "profiles").Keys() {
		if at(doc, "profiles", name).Has("pi_aliases") {
			withAliases = append(withAliases, name)
		}
	}
	if !reflect.DeepEqual(withAliases, []string{fp8}) {
		t.Errorf("profiles with aliases %v", withAliases)
	}
	env := vastEnv(doc, fp8)
	if env.Get("SERVED") != "qwen4-35b-a3b-heretic-fp8-1m" ||
		env.Get("SERVED_ALIASES") != "qwen4-35b-a3b-heretic-fp8-1m-orch qwen4-35b-a3b-heretic-fp8-1m-lane" {
		t.Errorf("env %v", env)
	}
	if got := vastEnv(doc, "qwen4-heretic-q8-1m-1x80gb").Get("SERVED_ALIASES"); got != "" {
		t.Errorf("q8 aliases %q", got)
	}
	// A window equal to the slot is allowed; the same suffixes on another vLLM profile give other names.
	path := filepath.Join(c.root, "profiles.json")
	gputest.Write(t, path, mutated(t, readProfiles(t), func(d py.Object) {
		at(d, "profiles", "huihui-fp8v2-1m-1xpro6000").Set("pi_aliases", []any{py.NewObject("suffix", "lane", "label",
			"lane", "context_window", number("1010000"))})
	}))
	if got := vastEnv(vastLoad(path), "huihui-fp8v2-1m-1xpro6000").Get("SERVED_ALIASES"); got != "huihui-qwen3.8-abl-fp8-v2-1m-lane" {
		t.Errorf("aliases %q", got)
	}
	// Neon 1: served_names() and provider() treat a null list (never loaded: load() rejects it) as none.
	if got := serving.ServedNames(py.NewObject("model", "m", "pi_aliases", nil)); !reflect.DeepEqual(got, []string{"m"}) {
		t.Errorf("served names %v", got)
	}
	nulled := clone(t, doc).(py.Object)
	at(nulled, "profiles", fp8).Set("pi_aliases", nil)
	if _, ids := modelsByID(serving.Provider(nulled, "18081", "Vast")); slices.Contains(ids, "qwen4-35b-a3b-heretic-fp8-1m-lane") {
		t.Errorf("a null alias list gave the lane alias")
	}
	// Neon 3: the same served name on other hardware with identical aliases is one Pi model per name.
	data := gputest.Object(t, readProfiles(t))
	copied := clone(t, at(data, "profiles", fp8)).(py.Object)
	copied.Set("ctx_per_slot", number("524288"))
	copied.Set("pi_aliases", []any{py.NewObject("suffix", "orch", "label", "orchestrator", "context_window", number("524288")),
		py.NewObject("suffix", "lane", "label", "lane", "context_window", number("262144"))})
	at(data, "profiles").Set("fp8-copy", copied)
	gputest.JSON(t, path, data)
	if !raises("ValueError", func() { vastLoad(path) }) { // identical means identical, windows included
		t.Errorf("different alias windows loaded")
	}
	copied.Set("pi_aliases", py.Get(at(data, "profiles", fp8), "pi_aliases"))
	copied.Set("ctx_per_slot", number("1048576"))
	gputest.JSON(t, path, data)
	var twins []py.Object
	for _, model := range list(serving.Provider(vastLoad(path), "18081", "Vast"), "models") {
		if strings.HasPrefix(py.Str(py.Get(model, "id")), "qwen4-35b-a3b-heretic-fp8-1m") {
			twins = append(twins, model.(py.Object))
		}
	}
	var twinIDs []string
	for _, model := range twins {
		twinIDs = append(twinIDs, py.Str(py.Get(model, "id")))
	}
	if !reflect.DeepEqual(twinIDs, []string{"qwen4-35b-a3b-heretic-fp8-1m", "qwen4-35b-a3b-heretic-fp8-1m-orch",
		"qwen4-35b-a3b-heretic-fp8-1m-lane"}) {
		t.Fatalf("twin models %v", twinIDs)
	}
	if got := py.Get(twins[2], "name"); got != "Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) lane 256k" {
		t.Errorf("lane name %v", got)
	}
	// Neon 5: plain multi-word labels pass; an alias named like the bare model id still shows its window.
	gputest.Write(t, path, mutated(t, readProfiles(t), func(d py.Object) {
		at(d, "profiles", fp8, "pi_aliases", 1).Set("label", "Lane 2 of 7").Set("context_window", number("1024"))
	}))
	labelled, _ := modelsByID(serving.Provider(vastLoad(path), "18081", "Vast"))
	if name := py.Str(py.Get(labelled["qwen4-35b-a3b-heretic-fp8-1m-lane"], "name")); !strings.HasSuffix(name, " Lane 2 of 7 1k") {
		t.Errorf("label %q", name)
	}
	data = gputest.Object(t, mutated(t, readProfiles(t), func(d py.Object) {
		at(d, "profiles", fp8).Set("served", "qwen4-35b-a3b-heretic") // its alias -bf16 is the bare model id
		at(d, "profiles", fp8).Set("pi_aliases", []any{py.NewObject("suffix", "bf16", "label", "worker", "context_window",
			number("262144"))})
	}))
	gputest.JSON(t, path, data)
	labelled, _ = modelsByID(serving.Provider(vastLoad(path), "18081", "Vast"))
	if model := py.Get(at(data, "profiles", fp8), "model"); model != "qwen4-35b-a3b-heretic-bf16" {
		t.Errorf("model %v", model)
	}
	if name := py.Str(py.Get(labelled["qwen4-35b-a3b-heretic-bf16"], "name")); !strings.HasSuffix(name, " worker 256k") {
		t.Errorf("bare alias name %q", name)
	}
}

func TestVastRuntimeOverrideKeepsTheRuntimeKind(t *testing.T) {
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	if !raises("ValueError", func() { vastEnv(doc, "huihui-nvfp4-1xa100", "VAST_LLM_RUNTIME=llama.cpp-v0.7.0") }) {
		t.Errorf("safetensors went to llama.cpp")
	}
	if !raises("ValueError", func() { vastEnv(doc, "swift-q8-1x48gb", "VAST_LLM_RUNTIME=vllm-0.32.0") }) {
		t.Errorf("GGUF went to vLLM")
	}
}

func TestVastLongContextModelsAreSeparateInPi(t *testing.T) {
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	models, ids := modelsByID(serving.Provider(doc, "18081", "Vast"))
	window := func(id string) string { return py.Str(py.Get(models[id], "contextWindow")) }
	name := func(id string) string { return py.Str(py.Get(models[id], "name")) }
	for id, want := range map[string]string{"huihui-qwen3.8-abl-nvfp4": "131072", "huihui-qwen3.8-abl-nvfp4-1m": "1010000",
		"glm-5.3-flash-abl-1m": "1048576", "swift-1.5-abl-bf16-768k": "786432", "qwen4-35b-a3b-heretic-q8": "131072",
		"qwen4-35b-a3b-heretic-q8-1m": "1048576", "qwen4-35b-a3b-heretic-fp8-1m": "1048576",
		"qwen4-35b-a3b-heretic-fp8-1m-orch": "1048576", "qwen4-35b-a3b-heretic-fp8-1m-lane": "262144"} {
		if got := window(id); got != want {
			t.Errorf("%s window %s, want %s", id, got, want)
		}
	}
	if !strings.HasSuffix(name("huihui-qwen3.8-abl-nvfp4-1m"), " 1M") || !strings.HasSuffix(name("swift-1.5-abl-bf16-768k"), " 768k") {
		t.Errorf("long-context names %q %q", name("huihui-qwen3.8-abl-nvfp4-1m"), name("swift-1.5-abl-bf16-768k"))
	}
	for id, want := range map[string]string{
		"qwen4-35b-a3b-heretic-fp8-1m":      "Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) 1M",
		"qwen4-35b-a3b-heretic-fp8-1m-orch": "Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) orchestrator 1M",
		"qwen4-35b-a3b-heretic-fp8-1m-lane": "Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) lane 256k"} {
		if got := name(id); got != want {
			t.Errorf("%s name %q", id, got)
		}
	}
	// Orchestrator and lane aliases of the same server: same base URL, own window and name, other fields shared.
	rest := func(model py.Object) py.Object {
		out := model.Copy()
		for _, key := range []string{"id", "name", "contextWindow"} {
			out.Delete(key)
		}
		return out
	}
	base := rest(models["qwen4-35b-a3b-heretic-fp8-1m"])
	for _, id := range []string{"qwen4-35b-a3b-heretic-fp8-1m-orch", "qwen4-35b-a3b-heretic-fp8-1m-lane"} {
		if !py.Eq(rest(models[id]), base) {
			t.Errorf("%s differs from its base beyond id, name and window", id)
		}
	}
	index := slices.Index(ids, "qwen4-35b-a3b-heretic-fp8-1m")
	if !reflect.DeepEqual(ids[index:index+3], []string{"qwen4-35b-a3b-heretic-fp8-1m", "qwen4-35b-a3b-heretic-fp8-1m-orch",
		"qwen4-35b-a3b-heretic-fp8-1m-lane"}) {
		t.Errorf("order %v", ids[index:index+3])
	}
	if len(models) != 33 {
		t.Errorf("%d models, want 33", len(models))
	}
}

func TestVastEveryDownloadedModelHasAProfile(t *testing.T) {
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	vastModels, colabModels := map[string]bool{}, map[string]bool{}
	for _, name := range at(doc, "profiles").Keys() {
		vastModels[py.Str(py.Get(at(doc, "profiles", name), "model"))] = true
	}
	colabDoc := gputest.LoadFile(t, gputest.Path("tools/gpu/providers/colab/profiles.json"))
	for _, name := range at(colabDoc, "profiles").Keys() {
		colabModels[py.Str(py.Get(at(colabDoc, "profiles", name), "model"))] = true
	}
	union := map[string]bool{}
	for name := range vastModels {
		union[name] = true
	}
	for name := range colabModels {
		union[name] = true
	}
	catalog := map[string]bool{}
	for _, name := range at(doc, "models").Keys() {
		catalog[name] = true
	}
	if !reflect.DeepEqual(union, catalog) { // the catalog holds no unused model
		t.Errorf("used %v, catalog %v", union, catalog)
	}
	if len(vastModels) != 16 { // 13 with a local copy on the external volume, plus the three Qwen4 models
		t.Errorf("%d vast models, want 16", len(vastModels))
	}
	if !vastModels["swift-1.5-uncensored-nvfp4"] || !colabModels["swift-1.5-uncensored-nvfp4"] { // defined once, used by both kits
		t.Errorf("swift-1.5-uncensored-nvfp4 is not shared")
	}
}

func TestVastRuntimeOverrideMustBeDeclared(t *testing.T) {
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	name := py.Str(py.Get(doc, "default"))
	want := py.Str(py.Get(at(doc, "runtimes", "unsloth-glm5next-compat"), "commit"))
	if got := vastEnv(doc, name, "VAST_LLM_RUNTIME=unsloth-glm5next-compat").Get("RUNTIME_COMMIT"); got != want {
		t.Errorf("commit %q, want %q", got, want)
	}
	if !raises("ValueError", func() { vastEnv(doc, name, "VAST_LLM_RUNTIME=nightly") }) {
		t.Errorf("an undeclared runtime passed")
	}
}

func TestVastPiSyncIsAdditive(t *testing.T) {
	c := newVast(t)
	agent := mkdir(t, filepath.Join(c.home, ".pi/agent"))
	gputest.Write(t, filepath.Join(agent, "auth.json"), "not json: must never be read")
	existing := `{"providers": {"vast-glm": {"baseUrl": "http://127.0.0.1:18081/v1", "models": [{"id": "glm-5.3-flash"}]}, ` +
		`"vast": {"models": [{"id": "glm-5.3-flash-abl", "maxTokens": 2048}]}}}`
	gputest.Write(t, filepath.Join(agent, "models.json"), existing)
	ok(t, c.run("pi-sync"))
	merged := gputest.LoadFile(t, filepath.Join(agent, "models.json"))
	if !py.Eq(at(merged, "providers", "vast-glm"), at(gputest.Object(t, existing), "providers", "vast-glm")) {
		t.Errorf("vast-glm changed")
	}
	model := at(merged, "providers", "vast", "models", 0)
	if py.Str(py.Get(model, "maxTokens")) != "2048" || py.Str(py.Get(model, "contextWindow")) != "131072" { // local value kept
		t.Errorf("model %v", model)
	}
	if got := py.Get(at(merged, "providers", "vast"), "baseUrl"); got != fmt.Sprintf("http://127.0.0.1:%d/v1", c.port) {
		t.Errorf("baseUrl %v", got)
	}
	if got := gputest.Read(t, filepath.Join(agent, "auth.json")); got != "not json: must never be read" {
		t.Errorf("auth.json %q", got)
	}
	ok(t, c.run("pi-sync"))
	if !py.Eq(gputest.LoadFile(t, filepath.Join(agent, "models.json")), merged) {
		t.Errorf("a second pi-sync changed models.json")
	}
}

var _ = os.Remove

// --- paid actions ----------------------------------------------------------------------------

func TestVastOffersIsReadOnlyAndUsesProfileQuery(t *testing.T) {
	c := newVast(t)
	result := c.run("offers", "glm-abl-4xa100", "5")
	ok(t, result)
	call := c.log("vastai.log")
	contains(t, call, "search offers num_gpus=4")
	contains(t, call, "-o dph_total --limit 200 --storage 300 --raw")
	lacks(t, call, "create")
	contains(t, result.Stdout, "4242")
	contains(t, result.Stdout, "READY")
}

func TestVastOffersRankBySetupPlusUseCost(t *testing.T) {
	c := newVast(t)
	// Cheaper per hour but on a slow line: 200 GB of GLM take most of an hour to arrive.
	c.respond("offers.json", `[{"id": 1, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.0, "inet_down": 500},
		{"id": 2, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.5, "inet_down": 10000}]`)
	result := c.run("offers", "glm-abl-4xa100", "5", "1")
	ok(t, result)
	if got := firstColumn(rowsOf(result.Stdout)); !reflect.DeepEqual(got, []string{"2", "1"}) {
		t.Errorf("order %v", got)
	}
	failed(t, c.run("offers", "glm-abl-4xa100", "5", "soon"))
	byDefault := c.run("offers")
	ok(t, byDefault)
	contains(t, byDefault.Stdout, "offers for glm-abl-4xrtx6000d")
	contains(t, c.log("vastai.log"), "gpu_name=RTX_6000D")
}

func TestVastOffersCountThePerGBDownloadPrice(t *testing.T) {
	c := newVast(t)
	// Vast bills inbound traffic per GB: 55.6 GB of BF16 weights cost ~1.9 $ on a 10-minute rental (live).
	c.respond("offers.json", `[{"id": 1, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.0, "inet_down": 10000,
		"inet_down_cost": 0.03},
		{"id": 2, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.5, "inet_down": 10000, "inet_down_cost": 0}]`)
	result := c.run("offers", "glm-abl-4xa100", "5", "1")
	ok(t, result)
	rows := rowsOf(result.Stdout)
	if got := firstColumn(rows); !reflect.DeepEqual(got, []string{"2", "1"}) { // ~6 $ of download outweighs 0.5 $/h
		t.Errorf("order %v", got)
	}
	if len(rows) == 2 && (rows[0][3] != "0.00" || rows[1][3] != "5.99") { // 199.7 GB x 0.03 $/GB
		t.Errorf("download costs %v %v", rows[0], rows[1])
	}
	contains(t, result.Stdout, "$ DL")
	c.initKey()
	c.respond("offers.json", `[{"id": 4242, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.5,
		"inet_down": 2000, "inet_down_cost": 0.01}]`)
	up := c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
	ok(t, up)
	contains(t, up.Stdout+up.Stderr, "plus about $2.00 to download the model (199.7 GB at $0.0100/GB)")
}

func TestVastOffersRankByTimeToReady(t *testing.T) {
	c := newVast(t)
	// Over 8 hours of use the cheaper, slower line wins on cost; the faster one is ready ~13 minutes sooner.
	c.respond("offers.json", `[{"id": 1, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.0, "inet_down": 2000},
		{"id": 2, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.5, "inet_down": 10000}]`)
	cost := c.run("offers", "glm-abl-4xa100", "5", "8")
	ok(t, cost)
	if got := firstColumn(rowsOf(cost.Stdout)); !reflect.DeepEqual(got, []string{"1", "2"}) {
		t.Errorf("by cost %v", got)
	}
	var header []string
	for _, line := range strings.Split(cost.Stdout, "\n") {
		if strings.Contains(line, "OFFER") {
			header = strings.Fields(line)
			break
		}
	}
	if len(header) < 3 || !reflect.DeepEqual(header[:3], []string{"OFFER", "READY", "$"}) { // time to ready right after the ID
		t.Errorf("header %v", header)
	}
	for _, args := range [][]string{{"glm-abl-4xa100", "5", "8", "--by", "time"}, {"--by", "time", "glm-abl-4xa100", "5", "8"}} {
		fast := c.run(append([]string{"offers"}, args...)...)
		ok(t, fast)
		if got := firstColumn(rowsOf(fast.Stdout)); !reflect.DeepEqual(got, []string{"2", "1"}) {
			t.Errorf("%v: by time %v", args, got)
		}
		contains(t, fast.Stdout, "ranked by READY")
	}
	for _, bad := range [][]string{{"--by", "speed"}, {"--by"}, {"glm-abl-4xa100", "5", "8", "extra"}, {"--min-net", "fast"}} {
		if c.run(append([]string{"offers"}, bad...)...).Code == 0 {
			t.Errorf("offers %v succeeded", bad)
		}
	}
	rows := gputest.Loads(t, `[{"id": 1, "dph_total": 1.0, "inet_down": 500}, {"id": 2, "dph_total": 1.0, "inet_down": 900}]`)
	if !raises("ValueError", func() { vast.OfferTable(rows, vastDefault(), "glm-abl-4xa100", 2, 5, "speed") }) {
		t.Errorf("an unknown ranking passed")
	}
}

func TestVastOffersApplyTheProfileBandwidthFloor(t *testing.T) {
	c := newVast(t)
	doc := vastDefault()
	var big []string
	for _, name := range at(doc, "profiles").Keys() {
		if model := py.Get(at(doc, "profiles", name), "model"); model == "glm-5.3-flash-abl" || model == "deepseek-v4-flash-abl" {
			big = append(big, name)
		}
	}
	if len(big) == 0 {
		t.Fatalf("no big-model profile")
	}
	for _, name := range big {
		if py.Str(py.Get(at(doc, "profiles", name), "min_inet_down")) != "2000" {
			t.Errorf("%s: min_inet_down %v", name, py.Get(at(doc, "profiles", name), "min_inet_down"))
		}
	}
	query := vast.SearchQuery(doc, "glm-abl-4xa100", nil)
	contains(t, query, "inet_down>=2000")
	lacks(t, query, "inet_down>=1000")
	offer := func(name string) string { return py.Str(py.Get(at(doc, "profiles", name), "offer")) }
	if got := vast.SearchQuery(doc, "swift-q8-1x48gb", nil); got != offer("swift-q8-1x48gb") {
		t.Errorf("swift query %q", got)
	}
	for _, floor := range []any{number("0"), number("800")} {
		if got := vast.SearchQuery(doc, "glm-abl-4xa100", floor); got != offer("glm-abl-4xa100") {
			t.Errorf("floor %v: query %q", floor, got)
		}
	}
	at(doc, "profiles", "glm-abl-4xa100").Set("offer", "num_gpus=4")
	if got := vast.SearchQuery(doc, "glm-abl-4xa100", nil); got != "num_gpus=4 inet_down>=2000" {
		t.Errorf("raised query %q", got)
	}
	for _, item := range []struct {
		args     []string
		expected string
	}{{[]string{"glm-abl-4xa100"}, "inet_down>=2000"}, {[]string{"glm-abl-4xa100", "--min-net", "0"}, "inet_down>=1000"},
		{[]string{"glm-abl-4xa100", "--min-net", "5000"}, "inet_down>=5000"}, {[]string{"swift-q8-1x48gb"}, "inet_down>=500"}} {
		_ = os.Remove(filepath.Join(c.fake, "vastai.log"))
		result := c.run(append([]string{"offers"}, item.args...)...)
		ok(t, result)
		call := c.log("vastai.log")
		contains(t, call, item.expected)
		if n := strings.Count(call, "inet_down>="); n != 1 {
			t.Errorf("%v: %d bandwidth terms", item.args, n)
		}
		raised := item.expected == "inet_down>=2000" || item.expected == "inet_down>=5000"
		if strings.Contains(result.Stdout, "bandwidth floor raised") != raised {
			t.Errorf("%v: raised note %v", item.args, !raised)
		}
	}
}

func TestVastOffersShowPCIeAndContainerRAMForExpertsInHostRAM(t *testing.T) {
	c := newVast(t)
	c.respond("offers.json", `[{"id": 61740869, "num_gpus": 1, "gpu_name": "RTX PRO 6000 WS", "gpu_ram": 97887, "dph_total": 2.539,
		"inet_down": 6635, "cpu_cores_effective": 96, "pcie_bw": 54.2, "cpu_ram": 257814, "gpu_frac": 0.5},
		{"id": 62584358, "num_gpus": 1, "gpu_name": "RTX PRO 6000 Max-Q", "gpu_ram": 97887, "dph_total": 1.763,
		"inet_down": 883, "cpu_cores_effective": 24, "pcie_bw": 13.0, "cpu_ram": 257671, "gpu_frac": 1.0}]`)
	moe := c.run("offers", "glm-moe-1xpro6000", "5", "--by", "time")
	ok(t, moe)
	contains(t, moe.Stdout, "PCIe GB/s")
	contains(t, moe.Stdout, "RAM GB")
	rows := rowsOf(moe.Stdout)
	if got := firstColumn(rows); !reflect.DeepEqual(got, []string{"61740869", "62584358"}) {
		t.Fatalf("order %v", got)
	}
	tail := func(row []string) []string { return row[len(row)-3 : len(row)-1] }
	if !reflect.DeepEqual(tail(rows[0]), []string{"54.2", "126"}) || // half the host's 252 GB with gpu_frac 0.5
		!reflect.DeepEqual(tail(rows[1]), []string{"13.0", "252"}) {
		t.Errorf("columns %v %v", tail(rows[0]), tail(rows[1]))
	}
	lacks(t, c.run("offers", "glm-abl-4xa100", "5").Stdout, "PCIe")
}

func TestVastContainerRAMFloorHidesAndRefusesSmallSlices(t *testing.T) {
	c := newVast(t)
	// Opus 1 / Neon 2: `cpu_ram>=96` is the host's RAM; the FP8 profile pins ~70.5 GB of n-gram table in the
	// container's share (cpu_ram x gpu_frac), so a 1-GPU slice of a 128 GB host (~32 GB) must not be rented.
	doc := vastDefault()
	if got := py.Str(py.Get(at(doc, "profiles", fp8), "min_container_ram_gb")); got != "96" {
		t.Errorf("floor %s", got)
	}
	contains(t, py.Str(py.Get(at(doc, "profiles", fp8), "offer")), "cpu_ram>=96")
	const pro = `"num_gpus": 1, "gpu_name": "RTX PRO 6000 S", "gpu_ram": 97887, "inet_down": 5000, "reliability": 0.99`
	small := `{` + pro + `, "id": 1, "machine_id": 9, "dph_total": 1.2, "cpu_ram": 131072, "gpu_frac": 0.25}`
	large := `{` + pro + `, "id": 2, "machine_id": 10, "dph_total": 1.6, "cpu_ram": 524288, "gpu_frac": 0.25}`
	unknown := `{` + pro + `, "id": 3, "machine_id": 11, "dph_total": 1.1}`
	c.respond("offers.json", "["+small+", "+large+", "+unknown+"]")
	listed := c.run("offers", fp8, "5")
	ok(t, listed)
	rows := rowsOf(listed.Stdout)
	if got := firstColumn(rows); !reflect.DeepEqual(got, []string{"2"}) {
		t.Fatalf("listed %v", got)
	}
	if rows[0][len(rows[0])-2] != "128" { // a quarter of the 512 GB host
		t.Errorf("RAM column %v", rows[0])
	}
	contains(t, listed.Stdout, "RAM GB")
	lacks(t, listed.Stdout, "PCIe")
	contains(t, listed.Stdout, "2 offers hidden: the container's RAM share, cpu_ram x gpu_frac, is under the profile's 96 GB")
	plain := c.run("offers", "qwen4-heretic-q8-1m-1x80gb", "5") // no floor: no column, nothing hidden
	lacks(t, plain.Stdout, "RAM GB")
	lacks(t, plain.Stdout, "hidden")
	c.initKey()
	refused := c.run("up", fp8, "1", "--hours", "1", "--yes")
	failed(t, refused)
	contains(t, refused.Stderr, "offer 1 gives the container about 32 GB of RAM (cpu_ram x gpu_frac), under the 96 GB")
	lacks(t, c.log("vastai.log"), "create instance")
	// Re-listed on the same machine as a smaller slice: still refused.
	c.respond("offers.json", `[{`+pro+`, "id": 5, "machine_id": 10, "dph_total": 1.6, "cpu_ram": 131072, "gpu_frac": 0.25}]`)
	relisted := c.run("up", fp8, "2", "--hours", "1", "--yes")
	failed(t, relisted)
	contains(t, relisted.Stderr, "does not match profile")
	lacks(t, c.log("vastai.log"), "create instance")
	c.respond("offers.json", "["+small+", "+large+"]")
	rented := c.run("up", fp8, "2", "--hours", "1", "--yes")
	ok(t, rented)
	contains(t, c.log("vastai.log"), "create instance 2 ")
	// Without a floor the picker keeps its old behaviour.
	smallRow := gputest.Loads(t, small)
	if row, _ := vast.PickOffer([]any{smallRow}, 1, fp8, nil, nil); !py.Eq(row, smallRow) {
		t.Errorf("picked %v", row)
	}
	if row, _ := vast.PickOffer([]any{smallRow}, 1, fp8, nil, number("96")); row != nil {
		t.Errorf("picked %v under the floor", row)
	}
}

func TestVastUpRequiresDeadlineKeyAndConfirmation(t *testing.T) {
	c := newVast(t)
	noHours := c.run("up", "glm-abl-4xa100", "4242", "--yes")
	failed(t, noHours)
	contains(t, noHours.Stderr, "--hours is required")
	noKey := c.run("up", "glm-abl-4xa100", "4242", "--hours", "2", "--yes")
	failed(t, noKey)
	contains(t, noKey.Stderr, "init-key")
	c.initKey()
	unconfirmed := c.runInput("4242\n", "up", "glm-abl-4xa100", "4242", "--hours", "2")
	failed(t, unconfirmed)
	contains(t, unconfirmed.Stderr, "needs a terminal")
	lacks(t, c.log("vastai.log"), "create instance")
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
}

func TestVastUpRefusesOfferOutsideProfile(t *testing.T) {
	c := newVast(t)
	c.initKey()
	result := c.run("up", "glm-abl-4xa100", "999", "--hours", "1", "--yes") // 4242 is listed, 999 is not
	failed(t, result)
	contains(t, result.Stderr, "does not match profile")
	c.respond("offers.json", `[]`)
	failed(t, c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes"))
	lacks(t, c.log("vastai.log"), "create instance")
}

func TestVastUpTakesTheSameMachineWhenVastRelistsTheOffer(t *testing.T) {
	c := newVast(t)
	// A real run saw the same machine's offer come back from the search under a different offer ID.
	const offer = `"num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "inet_down": 2000`
	pair := func(id string, price string) string {
		return `[{` + offer + `, "id": ` + id + `, "machine_id": 9, "dph_total": ` + price + `}, {` + offer +
			`, "id": 5000, "machine_id": 10, "dph_total": 4.0}]`
	}
	c.respond("offers.json", pair("4242", "5.5"))
	ok(t, c.run("offers", "glm-abl-4xa100", "5"))
	c.initKey()
	c.respond("offers.json", pair("4243", "5.6"))
	dearer := c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
	failed(t, dearer)
	contains(t, dearer.Stderr, "does not match profile")
	if n := strings.Count(c.log("vastai.log"), "search offers"); n != 1+3 { // offers, then three tries
		t.Errorf("%d searches", n)
	}
	failed(t, c.run("up", "glm-abl-mtp-4xrtx6000d", "4242", "--hours", "1", "--yes"))
	lacks(t, c.log("vastai.log"), "create instance")
	c.respond("offers.json", pair("4243", "5.5"))
	result := c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
	ok(t, result)
	contains(t, result.Stderr, "offer 4242 is now listed as offer 4243 on the same machine 9")
	contains(t, c.log("vastai.log"), "create instance 4243 ")
	if c.state()["offer"] != "4243" {
		t.Errorf("state %v", c.state())
	}
}

func TestVastUpBuildsLlamaCppForTheRentedGPUOnly(t *testing.T) {
	c := newVast(t)
	c.initKey()
	const offer = `"id": 4242, "num_gpus": 1, "gpu_name": "RTX A6000", "gpu_ram": 49140, "dph_total": 0.5, "inet_down": 800, "cpu_cores_effective": 4.6`
	c.respond("offers.json", `[{`+offer+`, "compute_cap": 860}]`)
	result := c.run("up", "swift-q8-1x48gb", "4242", "--hours", "1", "--yes")
	ok(t, result)
	if c.state()["arch"] != "86" {
		t.Errorf("arch %q", c.state()["arch"])
	}
	contains(t, gputest.Read(t, filepath.Join(c.fake, "pushed/setup.env")), "CUDA_ARCH=86\n")
	contains(t, result.Stdout, "build sm_86)")
	contains(t, result.Stdout, "4 CPU cores")
	ok(t, c.run("down", "--yes"))
	c.respond("offers.json", `[{`+offer+`, "compute_cap": 750}]`) // not in the profile: keep its list
	result = c.run("up", "swift-q8-1x48gb", "4242", "--hours", "1", "--yes")
	ok(t, result)
	if c.state()["arch"] != "" {
		t.Errorf("arch %q", c.state()["arch"])
	}
	contains(t, gputest.Read(t, filepath.Join(c.fake, "pushed/setup.env")), `CUDA_ARCH=86\;89`)
}

func TestVastSetupEstimateFollowsTheOfferCPUShare(t *testing.T) {
	c := newVast(t)
	doc := vastDefault()
	few, many := serving.SetupMinutes(doc, "swift-q8-1x48gb", 3000, 4.6), serving.SetupMinutes(doc, "swift-q8-1x48gb", 3000, 64)
	if few-many <= 15 { // the 4.6-core A6000 of 2026-10-28 vs a 64-core A40 share
		t.Errorf("few %v many %v", few, many)
	}
	if serving.SetupMinutes(doc, "swift-q8-1x48gb", 3000, 0) != serving.SetupMinutes(doc, "swift-q8-1x48gb", 3000, 32) {
		t.Errorf("unknown cores is not the 32-core default")
	}
	if serving.SetupMinutes(doc, "huihui-nvfp4-1xa100", 800, 4) != serving.SetupMinutes(doc, "huihui-nvfp4-1xa100", 800, 64) {
		t.Errorf("a prebuilt runtime depends on cores")
	}
	c.respond("offers.json", `[{"id": 1, "num_gpus": 1, "gpu_name": "RTX A6000", "gpu_ram": 49140, "dph_total": 0.50, "inet_down": 800,
		"cpu_cores_effective": 4.6},
		{"id": 2, "num_gpus": 1, "gpu_name": "A40", "gpu_ram": 46068, "dph_total": 0.55, "inet_down": 800, "cpu_cores_effective": 64}]`)
	result := c.run("offers", "swift-q8-1x48gb", "5", "1")
	ok(t, result)
	contains(t, result.Stdout, " CPU ")
	if got := firstColumn(rowsOf(result.Stdout)); !reflect.DeepEqual(got, []string{"2", "1"}) {
		t.Errorf("order %v", got)
	}
}

func TestVastStatusWithoutInstanceDoesNotWarnAboutBilling(t *testing.T) {
	c := newVast(t)
	result := c.run("status")
	failed(t, result)
	contains(t, result.Stderr, "no recorded instance")
	lacks(t, result.Stdout+result.Stderr, "may still be billing")
}

func TestVastUpRentsArmsGuardPreparesAndTunnels(t *testing.T) {
	c := newVast(t)
	c.initKey()
	before := time.Now().Unix()
	result := c.run("up", "glm-abl-4xa100", "4242", "--hours", "1.5", "--yes", "--", "--n-cpu-moe", "2")
	ok(t, result)
	state := c.state()
	if state["id"] != "777" || state["profile"] != "glm-abl-4xa100" {
		t.Errorf("state %v", state)
	}
	deadline := py.Int(state["deadline"])
	if deadline < before+5400 || deadline > time.Now().Unix()+5400 {
		t.Errorf("deadline %d", deadline)
	}
	calls := py.SplitLines(c.log("vastai.log"))
	// Vast's search ignores `id=`: the launcher searches the profile and picks the ID itself.
	if !strings.HasPrefix(calls[0], "search offers num_gpus=4") || strings.Contains(calls[0], "id=") {
		t.Errorf("search %q", calls[0])
	}
	// The bandwidth floor filters only the listing: up searches the plain profile query.
	contains(t, calls[0], "inet_down>=1000")
	var creates []string
	for _, call := range calls {
		if strings.HasPrefix(call, "create instance") {
			creates = append(creates, call)
		}
	}
	if len(creates) != 1 {
		t.Fatalf("creates %v", creates)
	}
	contains(t, creates[0], "create instance 4242 --image vastai/base-image:cuda-12.8.1-cudnn-devel-ubuntu22.04 --disk 300 --ssh")
	contains(t, creates[0], "--cancel-unavail")
	contains(t, creates[0], "--onstart-cmd [ -f /workspace/vast-llm/supervisord.conf ] && supervisord -c")
	ssh := c.log("ssh.log")
	contains(t, ssh, "arm-guard.sh 777 "+state["deadline"])
	contains(t, ssh, "guard.py 777 --status")
	contains(t, ssh, "setup.sh")
	contains(t, ssh, "serve.sh")
	contains(t, ssh, fmt.Sprintf("-L 127.0.0.1:%d:127.0.0.1:18081 vast-llm", c.port))
	pushed := c.log("scp.log")
	for _, name := range []string{"setup.sh", "serve.sh", "probe.sh", "arm-guard.sh", "guard.py", "fetch.py", "manifest.json", "serve.env"} {
		contains(t, pushed, name)
	}
	config := gputest.Read(t, filepath.Join(c.home, ".local/state/vast-llm/ssh/config"))
	contains(t, config, "HostName ssh9.vast.example")
	contains(t, config, "Port 41234")
	contains(t, config, "StrictHostKeyChecking accept-new")
	contains(t, result.Stdout, "ready: vast/glm-5.3-flash-abl")
	again := c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
	failed(t, again)
	contains(t, again.Stderr, "already recorded")
}

func TestVastUpFailsClosedWhenInstanceGuardCannotAuthenticate(t *testing.T) {
	// fable-b #7 & carbon-b F10: an unguarded paid Vast rental must not exit 0 or report ready.
	c := newVast(t)
	c.initKey()
	c.env = withEnv(c.env, "FAKE_GUARD_RC=1")
	result := c.run("up", "glm-abl-8x4090", "4242", "--hours", "1", "--yes")
	failed(t, result)
	lacks(t, result.Stdout, "ready:")
	lacks(t, c.log("ssh.log"), "setup.sh")
	contains(t, strings.ToLower(result.Stdout+result.Stderr), "guard")
	if !strings.Contains(c.log("vastai.log"), "destroy instance 777") && c.state()["id"] != "777" {
		t.Errorf("an unguarded instance must either be destroyed or remain recorded for vast-llm down")
	}
}

func TestVastFailedCreateChecksInstancesBeforeClaimingNothingRented(t *testing.T) {
	// fable-b #7: a failed vastai create instance must query show instances instead of assuming nothing rented.
	c := newVast(t)
	c.initKey()
	// instance created despite create error
	c.respond("instances.json", `[{"id": 888, "label": "vast-llm-glm-abl-4xa100", "actual_status": "loading"}]`)
	c.env = withEnv(c.env, "FAKE_CREATE_FAIL=1")
	result := c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
	failed(t, result)
	contains(t, c.log("vastai.log"), "show instances")
	lacks(t, strings.ToLower(result.Stdout+result.Stderr), "nothing rented")
	contains(t, result.Stdout+result.Stderr, "888")
	// show instances also fails
	_ = os.Remove(filepath.Join(c.fake, "vastai.log"))
	_ = os.Remove(filepath.Join(c.home, ".local/state/vast-llm/instance"))
	c.env = withEnv(c.env, "FAKE_SHOW_INSTANCES_FAIL=1")
	result = c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
	failed(t, result)
	contains(t, c.log("vastai.log"), "show instances")
	lacks(t, strings.ToLower(result.Stdout+result.Stderr), "nothing rented")
}

func TestVastGuardArmingFailureIsReportedNotSilent(t *testing.T) {
	c := newVast(t)
	c.initKey()
	c.env = withEnv(c.env, "FAKE_ARM_FAIL=1")
	result := c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
	failed(t, result)
	contains(t, result.Stderr, "guard: arming failed on the instance: unix:///var/run/supervisor.sock no such file")
	lacks(t, c.log("ssh.log"), "setup.sh") // nothing else runs on an unguarded instance
	if c.state()["id"] != "777" {
		t.Errorf("state %v", c.state())
	}
}

func TestVastFailedBuildStopsWithLogHint(t *testing.T) {
	c := newVast(t)
	c.initKey()
	gputest.Write(t, filepath.Join(c.fake, "responses/probe.txt"), "build=failed\ndownload=running\nbuild_tail=nvcc fatal\n")
	result := c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
	failed(t, result)
	contains(t, result.Stderr, "build failed: nvcc fatal")
	if c.state()["id"] != "777" { // still recorded: down remains possible
		t.Errorf("state %v", c.state())
	}
}

func TestVastUpWarmsTheServerUpAfterBoot(t *testing.T) {
	c := newVast(t)
	c.initKey()
	result := c.run("up", "glm-moe-1xpro6000", "4242", "--hours", "1", "--yes")
	ok(t, result)
	contains(t, result.Stdout+result.Stderr, "warm-up: first request answered in 11.2 s")
	call := ""
	for _, line := range py.SplitLines(c.log("ssh.log")) {
		if strings.Contains(line, "chat/completions") {
			call = line
			break
		}
	}
	contains(t, call, `"model":"glm-5.3-flash-abl"`)
	c.run("down", "--yes")
	c.env = withEnv(c.env, "VAST_LLM_WARMUP=0")
	_ = os.Remove(filepath.Join(c.fake, "ssh.log"))
	quiet := c.run("up", "glm-moe-1xpro6000", "4242", "--hours", "1", "--yes")
	ok(t, quiet)
	lacks(t, c.log("ssh.log"), "chat/completions")
}

func TestVastStalledDownloadStopsInsteadOfWaitingTheSetupLimit(t *testing.T) {
	c := newVast(t)
	c.initKey()
	gputest.Write(t, filepath.Join(c.fake, "responses/probe.txt"), "build=running\ndownload=running\nmodel_bytes=500000000\n")
	c.env = withEnv(c.env, "VAST_LLM_STALL_MIN=0")
	result := c.run("up", "swift-nvfp4-1xa100", "4242", "--hours", "1", "--yes")
	failed(t, result)
	contains(t, result.Stderr, "download stalled: 0.5 GB in the last 0 min, under the 3000 MB")
	if c.state()["id"] != "777" {
		t.Errorf("state %v", c.state())
	}
}

func TestVastInstanceThatStopsAnsweringEndsTheWait(t *testing.T) {
	c := newVast(t)
	c.initKey()
	gputest.Write(t, filepath.Join(c.fake, "responses/probe.txt"), "") // ssh refused: the guard destroyed the instance
	c.env = withEnv(c.env, "VAST_LLM_LOST_MIN=0")
	result := c.run("up", "swift-nvfp4-1xa100", "4242", "--hours", "1", "--yes")
	failed(t, result)
	contains(t, result.Stderr, "instance 777 has not answered over SSH for 0 min (Vast status: running;")
}

func TestVastServerRestartLoopStopsInsteadOfWaitingTheLoadLimit(t *testing.T) {
	c := newVast(t)
	c.initKey()
	gputest.Write(t, filepath.Join(c.fake, "responses/probe.txt"), "build=done\ndownload=done\nserver=down\n")
	var status strings.Builder
	for _, item := range [][2]int{{101, 15}, {101, 40}, {202, 12}, {303, 11}} {
		fmt.Fprintf(&status, "vast_llm                         RUNNING   pid %d, uptime 0:00:%d\n", item[0], item[1])
	}
	gputest.Write(t, filepath.Join(c.fake, "responses/sv-status.txt"), status.String())
	result := c.run("up", "swift-nvfp4-1xa100", "4242", "--hours", "1", "--yes")
	failed(t, result)
	contains(t, result.Stderr, "crashed and was restarted 2 times while loading")
	contains(t, c.log("ssh.log"), "grep -aE") // the error lines of the server log are shown
	if c.state()["id"] != "777" {
		t.Errorf("state %v", c.state())
	}
}

func TestVastExitedServerStopsTheWait(t *testing.T) {
	c := newVast(t)
	c.initKey()
	gputest.Write(t, filepath.Join(c.fake, "responses/probe.txt"), "build=done\ndownload=done\nserver=down\n")
	gputest.Write(t, filepath.Join(c.fake, "responses/sv-status.txt"), "vast_llm                         EXITED    Nov 27 01:31 PM\n")
	result := c.run("up", "swift-nvfp4-1xa100", "4242", "--hours", "1", "--yes")
	failed(t, result)
	contains(t, result.Stderr, "the server exited")
}

func TestVastIdleLimitDefaultsTo30AndCanChange(t *testing.T) {
	c := newVast(t)
	c.initKey()
	failed(t, c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--idle", "soon", "--yes"))
	lacks(t, c.log("vastai.log"), "create instance")
	ok(t, c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes"))
	deadline := c.state()["deadline"]
	contains(t, c.log("ssh.log"), "arm-guard.sh 777 "+deadline+" 30")
	result := c.run("idle", "15")
	ok(t, result)
	contains(t, c.log("ssh.log"), "arm-guard.sh 777 "+deadline+" 15")
	if c.state()["idle"] != "15" {
		t.Errorf("state %v", c.state())
	}
	contains(t, result.Stdout, "after 15 min idle")
	failed(t, c.run("idle", "-1"))
}

func TestVastExtendMovesRemoteAndLocalDeadline(t *testing.T) {
	c := newVast(t)
	c.initKey()
	ok(t, c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes"))
	old := py.Int(c.state()["deadline"])
	ok(t, c.run("extend", "2", "--yes"))
	if got := py.Int(c.state()["deadline"]); got != old+7200 {
		t.Errorf("deadline %d, want %d", got, old+7200)
	}
	contains(t, c.log("ssh.log"), fmt.Sprintf("arm-guard.sh 777 %d", old+7200))
	failed(t, c.run("extend", "100", "--yes"))
}

func TestVastDownDestroysRecordedInstanceAndReadsBack(t *testing.T) {
	c := newVast(t)
	c.initKey()
	ok(t, c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes"))
	c.respond("instances.json", `[{"id": 777}]`)
	stuck := c.run("down", "--yes")
	failed(t, stuck)
	contains(t, stuck.Stderr, "still listed")
	if c.state()["id"] != "777" {
		t.Errorf("state %v", c.state())
	}
	c.respond("instances.json", `[{"id": 5}]`)
	ok(t, c.run("down", "--yes"))
	contains(t, c.log("vastai.log"), "destroy instance 777 -y --raw")
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
}

// PR #326 review #1: whatever the caller's PATH (system directories only: cron, `ssh host ~/.local/bin/vast-llm down`),
// the launcher finds its Go binary loomgpu in ~/.local/bin, so down destroys, reads back and clears the record, as the
// Python era's helpers by absolute path did.
func TestVastDownFindsTheInstalledCommandsWithASystemPathOnly(t *testing.T) {
	c := newVast(t)
	c.initKey()
	ok(t, c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes"))
	installedCommand(t, c.home, "loomgpu")
	c.env = withEnv(c.env, "PATH="+systemPath())
	c.respond("instances.json", `[{"id": 5}]`)
	result := c.run("down", "--yes")
	ok(t, result)
	contains(t, c.log("vastai.log"), "destroy instance 777 -y --raw")
	lacks(t, result.Stderr, "command not found")
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
}

// A missing Go binary stops the launcher loudly before anything runs (PR #326 re-review #2; one binary since #334):
// up rents nothing without loomgpu, and down keeps the record without it (loomgpu helper is its read-back), then
// destroys with it. The former command names alone (a home whose sync has not built loomgpu yet) are not loomgpu.
func TestVastWithoutItsGoCommandsStopsBeforeRentingAndKeepsTheRecord(t *testing.T) {
	c := newVast(t)
	c.initKey()
	c.env = withEnv(c.env, "PATH="+systemPath())
	up := []string{"up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes"}
	for _, name := range []string{"gpu-helper", "gpu-bench", "vast-profiles"} {
		installedCommand(t, c.home, name)
	}
	result := c.run(up...)
	failed(t, result)
	contains(t, result.Stderr, "missing the kit's Go commands: loomgpu (not on PATH")
	contains(t, result.Stderr, "install --yes --components vast-llm")
	if c.log("vastai.log") != "" {
		t.Errorf("vastai ran: %s", c.log("vastai.log"))
	}
	installedCommand(t, c.home, "loomgpu")
	ok(t, c.run(up...))
	contains(t, c.log("vastai.log"), "create instance 4242")
	uninstalledCommand(t, c.home, "loomgpu")
	result = c.run("down", "--yes")
	failed(t, result)
	contains(t, result.Stderr, "missing the kit's Go commands: loomgpu (not on PATH")
	lacks(t, c.log("vastai.log"), "destroy instance")
	if c.state()["id"] != "777" {
		t.Errorf("state %v", c.state())
	}
	installedCommand(t, c.home, "loomgpu")
	for _, name := range []string{"gpu-helper", "gpu-bench", "vast-profiles"} {
		uninstalledCommand(t, c.home, name)
	}
	result = c.run("down", "--yes")
	ok(t, result)
	contains(t, c.log("vastai.log"), "destroy instance 777 -y --raw")
	lacks(t, result.Stderr, "command not found")
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
}

// The read-only and running-instance subcommands check loomgpu only where they run it (PR #326 re-review #2): status,
// idle and extend (loomgpu helper), offers (loomgpu profiles vast) and bench (loomgpu bench); tunnel, logs and ssh
// none.
func TestVastReadOnlyAndInstanceSubcommandsCheckOnlyTheirGoCommands(t *testing.T) {
	c := newVast(t)
	c.initKey()
	ok(t, c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes"))
	c.env = withEnv(c.env, "PATH="+systemPath())
	for _, args := range [][]string{{"status"}, {"idle", "0"}, {"extend", "1", "--yes"}, {"offers", "glm-abl-4xa100"},
		{"bench"}} {
		result := c.run(args...)
		failed(t, result)
		contains(t, result.Stderr, "missing the kit's Go commands: loomgpu (not on PATH")
	}
	logs := c.run("logs", "5")
	ok(t, logs)
	lacks(t, logs.Stderr, "missing the kit's Go commands")
	installedCommand(t, c.home, "loomgpu")
	result := c.run("status")
	ok(t, result)
	contains(t, result.Stdout, "instance 777 (glm-abl-4xa100): running")
	ok(t, c.run("idle", "0"))
	if c.state()["idle"] != "0" {
		t.Errorf("idle %q", c.state()["idle"])
	}
	result = c.run("offers", "glm-abl-4xa100")
	ok(t, result)
	contains(t, result.Stdout, "4242")
}

// PR #326 re-review #3: flow.sh adds ~/.local/bin to an empty or unset PATH alone, never after an empty entry (the
// current directory, searched first), and an unset PATH does not abort it under set -u.
func TestFlowAddsTheInstalledCommandsToAnEmptyOrUnsetPathAlone(t *testing.T) {
	home := gputest.Root(t)
	flow := gputest.Path("tools/gpu/lib/flow.sh")
	for name, setup := range map[string]string{"empty": `PATH=""`, "unset": "unset PATH"} {
		script := "set -Eeuo pipefail; " + setup + "; . " + shellQuote(flow) + `; printf '%s' "$PATH"`
		result := gputest.Run(t, []string{"HOME=" + home}, "", "", 10*time.Second, "/bin/bash", "-c", script)
		ok(t, result)
		if want := home + "/.local/bin"; result.Stdout != want {
			t.Errorf("%s PATH: %q, want %q", name, result.Stdout, want)
		}
	}
}

func TestVastDownWithoutInstanceOrConfirmationDoesNothing(t *testing.T) {
	c := newVast(t)
	failed(t, c.run("down", "--yes"))
	c.initKey()
	ok(t, c.run("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes"))
	failed(t, c.runInput("777\n", "down"))
	lacks(t, c.log("vastai.log"), "destroy instance")
}

func TestVastDownKeepsStateAndFailsWhenVastAPICannotVerify(t *testing.T) {
	// fable-b #1: failing or unparseable `vastai show instances` must never be treated as destroyed.
	c := newVast(t)
	c.initKey()
	stateFilePath := filepath.Join(c.home, ".local/state/vast-llm/instance")
	sshConfig := filepath.Join(c.home, ".local/state/vast-llm/ssh/config")
	base := c.env
	for _, item := range []struct {
		label string
		extra []string
	}{{"show instances exits non-zero", []string{"FAKE_SHOW_INSTANCES_FAIL=1"}},
		{"destroy and show instances fail", []string{"FAKE_DESTROY_FAIL=1", "FAKE_SHOW_INSTANCES_FAIL=1"}},
		{"show instances returns non-JSON", []string{"FAKE_SHOW_INSTANCES_RAW=<html>502 Bad Gateway</html>"}},
		{"show instances returns non-list JSON", []string{`FAKE_SHOW_INSTANCES_RAW={"error": "unauthorized"}`}}} {
		gputest.Write(t, stateFilePath, "id=777\nprofile=glm-abl-4xa100\noffer=4242\ndph=5.5\ndeadline=9999999999\n")
		gputest.Write(t, sshConfig, "Host vast-llm\n  HostName ssh9.vast.example\n")
		c.env = withEnv(base, item.extra...)
		result := c.run("down", "--yes")
		c.env = base
		failed(t, result)
		lacks(t, result.Stdout, "destroyed:")
		lacks(t, result.Stdout, "is gone")
		if c.state()["id"] != "777" {
			t.Errorf("%s: state %v", item.label, c.state())
		}
		if !gputest.Exists(sshConfig) {
			t.Errorf("%s: SSH config must be kept while destroy is unverified", item.label)
		}
	}
}

func recordVastInstance(t *testing.T, c *vastCase) {
	gputest.Write(t, filepath.Join(c.home, ".local/state/vast-llm/instance"), "id=777\nprofile=glm-abl-4xa100\n")
	gputest.Write(t, filepath.Join(c.home, ".local/state/vast-llm/ssh/config"), "Host vast-llm\n  HostName ssh9.vast.example\n")
}

func TestVastTunnelSSHMasterDoesNotInheritLauncherStdio(t *testing.T) {
	// fable-b #3: flow.sh tunnel_up's persistent ssh -f master must not inherit the launcher's stdout/stderr.
	c := newVast(t)
	c.initKey()
	recordVastInstance(t, c)
	c.env = withEnv(c.env, "FAKE_TUNNEL_STDERR=channel 3: open failed: connect failed")
	result := c.run("tunnel")
	ok(t, result)
	lacks(t, result.Stdout+result.Stderr, "channel 3: open failed: connect failed")
}

func TestVastLogsRejectsNonNumericLineCountWithoutCallingSSH(t *testing.T) {
	// carbon-b F14: vast-llm logs must validate its line count instead of interpolating shell metacharacters.
	c := newVast(t)
	c.initKey()
	recordVastInstance(t, c)
	for _, bad := range []string{"40; touch /tmp/pwn", "$(id)", "abc", "-5", "10 20"} {
		if c.run("logs", bad).Code == 0 {
			t.Errorf("accepted invalid line count %q", bad)
		}
		if got := c.log("ssh.log"); got != "" {
			t.Errorf("ssh called for invalid line count %q: %q", bad, got)
		}
	}
	ok(t, c.run("logs", "25"))
	contains(t, c.log("ssh.log"), "tail -n 25 /workspace/vast-llm/logs/server.log")
}

// remoteDir is the shared instance scripts.
var remoteDir = gputest.Path("tools/gpu/remote")

// served is what one serve run saw: the server's argv, the workspace, and the server's environment.
type served struct {
	argv     []string
	work     string
	long     any
	env      map[string]any
	upStdout string
}

// serve is ServeScriptTests.serve: launcher -> serve.env -> remote/serve.sh -> run-server.sh; the server (a fake)
// receives exactly the profile's argv.
func (c *vastCase) serve(profile string, extra []string, cpuMax string, drop ...string) served {
	t := c.t
	t.Helper()
	c.initKey()
	result := c.run(append([]string{"up", profile, "4242", "--hours", "1", "--yes", "--"}, extra...)...)
	ok(t, result)
	work := filepath.Join(c.root, "workspace with spaces")
	for _, sub := range []string{"logs", "model", "vllm/bin", "runtime/build/bin", "bin"} {
		mkdir(t, filepath.Join(work, sub))
	}
	for _, name := range []string{"serve.sh", "sv.sh"} {
		gputest.Copy(t, filepath.Join(remoteDir, name), filepath.Join(work, name))
	}
	var kept strings.Builder
	for _, line := range strings.SplitAfter(gputest.Read(t, filepath.Join(c.fake, "pushed/serve.env")), "\n") {
		key, _, _ := strings.Cut(line, "=")
		if line != "" && !slices.Contains(drop, key) {
			kept.WriteString(line)
		}
	}
	gputest.Write(t, filepath.Join(work, "serve.env"), kept.String())
	gputest.Write(t, filepath.Join(work, "logs/build.done"), "x")
	gputest.Write(t, filepath.Join(work, "logs/download.done"), "x")
	for _, server := range []string{"vllm/bin/vllm", "runtime/build/bin/llama-server"} {
		fakeScript(t, filepath.Join(work, server), "server")
	}
	for name, body := range map[string]string{"nvidia-smi": `printf "0\n1\n"`, "supervisord": "exit 0",
		"supervisorctl": `echo "$*" >> "$(dirname "$0")/supervisorctl.log"; echo "vast_llm RUNNING"`} {
		gputest.Executable(t, filepath.Join(work, "bin", name), "#!/usr/bin/env bash\n"+body+"\n")
	}
	env := []string{"PATH=" + filepath.Join(work, "bin") + ":" + systemPath(), "VAST_LLM_WORKDIR=" + work, "HOME=" + c.home,
		"VAST_LLM_CPU_MAX=" + filepath.Join(c.root, "cpu.max")} // absent unless cpuMax is given
	if cpuMax != "" {
		gputest.Write(t, filepath.Join(c.root, "cpu.max"), cpuMax+"\n")
	}
	ok(t, runLauncher(t, env, "", "bash", filepath.Join(work, "serve.sh")))
	argvOut := filepath.Join(c.root, "argv.json")
	ok(t, runLauncher(t, append(env, "ARGV_OUT="+argvOut), "", "bash", filepath.Join(work, "run-server.sh")))
	var seen struct {
		Argv []string       `json:"argv"`
		Long any            `json:"long"`
		Env  map[string]any `json:"env"`
	}
	if err := json.Unmarshal([]byte(gputest.Read(t, argvOut)), &seen); err != nil {
		t.Fatal(err)
	}
	return served{seen.Argv, work, seen.Long, seen.Env, result.Stdout}
}

func after(argv []string, flag string) string {
	index := slices.Index(argv, flag)
	if index < 0 || index+1 >= len(argv) {
		return "<missing " + flag + ">"
	}
	return argv[index+1]
}

func equalArgv(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv\n got %q\nwant %q", got, want)
	}
}

// waitFor polls until done or 20 s pass.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not finish", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

const llamaSetupEnv = "RUNTIME_KIND=llamacpp\nRUNTIME_URL=https://example.invalid/llama.cpp\nRUNTIME_COMMIT=abc\nCUDA_ARCH=120\nVLLM_VERSION=\nUV_VERSION=\n"

func TestVastFailedSetupStepsAreMarkedFailedNotDone(t *testing.T) {
	// bash ignores set -e inside `( ... ) || touch failed`: a failed llama.cpp build went on and wrote
	// build.done, and the server then found no llama-server (live, swift-q8-1m-1x80gb).
	c := newVast(t)
	work := filepath.Join(c.root, "setup work")
	mkdir(t, filepath.Join(work, "venv/bin"))
	mkdir(t, filepath.Join(work, "bin"))
	gputest.Copy(t, filepath.Join(remoteDir, "setup.sh"), filepath.Join(work, "setup.sh"))
	gputest.Write(t, filepath.Join(work, "setup.env"), llamaSetupEnv)
	gputest.Write(t, filepath.Join(work, "manifest.json"), `{"repository": "org/model", "revision": "r1"}`)
	for name, body := range map[string]string{"bin/curl": "echo 'curl: (22) 404' >&2; exit 22", "bin/cmake": "touch cmake-ran",
		"venv/bin/python": "echo 'hf: 401' >&2; exit 3"} {
		gputest.Executable(t, filepath.Join(work, name), "#!/usr/bin/env bash\n"+body+"\n")
	}
	env := []string{"PATH=" + filepath.Join(work, "bin") + ":" + systemPath(), "VAST_LLM_WORKDIR=" + work, "HOME=" + c.home}
	ok(t, runLauncher(t, env, "", "bash", filepath.Join(work, "setup.sh")))
	logs := filepath.Join(work, "logs")
	settled := func(step string) bool {
		return gputest.Exists(filepath.Join(logs, step+".failed")) || gputest.Exists(filepath.Join(logs, step+".done"))
	}
	waitFor(t, "setup steps", func() bool { return settled("build") && settled("download") })
	for _, step := range []string{"build", "download"} {
		if !gputest.Exists(filepath.Join(logs, step+".failed")) || gputest.Exists(filepath.Join(logs, step+".done")) {
			t.Errorf("%s: not marked failed", step)
		}
	}
	if gputest.Exists(filepath.Join(work, "cmake-ran")) { // the build stopped at the failed download
		t.Errorf("cmake ran after a failed download")
	}
	contains(t, gputest.Read(t, filepath.Join(logs, "build.log")), "curl: (22) 404")
	contains(t, gputest.Read(t, filepath.Join(logs, "download.log")), "hf: 401")
}

func TestVastLlamaBuildSkipsTheDownloadedWebUI(t *testing.T) {
	// The latest prebuilt UI on Hugging Face no longer matched the pinned commit's asset check (live, swift-q8-1m).
	c := newVast(t)
	work := filepath.Join(c.root, "setup work")
	mkdir(t, filepath.Join(work, "venv/bin"))
	mkdir(t, filepath.Join(work, "bin"))
	gputest.Copy(t, filepath.Join(remoteDir, "setup.sh"), filepath.Join(work, "setup.sh"))
	gputest.Write(t, filepath.Join(work, "setup.env"), llamaSetupEnv)
	gputest.Write(t, filepath.Join(work, "manifest.json"), `{"repository": "org/model", "revision": "r1"}`)
	archive := filepath.Join(c.root, "src.tar.gz")
	gputest.Write(t, filepath.Join(c.root, "llama.cpp-abc/CMakeLists.txt"), "")
	ok(t, runLauncher(t, []string{"PATH=" + systemPath()}, "", "tar", "-czf", archive, "-C", c.root, "llama.cpp-abc"))
	cmake := `echo "$*" >> "` + work + `/cmake.log"` + "\n" +
		`if [ "$1" = --build ]; then mkdir -p "$2/bin"; printf "#!/bin/sh\necho v\n" > "$2/bin/llama-server"; ` +
		`chmod +x "$2/bin/llama-server"; fi`
	// nproc: the instance's (Linux) coreutils; the hermetic PATH here has only the system directories (the Python
	// suite found it on the caller's PATH).
	for name, body := range map[string]string{"bin/curl": `cp "` + archive + `" "${@: -1}"`, "bin/cmake": cmake,
		"venv/bin/python": "exit 3", "bin/nproc": "echo 8"} {
		gputest.Executable(t, filepath.Join(work, name), "#!/usr/bin/env bash\n"+body+"\n")
	}
	env := []string{"PATH=" + filepath.Join(work, "bin") + ":" + systemPath(), "VAST_LLM_WORKDIR=" + work, "HOME=" + c.home}
	ok(t, runLauncher(t, env, "", "bash", filepath.Join(work, "setup.sh")))
	logs := filepath.Join(work, "logs")
	waitFor(t, "build", func() bool {
		return gputest.Exists(filepath.Join(logs, "build.done")) || gputest.Exists(filepath.Join(logs, "build.failed"))
	})
	if !gputest.Exists(filepath.Join(logs, "build.done")) {
		t.Fatalf("build failed: %s", gputest.Read(t, filepath.Join(logs, "build.log")))
	}
	configure := strings.Fields(py.SplitLines(gputest.Read(t, filepath.Join(work, "cmake.log")))[0])
	for _, flag := range []string{"-DLLAMA_USE_PREBUILT_UI=OFF", "-DLLAMA_BUILD_UI=OFF"} {
		if !slices.Contains(configure, flag) {
			t.Errorf("configure %v lacks %s", configure, flag)
		}
	}
}

func uvCalls(t *testing.T, path string) [][]string {
	var calls [][]string
	for _, line := range py.SplitLines(gputest.Read(t, path)) {
		var call []string
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call)
	}
	return calls
}

func TestVastVllmSetupPinsNightlyWheelBySHA256(t *testing.T) {
	c := newVast(t)
	commit := "68a112a427a1fce0dfd9448b6ace7e43ba76e5d2"
	sha := "6e43a6dfb7d8d92cfcc504a7a2dbb6e6b87fbeb2e98e0717abdafde56b9ff413"
	wheelURL := "https://wheels.vllm.ai/" + commit + "/vllm-0.35.0rc1.dev305%2Bg68a112a42-cp38-abi3-manylinux_2_28_x86_64.whl#sha256=" + sha
	prepare := func(dir, extraEnv string) (string, []string, string) {
		work := filepath.Join(c.root, dir)
		mkdir(t, filepath.Join(work, "uv-env/bin"))
		mkdir(t, filepath.Join(work, "logs"))
		gputest.Copy(t, filepath.Join(remoteDir, "setup.sh"), filepath.Join(work, "setup.sh"))
		gputest.Write(t, filepath.Join(work, "setup.env"),
			"RUNTIME_KIND=vllm\nRUNTIME_URL=\nRUNTIME_COMMIT=\nCUDA_ARCH=\nUV_VERSION=0.13.0\n"+extraEnv)
		gputest.Write(t, filepath.Join(work, "manifest.json"), `{"repository": "org/model", "revision": "r1"}`)
		gputest.Write(t, filepath.Join(work, "logs/download.done"), "org/model@r1\n")
		fakeScript(t, filepath.Join(work, "uv-env/bin/uv"), "uv")
		uvLog := filepath.Join(work, "uv.jsonl")
		return work, []string{"PATH=" + systemPath(), "VAST_LLM_WORKDIR=" + work, "HOME=" + c.home, "UV_LOG=" + uvLog}, uvLog
	}
	buildSettled := func(logs string) func() bool {
		return func() bool {
			return gputest.Exists(filepath.Join(logs, "build.done")) || gputest.Exists(filepath.Join(logs, "build.failed"))
		}
	}
	for _, item := range []struct{ label, extraEnv, spec, done string }{
		{"wheels pinned", "VLLM_VERSION=0.35.0rc1.dev305+g68a112a42\nVLLM_WHEELS=" + commit + "\nVLLM_WHEEL_SHA256=" + sha + "\n",
			"vllm @ " + wheelURL, "vllm 0.35.0rc1.dev305+g68a112a42 " + commit + " " + sha},
		{"empty wheels", "VLLM_VERSION=0.32.0\nVLLM_WHEELS=\nVLLM_WHEEL_SHA256=\n", "vllm==0.32.0", "vllm 0.32.0"},
		{"legacy setup.env without VLLM_WHEELS", "VLLM_VERSION=0.32.0\n", "vllm==0.32.0", "vllm 0.32.0"},
	} {
		work, env, uvLog := prepare("setup vllm "+strings.ReplaceAll(item.label, " ", "_"), item.extraEnv)
		ok(t, runLauncher(t, env, "", "bash", filepath.Join(work, "setup.sh")))
		logs := filepath.Join(work, "logs")
		waitFor(t, "vllm build", buildSettled(logs))
		if !gputest.Exists(filepath.Join(logs, "build.done")) {
			t.Fatalf("%s: %s", item.label, gputest.Read(t, filepath.Join(logs, "build.log")))
		}
		if got := strings.TrimSpace(gputest.Read(t, filepath.Join(logs, "build.done"))); got != item.done {
			t.Errorf("%s: build.done %q", item.label, got)
		}
		calls := uvCalls(t, uvLog)
		want := []string{"pip", "install", "--python", work + "/vllm/bin/python", item.spec}
		if len(calls) < 2 || !reflect.DeepEqual(calls[1], want) {
			t.Errorf("%s: uv calls %q", item.label, calls)
		} else if slices.Contains(calls[1], "--extra-index-url") {
			t.Errorf("%s: an extra index", item.label)
		}
	}
	// a re-pinned wheel hash at the same version reinstalls
	// Opus 2: build.done holds the wheel pin, so a new wheels_sha256 is installed and checked, not skipped.
	work, env, uvLog := prepare("setup_vllm_repin",
		"VLLM_VERSION=0.35.0rc1.dev305+g68a112a42\nVLLM_WHEELS="+commit+"\nVLLM_WHEEL_SHA256="+sha+"\n")
	oldPin := "vllm 0.35.0rc1.dev305+g68a112a42 " + commit + " " + strings.Repeat("0", 64)
	gputest.Write(t, filepath.Join(work, "logs/build.done"), oldPin+"\n")
	ok(t, runLauncher(t, env, "", "bash", filepath.Join(work, "setup.sh")))
	logs := filepath.Join(work, "logs")
	waitFor(t, "vllm build", func() bool {
		return gputest.Exists(filepath.Join(logs, "build.done")) &&
			strings.TrimSpace(gputest.Read(t, filepath.Join(logs, "build.done"))) != oldPin ||
			gputest.Exists(filepath.Join(logs, "build.failed"))
	})
	if got := strings.TrimSpace(gputest.Read(t, filepath.Join(logs, "build.done"))); got != "vllm 0.35.0rc1.dev305+g68a112a42 "+commit+" "+sha {
		t.Errorf("repinned build.done %q", got)
	}
	calls := uvCalls(t, uvLog)
	if len(calls) < 2 || !slices.Contains(calls[1], "vllm @ "+wheelURL) {
		t.Errorf("repin uv calls %q", calls)
	}
	// The same pin again is skipped: no second install.
	ok(t, runLauncher(t, env, "", "bash", filepath.Join(work, "setup.sh")))
	time.Sleep(300 * time.Millisecond)
	if again := uvCalls(t, uvLog); len(again) != len(calls) {
		t.Errorf("the same pin reinstalled: %q", again)
	}
	// wheels without VLLM_WHEEL_SHA256 fails closed
	work, env, uvLog = prepare("setup_vllm_missing_sha", "VLLM_VERSION=0.35.0rc1.dev305+g68a112a42\nVLLM_WHEELS="+commit+"\n")
	ok(t, runLauncher(t, env, "", "bash", filepath.Join(work, "setup.sh")))
	logs = filepath.Join(work, "logs")
	waitFor(t, "vllm build", buildSettled(logs))
	if !gputest.Exists(filepath.Join(logs, "build.failed")) || gputest.Exists(filepath.Join(logs, "build.done")) {
		t.Errorf("an unpinned wheel did not fail closed")
	}
	if calls := uvCalls(t, uvLog); len(calls) != 1 { // only `uv venv`, never `uv pip install`
		t.Errorf("uv calls %q", calls)
	}
}

func TestVastVllmProfileArgvIsExact(t *testing.T) {
	c := newVast(t)
	s := c.serve("huihui-nvfp4-1xa100", []string{"--gpu-memory-utilization", "0.85"}, "")
	setup := gputest.Read(t, filepath.Join(c.fake, "pushed/setup.env"))
	for _, want := range []string{"RUNTIME_KIND=vllm", "VLLM_VERSION=0.32.0", "UV_VERSION=0.13.0"} {
		contains(t, setup, want)
	}
	equalArgv(t, s.argv, []string{"serve", s.work + "/model", "--served-model-name", "huihui-qwen3.8-abl-nvfp4",
		"--host", "127.0.0.1", "--port", "18081", "--max-model-len", "131072", "--max-num-seqs", "4",
		"--tensor-parallel-size", "2", "--language-model-only", "--reasoning-parser", "qwen3",
		"--enable-auto-tool-choice", "--tool-call-parser", "qwen3_coder",
		"--speculative-config", `{"method":"mtp","num_speculative_tokens":3}`, "--gpu-memory-utilization", "0.85"})
	if repo := py.Get(gputest.LoadFile(t, filepath.Join(c.fake, "pushed/manifest.json")), "repository"); repo != "sakamakismile/Huihui-Qwen3.8-27B-abliterated-NVFP4" {
		t.Errorf("repository %v", repo)
	}
}

// respondPro6000 is one PRO 6000 offer whose container share (a quarter of 512 GB) meets the FP8 profile's RAM floor.
func (c *vastCase) respondPro6000() {
	c.respond("offers.json", `[{"id": 4242, "num_gpus": 1, "gpu_name": "RTX PRO 6000 S", "gpu_ram": 97887, "dph_total": 1.68,
		"inet_down": 5000, "reliability": 0.99, "cpu_ram": 524288, "gpu_frac": 0.25}]`)
}

func TestVastQwen4VllmProfileArgvIsExact(t *testing.T) {
	c := newVast(t)
	c.respondPro6000()
	s := c.serve("qwen4-heretic-fp8-1m-1xpro6000", nil, "")
	setup := gputest.Read(t, filepath.Join(c.fake, "pushed/setup.env"))
	for _, want := range []string{"RUNTIME_KIND=vllm", "VLLM_VERSION=0.35.0rc1.dev305+g68a112a42",
		"VLLM_WHEELS=68a112a427a1fce0dfd9448b6ace7e43ba76e5d2",
		"VLLM_WHEEL_SHA256=6e43a6dfb7d8d92cfcc504a7a2dbb6e6b87fbeb2e98e0717abdafde56b9ff413", "UV_VERSION=0.13.0"} {
		contains(t, setup, want)
	}
	contains(t, s.upStdout, "vllm-0.35.0rc1.dev305 (nightly wheel 68a112a427a1, prebuilt)")
	if s.env["FLASHINFER_CUDA_ARCH_LIST"] != "12.0a" || s.env["VLLM_USE_RUST_FRONTEND"] != "1" {
		t.Errorf("server env %v", s.env)
	}
	contains(t, s.upStdout, "same server, own Pi windows: vast/qwen4-35b-a3b-heretic-fp8-1m-orch vast/qwen4-35b-a3b-heretic-fp8-1m-lane")
	equalArgv(t, s.argv, []string{"serve", s.work + "/model", "--served-model-name", "qwen4-35b-a3b-heretic-fp8-1m",
		"qwen4-35b-a3b-heretic-fp8-1m-orch", "qwen4-35b-a3b-heretic-fp8-1m-lane",
		"--host", "127.0.0.1", "--port", "18081", "--max-model-len", "1048576", "--max-num-seqs", "8",
		"--tensor-parallel-size", "2", "--trust-remote-code", "--language-model-only",
		"--quantization", "fp8", "--enable-prefix-caching", "--disable-flashinfer-autotune",
		"--kv-cache-dtype", "fp8", "--attention-config.indexer_kv_dtype", "fp8",
		"--gpu-memory-utilization", "0.92", "--enable-auto-tool-choice",
		"--tool-call-parser", "qwen4", "--reasoning-parser", "qwen4"})
	manifest := gputest.LoadFile(t, filepath.Join(c.fake, "pushed/manifest.json"))
	if py.Get(manifest, "repository") != "synthetic0x/Qwen4-35B-A3B-Heretic" ||
		py.Get(manifest, "revision") != "8eaf42bdb95da44be1b5bbb58d32ccb73fdd3385" || len(list(manifest, "files")) != 35 {
		t.Errorf("manifest %v %v %d files", py.Get(manifest, "repository"), py.Get(manifest, "revision"), len(list(manifest, "files")))
	}
}

func TestVastLegacyServeEnvWithoutAliases(t *testing.T) {
	// Neon 7: an instance prepared before pi_aliases has no SERVED_ALIASES in serve.env; serve.sh runs under
	// set -u and must still serve the base name alone.
	c := newVast(t)
	c.respondPro6000()
	s := c.serve(fp8, nil, "", "SERVED_ALIASES")
	lacks(t, gputest.Read(t, filepath.Join(c.root, "workspace with spaces/serve.env")), "SERVED_ALIASES")
	names := s.argv[slices.Index(s.argv, "--served-model-name")+1 : slices.Index(s.argv, "--host")]
	if !reflect.DeepEqual(names, []string{"qwen4-35b-a3b-heretic-fp8-1m"}) {
		t.Errorf("names %v", names)
	}
}

func TestVastQwen4LlamaProfileArgvIsExact(t *testing.T) {
	// Neon 7: the Qwen4 llama.cpp profiles on the pinned v1.1.1 commit, measured flags included.
	c := newVast(t)
	s := c.serve("qwen4-heretic-q8-1m-1x80gb", nil, "")
	setup := gputest.Read(t, filepath.Join(c.fake, "pushed/setup.env"))
	for _, want := range []string{"RUNTIME_KIND=llama.cpp", "RUNTIME_COMMIT=1579b02545274244eb159d204218d8dfab37baf0",
		`CUDA_ARCH=80\;90\;120`} {
		contains(t, setup, want)
	}
	contains(t, gputest.Read(t, filepath.Join(c.fake, "pushed/serve.env")), "SERVED_ALIASES=''")
	equalArgv(t, s.argv, []string{"-m", "model/Qwen4-35B-A3B-Heretic-Q8_0.gguf", "--alias", "qwen4-35b-a3b-heretic-q8-1m",
		"--host", "127.0.0.1", "--port", "18081", "-ngl", "999", "-c", "1048576", "-np", "1",
		"--slots", "--metrics", "--cache-reuse", "256", "--cache-ram", "32768",
		"-b", "2048", "-ub", "2048", "--flash-attn", "on", "-ctk", "q8_0", "-ctv", "q8_0",
		"--jinja", "--reasoning-format", "deepseek", "--temp", "1.0", "--top-p", "0.95",
		"--top-k", "20", "--min-p", "0.0"})
}

func profileArgs(doc py.Object, name string) []string {
	var out []string
	for _, arg := range list(at(doc, "profiles", name), "server_args") {
		out = append(out, py.Str(arg))
	}
	return out
}

func TestVastVllmProfilesRentHostsWhoseDriverRunsCUDA13(t *testing.T) {
	// vLLM 0.32.0 installs a CUDA 13 torch: on a host whose driver tops out at 12.8 the engine died with
	// "The NVIDIA driver on your system is too old (found version 12080)" (live, swift-nvfp4-1m-1xa100-80).
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	for _, name := range at(doc, "profiles").Keys() {
		profile := at(doc, "profiles", name)
		if strings.HasPrefix(py.Str(py.Get(profile, "runtime")), "vllm") && !strings.Contains(py.Str(py.Get(profile, "offer")), "cuda_vers>=13.0") {
			t.Errorf("%s rents hosts without CUDA 13", name)
		}
	}
}

func TestVastMoeProfilesUseTheMeasuredMicroBatch(t *testing.T) {
	// Experts in host RAM: each prefill micro-batch copies the experts over PCIe, so bigger ones mean fewer copies.
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	for _, name := range []string{"glm-moe-1xpro6000", "deepseek-moe-1xpro6000"} {
		args := profileArgs(doc, name)
		if after(args, "-b") != "8192" || after(args, "-ub") != "8192" {
			t.Errorf("%s: %v", name, args)
		}
	}
	// GLM decode follows the GPU expert cache (live, PRO 6000).
	if got := after(profileArgs(doc, "glm-moe-1xpro6000"), "--moe-cache-mib"); got != "73728" {
		t.Errorf("moe cache %s", got)
	}
}

func TestVastVllmOnBlackwellPinsTheFlashinferArchTheImageNvccBuilds(t *testing.T) {
	// FlashInfer 0.7 names SM120 "12.0f", which needs nvcc >= 12.9; the image ships 12.8.
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	for _, name := range at(doc, "profiles").Keys() {
		profile := at(doc, "profiles", name)
		if strings.HasPrefix(py.Str(py.Get(profile, "runtime")), "vllm") && strings.Contains(py.Str(py.Get(profile, "offer")), "RTX PRO 6000") {
			if got := py.Get(py.Get(profile, "server_env"), "FLASHINFER_CUDA_ARCH_LIST"); got != "12.0a" {
				t.Errorf("%s: FLASHINFER_CUDA_ARCH_LIST %v", name, got)
			}
		}
	}
	contains(t, py.Str(py.Get(doc, "image")), "cuda-12.8") // revisit the pin when the image's CUDA toolkit moves to 12.9+
}

func TestVastFP8LmHeadCheckpointUsesMarlinOnAmpere(t *testing.T) {
	c := newVast(t)
	doc := vastLoad(filepath.Join(vastKit, "profiles.json"))
	for _, name := range []string{"swiftabl-nvfp4-1xa100", "swiftabl-nvfp4-1m-1xa100-80"} {
		if got := after(profileArgs(doc, name), "--linear-backend"); got != "marlin" {
			t.Errorf("%s: --linear-backend %s", name, got)
		}
	}
	s := c.serve("swiftabl-nvfp4-1xa100", nil, "")
	equalArgv(t, s.argv[len(s.argv)-2:], []string{"--linear-backend", "marlin"})
}

func TestVastLongContextVllmProfile(t *testing.T) {
	c := newVast(t)
	s := c.serve("huihui-nvfp4-1m-1xa100-80", nil, "")
	if s.long != "1" {
		t.Errorf("long %v", s.long)
	}
	for flag, want := range map[string]string{"--served-model-name": "huihui-qwen3.8-abl-nvfp4-1m", "--max-model-len": "1010000",
		"--kv-cache-dtype": "fp8"} {
		if got := after(s.argv, flag); got != want {
			t.Errorf("%s %s", flag, got)
		}
	}
	rope := at(gputest.Loads(t, after(s.argv, "--hf-overrides")), "text_config", "rope_parameters")
	if py.Get(rope, "rope_type") != "yarn" || py.Str(py.Get(rope, "factor")) != "4.0" ||
		py.Str(py.Get(rope, "original_max_position_embeddings")) != "262144" {
		t.Errorf("rope %v", rope)
	}
	// The rest of the RoPE block must be the checkpoint's own, or YaRN would change more than the scaling.
	rest := rope.Copy()
	for _, key := range []string{"rope_type", "factor", "original_max_position_embeddings"} {
		rest.Delete(key)
	}
	want := gputest.Loads(t, `{"mrope_interleaved": true, "mrope_section": [11, 11, 10], "rope_theta": 10000000, "partial_rotary_factor": 0.25}`)
	if !py.Eq(rest, want) {
		t.Errorf("rope rest %v", rest)
	}
}

func TestVastLongContextLlamaProfile(t *testing.T) {
	c := newVast(t)
	s := c.serve("swift-q8-1m-1x80gb", nil, "")
	if s.long != nil {
		t.Errorf("long %v", s.long)
	}
	for _, item := range [][2]string{{"-c", "1010000"}, {"--rope-scaling", "yarn"}, {"--rope-scale", "4"},
		{"--yarn-orig-ctx", "262144"}, {"-ctk", "q8_0"}, {"-ctv", "q8_0"}} {
		if got := after(s.argv, item[0]); got != item[1] {
			t.Errorf("%s %s", item[0], got)
		}
	}
	if n := strings.Count(gputest.Read(t, filepath.Join(c.fake, "pushed/setup.env")), `CUDA_ARCH=80\;90\;120`); n != 1 {
		t.Errorf("%d CUDA_ARCH lines", n)
	}
}

func TestVastLlamaProfileArgvIsExact(t *testing.T) {
	c := newVast(t)
	s := c.serve("swift-q8-1x48gb", nil, "")
	setup := gputest.Read(t, filepath.Join(c.fake, "pushed/setup.env"))
	contains(t, setup, "RUNTIME_KIND=llama.cpp")
	contains(t, setup, `CUDA_ARCH=86\;89`) // printf %q; sourced back as 86;89
	equalArgv(t, s.argv, []string{"-m", "model/Swift-1.5-Qwen3.8-27B-Abliterated.Q8_0.gguf", "--alias", "swift-1.5-abl-q8",
		"--host", "127.0.0.1", "--port", "18081", "-ngl", "999", "-c", "131072", "-np", "1",
		"--slots", "--metrics", "--cache-reuse", "256", "--cache-ram", "32768", "-b", "2048", "-ub", "512", "--flash-attn", "auto", "--jinja",
		"--reasoning-format", "deepseek", "--temp", "1.0", "--top-p", "0.95", "--top-k", "20", "--min-p", "0.0"})
}

func TestVastMoeProfileStreamsLargeBatchesWithTheContainerThreads(t *testing.T) {
	c := newVast(t)
	s := c.serve("glm-moe-1xpro6000", nil, "3200000 100000") // 32 of the host's cores
	if after(s.argv, "-t") != "32" {
		t.Errorf("-t %s", after(s.argv, "-t"))
	}
	if slices.Index(s.argv, "-t") > slices.Index(s.argv, "--cpu-moe") { // profile and extra flags come later and win
		t.Errorf("-t after --cpu-moe: %v", s.argv)
	}
	for _, item := range [][2]string{{"--moe-cache-mib", "73728"}, {"-b", "8192"}, {"-ub", "8192"}} { // measured on Vast
		if got := after(s.argv, item[0]); got != item[1] {
			t.Errorf("%s %s", item[0], got)
		}
	}
}

func TestVastNoCPUQuotaLeavesLlamaThreadsAlone(t *testing.T) {
	c := newVast(t)
	s := c.serve("swift-q8-1x48gb", nil, "max 100000")
	if slices.Contains(s.argv, "-t") {
		t.Errorf("-t in %v", s.argv)
	}
}

const benchSnapshot = `0, NVIDIA RTX PRO 6000 Blackwell Max-Q Workstation Edition, 82640, 97887, 5, 5, 16, 16
--- cpu.max
6100000 100000
--- memory.max
270582939648
--- meminfo
MemTotal:       1056000000 kB
`

// fakeLLM is BenchTests' fake OpenAI-compatible server on 127.0.0.1 (the tunnel's port).
type fakeLLM struct {
	mutex       sync.Mutex
	mode        string
	answer      string
	tool, cache bool
	requests    []llmRequest
	port        int
}

type llmRequest struct {
	headers http.Header
	body    map[string]any
}

func (f *fakeLLM) reply(w http.ResponseWriter, body any, status int) {
	data, _ := json.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func (f *fakeLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if r.URL.Path == "/health" {
			f.reply(w, map[string]any{"status": "ok"}, 200)
		} else {
			f.reply(w, map[string]any{"error": "not found"}, 404)
		}
		return
	}
	var body map[string]any
	data, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(data, &body)
	f.mutex.Lock()
	f.requests = append(f.requests, llmRequest{r.Header.Clone(), body})
	f.mutex.Unlock()
	if r.URL.Path != "/v1/chat/completions" {
		f.reply(w, map[string]any{"error": "not found"}, 404)
		return
	}
	if _, ok := body["tools"]; ok {
		arguments, _ := json.Marshal(map[string]any{"city": "Paris", "unit": "celsius"})
		calls := []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "get_weather",
			"arguments": string(arguments)}}}
		message := map[string]any{"role": "assistant", "content": nil, "tool_calls": calls}
		finish := "tool_calls"
		if !f.tool {
			message = map[string]any{"role": "assistant", "content": "It is sunny.", "tool_calls": []any{}}
			finish = "stop"
		}
		f.reply(w, map[string]any{"choices": []any{map[string]any{"message": message, "finish_reason": finish}}}, 200)
		return
	}
	if stream, _ := body["stream"].(bool); stream {
		f.stream(w, body)
		return
	}
	f.prefill(w, body)
}

func (f *fakeLLM) stream(w http.ResponseWriter, body map[string]any) {
	thinking := body["chat_template_kwargs"].(map[string]any)["enable_thinking"].(bool)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	var deltas []map[string]any
	if thinking {
		deltas = []map[string]any{{"reasoning_content": "From 14:35 to 17:10 is 2 h 35 min. "},
			{"content": "The trip takes\n"}, {"content": f.answer}}
	} else {
		for range 60 {
			deltas = append(deltas, map[string]any{"content": "word "})
		}
	}
	event := func(value any) {
		data, _ := json.Marshal(value)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	}
	for _, delta := range deltas {
		event(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": nil}}})
	}
	last := map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "stop"}}}
	if f.mode == "llama" {
		last["timings"] = map[string]any{"predicted_n": len(deltas) + 10, "predicted_per_second": 54.2, "prompt_n": 30, "cache_n": 0}
	} else {
		event(last)
		last = map[string]any{"choices": []any{}, "usage": map[string]any{"completion_tokens": len(deltas) + 10, "prompt_tokens": 30}}
	}
	event(last)
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func firstContent(body map[string]any) any {
	messages, _ := body["messages"].([]any)
	if len(messages) == 0 {
		return nil
	}
	message, _ := messages[0].(map[string]any)
	return message["content"]
}

func (f *fakeLLM) prefill(w http.ResponseWriter, body map[string]any) {
	prompt := firstContent(body)
	f.mutex.Lock()
	seen := false
	for _, request := range f.requests[:len(f.requests)-1] {
		seen = seen || reflect.DeepEqual(firstContent(request.body), prompt)
	}
	f.mutex.Unlock()
	hit := seen && f.cache
	if hit {
		time.Sleep(10 * time.Millisecond)
	} else {
		time.Sleep(200 * time.Millisecond)
	}
	answer := map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "OK"},
		"finish_reason": "stop"}}}
	if f.mode == "llama" {
		if hit {
			answer["timings"] = map[string]any{"prompt_n": 4, "cache_n": 13000, "prompt_ms": 5.0, "prompt_per_second": 800.0}
		} else {
			answer["timings"] = map[string]any{"prompt_n": 13004, "cache_n": 0, "prompt_ms": 20000.0, "prompt_per_second": 650.2}
		}
	} else {
		cached := 0
		if hit {
			cached = 12992
		}
		answer["usage"] = map[string]any{"prompt_tokens": 13004, "completion_tokens": 1,
			"prompt_tokens_details": map[string]any{"cached_tokens": cached}}
	}
	f.reply(w, answer, 200)
}

type benchCase struct {
	*vastCase
	llm      *fakeLLM
	stateDir string
}

func newBench(t *testing.T) *benchCase {
	c := newVast(t)
	llm := &fakeLLM{mode: "llama", answer: "155", tool: true, cache: true}
	// Port 0: the server holds the port it got from the start (no free-then-reuse race); the kit's tunnel port
	// follows it.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: llm}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	llm.port = listener.Addr().(*net.TCPAddr).Port
	c.port = llm.port
	c.env = withEnv(c.env, "VAST_LLM_PORT="+strconv.Itoa(llm.port))
	gputest.Write(t, filepath.Join(c.fake, "responses/snapshot.txt"), benchSnapshot)
	return &benchCase{c, llm, filepath.Join(c.home, ".local/state/vast-llm")}
}

func (b *benchCase) record(profile string, ssh bool) {
	gputest.Write(b.t, filepath.Join(b.stateDir, "instance"),
		fmt.Sprintf("id=777\nprofile=%s\ndph=5.5\ndeadline=%d\n", profile, time.Now().Unix()+3600))
	if ssh {
		gputest.Write(b.t, filepath.Join(b.stateDir, "ssh/config"), "Host vast-llm\n")
	}
}

func (b *benchCase) reports() []string {
	paths, _ := filepath.Glob(filepath.Join(b.stateDir, "bench", "*.json"))
	slices.Sort(paths)
	return paths
}

func TestVastBenchLlamaReportHasStableKeysServerTimingsAndSnapshot(t *testing.T) {
	b := newBench(t)
	b.record("glm-abl-4xa100", true)
	result := b.run("bench", "--json")
	ok(t, result)
	report := gputest.Object(t, result.Stdout)
	saved := b.reports()
	if len(saved) != 1 {
		t.Fatalf("reports %v", saved)
	}
	if !py.Eq(gputest.LoadFile(t, saved[0]), report) {
		t.Errorf("the saved report differs from the printed one")
	}
	if info, _ := os.Stat(saved[0]); info.Mode().Perm() != 0o600 {
		t.Errorf("report mode %o", info.Mode().Perm())
	}
	contains(t, result.Stderr, saved[0])
	keys := slices.Sorted(slices.Values(report.Keys()))
	want := slices.Sorted(slices.Values([]string{"schema", "profile", "model", "runtime", "runtime_kind", "endpoint", "instance",
		"dph_total", "started_at", "finished_at", "duration_s", "pass", "tests", "server", "server_note"}))
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("keys %v", keys)
	}
	if !py.Eq([]any{py.Get(report, "profile"), py.Get(report, "model"), py.Get(report, "runtime"), py.Get(report, "runtime_kind"),
		py.Get(report, "instance")}, []any{"glm-abl-4xa100", "glm-5.3-flash-abl", "llama.cpp-v0.7.0", "llama.cpp", "777"}) {
		t.Errorf("report head %v", report)
	}
	if got := py.Get(report, "endpoint"); got != fmt.Sprintf("http://127.0.0.1:%d/v1", b.port) {
		t.Errorf("endpoint %v", got)
	}
	if py.Get(report, "pass") != true {
		t.Errorf("did not pass")
	}
	tests := at(report, "tests")
	if got := slices.Sorted(slices.Values(tests.Keys())); !reflect.DeepEqual(got, []string{"decode", "prefill", "reasoning", "tool_call"}) {
		t.Errorf("tests %v", got)
	}
	reasoning := at(tests, "reasoning")
	if py.Str(py.Get(reasoning, "answer")) != "155" || py.Get(reasoning, "answer_ok") != true ||
		py.Get(reasoning, "source") != "server" || py.Str(py.Get(reasoning, "tok_s")) != "54.2" {
		t.Errorf("reasoning %v", reasoning)
	}
	if py.Get(reasoning, "ttft_s") == nil || py.Int(py.Get(reasoning, "reasoning_chars")) <= 0 {
		t.Errorf("reasoning %v", reasoning)
	}
	if py.Get(at(tests, "decode"), "thinking_off") != true || py.Str(py.Get(at(tests, "decode"), "completion_tokens")) != "70" {
		t.Errorf("decode %v", at(tests, "decode"))
	}
	if py.Get(at(tests, "tool_call"), "name") != "get_weather" || py.Get(at(tests, "tool_call", "arguments"), "city") != "Paris" {
		t.Errorf("tool_call %v", at(tests, "tool_call"))
	}
	prefills := list(tests, "prefill")
	if len(prefills) != 1 {
		t.Fatalf("prefill %v", prefills)
	}
	prefill := prefills[0]
	if py.Get(prefill, "source") != "synthetic" || py.Str(py.Get(at(prefill, "cold"), "prompt_tokens")) != "13004" ||
		py.Str(py.Get(at(prefill, "cold"), "prompt_tok_s")) != "650.2" || py.Get(at(prefill, "cold"), "source") != "server" {
		t.Errorf("prefill cold %v", prefill)
	}
	if py.Str(py.Get(at(prefill, "cached"), "cached_tokens")) != "13000" || py.Get(prefill, "cache_hit") != true {
		t.Errorf("prefill cached %v", prefill)
	}
	server := at(report, "server")
	gpus := list(server, "gpus")
	if len(gpus) != 1 || py.Str(py.Get(gpus[0], "pcie_gen")) != "5" || py.Str(py.Get(gpus[0], "pcie_width")) != "16" {
		t.Errorf("gpus %v", gpus)
	}
	if py.Str(py.Get(server, "cpu_quota_cores")) != "61.0" || py.Str(py.Get(server, "memory_limit_gb")) != "270.6" {
		t.Errorf("server %v", server)
	}
	if py.Get(report, "server_note") != nil {
		t.Errorf("server_note %v", py.Get(report, "server_note"))
	}
	contains(t, b.log("ssh.log"), "nvidia-smi --query-gpu")
	// Thinking on for the reasoning answer, off for decode, tool call and prefill; no credentials sent.
	var thinking []any
	for _, request := range b.llm.requests {
		thinking = append(thinking, request.body["chat_template_kwargs"].(map[string]any)["enable_thinking"])
		if request.body["model"] != "glm-5.3-flash-abl" {
			t.Errorf("model %v", request.body["model"])
		}
		if request.headers.Get("Authorization") != "" {
			t.Errorf("a credential was sent")
		}
	}
	if !reflect.DeepEqual(thinking, []any{true, false, false, false, false}) {
		t.Errorf("thinking %v", thinking)
	}
	if !reflect.DeepEqual(b.llm.requests[3].body["messages"], b.llm.requests[4].body["messages"]) { // cached run repeats the cold prompt
		t.Errorf("the cached run's prompt differs")
	}
	// A second run is a second report; its synthetic prompt starts with a new nonce (cold again).
	ok(t, b.run("bench"))
	if len(b.reports()) != 2 {
		t.Errorf("reports %v", b.reports())
	}
	if reflect.DeepEqual(b.llm.requests[3].body["messages"], b.llm.requests[8].body["messages"]) {
		t.Errorf("the second run repeated the first's prompt")
	}
}

func TestVastBenchVllmUsageAndPrefillFilesWithoutPrintingThem(t *testing.T) {
	b := newBench(t)
	b.llm.mode = "vllm"
	b.record("swift-nvfp4-1xa100", true)
	var files []string
	for _, name := range []string{"repo-a.txt", "repo-b.md"} {
		path := filepath.Join(b.root, name)
		gputest.Write(t, path, strings.Repeat("SECRET-LOOKING CONTENT "+name+" ", 200))
		files = append(files, path)
	}
	result := b.run(append([]string{"bench", "--prefill"}, files...)...)
	ok(t, result)
	lacks(t, result.Stdout+result.Stderr, "SECRET-LOOKING")
	for _, line := range []string{"reasoning  PASS", "decode     PASS", "tool_call  PASS", "prefill    PASS  repo-a.txt",
		"prefill    PASS  repo-b.md", "server     1 GPU", "all tests passed"} {
		contains(t, result.Stdout, line)
	}
	text := gputest.Read(t, b.reports()[0])
	lacks(t, text, "SECRET-LOOKING")
	report := gputest.Object(t, text)
	if py.Get(report, "runtime_kind") != "vllm" || py.Get(at(report, "tests", "reasoning"), "source") != "usage" ||
		py.Str(py.Get(at(report, "tests", "decode"), "completion_tokens")) != "70" {
		t.Errorf("report %v", report)
	}
	prefill := list(report, "tests", "prefill")
	var sources []any
	for _, item := range prefill {
		sources = append(sources, py.Get(item, "source"))
		if py.Get(item, "cache_hit") != true {
			t.Errorf("no cache hit: %v", item)
		}
	}
	if !reflect.DeepEqual(sources, []any{"repo-a.txt", "repo-b.md"}) {
		t.Errorf("sources %v", sources)
	}
	cold, cached := at(prefill[0], "cold"), at(prefill[0], "cached")
	if py.Get(cold, "source") != "usage" || py.Str(py.Get(cold, "cached_tokens")) != "0" ||
		py.Str(py.Get(cached, "cached_tokens")) != "12992" || py.Str(py.Get(cached, "processed_tokens")) != "12" {
		t.Errorf("prefill %v", prefill[0])
	}
	sent := false
	for _, request := range b.llm.requests {
		content, _ := firstContent(request.body).(string)
		sent = sent || strings.Contains(content, "repo-a.txt")
	}
	if !sent {
		t.Errorf("the prefill file was not sent")
	}
	missing := b.run("bench", "--prefill", filepath.Join(b.root, "absent.txt"))
	failed(t, missing)
	contains(t, missing.Stderr, "absent.txt")
}

func TestVastBenchFailuresKeepTheReportShapeAndExitNonzero(t *testing.T) {
	b := newBench(t)
	b.llm.answer, b.llm.tool, b.llm.cache = "154", false, false
	b.record("glm-abl-4xa100", false)
	result := b.run("bench", "--json")
	if result.Code != 1 {
		t.Fatalf("exit %d: %s", result.Code, result.Stderr)
	}
	lacks(t, result.Stdout+result.Stderr, "may still be billing")
	report := gputest.Object(t, result.Stdout)
	if py.Get(report, "pass") != false {
		t.Errorf("passed")
	}
	tests := at(report, "tests")
	if py.Get(at(tests, "reasoning"), "pass") != false || py.Str(py.Get(at(tests, "reasoning"), "answer")) != "154" {
		t.Errorf("reasoning %v", at(tests, "reasoning"))
	}
	if py.Get(at(tests, "tool_call"), "pass") != false || py.Get(at(tests, "tool_call"), "name") != nil {
		t.Errorf("tool_call %v", at(tests, "tool_call"))
	}
	if py.Get(at(tests, "decode"), "pass") != true {
		t.Errorf("decode %v", at(tests, "decode"))
	}
	if first := list(tests, "prefill")[0]; py.Get(first, "pass") != false || py.Get(first, "cache_hit") != false {
		t.Errorf("prefill %v", first)
	}
	if py.Get(report, "server") != nil {
		t.Errorf("server %v", py.Get(report, "server"))
	}
	contains(t, py.Str(py.Get(report, "server_note")), "no kit SSH config")
	if got := b.log("ssh.log"); got != "" {
		t.Errorf("ssh called: %q", got)
	}
	if len(b.reports()) != 1 {
		t.Errorf("reports %v", b.reports())
	}
}

func TestVastBenchNeedsARecordedInstanceAndAnAnsweringTunnel(t *testing.T) {
	b := newBench(t)
	result := b.run("bench")
	failed(t, result)
	contains(t, result.Stderr, "no recorded instance")
	b.record("glm-abl-4xa100", true)
	b.env = withEnv(b.env, "VAST_LLM_PORT="+strconv.Itoa(closedPort(t)))
	down := b.run("bench")
	failed(t, down)
	contains(t, down.Stderr, "does not answer")
	lacks(t, down.Stderr, "Traceback")
	lacks(t, down.Stdout+down.Stderr, "may still be billing")
	if len(b.llm.requests) != 0 {
		t.Errorf("requests %d", len(b.llm.requests))
	}
	if gputest.Exists(filepath.Join(b.stateDir, "bench")) {
		t.Errorf("a bench directory was made")
	}
}

// ComponentTests: the opt-in component: file-only install of launcher, kit and the Pi package. The Python suite ran
// the installer (BootstrapApp.apply_install with every subprocess and credential read refused); here the Go planner
// the installer will call (tools/gpu/internal/install) plans and applies, the manifest checked as TOML.

type componentManifest struct {
	Components map[string]struct {
		Kind string `toml:"kind"`
	} `toml:"components"`
	Defaults struct {
		Components map[string][]string `toml:"components"`
	} `toml:"defaults"`
}

func readManifest(t *testing.T) componentManifest {
	var manifest componentManifest
	if _, err := toml.DecodeFile(gputest.Path("installer/manifest.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

// componentHome is a temporary home and the environment a component install reads (VAST_API_KEY may be exported by
// the developer's own secrets.zsh: never let a real key into these tests).
type componentHome struct {
	t       *testing.T
	home    string
	environ map[string]string
}

func newComponentHome(t *testing.T) *componentHome {
	home := mkdir(t, filepath.Join(gputest.Root(t), "home with spaces"))
	return &componentHome{t, home, map[string]string{"HOME": home, "PATH": systemPath(), "PI_CODING_AGENT_DIR": "",
		"VAST_LLM_PORT": "18081", "VAST_API_KEY": ""}}
}

func (h *componentHome) planner() *install.Planner {
	return install.NewPlanner(gputest.Repo(), h.home, h.environ)
}

// install syncs the components in order as the installer does: under the configuration lock (not on a dry run),
// each renamed kit's former directories moved first, then each kit planned and (not on a dry run) applied. It
// returns what it logged.
func (h *componentHome) install(dry bool, components ...string) string {
	h.t.Helper()
	var log strings.Builder
	planner := h.planner()
	if !dry {
		release := common.ConfigurationLock(h.environ, []string{h.home, install.AgentDir(h.environ, h.home)})
		defer release()
	}
	for _, component := range components {
		planner.Migrate(component, dry, func(line string) { log.WriteString(line + "\n") })
	}
	for _, component := range components {
		writes := planner.Plan(component)
		if !dry {
			planner.Apply(writes, component)
		}
	}
	return log.String()
}

func (h *componentHome) clean(kit string) {
	h.t.Helper()
	if writes := h.planner().Plan(kit); len(writes) != 0 {
		var paths []string
		for _, write := range writes {
			paths = append(paths, write.Path)
		}
		h.t.Errorf("%s plans writes after the install: %v", kit, paths)
	}
}

func TestVastComponentOptInAndDeclared(t *testing.T) {
	manifest := readManifest(t)
	if manifest.Components["vast-llm"].Kind != "sync_gpu_kit" {
		t.Errorf("kind %q", manifest.Components["vast-llm"].Kind)
	}
	for _, platform := range []string{"darwin", "linux", "default"} {
		if slices.Contains(manifest.Defaults.Components[platform], "vast-llm") {
			t.Errorf("vast-llm is a %s default", platform)
		}
	}
	baseline := gputest.LoadFile(t, gputest.Path("dotfiles/pi/.pi/agent/settings.json"))
	found := false
	for _, item := range list(baseline, "packages") {
		found = found || py.Eq(item, py.NewObject("source", "./packages/pi-gpu", "extensions", []any{}))
	}
	if !found { // the kits' package (#174)
		t.Errorf("the baseline lacks the inactive pi-gpu package")
	}
}

func TestVastComponentInstallIsFileOnlyIdempotentAndEnablesPi(t *testing.T) {
	h := newComponentHome(t)
	agent := mkdir(t, filepath.Join(h.home, ".pi/agent"))
	gputest.Write(t, filepath.Join(agent, "models.json"), `{"providers": {"zai": {"apiKey": "keep-me"}}}`)
	h.install(false, "vast-llm")
	code := filepath.Join(h.home, ".local/share/vast-llm")
	spec := install.LoadSpec(install.SpecPath(gputest.Repo()))
	for _, file := range spec.Files("vast-llm") {
		if gputest.Read(t, filepath.Join(code, file.Name)) != gputest.Read(t, gputest.Path(file.Path)) {
			t.Errorf("%s differs from %s", file.Name, file.Path)
		}
		info, _ := os.Stat(filepath.Join(code, file.Name))
		if (info.Mode()&0o111 != 0) != file.Executable {
			t.Errorf("%s: mode %o", file.Name, info.Mode())
		}
	}
	// The generic layer's helpers, never another provider's files (no cross-provider reach-over).
	if !gputest.IsFile(filepath.Join(code, "lib/flow.sh")) || gputest.Exists(filepath.Join(code, "lib/proxy.sh")) {
		t.Errorf("wrong helpers installed")
	}
	for _, name := range install.PackageFiles {
		if gputest.Read(t, filepath.Join(agent, "packages/pi-gpu", name)) != gputest.Read(t, gputest.Path("pi-packages/pi-gpu/"+name)) {
			t.Errorf("package file %s differs", name)
		}
	}
	// The shared runner its index.ts imports comes with the kit.
	if gputest.Read(t, filepath.Join(agent, "packages/pi-gpu/gpu-job.ts")) != gputest.Read(t, gputest.Path("pi-packages/pi-gpu/gpu-job.ts")) {
		t.Errorf("gpu-job.ts differs")
	}
	settingsPackages := list(gputest.LoadFile(t, filepath.Join(agent, "settings.json")), "packages")
	if !slices.ContainsFunc(settingsPackages, func(item any) bool {
		return py.Eq(item, py.NewObject("source", "./packages/pi-gpu", "extensions", []any{"index.ts"}))
	}) {
		t.Errorf("packages %v", settingsPackages)
	}
	models := at(gputest.LoadFile(t, filepath.Join(agent, "models.json")), "providers")
	if !py.Eq(py.Get(models, "zai"), py.NewObject("apiKey", "keep-me")) {
		t.Errorf("zai %v", py.Get(models, "zai"))
	}
	if got := py.Get(at(models, "vast"), "baseUrl"); got != "http://127.0.0.1:18081/v1" {
		t.Errorf("baseUrl %v", got)
	}
	if gputest.Exists(filepath.Join(h.home, ".local/state/vast-llm")) {
		t.Errorf("the install made a state directory")
	}
	h.clean("vast-llm")
	// The installed launcher works without the checkout (its own copy of the shared helper).
	result := runLauncher(t, []string{"HOME=" + h.home, "PATH=" + shimDir(t, gputest.Root(t)) + ":" + systemPath()}, "",
		filepath.Join(h.home, ".local/bin/vast-llm"), "profiles")
	ok(t, result)
	contains(t, result.Stdout, "glm-abl-4xrtx6000d")
}

func TestVastComponentModelsJoinAnExistingModelScope(t *testing.T) {
	h := newComponentHome(t)
	agent := mkdir(t, filepath.Join(h.home, ".pi/agent"))
	gputest.Write(t, filepath.Join(agent, "settings.json"), `{"enabledModels": ["zai/glm-5.3-flash", "colab/x"]}`)
	h.install(false, "vast-llm")
	if got := py.Get(gputest.LoadFile(t, filepath.Join(agent, "settings.json")), "enabledModels"); !py.Eq(got,
		[]any{"zai/glm-5.3-flash", "colab/x", "vast/*"}) {
		t.Errorf("enabledModels %v", got)
	}
	h.clean("vast-llm")                                                                // added once, then stable
	if common.AllowModels(py.NewObject("theme", "x"), "vast/*").Has("enabledModels") { // no scope: Pi offers every model
		t.Errorf("a scope was added to an unscoped settings")
	}
}

func TestVastComponentBothKitsInstalledTogetherAreIdempotent(t *testing.T) {
	h := newComponentHome(t)
	agent := mkdir(t, filepath.Join(h.home, ".pi/agent"))
	gputest.Write(t, filepath.Join(agent, "settings.json"),
		`{"theme": "keep", "packages": ["npm:first@1", {"source": "./packages/pi-gpu", "extensions": []}, "npm:last@1"]}`)
	for range 2 {
		h.install(false, "colab-llm", "vast-llm")
	}
	settings := gputest.LoadFile(t, filepath.Join(agent, "settings.json"))
	if !py.Eq(py.Get(settings, "packages"), gputest.Loads(t,
		`["npm:first@1", {"source": "./packages/pi-gpu", "extensions": ["index.ts"]}, "npm:last@1"]`)) {
		t.Errorf("packages %v", py.Get(settings, "packages"))
	}
	if py.Get(settings, "theme") != "keep" {
		t.Errorf("theme %v", py.Get(settings, "theme"))
	}
	h.clean("colab-llm")
	h.clean("vast-llm")
	// The helper: in place, deduplicated, appended only when absent (loading the one extension), and a former
	// per-kit extension (#227) dropped from the filter.
	for _, item := range [][2]string{
		{`{"packages": ["a", {"source": "./packages/pi-gpu", "extensions": []}, {"source": "./packages/pi-gpu"}]}`,
			`["a", {"source": "./packages/pi-gpu", "extensions": ["index.ts"]}]`},
		{`{}`, `[{"source": "./packages/pi-gpu", "extensions": ["index.ts"]}]`},
		{`{"packages": [{"source": "./packages/pi-gpu", "extensions": ["colab/index.ts", "x.ts"]}]}`,
			`[{"source": "./packages/pi-gpu", "extensions": ["x.ts", "index.ts"]}]`}} {
		if got := py.Get(install.EnableGPUKit(gputest.Object(t, item[0]), "vast"), "packages"); !py.Eq(got, gputest.Loads(t, item[1])) {
			t.Errorf("EnableGPUKit(%s) = %v", item[0], got)
		}
	}
}

func TestVastComponentColabAndVastScopesJoinInEitherOrder(t *testing.T) {
	for _, item := range []struct {
		order    []string
		expected string
	}{{[]string{"colab-llm", "vast-llm"}, `["zai/glm-5.3-flash", "colab/x", "colab/*", "vast/*"]`},
		{[]string{"vast-llm", "colab-llm"}, `["zai/glm-5.3-flash", "colab/x", "vast/*", "colab/*"]`}} {
		h := newComponentHome(t)
		agent := mkdir(t, filepath.Join(h.home, ".pi/agent"))
		gputest.Write(t, filepath.Join(agent, "settings.json"), `{"enabledModels": ["zai/glm-5.3-flash", "colab/x"]}`)
		for range 2 { // the second pass must change nothing
			for _, component := range item.order {
				h.install(false, component)
			}
		}
		if got := py.Get(gputest.LoadFile(t, filepath.Join(agent, "settings.json")), "enabledModels"); !py.Eq(got, gputest.Loads(t, item.expected)) {
			t.Errorf("%v: enabledModels %v", item.order, got)
		}
		h.clean("colab-llm")
		h.clean("vast-llm")
	}
}

// assertKey compares a key file without ever printing its content (a failure must not leak a real key).
func assertKey(t *testing.T, path, expected string) {
	t.Helper()
	if gputest.Read(t, path) != expected {
		t.Errorf("%s does not hold the expected fixture (content not shown)", filepath.Base(path))
	}
}

func TestVastComponentAPIKeyComesFromZshSecrets(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed")
	}
	h := newComponentHome(t)
	key := filepath.Join(h.home, ".config/vastai/vast_api_key")
	secrets := filepath.Join(h.home, ".config/zsh/secrets.zsh")
	gputest.Write(t, secrets, `export VAST_API_KEY="replace-me"`+"\n")
	h.install(false, "vast-llm")
	if gputest.Exists(key) {
		t.Errorf("the template placeholder is not a key")
	}
	gputest.Write(t, secrets, `export VAST_API_KEY="fixture-vast-key"`+"\n")
	h.install(false, "vast-llm")
	assertKey(t, key, "fixture-vast-key")
	if info, _ := os.Stat(key); info.Mode().Perm() != 0o600 {
		t.Errorf("key mode %o", info.Mode().Perm())
	}
	lacks(t, gputest.Read(t, filepath.Join(h.home, ".local/share/vast-llm/.loomatic-managed.json")), "fixture-vast-key")
	h.clean("vast-llm")
	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, write := range h.planner().Plan("vast-llm") {
		paths = append(paths, write.Path)
	}
	if !reflect.DeepEqual(paths, []string{key}) { // permissions are restored too
		t.Errorf("writes %v", paths)
	}
}

func TestVastComponentAPIKeyFromEnvironmentAndLeftAloneWithoutOne(t *testing.T) {
	h := newComponentHome(t)
	key := filepath.Join(h.home, ".config/vastai/vast_api_key")
	gputest.Write(t, key, "set-by-the-cli")
	h.install(false, "vast-llm") // no secrets file, no VAST_API_KEY: the CLI's own key stays
	assertKey(t, key, "set-by-the-cli")
	h.environ["VAST_API_KEY"] = "fixture-env-key"
	h.install(false, "vast-llm")
	assertKey(t, key, "fixture-env-key")
	if info, _ := os.Stat(key); info.Mode().Perm() != 0o600 {
		t.Errorf("key mode %o", info.Mode().Perm())
	}
}

func TestVastComponentDryRunWritesNothing(t *testing.T) {
	h := newComponentHome(t)
	h.install(true, "vast-llm")
	var files []string
	_ = filepath.WalkDir(h.home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if len(files) != 0 {
		t.Errorf("a dry run wrote %v", files)
	}
}

func TestVastComponentModifiedInstalledFileIsPreserved(t *testing.T) {
	h := newComponentHome(t)
	h.install(false, "vast-llm")
	launcher := filepath.Join(h.home, ".local/share/vast-llm/vast-llm")
	gputest.Write(t, launcher, "local edit")
	if !raises("ValueError", func() { h.planner().Plan("vast-llm") }) {
		t.Errorf("a modified file was not refused")
	}
	if gputest.Read(t, launcher) != "local edit" {
		t.Errorf("the local edit was lost")
	}
}

func TestVastComponentHonorsPiCodingAgentDir(t *testing.T) {
	h := newComponentHome(t)
	custom := filepath.Join(h.home, "custom agent")
	h.environ["PI_CODING_AGENT_DIR"] = custom
	h.install(false, "vast-llm")
	for _, name := range []string{"packages/pi-gpu/index.ts", "packages/pi-gpu/gpu-job.ts"} {
		if !gputest.IsFile(filepath.Join(custom, name)) {
			t.Errorf("missing %s", name)
		}
	}
	if !at(gputest.LoadFile(t, filepath.Join(custom, "models.json")), "providers").Has("vast") {
		t.Errorf("no vast provider in the custom agent")
	}
	if gputest.Exists(filepath.Join(h.home, ".pi/agent/packages")) {
		t.Errorf("the default agent got packages")
	}
}

// GuardTests: remote/guard.py (it stays Python: it runs on the instance) against a local fake Vast API.

type apiCall struct {
	method, path, auth string
	body               []byte
}

type fakeVastAPI struct {
	mutex        sync.Mutex
	calls        []apiCall
	deleteStatus int
	metrics      *string
}

func (f *fakeVastAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mutex.Lock()
	f.calls = append(f.calls, apiCall{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), body})
	metrics, deleteStatus := f.metrics, f.deleteStatus
	f.mutex.Unlock()
	if r.Method == http.MethodGet && r.URL.Path == "/metrics" {
		if metrics == nil {
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(*metrics)))
		w.WriteHeader(200)
		_, _ = io.WriteString(w, *metrics)
		return
	}
	status, reply := 200, any(map[string]any{"success": true})
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v0/instances/77/":
		reply = map[string]any{"instances": map[string]any{"id": 77, "actual_status": "running"}}
	case r.Method == http.MethodGet: // the container key is scoped to its instance: listing is refused
		status, reply = 401, map[string]any{}
	case r.Method == http.MethodDelete:
		status, reply = deleteStatus, map[string]any{"success": deleteStatus == 200}
	}
	data, _ := json.Marshal(reply)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

type guardCase struct {
	t              *testing.T
	python, remote string
	deadline, idle string
	api            *fakeVastAPI
	env            []string
}

func newGuard(t *testing.T) *guardCase {
	python := realPython(t)
	root := gputest.Root(t)
	// On the instance, the shared watch.py is pushed next to guard.py.
	remote := mkdir(t, filepath.Join(root, "remote"))
	gputest.Copy(t, filepath.Join(vastKit, "remote/guard.py"), filepath.Join(remote, "guard.py"))
	gputest.Copy(t, filepath.Join(remoteDir, "watch.py"), filepath.Join(remote, "watch.py"))
	api := &fakeVastAPI{deleteStatus: 200}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: api}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	g := &guardCase{t: t, python: python, remote: remote, deadline: filepath.Join(root, "deadline"),
		idle: filepath.Join(root, "idle"), api: api}
	g.env = []string{"PATH=" + systemPath(), "HOME=" + root, "CONTAINER_API_KEY=secret-token",
		fmt.Sprintf("VAST_LLM_GUARD_API=http://127.0.0.1:%d/api", port), "VAST_LLM_GUARD_DEADLINE=" + g.deadline,
		"VAST_LLM_GUARD_IDLE=" + g.idle, fmt.Sprintf("VAST_LLM_GUARD_METRICS=http://127.0.0.1:%d/metrics", port),
		"VAST_LLM_GUARD_POLL=0.05"}
	return g
}

func (g *guardCase) guard(instance string, args ...string) gputest.Result {
	g.t.Helper()
	return runLauncher(g.t, g.env, "", append([]string{g.python, "-I", filepath.Join(g.remote, "guard.py"), instance}, args...)...)
}

func (g *guardCase) calls() []apiCall {
	g.api.mutex.Lock()
	defer g.api.mutex.Unlock()
	return slices.Clone(g.api.calls)
}

// reason is the last destroy event's reason in the guard's JSON lines.
func guardReason(t *testing.T, result gputest.Result) string {
	reason := ""
	for _, line := range py.SplitLines(result.Stdout) {
		if strings.Contains(line, `"destroy"`) {
			reason = py.Str(py.Get(gputest.Loads(t, line), "reason"))
		}
	}
	return reason
}

func nowPlus(seconds int64) string { return strconv.FormatInt(time.Now().Unix()+seconds, 10) }

func TestVastGuardDestroysExactInstanceAtDeadlineWithoutPrintingKey(t *testing.T) {
	g := newGuard(t)
	gputest.Write(t, g.deadline, nowPlus(-1))
	result := g.guard("77")
	ok(t, result)
	calls := g.calls()
	if len(calls) != 1 || calls[0].method != "DELETE" || calls[0].path != "/api/v0/instances/77/" || calls[0].auth != "Bearer secret-token" {
		t.Errorf("calls %+v", calls)
	}
	lacks(t, result.Stdout+result.Stderr, "secret-token")
}

func TestVastGuardMissingDeadlineFiresInsteadOfRunningForever(t *testing.T) {
	g := newGuard(t)
	ok(t, g.guard("77"))
	if calls := g.calls(); len(calls) == 0 || calls[0].method != "DELETE" {
		t.Errorf("calls %+v", calls)
	}
}

func TestVastGuardFailedDestroyFallsBackToStopAndSaysDiskBills(t *testing.T) {
	g := newGuard(t)
	gputest.Write(t, g.deadline, "0")
	g.api.deleteStatus = 500
	result := g.guard("77")
	if result.Code != 1 {
		t.Errorf("exit %d", result.Code)
	}
	calls := g.calls()
	var methods []string
	for _, call := range calls {
		methods = append(methods, call.method)
	}
	if !reflect.DeepEqual(methods, []string{"DELETE", "DELETE", "DELETE", "PUT"}) {
		t.Fatalf("methods %v", methods)
	}
	if !py.Eq(gputest.Loads(t, string(calls[3].body)), py.NewObject("state", "stopped")) {
		t.Errorf("stop body %s", calls[3].body)
	}
	contains(t, result.Stdout, "disk still bills")
}

func TestVastGuardIdleServerIsDestroyed(t *testing.T) {
	g := newGuard(t)
	gputest.Write(t, g.deadline, nowPlus(600))
	gputest.Write(t, g.idle, "0.005") // 0.3 s
	metrics := "# HELP x\nllamacpp:prompt_tokens_total 120\nllamacpp:tokens_predicted_total 40\nllamacpp:requests_processing 0\n"
	g.api.metrics = &metrics
	result := g.guard("77")
	ok(t, result)
	if reason := guardReason(t, result); reason != "idle" {
		t.Errorf("reason %q", reason)
	}
	calls := g.calls()
	if last := calls[len(calls)-1]; last.method != "DELETE" || last.path != "/api/v0/instances/77/" {
		t.Errorf("last call %+v", last)
	}
}

func TestVastGuardBusyServerWaitsForTheDeadline(t *testing.T) {
	g := newGuard(t)
	gputest.Write(t, g.deadline, nowPlus(2))
	gputest.Write(t, g.idle, "0.005")
	metrics := "vllm:num_requests_running{model_name=\"m\"} 1\nvllm:prompt_tokens_total{model_name=\"m\"} 5\n"
	g.api.metrics = &metrics
	if reason := guardReason(t, g.guard("77")); reason != "deadline" {
		t.Errorf("reason %q", reason)
	}
}

func TestVastGuardIdleClockWaitsUntilTheServerAnswers(t *testing.T) {
	g := newGuard(t)
	gputest.Write(t, g.deadline, nowPlus(2))
	gputest.Write(t, g.idle, "0.005") // metrics nil: setup or loading, the server does not answer yet
	if reason := guardReason(t, g.guard("77")); reason != "deadline" {
		t.Errorf("reason %q", reason)
	}
}

func TestVastGuardStatusReadsThisInstanceWithTheInstanceScopedKey(t *testing.T) {
	g := newGuard(t)
	result := g.guard("77", "--status")
	ok(t, result)
	if calls := g.calls(); calls[0].method != "GET" || calls[0].path != "/api/v0/instances/77/" {
		t.Errorf("calls %+v", calls)
	}
	contains(t, result.Stdout, `"reads_this_instance": true`)
	lacks(t, result.Stdout+result.Stderr, "secret-token")
}

func TestVastGuardStatusFailsForAnotherInstance(t *testing.T) {
	g := newGuard(t)
	result := g.guard("78", "--status")
	if result.Code != 1 {
		t.Errorf("exit %d", result.Code)
	}
	contains(t, result.Stdout, `"reads_this_instance": false`)
}

// VastPiExtensionTests: /gpu vast with offline fakes (node runs the real Pi extension; its ~/.local/bin/loomgpu is
// the shim, so the Go interface answers it): a reattached job reports without changing the model; only an
// explicit successful `up` switches to the instance it started.

var piGPUIndex = gputest.Path("pi-packages/pi-gpu/index.ts")

// loomux backend --json answers rex; loomux-job's `run` runs the job in the foreground (as the real one, from its own
// environment: the job sees only what the runner's allowlist passes), `status` answers from the recorded state.
const fakeMux = "#!/usr/bin/env bash\necho '{\"backend\": \"rex\"}'\n"

const fakeMuxJob = `#!/usr/bin/env bash
dir=${FAKE_MUX_DIR:?}; mkdir -p "$dir"
action=$1 name=$2; shift 2
case "$action" in
  run) while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done; shift
       "$@" >"$dir/$name.out" 2>&1; echo done >"$dir/$name.state" ;;
  status) [ -f "$dir/$name.state" ] || { echo "loomux-job status: no job named $name" >&2; exit 1; }
          printf '{"jobs": [{"name": "%s", "state": "%s"}]}\n' "$name" "$(cat "$dir/$name.state")" ;;
  stop) [ -f "$dir/$name.state" ] || { echo "$name: no such job"; exit 1; }; echo stopped >"$dir/$name.state" ;;
esac
`

const fakeVastLauncher = `#!/usr/bin/env bash
echo "fake vast-llm $*"
exit "${VAST_LLM_FAKE_RC:-0}"  # VAST_LLM_*: the runner passes the kit's prefix to a job, not FAKE_*
`

// piVastDriver loads the real extension with a Pi API that records notices and model switches.
const piVastDriver = `
import { renameSync, rmSync } from "node:fs";
import { pathToFileURL } from "node:url";
const [, , index, mode, command = ""] = process.argv;
const handlers = new Map();
const commands = new Map();
const notices = [];
const switches = [];
const pi = {
  on: (name, handler) => handlers.set(name, handler),
  registerCommand: (name, definition) => commands.set(name, definition),
  setModel: async (model) => { switches.push(model.id); },
};
const ctx = {
  hasUI: true,
  cwd: process.cwd(),
  ui: {
    setWidget() {},
    notify: (message, level = "info") => notices.push({ message, level }),
    confirm: async () => true,
  },
  modelRegistry: { find: (provider, id) => (provider === "vast" && id ? { provider, id } : undefined) },
};
(await import(pathToFileURL(index).href)).default(pi);
// What changes in the home once the module has loaded: ["mv", FROM, TO] or ["rm", PATH] steps.
for (const step of JSON.parse(process.env.AFTER_LOAD || "[]")) step[0] === "rm" ? rmSync(step[1]) : renameSync(step[1], step[2]);
if (mode === "complete") {
  process.stdout.write(JSON.stringify({ completions: commands.get("gpu").getArgumentCompletions(command) }) + "\n");
  process.exit(0);
}
if (mode === "reattach") await handlers.get("session_start")({}, ctx);
else await commands.get("gpu").handler(` + "`vast ${command}`" + `, ctx);
const deadline = Date.now() + 20000;
while (notices.length === 0 && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 50));
await new Promise(resolve => setTimeout(resolve, 300)); // a model switch follows its notice in the same tick
await handlers.get("session_shutdown")({}, ctx);
process.stdout.write(JSON.stringify({ notices, switches }) + "\n");
process.exit(0);
`

type piVastCase struct {
	t                              *testing.T
	node, root, home, state, fakes string
	profiles, driver, path         string
	// afterLoad: the driver's AFTER_LOAD steps (what changes once the extension has loaded).
	afterLoad string
}

func newPiVast(t *testing.T) *piVastCase {
	node := nodeBinary(t)
	root := gputest.Root(t)
	c := &piVastCase{t: t, node: node, root: root, home: filepath.Join(root, "home with spaces"), fakes: filepath.Join(root, "fakes")}
	c.state = filepath.Join(c.home, ".local/state/vast-llm")
	mkdir(t, c.state)
	gputest.Executable(t, filepath.Join(c.home, ".local/bin/vast-llm"), fakeVastLauncher)
	gputest.Executable(t, filepath.Join(c.fakes, "loomux"), fakeMux)
	gputest.Executable(t, filepath.Join(c.fakes, "loomux-job"), fakeMuxJob)
	c.profiles = filepath.Join(root, "profiles.json")
	gputest.Write(t, c.profiles, `{"profiles": {"p1": {"model": "m1", "served": "vast-p1"}}}`)
	// The installed kit /gpu finds: its launcher next to its receipt, and the provider interface ~/.local/bin/loomgpu.
	code := filepath.Join(c.home, ".local/share/vast-llm")
	gputest.Executable(t, filepath.Join(code, "vast-llm"), "#!/bin/sh\nexit 0\n")
	gputest.Write(t, filepath.Join(code, ".loomatic-managed.json"), "{}")
	installedCommand(t, c.home, "loomgpu")
	c.driver = filepath.Join(root, "drive-vast.mjs")
	gputest.Write(t, c.driver, piVastDriver)
	c.path = piPath(t, c.fakes, node, shimDir(t, root))
	return c
}

func (c *piVastCase) jobRecord(command, log, served string) {
	record := py.NewObject("run", "vast-llm-1-2", "job", "vast-llm", "backend", "rex", "command", command, "args",
		[]any{command, "p1"})
	if served != "" {
		record.Set("served", served)
	}
	gputest.JSON(c.t, filepath.Join(c.state, "job.json"), record)
	gputest.Write(c.t, filepath.Join(c.state, "job.log"), log)
}

func (c *piVastCase) runExtension(mode, command, rc string) py.Object {
	c.t.Helper()
	env := []string{"HOME=" + c.home, "PATH=" + c.path,
		"VAST_LLM_PROFILES=" + c.profiles, "VAST_LLM_FAKE_RC=" + rc, "FAKE_MUX_DIR=" + filepath.Join(c.root, "mux"),
		"AFTER_LOAD=" + c.afterLoad}
	result := gputest.Run(c.t, env, "", "", 90*time.Second, c.node, c.driver, piGPUIndex, mode, command)
	if result.Code != 0 {
		c.t.Fatalf("exit %d: %s", result.Code, py.Slice(result.Stderr, -2000, py.NoEnd))
	}
	return gputest.Object(c.t, result.Stdout)
}

func levels(out py.Object) []any {
	var levels []any
	for _, notice := range list(out, "notices") {
		levels = append(levels, py.Get(notice, "level"))
	}
	return levels
}

func TestVastPiReattachedSuccessReportsAndKeepsTheModel(t *testing.T) {
	c := newPiVast(t)
	c.jobRecord("up", "fake up\n[vast-llm] exit 0\n", "vast-p1")
	out := c.runExtension("reattach", "", "0")
	if len(list(out, "switches")) != 0 {
		t.Errorf("switches %v", py.Get(out, "switches"))
	}
	if !py.Eq(py.Get(out, "notices"), []any{py.NewObject("message", "vast up: ready", "level", "info")}) {
		t.Errorf("notices %v", py.Get(out, "notices"))
	}
	if gputest.Exists(filepath.Join(c.state, "job.json")) { // consumed once reported
		t.Errorf("the job record is left")
	}
}

func TestVastPiReattachedFailureWarnsAndKeepsTheModel(t *testing.T) {
	c := newPiVast(t)
	c.jobRecord("up", "fake up\n[vast-llm] exit 1\n", "vast-p1")
	out := c.runExtension("reattach", "", "0")
	if len(list(out, "switches")) != 0 || !reflect.DeepEqual(levels(out), []any{"warning"}) {
		t.Errorf("out %v", out)
	}
}

func TestVastPiExplicitUpSwitchesToTheStartedModelOnSuccess(t *testing.T) {
	c := newPiVast(t)
	out := c.runExtension("command", "up p1 123 2", "0")
	if !py.Eq(py.Get(out, "switches"), []any{"vast-p1"}) ||
		!py.Eq(py.Get(out, "notices"), []any{py.NewObject("message", "vast up: ready", "level", "info")}) {
		t.Errorf("out %v", out)
	}
}

func TestVastPiExplicitUpFailureKeepsTheModel(t *testing.T) {
	c := newPiVast(t)
	out := c.runExtension("command", "up p1 123 2", "1")
	if len(list(out, "switches")) != 0 || !reflect.DeepEqual(levels(out), []any{"warning"}) {
		t.Errorf("out %v", out)
	}
}

func TestVastPiExplicitJobWithoutAServedModelKeepsTheModel(t *testing.T) {
	c := newPiVast(t)
	out := c.runExtension("command", "prepare", "0")
	if len(list(out, "switches")) != 0 ||
		!py.Eq(py.Get(out, "notices"), []any{py.NewObject("message", "vast prepare: ready", "level", "info")}) {
		t.Errorf("out %v", out)
	}
}

// #334: for one release the extension runs the former ~/.local/bin/gpu-provider where loomgpu is not there (a Pi sync
// that brought the new package to a home whose kit has not built loomgpu yet).
func TestVastPiRunsTheFormerProviderCommandWhereLoomgpuIsNotThere(t *testing.T) {
	c := newPiVast(t)
	uninstalledCommand(t, c.home, "loomgpu")
	installedCommand(t, c.home, "gpu-provider")
	out := c.runExtension("command", "up p1 123 2", "0")
	if !py.Eq(py.Get(out, "switches"), []any{"vast-p1"}) ||
		!py.Eq(py.Get(out, "notices"), []any{py.NewObject("message", "vast up: ready", "level", "info")}) {
		t.Errorf("out %v", out)
	}
}

// PR #354 review: the extension resolves the provider interface on every call, not once at load. A Pi that loaded while
// only the former gpu-provider was there (a Pi sync ahead of the kit) runs loomgpu once a later sync builds it, and keeps
// working when the gpu-provider link is then removed: its plan and its completions.
func TestVastPiPicksUpALoomgpuInstalledAfterItLoaded(t *testing.T) {
	c := newPiVast(t)
	bin := filepath.Join(c.home, ".local/bin")
	later := filepath.Join(bin, ".loomgpu-later")
	if err := os.Rename(filepath.Join(bin, "loomgpu"), later); err != nil {
		t.Fatal(err)
	}
	installedCommand(t, c.home, "gpu-provider")
	steps, _ := json.Marshal([][]string{{"mv", later, filepath.Join(bin, "loomgpu")}, {"rm", filepath.Join(bin, "gpu-provider")}})
	c.afterLoad = string(steps)
	out := c.runExtension("command", "up p1 123 2", "0")
	if !py.Eq(py.Get(out, "switches"), []any{"vast-p1"}) ||
		!py.Eq(py.Get(out, "notices"), []any{py.NewObject("message", "vast up: ready", "level", "info")}) {
		t.Errorf("plan: out %v", out)
	}
	// The same swap again for the completions (the home is back to its state before the extension loaded).
	if err := os.Rename(filepath.Join(bin, "loomgpu"), later); err != nil {
		t.Fatal(err)
	}
	installedCommand(t, c.home, "gpu-provider")
	out = c.runExtension("complete", "vast up ", "0")
	if got := list(out, "completions"); len(got) == 0 {
		t.Errorf("completions: out %v", out)
	}
}

// PR #354 review: a ~/.local/bin/loomgpu that is not an executable regular file (no x bit, a directory) is not the
// interface: the extension runs the former gpu-provider instead.
func TestVastPiSkipsALoomgpuThatIsNotAnExecutableFile(t *testing.T) {
	for _, kind := range []string{"no x bit", "a directory"} {
		t.Run(kind, func(t *testing.T) {
			c := newPiVast(t)
			uninstalledCommand(t, c.home, "loomgpu")
			loomgpu := filepath.Join(c.home, ".local/bin/loomgpu")
			if kind == "a directory" {
				mkdir(t, loomgpu)
			} else {
				gputest.Write(t, loomgpu, "#!/bin/sh\nexit 0\n")
				if err := os.Chmod(loomgpu, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			installedCommand(t, c.home, "gpu-provider")
			out := c.runExtension("command", "up p1 123 2", "0")
			if !py.Eq(py.Get(out, "switches"), []any{"vast-p1"}) {
				t.Errorf("out %v", out)
			}
		})
	}
}
