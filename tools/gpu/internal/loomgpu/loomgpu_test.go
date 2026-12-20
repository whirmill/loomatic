package loomgpu

// loomgpu's dispatch (#334): its subcommands, the profiles commands, --as= and its usage errors (the former command
// names the kits linked to it until v0.3.0 among them).

import (
	"bytes"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/gpu/internal/azure"
	"github.com/whirmill/loomatic/tools/gpu/internal/bench"
	"github.com/whirmill/loomatic/tools/gpu/internal/colab"
	"github.com/whirmill/loomatic/tools/gpu/internal/eval"
	"github.com/whirmill/loomatic/tools/gpu/internal/helper"
	"github.com/whirmill/loomatic/tools/gpu/internal/iface"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/vast"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func same(a, b func([]string, kit.Deps) int) bool {
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

func TestEachNameRunsItsCommandWithItsArguments(t *testing.T) {
	for _, item := range []struct {
		args []string
		main func([]string, kit.Deps) int
		argv []string
	}{
		{[]string{"/home/u/.local/bin/loomgpu", "provider", "describe"}, iface.Main, []string{"describe"}},
		{[]string{"loomgpu", "helper", "json", "x"}, helper.Main, []string{"json", "x"}},
		{[]string{"loomgpu", "bench", "--url", "u"}, bench.Main, []string{"--url", "u"}},
		{[]string{"loomgpu", "eval", "--list-tasks"}, eval.Main, []string{"--list-tasks"}},
		{[]string{"loomgpu", "profiles", "vast", "list"}, vast.Main, []string{"list"}},
		{[]string{"loomgpu", "profiles", "azure", "config"}, azure.Main, []string{"config"}},
		{[]string{"loomgpu", "profiles", "colab", "pi-sync"}, colab.Main, []string{"pi-sync"}},
		// --as=loomgpu names it whatever the binary's name.
		{[]string{"gpu-helper", "--as=loomgpu", "profiles", "vast", "list"}, vast.Main, []string{"list"}},
	} {
		command, argv, help, err := Resolve(item.args)
		if err != nil || help || !same(command.Main, item.main) || !slices.Equal(argv, item.argv) {
			t.Errorf("%q: %q %q help=%v err=%v", item.args, command.Name, argv, help, err)
		}
	}
}

// #334 (v0.4.0): the former command names the kits linked to loomgpu until v0.3.0 are refused as any unknown name,
// as the binary's name or as --as=.
func TestTheFormerNamesAreRefused(t *testing.T) {
	for _, name := range []string{"gpu-provider", "gpu-helper", "gpu-bench", "gpu-eval", "vast-profiles",
		"azure-profiles", "colab-profiles"} {
		for _, args := range [][]string{{"/home/u/.local/bin/" + name, "describe"}, {"loomgpu", "--as=" + name, "x"}} {
			var stdout, stderr bytes.Buffer
			code := Run(args, kit.Deps{Stdout: &stdout, Stderr: &stderr, Environ: []string{}})
			if code != 2 || stdout.Len() != 0 ||
				stderr.String() != "loomgpu: unknown command name \""+name+"\" (expected loomgpu)\n" {
				t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
			}
		}
	}
}

func TestOnlyTheBenchIsTheBench(t *testing.T) {
	for _, args := range [][]string{{"loomgpu", "bench"}, {"x", "--as=loomgpu", "bench"}} {
		if command, _, _, _ := Resolve(args); !command.Bench() {
			t.Errorf("%q is not the bench", args)
		}
	}
	for _, args := range [][]string{{"loomgpu", "helper"}, {"loomgpu", "eval"}, {"loomgpu", "profiles", "vast"}} {
		if command, _, _, _ := Resolve(args); command.Bench() {
			t.Errorf("%q is the bench", args)
		}
	}
}

func TestAUsageErrorExits2AndRunsNothing(t *testing.T) {
	for _, item := range []struct {
		args []string
		said string
	}{
		{[]string{"loomgpu"}, Usage},
		{[]string{"loomgpu", "gpu-helper"}, `loomgpu: unknown command "gpu-helper"`},
		{[]string{"loomgpu", "profiles"}, "loomgpu profiles: name a provider (vast, azure or colab)"},
		{[]string{"loomgpu", "profiles", "aws", "list"}, `loomgpu profiles: unknown provider "aws"`},
		{[]string{"gpu-other", "x"}, `loomgpu: unknown command name "gpu-other"`},
		{[]string{"loomgpu", "--as=mux", "x"}, `loomgpu: unknown command name "mux"`},
	} {
		var stdout, stderr bytes.Buffer
		code := Run(item.args, kit.Deps{Stdout: &stdout, Stderr: &stderr, Environ: []string{}})
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), item.said) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", item.args, code, stdout.String(), stderr.String())
		}
	}
}

func TestHelpPrintsTheUsageAndExits0(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		var stdout, stderr bytes.Buffer
		code := Run([]string{"loomgpu", flag}, kit.Deps{Stdout: &stdout, Stderr: &stderr, Environ: []string{}})
		if code != 0 || stdout.String() != Usage+"\n" || stderr.Len() != 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", flag, code, stdout.String(), stderr.String())
		}
	}
}

// The dispatch runs the command: loomgpu helper, under its name or as --as=loomgpu.
func TestRunRunsTheResolvedCommand(t *testing.T) {
	for _, args := range [][]string{{"loomgpu", "helper", "vast-listed", "5"},
		{"x", "--as=loomgpu", "helper", "vast-listed", "5"}} {
		var stdout, stderr bytes.Buffer
		code := Run(args, kit.Deps{Stdin: strings.NewReader(`[{"id": 5}]`), Stdout: &stdout, Stderr: &stderr,
			Environ: []string{}})
		if code != 0 || stdout.String() != "yes\n" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
}
