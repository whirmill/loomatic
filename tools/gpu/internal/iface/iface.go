// Package iface is loomgpu provider (formerly gpu-provider, #334; before it tools/gpu/lib/gpu.py): the GPU provider
// interface (the generic layer) that puts Colab, Vast and Azure behind one Pi command.
//
//	loomgpu provider describe                      JSON: the installed providers, each with its Pi job spec
//	loomgpu provider plan PROVIDER [--cwd DIR] [SUB [ARG...]]
//	                                               JSON: the one action `/gpu PROVIDER SUB ARG...` runs; exit 2 with
//	                                               the usage (stderr) when the arguments are refused
//	loomgpu provider complete PREFIX               the completions of `/gpu PREFIX`, one per line
//	loomgpu provider pi-models KIT REPO HOME PORT  JSON: the kit's Pi provider rendered from the checkout REPO's
//	                                               profiles, validated (the installer merges it into Pi's models.json)
//
// The billing guards are the generic layer's and hold for every provider: a paid step (provision, extension) runs
// only after an explicit confirmation (Plan fails closed otherwise), a deadline is required and capped by the
// provider (Vast 72 h, Azure 23 h), and an automatic stop ends what nobody stops. Never calls a provider, reads a
// credential or starts anything.
package iface

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/install"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

// Receipt is a kit's ownership receipt (the installer's loomatic_paths.RECEIPT_NAME): only an installed kit is offered.
const Receipt = ".loomatic-managed.json"

// Refused is a refused command: its message is the usage the user sees.
type Refused struct{ Message string }

func (r *Refused) Error() string { return r.Message }

func refuse(format string, args ...any) { panic(&Refused{fmt.Sprintf(format, args...)}) }

// Unconfirmed is the fail-closed guard: a paid subcommand whose planner gave no confirmation (the Python's
// AssertionError).
type Unconfirmed struct{ Message string }

func (u *Unconfirmed) Error() string { return u.Message }

// Context is where /gpu runs: the home, the working directory and the environment.
type Context struct {
	Home string
	Cwd  string
	Env  map[string]string
}

// Action is the JSON the plan returns.
type Action = py.Object

// Provider is one GPU provider behind the interface: its kit, its subcommands, which of them bill (paid: each asks
// for confirmation), the deadline cap, what its release does, and its planner.
type Provider struct {
	Name      string // the Pi model provider and /gpu's argument
	Kit       string // its component, launcher (~/.local/bin/<kit>), code and state directories
	Title     string
	Subs      []string
	Usage     string
	Paid      []string
	Release   string
	MaxHours  float64 // 0: no cap (Colab bills by compute units)
	Planner   func(*Provider, Context, string, []string) Action
	Completer func(*Provider, Context, string) []string
	Job       func(*Provider, Context) py.Object
	Aliases   map[string]string
}

// CLI is the kit's launcher.
func (p *Provider) CLI(ctx Context) string { return filepath.Join(ctx.Home, ".local/bin", p.Kit) }

// Code is the kit's code directory.
func (p *Provider) Code(ctx Context) string { return filepath.Join(ctx.Home, ".local/share", p.Kit) }

// State is the kit's state directory.
func (p *Provider) State(ctx Context) string { return filepath.Join(ctx.Home, ".local/state", p.Kit) }

func (p *Provider) has(sub string) bool { return slices.Contains(p.Subs, sub) }

var (
	hoursPattern   = py.Pattern(`^\d+(\.\d+)?$`)
	minutesPattern = py.Pattern(`^\d+$`)
)

// Hours is the deadline guard: a plain positive decimal number of hours, at most the provider's cap (0: none).
func Hours(value *string, limit float64) bool {
	if value == nil || !hoursPattern.MatchString(*value) {
		return false
	}
	hours := py.ParseFloat(*value)
	return hours > 0 && (limit == 0 || hours <= limit)
}

// Minutes is an idle limit: whole minutes, 0 = off (lowering or disabling spending needs no confirmation).
func Minutes(value string) bool { return minutesPattern.MatchString(value) }

func confirm(title, body string) py.Object { return py.NewObject("title", title, "body", body) }

func strings2(args []string) []any {
	out := make([]any, len(args))
	for index, arg := range args {
		out[index] = arg
	}
	return out
}

// Job runs the launcher as the provider's loomux-job (Pi follows it, and reattaches it after a restart).
func Job(args []string, served any, extra ...any) Action {
	action := py.NewObject("action", "job", "args", strings2(args), "served", served)
	for index := 0; index+1 < len(extra); index += 2 {
		action.Set(extra[index].(string), extra[index+1])
	}
	return action
}

// Run runs the launcher directly and shows its output (its last lines when it fails).
func Run(args []string, timeout int, extra ...any) Action {
	action := py.NewObject("action", "run", "args", strings2(args), "timeout", timeout)
	for index := 0; index+1 < len(extra); index += 2 {
		action.Set(extra[index].(string), extra[index+1])
	}
	return action
}

// Plan is the action for `/gpu PROVIDER SUB ARGS`, the generic guards checked: a paid subcommand never runs
// unconfirmed. A refusal returns *Refused, a planner that forgot the confirmation *Unconfirmed.
func Plan(provider *Provider, ctx Context, sub string, args []string) (action Action, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			refused, ok := recovered.(*Refused)
			if !ok {
				panic(recovered)
			}
			action, err = nil, refused
		}
	}()
	if alias, ok := provider.Aliases[sub]; ok {
		sub = alias
	}
	planned := provider.Planner(provider, ctx, sub, args)
	if slices.Contains(provider.Paid, sub) && !py.Truthy(py.Get(planned, "confirm")) {
		return nil, &Unconfirmed{fmt.Sprintf("%s %s bills and must ask for confirmation", provider.Name, sub)}
	}
	result := py.NewObject("confirm", nil, "stop", nil)
	for _, key := range planned.Keys() {
		value, _ := planned.Get(key)
		result.Set(key, value)
	}
	return result, nil
}

// ReadProfiles is a profiles file's "profiles" object ({} when unreadable or of another shape).
func ReadProfiles(path string) py.Object {
	data, err := os.ReadFile(path)
	if err != nil {
		return py.NewObject()
	}
	value, err := jsonvalue.Loads(string(data))
	if err != nil {
		return py.NewObject()
	}
	object, ok := value.(py.Object)
	if !ok {
		return py.NewObject()
	}
	profiles, ok := py.Get(object, "profiles").(py.Object)
	if !ok {
		return py.NewObject()
	}
	return profiles
}

func absJoin(cwd, name string) string {
	path := name
	if !filepath.IsAbs(name) {
		path = filepath.Join(cwd, name)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return absolute
}

// Bench is read-only on the running instance; minutes with long prompts, so it runs as a job like up.
func Bench(provider *Provider, ctx Context, args []string) Action {
	var files []string
	for _, name := range args {
		files = append(files, absJoin(ctx.Cwd, name))
	}
	for _, file := range files {
		if !common.Exists(file) {
			refuse("Usage: /gpu %s bench [file...]  (prefill files; not found: %s)", provider.Name, file)
		}
	}
	command := []string{"bench"}
	if len(files) > 0 {
		command = append(append(command, "--prefill"), files...)
	}
	return Job(command, nil)
}

// Completions are `/gpu PROVIDER PREFIX`'s: the subcommands, then the provider's own arguments.
func Completions(provider *Provider, ctx Context, prefix string) []string {
	items := provider.Subs
	if strings.Contains(prefix, " ") {
		items = provider.Completer(provider, ctx, prefix)
	}
	var out []string
	for _, item := range items {
		if strings.HasPrefix(item, prefix) {
			out = append(out, item)
		}
	}
	return out
}

// escape is Python's re.escape.
func escape(text string) string {
	var out strings.Builder
	for _, r := range text {
		if strings.ContainsRune("()[]{}?*+-|^$\\.&~# \t\n\r\v\f", r) {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	return out.String()
}

// JobSpec is the loomux-job runner's spec (pi-gpu/gpu-job.ts JobSpec) for a provider: one fixed job name, its log and
// record in the kit's state directory, the environment it may pass (an allowlist, never a credential beyond its
// explicit opt-in).
type JobSpec struct {
	Log, Record, Mux, Prefix, RunPattern, BusyStop string
	EnvNames                                       []string
	Notice, Model                                  py.Object
	EnvExtra                                       py.Object
}

// Spec renders a JobSpec as the Python's job_spec did.
func (p *Provider) Spec(ctx Context, spec JobSpec) py.Object {
	state := p.State(ctx)
	or := func(value, fallback string) string {
		if value == "" {
			return fallback
		}
		return value
	}
	envExtra := spec.EnvExtra
	if envExtra == nil {
		envExtra = py.NewObject()
	}
	return py.NewObject("name", p.Name, "cli", p.CLI(ctx), "marker", p.Kit, "state", state,
		"log", filepath.Join(state, or(spec.Log, "job.log")), "job", filepath.Join(state, or(spec.Record, "job.json")),
		"muxName", or(spec.Mux, p.Kit), "prefix", or(spec.Prefix, p.Kit),
		"run", or(spec.RunPattern, `^`+escape(p.Kit)+`-\d+-\d+$`),
		"busy", fmt.Sprintf("Job running: /gpu %s log or /gpu %s %s", p.Name, p.Name, or(spec.BusyStop, "down")),
		"envNames", strings2(spec.EnvNames), "envPrefixes", []any{strings.ReplaceAll(strings.ToUpper(p.Kit), "-", "_") + "_"},
		"envExtra", envExtra, "notice", spec.Notice, "model", spec.Model)
}

func profileFile(ctx Context, variable, fallback string) string {
	if ctx.Env[variable] != "" {
		return ctx.Env[variable]
	}
	return filepath.Join(ctx.Home, fallback)
}

// Vast.ai: rent an offer, serve, destroy (the guard destroys it at the deadline).

func vastProfileMap(ctx Context) py.Object {
	return ReadProfiles(profileFile(ctx, "VAST_LLM_PROFILES", ".local/share/vast-llm/profiles.json"))
}

func arg(args []string, index int) *string {
	if index < len(args) {
		return &args[index]
	}
	return nil
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

var digits = py.Pattern(`^\d+$`)

func vastPlan(provider *Provider, ctx Context, sub string, args []string) Action {
	p, limit := provider.Name, provider.MaxHours
	fallback := []any{"fallback", fmt.Sprintf("vast-llm failed: an instance may still be billing (/gpu %s status)", p)}
	if !provider.has(sub) {
		refuse("%s", provider.Usage)
	}
	switch sub {
	case "up":
		profiles := vastProfileMap(ctx)
		profile, offer, h := arg(args, 0), arg(args, 1), arg(args, 2)
		if len(args) > 3 || deref(profile) == "" || !profiles.Has(*profile) || !digits.MatchString(deref(offer)) ||
			!Hours(h, limit) {
			refuse("Usage: /gpu %s up <profile> <offer> <hours>  (profiles: /gpu %s profiles, offers: /gpu %s offers "+
				"<profile>, hours 0-%s)", p, p, p, py.G(limit))
		}
		entry := py.Item(profiles, *profile)
		served := py.Or(py.Get(entry, "served"), py.Get(entry, "model"))
		return Job([]string{"up", *profile, *offer, "--hours", *h, "--yes"}, served, "confirm", confirm("Paid Vast rental",
			fmt.Sprintf("Rents offer %s for %s with a %s-hour deadline. It bills from start until /gpu %s down or the "+
				"deadline (the guard destroys the instance). Closing pi does not stop it. Continue?", *offer, *profile, *h, p)))
	case "prepare":
		if len(args) > 0 {
			refuse("Usage: /gpu %s prepare", p)
		}
		return Job([]string{"prepare"}, nil)
	case "extend":
		if len(args) != 1 || !Hours(&args[0], limit) {
			refuse("Usage: /gpu %s extend <hours>", p)
		}
		return Run([]string{"extend", args[0], "--yes"}, 180_000, append(fallback, "confirm", confirm(
			"Paid Vast extension", fmt.Sprintf("Moves the deadline by %s hours: the instance keeps billing longer. "+
				"Continue?", args[0])))...)
	case "down":
		if len(args) > 0 {
			refuse("Usage: /gpu %s down", p)
		}
		return Run([]string{"down", "--yes"}, 180_000, append(fallback, "stop", "job", "confirm", confirm(
			"Destroy the Vast instance", "Stops any start in progress and destroys the recorded instance, weights and "+
				"disk included. Continue?"))...)
	case "idle":
		if len(args) != 1 || !Minutes(args[0]) {
			refuse("Usage: /gpu %s idle <minutes>  (0 = no idle shutdown)", p)
		}
		return Run([]string{"idle", args[0]}, 180_000, fallback...)
	case "log":
		return py.NewObject("action", "log", "empty", "No local job")
	case "server":
		return Run([]string{"logs", "40"}, 60_000, fallback...)
	case "offers":
		// --fast ranks by time to ready (READY) instead of the cost of setup + use.
		var rest []string
		fast := false
		for _, item := range args {
			if item == "--fast" {
				fast = true
			} else {
				rest = append(rest, item)
			}
		}
		if len(rest) > 1 || len(rest) == 1 && !vastProfileMap(ctx).Has(rest[0]) {
			refuse("Usage: /gpu %s offers [profile] [--fast]", p)
		}
		command := append([]string{"offers"}, rest...)
		if fast {
			command = append(command, "--by", "time")
		}
		return Run(command, 120_000, fallback...)
	case "bench":
		return Bench(provider, ctx, args)
	}
	if len(args) > 0 {
		refuse("%s", provider.Usage)
	}
	return Run([]string{sub}, 120_000, fallback...)
}

var upOrOffers = regexp.MustCompile(`^(up|offers) [^ ]*$`)

func profileCompletions(prefix string, profiles py.Object) []string {
	sub := strings.Split(prefix, " ")[0]
	var out []string
	for _, name := range profiles.Keys() {
		out = append(out, sub+" "+name)
	}
	return out
}

func vastComplete(provider *Provider, ctx Context, prefix string) []string {
	if !upOrOffers.MatchString(prefix) {
		return nil
	}
	return profileCompletions(prefix, vastProfileMap(ctx))
}

func vastJob(provider *Provider, ctx Context) py.Object {
	// The launcher's knobs; the Vast key stays in ~/.config/vastai/vast_api_key, never in the job's environment.
	return provider.Spec(ctx, JobSpec{Notice: py.NewObject(
		"ok", "vast {command}: ready",
		"fail", "Job failed: /gpu vast log. The instance may still be billing: /gpu vast status, /gpu vast down",
		// The bench rents nothing: its summary (or its error) is the notice; the JSON report is saved.
		"summary", []any{"bench"}, "summaryFallback", "Bench finished: /gpu vast log"),
		Model: py.NewObject("from", "served")})
}

// Azure: one resource group per session, deleted at down (the guard deletes it at the deadline, idle or eviction).

func azureProfileMap(ctx Context) py.Object {
	return ReadProfiles(profileFile(ctx, "AZURE_LLM_PROFILES", ".local/share/azure-llm/profiles.json"))
}

func azureServed(ctx Context, profile string) any {
	base := py.Get(py.GetOr(azureProfileMap(ctx), profile, py.NewObject()), "vast_profile")
	profiles := ReadProfiles(profileFile(ctx, "AZURE_LLM_VAST_PROFILES", ".local/share/azure-llm/vast-profiles.json"))
	key := ""
	if py.Truthy(base) {
		key = py.Str(base)
		if _, ok := base.(string); !ok {
			return nil // a non-str key is not in a JSON object
		}
	}
	serving, _ := profiles.Get(key)
	if !py.IsDict(serving) {
		return nil
	}
	return py.Or(py.Get(serving, "served"), py.Get(serving, "model"))
}

func azurePlan(provider *Provider, ctx Context, sub string, args []string) Action {
	p, limit := provider.Name, provider.MaxHours
	fallbackText := fmt.Sprintf("azure-llm failed: Azure resources may still be billing (/gpu %s status)", p)
	fallback := []any{"fallback", fallbackText}
	if !provider.has(sub) {
		refuse("%s", provider.Usage)
	}
	switch sub {
	case "up":
		profiles := azureProfileMap(ctx)
		profile, h := arg(args, 0), arg(args, 1)
		var rest []string
		if len(args) > 2 {
			rest = args[2:]
		}
		onDemand := slices.Contains(rest, "--on-demand")
		var size *string
		if at := slices.Index(rest, "--size"); at >= 0 && at+1 < len(rest) {
			size = &rest[at+1]
		}
		known := true
		for index, item := range rest {
			if !(item == "--on-demand" || item == "--size" || index > 0 && rest[index-1] == "--size") {
				known = false
			}
		}
		refused := deref(profile) == "" || !profiles.Has(*profile) || !Hours(h, limit) || !known
		if !refused && slices.Contains(rest, "--size") {
			sizes := py.OrList(py.Get(py.Item(profiles, *profile), "vm_sizes"))
			refused = size == nil || !py.Contains(sizes, *size)
		}
		if refused {
			refuse("Usage: /gpu %s up <profile> <hours> [--on-demand] [--size <size>]  (profiles: /gpu %s profiles, "+
				"prices: /gpu %s offers <profile>, hours 0-%s)", p, p, p, py.G(limit))
		}
		kind := "spot (Azure can evict it at any time)"
		command := []string{"up", *profile, "--hours", *h}
		if onDemand {
			kind = "on-demand"
			command = append(command, "--on-demand")
		}
		sizeText := ""
		if size != nil && *size != "" {
			command = append(command, "--size", *size)
			sizeText = " (" + *size + ")"
		}
		command = append(command, "--yes")
		return Job(command, azureServed(ctx, *profile), "confirm", confirm("Paid Azure rental", fmt.Sprintf(
			"Creates a %s VM for %s%s with a %s-hour deadline. It bills from start until /gpu %s down or the deadline "+
				"(the guard deletes the resource group). Closing pi does not stop it. Continue?", kind, *profile, sizeText,
			*h, p)))
	case "prepare":
		if len(args) > 0 {
			refuse("Usage: /gpu %s prepare", p)
		}
		return Job([]string{"prepare"}, nil)
	case "extend":
		if len(args) != 1 || !Hours(&args[0], limit) {
			refuse("Usage: /gpu %s extend <hours>  (deadline within %s hours from now)", p, py.G(limit))
		}
		return Run([]string{"extend", args[0], "--yes"}, 180_000, append(fallback, "confirm", confirm(
			"Paid Azure extension", fmt.Sprintf("Moves the deadline by %s hours: the VM keeps billing longer. Continue?",
				args[0])))...)
	case "down":
		if len(args) > 0 {
			refuse("Usage: /gpu %s down", p)
		}
		// Azure takes minutes to delete a resource group: a tracked job, not a timed-out call, so the wait finishes
		// even if Pi closes. When the running job could not be stopped, loomux-job refuses a new run under its name: run
		// down directly.
		return Job([]string{"down", "--yes"}, nil, "stop", "job", "confirm", confirm("Delete the Azure session",
			"Stops any start in progress and deletes the session's resource group: VM, disk, network and weights. "+
				"Continue?"), "stopFailed", py.NewObject(
			"warning", "The running job could not be stopped (its record is kept): running azure-llm down directly",
			"args", []any{"down", "--yes"}, "timeout", 20*60_000, "fallback", fallbackText))
	case "idle":
		if len(args) != 1 || !Minutes(args[0]) {
			refuse("Usage: /gpu %s idle <minutes>  (0 = no idle shutdown)", p)
		}
		return Run([]string{"idle", args[0]}, 180_000, fallback...)
	case "log":
		return py.NewObject("action", "log", "empty", "No local job")
	case "server":
		return Run([]string{"logs", "40"}, 60_000, fallback...)
	case "offers", "quota":
		// Read-only: offers needs no login (public list prices); quota reads the pinned subscription.
		if len(args) > 1 || len(args) == 1 && !azureProfileMap(ctx).Has(args[0]) {
			refuse("Usage: /gpu %s %s [profile]", p, sub)
		}
		return Run(append([]string{sub}, args...), 120_000, fallback...)
	case "bench":
		return Bench(provider, ctx, args)
	}
	if len(args) > 0 {
		refuse("%s", provider.Usage)
	}
	return Run([]string{sub}, 120_000, fallback...)
}

var upOffersQuota = regexp.MustCompile(`^(up|offers|quota) [^ ]*$`)

func azureComplete(provider *Provider, ctx Context, prefix string) []string {
	if !upOffersQuota.MatchString(prefix) {
		return nil
	}
	return profileCompletions(prefix, azureProfileMap(ctx))
}

func azureJob(provider *Provider, ctx Context) py.Object {
	// The launcher's knobs and az's own config directory (its login store): no credential in the environment.
	return provider.Spec(ctx, JobSpec{EnvNames: []string{"AZURE_CONFIG_DIR"}, Notice: py.NewObject(
		"ok", "azure {command}: ready",
		"fail", "Job failed: /gpu azure log. The VM may still be billing: /gpu azure status, /gpu azure down",
		// The bench rents nothing: its summary (or its error) is the notice. down's last lines say whether the group
		// is gone and nothing is left, or what may still bill.
		"summary", []any{"bench", "down"}, "summaryFallback", "azure {command} finished: /gpu azure log"),
		Model: py.NewObject("from", "served")})
}

// Colab: allocate a VM, load a profile, stop (the idle watch stops it when nobody does).

var (
	session   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	muxName   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	colabGPUs = []string{"T4", "A100", "G4"}
)

// ColabSession is COLAB_LLM_SESSION, else "llm".
func ColabSession(ctx Context) string {
	if ctx.Env["COLAB_LLM_SESSION"] != "" {
		return ctx.Env["COLAB_LLM_SESSION"]
	}
	return "llm"
}

// ColabMuxName is the session's loomux-job name: colab-<session> when that is a valid name, else colab-<hash>.
func ColabMuxName(name string) string {
	if muxName.MatchString(name) && py.RuneLen(name) <= 22 {
		return "colab-" + name
	}
	sum := sha256.Sum256([]byte(name))
	return "colab-" + hex.EncodeToString(sum[:])[:12]
}

func colabProfileMap(ctx Context) py.Object {
	return ReadProfiles(filepath.Join(ctx.Home, ".config/colab-llm/profiles.json"))
}

func colabPlan(provider *Provider, ctx Context, sub string, args []string) Action {
	p := provider.Name
	value := arg(args, 0)
	// The launcher's output may hold authentication URLs: a failure shows only this.
	hidden := []any{"hidden", true, "fallback", "Command failed. Check the private log; the VM may still be billing."}
	if len(args) > 1 || !provider.has(sub) {
		refuse("%s", provider.Usage)
	}
	switch sub {
	case "start", "up", "load":
		if (sub == "up" || sub == "load") && (deref(value) == "" || !colabProfileMap(ctx).Has(*value)) {
			refuse("Choose a profile: /gpu %s profiles", p)
		}
		if sub == "start" && deref(value) != "" && !slices.Contains(colabGPUs, *value) {
			refuse("GPU: %s", strings.Join(colabGPUs, ", "))
		}
		if !session.MatchString(ColabSession(ctx)) {
			refuse("COLAB_LLM_SESSION is invalid")
		}
		command := []string{sub}
		if deref(value) != "" {
			command = append(command, *value)
		}
		return Job(command, nil, "confirm", confirm("Paid Colab operation", fmt.Sprintf(
			"%s %s: uses compute units and may allocate a GPU. Closing pi does not stop it. Continue?", sub, deref(value))))
	case "stop":
		// The launcher owns cancellation (the job's record and markers): stopping from a terminal is equally safe.
		return Run([]string{"stop"}, 120_000, append([]any{"stop", "clear"}, hidden...)...)
	case "log":
		return py.NewObject("action", "log", "empty", "No local log")
	case "status":
		return Run([]string{"status"}, 120_000, append(hidden, "confirm", confirm("Colab status",
			"Queries Colab: the CLI may ask for a Google login. Continue?"))...)
	}
	return Run([]string{sub}, 120_000, hidden...)
}

func colabComplete(provider *Provider, ctx Context, prefix string) []string {
	if strings.HasPrefix(prefix, "up ") || strings.HasPrefix(prefix, "load ") {
		return profileCompletions(prefix, colabProfileMap(ctx))
	}
	if strings.HasPrefix(prefix, "start ") {
		var out []string
		for _, gpu := range colabGPUs {
			out = append(out, "start "+gpu)
		}
		return out
	}
	return nil
}

func colabJob(provider *Provider, ctx Context) py.Object {
	name := ColabSession(ctx)
	state := provider.State(ctx)
	return provider.Spec(ctx, JobSpec{
		Log: "job-" + name + ".log", Record: "job-" + name + ".json", Mux: ColabMuxName(name),
		Prefix: "colab-llm-" + name, RunPattern: `^colab-llm-[a-zA-Z0-9_-]+-\d+-\d+$`, BusyStop: "stop",
		// The launcher's knobs and the Colab CLI's path; HF_TOKEN only on the launcher's explicit opt-in (gated repos).
		EnvNames: []string{"COLAB_BIN", "GPU_UTIL", "VLLM_VERSION", "LLM_CATALOG"},
		EnvExtra: py.NewObject("cancelFile", py.NewObject("name", "COLAB_LLM_CANCEL_FILE", "dir", state, "prefix", "cancel-"),
			"optIn", py.NewObject("flag", "COLAB_LLM_USE_HF_TOKEN", "names", []any{"HF_TOKEN"})),
		Notice: py.NewObject("ok", "colab {command}: done",
			"fail", "Job failed or interrupted: /gpu colab log. The GPU may still be billing: /gpu colab stop",
			"summary", []any{}),
		// A job reattached after restart may no longer describe the live VM: only a start in this session switches.
		Model: py.NewObject("from", "arg", "index", 1, "commands", []any{"up", "load"}),
	})
}

// Providers are the three providers, in /gpu's order.
var Providers = []*Provider{
	{Name: "colab", Kit: "colab-llm", Title: "Colab GPU",
		Subs:  []string{"status", "start", "load", "up", "stop", "log", "tunnel", "profiles"},
		Usage: "Usage: /gpu colab [status | start [GPU] | load/up <profile> | stop | log | tunnel | profiles]",
		Paid:  []string{"start", "load", "up"}, Release: "stops the VM", Planner: colabPlan, Completer: colabComplete,
		Job: colabJob, Aliases: map[string]string{"down": "stop"}},
	{Name: "vast", Kit: "vast-llm", Title: "Vast.ai GPU",
		Subs: []string{"status", "offers", "up", "prepare", "down", "extend", "idle", "bench", "log", "server", "tunnel",
			"profiles"},
		Usage: "Usage: /gpu vast [status | offers [profile] [--fast] | up <profile> <offer> <hours> | prepare | down | " +
			"extend <hours> | idle <minutes> | bench [file...] | log | server | tunnel | profiles]",
		Paid: []string{"up", "extend"}, Release: "destroys the instance, disk included", MaxHours: 72, Planner: vastPlan,
		Completer: vastComplete, Job: vastJob},
	{Name: "azure", Kit: "azure-llm", Title: "Azure GPU (spot)",
		Subs: []string{"status", "offers", "quota", "up", "prepare", "down", "extend", "idle", "bench", "log", "server",
			"tunnel", "allow-ip", "profiles"},
		Usage: "Usage: /gpu azure [status | offers [profile] | quota [profile] | up <profile> <hours> [--on-demand] " +
			"[--size <size>] | prepare | down | extend <hours> | idle <minutes> | bench [file...] | log | server | " +
			"tunnel | allow-ip | profiles]",
		// The cap: Azure's daily auto-shutdown backstop (10 min after the deadline) would wrap past 23 h.
		Paid: []string{"up", "extend"}, Release: "deletes the resource group (VM, disk, network)", MaxHours: 23,
		Planner: azurePlan, Completer: azureComplete, Job: azureJob},
}

// Lookup is the provider named name (nil when none).
func Lookup(name string) *Provider {
	for _, provider := range Providers {
		if provider.Name == name {
			return provider
		}
	}
	return nil
}

// Installed are the providers whose kits are installed here (their launcher beside the installer's receipt in the
// kit's code directory, the rule of Pi's index.ts): a one-kit home offers exactly its own.
func Installed(ctx Context) []*Provider {
	var out []*Provider
	for _, provider := range Providers {
		code := provider.Code(ctx)
		if common.IsFile(filepath.Join(code, provider.Kit)) && common.IsFile(filepath.Join(code, Receipt)) {
			out = append(out, provider)
		}
	}
	return out
}

// Describe is the installed providers, each with its Pi job spec and commands.
func Describe(ctx Context) py.Object {
	result := []any{}
	for _, provider := range Installed(ctx) {
		var prompt any
		if provider.Name == "colab" {
			// The Colab models' local prompt (/candor): appended to the system prompt while a colab model is active.
			config := filepath.Join(ctx.Home, ".config/colab-llm")
			prompt = py.NewObject("file", filepath.Join(config, "system-append.md"), "section", "candor", "command",
				"candor", "description", "Local Colab prompt: /candor [show | edit | on | off]", "editor",
				"Prompt for the Colab models")
		}
		_, inside, _ := strings.Cut(provider.Usage, "[")
		result = append(result, py.NewObject("name", provider.Name, "kit", provider.Kit,
			"description", provider.Title+": "+strings.TrimRight(inside, "]"),
			"subs", strings2(provider.Subs), "usage", provider.Usage, "job", provider.Job(provider, ctx), "prompt", prompt))
	}
	return py.NewObject("providers", result)
}

// Main runs loomgpu provider (formerly gpu-provider) with argv (without the program name): its exit code.
func Main(argv []string, deps kit.Deps) int {
	deps = deps.Fill()
	ctx := Context{Home: deps.Home(), Cwd: kit.Getcwd(), Env: deps.Env()}
	return kit.Run(deps.Stderr, nil, func() int { return run(argv, ctx, deps) })
}

func run(argv []string, ctx Context, deps kit.Deps) int {
	command := ""
	if len(argv) > 0 {
		command = argv[0]
	}
	switch {
	case command == "describe":
		fmt.Fprintln(deps.Stdout, common.Dumps(Describe(ctx)))
		return 0
	case command == "complete":
		prefix := strings.Join(argv[1:], " ")
		var names []string
		for _, provider := range Installed(ctx) {
			names = append(names, provider.Name)
		}
		var items []string
		if !strings.Contains(prefix, " ") {
			items = names
		} else {
			name, rest, _ := strings.Cut(prefix, " ")
			if provider := Lookup(name); provider != nil && slices.Contains(names, name) {
				for _, item := range Completions(provider, ctx, rest) {
					items = append(items, name+" "+item)
				}
			}
		}
		var kept []string
		for _, item := range items {
			if strings.HasPrefix(item, prefix) {
				kept = append(kept, item)
			}
		}
		fmt.Fprintln(deps.Stdout, strings.Join(kept, "\n"))
		return 0
	case command == "pi-models" && len(argv) == 5:
		// The installers' Pi models of a kit (both read tools/gpu/install/kits.toml): never install profiles the
		// launcher would reject. An unknown kit or an invalid profile or port raises ValueError (exit 1).
		kitName, repo, home, port := argv[1], argv[2], argv[3], argv[4]
		entry := install.LoadSpec(install.SpecPath(repo)).Kit(kitName)
		fmt.Fprintln(deps.Stdout, common.Dumps(install.PiModels(entry.Models, repo, home, port)))
		return 0
	case command == "plan" && len(argv) > 1:
		name, rest := argv[1], argv[2:]
		if len(rest) > 1 && rest[0] == "--cwd" {
			ctx.Cwd = rest[1]
			rest = rest[2:]
		}
		provider := Lookup(name)
		if provider == nil {
			var names []string
			for _, installed := range Installed(ctx) {
				names = append(names, installed.Name)
			}
			list := strings.Join(names, ", ")
			if list == "" {
				list = "no GPU kit installed"
			}
			fmt.Fprintf(deps.Stderr, "Unknown GPU provider %s: %s\n", name, list)
			return 2
		}
		sub := "status"
		var args []string
		if len(rest) > 0 {
			sub, args = rest[0], rest[1:]
		}
		action, err := Plan(provider, ctx, sub, args)
		if refused, ok := err.(*Refused); ok {
			fmt.Fprintln(deps.Stderr, refused.Message)
			return 2
		}
		if err != nil {
			py.Raise("AssertionError", "%s", err.Error()) // fail closed: no action printed
		}
		fmt.Fprintln(deps.Stdout, common.Dumps(action))
		return 0
	}
	fmt.Fprintln(deps.Stderr, "usage: loomgpu provider describe | plan PROVIDER [--cwd DIR] [SUB [ARG...]] | complete PREFIX | "+
		"pi-models KIT REPO HOME PORT")
	return 2
}
