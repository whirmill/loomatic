package checks

// check_codex_agents.py, check_codex_plugins.py and check_codex_skills.py, with codex_prompt_skills.py (tests/repo's
// former Python CLIs, ported by the #311 cutover): the Codex diagnostics `installer/sync verify --live` runs. Each has
// a source half (the repository's rendered contract, baseline config and skill selection) and a runtime half (the
// installed codex's model catalog, plugins and prompt); they only read, and run codex's read-only debug commands.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/tools/installer/internal/codexinv"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	codexAgentsPrefix  = "[check_codex_agents] "
	codexPluginsPrefix = "[check_codex_plugins] "
	codexSkillsPrefix  = "[check_codex_skills] "
	codexDir           = "dotfiles/codex/.codex"
	codexConfigPath    = codexDir + "/config.toml"
)

// codexTimeout bounds each codex command (the Python CLIs waited without one); a variable for the tests.
var codexTimeout = 5 * time.Minute

// codexProblems is a diagnostic's failure: its messages, each printed with the diagnostic's prefix.
type codexProblems []string

func (p codexProblems) Error() string { return strings.Join(p, "\n") }

func codexFail(format string, args ...any) error { return codexProblems{fmt.Sprintf(format, args...)} }

// codexCLI runs codex with args.
type codexCLI func(args ...string) result

// codexRunner is codex at bin, in the probe's environment.
func (d Deps) codexRunner(bin string) codexCLI {
	return func(args ...string) result {
		return run(append([]string{bin}, args...), d.environ(), "", codexTimeout)
	}
}

// codexBinary is the codex on the probe's PATH, else the bare name.
func (d Deps) codexBinary() string {
	if found := d.which("codex"); found != "" {
		return found
	}
	return "codex"
}

func codexFailed(done result) bool { return done.TimedOut || done.Err != nil || done.Code != 0 }

// codexDetail is a failed command's stderr, else its stdout (or why it did not finish).
func codexDetail(done result) string {
	switch {
	case done.TimedOut:
		return fmt.Sprintf("timed out after %s seconds", strconv.FormatFloat(codexTimeout.Seconds(), 'f', -1, 64))
	case done.Err != nil:
		return done.Err.Error()
	}
	if text := strings.TrimSpace(done.Stderr); text != "" {
		return text
	}
	return strings.TrimSpace(done.Stdout)
}

// codexMain runs a diagnostic: its progress lines on stdout, its problems on stderr (exit 1).
func codexMain(deps Deps, prefix string, body func(log func(string)) error) int {
	log := func(message string) { fmt.Fprintln(deps.Stdout, prefix+message) }
	err := body(log)
	if err == nil {
		return 0
	}
	var problems codexProblems
	if !errors.As(err, &problems) {
		problems = codexProblems{err.Error()}
	}
	for _, problem := range problems {
		fmt.Fprintln(deps.Stderr, prefix+problem)
	}
	return 1
}

func loadTOMLFile(path string) (*py.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s (%s)", path, py.OSErrorText(err))
	}
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return table, nil
}

func pathExists(path string) bool { _, err := os.Stat(path); return err == nil }

func isDir(path string) bool { info, err := os.Stat(path); return err == nil && info.IsDir() }

func isRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func sortedKeys(set map[string]bool) []string {
	var out []string
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// owners is name -> the owners that expose it, in the order they were added.
type owners struct{ object *py.Object }

func newOwners() *owners { return &owners{py.NewObject()} }

func (o *owners) add(name, owner string) {
	list, _ := o.object.Value(name).([]any)
	o.object.Set(name, append(list, owner))
}

// collisions is the names more than one owner exposes, as Python's dict repr.
func (o *owners) collisions() string {
	found := py.NewObject()
	for _, name := range o.object.Keys() {
		if list := o.object.Value(name).([]any); len(list) > 1 {
			found.Set(name, list)
		}
	}
	if found.Len() == 0 {
		return ""
	}
	return py.Repr(found)
}

func (o *owners) names() []string { return o.object.Keys() }

// --- the prompt's skill catalog (codex_prompt_skills.py) ---

var (
	promptHeading    = regexp.MustCompile(`^#{1,3}\s`)
	promptSkillEntry = regexp.MustCompile(`^- ([A-Za-z0-9_.-]+(?::[A-Za-z0-9_.-]+)*):\s+\S`)
	implicitOff      = regexp.MustCompile(
		`(?m)^policy:[ \t]*\n(?:[ \t]+.*\n)*?[ \t]+allow_implicit_invocation:[ \t]*false\b`)
	skillNameLine = regexp.MustCompile(`(?m)^name:\s*["']?(.+?)["']?\s*$`)
	parentIcon    = regexp.MustCompile(`(?m)^\s*icon_(?:small|large):\s*["']?\.\./`)
)

// splitLines is str.splitlines(): every line boundary Python knows, no trailing empty line.
func splitLines(text string) []string {
	var lines []string
	start := 0
	for index := 0; index < len(text); {
		r, size := utf8.DecodeRuneInString(text[index:])
		switch r {
		case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', ' ', ' ':
			lines = append(lines, text[start:index])
			index += size
			if r == '\r' && index < len(text) && text[index] == '\n' {
				index++
			}
			start = index
			continue
		}
		index += size
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

// AvailableSkillsBlock is the "### Available skills" section of a codex debug prompt-input payload (its first
// developer message's text that has one), up to the next heading.
func AvailableSkillsBlock(payload any) string {
	messages, _ := payload.([]any)
	for _, item := range messages {
		message, ok := py.AsDict(item)
		if !ok || message.Value("role") != "developer" {
			continue
		}
		contents, ok := py.GetOr(message, "content", []any{}).([]any)
		if !ok {
			continue
		}
		for _, raw := range contents {
			content, ok := py.AsDict(raw)
			if !ok {
				continue
			}
			text, ok := content.Value("text").(string)
			if !ok {
				continue
			}
			lines := splitLines(text)
			for index, line := range lines {
				if strings.TrimSpace(line) != "### Available skills" {
					continue
				}
				var entries []string
				for _, candidate := range lines[index+1:] {
					if promptHeading.MatchString(candidate) {
						break
					}
					entries = append(entries, candidate)
				}
				return strings.Join(entries, "\n")
			}
		}
	}
	return ""
}

// AvailableSkillEntryLines is the block's entries ("- name: description (file: ...)").
func AvailableSkillEntryLines(payload any) []string {
	var out []string
	for _, line := range splitLines(AvailableSkillsBlock(payload)) {
		if strings.HasPrefix(line, "- ") {
			out = append(out, line)
		}
	}
	return out
}

// AvailableSkillNames is the names the prompt advertises (a plugin's as plugin:name).
func AvailableSkillNames(payload any) map[string]bool {
	names := map[string]bool{}
	for _, line := range AvailableSkillEntryLines(payload) {
		if match := promptSkillEntry.FindStringSubmatch(line); match != nil {
			names[match[1]] = true
		}
	}
	return names
}

// ImplicitInvocationAllowed is false when the skill's agents/openai.yaml keeps it out of the model prompt (its policy
// block's allow_implicit_invocation: false).
func ImplicitInvocationAllowed(skillDir string) bool {
	metadata := filepath.Join(skillDir, "agents/openai.yaml")
	if !isRegular(metadata) {
		return true
	}
	data, err := os.ReadFile(metadata)
	if err != nil {
		return true
	}
	return !implicitOff.MatchString(string(data) + "\n")
}

// ExposedSkillName is the name a SKILL.md exposes: its frontmatter's name, else fallback (the directory's name).
func ExposedSkillName(skillFile, fallback string) string {
	data, err := os.ReadFile(skillFile)
	if err != nil {
		return fallback
	}
	text := strings.ToValidUTF8(string(data), "�")
	if !strings.HasPrefix(text, "---\n") {
		return fallback
	}
	end := strings.Index(text[4:], "\n---\n")
	if end < 0 {
		return fallback
	}
	match := skillNameLine.FindStringSubmatch(text[4 : 4+end])
	if match == nil {
		return fallback
	}
	if name := strings.TrimSpace(match[1]); name != "" {
		return name
	}
	return fallback
}

// selectedSkillDirs is every selected skill's source directory, sorted by name (the source view the checks validate).
var selectedSkillDirs = func(root string) ([]string, error) {
	return (&codexinv.Inventory{RepoRoot: root}).SelectedSkillDirs(nil)
}

// --- check_codex_agents.py ---

// AgentsMarkers is the Codex-only invariants of the rendered AGENTS.md (the shared ones are the contracts' tests).
var AgentsMarkers = []string{"Root-only orchestration", "orchestration skill", "agents.enabled and multi_agent_v2 are off",
	"One writer per worktree"}

// AgentsMaxBytes is the rendered AGENTS.md's budget.
const AgentsMaxBytes = 6500

func normalizedText(text string) string { return strings.Join(strings.Fields(text), " ") }

// CodexAgentsSourceProblems is the source problems of the Codex instructions and baseline (none when they hold).
func CodexAgentsSourceProblems(root string) []string {
	var found []string
	generated := filepath.Join(root, codexDir, "generated")
	agents := filepath.Join(root, codexDir, "AGENTS.md")
	if pathExists(generated) {
		found = append(found, "Versioned generated Codex snapshots are no longer allowed: "+generated)
	}
	data, err := os.ReadFile(agents)
	if !isRegular(agents) || err != nil {
		return append(found, "Missing AGENTS.md: "+agents)
	}
	if len(data) >= AgentsMaxBytes {
		found = append(found, fmt.Sprintf("global AGENTS.md must remain below %d B", AgentsMaxBytes))
	}
	text := normalizedText(string(data))
	var missing []string
	for _, marker := range AgentsMarkers {
		if !strings.Contains(text, marker) {
			missing = append(missing, marker)
		}
	}
	if len(missing) > 0 {
		found = append(found, "AGENTS.md missing orchestration markers: "+strings.Join(missing, ", "))
	}
	if pathExists(filepath.Join(root, codexDir, "agent-policies")) {
		found = append(found, "agent-policies/ is retired: Codex instructions live in contracts/ (rendered AGENTS.md)")
	}
	config, err := loadTOMLFile(filepath.Join(root, codexConfigPath))
	if err != nil {
		return append(found, err.Error())
	}
	// The built-in personality section is dropped from the developer prompt; the root contract sets the tone.
	if personality := config.Value("personality"); personality != "none" {
		found = append(found, "Portable baseline must set personality = \"none\", got "+py.Repr(personality))
	}
	return append(found, nativeAgentProblems(config)...)
}

// nativeAgentProblems is the baseline's native multi-agent settings that are not off (#626, Codex 0.180.0):
// agents.enabled = false turns every version off unless features.multi_agent_v2 is on, and the deprecated
// features.multi_agent must stay unset (Codex warns at every start while it is set, false included).
func nativeAgentProblems(config *py.Object) []string {
	var found []string
	agents, _ := py.AsDict(py.GetOr(config, "agents", py.NewObject()))
	if agents == nil || agents.Value("enabled") != false {
		found = append(found, "Portable baseline must set [agents] enabled = false (no native subagents)")
	}
	features, _ := py.AsDict(py.GetOr(config, "features", py.NewObject()))
	if features == nil || features.Value("multi_agent_v2") != false {
		found = append(found, "Portable baseline must set [features] multi_agent_v2 = false (it overrides agents.enabled)")
	}
	for _, key := range []string{"multi_agent", "collab"} { // collab: multi_agent's legacy alias
		if features != nil && features.Has(key) {
			found = append(found, "Portable baseline must not set the deprecated [features] "+key+" (agents.enabled = "+
				"false covers it; Codex warns while multi_agent is set)")
		}
	}
	return found
}

// modelPair is a configured model and reasoning effort.
type modelPair struct {
	name   string
	model  string
	effort any
}

// validateModelPairs checks review_model and each pair against the runtime catalog (model -> its efforts).
func validateModelPairs(supported map[string]map[string]bool, pairs []modelPair, reviewModel any) error {
	if review, ok := reviewModel.(string); !ok || supported[review] == nil {
		return codexFail("Portable baseline review_model %s is absent from codex debug models", py.Repr(reviewModel))
	}
	for _, pair := range pairs {
		efforts := supported[pair.model]
		if efforts == nil {
			return codexFail("%s: configured model %s is absent from codex debug models", pair.name,
				py.ReprString(pair.model))
		}
		if effort, ok := pair.effort.(string); !ok || !efforts[effort] {
			return codexFail("%s: effort %s is unsupported by %s in the runtime model catalog", pair.name,
				py.Repr(pair.effort), py.ReprString(pair.model))
		}
	}
	return nil
}

// validateModelCatalog checks the baseline's model and efforts against `codex debug models`.
func validateModelCatalog(codex codexCLI, baseline *py.Object, log func(string)) error {
	done := codex("debug", "models")
	if codexFailed(done) {
		return codexFail("codex debug models failed: %s", codexDetail(done))
	}
	payload, err := py.Loads(done.Stdout)
	if err != nil {
		return codexFail("codex debug models returned invalid JSON")
	}
	supported := map[string]map[string]bool{}
	if object, ok := py.AsDict(payload); ok {
		models, _ := object.Value("models").([]any)
		for _, item := range models {
			model, ok := py.AsDict(item)
			if !ok {
				continue
			}
			slug, ok := model.Value("slug").(string)
			if !ok {
				continue
			}
			efforts := map[string]bool{}
			levels, _ := model.Value("supported_reasoning_levels").([]any)
			for _, level := range levels {
				if entry, ok := py.AsDict(level); ok {
					if effort, ok := entry.Value("effort").(string); ok {
						efforts[effort] = true
					}
				}
			}
			supported[slug] = efforts
		}
	}
	model, modelOK := baseline.Value("model").(string)
	effort, effortOK := baseline.Value("model_reasoning_effort").(string)
	if !modelOK || !effortOK {
		return codexFail("Portable baseline must define model and model_reasoning_effort")
	}
	pairs := []modelPair{{"portable-baseline", model, effort},
		{"plan-mode", model, py.GetOr(baseline, "plan_mode_reasoning_effort", "")}}
	if err := validateModelPairs(supported, pairs, baseline.Value("review_model")); err != nil {
		return err
	}
	log(fmt.Sprintf("Validated %d model/effort pairs and review_model against codex debug models", len(pairs)))
	return nil
}

// CodexAgents is `check check_codex_agents.py [--runtime-models] [--codex-bin BIN]`.
func CodexAgents(argv []string, deps Deps) int {
	var runtimeModels bool
	var bin string
	parser := cli.New("check_codex_agents.py", "Validate root-only Codex instructions and routing policy.")
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	parser.Flag(&runtimeModels, "Also validate baseline model/effort pairs against the current Codex runtime catalog.",
		"--runtime-models")
	parser.String(&bin, "", "--codex-bin")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	if bin == "" {
		bin = deps.codexBinary()
	}
	return codexMain(deps, codexAgentsPrefix, func(log func(string)) error {
		if problems := CodexAgentsSourceProblems(deps.Root); len(problems) > 0 {
			return codexProblems(problems)
		}
		if runtimeModels {
			config, err := loadTOMLFile(filepath.Join(deps.Root, codexConfigPath))
			if err != nil {
				return err
			}
			if err := validateModelCatalog(deps.codexRunner(bin), config, log); err != nil {
				return err
			}
		}
		log("Validated root-only Codex instructions and routing policy")
		return nil
	})
}

// --- check_codex_plugins.py ---

var (
	// disabledPlugins is the plugins the baseline keeps off and Codex must not report enabled.
	disabledPlugins = []string{"template-creator@openai-primary-runtime"}
	// pluginOwnedSourceNames is the GitHub plugin's skill names no runtime skill may reuse.
	pluginOwnedSourceNames = []string{"gh-address-comments", "gh-fix-ci", "github", "yeet"}
	// baselinePlugins is the plugin choices the baseline enables (dormant while features.plugins is off).
	baselinePlugins = []string{"code-review@openai-bundled", "github@openai-curated-remote"}
)

// ConfiguredPlugins is the plugin choices a machine gets once its overlay turns features.plugins back on; the portable
// baseline keeps plugins and apps off (their prompt sections cost every session) and launches no global MCP server.
func ConfiguredPlugins(root string) (map[string]bool, error) {
	config, err := loadTOMLFile(filepath.Join(root, codexConfigPath))
	if err != nil {
		return nil, err
	}
	features, featuresOK := py.AsDict(py.GetOr(config, "features", py.NewObject()))
	for _, feature := range []string{"plugins", "apps"} {
		if !featuresOK || features.Value(feature) != false {
			return nil, codexFail("Portable baseline must keep features.%s = false (re-enable per machine in "+
				"config.local.toml)", feature)
		}
	}
	// No global MCP server: a server belongs to an authorized connector or a project's own config (docs/codex.md).
	if servers, ok := py.AsDict(py.GetOr(config, "mcp_servers", py.NewObject())); !ok || servers.Len() > 0 {
		return nil, codexFail("Portable baseline must not launch global MCP servers ([mcp_servers] must be empty)")
	}
	plugins, ok := py.AsDict(py.GetOr(config, "plugins", py.NewObject()))
	if !ok {
		return nil, codexFail("Portable baseline [plugins] must be a table")
	}
	for _, id := range plugins.Keys() {
		if settings, ok := py.AsDict(plugins.Value(id)); ok && settings.Has("mcp_servers") {
			return nil, codexFail("%s: plugin-provided MCP policy must be reviewed before adding baseline mcp_servers "+
				"overrides", id)
		}
	}
	enabled := map[string]bool{}
	for _, id := range plugins.Keys() {
		if settings, ok := py.AsDict(plugins.Value(id)); ok && settings.Value("enabled") == true {
			enabled[id] = true
		}
	}
	if got := sortedKeys(enabled); !slices.Equal(got, baselinePlugins) {
		return nil, codexFail("Portable baseline plugin set drifted: %s", py.Repr(got))
	}
	for _, id := range []string{"sites@openai-curated-remote", "work-pets@openai-curated-remote"} {
		if plugins.Has(id) {
			return nil, codexFail("Stock plugin has a portable override: %s", id)
		}
	}
	for _, id := range disabledPlugins {
		if settings, ok := py.AsDict(plugins.Value(id)); !ok || settings.Value("enabled") != false {
			return nil, codexFail("Persistent disabled-plugin policy missing: %s", id)
		}
	}
	return enabled, nil
}

// validateSourceOwnership: the runtime skills (dirs) must not shadow each other or a plugin-owned name.
func validateSourceOwnership(dirs []string) error {
	found := newOwners()
	for _, dir := range dirs {
		found.add(ExposedSkillName(filepath.Join(dir, "SKILL.md"), filepath.Base(dir)), filepath.Base(dir))
	}
	if collisions := found.collisions(); collisions != "" {
		return codexFail("Repository exposed-name collisions: %s", collisions)
	}
	var owned []string
	for _, name := range found.names() {
		if slices.Contains(pluginOwnedSourceNames, name) {
			owned = append(owned, name)
		}
	}
	sort.Strings(owned)
	if len(owned) > 0 {
		return codexFail("Runtime skills reuse GitHub plugin-owned names: %s", strings.Join(owned, ", "))
	}
	return nil
}

// featureEnabled is a Codex feature flag's effective state (`codex features list`: name, stage, true/false a line).
func featureEnabled(codex codexCLI, name string) (bool, error) {
	done := codex("features", "list")
	if codexFailed(done) {
		return false, codexFail("codex features list failed: %s", codexDetail(done))
	}
	for _, line := range splitLines(done.Stdout) {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == name {
			if last := fields[len(fields)-1]; last == "true" || last == "false" {
				return last == "true", nil
			}
		}
	}
	return false, codexFail("codex features list does not report the %s feature", name)
}

// installedPlugins is `codex plugin list --json`'s installed plugins.
func installedPlugins(codex codexCLI) ([]*py.Object, error) {
	done := codex("plugin", "list", "--json")
	if codexFailed(done) {
		return nil, codexFail("codex plugin list --json failed: %s", codexDetail(done))
	}
	payload, err := py.Loads(done.Stdout)
	if err != nil {
		return nil, codexFail("codex plugin list --json returned invalid JSON")
	}
	var installed any = []any{}
	if object, ok := py.AsDict(payload); ok {
		installed = py.GetOr(object, "installed", []any{})
	}
	list, ok := installed.([]any)
	if !ok {
		return nil, codexFail("codex plugin list --json has no installed plugin list")
	}
	var out []*py.Object
	for _, item := range list {
		if plugin, ok := py.AsDict(item); ok {
			out = append(out, plugin)
		}
	}
	return out, nil
}

// pluginSkillFiles is an installed plugin's SKILL.md files from its local manifest (sorted), or remote: a remote
// plugin's (no local manifest to read).
func pluginSkillFiles(plugin *py.Object) (files []string, remote bool, err error) {
	id := py.Str(plugin.Value("pluginId"))
	source, ok := py.AsDict(plugin.Value("source"))
	if !ok {
		return nil, false, codexFail("%s: plugin source must be an object", id)
	}
	kind := source.Value("source")
	if kind == "remote" {
		if value, ok := source.Value("id").(string); !ok || value == "" {
			return nil, false, codexFail("%s: remote plugin source requires a nonempty id", id)
		}
		return nil, true, nil
	}
	path, ok := source.Value("path").(string)
	if kind != "local" || !ok || path == "" {
		return nil, false, codexFail("%s: local plugin source requires a nonempty path", id)
	}
	manifestPath := filepath.Join(path, ".codex-plugin/plugin.json")
	if !isRegular(manifestPath) {
		return nil, false, codexFail("%s: missing plugin manifest at %s", id, manifestPath)
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, false, codexFail("%s: invalid plugin manifest: %s", id, py.OSErrorText(err))
	}
	value, err := py.Loads(string(data))
	if err != nil {
		return nil, false, codexFail("%s: invalid plugin manifest: %v", id, err)
	}
	manifest, ok := py.AsDict(value)
	if !ok {
		return nil, false, codexFail("%s: invalid plugin manifest: not a JSON object", id)
	}
	face := py.GetOr(manifest, "interface", py.NewObject())
	faceObject, faceOK := py.AsDict(face)
	if py.Truthy(face) && !faceOK {
		return nil, false, codexFail("%s: interface must be an object", id)
	}
	var prompts any = []any{}
	if faceOK {
		prompts = py.GetOr(faceObject, "defaultPrompt", []any{})
	}
	list, ok := prompts.([]any)
	if ok {
		for _, item := range list {
			if _, isString := item.(string); !isString {
				ok = false
			}
		}
	}
	if !ok {
		return nil, false, codexFail("%s: interface.defaultPrompt must be a string list", id)
	}
	tooLong := len(list) > 3
	for _, item := range list {
		tooLong = tooLong || utf8.RuneCountInString(item.(string)) > 128
	}
	if tooLong {
		return nil, false, codexFail("%s: defaultPrompt exceeds 3 entries or 128 characters", id)
	}
	skillsValue, ok := manifest.Value("skills").(string)
	if !ok {
		return []string{}, false, nil
	}
	root := skillsValue
	if !filepath.IsAbs(root) {
		root = filepath.Join(path, root)
	}
	if absolute, err := filepath.Abs(root); err == nil {
		root = absolute
	}
	root = skills.Resolve(root)
	if !isDir(root) {
		return nil, false, codexFail("%s: manifest skills path is missing: %s", id, root)
	}
	entries, _ := os.ReadDir(root)
	files = []string{}
	for _, entry := range entries {
		candidate := filepath.Join(root, entry.Name(), "SKILL.md")
		if _, err := os.Lstat(candidate); err == nil && isDir(filepath.Join(root, entry.Name())) {
			files = append(files, candidate)
		}
	}
	return files, false, nil
}

// pluginRuntime is the runtime half's inputs: the installed codex and the repository's selected skill directories.
type pluginRuntime struct {
	codex     codexCLI
	skillDirs func() ([]string, error)
	log       func(string)
}

// validate checks the installed plugins against the baseline's choices (expected) and the prompt's discovery.
func (p pluginRuntime) validate(expected map[string]bool, strict, pluginsEnabled bool) error {
	installed, err := installedPlugins(p.codex)
	if err != nil {
		return err
	}
	byID := map[string]*py.Object{}
	for _, plugin := range installed {
		if id, ok := plugin.Value("pluginId").(string); ok {
			byID[id] = plugin
		}
	}
	for _, id := range disabledPlugins {
		if plugin := byID[id]; plugin != nil && plugin.Value("enabled") == true {
			return codexFail("Native plugin remains enabled despite intended policy: %s", id)
		}
	}
	if !pluginsEnabled {
		// The baseline default: Codex loads no plugin, so none may report as enabled.
		var loaded []string
		for _, plugin := range installed {
			if plugin.Value("enabled") == true {
				loaded = append(loaded, py.Str(plugin.Value("pluginId")))
			}
		}
		sort.Strings(loaded)
		if len(loaded) > 0 {
			return codexFail("features.plugins is off but Codex reports enabled plugins: %s", strings.Join(loaded, ", "))
		}
		p.log("features.plugins is off: no plugin is loaded, the baseline plugin choices are dormant")
		return nil
	}
	for _, id := range sortedKeys(expected) {
		plugin := byID[id]
		if plugin == nil || plugin.Value("installed") != true {
			return codexFail("Configured baseline plugin is not installed: %s", id)
		}
		if plugin.Value("enabled") != true {
			return codexFail("Configured baseline plugin is not enabled: %s", id)
		}
	}
	promptNames := map[string]bool{}
	if done := p.codex("debug", "prompt-input", "plugin discovery smoke"); codexFailed(done) {
		message := "codex debug prompt-input failed: " + codexDetail(done)
		if strict {
			return codexFail("%s", message)
		}
		p.log("Contextual prompt discovery unavailable in this CLI surface: " + message)
	} else {
		payload, err := py.Loads(done.Stdout)
		if err != nil {
			return codexFail("codex debug prompt-input returned invalid JSON")
		}
		promptNames = AvailableSkillNames(payload)
	}
	found := newOwners()
	var remoteUnverified []string
	localVerified := 0
	for _, plugin := range installed {
		if plugin.Value("installed") != true || plugin.Value("enabled") != true {
			continue
		}
		id := py.Str(plugin.Value("pluginId"))
		files, remote, err := pluginSkillFiles(plugin)
		if err != nil {
			return err
		}
		if remote {
			remoteUnverified = append(remoteUnverified, id)
			continue
		}
		localVerified++
		for _, file := range files {
			raw := ExposedSkillName(file, filepath.Base(filepath.Dir(file)))
			found.add(raw, id)
			qualified := py.Str(py.GetOr(plugin, "name", "")) + ":" + raw
			if !promptNames[qualified] {
				if strict {
					return codexFail("Enabled plugin skill is not discovered: %s", qualified)
				}
				p.log("Contextual prompt discovery unavailable in this CLI surface: " + qualified)
			}
			agent := filepath.Join(filepath.Dir(file), "agents/openai.yaml")
			if data, err := os.ReadFile(agent); err == nil && isRegular(agent) && parentIcon.Match(data) {
				p.log(fmt.Sprintf("Upstream manifest warning attribution: %s/%s uses parent-relative icon metadata", id,
					filepath.Base(filepath.Dir(file))))
			}
		}
	}
	dirs, err := p.skillDirs()
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		found.add(ExposedSkillName(filepath.Join(dir, "SKILL.md"), filepath.Base(dir)), "repo:"+filepath.Base(dir))
	}
	if collisions := found.collisions(); collisions != "" {
		return codexFail("Plugin/repository exposed-name collisions: %s", collisions)
	}
	if len(remoteUnverified) > 0 {
		sort.Strings(remoteUnverified)
		message := "Remote plugin manifests and skill inventories unverified (no local source path): " +
			strings.Join(remoteUnverified, ", ")
		if strict {
			return codexFail("%s; strict prompt discovery cannot establish complete remote skill inventory", message)
		}
		p.log(message)
	}
	p.log(fmt.Sprintf("Validated %d local enabled plugin manifests", localVerified))
	return nil
}

// CodexPlugins is `check check_codex_plugins.py [--source-only] [--strict-prompt-discovery] [--repo-root ROOT]
// [--codex-bin BIN]`.
func CodexPlugins(argv []string, deps Deps) int {
	var sourceOnly, strict bool
	root, bin := deps.Root, ""
	parser := cli.New("check_codex_plugins.py", "Validate Codex plugin ownership and discovery.")
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	parser.Flag(&sourceOnly, "", "--source-only")
	parser.Flag(&strict, "Fail when an enabled plugin skill is not exposed by codex debug prompt-input.",
		"--strict-prompt-discovery")
	parser.String(&root, "", "--repo-root")
	parser.String(&bin, "", "--codex-bin")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	if bin == "" {
		bin = deps.codexBinary()
	}
	if absolute, err := filepath.Abs(root); err == nil {
		root = skills.Resolve(absolute)
	}
	return codexMain(deps, codexPluginsPrefix, func(log func(string)) error {
		expected, err := ConfiguredPlugins(root)
		if err != nil {
			return err
		}
		dirs, err := selectedSkillDirs(root)
		if err != nil {
			return err
		}
		if err := validateSourceOwnership(dirs); err != nil {
			return err
		}
		if !sourceOnly {
			codex := deps.codexRunner(bin)
			enabled, err := featureEnabled(codex, "plugins")
			if err != nil {
				return err
			}
			runtime := pluginRuntime{codex: codex, log: log, skillDirs: func() ([]string, error) {
				return selectedSkillDirs(root)
			}}
			if err := runtime.validate(expected, strict, enabled); err != nil {
				return err
			}
		}
		log("Codex plugin checks passed within reported source coverage")
		return nil
	})
}

// --- check_codex_skills.py ---

var (
	// WorkflowSkills is the shared method skills Codex must load at runtime, as Pi and Claude do.
	WorkflowSkills = []string{"database-workflow", "exploration", "forge-pr-workflow", "git-publish-workflow",
		"implementation", "incident-triage", "review", "security-audit"}
	// DisabledSystemSkills is Codex's bundled .system skills the baseline turns off by name ([[skills.config]]).
	DisabledSystemSkills = []string{"imagegen", "openai-docs", "skill-creator", "skill-installer"}
	// StaleOrchestrationMarkers is sub-agent wording a workflow skill must not carry (the root contract has the rules).
	StaleOrchestrationMarkers = []string{"If you are already running as", "do not delegate again to", "fork_context",
		"ROUTING_MODE=GENERIC_CHILD"}
	// RetiredPaths is the retired source paths that must not return (relative to the repository, what it was).
	RetiredPaths = [][2]string{
		{codexDir + "/generated", "Versioned generated Codex snapshots are no longer allowed"},
		{codexDir + "/skills", "Vendored Codex skill catalog is retired and must not be recreated"},
		{codexDir + "/fetched-skills.toml", "Fetched Codex skill manifest is retired and must not be recreated"},
	}
)

const (
	maxExposedSkills      = 40
	maxSkillMetadataChars = 15_000
)

// DisabledSkillNames is the names a config's [[skills.config]] entries turn off by name (the last entry per name wins;
// a path selector is not a name).
func DisabledSkillNames(config *py.Object) map[string]bool {
	state := py.NewObject()
	var listed any = []any{}
	if table, ok := py.AsDict(py.GetOr(config, "skills", py.NewObject())); ok {
		listed = py.GetOr(table, "config", []any{})
	}
	entries, _ := listed.([]any)
	for _, item := range entries {
		entry, ok := py.AsDict(item)
		if !ok || entry.Has("path") {
			continue
		}
		name, nameOK := entry.Value("name").(string)
		enabled, enabledOK := entry.Value("enabled").(bool)
		if nameOK && enabledOK {
			state.Set(name, enabled)
		}
	}
	off := map[string]bool{}
	for _, name := range state.Keys() {
		if state.Value(name) == false {
			off[name] = true
		}
	}
	return off
}

// validateSyncedSkillTree checks an installed skill is real files (no link) and returns the name it exposes.
func validateSyncedSkillTree(dir, label string) (string, error) {
	title := strings.ToUpper(label[:1]) + strings.ToLower(label[1:])
	skillFile := filepath.Join(dir, "SKILL.md")
	switch {
	case !isDir(dir):
		return "", codexFail("Missing synced %s directory: %s", label, dir)
	case isSymlink(dir):
		return "", codexFail("%s directory is still a symlink: %s", title, dir)
	case !isRegular(skillFile):
		return "", codexFail("Missing %s SKILL.md: %s", label, skillFile)
	case isSymlink(skillFile):
		return "", codexFail("%s SKILL.md is still a symlink: %s", title, skillFile)
	}
	nested := false
	_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && path != dir && entry.Type()&os.ModeSymlink != 0 {
			nested = true
			return filepath.SkipAll
		}
		return nil
	})
	if nested {
		return "", codexFail("%s contains nested symlinks instead of real synced files: %s", title, dir)
	}
	return ExposedSkillName(skillFile, filepath.Base(dir)), nil
}

// OrchestratingSkillProblems is a workflow skill's problems: its name, and stale sub-agent wording.
func OrchestratingSkillProblems(sourceDir string) []string {
	name := filepath.Base(sourceDir)
	skillFile := filepath.Join(sourceDir, "SKILL.md")
	if !isRegular(skillFile) {
		return []string{"Missing source SKILL.md for orchestrating skill: " + name}
	}
	var found []string
	data, _ := os.ReadFile(skillFile)
	text := normalizedText(strings.ToValidUTF8(string(data), "�"))
	if exposed := ExposedSkillName(skillFile, name); exposed != name {
		found = append(found, fmt.Sprintf("%s: frontmatter name must match directory name, got %s", name,
			py.ReprString(exposed)))
	}
	// Delegation invariants live in AGENTS.md and its contract check; a skill may refer to that contract.
	var present []string
	for _, marker := range StaleOrchestrationMarkers {
		if strings.Contains(text, marker) {
			present = append(present, marker)
		}
	}
	if len(present) > 0 {
		found = append(found, fmt.Sprintf("%s: stale sub-agent orchestration wording: %s", name,
			strings.Join(present, ", ")))
	}
	return found
}

// RetiredPathProblems is the retired paths present under root.
func RetiredPathProblems(root string) []string {
	var found []string
	for _, entry := range RetiredPaths {
		if path := filepath.Join(root, entry[0]); pathExists(path) {
			found = append(found, entry[1]+": "+path)
		}
	}
	return found
}

// CodexSkillsSourceProblems is the source problems of the selected skills and the baseline's skill policy.
func CodexSkillsSourceProblems(root string) []string {
	found := RetiredPathProblems(root)
	dirs, err := selectedSkillDirs(root)
	if err != nil {
		return append(found, err.Error())
	}
	selected := map[string]bool{}
	for _, dir := range dirs {
		selected[filepath.Base(dir)] = true
	}
	var missing []string
	for _, name := range WorkflowSkills {
		if !selected[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		found = append(found, "Workflow skills are not installed as runtime skills: "+strings.Join(missing, ", "))
	}
	for _, dir := range dirs {
		if slices.Contains(WorkflowSkills, filepath.Base(dir)) {
			found = append(found, OrchestratingSkillProblems(dir)...)
		}
	}
	config, err := loadTOMLFile(filepath.Join(root, codexConfigPath))
	if err != nil {
		return append(found, err.Error())
	}
	disabled := DisabledSkillNames(config)
	var notOff []string
	for _, name := range DisabledSystemSkills {
		if !disabled[name] {
			notOff = append(notOff, name)
		}
	}
	if len(notOff) > 0 {
		found = append(found, "Baseline [[skills.config]] does not turn off these .system skills by name: "+
			strings.Join(notOff, ", "))
	}
	return found
}

// runtimeSkills is the shared skills a sync installs into home (a variable: the tests' stand-in).
var runtimeSkills = codexinv.RuntimeSkills

// validateSkillRuntime checks the installed skills' layout and the prompt's discovery and budget.
func validateSkillRuntime(root, codexHome, home string, codex codexCLI, log func(string)) error {
	base := filepath.Join(codexHome, "skills")
	managed, err := runtimeSkills(root, home)
	if err != nil {
		return err
	}
	sort.Strings(managed)
	if len(managed) == 0 {
		return codexFail("No managed custom runtime skills found")
	}
	expected := map[string]string{}
	for _, name := range managed {
		exposed, err := validateSyncedSkillTree(filepath.Join(base, name), "skill")
		if err != nil {
			return err
		}
		expected[name] = exposed
		log("Layout ok for " + name)
	}
	done := codex("debug", "prompt-input", "codex skill smoke test")
	if codexFailed(done) {
		return codexFail("codex debug prompt-input failed: %s", codexDetail(done))
	}
	payload, err := py.Loads(done.Stdout)
	if err != nil {
		return codexFail("codex debug prompt-input returned invalid JSON")
	}
	discovered := AvailableSkillNames(payload)
	if len(discovered) == 0 {
		return codexFail("Could not extract the Available skills list from codex debug prompt-input")
	}
	// The installed config (baseline plus overlay) decides; a name it turns off must not reach the prompt.
	if installed := filepath.Join(codexHome, "config.toml"); isRegular(installed) {
		config, err := loadTOMLFile(installed)
		if err != nil {
			return err
		}
		var advertised []string
		for _, name := range sortedKeys(DisabledSkillNames(config)) {
			if discovered[name] {
				advertised = append(advertised, name)
			}
		}
		if len(advertised) > 0 {
			return codexFail("Skills turned off by name are still advertised to the model: %s",
				strings.Join(advertised, ", "))
		}
	}
	for _, name := range managed {
		exposed := expected[name]
		// A user-invoked skill (e.g. finish-pr) must stay out of the model prompt.
		if !ImplicitInvocationAllowed(filepath.Join(base, name)) {
			if discovered[exposed] {
				return codexFail("Explicit-only skill is advertised to the model: %s", name)
			}
			log("Explicit-only skill stays out of the prompt: " + name)
			continue
		}
		if !discovered[exposed] {
			return codexFail("Prompt input did not include discovered skill: %s (exposed as %s)", name, exposed)
		}
		log(fmt.Sprintf("Prompt discovery ok for %s (%s)", name, exposed))
	}
	dirs, err := selectedSkillDirs(root)
	if err != nil {
		return err
	}
	sources := newOwners()
	for _, dir := range dirs {
		sources.add(ExposedSkillName(filepath.Join(dir, "SKILL.md"), filepath.Base(dir)), filepath.Base(dir))
	}
	if collisions := sources.collisions(); collisions != "" {
		return codexFail("Source skill exposed-name collisions: %s", collisions)
	}
	lines := AvailableSkillEntryLines(payload)
	chars := 0
	for _, line := range lines {
		chars += utf8.RuneCountInString(line) + 1
	}
	switch {
	case len(lines) > maxExposedSkills:
		return codexFail("Prompt exposes %d skills; budget is %d", len(lines), maxExposedSkills)
	case chars > maxSkillMetadataChars:
		return codexFail("Prompt skill metadata is %d chars; budget is %d", chars, maxSkillMetadataChars)
	case len(discovered) != len(lines):
		return codexFail("Prompt contains duplicate exposed skill names")
	}
	log(fmt.Sprintf("Prompt budget ok: %d skills, %d metadata chars", len(lines), chars))
	log("All managed custom skills passed layout and prompt discovery checks")
	return nil
}

// CodexSkills is `check check_codex_skills.py [--source-only]`.
func CodexSkills(argv []string, deps Deps) int {
	var sourceOnly bool
	parser := cli.New("check_codex_skills.py", "Validate the Codex runtime skills (shared skills/) and their runtime "+
		"exposure.")
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	parser.Flag(&sourceOnly, "Validate selected source skills and contracts without $CODEX_HOME or Codex runtime "+
		"checks.", "--source-only")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	home := deps.home()
	codexHome, _ := deps.getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	return codexMain(deps, codexSkillsPrefix, func(log func(string)) error {
		if problems := CodexSkillsSourceProblems(deps.Root); len(problems) > 0 {
			return codexProblems(problems)
		}
		if sourceOnly {
			log("Selected source skills and orchestration contracts passed")
			return nil
		}
		if base := filepath.Join(codexHome, "skills"); !isDir(base) {
			return codexFail("Missing target skills directory: %s", base)
		}
		installedHome := home
		if filepath.Base(codexHome) == ".codex" {
			installedHome = filepath.Dir(codexHome)
		}
		return validateSkillRuntime(deps.Root, codexHome, installedHome, deps.codexRunner(deps.codexBinary()), log)
	})
}
