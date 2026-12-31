// Package setupnvim provisions and verifies the repo-managed Neovim config in an isolated XDG tree, as
// `installer/sync setup-nvim`.
package setupnvim

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
)

// Description is the command's description.
const Description = "Provision and verify the repo-managed Neovim config in an isolated XDG tree."

// InstallCommand installs the toolchain.
const InstallCommand = "installer/sync install --yes --components nvim"

// Tool is a toolchain entry: the executables any one of which provides it, and its minimum version.
type Tool struct {
	Name     string
	Commands []string
	Minimum  string
	Pattern  *regexp.Regexp
}

// Toolchain is the editor toolchain the nvim component installs.
var Toolchain = []Tool{
	{"neovim", []string{"nvim"}, "0.12.0", regexp.MustCompile(`NVIM v([0-9]+\.[0-9]+\.[0-9]+)`)},
	{"tree-sitter", []string{"tree-sitter"}, "0.26.1", regexp.MustCompile(`tree-sitter ([0-9]+\.[0-9]+\.[0-9]+)`)},
	{"c-compiler", []string{"cc", "clang", "gcc"}, "", nil},
	{"make", []string{"make"}, "", nil},
	{"unzip", []string{"unzip"}, "", nil},
	{"tar", []string{"tar"}, "", nil},
	{"curl", []string{"curl"}, "", nil},
}

func guarded(body string) string {
	return "local ok, err = xpcall(function() " + body + " end, debug.traceback); " +
		"if not ok then vim.api.nvim_err_writeln(tostring(err)); vim.cmd('cquit 1') end"
}

// BuildCommands is the headless nvim runs: Lazy sync, the tooling and treesitter sync, the health check and smoke,
// then the runtime smoke when given.
func BuildCommands(nvim, healthReport, runtimeSmoke string) [][]string {
	smoke := "assert(not vim.version.lt(vim.version(), {0, 12, 0}), 'Neovim 0.12+ required'); " +
		"require('loomatic'); " +
		"for _, name in ipairs({'Ide','IdeLazygit','IdeCodex','IdeToggleMinimap'}) do " +
		"assert(vim.fn.exists(':' .. name) == 2, name .. ' command missing') end"
	health := py.QuoteJSON(healthReport, false)
	commands := [][]string{
		{nvim, "--headless", "+lua " + guarded("vim.cmd('Lazy! sync')"), "+qall"},
		{nvim, "--headless", "+lua " + guarded("require('loomatic.tooling').sync(); require('loomatic.treesitter').sync()"),
			"+qall"},
		// Neovim 0.13 runs :checkhealth asynchronously; the buffer's filetype is set once its report is complete.
		{nvim, "--headless", "+lua " + guarded("vim.cmd('checkhealth loomatic'); "+
			"assert(vim.wait(60000, function() return vim.bo.filetype == 'checkhealth' end, 50), "+
			"'checkhealth did not finish'); "+
			"vim.cmd('write! ' .. vim.fn.fnameescape("+health+")); "+smoke), "+qall"},
	}
	if runtimeSmoke != "" {
		commands = append(commands, []string{nvim, "--headless",
			"+lua " + guarded("dofile("+py.QuoteJSON(runtimeSmoke, false)+")"), "+qall"})
	}
	return commands
}

// IsolatedEnvironment copies the config into root/config/nvim and returns the environment pointing every XDG
// directory and HOME into root.
func IsolatedEnvironment(root, configSource string, environ []string) ([]string, error) {
	configHome := filepath.Join(root, "config")
	for _, directory := range []string{configHome, filepath.Join(root, "home")} {
		if err := os.MkdirAll(directory, 0o777); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "runtime"), 0o700); err != nil {
		return nil, err
	}
	target := filepath.Join(configHome, "nvim")
	if _, err := os.Lstat(target); err == nil {
		return nil, &os.PathError{Op: "mkdir", Path: target, Err: os.ErrExist}
	}
	if err := bsync.CopyTree(configSource, target); err != nil {
		return nil, err
	}
	env := append([]string{}, environ...)
	// rustup's proxies (rust-analyzer, cargo) find their toolchains under the real HOME; keep those homes when the
	// environment names none, or the isolated HOME hides every toolchain and rust_analyzer never attaches.
	if realHome, ok := lookup(environ, "HOME"); ok && realHome != "" {
		for name, dir := range map[string]string{"RUSTUP_HOME": ".rustup", "CARGO_HOME": ".cargo"} {
			if _, set := lookup(environ, name); !set {
				env = append(env, name+"="+filepath.Join(realHome, dir))
			}
		}
	}
	return append(env, "HOME="+filepath.Join(root, "home"), "XDG_CONFIG_HOME="+configHome,
		"XDG_DATA_HOME="+filepath.Join(root, "data"), "XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_CACHE_HOME="+filepath.Join(root, "cache"), "XDG_RUNTIME_DIR="+filepath.Join(root, "runtime")), nil
}

// ToolProblem is what keeps a toolchain entry from being usable on PATH ("": it is).
func ToolProblem(tool Tool, path string) string {
	found := ""
	for _, command := range tool.Commands {
		if found = hconfig.LookPath(command, path); found != "" {
			break
		}
	}
	if found == "" {
		return tool.Name
	}
	if tool.Minimum == "" {
		return ""
	}
	failed := fmt.Sprintf("%s (its --version failed; needs %s+)", tool.Name, tool.Minimum)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, found, "--version").Output()
	if err != nil {
		return failed
	}
	match := tool.Pattern.FindStringSubmatch(string(output))
	if match == nil {
		return failed
	}
	if ok, _ := app.VersionAtLeast(match[1], tool.Minimum); !ok {
		return fmt.Sprintf("%s %s (needs %s+)", tool.Name, match[1], tool.Minimum)
	}
	return ""
}

// ValidateToolchain is the nvim executable, once every entry is on PATH at its minimum version.
func ValidateToolchain(path string) (string, error) {
	var missing []string
	for _, tool := range Toolchain {
		if problem := ToolProblem(tool, path); problem != "" {
			missing = append(missing, problem)
		}
	}
	if len(missing) > 0 {
		return "", runner.Errorf("Neovim toolchain is incomplete: %s. Run: %s (on Linux it names the distribution "+
			"packages to install with sudo; on macOS the C compiler is xcode-select --install)",
			strings.Join(missing, ", "), InstallCommand)
	}
	resolved := hconfig.LookPath("nvim", path)
	if resolved == "" {
		return "", runner.Errorf("Neovim passed the toolchain check but its executable could not be resolved")
	}
	return resolved, nil
}

// RunCommands prints and (unless dryRun) runs each command, stopping at the first failure.
func RunCommands(commands [][]string, env []string, dryRun bool, stdout, stderr io.Writer) error {
	for _, command := range commands {
		fmt.Fprintln(stdout, "[setup-nvim] $ "+runner.QuoteAll(command))
		if dryRun {
			continue
		}
		process := exec.Command(command[0], command[1:]...)
		process.Env, process.Stdout, process.Stderr = env, stdout, stderr
		if err := process.Run(); err != nil {
			code := 1
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			} else {
				return err
			}
			return runner.Errorf("Neovim setup command failed (%d): %s", code, py.Repr(stringsToAny(command[1:])))
		}
	}
	return nil
}

func stringsToAny(items []string) []any {
	out := []any{}
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

func resolve(path string) string {
	absolute, _ := filepath.Abs(path)
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		return resolved
	}
	return absolute
}

// Main is `installer/sync setup-nvim`.
func Main(argv []string, prog, root, home string, environ []string, stdout, stderr io.Writer) int {
	parser := cli.New(prog, Description)
	parser.Stdout, parser.Stderr = stdout, stderr
	var repoRoot, homeArg, xdgRoot string
	var live, dryRun bool
	repoOption := parser.String(&repoRoot, "", "--repo-root")
	homeOption := parser.String(&homeArg, "Home whose ~/.local/bin is searched first for the toolchain.", "--home")
	xdgOption := parser.String(&xdgRoot, "Keep the isolated XDG tree at this path instead of a temporary directory.",
		"--xdg-root")
	parser.Flag(&live, "Use the current XDG directories instead of an isolated copy.", "--live")
	parser.Flag(&dryRun, "Validate and print commands without running Neovim.", "--dry-run")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	if repoOption.Given() {
		root = repoRoot
	}
	if homeOption.Given() {
		home = homeArg
	}
	err := execute(resolve(root), resolve(home), xdgOption.Given(), xdgRoot, live, dryRun, environ, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prog, py.OSErrorText(err))
		return 1
	}
	return 0
}

func execute(root, home string, xdgGiven bool, xdgRoot string, live, dryRun bool, environ []string,
	stdout, stderr io.Writer) error {
	path := ""
	for _, entry := range environ {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			path = value
		}
	}
	path = filepath.Join(home, ".local/bin") + string(os.PathListSeparator) + path
	environ = append(append([]string{}, environ...), "PATH="+path)
	nvim, err := ValidateToolchain(path)
	if err != nil {
		return err
	}
	configSource := filepath.Join(root, "dotfiles/nvim/.config/nvim")
	if info, err := os.Stat(configSource); err != nil || !info.IsDir() {
		return runner.Errorf("Neovim config source is missing: %s", configSource)
	}
	smoke := filepath.Join(root, "tests/dotfiles/nvim_runtime_smoke.lua")
	if live {
		if xdgGiven {
			return runner.Errorf("--live and --xdg-root are mutually exclusive")
		}
		return RunCommands(BuildCommands(nvim, filepath.Join(os.TempDir(), "loomatic-nvim-health.txt"), smoke),
			environ, dryRun, stdout, stderr)
	}
	runIsolated := func(directory string) error {
		if info, err := os.Stat(directory); err == nil {
			entries, err := os.ReadDir(directory)
			if err != nil {
				return err
			}
			if !info.IsDir() || len(entries) > 0 {
				return runner.Errorf("Refusing to reuse non-empty isolated XDG root: %s", directory)
			}
		} else if err := os.MkdirAll(directory, 0o777); err != nil {
			return err
		}
		env, err := IsolatedEnvironment(directory, configSource, environ)
		if err != nil {
			return err
		}
		return RunCommands(BuildCommands(nvim, filepath.Join(directory, "loomatic-health.txt"), smoke), env, dryRun,
			stdout, stderr)
	}
	if xdgGiven {
		return runIsolated(resolve(xdgRoot))
	}
	tempParent := ""
	if runtime.GOOS == "darwin" {
		// postgres-language-server puts its Unix socket under HOME/Library/Caches. macOS's long per-user
		// TMPDIR makes that exceed SUN_LEN (104). A short, private root keeps HOME isolated and the socket usable.
		tempParent = "/tmp"
	}
	directory, err := os.MkdirTemp(tempParent, "lnvim-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	return runIsolated(directory)
}

// lookup is the last value of name in environ (as the kernel's getenv sees a repeated entry).
func lookup(environ []string, name string) (string, bool) {
	value, found := "", false
	for _, entry := range environ {
		if key, v, ok := strings.Cut(entry, "="); ok && key == name {
			value, found = v, true
		}
	}
	return value, found
}
