package app

// Node from installer/mise.toml and the managed shims that run npm: tools on it (the Python's bootstrap_app/npm.py):
// every consumer runs mise's Node by its resolved path, never the node on PATH.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// NodeShim is an npm: key's managed shim: its kind and exports (in order).
type NodeShim struct {
	Kind    string
	Exports [][2]string
}

// NodeShims are the npm: keys whose executables are managed shims onto mise's Node.
var NodeShims = map[string]NodeShim{
	"npm:@earendil-works/pi-coding-agent": {"Pi", [][2]string{{"PI_SKIP_VERSION_CHECK", "1"}}},
	"npm:@playwright/cli":                 {"browser", nil},
}

var (
	RetiredNodePaths = []string{".nvm", ".local/lib/node_modules/@earendil-works/pi-coding-agent",
		".local/lib/node_modules/@playwright/cli"}
	// RetiredNodeCommands: the ~/.local/bin commands that ran on a former copy, each with its component.
	RetiredNodeCommands = [][2]string{{"pi", "pi"}, {"playwright-cli", "browser-debug"}}
)

// RunsOnRetiredNode reports a ~/.local/bin target running on a former nvm or npm --prefix ~/.local copy.
func (a *App) RunsOnRetiredNode(target string) bool {
	var roots []string
	for _, relative := range RetiredNodePaths {
		roots = append(roots, filepath.Join(a.Home, relative))
	}
	if isLink(target) {
		resolved := skills.Resolve(target)
		for _, root := range roots {
			if IsRelativeTo(resolved, skills.Resolve(root)) {
				return true
			}
		}
		return false
	}
	if !isFile(target) {
		return false
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return false
	}
	text := string(data)
	for _, root := range roots {
		if strings.Contains(text, root) || strings.Contains(text, skills.Resolve(root)) {
			return true
		}
	}
	return false
}

// RetiredNodeUsers is the ~/.local/bin commands that still run on a former nvm or npm copy.
func (a *App) RetiredNodeUsers() []string {
	var out []string
	for _, pair := range RetiredNodeCommands {
		if a.RunsOnRetiredNode(filepath.Join(a.Home, ".local/bin", pair[0])) {
			out = append(out, pair[0])
		}
	}
	return out
}

// MiseNode is the node installer/mise.toml pins, under mise's installs in env (nil: this run's).
func (a *App) MiseNode(env *py.Object) (string, error) {
	version := py.Str(py.GetOr(a.miseOptions(pkglists.Node), "version", ""))
	if version == "" {
		return "", runner.Errorf("%s pins no %s", pkglists.MiseConfig, pkglists.Node)
	}
	if env == nil {
		env = a.MiseDataEnv()
	}
	return filepath.Join(a.MiseInstalls(env), pkglists.Node, version, "bin/node"), nil
}

// NodePathEnv is PATH with node's bin directory first.
func (a *App) NodePathEnv(node string) string {
	return filepath.Dir(node) + string(os.PathListSeparator) + a.Getenv("PATH")
}

// WriteNodeShims writes a managed shim in ~/.local/bin for each executable of npm: key.
func (a *App) WriteNodeShims(mise, key string, env *py.Object, cwd string) error {
	shim := NodeShims[key]
	pkg := strings.TrimPrefix(key, "npm:")
	node, err := a.MiseNode(env)
	if err != nil {
		return err
	}
	bin := filepath.Join(a.Home, ".local/bin")
	if a.Runner.DryRun {
		a.Runner.Logf("Would write the managed %s shims of %s into %s, running mise's node %s", shim.Kind, key, bin,
			node)
		return nil
	}
	if !isFile(node) {
		return runner.Errorf("mise installed %s but its node is not at %s", key, node)
	}
	result, err := a.Runner.Run([]string{mise, "where", key}, runner.Options{Cwd: cwd, Env: entries(env),
		Capture: true})
	if err != nil {
		return err
	}
	root := strings.TrimSpace(result.Stdout)
	manifestPath := filepath.Join(root, "node_modules", pkg, "package.json")
	data, err := os.ReadFile(manifestPath)
	var declared any
	if err == nil {
		var value any
		if value, err = py.Loads(string(data)); err == nil {
			declared = py.Get(value, "bin")
		}
	}
	if err != nil {
		return runner.Errorf("mise installed %s but %s is unreadable: %s", key, manifestPath, py.OSErrorText(err))
	}
	bins := py.NewObject()
	if text, ok := declared.(string); ok {
		bins.Set(pkg[strings.LastIndex(pkg, "/")+1:], text)
	} else if object, ok := py.AsDict(declared); ok {
		bins = object
	}
	if bins.Len() == 0 {
		return runner.Errorf("%s declares no executable to shim", manifestPath)
	}
	names := bins.Keys()
	sort.Strings(names)
	var written, current []string
	for _, name := range names {
		cli := skills.Resolve(filepath.Join(filepath.Dir(manifestPath), py.Str(bins.Value(name))))
		if !isFile(cli) {
			return runner.Errorf("%s's %s is missing: %s", key, name, cli)
		}
		changed, err := a.WriteNodeShim(shim.Kind, name, node, cli, shim.Exports, a.MiseInstalls(env))
		if err != nil {
			return err
		}
		if changed {
			written = append(written, name)
		} else {
			current = append(current, name)
		}
	}
	where := fmt.Sprintf("in %s (node %s)", bin, node)
	if len(written) > 0 {
		a.Runner.Logf("%s: wrote the managed shims %s %s", key, strings.Join(written, ", "), where)
	}
	if len(current) > 0 {
		a.Runner.Logf("%s: the managed shims %s are current %s", key, strings.Join(current, ", "), where)
	}
	return nil
}

// WriteNodeShim writes ~/.local/bin/<name>: `exec <node> <cli> "$@"` after exports; whether it wrote it.
func (a *App) WriteNodeShim(kind, name, node, cli string, exports [][2]string, installs string) (bool, error) {
	target := filepath.Join(a.Home, ".local/bin", name)
	body := paths.ShimHeader(kind)
	for _, pair := range exports {
		body += "export " + pair[0] + "=" + runner.Quote(pair[1]) + "\n"
	}
	body += "exec " + runner.Quote(node) + " " + runner.Quote(cli) + " \"$@\"\n"
	if a.RunsOnRetiredNode(target) {
		a.RetiredNodeMoved = append(a.RetiredNodeMoved, name)
	}
	if isLink(target) {
		if LiesUnder(target, installs) {
			if err := os.Remove(target); err != nil {
				return false, err
			}
		} else if err := a.BackupPath(target, false); err != nil {
			return false, err
		}
	} else if exists(target) {
		data, err := os.ReadFile(target)
		text := ""
		if err == nil {
			text = string(data)
		}
		if text == body {
			return false, nil
		}
		if !paths.IsManagedShim(text, kind) {
			if err := a.BackupPath(target, false); err != nil {
				return false, err
			}
		}
	}
	if err := a.EnsureDirectory(filepath.Dir(target)); err != nil {
		return false, err
	}
	return true, bsync.AtomicWriteBytes(target, []byte(body), bsync.Mode(0o755))
}
