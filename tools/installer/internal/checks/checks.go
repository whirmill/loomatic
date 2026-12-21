// Package checks is the installed-runtime probes (the Go port of installer/checks' former Python probes, #311). Each
// keeps its former script's name (check_claude_runtime.py, ...) as its probe name, which `installer/sync check NAME`
// runs and verify reports; no probe runs a Python.
package checks

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// Deps is what a probe reads from its process.
type Deps struct {
	Root           string // the checkout
	Stdout, Stderr io.Writer
	Environ        []string // nil: os.Environ()
	GOOS           string   // "": runtime.GOOS
}

func (d Deps) environ() []string {
	if d.Environ == nil {
		return os.Environ()
	}
	return d.Environ
}

func (d Deps) getenv(name string) (string, bool) {
	environ := d.environ()
	for index := len(environ) - 1; index >= 0; index-- {
		if value, ok := strings.CutPrefix(environ[index], name+"="); ok {
			return value, true
		}
	}
	return "", false
}

func (d Deps) goos() string {
	if d.GOOS == "" {
		return runtime.GOOS
	}
	return d.GOOS
}

// home is $HOME, else the account's.
func (d Deps) home() string {
	if home, _ := d.getenv("HOME"); home != "" {
		return home
	}
	home, _ := os.UserHomeDir()
	return home
}

// which is shutil.which in the probe's PATH.
func (d Deps) which(name string) string {
	path, _ := d.getenv("PATH")
	for _, directory := range filepath.SplitList(path) {
		if directory == "" {
			directory = "."
		}
		candidate := filepath.Join(directory, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

// Probes is the Go probes by script name.
var Probes = map[string]func(argv []string, deps Deps) int{
	"check_claude_auth.py":         ClaudeAuth,
	"check_pi_credentials.py":      PiCredentials,
	"check_claude_runtime.py":      ClaudeRuntime,
	"check_rex_runtime.py":         RexRuntime,
	"check_worktrunk_runtime.py":   WorktrunkRuntime,
	"check_antigravity_runtime.py": AntigravityRuntime,
	"check_agent_shell_tools.py":   AgentShellTools,
	"check_provider_smoke.py":      ProviderSmoke,
	"check_herdr_runtime.py":       HerdrRuntime,
	"check_browser_runtime.py":     BrowserRuntime,
	"check_codex_agents.py":        CodexAgents,
	"check_codex_plugins.py":       CodexPlugins,
	"check_codex_skills.py":        CodexSkills,
	"check_stale_paths":            StalePaths,
}

// Names is the Go probes' names, sorted.
func Names() []string {
	var names []string
	for name := range Probes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// result is a finished command (subprocess.run with capture_output).
type result struct {
	Code           int
	Stdout, Stderr string
	TimedOut       bool
	Err            error // it could not start
}

// outputWait is how long run waits for a timed-out command's output to close once it is killed: a descendant still
// holding it (a helper the command started) never keeps the probe waiting past it.
var outputWait = 5 * time.Second

// run runs a command with a timeout, stdin from /dev/null.
func run(argv []string, env []string, dir string, timeout time.Duration) result {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Env, command.Dir = env, dir
	command.WaitDelay = outputWait
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	out := result{Stdout: stdout.String(), Stderr: stderr.String()}
	if ctx.Err() == context.DeadlineExceeded {
		out.TimedOut = true
		return out
	}
	if exit, ok := err.(*exec.ExitError); ok {
		out.Code = exit.ExitCode()
	} else if err != nil {
		out.Err = err
	}
	return out
}

// misePin is key's version in repo's installer/mise.toml (a plain entry, or a table's version).
func misePin(repo, key string) (string, error) {
	data, err := os.ReadFile(filepath.Join(repo, "installer/mise.toml"))
	if err != nil {
		return "", err
	}
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		return "", err
	}
	entry := py.Dict(table.Value("tools")).Value(key)
	if object, ok := entry.(*py.Object); ok {
		return py.Str(object.Value("version")), nil
	}
	return py.Str(entry), nil
}

// wholeFlag reports flag appears in text not preceded or followed by a word character or "-"
// (`(?<![\w-])flag(?![\w-])`).
func wholeFlag(text, flag string) bool {
	word := func(r byte) bool {
		return r == '_' || r == '-' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
	}
	for start := 0; ; {
		index := strings.Index(text[start:], flag)
		if index < 0 {
			return false
		}
		index += start
		end := index + len(flag)
		if (index == 0 || !word(text[index-1])) && (end == len(text) || !word(text[end])) {
			return true
		}
		start = index + 1
	}
}

func truncate(text string, n int) string {
	runes := []rune(text)
	if len(runes) > n {
		return string(runes[:n])
	}
	return text
}

var versionRegex = regexp.MustCompile(`([0-9]+\.[0-9]+\.[0-9]+)`)
