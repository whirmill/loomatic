// Package serving is the serving profiles (tools/gpu/lib/serving.py): one model of the shared catalog served by
// llama.cpp or vLLM on a rented GPU machine, as the shared instance scripts (tools/gpu/remote) run it. vast-llm's
// profiles.json is written in this format, and azure-llm serves those same profiles on its own VM sizes. Validation,
// the launcher environment, the download manifest, the Pi models of a provider and the setup estimate; never reads
// a credential.
package serving

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/pyjson"
)

var (
	// Name is a profile, runtime or served name.
	Name    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	Repo    = regexp.MustCompile(`^[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+$`)
	SHA     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	SHA256  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	Version = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	// Nightly is a vLLM nightly built from one commit of main (wheels.vllm.ai/<commit>).
	Nightly     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:rc[0-9]+)?\.dev[0-9]+\+g([0-9a-f]{7,40})$`)
	AliasSuffix = regexp.MustCompile(`^[a-z0-9]{1,16}$`)
	aliasLabel  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(?: [A-Za-z0-9]+)*$`)
	Archs       = regexp.MustCompile(`^(?:[5-9][0-9]|1[0-2][0-9])(?:;(?:[5-9][0-9]|1[0-2][0-9]))*$`)
	image       = regexp.MustCompile(`^[a-z0-9./_-]+:[a-zA-Z0-9._-]+$`)
	envName     = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	envValue    = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
)

// AliasLabel reports a Pi alias label: plain words separated by single spaces, at most 32 characters.
func AliasLabel(label string) bool { return py.RuneLen(label) <= 32 && aliasLabel.MatchString(label) }

// Reserved are the server flags the launcher owns, per runtime kind (a profile's server_args never set them).
var Reserved = map[string][]string{
	"llama.cpp": {"-m", "--model", "--host", "--port", "--alias", "-c", "--ctx-size", "-np", "--parallel", "-ngl",
		"--n-gpu-layers"},
	"vllm": {"--model", "--host", "--port", "--served-model-name", "--max-model-len", "--max-num-seqs",
		"--tensor-parallel-size", "-tp"},
}

func valueError(format string, args ...any) { common.ValueError(format, args...) }

func positiveInt(value any) bool {
	return py.IsInt(value) && py.Less(0, value)
}

// Load reads the profiles plus the shared model catalog (at catalog), validated together.
func Load(path, catalog string) py.Object {
	doc := common.ReadObject(path)
	if doc.Has("models") {
		valueError("vast-llm profiles: models live in the shared catalog (tools/gpu/catalog/catalog.json)")
	}
	doc.Set("models", common.LoadCatalog(catalog))
	for _, key := range []string{"runtimes", "models", "profiles"} {
		value := py.Get(doc, key)
		if !py.IsDict(value) || !py.Truthy(value) {
			valueError("vast-llm profiles: missing %s", key)
		}
	}
	runtimes := py.Item(doc, "runtimes").(py.Object)
	models := py.Item(doc, "models").(py.Object)
	profiles := py.Item(doc, "profiles").(py.Object)
	if !py.Contains(profiles, py.Get(doc, "default")) {
		valueError("vast-llm profiles: invalid default")
	}
	if !image.MatchString(py.Str(py.GetOr(doc, "image", ""))) {
		valueError("vast-llm profiles: invalid image")
	}
	for _, name := range runtimes.Keys() {
		runtime, _ := runtimes.Get(name)
		kind := py.Get(runtime, "kind")
		kindText, _ := kind.(string)
		if _, known := Reserved[kindText]; !Name.MatchString(name) || !py.IsStr(kind) || !known {
			valueError("vast-llm runtime %s: kind must be llama.cpp or vllm", name)
		}
		if kindText == "llama.cpp" && (!strings.HasPrefix(py.Str(py.GetOr(runtime, "url", "")), "https://github.com/") ||
			!SHA.MatchString(py.Str(py.GetOr(runtime, "commit", "")))) {
			valueError("vast-llm runtime %s: needs a GitHub url and a full commit", name)
		}
		if kindText == "vllm" && !Version.MatchString(py.Str(py.GetOr(runtime, "uv", ""))) {
			valueError("vast-llm runtime %s: needs pinned vllm and uv versions", name)
		}
		if kindText != "vllm" && (py.Has(runtime, "wheels") || py.Has(runtime, "wheels_sha256")) {
			valueError("vast-llm runtime %s: wheels and wheels_sha256 are for vLLM runtimes only", name)
		}
		if kindText == "vllm" && !py.Has(runtime, "wheels") {
			if !Version.MatchString(py.Str(py.GetOr(runtime, "version", ""))) || py.Has(runtime, "wheels_sha256") {
				valueError("vast-llm runtime %s: needs pinned vllm and uv versions", name)
			}
		}
		if kindText == "vllm" && py.Has(runtime, "wheels") {
			nightly := Nightly.FindStringSubmatch(py.Str(py.GetOr(runtime, "version", "")))
			wheels, wheelsOK := py.Item(runtime, "wheels").(string)
			sum, sumOK := py.Get(runtime, "wheels_sha256").(string)
			if !(wheelsOK && SHA.MatchString(wheels) && nightly != nil && strings.HasPrefix(wheels, nightly[1]) &&
				sumOK && SHA256.MatchString(sum)) {
				valueError("vast-llm runtime %s: wheels needs a full commit, the nightly version built from it and a "+
					"64-hex wheels_sha256", name)
			}
		}
	}
	for _, name := range profiles.Keys() {
		profile, _ := profiles.Get(name)
		if !Name.MatchString(name) {
			valueError("vast-llm profile %s: invalid name", name)
		}
		if !py.Contains(models, py.Get(profile, "model")) || !py.Contains(runtimes, py.Get(profile, "runtime")) {
			valueError("vast-llm profile %s: unknown model or runtime", name)
		}
		kind := py.Item(py.Item(runtimes, py.Item(profile, "runtime").(string)), "kind").(string)
		if kind == "llama.cpp" && !Archs.MatchString(py.Str(py.GetOr(profile, "cuda_arch", ""))) {
			valueError("vast-llm profile %s: cuda_arch must be one or more of 50..129, ';'-separated", name)
		}
		for _, key := range []string{"disk_gb", "ctx_per_slot", "slots"} {
			if !positiveInt(py.Get(profile, key)) {
				valueError("vast-llm profile %s: invalid %s", name, key)
			}
		}
		if offer, ok := py.Get(profile, "offer").(string); !ok || py.Strip(offer) == "" {
			valueError("vast-llm profile %s: invalid offer query", name)
		}
		if floor := py.Get(profile, "min_inet_down"); floor != nil && !positiveInt(floor) {
			valueError("vast-llm profile %s: min_inet_down must be a positive whole Mb/s", name)
		}
		if ram := py.Get(profile, "min_container_ram_gb"); ram != nil && !positiveInt(ram) {
			valueError("vast-llm profile %s: min_container_ram_gb must be a positive whole GB", name)
		}
		args := py.GetOr(profile, "server_args", []any{})
		valid := py.IsList(args)
		if valid {
			for _, arg := range py.List(args) {
				text, ok := arg.(string)
				if !ok || slices.Contains(Reserved[kind], text) {
					valid = false
				}
			}
		}
		if !valid {
			valueError("vast-llm profile %s: invalid server_args", name)
		}
		if py.Float(py.Item(profile, "disk_gb")) < ModelBytesFloat(doc, py.Item(profile, "model"))/1e9+20 {
			valueError("vast-llm profile %s: disk_gb leaves no room for the build", name)
		}
		serverEnv := py.GetOr(profile, "server_env", py.NewObject())
		envObject, ok := serverEnv.(py.Object)
		if ok {
			for _, key := range envObject.Keys() {
				value, _ := envObject.Get(key)
				if !envName.MatchString(key) || !envValue.MatchString(py.Str(value)) {
					ok = false
				}
			}
		}
		if !ok {
			valueError("vast-llm profile %s: server_env must map UPPER_CASE names to plain values", name)
		}
		served, ok := py.GetOr(profile, "served", py.Item(profile, "model")).(string)
		if !ok || !Name.MatchString(served) {
			valueError("vast-llm profile %s: invalid served name", name)
		}
		AliasesValid(name, profile.(py.Object), kind)
	}
	// A served name (the model id in Pi) belongs to one model only; an alias is never another profile's base name.
	// Profiles sharing a served name are one Pi model on other hardware: they declare identical pi_aliases (or none).
	owners := map[string]any{}
	aliases := map[string]any{}
	bases := map[string]bool{}
	for _, name := range profiles.Keys() {
		profile, _ := profiles.Get(name)
		bases[py.Str(py.GetOr(profile, "served", py.Item(profile, "model")))] = true
	}
	for _, name := range profiles.Keys() {
		profile, _ := profiles.Get(name)
		names := ServedNames(profile.(py.Object))
		model := py.Item(profile, "model")
		for _, served := range names {
			if owner, seen := owners[served]; seen && !py.Eq(owner, model) {
				valueError("vast-llm served name %s is used by two models", served)
			} else if !seen {
				owners[served] = model
			}
		}
		base := names[0]
		declared := py.Get(profile, "pi_aliases")
		if previous, seen := aliases[base]; seen && !py.Eq(previous, declared) {
			valueError("vast-llm profiles serving %s must declare identical pi_aliases", base)
		} else if !seen {
			aliases[base] = declared
		}
		for _, alias := range names[1:] {
			if bases[alias] {
				valueError("vast-llm alias %s is also a profile's served name", alias)
			}
		}
	}
	return doc
}

// AliasesValid checks pi_aliases: extra names the same server answers to, each a Pi model with its own window.
// vLLM only: it serves every --served-model-name; llama-server's --alias takes one name.
func AliasesValid(name string, profile py.Object, kind string) {
	if !profile.Has("pi_aliases") {
		return
	}
	aliases := py.Item(profile, "pi_aliases")
	if kind != "vllm" {
		valueError("vast-llm profile %s: pi_aliases need a vLLM runtime", name)
	}
	list, ok := aliases.([]any)
	if !ok || len(list) == 0 {
		valueError("vast-llm profile %s: pi_aliases must be a non-empty list", name)
	}
	suffixes := map[string]bool{}
	for _, alias := range list {
		object, ok := alias.(py.Object)
		keys := []string(nil)
		if ok {
			keys = object.Keys()
			slices.Sort(keys)
		}
		if !ok || !slices.Equal(keys, []string{"context_window", "label", "suffix"}) {
			valueError("vast-llm profile %s: each pi_alias needs exactly suffix, label and context_window", name)
		}
		window := py.Item(object, "context_window")
		suffix, suffixOK := py.Item(object, "suffix").(string)
		label, labelOK := py.Item(object, "label").(string)
		if !suffixOK || !AliasSuffix.MatchString(suffix) || !labelOK || !AliasLabel(label) {
			valueError("vast-llm profile %s: pi_alias suffix must be 1-16 of [a-z0-9], label 1-32 characters "+
				"of plain words separated by single spaces", name)
		}
		if !py.IsInt(window) || py.Less(window, 1024) || py.Less(py.Item(profile, "ctx_per_slot"), window) {
			valueError("vast-llm profile %s: pi_alias context_window must be 1024..ctx_per_slot", name)
		}
	}
	for _, alias := range list {
		suffixes[py.Item(alias, "suffix").(string)] = true
	}
	if len(suffixes) != len(list) {
		valueError("vast-llm profile %s: duplicate pi_alias suffix", name)
	}
}

// ServedNames is the profile's served name, then one <served>-<suffix> per Pi alias.
func ServedNames(profile py.Object) []string {
	served := py.Str(py.GetOr(profile, "served", py.Item(profile, "model")))
	names := []string{served}
	for _, alias := range py.OrList(py.Get(profile, "pi_aliases")) {
		names = append(names, served+"-"+py.Str(py.Item(alias, "suffix")))
	}
	return names
}

// ModelBytes is the sum of the model's file sizes (an int, as the Python's sum of ints).
func ModelBytes(doc py.Object, model any) int64 {
	var total int64
	for _, item := range py.List(py.Item(py.Item(py.Item(doc, "models"), py.Str(model)), "files")) {
		total += py.Int(py.Item(item, "bytes"))
	}
	return total
}

// ModelBytesFloat is ModelBytes as a float (the Python divides the int sum).
func ModelBytesFloat(doc py.Object, model any) float64 { return float64(ModelBytes(doc, model)) }

// Runtime is the profile's runtime, or the one VAST_LLM_RUNTIME names among those of the same kind.
func Runtime(doc, profile py.Object, environ map[string]string) (string, py.Object) {
	runtimes := py.Item(doc, "runtimes").(py.Object)
	name := environ["VAST_LLM_RUNTIME"]
	if name == "" {
		name = py.Str(py.Item(profile, "runtime"))
	}
	kind := py.Item(py.Item(runtimes, py.Str(py.Item(profile, "runtime"))), "kind")
	var choices []string
	for _, candidate := range runtimes.Keys() {
		runtime, _ := runtimes.Get(candidate)
		if py.Eq(py.Item(runtime, "kind"), kind) {
			choices = append(choices, candidate)
		}
	}
	if !slices.Contains(choices, name) { // a GGUF never switches to vLLM or back: only same-kind runtimes
		valueError("Unknown VAST_LLM_RUNTIME %s for this profile; choose: %s", name, strings.Join(choices, ", "))
	}
	runtime, _ := runtimes.Get(name)
	return name, runtime.(py.Object)
}

// Pair is one KEY=value of an ordered environment.
type Pair struct{ Key, Value string }

// Env is an ordered list of KEY=value pairs (the Python's dict).
type Env []Pair

// Get returns a key's value.
func (e Env) Get(key string) string {
	for _, pair := range e {
		if pair.Key == key {
			return pair.Value
		}
	}
	return ""
}

// Set replaces a key's value in place, or appends it.
func (e *Env) Set(key, value string) {
	for index, pair := range *e {
		if pair.Key == key {
			(*e)[index].Value = value
			return
		}
	}
	*e = append(*e, Pair{key, value})
}

// Shell is the env as KEY=<shlex-quoted value> lines.
func (e Env) Shell() string {
	lines := make([]string, len(e))
	for index, pair := range e {
		lines[index] = pair.Key + "=" + py.Quote(pair.Value)
	}
	return strings.Join(lines, "\n")
}

func strOr(object py.Object, key, fallback string) string {
	return py.Str(py.GetOr(object, key, fallback))
}

// ProfileEnv is the launcher environment of profile name.
func ProfileEnv(doc py.Object, name string, environ map[string]string) Env {
	profiles := py.Item(doc, "profiles").(py.Object)
	if !profiles.Has(name) {
		valueError("Unknown vast-llm profile %s", name)
	}
	p := py.Item(profiles, name).(py.Object)
	model := py.Item(py.Item(doc, "models"), py.Str(py.Item(p, "model"))).(py.Object)
	runtimeName, rt := Runtime(doc, p, environ)
	var args []string
	for _, arg := range py.List(py.Item(p, "server_args")) {
		args = append(args, py.Quote(py.Str(arg)))
	}
	var serverEnv []string
	if value := py.GetOr(p, "server_env", py.NewObject()); py.IsDict(value) {
		object := value.(py.Object)
		for _, key := range object.Keys() {
			item, _ := object.Get(key)
			serverEnv = append(serverEnv, key+"="+py.Str(item))
		}
	}
	names := ServedNames(p)
	ctxPerSlot := py.Int(py.Item(p, "ctx_per_slot"))
	slots := py.Int(py.Item(p, "slots"))
	return Env{
		{"PROFILE", name}, {"SERVED", py.Str(py.GetOr(p, "served", py.Item(p, "model")))},
		{"SERVED_ALIASES", strings.Join(names[1:], " ")}, {"IMAGE", py.Str(py.Item(doc, "image"))},
		{"DISK_GB", py.Str(py.Item(p, "disk_gb"))}, {"OFFER_QUERY", py.Str(py.Item(p, "offer"))},
		{"CUDA_ARCH", strOr(p, "cuda_arch", "")},
		{"RUNTIME", runtimeName}, {"RUNTIME_KIND", py.Str(py.Item(rt, "kind"))}, {"RUNTIME_URL", strOr(rt, "url", "")},
		{"RUNTIME_COMMIT", strOr(rt, "commit", "")}, {"VLLM_VERSION", strOr(rt, "version", "")},
		{"UV_VERSION", strOr(rt, "uv", "")},
		{"VLLM_WHEELS", strOr(rt, "wheels", "")}, {"VLLM_WHEEL_SHA256", strOr(rt, "wheels_sha256", "")},
		{"MODEL_REPO", py.Str(py.Item(model, "repo"))}, {"MODEL_REVISION", py.Str(py.Item(model, "revision"))},
		{"MODEL_ENTRY", py.Str(py.Item(model, "entry"))},
		{"MODEL_BYTES", strconv.FormatInt(ModelBytes(doc, py.Item(p, "model")), 10)},
		{"CTX", strconv.FormatInt(ctxPerSlot*slots, 10)}, {"CTX_PER_SLOT", strconv.FormatInt(ctxPerSlot, 10)},
		{"SLOTS", strconv.FormatInt(slots, 10)},
		{"SERVER_ARGS", strings.Join(args, " ")},
		{"SERVER_ENV", strings.Join(serverEnv, " ")},
	}
}

// Manifest is the download manifest of profile name (repository, revision, files).
func Manifest(doc py.Object, name string) py.Object {
	model := py.Item(py.Item(doc, "models"), py.Str(py.Item(py.Item(py.Item(doc, "profiles"), name), "model")))
	return py.NewObject("repository", py.Item(model, "repo"), "revision", py.Item(model, "revision"),
		"files", py.Item(model, "files"))
}

// ValidPort reports a port the Python accepts (str.isdigit and 1..65535).
func ValidPort(port string) bool {
	if !py.IsDigits(port) {
		return false
	}
	number := py.IntBig(port)
	return number.Sign() > 0 && number.Cmp(bigInt(65535)) <= 0
}

// Provider is the Pi provider of the profiles on port: one Pi model per served name (each with the smallest per-slot
// window its profiles serve), a Pi alias one more name of the same server with its own window and label.
func Provider(doc py.Object, port, host string) py.Object {
	if !ValidPort(port) {
		valueError("Invalid VAST_LLM_PORT")
	}
	type entry struct {
		window int64
		owner  any
		label  string
	}
	var order []string
	entries := map[string]*entry{}
	profiles := py.Item(doc, "profiles").(py.Object)
	for _, profileName := range profiles.Keys() {
		value, _ := profiles.Get(profileName)
		p := value.(py.Object)
		names := ServedNames(p)
		type item struct {
			served string
			window int64
			label  string
		}
		items := []item{{names[0], py.Int(py.Item(p, "ctx_per_slot")), ""}}
		aliasList := py.OrList(py.Get(p, "pi_aliases"))
		for index, alias := range aliasList {
			if index+1 >= len(names) {
				break
			}
			items = append(items, item{names[index+1], py.Int(py.Item(alias, "context_window")),
				py.Str(py.Item(alias, "label"))})
		}
		for _, it := range items {
			current, seen := entries[it.served]
			if !seen {
				current = &entry{window: it.window}
				entries[it.served] = current
				order = append(order, it.served)
			}
			current.window = min(current.window, it.window)
			current.owner = py.Item(p, "model")
			current.label = it.label
		}
	}
	models := []any{}
	for _, served := range order {
		e := entries[served]
		pi := py.Item(py.Item(py.Item(doc, "models"), py.Str(e.owner)), "pi").(py.Object)
		size := ""
		if !(served == py.Str(e.owner) && e.label == "") {
			if e.window >= 1_000_000 {
				size = fmt.Sprintf(" %dM", floorDiv(e.window, 1_000_000))
			} else {
				size = fmt.Sprintf(" %dk", floorDiv(e.window, 1024))
			}
		}
		label := ""
		if e.label != "" {
			label = " " + e.label
		}
		model := pi.Copy()
		model.Set("name", fmt.Sprintf("%s (%s)%s%s", py.Str(py.Item(pi, "name")), host, label, size))
		model.Set("id", served)
		model.Set("contextWindow", e.window)
		models = append(models, model)
	}
	// The key is not access control: the server binds loopback on the VM and is reached only via the tunnel.
	return py.NewObject("baseUrl", "http://127.0.0.1:"+port+"/v1", "api", "openai-completions", "apiKey", "local",
		"models", models)
}

func bigInt(value int64) *big.Int { return big.NewInt(value) }

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// HostRAMMoE reports MoE experts kept in host RAM (--cpu-moe or --n-cpu-moe among the server args).
func HostRAMMoE(doc py.Object, name string) bool {
	for _, arg := range py.List(py.Item(py.Item(py.Item(doc, "profiles"), name), "server_args")) {
		if text, ok := arg.(string); ok && (text == "--cpu-moe" || text == "--n-cpu-moe") {
			return true
		}
	}
	return false
}

// SetupMinutes is the rough paid minutes from up until the model answers: instance boot, then download and checksums
// in parallel with the build or vLLM install, then loading (a planning estimate; cpuCores 0 = unknown, counted as 32).
func SetupMinutes(doc py.Object, name string, inetDownMbps, cpuCores float64) float64 {
	p := py.Item(py.Item(doc, "profiles"), name)
	kind := py.Item(py.Item(py.Item(doc, "runtimes"), py.Str(py.Item(p, "runtime"))), "kind")
	gb := ModelBytesFloat(doc, py.Item(p, "model")) / 1e9
	boot := 2.5
	download := gb*8000/math.Max(inetDownMbps, 1)/60*1.2 + gb/180
	cores := cpuCores
	if cores == 0 {
		cores = 32
	}
	prepare := 4.5
	extra := 4.0
	if !py.Eq(kind, "vllm") {
		prepare = 110 / math.Max(math.Min(cores, 32), 1)
		extra = 1
	}
	load := gb/120 + extra
	return boot + math.Max(download, prepare) + load
}

// HFBase is the Hugging Face Hub (a test points it at a fake).
var HFBase = "https://huggingface.co"

// HFTimeout bounds each Hub request, as urlopen(..., timeout=60) (a variable for tests).
var HFTimeout = 60 * time.Second

// HFFiles lists the files of repo at revision (all but .gitattributes and *.md, or those matching globs) with size
// and SHA-256: LFS files carry it in the Hub API, small ones are downloaded and hashed.
func HFFiles(client *http.Client, repo, revision string, globs []string) []py.Object {
	if !Repo.MatchString(repo) || !SHA.MatchString(revision) {
		valueError("hf-files needs ORG/REPO and a full 40-character revision")
	}
	// A copy with the timeout: a caller's client (kit.Deps fills one with none) must not make a stalled Hub hang.
	bounded := http.Client{}
	if client != nil {
		bounded = *client
	}
	bounded.Timeout = HFTimeout
	client = &bounded
	treeValue := fetchJSON(client, HFBase+"/api/models/"+repo+"/tree/"+revision+"?recursive=true")
	var tree []py.Object
	for _, item := range py.List(treeValue) {
		if py.Eq(py.Get(item, "type"), "file") {
			tree = append(tree, item.(py.Object))
		}
	}
	var selected []py.Object
	for _, item := range tree {
		path := py.Item(item, "path")
		keep := false
		if len(globs) > 0 {
			for _, glob := range globs {
				if py.FNMatch(py.Str(path), glob) {
					keep = true
				}
			}
		} else {
			keep = !py.Eq(path, ".gitattributes") && !strings.HasSuffix(py.Str(path), ".md")
		}
		if keep {
			selected = append(selected, item)
		}
	}
	sort.SliceStable(selected, func(i, j int) bool {
		return py.Less(py.Item(selected[i], "path"), py.Item(selected[j], "path"))
	})
	var files []py.Object
	for _, item := range selected {
		if lfs := py.Get(item, "lfs"); py.Truthy(lfs) {
			files = append(files, py.NewObject("path", py.Item(item, "path"), "bytes", py.Item(lfs, "size"),
				"sha256", py.Item(lfs, "oid")))
			continue
		}
		data := fetch(client, HFBase+"/"+repo+"/resolve/"+revision+"/"+py.Str(py.Item(item, "path")))
		sum := sha256.Sum256(data)
		files = append(files, py.NewObject("path", py.Item(item, "path"), "bytes", len(data),
			"sha256", hex.EncodeToString(sum[:])))
	}
	return files
}

func fetch(client *http.Client, url string) []byte {
	response, err := client.Get(url)
	if err != nil {
		py.Raise("URLError", "<urlopen error %s>", err)
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		py.Raise("HTTPError", "HTTP Error %d: %s", response.StatusCode, http.StatusText(response.StatusCode))
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		py.Raise("OSError", "%s", err)
	}
	return data
}

func fetchJSON(client *http.Client, url string) any {
	value, err := pyjson.Loads(string(fetch(client, url)))
	if err != nil {
		py.Raise("JSONDecodeError", "%s", err)
	}
	return value
}

// NewEnv returns an Env of key, value pairs.
func NewEnv(pairs ...string) Env {
	var env Env
	for index := 0; index+1 < len(pairs); index += 2 {
		env = append(env, Pair{pairs[index], pairs[index+1]})
	}
	return env
}
