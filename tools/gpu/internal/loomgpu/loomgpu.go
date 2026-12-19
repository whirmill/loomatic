// Package loomgpu is the gpu unit's one multi-call binary (#334): the GPU kits' Go commands behind one name,
//
//	loomgpu provider ...        the provider interface Pi's /gpu runs (internal/iface)
//	loomgpu helper ...          the launchers' helpers (internal/helper)
//	loomgpu bench ...           the profile bench (internal/bench)
//	loomgpu eval ...            the agentic eval (internal/eval)
//	loomgpu profiles vast|azure|colab ...   a kit's profiles command (internal/vast, internal/azure, internal/colab)
//
// and, for one compatibility release, under the former command names a kit installs as links to it (installer/
// manifest.toml's former_links, docs/cleanup.md): gpu-provider, gpu-helper, gpu-bench, gpu-eval, vast-profiles,
// azure-profiles and colab-profiles each run their command with the arguments as they are, so a launcher session
// started before the rename (flow.sh's gpu-helper by bare name, colab's ProxyCommand) keeps working. A first argument
// --as=<name> names the command whatever the binary's name.
package loomgpu

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/tools/gpu/internal/azure"
	"github.com/whirmill/loomatic/tools/gpu/internal/bench"
	"github.com/whirmill/loomatic/tools/gpu/internal/colab"
	"github.com/whirmill/loomatic/tools/gpu/internal/eval"
	"github.com/whirmill/loomatic/tools/gpu/internal/helper"
	"github.com/whirmill/loomatic/tools/gpu/internal/iface"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/vast"
)

// Name is the binary's name.
const Name = "loomgpu"

// Command is one of the binary's commands: its name under loomgpu (`profiles vast` for a profiles command) and its
// package's Main.
type Command struct {
	Name string
	Main func(argv []string, deps kit.Deps) int
}

var (
	provider = Command{"provider", iface.Main}
	helperC  = Command{"helper", helper.Main}
	benchC   = Command{"bench", bench.Main}
	evalC    = Command{"eval", eval.Main}
	profiles = map[string]Command{
		"vast":  {"profiles vast", vast.Main},
		"azure": {"profiles azure", azure.Main},
		"colab": {"profiles colab", colab.Main},
	}
	subcommands = map[string]Command{"provider": provider, "helper": helperC, "bench": benchC, "eval": evalC}
)

// Former is each former command name (a link to loomgpu for one release) and the command it runs.
var Former = map[string]Command{
	"gpu-provider":   provider,
	"gpu-helper":     helperC,
	"gpu-bench":      benchC,
	"gpu-eval":       evalC,
	"vast-profiles":  profiles["vast"],
	"azure-profiles": profiles["azure"],
	"colab-profiles": profiles["colab"],
}

// Bench reports command is the bench (its main exits 130 on Ctrl-C, as the Python's KeyboardInterrupt did).
func (c Command) Bench() bool { return c.Name == benchC.Name }

// Usage is loomgpu's usage.
const Usage = "usage: loomgpu provider|helper|bench|eval [ARG...] | loomgpu profiles vast|azure|colab [ARG...]"

// UsageError is a command line naming no command: its message (the usage, or what was wrong and the usage).
type UsageError struct{ Message string }

func (e *UsageError) Error() string { return e.Message }

// Resolve is the command args name (args[0] the program as it was run, then its arguments) and that command's
// arguments: the binary's name or --as=<name> picks loomgpu's subcommands or a former name's command. help is true
// for loomgpu's own -h/--help (the usage on stdout, exit 0).
func Resolve(args []string) (command Command, argv []string, help bool, err error) {
	name := Name
	if len(args) > 0 {
		name, argv = filepath.Base(args[0]), args[1:]
	}
	if len(argv) > 0 && strings.HasPrefix(argv[0], "--as=") {
		name, argv = strings.TrimPrefix(argv[0], "--as="), argv[1:]
	}
	if former, ok := Former[name]; ok {
		return former, argv, false, nil
	}
	if name != Name {
		return Command{}, nil, false, &UsageError{fmt.Sprintf("loomgpu: unknown command name %q (expected loomgpu, "+
			"or a former name: gpu-provider, gpu-helper, gpu-bench, gpu-eval, vast-profiles, azure-profiles or "+
			"colab-profiles)", name)}
	}
	if len(argv) == 0 {
		return Command{}, nil, false, &UsageError{Usage}
	}
	switch first := argv[0]; first {
	case "-h", "--help":
		return Command{}, nil, true, nil
	case "profiles":
		if len(argv) < 2 {
			return Command{}, nil, false, &UsageError{"loomgpu profiles: name a provider (vast, azure or colab)\n" +
				Usage}
		}
		if command, ok := profiles[argv[1]]; ok {
			return command, argv[2:], false, nil
		}
		return Command{}, nil, false, &UsageError{fmt.Sprintf("loomgpu profiles: unknown provider %q (vast, azure "+
			"or colab)\n%s", argv[1], Usage)}
	default:
		if command, ok := subcommands[first]; ok {
			return command, argv[1:], false, nil
		}
		return Command{}, nil, false, &UsageError{fmt.Sprintf("loomgpu: unknown command %q\n%s", first, Usage)}
	}
}

// Run runs the command args name with deps (Resolve): its exit code, 2 for a usage error (the message on stderr).
func Run(args []string, deps kit.Deps) int {
	command, argv, help, err := Resolve(args)
	return Execute(command, argv, help, err, deps)
}

// Execute runs what Resolve returned with deps: the usage on stdout for help (exit 0), a usage error on stderr (exit
// 2), else the command's exit code.
func Execute(command Command, argv []string, help bool, err error, deps kit.Deps) int {
	if help {
		fmt.Fprintln(writer(deps.Stdout, true), Usage)
		return 0
	}
	if err != nil {
		fmt.Fprintln(writer(deps.Stderr, false), err.Error())
		return 2
	}
	return command.Main(argv, deps)
}

func writer(w io.Writer, stdout bool) io.Writer {
	if w != nil {
		return w
	}
	filled := kit.Deps{}.Fill()
	if stdout {
		return filled.Stdout
	}
	return filled.Stderr
}
