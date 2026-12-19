// Package colab is loomgpu profiles colab (formerly colab-profiles, #334), the port of
// tools/gpu/providers/colab/lib/colab_profiles.py: colab-llm's profiles (rendering, its Pi provider) and the job
// cancellation; never opens auth.json.
//
//	loomgpu profiles colab list | env [PROFILE] | pi-sync | cancel-job SESSION
//
// The profiles are the user's ~/.config/colab-llm/profiles.json. Exit 1 with the message on a ValueError or OSError.
package colab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/serving"
	"github.com/whirmill/loomatic/tools/gpu/internal/vast"
)

// KitName is the kit's component and directory name.
const KitName = "colab-llm"

var (
	profileName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	repo        = regexp.MustCompile(`^[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+$`)
	revision    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// Session is a valid COLAB_LLM_SESSION.
	Session = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	gpus    = []string{"T4", "A100", "G4"}
)

func valueError(format string, args ...any) { common.ValueError(format, args...) }

// LoadProfiles reads and validates colab profiles; a profile naming a catalog model gets its repo, revision and Pi
// metadata (its own pi fields win).
func LoadProfiles(path, catalog string) py.Object {
	document := common.ReadObject(path)
	profiles, ok := py.Get(document, "profiles").(py.Object)
	if !ok || profiles.Len() == 0 || !py.Contains(profiles, py.Get(document, "default")) {
		valueError("Invalid Colab profiles/default")
	}
	usesCatalog := false
	for _, name := range profiles.Keys() {
		p, _ := profiles.Get(name)
		if py.IsDict(p) && py.Has(p, "model") {
			usesCatalog = true
		}
	}
	if usesCatalog {
		models := common.LoadCatalog(catalog)
		for _, name := range profiles.Keys() {
			value, _ := profiles.Get(name)
			profile, ok := value.(py.Object)
			if !ok || !profile.Has("model") {
				continue
			}
			key, _ := py.Item(profile, "model").(string)
			model, found := models.Get(key)
			if !found {
				valueError("Unknown catalog model %s", py.Str(py.Item(profile, "model")))
			}
			pi := py.Item(model, "pi").(py.Object).Copy()
			if own := py.Get(profile, "pi"); py.Truthy(own) {
				ownObject, ok := own.(py.Object)
				if !ok {
					py.Raise("TypeError", "'%s' object is not a mapping", py.TypeName(own))
				}
				for _, field := range ownObject.Keys() {
					item, _ := ownObject.Get(field)
					pi.Set(field, item)
				}
			}
			profile.Set("repo", py.Item(model, "repo"))
			profile.Set("revision", py.Item(model, "revision"))
			profile.Set("pi", pi)
		}
	}
	for _, name := range profiles.Keys() {
		profile, _ := profiles.Get(name)
		if !profileName.MatchString(name) || !py.IsDict(profile) {
			valueError("Invalid Colab profile name/object")
		}
		if !repo.MatchString(py.Str(py.GetOr(profile, "repo", ""))) {
			valueError("Invalid Colab model repo")
		}
		if template := py.GetOr(profile, "chat_template_repo", ""); py.Truthy(template) && !repo.MatchString(py.Str(template)) {
			valueError("Invalid Colab chat template repo")
		}
		if gpu, ok := py.Get(profile, "gpu").(string); !ok || !contains(gpus, gpu) {
			valueError("Invalid Colab GPU")
		}
		if maxLen := py.Get(profile, "max_len"); !py.IsIntOrBool(maxLen) || !py.Less(0, maxLen) {
			valueError("Invalid Colab context length")
		}
		if !py.IsDict(py.Get(profile, "pi")) {
			valueError("Invalid Colab Pi metadata")
		}
		if rev := py.Get(profile, "revision"); rev != nil && !revision.MatchString(py.Str(rev)) {
			valueError("Invalid Colab model revision")
		}
		args := py.GetOr(profile, "vllm_args", []any{})
		valid := py.IsList(args)
		for _, arg := range py.OrList(args) {
			if !py.IsStr(arg) {
				valid = false
			}
		}
		if !valid {
			valueError("Invalid Colab vLLM arguments")
		}
	}
	return document
}

func contains(list []string, item string) bool {
	for _, entry := range list {
		if entry == item {
			return true
		}
	}
	return false
}

// Provider is the colab Pi provider on port: one model per profile, its window the profile's max_len.
func Provider(document py.Object, port string) py.Object {
	if !serving.ValidPort(port) {
		valueError("Invalid COLAB_LLM_PORT")
	}
	models := []any{}
	profiles := py.Item(document, "profiles").(py.Object)
	for _, name := range profiles.Keys() {
		p, _ := profiles.Get(name)
		model := py.NewObject()
		pi := py.Item(p, "pi").(py.Object)
		for _, key := range pi.Keys() {
			value, _ := pi.Get(key)
			model.Set(key, value)
		}
		model.Set("id", name)
		model.Set("contextWindow", py.Item(p, "max_len"))
		models = append(models, model)
	}
	return py.NewObject("baseUrl", "http://127.0.0.1:"+port+"/v1", "api", "openai-completions", "apiKey", "colab",
		"models", models)
}

// PiModels is the colab provider the installer merges into Pi: the user's profiles once seeded, else the shipped
// ones, with the repository's catalog.
func PiModels(repoDir, home, port string) py.Object {
	config := filepath.Join(home, ".config/colab-llm/profiles.json")
	source := config
	if !common.Exists(config) {
		source = filepath.Join(repoDir, "tools/gpu/providers/colab/profiles.json")
	}
	return Provider(LoadProfiles(source, filepath.Join(repoDir, "tools/gpu/catalog/catalog.json")), port)
}

// cancelTimeout bounds loomux-job stop (the Python's timeout=60; a variable for tests).
var cancelTimeout = 60 * time.Second

// CancelJob is the shared shutdown path of the terminal and Pi: it marks the recorded job cancelled, removes its
// environment snapshot and stops its loomux-job on the backend it started on; it never blocks the remote stop.
func CancelJob(deps kit.Deps, home, session string) {
	if !Session.MatchString(session) {
		valueError("Invalid Colab session")
	}
	state := filepath.Join(home, ".local/state/colab-llm")
	record := filepath.Join(state, "job-"+session+".json")
	common.SafeTarget(record)
	if !common.Exists(record) {
		return
	}
	info := common.ReadObject(record)
	if !info.Has("run") && py.IsStr(py.Get(info, "session")) {
		valueError("%s is a record of the former tmux job runner: if that job still runs, end it by hand "+
			"(tmux -L <its session> kill-server), then remove the record", record)
	}
	task, job, backend := py.GetOr(info, "run", ""), py.GetOr(info, "job", ""), py.GetOr(info, "backend", "")
	taskText, taskOK := task.(string)
	jobText, jobOK := job.(string)
	taskPattern := regexp.MustCompile(`^colab-llm-` + regexp.QuoteMeta(session) + `-\d+-\d+$`)
	if !taskOK || !taskPattern.MatchString(taskText) || !jobOK || !regexp.MustCompile(`^colab-[a-z0-9-]{1,22}$`).
		MatchString(jobText) || !(py.Eq(backend, "rex") || py.Eq(backend, "herdr")) {
		valueError("Invalid recorded Colab task; inspect local state before retrying")
	}
	common.WritePrivate(filepath.Join(state, "cancel-"+taskText), []byte("cancel\n"), 0o600, common.Unchecked)
	// A job that never started leaves its environment snapshot: it goes with the record.
	if err := os.Remove(filepath.Join(state, "env", taskText)); err != nil && !errors.Is(err, os.ErrNotExist) {
		common.OSError(err)
	}
	path := jobTool(home, deps.Env()["PATH"])
	ctx, cancel := context.WithTimeout(context.Background(), cancelTimeout)
	defer cancel()
	cancelled := false
	if path != "" {
		command := exec.CommandContext(ctx, path, "stop", jobText)
		// Both selection variables: loomux-job reads LOOMUX_BACKEND first, the former mux-job MUX_BACKEND (#310).
		command.Env = append(append([]string{}, deps.Environ...), "LOOMUX_BACKEND="+py.Str(backend),
			"MUX_BACKEND="+py.Str(backend))
		command.WaitDelay = time.Second // a timed-out stop is over even if a descendant holds its output open
		output, err := command.Output()
		var exitError *exec.ExitError
		switch {
		case err == nil:
			cancelled = true
		case ctx.Err() != nil:
		case errors.As(err, &exitError):
			// A job loomux-job no longer knows (cleaned or pruned) is over too.
			cancelled = strings.Contains(string(output), "no such job")
		}
	}
	if cancelled {
		if err := os.Remove(record); err != nil {
			common.OSError(err)
		}
	} else {
		fmt.Fprintln(deps.Stdout, "Local deletion not confirmed: record and markers kept; retry stop and check every "+
			"Colab session.")
	}
}

// jobTool is the job runner that stops a Colab job: the home's ~/.local/bin/loomux-job, else its former name mux-job
// there (a home the loomux switchover, #310, has not reached), else either on PATH, in that order; "" for none.
func jobTool(home, path string) string {
	for _, name := range []string{"loomux-job", "mux-job"} {
		if tool := filepath.Join(home, ".local/bin", name); common.Exists(tool) {
			return tool
		}
	}
	for _, name := range []string{"loomux-job", "mux-job"} {
		if found, _ := lookPath(name, path); found != "" {
			return found
		}
	}
	return ""
}

// lookPath finds a command on the given PATH (the child's, as subprocess.run's lookup does).
func lookPath(name, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

func quoted(value any) string {
	text, ok := value.(string)
	if !ok {
		py.Raise("TypeError", "expected string or bytes-like object, got '%s'", py.TypeName(value))
	}
	return py.Quote(text)
}

// Main runs loomgpu profiles colab (formerly colab-profiles) with argv (without the program name): its exit code.
func Main(argv []string, deps kit.Deps) int {
	deps = deps.Fill()
	return kit.Run(deps.Stderr, []string{"ValueError", "OSError"}, func() int {
		run(argv, deps)
		return 0
	})
}

func run(argv []string, deps kit.Deps) {
	home := deps.Home()
	out := deps.Stdout
	command := kit.Arg(argv, 0)
	if command == "cancel-job" {
		CancelJob(deps, home, kit.Arg(argv, 1))
		return
	}
	kitDir := deps.Kit
	if kitDir == "" {
		kitDir = filepath.Join(home, ".local/share", KitName)
	}
	environ := deps.Env()
	config := filepath.Join(home, ".config/colab-llm")
	document := LoadProfiles(filepath.Join(config, "profiles.json"), common.CatalogPath(environ, vast.GenericDir(kitDir)))
	profiles := py.Item(document, "profiles").(py.Object)
	switch command {
	case "pi-sync":
		agent := deps.AgentDir()
		target := filepath.Join(agent, "models.json")
		release := common.ConfigurationLock(environ, []string{agent})
		defer release()
		before := common.Fingerprint(target)
		current := common.ReadObject(target)
		if common.Fingerprint(target) != before {
			valueError("Pi models changed concurrently; retry with one writer")
		}
		port, ok := environ["COLAB_LLM_PORT"]
		if !ok {
			port = "18000"
		}
		merged := common.MergeModels(current, Provider(document, port), "colab")
		if !py.Eq(current, merged) {
			common.WritePrivate(target, common.DumpsIndent(merged), 0o600, before)
		}
		release()
		fmt.Fprintln(out, "Pi colab provider synchronized (existing values preserved)")
		return
	case "list":
		for _, name := range profiles.Keys() {
			p, _ := profiles.Get(name)
			mark := " "
			if py.Eq(py.Get(document, "default"), name) {
				mark = "*"
			}
			fmt.Fprintf(out, "%s %s %s ctx %s  %s\n", mark, py.Format(name, "32"), py.Format(py.Item(p, "gpu"), "5"),
				py.Format(py.Item(p, "max_len"), ">7"), py.Str(py.Item(p, "repo")))
		}
		return
	}
	if command != "env" {
		valueError("Expected list, env or pi-sync")
	}
	name := py.Str(py.Item(document, "default"))
	if len(argv) > 1 {
		name = argv[1]
	}
	if !profiles.Has(name) {
		valueError("Unknown Colab profile")
	}
	p := py.Item(profiles, name)
	var args, include []string
	for _, arg := range py.List(py.GetOr(p, "vllm_args", []any{})) {
		args = append(args, quoted(arg))
	}
	for _, item := range py.List(py.GetOr(p, "download_include", []any{})) {
		text, ok := item.(string)
		if !ok {
			py.Raise("TypeError", "sequence item %d: expected str instance, %s found", len(include), py.TypeName(item))
		}
		include = append(include, text)
	}
	values := []struct {
		key   string
		value any
	}{
		{"PROFILE", name}, {"REPO", py.Item(p, "repo")}, {"GPU", py.Item(p, "gpu")}, {"SERVED", name},
		{"MAX_LEN", py.Str(py.Item(p, "max_len"))}, {"VLLM_ARGS", strings.Join(args, " ")},
		{"HF_INCLUDE", strings.Join(include, " ")}, {"HF_REVISION", py.Or(py.Get(p, "revision"), "")},
		{"CHAT_TEMPLATE_REPO", py.GetOr(p, "chat_template_repo", "")},
	}
	for _, pair := range values {
		fmt.Fprintf(out, "%s=%s\n", pair.key, quoted(pair.value))
	}
}
