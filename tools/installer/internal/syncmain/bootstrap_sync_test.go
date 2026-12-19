package syncmain

// test_bootstrap_sync.py (its preview cases): `preview` describes a selection from metadata alone, never consulting
// the target home. Adapted: Python's audit hook (any read or process in the protected tree fails the run) is a
// protected tree with no permissions here (any access fails), whose run must equal the same run on the open tree;
// its patch of BootstrapApp.__init__ ("preview entered the installer") is the missing home staying missing.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const private = "fixture-private-preview-data"

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func decode(t *testing.T, text string) map[string]any {
	t.Helper()
	var report map[string]any
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return report
}

func keys(object map[string]any) []string {
	var out []string
	for key := range object {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func TestPreviewCliNeverConsultsTheTargetOrExecutesInstallCode(t *testing.T) {
	repo := fixtureRepo(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	protected := filepath.Join(root, "targets")
	home, outside, linkedHome := filepath.Join(protected, "home"), filepath.Join(protected, "outside"), filepath.Join(protected, "linked-home")
	secrets := filepath.Join(home, ".config/zsh/secrets.zsh")
	trap := "printf '%s\\n' fixture-private-preview-data > \"$HOME/preview-was-sourced\"\n"
	mustWrite(t, secrets, trap)
	auth := filepath.Join(home, ".pi/agent/auth.json")
	mustWrite(t, auth, private)
	mustWrite(t, filepath.Join(outside, "settings.json"), private)
	mustSymlink(t, filepath.Join(outside, "settings.json"), filepath.Join(filepath.Dir(auth), "models.json"))
	mustSymlink(t, outside, filepath.Join(home, ".claude"))
	mustSymlink(t, home, linkedHome)
	sandbox := []string{"PATH=" + filepath.Join(protected, "bin"), "PI_CODING_AGENT_DIR=" + outside,
		"CLAUDE_CONFIG_DIR=" + outside, "OPENROUTER_API_KEY=" + private, "VAST_API_KEY=" + private,
		"LOOMATIC_PACKAGES=none", "LOOMATIC_DEPENDENCIES=kubernetes-azure"}
	flags := []string{"--home", linkedHome, "--format", "json", "--components", "pi,claude harlequin,nvim vast-llm,pi"}
	preview := func(homeInEnv bool, args ...string) syncResult {
		env := slices.Clone(sandbox)
		if homeInEnv {
			env = append(env, "HOME="+home)
		}
		return runSync(t, repo, env, args...)
	}
	open := preview(true, append([]string{"preview"}, flags...)...)
	// Every access to the protected tree fails from here on: a preview that read it would differ or fail.
	if err := os.Chmod(protected, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(protected, 0o755) })
	result := preview(true, append([]string{"preview"}, flags...)...)
	if result.code != 0 {
		t.Fatal(result.stderr)
	}
	if result != open {
		t.Errorf("the preview consulted the target: open %+v, protected %+v", open, result)
	}
	// The retired dependency name (kubernetes-azure, [retired.dependencies]) prints its one deprecation line.
	deprecation := "[bootstrap] Deprecated: --dependencies: 'kubernetes-azure' is no longer a dependency: the " +
		"package lists install it with the component kubernetes-azure"
	if lines := strings.Split(strings.TrimSuffix(result.stderr, "\n"), "\n"); len(lines) != 1 || !strings.HasPrefix(result.stderr, deprecation) {
		t.Errorf("preview printed unexpected diagnostics: %s", result.stderr)
	}
	for _, command := range [][]string{{"preview"}, {"--", "preview"}} {
		explicit := preview(false, append(slices.Clone(command), flags...)...)
		if explicit.code != 0 {
			t.Fatal(explicit.stderr)
		}
		if explicit.stdout != result.stdout || explicit.stderr != result.stderr {
			t.Errorf("unset HOME changed the %q preview result", command)
		}
		missing := preview(false, command...)
		if missing.code != 2 || missing.stdout != "" || !strings.Contains(missing.stderr, "--home is required when HOME is unset") ||
			strings.Contains(missing.stderr, "Traceback") {
			t.Errorf("expected a preview usage error with HOME unset: %+v", missing)
		}
	}
	if err := os.Chmod(protected, 0o755); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(result.stdout, private) || strings.Contains(result.stdout, outside) {
		t.Error("preview leaked runtime data")
	}
	report := decode(t, result.stdout)
	if report["target_state"] != "not_inspected" || report["home"] != linkedHome {
		t.Error("preview inspected or resolved HOME")
	}
	if selection, _ := json.Marshal(report["selection"]); string(selection) != `{"components":"explicit"}` {
		t.Errorf("flag or environment selection was lost: %s", selection)
	}
	components := report["components"].(map[string]any)
	// kubernetes-azure: the component carrying the retired dependency name; agent-shell: the one the harnesses imply.
	if got := keys(components); !slices.Equal(got, []string{"agent-shell", "claude", "harlequin", "kubernetes-azure", "nvim", "pi", "vast-llm"}) {
		t.Errorf("preview did not use the explicit component selection, the retired name's carrier and the implied one: %v", got)
	}
	component := func(name string) map[string]any { return components[name].(map[string]any) }
	destinations := func(name string) []map[string]any {
		var out []map[string]any
		for _, item := range component(name)["destinations"].([]any) {
			out = append(out, item.(map[string]any))
		}
		return out
	}
	if destinations("claude")[0]["path"] != filepath.Join(linkedHome, ".claude") {
		t.Error("Claude's declared root was not projected lexically")
	}
	if !slices.Contains(component("pi")["managed_sections"].([]any), any("settings")) {
		t.Error("Pi's managed categories were lost")
	}
	var dynamic []map[string]any
	for _, item := range destinations("vast-llm") {
		if strings.Contains(item["declared"].(string), "PI_CODING_AGENT_DIR") {
			dynamic = append(dynamic, item)
		}
	}
	if len(dynamic) == 0 || slices.ContainsFunc(dynamic, func(item map[string]any) bool { return item["path"] != nil }) {
		t.Error("preview expanded a runtime path template")
	}
	harlequin := ".config/harlequin/config.toml"
	if report["platform"] == "darwin" {
		harlequin = "Library/Application Support/harlequin/config.toml"
	}
	if got := destinations("harlequin"); len(got) != 1 || got[0]["path"] != filepath.Join(linkedHome, harlequin) {
		t.Errorf("preview did not filter sync roots for the platform: %v", got)
	}
	if destinations("nvim")[0]["delete"] != true {
		t.Error("preview omitted the declared deletion policy")
	}
	// Claude Code's and Pi's CLIs and Worktrunk come from the package lists (#171): the preview names their mise.toml
	// keys (Pi's with the node it runs on).
	mise := func(name string) string {
		packages, _ := json.Marshal(component(name)["packages"].(map[string]any)["mise"])
		return string(packages)
	}
	if got := mise("claude"); got != `["aqua:anthropics/claude-code","aqua:max-sixty/worktrunk"]` {
		t.Errorf("preview omitted the harness CLI's package-list entry: %s", got)
	}
	if got := mise("pi"); got != `["node","npm:@earendil-works/pi-coding-agent","aqua:max-sixty/worktrunk"]` {
		t.Errorf("preview omitted Pi's package-list entries: %s", got)
	}
	settings, _ := os.ReadFile(filepath.Join(outside, "settings.json"))
	if got, _ := os.ReadFile(secrets); string(got) != trap {
		t.Error("preview modified its private fixtures")
	}
	if got, _ := os.ReadFile(auth); string(got) != private || string(settings) != private {
		t.Error("preview modified its private fixtures")
	}
	if _, err := os.Lstat(filepath.Join(home, "preview-was-sourced")); err == nil {
		t.Error("preview sourced secrets")
	}
}

func TestPreviewDefaultsTextAndNoneSelection(t *testing.T) {
	repo := fixtureRepo(t)
	home := filepath.Join(t.TempDir(), "missing-home")
	result := runSync(t, repo, []string{"HOME=" + home}, "preview", "--format", "json")
	if result.code != 0 {
		t.Fatalf("default preview failed: %s", result.stderr)
	}
	report := decode(t, result.stdout)
	manifest, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	defaults, _ := py.StringList(py.Get(py.Get(py.Get(manifest, "defaults"), "components"), report["platform"].(string)))
	want := slices.Sorted(slices.Values(append(slices.Clone(defaults), "agent-shell")))
	want = slices.Compact(want)
	if selection, _ := json.Marshal(report["selection"]); string(selection) != `{"components":"platform_default"}` {
		t.Errorf("default selection not identified: %s", selection)
	}
	// The defaults, and the agent-shell component their harnesses imply.
	if report["home"] != home || !slices.Equal(keys(report["components"].(map[string]any)), want) {
		t.Errorf("preview did not select manifest defaults: %v", keys(report["components"].(map[string]any)))
	}
	text := runSync(t, repo, nil, "preview", "--home", home, "--packages", "none", "--dependencies", "none")
	if text.code != 0 {
		t.Fatalf("empty preview with explicit HOME failed: %s", text.stderr)
	}
	if strings.Count(text.stdout, "(none)") != 1 || !strings.Contains(text.stdout, "not a diff") {
		t.Errorf("text preview omitted empty selections or caveats: %s", text.stdout)
	}
	if _, err := os.Lstat(home); err == nil {
		t.Error("preview created a missing HOME")
	}
}

// [retired.dependencies]: a former dependency (kubectl) or alias (full, whose last members git and zsh moved too)
// selects the components carrying it, as install does, with one deprecation line on stderr (#171, 8a). The carriers
// and their kinds: full also named herdr, now the herdr component's, its editor toolchain and curl moved to the nvim
// component, git and zsh to theirs, all sync ones, its agent toolbelt to the agent-shell component and
// playwright-cli to browser-debug. A former npm CLI (pi-coding-agent) selects its harness component.
func TestPreviewSelectsTheComponentsCarryingRetiredDependencyNames(t *testing.T) {
	repo := fixtureRepo(t)
	type carrier struct{ name, kind string }
	cases := map[string][]carrier{
		"kubectl": {{"kubernetes-azure", "dependencies"}},
		"full": {{"agent-shell", "dependencies"}, {"browser-debug", "dependencies"}, {"git", "sync"}, {"herdr", "sync"},
			{"nvim", "sync"}, {"toolkit", "dependencies"}, {"zsh", "sync"}},
		"playwright-cli": {{"browser-debug", "dependencies"}},
	}
	home := filepath.Join(t.TempDir(), "home")
	for name, carriers := range cases {
		for _, format := range []string{"json", "text"} {
			t.Run(name+"/"+format, func(t *testing.T) {
				result := runSync(t, repo, nil, "preview", "--home", home, "--packages", "none", "--dependencies", name,
					"--format", format)
				if result.code != 0 {
					t.Fatal(result.stderr)
				}
				if lines := strings.Split(strings.TrimSuffix(result.stderr, "\n"), "\n"); len(lines) != 1 {
					t.Errorf("stderr: %s", result.stderr)
				}
				if !strings.Contains(result.stderr, "[bootstrap] Deprecated: --dependencies: '"+name+"' ") {
					t.Errorf("stderr: %s", result.stderr)
				}
				if format == "json" {
					var report struct {
						Components json.RawMessage `json:"components"`
					}
					if err := json.Unmarshal([]byte(result.stdout), &report); err != nil {
						t.Fatal(err)
					}
					object, err := py.Loads(string(report.Components))
					if err != nil {
						t.Fatal(err)
					}
					var want []string
					for _, item := range carriers {
						want = append(want, item.name)
					}
					if got := py.Dict(object).Keys(); !slices.Equal(got, want) {
						t.Errorf("components %v, want %v", got, want)
					}
					return
				}
				for _, item := range carriers {
					if !strings.Contains(result.stdout, "\n  "+item.name+" ["+item.kind+"]: ") {
						t.Errorf("text omitted %s [%s]: %s", item.name, item.kind, result.stdout)
					}
				}
			})
		}
	}
	if _, err := os.Lstat(home); err == nil {
		t.Error("preview created a missing HOME")
	}
}
