// Package gobuild builds Loomatic's Go commands with the pinned Go (the Python's go_build.py): the one builder of the
// engine.
//
// BuildBinary runs `go build -trimpath -buildvcs=false -o <output> ./<package>` from the checkout with the go it is
// given (the installer passes installer/mise.toml's, by its path under mise's installs), offline and reproducible
// (Environment). DownloadModules fetches the modules go.mod and go.sum pin once into the user's module cache (the
// explicit install), and ModulesCached checks offline that they are all there (the configuration-only sync builds
// only from the cache).
package gobuild

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/whirmill/loomatic/installer/internal/py"
	"github.com/whirmill/loomatic/installer/internal/runner"
)

// Environment is set for every Go command: the pinned toolchain only, go.mod and go.sum as they are, no go.work, no
// cgo and no go env file of the user's. Every other inherited GO* and CGO_* variable is dropped, except the caches
// (Kept).
var Environment = [][2]string{{"GOTOOLCHAIN", "local"}, {"GOFLAGS", "-mod=readonly"}, {"GOWORK", "off"},
	{"CGO_ENABLED", "0"}, {"GOENV", "off"}}

// Kept are the GO* variables a Go command keeps: the user's caches, warm across runs.
var Kept = []string{"GOCACHE", "GOMODCACHE", "GOPATH"}

// BuildFlags are go build's flags.
var BuildFlags = []string{"-trimpath", "-buildvcs=false"}

// Package is a command package of a unit: tools/<unit>/cmd/<binary>.
var Package = regexp.MustCompile(`^tools/[a-z0-9][a-z0-9-]*/cmd/[a-z0-9][a-z0-9-]*$`)

// Error is a Go build that did not produce its output.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

// Env is environ (KEY=VALUE entries) without its GO* and CGO_* variables (Kept stay), with Environment; offline:
// GOPROXY=off too (online, Go's default proxy and checksum database).
func Env(environ []string, offline bool) []string {
	var out []string
	set := map[string]string{}
	var order []string
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		if !slices.Contains(Kept, key) && (strings.HasPrefix(key, "GO") || strings.HasPrefix(key, "CGO_")) {
			continue
		}
		if _, seen := set[key]; !seen {
			order = append(order, key)
		}
		set[key] = value
	}
	add := func(key, value string) {
		if _, seen := set[key]; !seen {
			order = append(order, key)
		}
		set[key] = value
	}
	for _, pair := range Environment {
		add(pair[0], pair[1])
	}
	if offline {
		add("GOPROXY", "off")
	}
	for _, key := range order {
		out = append(out, key+"="+set[key])
	}
	return out
}

// Run is the caller's runner (runner.Runner.Run): it logs the command and fails on a non-zero exit.
type Run func(command []string, options runner.Options) (runner.Result, error)

// DownloadModules is `go mod download`: every module go.mod requires, into the user's module cache, each checked
// against go.sum (online).
func DownloadModules(goPath, repoRoot string, environ []string, run Run) error {
	_, err := run([]string{goPath, "mod", "download"}, runner.Options{Cwd: repoRoot, Env: Env(environ, false)})
	return err
}

// ModulesCached reports whether every module go.mod requires is in the module cache, matching go.sum: `go mod
// download` with GOPROXY=off, which fetches nothing (bounded by 300 s).
func ModulesCached(goPath, repoRoot string, environ []string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, goPath, "mod", "download")
	cmd.Dir, cmd.Env = repoRoot, Env(environ, true)
	return cmd.Run() == nil
}

// BuildCommand is the build command of package (repository-relative, tools/<unit>/cmd/<binary>) into output.
func BuildCommand(goPath, pkg, output string) ([]string, error) {
	if !Package.MatchString(pkg) {
		return nil, &Error{fmt.Sprintf("not a Go command package of a unit (tools/<unit>/cmd/<binary>): %s", py.ReprString(pkg))}
	}
	return append(append([]string{goPath, "build"}, BuildFlags...), "-o", output, "./"+pkg), nil
}

// BuildBinary builds pkg with goPath from repoRoot into output (a path in a staging directory of the caller's) and
// returns it; an error when the build failed or wrote no file.
func BuildBinary(goPath, repoRoot, pkg, output string, environ []string, run Run) (string, error) {
	command, err := BuildCommand(goPath, pkg, output)
	if err != nil {
		return "", err
	}
	if _, err := run(command, runner.Options{Cwd: repoRoot, Env: Env(environ, true)}); err != nil {
		return "", err
	}
	if info, err := os.Stat(output); err != nil || !info.Mode().IsRegular() {
		return "", &Error{fmt.Sprintf("go build wrote no %s for ./%s", output, pkg)}
	}
	return output, nil
}
