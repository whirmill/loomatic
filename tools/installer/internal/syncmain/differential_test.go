package syncmain

// A black-box differential check against the Python installer (installer/sync.py of the fixture repository): the same
// command lines, each side on a temporary home of its own, must give the same exit code, stdout and stderr, and the
// installs the same home (paths, kinds, modes, file digests, link targets), once the temporary roots are normalized
// and the deliberate differences masked (listed in maskDeliberate). It skips without a Python 3.11+
// (LOOMATIC_SYNC_PYTHON names one) or without the Python installer in the fixture tree, and reports how many
// invocations were identical.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// diffPython is the interpreter the Python installer runs on, resolved, or "".
func diffPython() string {
	if named := os.Getenv("LOOMATIC_SYNC_PYTHON"); named != "" {
		return named
	}
	dirs := append(filepath.SplitList(os.Getenv("PATH")), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin")
	for _, dir := range dirs {
		if resolved, err := filepath.EvalSymlinks(filepath.Join(dir, "python3")); err == nil && filepath.IsAbs(dir) &&
			hconfig.PythonAtLeast(resolved, hconfig.MinPython) {
			return resolved
		}
	}
	return ""
}

type diffSide struct {
	root, home string
}

func newDiffSide(t *testing.T, name string) diffSide {
	t.Helper()
	raw, err := os.MkdirTemp("", "diff-"+name+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	side := diffSide{root: root, home: filepath.Join(root, "home")}
	if err := os.MkdirAll(side.home, 0o755); err != nil {
		t.Fatal(err)
	}
	return side
}

func (s diffSide) env(python string) []string {
	return []string{"HOME=" + s.home, "PATH=" + gokit.SystemPath(filepath.Dir(python)), "LOOMATIC_REX_AGENT_SETUP=0",
		"LOOMATIC_HERDR_AGENT_SETUP=0", "PYTHONDONTWRITEBYTECODE=1", "LANG=C.UTF-8"}
}

func (s diffSide) args(args []string) []string {
	out := make([]string, len(args))
	for index, arg := range args {
		out[index] = strings.ReplaceAll(arg, "{home}", s.home)
	}
	return out
}

var (
	pythonVersionJSON = regexp.MustCompile(`"python": "[^"]*"`)
	timestamp         = regexp.MustCompile(`\d{8}-\d{6}(-\d+)?`)
	temporaryName     = regexp.MustCompile(`(/tmp/[a-z-]+-)[A-Za-z0-9_]+`)
	isoTime           = regexp.MustCompile(`"time": "\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d[^"]*"`)
)

// maskDeliberate masks the deliberate differences: the version doctor reports (the Python's own interpreter there,
// the first Python 3.11+ on PATH here) and the interpreter the hooks' link names (likewise).
func maskDeliberate(text string) string {
	text = pythonVersionJSON.ReplaceAllString(text, `"python": "<python>"`)
	text = isoTime.ReplaceAllString(text, `"time": "<time>"`)
	return timestamp.ReplaceAllString(text, "<timestamp>")
}

// readinessLine is a line deciding a component's Go readiness (app.GoReady): a go-only component's "not synced" line
// or another's "its Go commands <list> not built" one (#308). The Python decides it before the install lock for every
// configuration-only run; the Go installer inside the lock, after the preflight (#311): deliberately later in the
// output.
var readinessLine = regexp.MustCompile(`(its Go commands|they) build with the pinned Go|the Go modules go\.sum pins are ` +
	`not all in the module cache|(its Go commands|they) wait on the pending packages`)

// readinessFirst moves the readiness lines first, in their order, on both sides: only their place differs.
func readinessFirst(text string) string {
	var first, rest []string
	for _, line := range strings.SplitAfter(text, "\n") {
		if readinessLine.MatchString(line) {
			first = append(first, line)
		} else {
			rest = append(rest, line)
		}
	}
	return strings.Join(append(first, rest...), "")
}

// normalize replaces the side's temporary root and the random part of a temporary name (tempfile's, os.MkdirTemp's).
func (s diffSide) normalize(text, python string) string {
	text = strings.ReplaceAll(text, s.root, "<ROOT>")
	text = temporaryName.ReplaceAllString(text, "${1}<tmp>")
	return readinessFirst(maskDeliberate(text))
}

// tree is the home's entries: path, kind, mode, and a file's digest or a link's target.
func (s diffSide) tree(t *testing.T, python string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(s.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == s.home {
			return nil
		}
		relative, _ := filepath.Rel(s.home, path)
		info, _ := os.Lstat(path)
		line := maskDeliberate(relative) + " " + info.Mode().String()
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			if relative == hconfig.HookPython {
				target = "<python>" // the deliberate difference: each side's interpreter
			}
			line += " -> " + s.normalize(target, python)
		case info.Mode().IsRegular():
			data, _ := os.ReadFile(path)
			if strings.HasSuffix(relative, ".json") || strings.HasSuffix(relative, ".toml") || bytes.HasPrefix(data, []byte("#!")) {
				data = []byte(s.normalize(string(data), python))
			}
			if filepath.Base(relative) == ".loomatic-managed.json" {
				data = []byte(s.checkedLauncherDigest(t, filepath.Dir(relative), string(data)))
			}
			if strings.HasSuffix(relative, ".json") && len(data) < 4096 {
				line += " " + strings.ReplaceAll(string(data), "\n", "\\n") // shown whole: a difference names its field
				break
			}
			sum := sha256.Sum256(data)
			line += " " + hex.EncodeToString(sum[:8])
		}
		out = append(out, line)
		return nil
	})
	sort.Strings(out)
	return out
}

var launcherDigest = regexp.MustCompile(`"launcher": "([0-9a-f]{64})"`)

// checkedLauncherDigest checks a GPU kit's managed-files record names its launcher (~/.local/bin/<kit>, whose #! line
// names this side's home) by that file's digest, then masks it: the one digest that differs by the home.
func (s diffSide) checkedLauncherDigest(t *testing.T, kitDirectory, text string) string {
	t.Helper()
	match := launcherDigest.FindStringSubmatch(text)
	if match == nil {
		return text
	}
	data, err := os.ReadFile(filepath.Join(s.home, ".local/bin", filepath.Base(kitDirectory)))
	sum := sha256.Sum256(data)
	if err != nil || hex.EncodeToString(sum[:]) != match[1] {
		t.Errorf("%s: the launcher's recorded digest is not its file's (%v)", kitDirectory, err)
	}
	return launcherDigest.ReplaceAllString(text, `"launcher": "<digest>"`)
}

// recordPath is the install record, relative to the home.
const recordPath = ".local/state/loomatic/installed.json"

// pythonEraGPUKit is a vast-llm kit of the Python era: its record, marker, receipt (naming a launcher since edited by
// hand), its lib/gpu.py helper and its pi-gpu package.
var pythonEraGPUKit = map[string]string{recordPath: `{"format": 1, "components": ["vast-llm"]}`,
	".local/state/loomatic/vast-llm.installed":     "vast-llm installed by loomatic bootstrap\n",
	".local/share/vast-llm/.loomatic-managed.json": `{"files": {"code/vast-llm": "` + strings.Repeat("0", 64) + `"}}`,
	".local/share/vast-llm/vast-llm":               "#!/usr/bin/env bash\n# edited by hand\n",
	".local/share/vast-llm/lib/gpu.py":             "# the former helper\n",
	".pi/agent/packages/pi-gpu/index.ts":           "// the Python-era pi-gpu index.ts\n",
	".pi/agent/packages/pi-gpu/package.json":       "{}\n"}

// muxEraHome is a home the mux component of the Python era installed: its launchers, its library, its configuration and
// a job's state (#310).
var muxEraHome = map[string]string{recordPath: `{"format": 1, "components": ["mux", "git"]}`,
	".local/bin/lane":                                   "#!/usr/bin/env python3\n# the former lane\n",
	".local/bin/mux-job":                                "#!/usr/bin/env python3\n# the former mux-job\n",
	".local/bin/mux":                                    "#!/usr/bin/env python3\n# the former mux\n",
	".local/bin/git-ff-default":                         "#!/usr/bin/env python3\n# the former git-ff-default\n",
	".local/bin/herdr-job":                              "#!/usr/bin/env python3\n# the former herdr-job\n",
	".local/lib/mux/mux_shared.py":                      "# the former library\n",
	".config/mux/config.toml":                           "backend = \"rex\"\n",
	".config/mux/notify.toml":                           "# the former notifier configuration\n",
	".local/state/mux-job/rex/a.json":                   "{}\n",
	".local/share/herdr/plugins/laneguard/laneguard.py": "# the former plugin script\n"}

// muxEraHerdrPlugins are a mux-era home's Herdr plugins: each manifest running its Python script (#310).
var muxEraHerdrPlugins = map[string]string{recordPath: `{"format": 1, "components": ["herdr"]}`,
	".local/state/loomatic/herdr.installed":                  "herdr installed by loomatic bootstrap\n",
	".local/share/herdr/plugins/autoname/herdr-plugin.toml":  "[[events]]\ncommand = \"python3 autoname.py\"\n",
	".local/share/herdr/plugins/autoname/autoname.py":        "# the former autoname\n",
	".local/share/herdr/plugins/laneguard/herdr-plugin.toml": "[[events]]\ncommand = \"python3 laneguard.py\"\n",
	".local/share/herdr/plugins/laneguard/laneguard.py":      "# the former laneguard\n"}

type diffCase struct {
	code int
	args []string
	// seed is written into each side's home first (relative path -> content); twice runs the invocation once before
	// the compared run, in the same home (a repeat install).
	seed  map[string]string
	twice bool
}

type diffRun struct {
	code           int
	stdout, stderr string
	tree           []string
}

func runPythonSync(t *testing.T, python, repo string, side diffSide, args []string) syncResult {
	t.Helper()
	command := exec.Command(python, append([]string{filepath.Join(repo, "installer/sync.py")}, side.args(args)...)...)
	command.Env, command.Dir = side.env(python), side.root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return syncResult{code, stdout.String(), stderr.String()}
}

func TestDifferentialAgainstThePythonInstaller(t *testing.T) {
	if testing.Short() {
		t.Skip("the differential check runs about 150 invocations on each side")
	}
	python := diffPython()
	if python == "" {
		t.Skip("no Python 3.11+ for the Python installer")
	}
	repo := fixtureRepo(t)
	if _, err := os.Stat(filepath.Join(repo, "installer/sync.py")); err != nil {
		t.Skip("the fixture tree has no Python installer")
	}
	// Each case names the exit both sides must give, so an invocation that fails on both (a mistyped flag, a
	// refusal) can never count as parity of the behavior it names.
	cases := []diffCase{
		{code: 0, args: []string{"--help"}}, {code: 0, args: []string{"install", "--help"}}, {code: 0, args: []string{"doctor", "--help"}},
		{code: 0, args: []string{"preview", "--help"}}, {code: 0, args: []string{"list", "--help"}},
		{code: 2, args: []string{"nope"}}, {code: 2, args: []string{"install", "--bogus"}}, {code: 2, args: []string{"list", "--json"}},
		// Bare: the install's default selection, refused here (the test home has no Homebrew).
		{code: 1, args: []string{}}, {code: 0, args: []string{"list"}}, {code: 0, args: []string{"list", "--format", "json"}},
		{code: 0, args: []string{"list", "--kind", "components", "--format", "json"}},
		{code: 0, args: []string{"preview", "--components", "git,zsh"}}, {code: 1, args: []string{"preview", "--components", "nope"}},
		{code: 0, args: []string{"preview", "--format", "json", "--components", "claude"}},
		{code: 0, args: []string{"doctor", "--home", "{home}", "--components", "git", "--format", "json"}},
		{code: 0, args: []string{"install", "--yes", "--dry-run", "--home", "{home}", "--components", "ssh,git"}},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "ssh,git,zsh"}},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "claude"}},
		{code: 1, args: []string{"install", "--yes", "--home", "{home}", "--components", "no-such-component"}},
		{code: 0, args: []string{"render-contracts"}}, {code: 0, args: []string{"render-contracts", "--print", "claude"}},
		{code: 0, args: []string{"install", "--yes", "--dry-run", "--profile", "access-only", "--home", "{home}"}},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--profile", "access-only", "--home", "{home}"}},
		{code: 0, args: []string{"install", "--yes", "--dry-run", "--mux-backend", "rex", "--home", "{home}", "--components", "git"}},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--mux-backend", "herdr", "--home", "{home}", "--components", "git"}},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--overlay", "none", "--home", "{home}", "--components", "git"}},
		{code: 1, args: []string{"install", "--yes", "--skip-dependency-install", "--overlay-machine", "m", "--home", "{home}", "--components", "git"}},
		// A conflicting unmanaged file: seeded into ~/.gitconfig.local, backed up, replaced.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "git,zsh"},
			seed: map[string]string{".gitconfig": "[user]\n\tname = Someone\n", ".zshrc": "export UNMANAGED=1\n"}},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "ssh,git,zsh,claude"},
			twice: true},
		// #308: without the pinned Go, a component's Go commands are skipped and its optional skill stays off in either
		// order, recorded under go_skipped, and on a later run that still cannot build them.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "claude,browser-debug"},
			twice: true},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "browser-debug,claude"}},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "claude"},
			seed: map[string]string{recordPath: `{"format": 1, "components": ["browser-debug", "claude"], "go_skipped": ["browser-debug"]}`,
				".local/state/loomatic/browser-debug.installed": "browser-debug installed by loomatic bootstrap\n"}},
		// A go_skipped entry of a component neither recorded nor marked any more is dropped.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "git"},
			seed: map[string]string{recordPath: `{"format": 1, "components": ["git"], "go_skipped": ["browser-debug"]}`}},
		// The doctor checks every kind's go sync roots (a dependencies and a custom kind's).
		{code: 0, args: []string{"doctor", "--home", "{home}", "--components", "agent-shell,browser-debug,worktrunk", "--format", "json"}},
		// #307: the git component's forge-task, a go sync root beside its files: skipped without the pinned Go (a former
		// file kept, the component recorded and go_skipped), twice; the dry run's build plan; its doctor and preview.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "git"},
			seed: map[string]string{".local/bin/forge-task": "#!/bin/sh\n# a former forge-task\n"}, twice: true},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "git,claude"},
			seed: map[string]string{recordPath: `{"format": 1, "components": ["git"], "go_skipped": ["git"]}`}},
		{code: 0, args: []string{"install", "--yes", "--dry-run", "--home", "{home}", "--components", "git"}},
		{code: 0, args: []string{"doctor", "--home", "{home}", "--components", "git", "--format", "text"}},
		{code: 0, args: []string{"preview", "--components", "git"}},
		// #306: the engram-memory component's Go commands (agent-memory, pi-memory, agent-memory-hook), go sync roots
		// of a custom kind: skipped without the pinned Go (the former launchers kept, the skill and hooks synced, the
		// component recorded and go_skipped), twice; an earlier sync's Python hook lines (on the recorded interpreter
		// and on a bare python3) replaced by the Go hook's, beside a local hook; with Antigravity's group; the doctor.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "engram-memory"},
			seed: map[string]string{".local/bin/agent-memory": "#!/bin/sh\n# the former agent-memory\n",
				".local/bin/pi-memory": "#!/bin/sh\n# the former pi-memory\n"}, twice: true},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "engram-memory"},
			seed: map[string]string{
				".claude/settings.json": `{"hooks": {"SessionStart": [{"matcher": "^(startup|resume|clear|compact)$", ` +
					`"hooks": [{"type": "command", "command": "[ -f '{home}/.local/lib/loomatic/python3' ] && [ -x ` +
					`'{home}/.local/lib/loomatic/python3' ] || { exit 2; }; '{home}/.local/lib/loomatic/python3' ` +
					`'{home}/.local/share/agent-memory/agent-memory-hook' claude", "timeout": 30}]}, {"hooks": [{"type": ` +
					`"command", "command": "local-hook"}]}], "PostCompact": [{"hooks": [{"type": "command", "command": ` +
					`"python3 '{home}/.local/share/agent-memory/agent-memory-hook' claude", "timeout": 30}]}]}}`,
				".codex/hooks.json": `{"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "python3 ` +
					`'{home}/.local/share/agent-memory/agent-memory-hook' codex", "timeout": 30}]}]}}`}},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "engram-memory,antigravity"}},
		// A home of the Python era (its record names engram-memory, the former hook is there): without the pinned Go,
		// its lines running the Python hook (Claude's, Antigravity's group) stay as they are; Codex's, without one, gets
		// the Go line. Twice.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "engram-memory,antigravity"},
			seed: map[string]string{
				recordPath: `{"format": 1, "components": ["engram-memory"]}`,
				".local/share/agent-memory/agent-memory-hook": "#!/usr/bin/env python3\n# the former hook\n",
				".claude/settings.json": `{"hooks": {"SessionStart": [{"matcher": "^(startup|resume|clear|compact)$", ` +
					`"hooks": [{"type": "command", "command": "'{home}/.local/lib/loomatic/python3' ` +
					`'{home}/.local/share/agent-memory/agent-memory-hook' claude", "timeout": 30}]}]}}`,
				".codex/hooks.json": `{"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "local-hook"}]}]}}`,
				".gemini/config/hooks.json": `{"loomatic-engram": {"SessionStart": [{"type": "command", "command": ` +
					`"python3 '{home}/.local/share/agent-memory/agent-memory-hook' antigravity", "timeout": 30}]}}`},
			twice: true},
		{code: 0, args: []string{"doctor", "--home", "{home}", "--components", "engram-memory", "--format", "text"}},
		// #309: a GPU kit is stopped whole without the pinned Go (its plan renders the Pi models with its gpu-provider):
		// a Python-era kit (record, marker, receipt and a helper) stays as it is and recorded, twice; a former colab-qwen
		// kit's directories are not moved; the doctor checks a kit without its Go commands; a dry run names the builds and the Pi models.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "vast-llm"},
			seed: map[string]string{recordPath: `{"format": 1, "components": ["vast-llm"]}`,
				".local/state/loomatic/vast-llm.installed":     "vast-llm installed by loomatic bootstrap\n",
				".local/share/vast-llm/.loomatic-managed.json": `{"files": {}}`,
				".local/share/vast-llm/lib/vast_profiles.py":   "# the former helper\n"}, twice: true},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "colab-llm"},
			seed: map[string]string{".local/state/colab-qwen/ssh/id_ed25519": "not-a-key-test-fixture",
				".local/share/colab-qwen/colab-qwen": "#!/bin/sh\n"}},
		{code: 0, args: []string{"doctor", "--home", "{home}", "--components", "vast-llm,azure-llm,colab-llm", "--format", "text"}},
		{code: 0, args: []string{"install", "--yes", "--dry-run", "--home", "{home}", "--components", "azure-llm,vast-llm"}},
		// PR #326 review #2 and #3: beside a Python-era kit (its lib/gpu.py, a launcher edited by hand) without the
		// pinned Go, Pi keeps the kit's pi-gpu package and the preflight leaves the stopped kit alone; Pi alone too.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "pi,vast-llm"},
			seed: pythonEraGPUKit, twice: true},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "pi"},
			seed: pythonEraGPUKit},
		// #310: the mux component's one loomux binary and the command names linked to it (go sync root links), the git
		// and herdr components' names of it. Without the pinned Go nothing is built or linked: a mux-era home (its
		// Python launchers, its ~/.local/lib/mux, its ~/.config/mux files) keeps them, never a dangling link, twice;
		// with Herdr, its plugins' manifests; the doctor and the dry run's build plan; a backend set beside the
		// former config file writes the loomux one.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "mux"},
			seed: muxEraHome, twice: true},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "mux,git,herdr"},
			seed: muxEraHome},
		{code: 0, args: []string{"doctor", "--home", "{home}", "--components", "mux,git,herdr", "--format", "text"},
			seed: muxEraHome},
		{code: 0, args: []string{"install", "--yes", "--dry-run", "--home", "{home}", "--components", "mux,git,herdr"}},
		// Herdr's plugins on a mux-era home without the pinned Go (runs_go): their Python scripts and manifests stay,
		// twice.
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "herdr"},
			seed: muxEraHerdrPlugins, twice: true},
		{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--mux-backend", "rex", "--home", "{home}",
			"--components", "git"}, seed: map[string]string{".config/mux/config.toml": "backend = \"herdr\"\n"}},
	}
	// Every component: its preview, its explicit install's plan, and its configuration-only install.
	data, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range py.Dict(data.Value("components")).Keys() {
		cases = append(cases, diffCase{code: 0, args: []string{"preview", "--format", "json", "--components", name}},
			diffCase{code: 0, args: []string{"install", "--yes", "--dry-run", "--home", "{home}", "--components", name}},
			diffCase{code: 0, args: []string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", name}})
	}
	identical := 0
	for _, c := range cases {
		args := c.args
		pySide, goSide := newDiffSide(t, "py"), newDiffSide(t, "go")
		for _, side := range []diffSide{pySide, goSide} {
			for relative, content := range c.seed {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(side.home, relative)), 0o755); err != nil {
					t.Fatal(err)
				}
				// A seed naming {home} gets the side's own (a hook line holds the home's absolute paths).
				content = strings.ReplaceAll(content, "{home}", side.home)
				if err := os.WriteFile(filepath.Join(side.home, relative), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		if c.twice {
			first, second := runPythonSync(t, python, repo, pySide, args), runSync(t, repo, goSide.env(python), goSide.args(args)...)
			if first.code != c.code || second.code != c.code {
				t.Errorf("%q: first run exit %d (Python), %d (Go), want %d", strings.Join(args, " "), first.code, second.code, c.code)
			}
		}
		pyResult := runPythonSync(t, python, repo, pySide, args)
		goResult := runSync(t, repo, goSide.env(python), goSide.args(args)...)
		pyRun := diffRun{pyResult.code, pySide.normalize(pyResult.stdout, python), pySide.normalize(pyResult.stderr, python), pySide.tree(t, python)}
		goRun := diffRun{goResult.code, goSide.normalize(goResult.stdout, python), goSide.normalize(goResult.stderr, python), goSide.tree(t, python)}
		label := strings.Join(args, " ")
		same := true
		if pyRun.code != c.code {
			t.Errorf("%q: Python exit %d, want %d (the case does not exercise what it names)\n%s", label, pyRun.code, c.code,
				pyRun.stderr)
			same = false
		}
		if pyRun.code != goRun.code {
			t.Errorf("%q: exit %d (Python) != %d (Go)", label, pyRun.code, goRun.code)
			same = false
		}
		for _, part := range []struct{ name, py, go_ string }{{"stdout", pyRun.stdout, goRun.stdout}, {"stderr", pyRun.stderr, goRun.stderr},
			{"home", strings.Join(pyRun.tree, "\n"), strings.Join(goRun.tree, "\n")}} {
			if part.py != part.go_ {
				t.Errorf("%q: %s differs:\n%s", label, part.name, firstDifference(part.py, part.go_))
				same = false
			}
		}
		if same {
			identical++
		}
	}
	t.Logf("%d of %d invocations identical", identical, len(cases))
}

// firstDifference is the first differing line of two texts, with its neighbours.
func firstDifference(a, b string) string {
	left, right := strings.Split(a, "\n"), strings.Split(b, "\n")
	for index := 0; index < max(len(left), len(right)); index++ {
		var l, r string
		if index < len(left) {
			l = left[index]
		}
		if index < len(right) {
			r = right[index]
		}
		if l != r {
			// A long line: from a little before its first differing character.
			at := 0
			for at < min(len(l), len(r)) && l[at] == r[at] {
				at++
			}
			from := max(0, at-80)
			return fmt.Sprintf("line %d, from byte %d\n  Python: %q\n  Go:     %q", index+1, from, l[min(from, len(l)):min(len(l), from+240)],
				r[min(from, len(r)):min(len(r), from+240)])
		}
	}
	return "(same lines)"
}
