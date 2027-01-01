package app

// test_pi_bootstrap.py: the Pi component: settings, models, web access and ask-user-question merges, API keys from the
// environment and ~/.config/zsh/secrets.zsh, the local packages and their npm ci, symlink safety, the selected skills
// and the shell tools' floors. Adapted: Python's watch_replacement (patched os.replace and shutil.move) is inode
// comparisons (the backup a copy, the file replaced by one rename); its patches of install_package_lists, runner.run
// and runner.log are Stubs.PackageLists, Runner.Fake and the captured output.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/checks"
	"github.com/whirmill/loomatic/tools/installer/internal/picfg"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// piKeys is the API key variables, empty unless a test sets them.
var piKeys = []string{"OPENROUTER_API_KEY=", "ANTHROPIC_API_KEY=", "ZAI_API_KEY="}

type piFixture struct {
	t        *testing.T
	repo     string
	manifest *py.Object
	baseline *py.Object
}

func newPiFixture(t *testing.T) *piFixture {
	repo := fixtureRepo(t)
	baseline, err := picfg.LoadSettings(filepath.Join(repo, "dotfiles/pi/.pi/agent/settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	return &piFixture{t, repo, loadManifest(t, repo), baseline}
}

// app is an installer of repo ("": the fixture's) for home, its environment the empty API keys and env.
func (f *piFixture) app(home, repo string, dryRun bool, env ...string) *testApp {
	f.t.Helper()
	if repo == "" {
		repo = f.repo
	}
	var out, errs bytes.Buffer
	environ := append(append([]string{"HOME=" + home, "PATH=" + gokit.SystemPath()}, piKeys...), env...)
	a, err := New(repo, home, f.manifest, dryRun, Deps{Stdout: &out, Stderr: &errs, Environ: environ})
	if err != nil {
		f.t.Fatal(err)
	}
	return &testApp{a, &out, &errs}
}

func (f *piFixture) install(a *testApp) {
	f.t.Helper()
	if err := a.ApplyInstall([]string{"pi"}, true); err != nil {
		f.t.Fatalf("%v\n%s", err, a.out)
	}
}

func (f *piFixture) installErr(a *testApp) error { return a.ApplyInstall([]string{"pi"}, true) }

func settingsOf(t *testing.T, path string) *py.Object {
	t.Helper()
	value, err := picfg.LoadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func (f *piFixture) merge(current *py.Object) *py.Object {
	f.t.Helper()
	merged, err := picfg.MergeSettings(current, f.baseline)
	if err != nil {
		f.t.Fatal(err)
	}
	return merged
}

func jsonOf(t *testing.T, text string) *py.Object {
	t.Helper()
	value, err := py.Loads(text)
	if err != nil {
		t.Fatal(err)
	}
	return py.Dict(value)
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	writeFile(t, path, []byte(py.MustDumps(value, py.DumpOptions{})), 0o644)
}

func containsValue(list any, item any) bool {
	return slices.ContainsFunc(py.Iter(list), func(value any) bool { return py.Equal(value, item) })
}

// piOnMiseNode is the managed ~/.local/bin/pi and mise's node, as the explicit install's package step leaves them.
func piOnMiseNode(t *testing.T, a *testApp) string {
	t.Helper()
	node, err := a.MiseNode(nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, node, []byte("#!/bin/sh\n"), 0o755)
	writeFile(t, filepath.Join(a.Home, ".local/bin/pi"), []byte("#!/bin/sh\n"), 0o755)
	return node
}

func TestPiSyncPreservesColabConfigResourceFilters(t *testing.T) {
	f := newPiFixture(t)
	home := tempHome(t)
	settings := filepath.Join(home, ".pi/agent/settings.json")
	entry := jsonOf(t, `{"source": "./packages/pi-gpu", "extensions": ["colab/index.ts"], "skills": []}`)
	writeJSONFile(t, settings, py.NewObject("packages", []any{entry}))
	for range 2 {
		f.install(f.app(home, "", false))
		if !containsValue(settingsOf(t, settings).Value("packages"), entry) {
			t.Error("the colab filter was lost")
		}
	}
}

// Moved from test_pi_packages_migration.py (stage 8c, #171) without its former-entry migration: the GPU kits' entry
// stays where and as the kits' components and the user left it.
func TestAPiGpuEntryKeepsItsPlaceOptionsAndFilter(t *testing.T) {
	f := newPiFixture(t)
	gpu := "./packages/pi-gpu"
	mine := jsonOf(t, `{"source": "./packages/pi-gpu", "extensions": ["azure/index.ts"], "skills": []}`)
	result := f.merge(py.NewObject("packages", []any{"npm:mine@1", mine}))
	if packages := py.Iter(result.Value("packages")); !py.Equal(packages[:2], []any{"npm:mine@1", mine}) {
		t.Errorf("packages %v", packages[:2])
	}
	if !py.Equal(f.merge(result), result) {
		t.Error("the merge is not idempotent")
	}
	// A pi-gpu entry without a filter loads every kit already; it stays as it is.
	result = f.merge(py.NewObject("packages", []any{gpu}))
	var found []any
	for _, item := range py.Iter(result.Value("packages")) {
		if source, _ := picfg.SourceOf(item); source == gpu {
			found = append(found, item)
		}
	}
	if !py.Equal(found, []any{gpu}) {
		t.Errorf("pi-gpu entries %v", found)
	}
}

func TestPiSyncKeepsVastPackageEnabled(t *testing.T) {
	f := newPiFixture(t)
	home := tempHome(t)
	settings := filepath.Join(home, ".pi/agent/settings.json")
	enabled := jsonOf(t, `{"source": "./packages/pi-gpu", "extensions": ["index.ts"]}`) // as a GPU kit component writes it
	writeJSONFile(t, settings, py.NewObject("packages", []any{enabled}))
	f.install(f.app(home, "", false))
	packages := settingsOf(t, settings).Value("packages")
	if !containsValue(packages, enabled) || containsValue(packages, jsonOf(t, `{"source": "./packages/pi-gpu", "extensions": []}`)) {
		t.Errorf("packages %v", packages)
	}
}

func TestNpmPinSelectsManagedThemeAndKeepsResourcePreferences(t *testing.T) {
	f := newPiFixture(t)
	merged := f.merge(jsonOf(t, `{"theme": "dracula", "packages": [{"source": "npm:pi-worktrunk@0.13.1", "themes": []}]}`))
	if merged.Value("theme") != "merino-dark" {
		t.Errorf("the managed theme replaces a local choice: %v", merged.Value("theme"))
	}
	var pinned []any
	for _, item := range py.Iter(merged.Value("packages")) {
		if object, ok := item.(*py.Object); ok && object.Value("source") == "npm:pi-worktrunk@0.13.2" {
			pinned = append(pinned, item)
		}
	}
	if !py.Equal(pinned, []any{jsonOf(t, `{"source": "npm:pi-worktrunk@0.13.2", "themes": []}`)}) {
		t.Errorf("pinned %v", pinned)
	}
	if !py.Equal(f.merge(merged), merged) || f.baseline.Value("theme") != "merino-dark" {
		t.Error("not idempotent or the baseline changed")
	}
}

// docs/pi-harness.md: dropping `theme` from the managed baseline keeps another theme.
func TestABaselineWithoutThemeKeepsTheInstalledOne(t *testing.T) {
	f := newPiFixture(t)
	baseline := f.baseline.Copy()
	baseline.Delete("theme")
	merged, err := picfg.MergeSettings(py.NewObject("theme", "dracula"), baseline)
	if err != nil || merged.Value("theme") != "dracula" {
		t.Errorf("theme %v %v", merged, err)
	}
	if empty, _ := picfg.MergeSettings(py.NewObject(), baseline); empty.Has("theme") {
		t.Error("a theme appeared")
	}
}

func mtime(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime().UnixNano()
}

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestFreshSyncRepeatAndLocalPreservation(t *testing.T) {
	f := newPiFixture(t)
	home := filepath.Join(tempHome(t), "home")
	root := filepath.Join(home, ".pi/agent")
	custom := jsonOf(t, `{"theme": "local-theme", "retry": {"enabled": false}, "defaultModel": "old", "showHardwareCursor": false, `+
		`"modelThinkingLevels": {"custom/model": "low"}, "enabledModels": ["custom/model"], `+
		`"packages": [{"source": "npm:pi-worktrunk", "extensions": ["only-me"]}, "npm:unmanaged@3"]}`)
	writeJSONFile(t, filepath.Join(root, "settings.json"), custom)
	protected := map[string]string{"prompts/custom.md": "local prompt", "extensions/custom.ts": "// local extension",
		"auth.json": "opaque-fixture", "trust.json": "local-trust", "sessions/session.jsonl": "local-session",
		"skills/custom/SKILL.md": "local-skill", "cache/local": "local-cache", "pi-subagent/parent/worker.json": "local-worker-state",
		"notify.json": "opaque-local-notifications", "packages/pi-subagent-policy/local-note": "preserve local addition",
		"packages/pi-engram-memory/local-note": "preserve local memory addition", "themes/dracula.json": "local theme"}
	for name, body := range protected {
		writeFile(t, filepath.Join(root, name), []byte(body), 0o644)
	}
	models := jsonOf(t, `{"providers": {"openrouter": {"apiKey": "opaque-local-credential", "headers": {"X-Local": "local"}, `+
		`"models": [{"id": "local/model", "name": "Local"}]}, "local": {"models": [{"id": "only-local"}]}}}`)
	writeJSONFile(t, filepath.Join(root, "models.json"), models)
	f.install(f.app(home, "", false))
	installedModels := settingsOf(t, filepath.Join(root, "models.json"))
	openrouter := py.Dict(py.Get(installedModels.Value("providers"), "openrouter"))
	if openrouter.Value("apiKey") != "opaque-local-credential" || !py.Equal(openrouter.Value("headers"), py.NewObject("X-Local", "local")) ||
		!containsValue(openrouter.Value("models"), jsonOf(t, `{"id": "local/model", "name": "Local"}`)) ||
		!py.Equal(py.Get(installedModels.Value("providers"), "local"), py.Get(models.Value("providers"), "local")) {
		t.Errorf("models %s", py.MustDumps(installedModels, py.DumpOptions{}))
	}
	settings := settingsOf(t, filepath.Join(root, "settings.json"))
	if settings.Value("theme") != "merino-dark" {
		t.Error("a managed top-level key replaces local-theme")
	}
	for _, name := range []string{"merino-dark", "claude-dark-teal"} {
		theme := filepath.Join(root, "themes", name+".json")
		if !bytes.Equal(readFile(t, theme), readFile(t, filepath.Join(f.repo, "dotfiles/pi/.pi/agent/themes", name+".json"))) ||
			jsonOf(t, string(readFile(t, theme))).Value("name") != name {
			t.Errorf("the managed theme %s was not installed", name)
		}
	}
	if settings.Value("showHardwareCursor") != true || !py.Equal(settings.Value("retry"), custom.Value("retry")) ||
		py.Get(settings.Value("modelThinkingLevels"), "custom/model") != "low" ||
		!containsValue(settings.Value("enabledModels"), "custom/model") ||
		!containsValue(settings.Value("packages"), jsonOf(t, `{"source": "npm:pi-worktrunk@0.13.2", "extensions": ["only-me"]}`)) ||
		!containsValue(settings.Value("packages"), "npm:unmanaged@3") {
		t.Errorf("settings %s", py.MustDumps(settings, py.DumpOptions{}))
	}
	if !bytes.Equal(readFile(t, filepath.Join(root, "skills/git-publish-workflow/SKILL.md")), readFile(t, filepath.Join(f.repo, "skills/git-publish-workflow/SKILL.md"))) {
		t.Error("the selected skill was not installed")
	}
	for _, name := range []string{"review", "plan", "handoff"} {
		if !bytes.Equal(readFile(t, filepath.Join(root, "prompts", name+".md")), readFile(t, filepath.Join(f.repo, "dotfiles/pi/.pi/agent/prompts", name+".md"))) {
			t.Errorf("prompt %s", name)
		}
	}
	before := mtime(t, filepath.Join(root, "settings.json"))
	f.install(f.app(home, "", false))
	if !py.Equal(settingsOf(t, filepath.Join(root, "settings.json")), settings) || !py.Equal(settingsOf(t, filepath.Join(root, "models.json")), installedModels) ||
		mtime(t, filepath.Join(root, "settings.json")) != before {
		t.Error("the second sync changed the settings")
	}
	for name, body := range protected {
		if string(readFile(t, filepath.Join(root, name))) != body {
			t.Errorf("%s changed", name)
		}
	}
	if modeOf(t, filepath.Join(home, ".local/bin/safe-run"))&0o111 == 0 {
		t.Error("safe-run is not executable")
	}
	// pi-memory and the memory CLI belong to the engram-memory component.
	if fileExists(filepath.Join(home, ".local/bin/pi-memory")) || fileExists(filepath.Join(home, ".local/share/pi-engram-memory")) {
		t.Error("the engram component's files were installed")
	}
	if !containsValue(settings.Value("packages"), "./packages/pi-engram-memory") ||
		!bytes.Equal(readFile(t, filepath.Join(root, "packages/pi-engram-memory/extensions/engram.ts")), readFile(t, filepath.Join(f.repo, "pi-packages/pi-engram-memory/extensions/engram.ts"))) {
		t.Error("the engram package was not installed")
	}
	if modeOf(t, filepath.Join(root, "settings.json")) != 0o600 {
		t.Error("settings.json is not 0600")
	}
}

func TestDryRunAndInvalidSettingsDoNotWrite(t *testing.T) {
	f := newPiFixture(t)
	home := filepath.Join(tempHome(t), "home")
	f.install(f.app(home, "", true))
	if fileExists(home) {
		t.Error("the dry run created the home")
	}
	settings := filepath.Join(home, ".pi/agent/settings.json")
	writeFile(t, settings, []byte(`{"packages": "invalid"}`), 0o644)
	var refused *bootstrapError
	if err := f.installErr(f.app(home, "", false)); !asError(err, &refused) {
		t.Errorf("invalid settings: %v", err)
	}
	if string(readFile(t, settings)) != `{"packages": "invalid"}` || fileExists(filepath.Join(home, ".pi/agent/AGENTS.md")) {
		t.Error("an invalid settings file was rewritten or the contract written")
	}
}

// LoadSettings reads every Pi JSON file (auth.json too) through the harness JSON reader.
func TestInvalidJsonErrorsNeverEchoContents(t *testing.T) {
	auth := filepath.Join(tempHome(t), "auth.json")
	for _, content := range []string{`{"anthropic": {"key": "fixture-secret"`, "{\"key\": \"\xff fixture-secret\"}"} {
		writeFile(t, auth, []byte(content), 0o600)
		if _, err := picfg.LoadSettings(auth); err == nil || err.Error() != "Invalid Pi settings JSON; contents suppressed: "+auth {
			t.Errorf("%q: %v", content, err)
		}
	}
	writeFile(t, auth, []byte("[]"), 0o600)
	if _, err := picfg.LoadSettings(auth); err == nil || err.Error() != "Pi settings must be an object" {
		t.Errorf("list: %v", err)
	}
	if err := os.Remove(auth); err != nil {
		t.Fatal(err)
	}
	if value, err := picfg.LoadSettings(auth); err != nil || value.Len() != 0 {
		t.Errorf("missing: %v %v", value, err)
	}
}

// piRepo is a repository of the trees the Pi component reads, copied from the fixture: tools/helpers whole (safe-run,
// the signer and the Go stubs, #174 and #308) and installer/mise.toml (the Go pin the go sync roots build with, #308).
func (f *piFixture) piRepo(t *testing.T, repo string) string {
	t.Helper()
	for _, tree := range []string{"dotfiles/pi", "pi-packages", "tools/helpers", "installer/mise.toml", "tools/engram",
		"skills", "contracts"} {
		if err := copyTreeForTest(filepath.Join(f.repo, tree), filepath.Join(repo, tree)); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func copyTreeForTest(source, destination string) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	return exec.Command("cp", "-R", source, destination).Run()
}

func TestSymlinkSourceIsNotModified(t *testing.T) {
	f := newPiFixture(t)
	base := tempHome(t)
	repo, home := f.piRepo(t, filepath.Join(base, "repo")), filepath.Join(base, "home")
	if fileExists(filepath.Join(repo, "codex")) {
		t.Fatal("codex/ in the Pi repository")
	}
	if err := os.MkdirAll(filepath.Join(home, ".pi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repo, "dotfiles/pi/.pi/agent"), filepath.Join(home, ".pi/agent")); err != nil {
		t.Fatal(err)
	}
	original := readFile(t, filepath.Join(repo, "dotfiles/pi/.pi/agent/settings.json"))
	f.install(f.app(home, repo, false))
	if isLink(filepath.Join(home, ".pi/agent")) || !bytes.Equal(readFile(t, filepath.Join(repo, "dotfiles/pi/.pi/agent/settings.json")), original) {
		t.Error("the repository-backed link was not materialized or the checkout changed")
	}
	outside, foreign := filepath.Join(base, "outside"), filepath.Join(base, "foreign")
	for _, dir := range []string{outside, foreign} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(foreign, ".pi")); err != nil {
		t.Fatal(err)
	}
	var refused *bootstrapError
	if err := f.installErr(f.app(foreign, "", false)); !asError(err, &refused) {
		t.Errorf("foreign link: %v", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("written through the foreign link: %v", entries)
	}
}

// The backup of a merged Pi file is a copy and the file is replaced by one rename.
func TestMergedSettingsAreNeverAbsentWhileReplaced(t *testing.T) {
	f := newPiFixture(t)
	home := filepath.Join(tempHome(t), "home")
	settings := filepath.Join(home, ".pi/agent/settings.json")
	writeFile(t, settings, []byte(`{"localKey":"old"}`), 0o644)
	original := inode(t, settings)
	a := f.app(home, "", false)
	f.install(a)
	backup := filepath.Join(a.BackupDir, ".pi/agent/settings.json")
	if inode(t, backup) == original || inode(t, settings) == original {
		t.Error("the live file was moved into the backup or rewritten in place")
	}
	if settingsOf(t, settings).Value("localKey") != "old" || string(readFile(t, backup)) != `{"localKey":"old"}` {
		t.Error("the merge or its backup lost the local key")
	}
}

func TestDiscordSkillOnlyWithTheDiscordComponent(t *testing.T) {
	f := newPiFixture(t)
	home := tempHome(t)
	skill := filepath.Join(home, ".pi/agent/skills/discord/SKILL.md")
	f.install(f.app(home, "", false))
	// The implementation skill is its SKILL.md alone: focused-checks is agent-shell's Go command (#308).
	if fileExists(filepath.Dir(skill)) || !isFile(filepath.Join(home, ".pi/agent/skills/implementation/SKILL.md")) ||
		fileExists(filepath.Join(home, ".pi/agent/skills/implementation/scripts")) {
		t.Error("discord's skill without discord, or the selected skills missing")
	}
	if _, err := fixture.ProvideFakeGo(home, f.repo); err != nil { // the discord component builds its Go command (stood in for)
		t.Fatal(err)
	}
	both := f.app(home, "", false)
	if err := both.ApplyInstall([]string{"pi", "discord"}, true); err != nil {
		t.Fatalf("%v\n%s", err, both.out)
	}
	if !bytes.Equal(readFile(t, skill), readFile(t, filepath.Join(f.repo, "skills/discord/SKILL.md"))) {
		t.Error("discord's skill was not installed with discord")
	}
	for _, relative := range []string{".local/state/loomatic/discord.installed", ".local/state/loomatic/installed.json"} {
		if err := os.Remove(filepath.Join(home, relative)); err != nil {
			t.Fatal(err)
		}
	}
	a := f.app(home, "", false)
	f.install(a)
	if fileExists(filepath.Dir(skill)) || !isFile(filepath.Join(a.BackupDir, ".pi/agent/skills/discord/SKILL.md")) {
		t.Error("discord's skill was not retired into the backup")
	}
}

func TestWebAccessDefaultsMergeOverLocalKeys(t *testing.T) {
	f := newPiFixture(t)
	baseline := settingsOf(t, filepath.Join(f.repo, "dotfiles/pi/.pi/agent/web-search.json"))
	// Keenable (keyless), then DuckDuckGo: DuckDuckGo's bot check answers pi-web-access's fixed User-Agent.
	routing := jsonOf(t, `{"providers": ["keenable", "duckduckgo"], "fallbackOn": ["transient", "quota", "network", "invalid-response", "empty"]}`)
	if baseline.Has("provider") || !py.Equal(baseline.Value("searchRouting"), routing) ||
		!py.Equal(baseline.Value("webSearch"), jsonOf(t, `{"allowedProviders": ["keenable", "duckduckgo"]}`)) ||
		baseline.Value("allowBrowserCookies") != false || baseline.Value("toolActivation") != "dynamic" ||
		// sourceCheck is pointless with two keyless providers.
		!py.Equal(baseline.Value("tools"), jsonOf(t, `{"sourceCheck": {"enabled": false}}`)) ||
		!containsValue(f.baseline.Value("packages"), "npm:pi-web-access@0.49.0") {
		t.Errorf("baseline %s", py.MustDumps(baseline, py.DumpOptions{}))
	}
	home := filepath.Join(tempHome(t), "home")
	target := filepath.Join(home, ".pi/agent/web-search.json")
	writeJSONFile(t, target, jsonOf(t, `{"braveApiKey": "fixture-local-key", "provider": "duckduckgo", "searchProvider": "exa", "searchRouting": {"providers": ["exa"], "timeoutMs": 5000, "useCurrentModel": true}, `+
		`"webSearch": {"enabled": true, "allowedProviders": ["exa"]}, "proxy": "http://proxy.invalid:8080", "toolActivation": "eager", `+
		`"toolExposure": "deferred", "tools": {"sourceCheck": {"enabled": true, "fixtureOption": 3}, "fetchContent": {"enabled": false}}}`))
	f.install(f.app(home, "", false))
	merged := settingsOf(t, target)
	if merged.Value("braveApiKey") != "fixture-local-key" || merged.Value("proxy") != "http://proxy.invalid:8080" ||
		// The former managed (or any local) provider goes: pi-web-access routes only without one.
		merged.Has("provider") || merged.Has("searchProvider") || !py.Equal(merged.Value("searchRouting"), routing) ||
		!py.Equal(merged.Value("webSearch"), jsonOf(t, `{"enabled": true, "allowedProviders": ["keenable", "duckduckgo"]}`)) ||
		// The managed activation replaces a local choice like any other managed top-level key; other local keys stay.
		merged.Value("toolActivation") != "dynamic" || merged.Value("toolExposure") != "deferred" ||
		// tools merges key by key: the managed sourceCheck.enabled wins, other local tools and options stay.
		!py.Equal(merged.Value("tools"), jsonOf(t, `{"sourceCheck": {"enabled": false, "fixtureOption": 3}, "fetchContent": {"enabled": false}}`)) ||
		modeOf(t, target) != 0o600 {
		t.Errorf("merged %s", py.MustDumps(merged, py.DumpOptions{}))
	}
	f.install(f.app(home, "", false)) // a second sync is a no-op
	if !py.Equal(settingsOf(t, target), merged) {
		t.Error("the second sync drifted")
	}
}

// rpiv-ask-user-question's prompt text comes from ~/.config/rpiv-ask-user-question/config.json: the managed guidance
// replaces the package default (and a local guidance) whole; local key bindings stay.
func TestAskUserQuestionGuidanceIsShortAndMergedOverLocalKeys(t *testing.T) {
	f := newPiFixture(t)
	baseline := settingsOf(t, filepath.Join(f.repo, picfg.AskUserSource))
	guidance := py.Dict(baseline.Value("guidance"))
	if !slices.Equal(baseline.Keys(), []string{"guidance"}) ||
		!slices.Equal(slices.Sorted(slices.Values(guidance.Keys())), []string{"description", "promptGuidelines", "promptSnippet"}) {
		t.Fatalf("baseline %s", py.MustDumps(baseline, py.DumpOptions{}))
	}
	size := len([]rune(py.Str(guidance.Value("description")))) + len([]rune(py.Str(guidance.Value("promptSnippet"))))
	var rules []string
	for _, rule := range py.Iter(guidance.Value("promptGuidelines")) {
		size += len([]rune(py.Str(rule)))
		rules = append(rules, py.Str(rule))
	}
	if size >= 1200 {
		t.Errorf("about 200-300 tokens; got %d characters", size)
	}
	text := strings.Join(rules, " ")
	for _, rule := range []string{"never ask what the user or the repository already decided", "One question per decision",
		"recommendation first", "multiSelect: true only when"} {
		if !strings.Contains(text, rule) {
			t.Errorf("guidance lacks %q", rule)
		}
	}
	if !containsValue(f.baseline.Value("packages"), "npm:@juicesharp/rpiv-ask-user-question@2.16.0") {
		t.Error("the package is not pinned")
	}
	home := filepath.Join(tempHome(t), "home")
	target := filepath.Join(home, picfg.AskUserConfig)
	f.install(f.app(home, "", false))
	if !py.Equal(settingsOf(t, target), baseline) || modeOf(t, target) != 0o600 {
		t.Error("the fresh config is not the baseline")
	}
	writeJSONFile(t, target, jsonOf(t, `{"collapseKey": "ctrl+}", "notesKey": "т", "guidance": {"promptSnippet": "old"}}`))
	want := jsonOf(t, `{"collapseKey": "ctrl+}", "notesKey": "т"}`).Update(baseline)
	for range 2 { // the second sync changes nothing
		f.install(f.app(home, "", false))
		if !py.Equal(settingsOf(t, target), want) {
			t.Errorf("merged %s", py.MustDumps(settingsOf(t, target), py.DumpOptions{}))
		}
	}
}

func TestWebAccessActivationIsManagedOnFreshInstall(t *testing.T) {
	f := newPiFixture(t)
	home := filepath.Join(tempHome(t), "home")
	f.install(f.app(home, "", false))
	fresh := settingsOf(t, filepath.Join(home, ".pi/agent/web-search.json"))
	routing := jsonOf(t, `{"providers": ["keenable", "duckduckgo"], "fallbackOn": ["transient", "quota", "network", "invalid-response", "empty"]}`)
	if fresh.Value("toolActivation") != "dynamic" || !py.Equal(fresh.Value("webSearch"), jsonOf(t, `{"allowedProviders": ["keenable", "duckduckgo"]}`)) ||
		fresh.Has("provider") || !py.Equal(fresh.Value("searchRouting"), routing) ||
		!py.Equal(fresh.Value("tools"), jsonOf(t, `{"sourceCheck": {"enabled": false}}`)) || fresh.Has("toolExposure") || fresh.Has("toolNames") {
		t.Errorf("fresh %s", py.MustDumps(fresh, py.DumpOptions{}))
	}
}

// fakeRuns records every command the runner would run, with its working directory, and answers success.
type fakeRuns struct {
	commands [][]string
	cwds     []string
	// goBuilds, when set, runs the go commands for real (runsGo: the stand-in go of a go sync root's build).
	goBuilds testing.TB
}

func (r *fakeRuns) install(a *testApp) {
	a.Runner.Fake = func(command []string, options runner.Options) (runner.Result, error) {
		if r.goBuilds != nil && runsGo(r.goBuilds, command, options) {
			return runner.Result{Command: command}, nil
		}
		r.commands = append(r.commands, command)
		r.cwds = append(r.cwds, options.Cwd)
		return runner.Result{Command: command}, nil
	}
}

func runnerLogs(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if after, ok := strings.CutPrefix(line, "[bootstrap] "); ok {
			out = append(out, after)
		}
	}
	return out
}

func TestFullInstallResolvesComponentPackagesAndPinnedExtensions(t *testing.T) {
	f := newPiFixture(t)
	home := filepath.Join(tempHome(t), "home")
	// The toolbelt and worktrunk build their Go commands (stood in for, #308).
	if _, err := fixture.ProvideFakeGo(home, f.repo); err != nil {
		t.Fatal(err)
	}
	var lists [][]string
	a := f.app(home, "", false)
	a.stubs = &Stubs{PackageLists: func(_ *App, components []string) error {
		lists = append(lists, slices.Sorted(slices.Values(components)))
		return nil
	}}
	runs := &fakeRuns{goBuilds: t}
	runs.install(a)
	node := piOnMiseNode(t, a)
	if err := a.ApplyInstall([]string{"pi"}, false); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	// Pi itself and Worktrunk come from the package lists (Pi on mise's node), and so does the toolbelt, from the
	// package lists of the agent-shell component pi implies.
	if !slices.EqualFunc(lists, [][]string{{"agent-shell", "pi"}}, slices.Equal[[]string]) {
		t.Errorf("package lists %v", lists)
	}
	var installs [][]string
	for _, command := range runs.commands {
		if slices.Contains(command, "install") {
			installs = append(installs, command)
		}
	}
	var want, got []string
	for _, item := range py.Iter(f.baseline.Value("packages")) {
		if source, _ := picfg.SourceOf(item); strings.HasPrefix(source, "npm:") {
			want = append(want, source)
		}
	}
	for _, command := range installs {
		got = append(got, command[len(command)-1])
		// The managed pi runs them with mise's node's npm first on PATH, never the PATH's.
		if !strings.HasPrefix(command[1], "PATH="+filepath.Dir(node)+":") || command[2] != "PI_CODING_AGENT_DIR="+filepath.Join(home, ".pi/agent") ||
			command[3] != filepath.Join(home, ".local/bin/pi") {
			t.Errorf("install %v", command)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("installs %v, want %v", got, want)
	}
}

func TestLocalPackageLockfilesInstallWithNpmCiOncePerLockfileAndCutoff(t *testing.T) {
	f := newPiFixture(t)
	home := filepath.Join(tempHome(t), "home")
	lockfile := filepath.Join(f.repo, "pi-packages/pi-render/package-lock.json")
	cutoff := py.Str(py.Get(py.Get(f.manifest.Value("components"), "pi"), "npm_before"))
	// The toolbelt and worktrunk build their Go commands (stood in for, #308).
	if _, err := fixture.ProvideFakeGo(home, f.repo); err != nil {
		t.Fatal(err)
	}
	run := func(manifestData *py.Object) ([][]string, []string, []string, error) {
		saved := f.manifest
		f.manifest = manifestData
		a := f.app(home, "", false)
		f.manifest = saved
		if node, _ := a.MiseNode(nil); !fileExists(node) {
			piOnMiseNode(t, a)
		}
		a.stubs = &Stubs{PackageLists: func(*App, []string) error { return nil }} // the toolbelt's: not under test
		runs := &fakeRuns{goBuilds: t}
		runs.install(a)
		err := a.ApplyInstall([]string{"pi"}, false)
		var ci [][]string
		var cwds []string
		for index, command := range runs.commands {
			if slices.Contains(command, "ci") {
				ci = append(ci, command)
				cwds = append(cwds, runs.cwds[index])
			}
		}
		return ci, cwds, runnerLogs(a.out.String()), err
	}
	ci, cwds, _, err := run(f.manifest)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, ".pi/agent/packages/pi-render")
	node, _ := f.app(home, "", false).MiseNode(nil)
	if len(ci) != 1 || cwds[0] != target {
		t.Fatalf("npm ci %v in %v", ci, cwds)
	}
	// mise's node by resolved path: its own npm, its bin directory first on PATH (npm runs `node`).
	if !strings.HasPrefix(ci[0][1], "PATH="+filepath.Dir(node)+":") || !slices.Equal(ci[0][2:], []string{filepath.Join(filepath.Dir(node), "npm"),
		"ci", "--omit=dev", "--omit=peer", "--ignore-scripts", "--no-audit", "--no-fund", "--before", cutoff}) {
		t.Errorf("command %v", ci[0])
	}
	// The lockfile is synced beside package.json, so npm ci installs exactly it.
	if !bytes.Equal(readFile(t, filepath.Join(target, "package-lock.json")), readFile(t, lockfile)) {
		t.Error("the lockfile was not synced")
	}
	stamp := filepath.Join(target, "node_modules/.loomatic-lock-sha256")
	sum := sha256.Sum256(append(append(readFile(t, lockfile), 0), cutoff...))
	if strings.TrimSpace(string(readFile(t, stamp))) != hex.EncodeToString(sum[:]) {
		t.Error("the stamp is not the lockfile's and cutoff's digest")
	}
	ci, _, logs, _ := run(f.manifest)
	if len(ci) != 0 || !slices.Contains(logs, "Pi package pi-render: dependencies match its lockfile") {
		t.Errorf("rerun %v %q", ci, logs)
	}
	// A new cutoff (or lockfile) runs it again.
	moved := py.DeepCopy(f.manifest).(*py.Object)
	py.Dict(py.Get(moved.Value("components"), "pi")).Set("npm_before", "2026-12-01T00:00:00Z")
	if ci, _, _, _ = run(moved); len(ci) != 1 || ci[0][len(ci[0])-1] != "2026-12-01T00:00:00Z" {
		t.Errorf("new cutoff %v", ci)
	}
	// Without a cutoff the install stops before npm runs.
	missing := py.DeepCopy(f.manifest).(*py.Object)
	py.Dict(py.Get(missing.Value("components"), "pi")).Delete("npm_before")
	if err := os.Remove(stamp); err != nil {
		t.Fatal(err)
	}
	var refused *bootstrapError
	if _, _, _, err := run(missing); !asError(err, &refused) || !strings.Contains(err.Error(), "npm_before") {
		t.Errorf("no cutoff: %v", err)
	}
}

func TestSkippedDependenciesSyncLocalPackageFilesAndReportTheNpmStep(t *testing.T) {
	f := newPiFixture(t)
	home := filepath.Join(tempHome(t), "home")
	a := f.app(home, "", false)
	runs := &fakeRuns{}
	runs.install(a)
	f.install(a)
	for _, command := range runs.commands {
		if slices.Contains(command, "ci") {
			t.Errorf("npm ci ran: %v", command)
		}
	}
	if !slices.ContainsFunc(runnerLogs(a.out.String()), func(line string) bool {
		return strings.HasPrefix(line, "Configuration only: skipped npm ci for local Pi packages (pi-render)") &&
			strings.Contains(line, "installer/sync install --yes --components pi")
	}) {
		t.Errorf("logs %s", a.out)
	}
	target := filepath.Join(home, ".pi/agent/packages/pi-render")
	var files []string
	_ = filepath.Walk(target, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			relative, _ := filepath.Rel(target, path)
			files = append(files, relative)
		}
		return nil
	})
	sort.Strings(files)
	if want := []string{"NOTICE", "README.md", "index.ts", "package-lock.json", "package.json", "src/agy-steps.ts", "src/chrome.ts", "src/diff.ts",
		"src/highlight.ts", "src/renderers.ts", "src/view.ts"}; !slices.Equal(files, want) || fileExists(filepath.Join(target, "node_modules")) {
		t.Errorf("files %v", files)
	}
}

// The dropped entries left the baseline (an installed one stays until removed by hand); the OpenRouter additions
// arrive at high, and a local model keeps its entry and level.
func TestCuratedPickerDropsOldEntriesAndAddsOpenrouterOnes(t *testing.T) {
	f := newPiFixture(t)
	result := f.merge(jsonOf(t, `{"enabledModels": ["local/model"], "modelThinkingLevels": {"local/model": "low"}}`))
	for _, model := range []string{"openai/gpt-5.6-terra", "anthropic/claude-opus-5", "anthropic/claude-sonnet-5",
		"anthropic/claude-fable-5", "openrouter/xiaomi/mimo-v2.6-flash", "openrouter/qwen/qwen3-coder-next"} {
		if containsValue(f.baseline.Value("enabledModels"), model) || containsValue(result.Value("enabledModels"), model) {
			t.Errorf("dropped %s is enabled", model)
		}
	}
	if !containsValue(result.Value("enabledModels"), "local/model") || !containsValue(result.Value("enabledModels"), "openai-codex/gpt-6-luna") {
		t.Error("a kept model was dropped")
	}
	for _, model := range []string{"openrouter/openai/gpt-6.2-sol", "openrouter/anthropic/claude-opus-5.5",
		"openrouter/anthropic/claude-haiku-5.5", "openrouter/google/gemini-4-neon", "openrouter/google/gemini-3.8-flash"} {
		if !containsValue(result.Value("enabledModels"), model) || py.Get(result.Value("modelThinkingLevels"), model) != "high" {
			t.Errorf("added %s", model)
		}
	}
	if py.Get(result.Value("modelThinkingLevels"), "local/model") != "low" || !py.Equal(f.merge(result), result) {
		t.Error("the local level changed or the merge is not idempotent")
	}
}

// A machine-local provider is the user's: sync keeps its models.json entry, its picker entries and levels and its
// auth.json credential, and never syncs its key.
func TestALocalProviderTheBaselineDoesNotShipSurvivesSyncWithItsOwnKey(t *testing.T) {
	f := newPiFixture(t)
	for _, name := range []string{"settings.json", "models.json"} {
		if strings.Contains(string(readFile(t, filepath.Join(f.repo, "dotfiles/pi/.pi/agent", name))), "openrouter-alt") {
			t.Errorf("the baseline %s ships openrouter-alt", name)
		}
	}
	provider := jsonOf(t, `{"name": "OpenRouter (local key)", "api": "openai-completions", "baseUrl": "https://openrouter.ai/api/v1", `+
		`"apiKey": "$OPENROUTER_ALT_API_KEY", "models": [{"id": "google/gemini-4-neon", "name": "Gemini 4 Neon", "reasoning": true, `+
		`"input": ["text"], "contextWindow": 1048576, "maxTokens": 65536, "cost": {"input": 1, "output": 1, "cacheRead": 0, "cacheWrite": 0}}]}`)
	ref := "openrouter-alt/google/gemini-4-neon"
	credential := jsonOf(t, `{"type": "api_key", "key": "fixture-local-credential"}`)
	home := tempHome(t)
	agent := filepath.Join(home, ".pi/agent")
	writeJSONFile(t, filepath.Join(agent, "models.json"), py.NewObject("providers", py.NewObject("openrouter-alt", provider)))
	writeJSONFile(t, filepath.Join(agent, "settings.json"), py.NewObject("enabledModels", []any{ref}, "modelThinkingLevels", py.NewObject(ref, "medium")))
	writeFile(t, filepath.Join(agent, "auth.json"), []byte(py.MustDumps(py.NewObject("openrouter-alt", credential), py.DumpOptions{})), 0o600)
	keys, err := picfg.LoadAPIKeys(home, []string{"OPENROUTER_ALT_API_KEY=fixture-alt"})
	if err != nil || slices.ContainsFunc(keys, func(key picfg.Secret) bool { return key.Name == "openrouter-alt" }) {
		t.Errorf("keys %v %v", keys, err)
	}
	for range 2 {
		f.install(f.app(home, "", false, "OPENROUTER_ALT_API_KEY=fixture-alt"))
		models := settingsOf(t, filepath.Join(agent, "models.json"))
		settings := settingsOf(t, filepath.Join(agent, "settings.json"))
		if !py.Equal(py.Get(models.Value("providers"), "openrouter-alt"), provider) || !py.Dict(models.Value("providers")).Has("openrouter") ||
			!containsValue(settings.Value("enabledModels"), ref) || py.Get(settings.Value("modelThinkingLevels"), ref) != "medium" ||
			!py.Equal(settingsOf(t, filepath.Join(agent, "auth.json")).Value("openrouter-alt"), credential) {
			t.Errorf("the local provider was not kept")
		}
	}
}

func TestAllProviderChoicesSurviveSyncWithNativeDefaultsFirst(t *testing.T) {
	f := newPiFixture(t)
	result := f.merge(jsonOf(t, `{"enabledModels": ["anthropic/*", "anthropic/claude-sonnet-5-5", "openrouter/x-ai/grok-4.7", "local/model"], `+
		`"modelThinkingLevels": {"anthropic/claude-sonnet-5-5": "high", "openrouter/x-ai/grok-4.7": "high", "local/model": "low"}}`))
	models := py.Iter(result.Value("enabledModels"))
	index := func(name string) int {
		return slices.IndexFunc(models, func(item any) bool { return item == name })
	}
	count := func(name string) int {
		n := 0
		for _, item := range models {
			if item == name {
				n++
			}
		}
		return n
	}
	levels := result.Value("modelThinkingLevels")
	if index("anthropic/*") < 0 || index("anthropic/claude-sonnet-5-5") < 0 || py.Get(levels, "anthropic/claude-sonnet-5-5") != "high" ||
		index("openrouter/x-ai/grok-4.7") < 0 || py.Get(levels, "openrouter/x-ai/grok-4.7") != "high" ||
		index("anthropic/*") > index("openrouter/x-ai/grok-4.7") || index("anthropic/claude-opus-5-5") > index("openrouter/x-ai/grok-4.7") ||
		count("openai-codex/gpt-6-luna") != 1 || count("openrouter/anthropic/claude-opus-5.5") != 1 ||
		py.Get(levels, "openai-codex/gpt-6-luna") != "high" || index("local/model") < 0 || py.Get(levels, "local/model") != "low" {
		t.Errorf("result %s", py.MustDumps(result, py.DumpOptions{}))
	}
	if !py.Equal(f.merge(result), result) {
		t.Error("not idempotent")
	}
}

func TestApiKeySyncRotationPreservationPermissionsAndDryRun(t *testing.T) {
	f := newPiFixture(t)
	keys := []string{"OPENROUTER_API_KEY=fixture-router", "OPENROUTER_ALT_API_KEY=fixture-router-alt", // gitleaks:allow (synthetic test value)
		"ANTHROPIC_API_KEY=fixture-anthropic", "ZAI_API_KEY=fixture-zai"} // gitleaks:allow (synthetic test value)
	home := filepath.Join(tempHome(t), "home")
	f.install(f.app(home, "", true, keys...))
	if fileExists(home) {
		t.Error("the dry run created the home")
	}
	auth := filepath.Join(home, ".pi/agent/auth.json")
	original := jsonOf(t, `{"openai": {"type": "oauth", "refresh": "fixture-openai"}, "openai-codex": {"type": "oauth", "refresh": "fixture-oauth"}, `+
		`"anthropic": {"type": "api_key", "key": "!old-command", "env": {"CUSTOM": "preserved"}}}`)
	writeFile(t, auth, []byte(py.MustDumps(original, py.DumpOptions{})), 0o644)
	f.install(f.app(home, "", true, keys...))
	if !py.Equal(settingsOf(t, auth), original) {
		t.Error("the dry run rewrote auth.json")
	}
	a := f.app(home, "", false, keys...)
	f.install(a)
	updated := settingsOf(t, auth)
	anthropic := py.Dict(original.Value("anthropic")).Copy().Set("key", "fixture-anthropic")
	if !py.Equal(updated.Value("openai"), original.Value("openai")) || !py.Equal(updated.Value("openai-codex"), original.Value("openai-codex")) ||
		!py.Equal(updated.Value("anthropic"), anthropic) ||
		!py.Equal(updated.Value("openrouter"), jsonOf(t, `{"type": "api_key", "key": "fixture-router"}`)) ||
		updated.Has("openrouter-alt") || // a variable no shipped provider names is never synced
		!py.Equal(updated.Value("zai"), jsonOf(t, `{"type": "api_key", "key": "fixture-zai"}`)) || modeOf(t, auth) != 0o600 {
		t.Errorf("auth %s", py.MustDumps(updated, py.DumpOptions{}))
	}
	for _, secret := range []string{"fixture-anthropic", "fixture-router", "fixture-zai"} {
		if strings.Contains(a.out.String()+a.err.String(), secret) {
			// secret is a fake fixture string the output must not carry; naming it shows which one leaked.
			// nosemgrep: secret-value-printed-go
			t.Errorf("the output named %s", secret)
		}
	}
	before := mtime(t, auth)
	f.install(f.app(home, "", false, keys...))
	if mtime(t, auth) != before {
		t.Error("an unchanged auth.json was rewritten")
	}
	f.install(f.app(home, "", false, "ANTHROPIC_API_KEY=fixture-rotated", "OPENROUTER_API_KEY=", "ZAI_API_KEY="))
	rotated := settingsOf(t, auth)
	if py.Get(rotated.Value("anthropic"), "key") != "fixture-rotated" || !py.Equal(rotated.Value("openrouter"), updated.Value("openrouter")) ||
		!py.Equal(rotated.Value("zai"), updated.Value("zai")) {
		t.Errorf("rotated %s", py.MustDumps(rotated, py.DumpOptions{}))
	}
	for _, blank := range []string{"", "   ", "replace-me"} {
		before := readFile(t, auth)
		f.install(f.app(home, "", false, "ANTHROPIC_API_KEY="+blank, "OPENROUTER_API_KEY="+blank, "ZAI_API_KEY="+blank))
		if !bytes.Equal(readFile(t, auth), before) {
			t.Errorf("a blank key %q changed auth.json", blank)
		}
	}
	if found, _ := filepath.Glob(filepath.Join(home, ".local/state/loomatic/backups/*/.pi/agent/auth.json*")); len(found) != 0 {
		t.Errorf("auth.json was backed up: %v", found)
	}
}

func TestApiKeysReloadGuardedTargetSecretsWithoutLeakingOutput(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh required for secrets file loading")
	}
	f := newPiFixture(t)
	home := tempHome(t)
	secrets := filepath.Join(home, ".config/zsh/secrets.zsh")
	writeFile(t, secrets, []byte("[[ -n \"${ZSH_SECRETS_CONFIG_LOADED:-}\" ]] && return\nexport ZSH_SECRETS_CONFIG_LOADED=1\n"+
		"export OPENROUTER_API_KEY=\"fixture-file-router\"\nexport OPENROUTER_ALT_API_KEY=\"fixture-file-router-alt\"\n"+
		"export ANTHROPIC_API_KEY=\"fixture-file-anthropic\"\nexport ZAI_API_KEY=\"fixture-file-zai\"\necho \"fixture-private-output\"\n"), 0o600)
	environ := []string{"ZSH_SECRETS_CONFIG_LOADED=1", "ANTHROPIC_API_KEY=fixture-stale", "HOME=" + home,
		"PATH=" + gokit.SystemPath()}
	keys, err := picfg.LoadAPIKeys(home, environ)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, key := range keys {
		got[key.Name] = key.Value
	}
	if want := map[string]string{"openrouter": "fixture-file-router", "anthropic": "fixture-file-anthropic", "zai": "fixture-file-zai"}; !mapsEqual(got, want) {
		t.Errorf("keys %v", got)
	}
	f.install(f.app(home, "", false, "ZSH_SECRETS_CONFIG_LOADED=1", "ANTHROPIC_API_KEY=fixture-stale"))
	if py.Get(settingsOf(t, filepath.Join(home, ".pi/agent/auth.json")).Value("anthropic"), "key") != "fixture-file-anthropic" {
		t.Error("the secrets file's key was not synced")
	}
	writeFile(t, secrets, []byte("echo \"fixture-private-failure\" >&2\nreturn 1\n"), 0o600)
	if _, err := picfg.LoadAPIKeys(home, environ); err == nil || !strings.Contains(err.Error(), "output suppressed") ||
		strings.Contains(err.Error(), "fixture-private-failure") {
		t.Errorf("failure %v", err)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func TestApiAuthInvalidJsonAndSymlinksFailBeforeWrites(t *testing.T) {
	f := newPiFixture(t)
	base := tempHome(t)
	home := filepath.Join(base, "home")
	auth := filepath.Join(home, ".pi/agent/auth.json")
	writeFile(t, auth, []byte("invalid-json"), 0o600)
	var refused *bootstrapError
	if err := f.installErr(f.app(home, "", false, "ANTHROPIC_API_KEY=fixture-api")); !asError(err, &refused) {
		t.Errorf("invalid: %v", err)
	}
	if string(readFile(t, auth)) != "invalid-json" || fileExists(filepath.Join(home, ".pi/agent/settings.json")) {
		t.Error("written after an invalid auth.json")
	}
	outside := filepath.Join(base, "outside.json")
	writeFile(t, outside, []byte("{}"), 0o600)
	if err := os.Remove(auth); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, auth); err != nil {
		t.Fatal(err)
	}
	if err := f.installErr(f.app(home, "", false, "ANTHROPIC_API_KEY=fixture-api")); !asError(err, &refused) {
		t.Errorf("symlink: %v", err)
	}
	if string(readFile(t, outside)) != "{}" || !isLink(auth) {
		t.Error("written through the auth.json link")
	}
}

func TestSkillExclusionsMergeWithLocalEntries(t *testing.T) {
	f := newPiFixture(t)
	managed := []any{"-~/.agents/skills/use-railway", "-~/.pi/agent/skills/use-railway"}
	if !py.Equal(f.baseline.Value("skills"), managed) {
		t.Fatalf("baseline skills %v", f.baseline.Value("skills"))
	}
	result := f.merge(py.NewObject("skills", []any{"~/local/skills", "-~/.agents/skills/use-railway"}))
	if !py.Equal(result.Value("skills"), append([]any{"~/local/skills"}, managed...)) ||
		!py.Equal(f.merge(result).Value("skills"), result.Value("skills")) || !py.Equal(f.merge(py.NewObject()).Value("skills"), managed) {
		t.Errorf("skills %v", result.Value("skills"))
	}
	if _, err := picfg.MergeSettings(py.NewObject("skills", "invalid"), f.baseline); err == nil {
		t.Error("invalid skills were merged")
	}
}

func TestLocalPackageEntriesAreDeduplicatedAndKeepFilters(t *testing.T) {
	f := newPiFixture(t)
	current := jsonOf(t, `{"packages": [{"source": "./packages/pi-engram-memory", "skills": ["./skills"]}, "./packages/pi-engram-memory", "npm:unrelated@7"]}`)
	before := py.MustDumps(current, py.DumpOptions{})
	result := f.merge(current)
	count := 0
	var sources []string
	for _, item := range py.Iter(result.Value("packages")) {
		source, _ := picfg.SourceOf(item)
		sources = append(sources, source)
		if source == "./packages/pi-engram-memory" {
			count++
		}
	}
	if count != 1 || !containsValue(result.Value("packages"), jsonOf(t, `{"source": "./packages/pi-engram-memory", "skills": ["./skills"]}`)) ||
		!slices.Contains(sources, "npm:unrelated@7") || py.MustDumps(current, py.DumpOptions{}) != before || !py.Equal(f.merge(result), result) {
		t.Errorf("packages %v", result.Value("packages"))
	}
}

func filesUnder(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			relative, _ := filepath.Rel(root, path)
			data, _ := os.ReadFile(path)
			out[relative] = string(data)
		}
		return nil
	})
	return out
}

func TestLocalPackagesSyncOnlyOwnedThinExtensionFiles(t *testing.T) {
	f := newPiFixture(t)
	base := tempHome(t)
	repo, home := f.piRepo(t, filepath.Join(base, "repo")), filepath.Join(base, "home")
	for _, name := range []string{"node_modules/fake/index.js", "cli/__pycache__/fake.pyc", ".npmrc", "repositories.json"} {
		writeFile(t, filepath.Join(repo, "pi-packages/pi-engram-memory", name), []byte("not a managed source"), 0o644)
	}
	f.install(f.app(home, repo, false))
	target := filepath.Join(home, ".pi/agent/packages/pi-engram-memory")
	files := slices.Sorted(func(yield func(string) bool) {
		for name := range filesUnder(t, target) {
			if !yield(name) {
				return
			}
		}
	})
	if !slices.Equal(files, []string{"README.md", "extensions/engram.ts", "package.json"}) || fileExists(filepath.Join(target, "cli")) ||
		fileExists(filepath.Join(target, "skills")) {
		t.Errorf("files %v", files)
	}
	// Source edits replace managed runtime files, with conflict backups; private registry caches and memory files are
	// not managed.
	storage := filepath.Join(home, ".local/share/pi-engram-memory")
	for _, name := range []string{"repositories.json", "memory.json", "personal/data/engram.db"} {
		writeFile(t, filepath.Join(storage, name), []byte("opaque-user-state"), 0o600)
	}
	extension := filepath.Join(target, "extensions/engram.ts")
	writeFile(t, extension, []byte("local runtime edit"), 0o644)
	a := f.app(home, repo, false)
	f.install(a)
	if !bytes.Equal(readFile(t, extension), readFile(t, filepath.Join(repo, "pi-packages/pi-engram-memory/extensions/engram.ts"))) {
		t.Error("the managed extension was not restored")
	}
	backups, _ := filepath.Glob(filepath.Join(a.BackupDir, ".pi/agent/packages/pi-engram-memory/extensions/engram.ts*"))
	if len(backups) != 1 || string(readFile(t, backups[0])) != "local runtime edit" {
		t.Errorf("backups %v", backups)
	}
	for name, content := range filesUnder(t, storage) {
		if content != "opaque-user-state" {
			t.Errorf("%s changed", name)
		}
	}
}

func TestRepoBackedPackageSymlinksObeyAllowlist(t *testing.T) {
	f := newPiFixture(t)
	for _, relative := range []string{".pi", ".pi/agent", ".pi/agent/packages", ".pi/agent/packages/pi-engram-memory",
		".pi/agent/packages/pi-engram-memory/extensions"} {
		t.Run(relative, func(t *testing.T) {
			base := tempHome(t)
			repo, home := f.piRepo(t, filepath.Join(base, "repo")), filepath.Join(base, "home")
			packages := filepath.Join(repo, "dotfiles/pi/.pi/agent/packages")
			for _, extra := range []string{"node_modules/fixture/index.js", "extensions/__pycache__/fixture.pyc", ".npmrc"} {
				writeFile(t, filepath.Join(packages, "pi-engram-memory", extra), []byte("unlisted checkout content"), 0o644)
			}
			writeFile(t, filepath.Join(packages, "unrelated/local-note"), []byte("unrelated package"), 0o644)
			link := filepath.Join(home, relative)
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(repo, "dotfiles/pi", relative), link); err != nil {
				t.Fatal(err)
			}
			before := filesUnder(t, packages)
			f.install(f.app(home, repo, false))
			if isLink(link) {
				t.Error("the link was not materialized")
			}
			target := filepath.Join(home, ".pi/agent/packages/pi-engram-memory")
			if !isFile(filepath.Join(target, "package.json")) || fileExists(filepath.Join(target, "node_modules")) ||
				fileExists(filepath.Join(target, "extensions/__pycache__")) || fileExists(filepath.Join(target, ".npmrc")) {
				t.Error("unlisted checkout content was installed")
			}
			if slices.Contains([]string{".pi", ".pi/agent", ".pi/agent/packages"}, relative) &&
				string(readFile(t, filepath.Join(home, ".pi/agent/packages/unrelated/local-note"))) != "unrelated package" {
				t.Error("an unrelated package was dropped")
			}
			if after := filesUnder(t, packages); !mapsEqual(after, before) {
				t.Error("the checkout changed")
			}
		})
	}
}

// A legacy ~/.pi/agent/skills linked into the checkout becomes a real directory of the selected skills; the sync never
// writes or deletes through the link into the checkout's skills.
func TestRepoBackedSkillsSymlinkIsMaterializedWithoutTouchingTheCheckout(t *testing.T) {
	f := newPiFixture(t)
	base := tempHome(t)
	repo, home := f.piRepo(t, filepath.Join(base, "repo")), filepath.Join(base, "home")
	writeFile(t, filepath.Join(repo, "skills/checkout-only-note"), []byte("not a skill"), 0o644)
	link := filepath.Join(home, ".pi/agent/skills")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repo, "skills"), link); err != nil {
		t.Fatal(err)
	}
	before := filesUnder(t, filepath.Join(repo, "skills"))
	f.install(f.app(home, repo, false))
	if isLink(link) || !isDir(link) || !bytes.Equal(readFile(t, filepath.Join(link, "implementation/SKILL.md")),
		readFile(t, filepath.Join(repo, "skills/implementation/SKILL.md"))) {
		t.Error("the skills link was not materialized with the selected skills")
	}
	if !mapsEqual(filesUnder(t, filepath.Join(repo, "skills")), before) {
		t.Error("the checkout's skills changed")
	}
}

func TestForeignLocalPackageSymlinkFailsBeforeSync(t *testing.T) {
	f := newPiFixture(t)
	base := tempHome(t)
	home, outside := filepath.Join(base, "home"), filepath.Join(base, "foreign-cli.py")
	writeFile(t, outside, []byte("private local source"), 0o644)
	extension := filepath.Join(home, ".pi/agent/packages/pi-engram-memory/extensions/engram.ts")
	if err := os.MkdirAll(filepath.Dir(extension), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, extension); err != nil {
		t.Fatal(err)
	}
	var refused *bootstrapError
	if err := f.installErr(f.app(home, "", false)); !asError(err, &refused) {
		t.Errorf("foreign link: %v", err)
	}
	if !isLink(extension) || string(readFile(t, outside)) != "private local source" || fileExists(filepath.Join(home, ".pi/agent/settings.json")) {
		t.Error("written before or through the foreign link")
	}
}

func TestPiSourcesAreIndependentOfCodex(t *testing.T) {
	f := newPiFixture(t)
	forbidden := []string{"codex/.codex", "~/.codex", "$HOME/.codex", "CODEX_HOME", "references/shared", "shared_references"}
	var sources []string
	walk := func(root string, keep func(string) bool) {
		_ = filepath.Walk(filepath.Join(f.repo, root), func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && keep(path) {
				sources = append(sources, path)
			}
			return nil
		})
	}
	walk("dotfiles/pi", func(path string) bool { return filepath.Base(path) != "PROVENANCE.md" })
	walk("skills/project-resources", func(string) bool { return true })
	sources = append(sources, filepath.Join(f.repo, "tools/helpers/bin/safe-run"))
	walk("pi-packages", func(path string) bool { return !strings.Contains(path, "/node_modules/") })
	if len(sources) == 0 {
		t.Fatal("no sources")
	}
	resolvedUnder := func(path string, roots ...string) bool {
		resolved := skills.Resolve(path)
		return slices.ContainsFunc(roots, func(root string) bool { return IsRelativeTo(resolved, skills.Resolve(filepath.Join(f.repo, root))) })
	}
	for _, path := range sources {
		text, _ := os.ReadFile(path)
		for _, needle := range forbidden {
			if strings.Contains(string(text), needle) {
				t.Errorf("%s references %s", path, needle)
			}
		}
		if isLink(path) && !resolvedUnder(path, "dotfiles/pi", "pi-packages") {
			t.Errorf("%s links outside the Pi trees", path)
		}
	}
	roots, err := picfg.SourceRoots(f.repo, tempHome(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range roots {
		if !resolvedUnder(root.Source, "dotfiles/pi", "pi-packages", "skills", "tools/helpers/bin/safe-run") {
			t.Errorf("source %s", root.Source)
		}
	}
}

func TestRootOnlySkillSelection(t *testing.T) {
	f := newPiFixture(t)
	selection, err := skills.Load(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	if fileExists(filepath.Join(f.repo, "pi-packages/pi-subagent-policy")) ||
		slices.ContainsFunc(py.Iter(f.baseline.Value("packages")), func(item any) bool { return strings.Contains(py.Repr(item), "subagent") }) {
		t.Error("a subagent package is shipped")
	}
	for _, name := range selection.Every() {
		if !isFile(filepath.Join(f.repo, "skills", name, "SKILL.md")) {
			t.Errorf("%s has no SKILL.md", name)
		}
	}
	// One shared selection: the former per-harness manifests are gone.
	for _, former := range []string{"pi/selection.toml", "dotfiles/claude/selection.toml", "dotfiles/antigravity/selection.toml",
		"dotfiles/codex/.codex/skill-selection.toml"} {
		if fileExists(filepath.Join(f.repo, former)) {
			t.Errorf("%s exists", former)
		}
	}
}

// Worktrunk is installer/mise.toml's key with Pi (#171, 8d).
func TestWorktrunkPinAndProfileWhitelist(t *testing.T) {
	f := newPiFixture(t)
	mise := tomlObject(t, string(readFile(t, filepath.Join(f.repo, "installer/mise.toml"))))
	if py.Get(mise.Value("tools"), "aqua:max-sixty/worktrunk") != "0.85.1" ||
		!containsValue(py.Get(py.Get(py.Get(f.manifest.Value("components"), "pi"), "packages"), "mise"), "aqua:max-sixty/worktrunk") {
		t.Error("the Worktrunk pin")
	}
	roots, err := picfg.SourceRoots(f.repo, tempHome(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range roots {
		if strings.Contains(root.Source, "subagent") || filepath.Base(filepath.Dir(root.Source)) == "agents" {
			t.Errorf("source %s", root.Source)
		}
	}
	if fileExists(filepath.Join(f.repo, "dotfiles/pi/.pi/agent/pi-subagent/config.json")) {
		t.Error("the subagent config is shipped")
	}
}

// The agent shell tools' check keeps the floors the former manifest dependencies had (#171, 8a); the pinned mise keys
// sit exactly at them, on macOS and Linux alike (#249).
func TestShellToolsCheckAcceptsTheFloorOrNewer(t *testing.T) {
	f := newPiFixture(t)
	floors := map[string]string{"uv": "0.14.0", "yq": "4.55.1", "shellcheck": "0.12.0", "shfmt": "3.15.0", "actionlint": "1.7.12",
		"ast-grep": "0.51.4", "glab": "1.141.0", "semgrep": "1.190.0"}
	tools := map[string]checks.ShellTool{}
	got := map[string]string{}
	for _, tool := range checks.ShellTools {
		tools[tool.Name] = tool
		got[tool.Name] = tool.MinimumVersion
	}
	if !mapsEqual(got, floors) {
		t.Errorf("floors %v", got)
	}
	mise := py.Dict(tomlObject(t, string(readFile(t, filepath.Join(f.repo, "installer/mise.toml")))).Value("tools"))
	for name, key := range map[string]string{"uv": "aqua:astral-sh/uv", "yq": "aqua:mikefarah/yq", "ast-grep": "github:ast-grep/ast-grep",
		"glab": "aqua:gitlab.com/gitlab-org/cli", "shellcheck": "aqua:koalaman/shellcheck", "shfmt": "aqua:mvdan/sh", "actionlint": "aqua:rhysd/actionlint"} {
		pinned := mise.Value(key)
		if object, ok := pinned.(*py.Object); ok {
			pinned = object.Value("version")
		}
		if pinned != floors[name] {
			t.Errorf("%s pinned %v", key, pinned)
		}
	}
	uvTools := tomlObject(t, string(readFile(t, filepath.Join(f.repo, "installer/uv-tools.toml"))))
	if py.Get(py.Get(uvTools.Value("tools"), "semgrep"), "package") != "semgrep=="+floors["semgrep"] {
		t.Error("semgrep's uv pin")
	}
	// Each tool accepts its floor or newer, in its own output format (Homebrew's, the distro's, the release's).
	outputs := map[string]string{"uv": "uv {} (Homebrew 2026-10-20)", "yq": "yq (https://github.com/mikefarah/yq/) version v{}",
		"shellcheck": "ShellCheck - shell script analysis tool\nversion: {}\nlicense: GPLv3", "shfmt": "{}",
		"actionlint": "{}\ninstalled by building from source", "ast-grep": "ast-grep {}", "glab": "glab {} (89d0008af)", "semgrep": "{}\n"}
	if len(outputs) != len(tools) {
		t.Errorf("tools %v", tools)
	}
	format := func(template, version string) string { return strings.ReplaceAll(template, "{}", version) }
	for name, template := range outputs {
		tool := tools[name]
		var major, minor, patch int
		parts := strings.Split(tool.MinimumVersion, ".")
		major, minor, patch = pyAtoi(parts[0]), pyAtoi(parts[1]), pyAtoi(parts[2])
		newer := strconv.Itoa(major) + "." + strconv.Itoa(minor+1) + ".0"
		older := strconv.Itoa(major-1) + ".0.0"
		if patch > 0 {
			older = strconv.Itoa(major) + "." + strconv.Itoa(minor) + "." + strconv.Itoa(patch-1)
		} else if minor > 0 {
			older = strconv.Itoa(major) + "." + strconv.Itoa(minor-1) + ".0"
		}
		if checks.AcceptedVersion(tool, format(template, tool.MinimumVersion)) != tool.MinimumVersion ||
			checks.AcceptedVersion(tool, format(template, newer)) != newer || checks.AcceptedVersion(tool, format(template, older)) != "" {
			t.Errorf("%s accepts the wrong versions", name)
		}
	}
	if checks.AcceptedVersion(tools["shfmt"], "v3.15.0") != "3.15.0" || checks.AcceptedVersion(tools["semgrep"], "not semgrep") != "" {
		t.Error("shfmt's v prefix or semgrep's garbage")
	}
	// Semgrep's probe turns its update check and metrics off, and reads the version line before an update notice.
	if !slices.Equal(tools["semgrep"].VersionCommand, []string{"env", "SEMGREP_ENABLE_VERSION_CHECK=0", "SEMGREP_SEND_METRICS=off", "semgrep", "--version"}) {
		t.Errorf("semgrep command %v", tools["semgrep"].VersionCommand)
	}
	notice := "\nA new version of Semgrep is available. See https://semgrep.dev/docs/upgrading\n"
	if checks.AcceptedVersion(tools["semgrep"], "1.190.0\n"+notice) != "1.190.0" || checks.AcceptedVersion(tools["semgrep"], "1.189.0\n"+notice) != "" ||
		checks.AcceptedVersion(tools["semgrep"], "semgrep 1.190.0.1\n") != "" {
		t.Error("semgrep's notice handling")
	}
}

// Pi on mise's node (#171, 8a): while Pi's package step is pending, its extensions and its local packages' npm ci wait
// for the rerun; with Pi installed but no node at its resolved path, the install stops naming the explicit install.
func TestPiWaitsForItsPendingPackageStepAndNeedsMisesNode(t *testing.T) {
	f := newPiFixture(t)
	a := f.app(filepath.Join(tempHome(t), "home"), "", false)
	runs := &fakeRuns{}
	runs.install(a)
	a.PendingComponents = []string{"pi"}
	if err := a.InstallPiExtensions(); err != nil {
		t.Fatal(err)
	}
	if len(runs.commands) != 0 || !slices.ContainsFunc(runnerLogs(a.out.String()), func(line string) bool {
		return strings.Contains(line, "Pi waits on the pending packages")
	}) {
		t.Errorf("ran %v: %s", runs.commands, a.out)
	}
	a.PendingComponents = nil
	writeFile(t, filepath.Join(a.Home, ".local/bin/pi"), []byte("#!/bin/sh\n"), 0o755)
	err := a.InstallPiExtensions()
	var refused *bootstrapError
	if !asError(err, &refused) || !regexp.MustCompile(`Pi's Node is missing at .*installs/node/26.15.1/bin/node`).MatchString(err.Error()) {
		t.Errorf("missing node: %v", err)
	}
	if len(runs.commands) != 0 {
		t.Errorf("ran %v", runs.commands)
	}
}

func pyAtoi(text string) int { n, _ := strconv.Atoi(text); return n }

// The secrets file is sourced with the run's environment, never this process's: a key the run's environment holds
// and the file does not set stays, and one only this process has never reaches auth.json.
func TestApiKeysFromTheSecretsFileUseTheRunsEnvironment(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh required for secrets file loading")
	}
	f := newPiFixture(t)
	home := tempHome(t)
	writeFile(t, filepath.Join(home, ".config/zsh/secrets.zsh"), []byte("export ANTHROPIC_API_KEY=\"fixture-file-anthropic\"\n"), 0o600)
	t.Setenv("ZAI_API_KEY", "fixture-process-zai")                             // gitleaks:allow (synthetic test value)
	f.install(f.app(home, "", false, "OPENROUTER_API_KEY=fixture-run-router")) // gitleaks:allow (synthetic test value)
	auth := settingsOf(t, filepath.Join(home, ".pi/agent/auth.json"))
	if py.Get(auth.Value("openrouter"), "key") != "fixture-run-router" || py.Get(auth.Value("anthropic"), "key") != "fixture-file-anthropic" {
		t.Errorf("auth.json lost a key of the run's environment or the file's: %s", py.MustDumps(auth, py.DumpOptions{}))
	}
	if auth.Has("zai") {
		t.Errorf("a key only this process has reached auth.json: %s", py.MustDumps(auth, py.DumpOptions{}))
	}
}
