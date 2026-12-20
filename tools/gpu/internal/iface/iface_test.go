package iface

// The port of tools/gpu/tests/test_gpu_interface.py: the GPU kits' generic layer, tested once for every provider
// (#227): the provider interface Pi's /gpu calls and its billing guards (confirmation, deadline), the shared flow's
// guards (tools/gpu/lib/flow.sh), the one install spec (tools/gpu/install/kits.toml), and the layout rule that no
// provider reaches into another's files. No provider, network, credential or real home.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/gpu/internal/bench"
	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/eval"
	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/install"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

var profilesPaths = map[string]string{
	"colab": gputest.Path("tools/gpu/providers/colab/profiles.json"),
	"vast":  gputest.Path("tools/gpu/providers/vast/profiles.json"),
	"azure": gputest.Path("tools/gpu/providers/azure/profiles.json"),
}

// home is a temporary home with the given kits installed as /gpu sees them (their launcher, receipt and profiles).
type home struct {
	t    *testing.T
	path string
	ctx  Context
}

func newHome(t *testing.T, providers ...string) *home {
	t.Helper()
	path := filepath.Join(gputest.Root(t), "home with spaces")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range providers {
		code := filepath.Join(path, ".local/share", Lookup(name).Kit)
		kitName := Lookup(name).Kit
		gputest.Copy(t, gputest.Path("tools/gpu/providers/"+name+"/"+kitName), filepath.Join(code, kitName))
		gputest.Write(t, filepath.Join(code, install.ReceiptName), "{}\n") // the installer's ownership receipt
		if name == "colab" {
			gputest.Copy(t, profilesPaths["colab"], filepath.Join(path, ".config/colab-llm/profiles.json"))
		} else {
			gputest.Copy(t, profilesPaths[name], filepath.Join(code, "profiles.json"))
		}
		if name == "azure" {
			gputest.Copy(t, profilesPaths["vast"], filepath.Join(code, "vast-profiles.json"))
		}
	}
	return &home{t, path, Context{Home: path, Cwd: path, Env: map[string]string{}}}
}

func (h *home) plan(provider string, words ...string) (Action, error) {
	sub, args := "status", []string{}
	if len(words) > 0 {
		sub, args = words[0], words[1:]
	}
	return Plan(Lookup(provider), h.ctx, sub, args)
}

func (h *home) mustPlan(provider string, words ...string) Action {
	h.t.Helper()
	action, err := h.plan(provider, words...)
	if err != nil {
		h.t.Fatalf("plan %s %v: %v", provider, words, err)
	}
	return action
}

// cli runs loomgpu provider ARGS in the home (its working directory).
func (h *home) cli(args ...string) gputest.Result {
	var stdout, stderr bytes.Buffer
	deps := kit.Deps{Environ: []string{"PATH=" + gokit.SystemPath(), "HOME=" + h.path}, Stdout: &stdout,
		Stderr: &stderr}.Fill()
	ctx := Context{Home: h.path, Cwd: h.path, Env: deps.Env()}
	code := kit.Run(deps.Stderr, nil, func() int { return run(args, ctx, deps) })
	return gputest.Result{Code: code, Stdout: stdout.String(), Stderr: stderr.String()}
}

func firstProfile(t *testing.T, provider string) string {
	return py.Get(gputest.LoadFile(t, profilesPaths[provider]), "profiles").(py.Object).Keys()[0]
}

func refused(err error) bool {
	var r *Refused
	return errors.As(err, &r)
}

// BillingGuardTests: the guards every provider's paid steps go through, written once in the generic layer.

func paidSteps(t *testing.T) map[string]map[string][]string {
	vast, azure, colab := firstProfile(t, "vast"), firstProfile(t, "azure"), firstProfile(t, "colab")
	// One valid invocation of every paid subcommand (provisioning, extension) of every provider.
	return map[string]map[string][]string{
		"vast":  {"up": {"up", vast, "123", "2"}, "extend": {"extend", "2"}},
		"azure": {"up": {"up", azure, "2"}, "extend": {"extend", "2"}},
		"colab": {"start": {"start", "T4"}, "up": {"up", colab}, "load": {"load", colab}},
	}
}

func TestEveryPaidStepOfEveryProviderAsksForConfirmation(t *testing.T) {
	h := newHome(t, "colab", "vast", "azure")
	paid := paidSteps(t)
	for _, provider := range Providers {
		var subs []string
		for sub := range paid[provider.Name] {
			subs = append(subs, sub)
		}
		slices.Sort(subs)
		declared := slices.Sorted(slices.Values(provider.Paid))
		if !reflect.DeepEqual(subs, declared) {
			t.Errorf("%s: paid %v, want %v", provider.Name, declared, subs)
		}
	}
	for name, subs := range paid {
		for sub, words := range subs {
			action := h.mustPlan(name, words...)
			confirm, _ := py.Get(action, "confirm").(py.Object)
			if confirm == nil || !py.Truthy(py.Get(confirm, "title")) || !py.Truthy(py.Get(confirm, "body")) {
				t.Errorf("%s %s: no confirmation: %v", name, sub, action)
			}
			if kind := py.Get(action, "action"); kind != "job" && kind != "run" {
				t.Errorf("%s %s: action %v", name, sub, kind)
			}
		}
	}
}

func TestAnUnconfirmedPaidStepFailsClosed(t *testing.T) {
	h := newHome(t, "colab", "vast", "azure")
	// A provider whose planner forgot the confirmation never yields a runnable action.
	careless := &Provider{Name: "careless", Kit: "careless-llm", Title: "x", Subs: []string{"up"}, Usage: "usage",
		Paid: []string{"up"}, Release: "x", MaxHours: 1,
		Planner:   func(*Provider, Context, string, []string) Action { return Job([]string{"up"}, nil) },
		Completer: func(*Provider, Context, string) []string { return nil },
		Job:       func(*Provider, Context) py.Object { return py.NewObject() }}
	action, err := Plan(careless, h.ctx, "up", nil)
	var unconfirmed *Unconfirmed
	if !errors.As(err, &unconfirmed) || action != nil {
		t.Fatalf("Plan = %v, %v; want *Unconfirmed", action, err)
	}
}

func TestTheDeadlineIsRequiredAndCappedPerProvider(t *testing.T) {
	caps := map[string]float64{}
	for _, provider := range Providers {
		caps[provider.Name] = provider.MaxHours
	}
	if want := map[string]float64{"colab": 0, "vast": 72, "azure": 23}; !reflect.DeepEqual(caps, want) {
		t.Errorf("caps %v, want %v", caps, want)
	}
	text := func(value string) *string { return &value }
	for _, c := range []struct {
		value *string
		limit float64
		ok    bool
	}{{text("2"), 72, true}, {text("72"), 72, true}, {text("0.5"), 23, true}, {text("72.5"), 72, false},
		{text("24"), 23, false}, {text("0"), 72, false}, {text("-1"), 72, false}, {text(""), 72, false},
		{nil, 72, false}, {text("2h"), 72, false}, {text("1e2"), 72, false}, {text("100"), 0, true}} {
		if got := Hours(c.value, c.limit); got != c.ok {
			t.Errorf("Hours(%v, %v) = %v", c.value, c.limit, got)
		}
	}
	h := newHome(t, "colab", "vast", "azure")
	vast, azure := firstProfile(t, "vast"), firstProfile(t, "azure")
	for _, c := range []struct {
		name  string
		words []string
	}{{"vast", []string{"up", vast, "123"}}, {"vast", []string{"up", vast, "123", "73"}},
		{"vast", []string{"extend", "73"}}, {"azure", []string{"up", azure}}, {"azure", []string{"up", azure, "24"}},
		{"azure", []string{"extend", "23.5"}}} {
		if _, err := h.plan(c.name, c.words...); !refused(err) {
			t.Errorf("%s %v: %v, want a refusal", c.name, c.words, err)
		}
	}
}

func TestDestroyingAsksAndStopsTheRunningJobFirst(t *testing.T) {
	h := newHome(t, "colab", "vast", "azure")
	for _, c := range []struct{ name, verb string }{{"vast", "destroys"}, {"azure", "deletes"}} {
		action := h.mustPlan(c.name, "down")
		if py.Get(action, "stop") != "job" || !py.Eq(py.Get(action, "args"), []any{"down", "--yes"}) {
			t.Errorf("%s down: %v", c.name, action)
		}
		if body := py.Str(py.Get(py.Get(action, "confirm"), "body")); !strings.Contains(body, c.verb) {
			t.Errorf("%s down: body %q lacks %q", c.name, body, c.verb)
		}
	}
	// Ending Colab's spending needs no confirmation; it clears the job's widget, the launcher cancels the job.
	action := h.mustPlan("colab", "stop")
	if py.Get(action, "confirm") != nil || py.Get(action, "stop") != "clear" || !py.Eq(py.Get(action, "args"), []any{"stop"}) {
		t.Errorf("colab stop: %v", action)
	}
	if args := py.Get(h.mustPlan("colab", "down"), "args"); !py.Eq(args, []any{"stop"}) {
		t.Errorf("colab down args %v", args)
	}
}

func TestRefusedArgumentsNeverReachALauncher(t *testing.T) {
	h := newHome(t, "colab", "vast", "azure")
	vast, azure, colab := firstProfile(t, "vast"), firstProfile(t, "azure"), firstProfile(t, "colab")
	for _, c := range []struct {
		name  string
		words []string
	}{{"vast", []string{"up", "nope", "1", "3"}}, {"vast", []string{"up", vast, "abc", "3"}},
		{"vast", []string{"offers", "nope"}}, {"vast", []string{"bench", "/nonexistent/prompt.txt"}},
		{"vast", []string{"status", "extra"}}, {"vast", []string{"unknown"}}, {"azure", []string{"up", "nope", "2"}},
		{"azure", []string{"up", azure, "2", "--fast"}}, {"azure", []string{"quota", "nope"}},
		{"colab", []string{"up", "unknown"}}, {"colab", []string{"start", "H100"}}, {"colab", []string{"unknown"}},
		{"colab", []string{"up", colab, "extra"}}} {
		if _, err := h.plan(c.name, c.words...); !refused(err) {
			t.Errorf("%s %v: %v, want a refusal", c.name, c.words, err)
		}
	}
}

func TestTheSharedFlowNeverConfirmsWithoutATerminal(t *testing.T) {
	script := "KIT=kit KIT_ENV=KIT; . " + gputest.Quote(gputest.Path("tools/gpu/lib/flow.sh")) +
		`; confirm "Type the ID:" 42; echo confirmed`
	result := gputest.Bash(t, script)
	if result.Code == 0 {
		t.Errorf("confirm succeeded without a terminal")
	}
	if !strings.Contains(result.Stderr, "[kit] confirmation needs a terminal; pass --yes to confirm explicitly") {
		t.Errorf("stderr %q", result.Stderr)
	}
	if strings.Contains(result.Stdout, "confirmed") {
		t.Errorf("stdout %q", result.Stdout)
	}
}

func TestTheSharedFlowChecksTheDeadlineAgainstTheProvidersCap(t *testing.T) {
	flow := gputest.Quote(gputest.Path("tools/gpu/lib/flow.sh"))
	for _, c := range []struct {
		value, limit string
		ok           bool
	}{{"2", "72", true}, {"72", "72", true}, {"23.5", "23", false}, {"0", "72", false}, {"", "72", false},
		{"1;2", "72", false}, {"-3", "72", false}} {
		result := gputest.Bash(t, "KIT=kit KIT_ENV=KIT; . "+flow+`; hours_ok "$1" "$2"`, c.value, c.limit)
		if (result.Code == 0) != c.ok {
			t.Errorf("hours_ok %q %q: exit %d (%s)", c.value, c.limit, result.Code, result.Stderr)
		}
	}
	// The time left to the recorded deadline, as status and extend report it.
	state := filepath.Join(gputest.Root(t), "instance")
	gputest.Write(t, state, "deadline="+strconv.FormatInt(time.Now().Unix()+3600, 10)+"\n")
	result := gputest.Bash(t, "KIT=kit KIT_ENV=KIT STATE="+gputest.Quote(state)+"; . "+flow+`; hm "$(remaining)"`)
	if got := strings.TrimSpace(result.Stdout); !regexp.MustCompile(`^(0h59m|1h00m)$`).MatchString(got) {
		t.Errorf("remaining %q", got)
	}
}

// InterfaceTests: what Pi's /gpu reads from the interface: the installed providers, their job specs, plans and
// completions.

func describedNames(t *testing.T, h *home) []string {
	t.Helper()
	var names []string
	for _, item := range py.Get(gputest.Object(t, h.cli("describe").Stdout), "providers").([]any) {
		names = append(names, py.Str(py.Get(item, "name")))
	}
	return names
}

func TestAOneKitHomeOffersExactlyItsProvider(t *testing.T) {
	for _, provider := range Providers {
		h := newHome(t, provider.Name)
		if names := describedNames(t, h); !reflect.DeepEqual(names, []string{provider.Name}) {
			t.Errorf("%s: described %v", provider.Name, names)
		}
		if got := strings.Fields(h.cli("complete", "").Stdout); !reflect.DeepEqual(got, []string{provider.Name}) {
			t.Errorf("%s: completed %v", provider.Name, got)
		}
		for _, other := range Providers {
			if other != provider {
				if got := strings.TrimSpace(h.cli("complete", other.Name+" ").Stdout); got != "" {
					t.Errorf("%s home completes %s: %q", provider.Name, other.Name, got)
				}
			}
		}
	}
	if got := strings.TrimSpace(newHome(t).cli("describe").Stdout); got != `{"providers": []}` {
		t.Errorf("empty home describes %s", got)
	}
}

func TestAKitDirectoryWithoutItsReceiptIsNotOffered(t *testing.T) {
	// The same ownership rule as Pi's index.ts: a kit directory the installer did not record is never offered.
	h := newHome(t, "colab", "vast")
	if err := os.Remove(filepath.Join(h.path, ".local/share/vast-llm", install.ReceiptName)); err != nil {
		t.Fatal(err)
	}
	if names := describedNames(t, h); !reflect.DeepEqual(names, []string{"colab"}) {
		t.Errorf("described %v", names)
	}
	if got := strings.Fields(h.cli("complete", "").Stdout); !reflect.DeepEqual(got, []string{"colab"}) {
		t.Errorf("completed %v", got)
	}
	if Receipt != install.ReceiptName {
		t.Errorf("the interface names receipt %q, the installer %q", Receipt, install.ReceiptName)
	}
}

func TestJobSpecsKeepEachKitsNames(t *testing.T) {
	h := newHome(t, "colab", "vast", "azure")
	jobs := map[string]py.Object{}
	for _, item := range py.Get(Describe(h.ctx), "providers").([]any) {
		jobs[py.Str(py.Get(item, "name"))] = py.Get(item, "job").(py.Object)
	}
	state := filepath.Join(h.path, ".local/state")
	want := map[string][]any{
		"vast": {"vast-llm", "vast-llm", filepath.Join(state, "vast-llm/job.log"), filepath.Join(state, "vast-llm/job.json"),
			[]any{"VAST_LLM_"}},
		"azure": {"azure-llm", "azure-llm", filepath.Join(state, "azure-llm/job.log"),
			filepath.Join(state, "azure-llm/job.json"), []any{"AZURE_LLM_"}},
		"colab": {"colab-llm", "colab-llm-llm", filepath.Join(state, "colab-llm/job-llm.log"),
			filepath.Join(state, "colab-llm/job-llm.json"), []any{"COLAB_LLM_"}},
	}
	if len(jobs) != len(want) {
		t.Fatalf("jobs %v", jobs)
	}
	for name, job := range jobs {
		got := []any{py.Get(job, "muxName"), py.Get(job, "prefix"), py.Get(job, "log"), py.Get(job, "job"),
			py.Get(job, "envPrefixes")}
		if !py.Eq(got, want[name]) {
			t.Errorf("%s: %v, want %v", name, got, want[name])
		}
		if !regexp.MustCompile(py.Str(py.Get(job, "run"))).MatchString(py.Str(py.Get(job, "prefix")) + "-1-2") {
			t.Errorf("%s: run %v does not match", name, py.Get(job, "run"))
		}
		if cli := py.Get(job, "cli"); cli != filepath.Join(h.path, ".local/bin", Lookup(name).Kit) {
			t.Errorf("%s: cli %v", name, cli)
		}
	}
	if names := py.Get(jobs["azure"], "envNames"); !py.Eq(names, []any{"AZURE_CONFIG_DIR"}) {
		t.Errorf("azure envNames %v", names)
	}
	optIn := py.Get(py.Get(jobs["colab"], "envExtra"), "optIn")
	if !py.Eq(optIn, py.NewObject("flag", "COLAB_LLM_USE_HF_TOKEN", "names", []any{"HF_TOKEN"})) {
		t.Errorf("colab optIn %v", optIn)
	}
	// A Colab session name that is no valid loomux-job name gets a hashed one, as the cancel path expects.
	if got := ColabMuxName("llm"); got != "colab-llm" {
		t.Errorf("ColabMuxName(llm) = %q", got)
	}
	if got := ColabMuxName("My_Session"); !regexp.MustCompile(`^colab-[0-9a-f]{12}$`).MatchString(got) {
		t.Errorf("ColabMuxName(My_Session) = %q", got)
	}
}

func TestPlansNameTheLauncherArgumentsAndTheServedModel(t *testing.T) {
	h := newHome(t, "colab", "vast", "azure")
	vast := py.Get(py.Get(gputest.LoadFile(t, profilesPaths["vast"]), "profiles"), "glm-abl-4xrtx6000d")
	action := h.mustPlan("vast", "up", "glm-abl-4xrtx6000d", "55075786", "3")
	served := py.Get(vast, "served")
	if served == nil {
		served = py.Get(vast, "model")
	}
	if !py.Eq([]any{py.Get(action, "action"), py.Get(action, "args"), py.Get(action, "served")},
		[]any{"job", []any{"up", "glm-abl-4xrtx6000d", "55075786", "--hours", "3", "--yes"}, served}) {
		t.Errorf("vast up: %v", action)
	}
	if args := py.Get(h.mustPlan("vast", "offers", "--fast"), "args"); !py.Eq(args, []any{"offers", "--by", "time"}) {
		t.Errorf("vast offers --fast: %v", args)
	}
	action = h.mustPlan("azure", "up", "qwen4-heretic-q8-1m-pro6000", "1", "--on-demand", "--size",
		"Standard_NC36ds_xl_RTXPRO6000BSE_v6")
	if !py.Eq(py.Get(action, "args"), []any{"up", "qwen4-heretic-q8-1m-pro6000", "--hours", "1", "--on-demand",
		"--size", "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "--yes"}) {
		t.Errorf("azure up args %v", py.Get(action, "args"))
	}
	if got := py.Get(action, "served"); got != "qwen4-35b-a3b-heretic-q8-1m" {
		t.Errorf("azure served %v", got)
	}
	if args := py.Get(py.Get(h.mustPlan("azure", "down"), "stopFailed"), "args"); !py.Eq(args, []any{"down", "--yes"}) {
		t.Errorf("azure down stopFailed %v", args)
	}
	if args := py.Get(h.mustPlan("colab", "start"), "args"); !py.Eq(args, []any{"start"}) {
		t.Errorf("colab start %v", args)
	}
	if !py.Truthy(py.Get(h.mustPlan("colab", "status"), "hidden")) {
		t.Errorf("colab status is not hidden")
	}
	gputest.Write(t, filepath.Join(h.path, "prompt.txt"), "x")
	if args := py.Get(h.mustPlan("vast", "bench", "prompt.txt"), "args"); !py.Eq(args,
		[]any{"bench", "--prefill", filepath.Join(h.path, "prompt.txt")}) {
		t.Errorf("vast bench %v", args)
	}
	result := h.cli("plan", "vast", "up", "nope")
	if result.Code != 2 || !strings.Contains(result.Stderr, "Usage: /gpu vast up <profile> <offer> <hours>") {
		t.Errorf("refused plan: %+v", result)
	}
	if got := py.Get(gputest.Object(t, h.cli("plan", "azure", "--cwd", h.path, "log").Stdout), "action"); got != "log" {
		t.Errorf("plan azure log: %v", got)
	}
}

func TestCompletions(t *testing.T) {
	h := newHome(t, "colab", "vast")
	if got := strings.Fields(h.cli("complete", "").Stdout); !reflect.DeepEqual(got, []string{"colab", "vast"}) {
		t.Errorf("complete '': %v", got)
	}
	if got := strings.Split(h.cli("complete", "vast up glm").Stdout, "\n"); !slices.Contains(got, "vast up glm-abl-4xrtx6000d") {
		t.Errorf("complete 'vast up glm': %v", got)
	}
	got := py.SplitLines(h.cli("complete", "colab start ").Stdout)
	if !reflect.DeepEqual(got, []string{"colab start T4", "colab start A100", "colab start G4"}) {
		t.Errorf("complete 'colab start ': %v", got)
	}
	if got := strings.TrimSpace(h.cli("complete", "azure up ").Stdout); got != "" { // not installed here
		t.Errorf("complete 'azure up ': %q", got)
	}
}

// InstallSpecTests: the one install spec the installer reads (kits.toml) agrees with the interface and the checkout.

func TestEveryKitIsAProviderAndEverySourceExists(t *testing.T) {
	spec := install.LoadSpec(install.SpecPath(gputest.Repo()))
	kits := map[string]string{}
	for _, kit := range spec.Kits {
		kits[kit.Provider] = kit.Name
	}
	providers := map[string]string{}
	for _, provider := range Providers {
		providers[provider.Name] = provider.Kit
	}
	if !reflect.DeepEqual(kits, providers) {
		t.Errorf("spec kits %v, providers %v", kits, providers)
	}
	for _, name := range spec.KitNames() {
		files := map[string]install.Source{}
		for _, file := range spec.Files(name) {
			files[file.Name] = file
		}
		for _, required := range []string{"lib/flow.sh", "catalog.json", name} {
			if _, ok := files[required]; !ok {
				t.Errorf("%s installs no %s", name, required)
			}
		}
		for _, file := range files {
			if !gputest.IsFile(gputest.Path(file.Path)) {
				t.Errorf("%s: missing source %s", name, file.Path)
			}
		}
		if !files[name].Executable {
			t.Errorf("%s: the launcher is not executable", name)
		}
		for _, retired := range spec.Kit(name).Retired {
			if _, ok := files[retired]; ok {
				t.Errorf("%s: retired %s is installed", name, retired)
			}
		}
		for _, seed := range spec.Kit(name).Seeds {
			if !gputest.IsFile(gputest.Path(seed.Source)) {
				t.Errorf("%s: missing seed %s", name, seed.Source)
			}
		}
	}
	var manifest struct {
		Components map[string]struct{ Kind string } `toml:"components"`
	}
	if _, err := toml.DecodeFile(gputest.Path("installer/manifest.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	var components []string
	for name, component := range manifest.Components {
		if component.Kind == "sync_gpu_kit" {
			components = append(components, name)
		}
	}
	slices.Sort(components)
	if names := slices.Sorted(slices.Values(spec.KitNames())); !reflect.DeepEqual(components, names) {
		t.Errorf("manifest GPU components %v, spec kits %v", components, names)
	}
}

func TestEachKitInstallsOnlyTheGenericLayerAndItsOwnProvider(t *testing.T) {
	spec := install.LoadSpec(install.SpecPath(gputest.Repo()))
	shared := []string{"tools/gpu/lib/", "tools/gpu/remote/", "tools/gpu/catalog/"}
	// The one data exception: an Azure profile names the serving profiles vast-llm's profiles.json holds.
	data := map[[2]string]string{{"azure-llm", "vast-profiles.json"}: "tools/gpu/providers/vast/profiles.json"}
	for _, kit := range spec.Kits {
		own := "tools/gpu/providers/" + kit.Provider + "/"
		for _, file := range spec.Files(kit.Name) {
			if source, ok := data[[2]string{kit.Name, file.Name}]; ok {
				if file.Path != source {
					t.Errorf("%s %s: source %s", kit.Name, file.Name, file.Path)
				}
				continue
			}
			allowed := strings.HasPrefix(file.Path, own)
			for _, prefix := range shared {
				allowed = allowed || strings.HasPrefix(file.Path, prefix)
			}
			if !allowed {
				t.Errorf("%s %s: source %s", kit.Name, file.Name, file.Path)
			}
		}
	}
}

// UpgradeTests: a kit's sync over a home a former version installed (before #227): the per-kit extensions and moved
// files go while unmodified, an edited one stays, and the filter loads the one extension.

func TestRetiredFilesGoOnlyWhileUnmodifiedAndTheFilterMovesToTheOneExtension(t *testing.T) {
	homePath := gputest.Root(t)
	code, pkg := filepath.Join(homePath, ".local/share/vast-llm"), filepath.Join(homePath, ".pi/agent/packages/pi-gpu")
	former := map[string]string{filepath.Join(code, "lib/vast_bench.py"): "old bench\n",
		filepath.Join(code, "lib/colab_profiles.py"): "old helper\n", filepath.Join(pkg, "vast/index.ts"): "old extension\n",
		filepath.Join(pkg, "colab/index.ts"): "edited by hand\n"}
	receipt := [][2]string{{"code/lib/vast_bench.py", "old bench\n"}, {"code/lib/colab_profiles.py", "old helper\n"},
		{"package/vast/index.ts", "old extension\n"}, {"package/colab/index.ts", "as installed\n"}}
	for path, content := range former {
		gputest.Write(t, path, content)
	}
	hashes := py.NewObject()
	for _, item := range receipt {
		sum := sha256.Sum256([]byte(item[1]))
		hashes.Set(item[0], hex.EncodeToString(sum[:]))
	}
	gputest.JSON(t, filepath.Join(code, ".loomatic-managed.json"), py.NewObject("files", hashes))
	settings := filepath.Join(homePath, ".pi/agent/settings.json")
	gputest.Write(t, settings, `{"packages": [{"source": "./packages/pi-gpu", "extensions": ["vast/index.ts"]}]}`)
	planner := install.NewPlanner(gputest.Repo(), homePath, map[string]string{"PI_CODING_AGENT_DIR": "", "VAST_API_KEY": ""})
	writes := planner.Plan("vast-llm")
	var removed []string
	for _, item := range writes {
		if item.Remove {
			removed = append(removed, item.Path)
		}
	}
	slices.Sort(removed)
	want := []string{filepath.Join(code, "lib/colab_profiles.py"), filepath.Join(code, "lib/vast_bench.py"),
		filepath.Join(pkg, "vast/index.ts")}
	if !reflect.DeepEqual(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	planner.Apply(writes, "vast-llm")
	for _, path := range []string{filepath.Join(code, "lib/vast_bench.py"), filepath.Join(code, "lib/colab_profiles.py"),
		filepath.Join(pkg, "vast/index.ts"), filepath.Join(pkg, "vast")} {
		if gputest.Exists(path) {
			t.Errorf("%s still exists", path)
		}
	}
	if got := gputest.Read(t, filepath.Join(pkg, "colab/index.ts")); got != "edited by hand\n" { // modified: kept
		t.Errorf("edited extension %q", got)
	}
	if !gputest.IsFile(filepath.Join(code, "lib/flow.sh")) {
		t.Errorf("lib/flow.sh not installed")
	}
	packages := py.Get(gputest.LoadFile(t, settings), "packages")
	if !py.Eq(packages, []any{py.NewObject("source", "./packages/pi-gpu", "extensions", []any{"index.ts"})}) {
		t.Errorf("packages %v", packages)
	}
	if again := planner.Plan("vast-llm"); len(again) != 0 {
		t.Errorf("a second plan writes %d files", len(again))
	}
}

// LayoutTests: no cross-provider reach-over: a provider's code names no other provider's files or modules, and the
// generic layer (lib, remote, eval) names no provider's.

var layoutProviders = []string{"colab", "vast", "azure"}

func layoutFiles(t *testing.T, root string) []string {
	var out []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() && slices.Contains([]string{"", ".py", ".sh", ".go"}, filepath.Ext(path)) &&
			!strings.Contains(path, "__pycache__") {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNoProviderReachesIntoAnother(t *testing.T) {
	for _, provider := range layoutProviders {
		var parts []string
		for _, other := range layoutProviders {
			if other != provider {
				parts = append(parts, fmt.Sprintf(`providers/%[1]s\b|\.\./%[1]s\b|\b%[1]s_profiles\b|import %[1]s\b`, other))
			}
		}
		pattern := regexp.MustCompile(strings.Join(parts, "|"))
		for _, path := range layoutFiles(t, filepath.Join(gputest.GPU(), "providers", provider)) {
			text := gputest.Read(t, path)
			if provider == "azure" { // the one data exception: the serving profiles an Azure profile names
				text = strings.ReplaceAll(text, "providers/vast/profiles.json", "")
			}
			if pattern.MatchString(text) {
				t.Errorf("%s names another provider's files", path)
			}
		}
	}
}

func TestTheGenericLayerAndEvalImportNoProvider(t *testing.T) {
	pattern := regexp.MustCompile(`providers/|\b(colab|vast|azure)_profiles\b|\bvast_bench\b`)
	var files []string
	// The eval is Go since #309 (tools/gpu/internal/eval, gpu-eval): its code names no provider either.
	for _, dir := range []string{"lib", "remote", "internal/eval"} {
		files = append(files, layoutFiles(t, filepath.Join(gputest.GPU(), dir))...)
	}
	for _, path := range files {
		if pattern.MatchString(gputest.Read(t, path)) {
			t.Errorf("%s names a provider", path)
		}
	}
}

func benchRun(argv ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := bench.Main(argv, kit.Deps{Environ: []string{"PATH=" + gokit.SystemPath()}, Stdout: &stdout, Stderr: &stderr})
	return code, stdout.String(), stderr.String()
}

func TestBenchAndEvalAreProviderNeutral(t *testing.T) {
	if eval.RunMarker != "GPU_EVAL_RUN" {
		t.Errorf("run marker %q", eval.RunMarker)
	}
	if name := filepath.Base(eval.DefaultReportPath(map[string]string{}, "vast/x", time.Now())); !strings.HasPrefix(name, "gpu-eval-") {
		t.Errorf("report %q", name)
	}
	sources, _ := filepath.Glob(filepath.Join(gputest.GPU(), "internal/eval/*.go"))
	for _, path := range sources {
		if text := gputest.Read(t, path); strings.Contains(text, "vast-eval") || strings.Contains(text, "vast-llm") {
			t.Errorf("%s names a provider's kit", path)
		}
	}
	// The bench names the launcher that runs it.
	code, _, stderr := benchRun("--kit", "azure-llm", "--url", "http://127.0.0.1:9/v1", "--model", "m", "--out",
		"/nonexistent")
	if code == 0 {
		t.Errorf("bench against nothing succeeded")
	}
	for _, want := range []string{"[azure-llm] bench: the server does not answer", "azure-llm status, azure-llm tunnel"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q lacks %q", stderr, want)
		}
	}
}

func TestTheBenchKitIsPerCall(t *testing.T) {
	// In process, a call without --kit names the default launcher, whatever an earlier call named.
	refusal := func(kitArgs ...string) string {
		code, _, stderr := benchRun(append(kitArgs, "--url", "http://127.0.0.1:9/v1", "--model", "m", "--out",
			"/nonexistent")...)
		if code == 0 {
			t.Errorf("bench %v succeeded", kitArgs)
		}
		return stderr
	}
	if got := refusal("--kit", "azure-llm"); !strings.Contains(got, "[azure-llm] bench: the server does not answer") {
		t.Errorf("--kit azure-llm: %q", got)
	}
	if got := refusal(); !strings.Contains(got, "[vast-llm] bench: the server does not answer") {
		t.Errorf("no --kit: %q", got)
	}
	// --kit=K names the launcher in the usage as --kit K does.
	for _, kitArgs := range [][]string{{"--kit=azure-llm"}, {"--kit", "azure-llm"}} {
		_, stdout, _ := benchRun(append(kitArgs, "--help")...)
		if !strings.Contains(stdout, "usage: azure-llm bench") {
			t.Errorf("%v --help: %q", kitArgs, stdout)
		}
	}
}

// PiModelsTests (#309): the installers render a kit's Pi provider with `loomgpu provider pi-models KIT REPO HOME PORT`,
// the one implementation the launchers' pi-sync shares; a refused profile, port or kit fails (exit 1), printing nothing.

func TestPiModelsPrintsEachKitsProviderFromTheCheckout(t *testing.T) {
	h := newHome(t)
	repo := gputest.Repo()
	for _, kit := range install.LoadSpec(install.SpecPath(repo)).Kits {
		result := h.cli("pi-models", kit.Name, repo, h.path, kit.Port[1])
		if result.Code != 0 || result.Stderr != "" {
			t.Fatalf("%s: exit %d: %s", kit.Name, result.Code, result.Stderr)
		}
		want := common.Dumps(install.PiModels(kit.Models, repo, h.path, kit.Port[1])) + "\n"
		if result.Stdout != want {
			t.Errorf("%s: printed %q, want %q", kit.Name, result.Stdout, want)
		}
		provider := gputest.Object(t, result.Stdout)
		if base := py.Str(py.Get(provider, "baseUrl")); base != "http://127.0.0.1:"+kit.Port[1]+"/v1" {
			t.Errorf("%s: baseUrl %s", kit.Name, base)
		}
		if len(py.List(py.Get(provider, "models"))) == 0 {
			t.Errorf("%s: no models", kit.Name)
		}
	}
}

func TestPiModelsRefusesABadPortAnUnknownKitAndAnInvalidProfile(t *testing.T) {
	h := newHome(t)
	repo := gputest.Repo()
	for _, args := range [][]string{{"vast-llm", repo, h.path, "0"}, {"colab-llm", repo, h.path, "x"},
		{"nope-llm", repo, h.path, "18000"}} {
		result := h.cli(append([]string{"pi-models"}, args...)...)
		if result.Code != 1 || result.Stdout != "" || !strings.HasPrefix(result.Stderr, "ValueError: ") {
			t.Errorf("pi-models %v: exit %d, stdout %q, stderr %q", args, result.Code, result.Stdout, result.Stderr)
		}
	}
	// The colab provider renders the user's profiles once seeded: one the launcher would reject is refused.
	gputest.Write(t, filepath.Join(h.path, ".config/colab-llm/profiles.json"), `{"profiles": {"bad": {}}}`)
	if result := h.cli("pi-models", "colab-llm", repo, h.path, "18000"); result.Code != 1 || result.Stdout != "" {
		t.Errorf("an invalid colab profile: exit %d, stdout %q", result.Code, result.Stdout)
	}
	if result := h.cli("pi-models", "vast-llm", repo, h.path); result.Code != 2 || !strings.Contains(result.Stderr, "pi-models KIT REPO HOME PORT") {
		t.Errorf("a short pi-models: exit %d, stderr %q", result.Code, result.Stderr)
	}
}

func TestDescribeNamesNoPythonMember(t *testing.T) {
	h := newHome(t, "colab", "vast", "azure")
	for _, item := range py.Get(gputest.Object(t, h.cli("describe").Stdout), "providers").([]any) {
		if _, ok := item.(py.Object).Get("python"); ok {
			t.Errorf("%s: describe names a Python member", py.Str(py.Get(item, "name")))
		}
	}
	// A kit directory with its receipt but without its launcher is not offered.
	if err := os.Remove(filepath.Join(h.path, ".local/share/vast-llm/vast-llm")); err != nil {
		t.Fatal(err)
	}
	if names := describedNames(t, h); !reflect.DeepEqual(names, []string{"colab", "azure"}) {
		t.Errorf("described %v", names)
	}
}

func TestTheFormerKitsPythonHelpersGoWhileUnmodified(t *testing.T) {
	homePath := gputest.Root(t)
	code := filepath.Join(homePath, ".local/share/vast-llm")
	former := map[string]string{"lib/gpu.py": "gpu\n", "lib/gpu_common.py": "common\n", "lib/serving.py": "serving\n",
		"lib/bench.py": "bench\n", "lib/vast_profiles.py": "edited by hand\n"}
	hashes := py.NewObject()
	for name, content := range former {
		gputest.Write(t, filepath.Join(code, name), content)
		installed := content
		if name == "lib/vast_profiles.py" {
			installed = "as installed\n"
		}
		sum := sha256.Sum256([]byte(installed))
		hashes.Set("code/"+name, hex.EncodeToString(sum[:]))
	}
	gputest.JSON(t, filepath.Join(code, ".loomatic-managed.json"), py.NewObject("files", hashes))
	planner := install.NewPlanner(gputest.Repo(), homePath, map[string]string{"PI_CODING_AGENT_DIR": "", "VAST_API_KEY": ""})
	planner.Apply(planner.Plan("vast-llm"), "vast-llm")
	for name := range former {
		if kept := gputest.Exists(filepath.Join(code, name)); kept != (name == "lib/vast_profiles.py") {
			t.Errorf("%s: kept %v", name, kept)
		}
	}
}
