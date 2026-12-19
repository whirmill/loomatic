package loomgpu

// loomgpu's dispatch (#334): its subcommands, the profiles commands, the former command names a kit links to it, --as=
// and its usage errors.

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
		// The former names, links to loomgpu for one release: the arguments as they were.
		{[]string{"/home/u/.local/bin/gpu-provider", "plan", "vast"}, iface.Main, []string{"plan", "vast"}},
		{[]string{"gpu-helper", "session-known", "s", "f"}, helper.Main, []string{"session-known", "s", "f"}},
		{[]string{"gpu-bench", "--json"}, bench.Main, []string{"--json"}},
		{[]string{"gpu-eval", "--list-tasks"}, eval.Main, []string{"--list-tasks"}},
		{[]string{"vast-profiles", "env", "p"}, vast.Main, []string{"env", "p"}},
		{[]string{"azure-profiles", "guard-time", "1"}, azure.Main, []string{"guard-time", "1"}},
		{[]string{"colab-profiles", "cancel-job", "s"}, colab.Main, []string{"cancel-job", "s"}},
		// --as= names the command whatever the binary's name; a former name's command takes the rest as it is.
		{[]string{"anything", "--as=gpu-helper", "at", "0"}, helper.Main, []string{"at", "0"}},
		{[]string{"gpu-helper", "--as=loomgpu", "profiles", "vast", "list"}, vast.Main, []string{"list"}},
		{[]string{"gpu-helper", "provider"}, helper.Main, []string{"provider"}},
	} {
		command, argv, help, err := Resolve(item.args)
		if err != nil || help || !same(command.Main, item.main) || !slices.Equal(argv, item.argv) {
			t.Errorf("%q: %q %q help=%v err=%v", item.args, command.Name, argv, help, err)
		}
	}
}

func TestFormerNamesAreExactlyTheKitsCommandsOfThePreviousRelease(t *testing.T) {
	want := []string{"azure-profiles", "colab-profiles", "gpu-bench", "gpu-eval", "gpu-helper", "gpu-provider",
		"vast-profiles"}
	var got []string
	for name := range Former {
		got = append(got, name)
	}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("former names %q", got)
	}
}

func TestOnlyTheBenchIsTheBench(t *testing.T) {
	for _, args := range [][]string{{"loomgpu", "bench"}, {"gpu-bench"}} {
		if command, _, _, _ := Resolve(args); !command.Bench() {
			t.Errorf("%q is not the bench", args)
		}
	}
	for _, args := range [][]string{{"loomgpu", "helper"}, {"gpu-eval"}, {"loomgpu", "profiles", "vast"}} {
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

// The dispatch runs the command: loomgpu helper and the former gpu-helper answer the same.
func TestRunRunsTheResolvedCommand(t *testing.T) {
	for _, args := range [][]string{{"loomgpu", "helper", "vast-listed", "5"}, {"gpu-helper", "vast-listed", "5"},
		{"x", "--as=gpu-helper", "vast-listed", "5"}} {
		var stdout, stderr bytes.Buffer
		code := Run(args, kit.Deps{Stdin: strings.NewReader(`[{"id": 5}]`), Stdout: &stdout, Stderr: &stderr,
			Environ: []string{}})
		if code != 0 || stdout.String() != "yes\n" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
}
