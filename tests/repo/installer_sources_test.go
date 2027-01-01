package repo

// The port of test_installer_sources.py (#312): the real trees the installer installs from. The installer's own suites
// run on a fixture repository, so what they asserted about the checkout's real dotfiles, skills, contracts, tools and
// Pi packages is checked here, on every pull request. Each test names the Python class it came from; the installs are
// the Go installer's, into temporary homes.

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/whirmill/loomatic/tests/gokit"
)

func activeLines(t *testing.T, path string) []string {
	var found []string
	for _, line := range strings.Split(readFile(t, path), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			found = append(found, trimmed)
		}
	}
	return found
}

// SshSourcesTests: the real SSH baseline forces no SSH agent on any host.

func TestTemplatesForceNoAgentAndNoPersonalAlias(t *testing.T) {
	root := repoRoot(t)
	for relative, expected := range map[string][]string{"dotfiles/ssh/.ssh/config": {"*"},
		"dotfiles/ssh/.ssh/config.local.example": {"example-ec2"}} {
		var named []string
		for _, line := range activeLines(t, filepath.Join(root, relative)) {
			lower := strings.ToLower(line)
			if strings.HasPrefix(lower, "identityagent") {
				if fields := strings.Fields(line); len(fields) < 2 || strings.ToLower(strings.Trim(fields[1], `"`)) != "none" {
					t.Errorf("%s: %s", relative, line)
				}
			}
			if strings.Contains(lower, "1password") {
				t.Errorf("%s: %s", relative, line)
			}
			if strings.HasPrefix(lower, "host ") {
				named = append(named, strings.Fields(line)[1:]...)
			}
		}
		slices.Sort(named)
		if !slices.Equal(slices.Compact(named), expected) {
			t.Errorf("%s names hosts %v", relative, named)
		}
	}
	if exists(filepath.Join(root, "ssh/.ssh/config.macos.example")) {
		t.Error("the macOS template earlier installs copied is back")
	}
}

func TestInstalledSSHConfigUsesNoAgentOverride(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("needs OpenSSH")
	}
	home := gokit.Home(t)
	if result := runSync(t, home, nil, "install", "--yes", "--skip-dependency-install", "--components", "ssh", "--home", home); result.code != 0 {
		t.Fatalf("install: exit %d: %s%s", result.code, tail(result.stdout, 2000), tail(result.stderr, 2000))
	}
	config := filepath.Join(home, ".ssh/config")
	writeFile(t, config, strings.ReplaceAll(readFile(t, config), "~/.ssh/", filepath.Join(home, ".ssh")+"/"))
	for _, host := range []string{"github.com", "example.org"} {
		command := exec.Command(ssh, "-G", "-F", config, host)
		command.Env = gokit.Env(t, "HOME="+home)
		output, err := command.Output()
		if err != nil {
			t.Fatalf("ssh -G %s: %v", host, err)
		}
		values := map[string]string{}
		for _, line := range strings.Split(string(output), "\n") {
			if key, value, ok := strings.Cut(line, " "); ok {
				values[key] = value
			}
		}
		if _, ok := values["identityagent"]; ok || values["hostname"] != host {
			t.Errorf("%s: identityagent %q, hostname %q", host, values["identityagent"], values["hostname"])
		}
	}
}

// ManagedConfigSourcesTests: the opt-in Posting and Harlequin configs keep their secret and privacy guards.

const (
	postingConfig   = "dotfiles/posting/.config/posting/config.yaml"
	harlequinConfig = "dotfiles/harlequin/.config/harlequin/config.toml"
)

// managedConfigGuardProblems is why root's Posting and Harlequin configs break their guards ("" when they hold).
func managedConfigGuardProblems(t *testing.T, root string) string {
	posting := readFile(t, filepath.Join(root, postingConfig))
	for _, line := range []string{"theme: merino-dark", "use_host_environment: false", "hide_secrets_in_value_preview: true"} {
		if !strings.Contains(posting, line) {
			return "posting lacks " + line
		}
	}
	text := readFile(t, filepath.Join(root, harlequinConfig))
	var config any
	if _, err := toml.Decode(text, &config); err != nil {
		return err.Error()
	}
	want := map[string]any{"default_profile": "local", "profiles": map[string]any{
		"local": map[string]any{"adapter": "postgres", "host": "127.0.0.1", "theme": "textual-dark"}}}
	if got, _ := json.Marshal(config); !bytes.Equal(got, mustJSON(want)) {
		return "harlequin's config is not exactly the local profile: " + string(got)
	}
	// The exact table admits no user, password, passfile or conn_str key; no URL hides in a comment either.
	if strings.Contains(text, "://") {
		return "harlequin's config names a URL"
	}
	return ""
}

func mustJSON(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}

func TestTheManagedConfigsKeepTheirGuards(t *testing.T) {
	if problem := managedConfigGuardProblems(t, repoRoot(t)); problem != "" {
		t.Error(problem)
	}
}

func TestAPlantedLeakInACopyOfTheRealConfigsFailsTheGuards(t *testing.T) {
	// The guard bites on the real files' content: each leak planted in a scratch copy of them fails it.
	copyRoot := t.TempDir()
	for _, relative := range []string{postingConfig, harlequinConfig} {
		copyFile(t, filepath.Join(repoRoot(t), relative), filepath.Join(copyRoot, relative))
	}
	if problem := managedConfigGuardProblems(t, copyRoot); problem != "" {
		t.Fatalf("the unchanged copy: %s", problem)
	}
	for name, plant := range map[string][3]string{
		"posting secret preview":   {postingConfig, "hide_secrets_in_value_preview: true", "hide_secrets_in_value_preview: false"},
		"posting host environment": {postingConfig, "use_host_environment: false", "use_host_environment: true"},
		"harlequin password":       {harlequinConfig, `host = "127.0.0.1"`, "host = \"127.0.0.1\"\npassword = \"hunter2\""},
		"harlequin URL comment":    {harlequinConfig, `host = "127.0.0.1"`, "host = \"127.0.0.1\"\n# postgres://user:secret@db.example/app"},
	} {
		path := filepath.Join(copyRoot, plant[0])
		original := readFile(t, path)
		if !strings.Contains(original, plant[1]) {
			t.Fatalf("%s: %q is not in the config", name, plant[1])
		}
		writeFile(t, path, strings.Replace(original, plant[1], plant[2], 1))
		if managedConfigGuardProblems(t, copyRoot) == "" {
			t.Errorf("%s: the guards pass", name)
		}
		writeFile(t, path, original)
	}
}

// RetiredSurfacesTests: the retired OpenCode trees stay gone and the fff.nvim editor integration stays.

func TestRetiredOpencodeTreesAreAbsentAndFffNvimStays(t *testing.T) {
	root := repoRoot(t)
	if exists(filepath.Join(root, "opencode")) || exists(filepath.Join(root, ".agents/skills/customize-opencode")) {
		t.Error("a retired OpenCode tree remains")
	}
	if !strings.Contains(readRepo(t, "dotfiles/nvim/.config/nvim/lua/loomatic/plugins/editor.lua"), "dmtrKovalenko/fff.nvim") {
		t.Error("fff.nvim editor integration was removed")
	}
}

// SyncEntrySourcesTests (from installer/tests/test_sync_entry.py, tools/installer/internal/syncmain/sync_entry_test.go
// since #311): the checkout around installer/sync.

var retiredStub = regexp.MustCompile(`scripts/(bootstrap|render_contracts)\.py`)

// stubHistory is the files that may still name the removed stubs: the docs' history of their retirement and the
// frozen hook lines earlier installs wrote (with the pattern a line must match, "" for any).
var stubHistory = map[string]string{
	"docs/bootstrap.md": "one-release forwarding stubs|removed `scripts/bootstrap.py` stub",
	"tools/installer/internal/hconfig/hookfixtures_test.go":           "", // the frozen hook lines
	"tools/installer/internal/hconfig/python_hygiene_upgrade_test.go": "", // an upgraded home's former stubs
	"tests/stagedhomes/stagedhomes.go":                                "", // its refusal of a pre-#311 revision
	"tests/stagedhomes/stagedhomes_test.go":                           "",
	"tests/repo/installer_sources_test.go":                            "", // this table
}

func TestNothingRunsTheRemovedForwardingStubs(t *testing.T) {
	command := exec.Command("git", "grep", "-n", "-E", retiredStub.String())
	command.Dir = repoRoot(t)
	command.Env = gokit.Env(t, "PATH="+gokit.SystemPath(gitDir()))
	output, err := command.Output()
	if exit, ok := err.(*exec.ExitError); err != nil && !(ok && exit.ExitCode() == 1) {
		t.Fatalf("git grep: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if line == "" {
			continue
		}
		path, rest, _ := strings.Cut(line, ":")
		_, text, _ := strings.Cut(rest, ":")
		history, known := stubHistory[path]
		if !known || (history != "" && !regexp.MustCompile(history).MatchString(text)) {
			t.Errorf("a live reference to a removed forwarding stub (name installer/sync): %s", line)
		}
	}
}

func TestThePiSDKProbesImportFilesThatExist(t *testing.T) {
	// Each relative import of the Node probes (the Pi test kit's pi_sdk.mjs and lane_markers.mjs) still names a file,
	// and each repository root they derive is the checkout.
	root := repoRoot(t)
	probes := glob(t, root, "installer/checks/check_*.mjs")
	if len(probes) < 6 {
		t.Fatalf("probes: %v", probes)
	}
	imports := regexp.MustCompile(`from\s+['"](\.{1,2}/[^'"]+)['"]`)
	urls := regexp.MustCompile(`new URL\(\s*['"](\.{1,2}/[^'"]*)['"]\s*,\s*import\.meta\.url`)
	joins := regexp.MustCompile(`fileURLToPath\(import\.meta\.url\)\),\s*['"](\.\.[^'"]*)['"]\)`)
	for _, probe := range probes {
		text := readFile(t, probe)
		found := imports.FindAllStringSubmatch(text, -1)
		if len(found) == 0 {
			t.Errorf("%s: no relative import", filepath.Base(probe))
		}
		for _, match := range found {
			if !isFile(filepath.Join(filepath.Dir(probe), match[1])) {
				t.Errorf("%s: %s is missing", filepath.Base(probe), match[1])
			}
		}
		for _, match := range append(urls.FindAllStringSubmatch(text, -1), joins.FindAllStringSubmatch(text, -1)...) {
			if resolved := filepath.Clean(filepath.Join(filepath.Dir(probe), match[1])); resolved != root {
				t.Errorf("%s: %s is %s, not the checkout", filepath.Base(probe), match[1], resolved)
			}
		}
	}
}

func TestThePolicyPostMergeIsTheConfigurationOnlySync(t *testing.T) {
	// forge-task finish runs the configuration-only sync, through installer/sync since #311 (no Python). Its arguments
	// are the ones the installer's suite runs (tools/installer/internal/syncmain/sync_entry_test.go's postMerge).
	suite := readRepo(t, "tools/installer/internal/syncmain/sync_entry_test.go")
	found := regexp.MustCompile(`postMerge := "\{self\} ([^"]+)"`).FindAllStringSubmatch(suite, -1)
	if len(found) != 1 {
		t.Fatalf("sync_entry_test.go's postMerge: %v", found)
	}
	if command, _ := table(tomlMap(t, ".agents/forge.toml"), "post_merge")["command"].(string); command != "installer/sync "+found[0][1] {
		t.Errorf("post_merge %q, the suite's %q", command, "installer/sync "+found[0][1])
	}
}

// ManifestLauncherTests: every launcher the manifest installs into ~/.local/bin is a shell script or a Go binary.

type manifestBin struct {
	components []string
	launchers  map[string]string // name -> repository source ("" for a custom kind's)
	goCommands []string
	goLinks    map[string]string // link name -> binary name
	kinds      map[string]string
}

const localBin = "~/.local/bin/"

// manifestLaunchers reads installer/manifest.toml for this platform: the components installing into ~/.local/bin,
// their launchers (a sync kind's file roots, a custom kind's targets), the Go commands go sync roots build there and
// their links.
func manifestLaunchers(t *testing.T) manifestBin {
	platform := runtime.GOOS
	found := manifestBin{launchers: map[string]string{}, goLinks: map[string]string{}, kinds: map[string]string{}}
	components := table(tomlMap(t, "installer/manifest.toml"), "components")
	for _, name := range slices.Sorted(maps.Keys(components)) {
		config := components[name].(map[string]any)
		kind, _ := config["kind"].(string)
		found.kinds[name] = kind
		roots, _ := config["sync_roots"].([]map[string]any)
		var applicable []map[string]any
		for _, root := range roots {
			if only, _ := root["platform"].(string); only != "" && only != platform {
				continue
			}
			if list := stringList(t, root["platforms"]); len(list) > 0 && !slices.Contains(list, platform) {
				continue
			}
			applicable = append(applicable, root)
		}
		var goTargets []string
		installs := false
		for _, root := range applicable {
			target, _ := root["target"].(string)
			if root["type"] == "go" && strings.HasPrefix(target, localBin) {
				goTargets = append(goTargets, target)
				found.goCommands = append(found.goCommands, strings.TrimPrefix(target, localBin))
				for _, link := range stringList(t, root["links"]) {
					if !strings.HasPrefix(link, localBin) {
						t.Errorf("%s: a link outside ~/.local/bin: %s", name, link)
					}
					found.goLinks[strings.TrimPrefix(link, localBin)] = strings.TrimPrefix(target, localBin)
					goTargets = append(goTargets, link) // a name of the Go command, no launcher
				}
				installs = true
			}
		}
		switch {
		case kind == "sync":
			for _, root := range applicable {
				target, _ := root["target"].(string)
				if strings.HasPrefix(target, localBin) && root["type"] != "go" {
					if root["type"] != "file" {
						t.Errorf("%s: a launcher root that is no file: %v", name, root)
					}
					found.launchers[strings.TrimPrefix(target, localBin)] = root["source"].(string)
					installs = true
				}
			}
		case strings.HasPrefix(kind, "sync_"):
			for _, target := range stringList(t, config["targets"]) {
				if strings.HasPrefix(target, localBin) && !slices.Contains(goTargets, target) {
					found.launchers[strings.TrimPrefix(target, localBin)] = ""
					installs = true
				}
			}
		}
		if installs {
			found.components = append(found.components, name)
		}
	}
	return found
}

func TestThePinnedGoReachesATestHomeWithItsModuleCache(t *testing.T) {
	// What the launcher test gives the install: the installer of a test home finds the pinned Go and builds offline
	// from the machine's module cache.
	home := gokit.Home(t)
	providePinnedGo(t, home)
	pin, _ := table(tomlMap(t, "installer/mise.toml"), "tools")["go"].(string)
	goBinary := filepath.Join(home, ".local/share/mise/installs/go", pin, "bin/go")
	if info, err := os.Stat(goBinary); err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("no pinned Go at %s", goBinary)
	}
	command := exec.Command(goBinary, "build", "-o", os.DevNull, "./tools/installer/cmd/loomatic-sync")
	command.Dir, command.Env = repoRoot(t), goEnviron("GOPROXY=off")
	if output, err := command.CombinedOutput(); err != nil {
		t.Errorf("an offline build with the home's Go: %v\n%s", err, output)
	}
	gokit.NoGoTelemetry(t, os.Getenv("HOME")) // the run's home, which gokit.Main removes (#340)
}

func TestEveryLauncherTheManifestInstallsIntoLocalBinIsAShellScriptOrAGoBinary(t *testing.T) {
	manifest := manifestLaunchers(t)
	if _, linked := manifest.goLinks["discord-bot"]; linked { // its former name, no longer linked (#334, v0.4.0)
		t.Errorf("discord-bot links to %q", manifest.goLinks["discord-bot"])
	}
	if manifest.goLinks["lane"] != "loomux" {
		t.Errorf("lane links to %q", manifest.goLinks["lane"])
	}
	// loomcord (discord-bot before #334) and the helpers are Go commands since their switchovers, never a Python
	// launcher again.
	helpers := []string{"loomcord", "via-egress", "wt-hydrate", "wt-env", "focused-checks", "browser-session"}
	if runtime.GOOS == "darwin" {
		helpers = append(helpers, "rex-app-settings")
	}
	for _, command := range helpers {
		if !slices.Contains(manifest.goCommands, command) {
			t.Errorf("%s is no Go command", command)
		}
		if _, ok := manifest.launchers[command]; ok {
			t.Errorf("%s is a launcher", command)
		}
	}
	home := gokit.Home(t)
	// The install is configuration only: a dependencies component builds its Go commands where the home has it.
	for _, name := range manifest.components {
		if manifest.kinds[name] == "dependencies" {
			writeFile(t, filepath.Join(home, ".local/state/loomatic", name+".installed"), name+" installed by loomatic bootstrap\n")
		}
	}
	providePinnedGo(t, home)
	result := runSync(t, home, nil, "install", "--yes", "--skip-dependency-install", "--components",
		strings.Join(manifest.components, ","), "--home", home)
	if result.code != 0 {
		t.Fatalf("install: exit %d:\n%s%s", result.code, tail(result.stdout, 3000), tail(result.stderr, 3000))
	}
	gokit.NoGoTelemetry(t, home) // its builds ran the pinned Go with HOME there (#340)
	// Every Python launcher went with its unit's Go port: a launcher left is a shell script, which keeps every byte
	// of its repository copy and runs no Python (the hooks' Python, the managed CPython, is no longer installed: #311).
	if len(manifest.launchers) == 0 {
		t.Fatal("no shell launcher found")
	}
	for name, source := range manifest.launchers {
		installed := filepath.Join(home, ".local/bin", name)
		info, err := os.Lstat(installed)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			t.Errorf("%s: no installed executable regular file", installed)
			continue
		}
		text := readFile(t, installed)
		lines := strings.Split(text, "\n")
		if strings.Contains(lines[0], "python") {
			t.Errorf("a Python launcher installed into ~/.local/bin: %s", name)
			continue
		}
		if source != "" && text != readRepo(t, source) {
			t.Errorf("the installed shell launcher %s differs from %s", name, source)
		}
		var code []string
		for _, line := range lines[1:] {
			if !strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
				code = append(code, line)
			}
		}
		if strings.Contains(strings.Join(code, "\n"), "python") {
			t.Errorf("the installed %s runs Python, which no install provides", name)
		}
	}
	// A Go command is a binary built with the pinned Go: an executable regular file, never a script.
	for _, name := range manifest.goCommands {
		installed := filepath.Join(home, ".local/bin", name)
		info, err := os.Lstat(installed)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			t.Errorf("no installed executable Go command at %s", installed)
			continue
		}
		if head := readFile(t, installed); strings.HasPrefix(head, "#!") {
			t.Errorf("%s is a script, not a Go binary", installed)
		}
	}
	// A go root's command names (links, #310) are links to its binary beside them.
	for name, binary := range manifest.goLinks {
		installed := filepath.Join(home, ".local/bin", name)
		if target, err := os.Readlink(installed); err != nil || target != binary {
			t.Errorf("%s: link %q (%v), want %s", installed, target, err, binary)
		}
	}
}

// AntigravitySourcesTests: the managed shell env and the baseline turn agy's self-update off.

func TestSelfUpdateOptOutIsExportedByTheManagedShellEnv(t *testing.T) {
	if !strings.Contains(readRepo(t, "dotfiles/zsh/.config/zsh/env.zsh"), "\nexport AGY_CLI_DISABLE_AUTO_UPDATE=true\n") {
		t.Error("env.zsh does not export AGY_CLI_DISABLE_AUTO_UPDATE=true")
	}
	source := goString(t, loadGoPackage(t, "tools/installer/internal/antigravitycfg"), "SettingsSource")
	if strings.Contains(readRepo(t, source), "autoUpdate") {
		t.Error("the Antigravity baseline names autoUpdate")
	}
}

// RexShimSourcesTests: the managed shim ends with its own exit 127 when it finds no Rex CLI.

func TestTheShimExits127WithoutARexCLI(t *testing.T) {
	if !strings.Contains(readRepo(t, "tools/helpers/bin/rex"), "\nexit 127\n") {
		t.Error("the rex shim does not exit 127")
	}
}

// OrchestrationSkillSourcesTests: the orchestration skill names its CLI and token anchors once.

// #370: delegation and review go only through `lane start --role`, never a harness's one-shot mode or a review model
// chosen by hand. The rule is the root contract's (#597: the skill does not repeat it); the skill adds every harness's
// one-shot mode, a project command's, and a review's routes.
func TestTheSkillDelegatesAndReviewsOnlyThroughLaneStartRole(t *testing.T) {
	text := flat(readRepo(t, "skills/orchestration/SKILL.md"))
	for _, marker := range []string{"one-shot ban (`codex exec`, `claude -p`, `agy -p`, `pi -p`) holds even when a project command says so",
		"a review takes only its chain's routes"} {
		if !strings.Contains(text, marker) {
			t.Errorf("the orchestration skill lacks %q", marker)
		}
	}
	committed, _ := contractTargets(t)
	for harness, target := range committed {
		contract := flat(readRepo(t, target))
		for _, rule := range []string{"by `lane start --role`, never a harness's one-shot mode",
			"review through `lane start --role review`, never choosing the harness or model by hand"} {
			if !strings.Contains(contract, rule) {
				t.Errorf("%s: the root contract lacks %q", harness, rule)
			}
		}
	}
}

func TestScopeQuestionsResultsAndCleanupAreExplicit(t *testing.T) {
	text := flat(readRepo(t, "skills/orchestration/SKILL.md"))
	for _, marker := range []string{"HERDR_ENV", "REX_BLOCK", "`lane start", "`lane brief", "`lane send", "`lane wait`",
		"`lane close", "a new result file", "`lane help wakers`"} {
		if !strings.Contains(text, marker) {
			t.Errorf("the orchestration skill lacks %q", marker)
		}
	}
	// Stated once, in the root contract (#597: the check of Rex or Herdr, the result line, the depth, remote logins, the
	// user's panes, the terminals not to close, how lane events reach you).
	for _, rule := range []string{"is in English", "Answer the user in", "Declined or deferred", "Check `REX_BLOCK`",
		"`RESULT: done`", "LANE_MAX_DEPTH", "machine's logins", "never visits lanes", "Never close a user pane",
		"listener: started", "Delegate and review only by"} {
		if strings.Contains(text, rule) {
			t.Errorf("the orchestration skill repeats %q", rule)
		}
	}
}

// FinishPrSourcesTests: finish-pr is user-invoked only, in every harness.

func TestFinishPrIsUserInvokedInEveryHarness(t *testing.T) {
	// Merge authority comes only from an explicit invocation, never from model routing.
	parts := strings.Split(readRepo(t, "skills/finish-pr/SKILL.md"), "---")
	if len(parts) < 2 || !strings.Contains(parts[1], "\ndisable-model-invocation: true\n") {
		t.Error("finish-pr's frontmatter does not disable model invocation")
	}
	if !strings.Contains(readRepo(t, "skills/finish-pr/agents/openai.yaml"), "allow_implicit_invocation: false") {
		t.Error("finish-pr allows implicit invocation in Codex")
	}
	if !slices.Contains(loadSkillSelection(t, repoRoot(t)).skills, "finish-pr") {
		t.Error("finish-pr is not in the shared selection")
	}
}

// PiSourcesTests: the shared skill selection, the Pi baseline's models and packages and Pi's pin.

func TestWhitelistAndPins(t *testing.T) {
	selection := loadSkillSelection(t, repoRoot(t))
	want := []string{"database-workflow", "exploration", "finish-pr", "forge-pr-workflow", "frontend-design",
		"git-publish-workflow", "implementation", "incident-triage", "modern-python", "review", "security-audit"}
	if got := slices.Sorted(slices.Values(selection.skills)); !slices.Equal(got, want) {
		t.Errorf("skills: %v", got)
	}
	optional := map[string]string{}
	for name, entry := range table(tomlMap(t, "skills/selection.toml"), "optional") {
		optional[name] = entry.(map[string]any)["component"].(string)
	}
	if !mapsEqual(optional, map[string]string{"discord": "discord", "browser-debug": "browser-debug", "semgrep": "semgrep", "api-probes": "posting"}) {
		t.Errorf("optional: %v", optional)
	}
	baseline := piBaseline(t)
	enabled := stringList(t, baseline["enabledModels"])
	levels := table(baseline, "modelThinkingLevels")
	packages := baseline["packages"].([]any)
	checks := map[string]bool{
		// The default is the Google AI Ultra plan's built-in subscription provider (a sign-in, no synced key).
		"defaultProvider":    baseline["defaultProvider"] == "google-ai-ultra",
		"defaultModel":       baseline["defaultModel"] == "gemini-4-neon",
		"neon enabled":       slices.Contains(enabled, "google-ai-ultra/gemini-4-neon"),
		"neon high":          levels["google-ai-ultra/gemini-4-neon"] == "high",
		"defaultThinking":    baseline["defaultThinkingLevel"] == "high",
		"steeringMode":       baseline["steeringMode"] == "all",
		"showHardwareCursor": baseline["showHardwareCursor"] == true,
		"radiusIntroShown":   baseline["radiusIntroShown"] == true,
		"luna enabled":       slices.Contains(enabled, "openai-codex/gpt-6-luna"),
		"luna high":          levels["openai-codex/gpt-6-luna"] == "high",
		"pi-render":          slices.Contains(packages, any("./packages/pi-render")),
		"pi-loomatic-core":   slices.Contains(packages, any("./packages/pi-loomatic-core")),
		// 0.49.0: a browser User-Agent for DuckDuckGo (0.48.0 named the extension and paused it on the bot check),
		// searchRouting fallback fixes, 14 resold providers dropped.
		"pi-web-access 0.49.0": slices.Contains(packages, any("npm:pi-web-access@0.49.0")),
		"no zai or openai luna": !slices.ContainsFunc(enabled, func(model string) bool {
			return strings.HasPrefix(model, "zai/") || model == "openai/gpt-6-luna"
		}),
	}
	// Web search: Keenable (keyless), then DuckDuckGo, whose bot check answers pi-web-access's fixed User-Agent; no
	// top-level provider, or pi-web-access would not route.
	var web struct {
		Provider       *string `json:"provider"`
		SearchProvider *string `json:"searchProvider"`
		SearchRouting  struct {
			Providers  []string `json:"providers"`
			FallbackOn []string `json:"fallbackOn"`
		} `json:"searchRouting"`
		WebSearch struct {
			AllowedProviders []string `json:"allowedProviders"`
		} `json:"webSearch"`
	}
	readJSON(t, "dotfiles/pi/.pi/agent/web-search.json", &web)
	checks["web search keenable then duckduckgo"] = web.Provider == nil && web.SearchProvider == nil &&
		slices.Equal(web.SearchRouting.Providers, []string{"keenable", "duckduckgo"}) &&
		slices.Equal(web.SearchRouting.FallbackOn, []string{"transient", "quota", "network", "invalid-response", "empty"}) &&
		slices.Equal(web.WebSearch.AllowedProviders, []string{"keenable", "duckduckgo"})
	for _, model := range []string{"google-ai-ultra/gemini-4-hydrogen", "google-ai-ultra/gemini-4-carbon"} {
		checks[model] = slices.Contains(enabled, model) && levels[model] == "high"
	}
	// Opus 5.5 coordinates, Opus 5.6 executes under detailed briefs, Sonnet 5.6 replaces Sonnet 5.5 (owner decision,
	// 2026-12-22).
	for _, model := range []string{"anthropic/claude-opus-5-5", "anthropic/claude-opus-5-6", "anthropic/claude-sonnet-5-6"} {
		checks[model+" enabled"] = slices.Contains(enabled, model)
	}
	for _, model := range []string{"anthropic/claude-sonnet-5-5"} {
		checks["no "+model] = !slices.Contains(enabled, model)
	}
	for _, retired := range []string{"./packages/herdr-lane-wait", "./packages/pi-rex-status"} {
		checks["no "+retired] = !slices.Contains(packages, any(retired))
	}
	// The installer's merge keeps both owned keys over a home's own value and sets them on a fresh home (a Pi install
	// into a home without settings.json, and into one whose settings.json says radiusIntroShown false).
	for _, current := range []string{"", "{\"radiusIntroShown\": false, \"steeringMode\": \"one-at-a-time\"}\n"} {
		home := gokit.Home(t)
		if current != "" {
			writeFile(t, filepath.Join(home, ".pi/agent/settings.json"), current)
		}
		if result := runSync(t, home, nil, "install", "--yes", "--skip-dependency-install", "--components", "pi", "--home", home); result.code != 0 {
			t.Fatalf("install: exit %d: %s", result.code, tail(result.stderr, 2000))
		}
		merged := readJSONFile(t, filepath.Join(home, ".pi/agent/settings.json"))
		checks["merged showHardwareCursor into "+current] = merged["showHardwareCursor"] == true
		checks["merged steeringMode into "+current] = merged["steeringMode"] == "all"
		checks["merged radiusIntroShown into "+current] = merged["radiusIntroShown"] == true
	}
	manifest := tomlMap(t, "installer/manifest.toml")
	for _, platform := range []string{"darwin", "linux", "default"} {
		checks["pi default on "+platform] = slices.Contains(stringList(t, table(manifest, "defaults", "components")[platform]), "pi")
	}
	// Pi's exact pin is installer/mise.toml's npm: key, on mise's node, with the pi component.
	tools := table(tomlMap(t, "installer/mise.toml"), "tools")
	checks["pi pin"] = table(tools, "npm:@earendil-works/pi-coding-agent")["version"] == "1.12.0"
	checks["pi mise packages"] = slices.Equal(stringList(t, table(manifest, "components", "pi", "packages")["mise"]),
		[]string{"node", "npm:@earendil-works/pi-coding-agent", "aqua:max-sixty/worktrunk"})
	checks["retired pi-coding-agent"] = slices.Equal(stringList(t, table(manifest, "retired", "dependencies")["pi-coding-agent"]), []string{"pi"})
	for name, ok := range checks {
		if !ok {
			t.Errorf("%s does not hold", name)
		}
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

func TestProjectResourcesAreNotSyncedGlobally(t *testing.T) {
	root := repoRoot(t)
	resources := filepath.Join(root, "skills/project-resources")
	var skills []string
	for _, path := range glob(t, resources, "*/SKILL.md") {
		skills = append(skills, filepath.Base(filepath.Dir(path)))
	}
	if !slices.Equal(skills, []string{"azure-devops-pipeline-triage", "sentry-triage"}) {
		t.Errorf("project resources: %v", skills)
	}
	for _, name := range skills {
		head := strings.Split(readFile(t, filepath.Join(resources, name, "SKILL.md")), "---")[1]
		if !strings.Contains(head, "name: "+name+"\n") || !strings.Contains(head, "description: ") {
			t.Errorf("%s: frontmatter", name)
		}
		if slices.Contains(loadSkillSelection(t, root).every(), name) {
			t.Errorf("%s is selected", name)
		}
	}
	// No harness installs them: a Pi install's skills hold none of them.
	home := gokit.Home(t)
	if result := runSync(t, home, nil, "install", "--yes", "--skip-dependency-install", "--components", "pi", "--home", home); result.code != 0 {
		t.Fatalf("install: exit %d: %s", result.code, tail(result.stderr, 2000))
	}
	for _, name := range skills {
		if exists(filepath.Join(home, ".pi/agent/skills", name)) {
			t.Errorf("Pi installs %s", name)
		}
	}
}
