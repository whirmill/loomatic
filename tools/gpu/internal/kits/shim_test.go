// Package kits holds the GPU kits' launcher suites (ported from tools/gpu/tests/test_vast_llm.py,
// test_azure_llm.py, test_colab_llm.py and test_provider_contract.py): the bash launchers run with their fakes, and
// every Go command they start by name (gpu-helper, gpu-provider, gpu-bench, vast-profiles, azure-profiles,
// colab-profiles: ~/.local/bin once installed) is this test binary, re-executed in that command's role (commandShims).
// A python3 they start on this machine fails loudly (exit 127): no launcher runs Loomatic Python locally any more.
// The remote scripts (tools/gpu/remote, the providers' guards) stay Python: their tests run python3 itself and skip
// where it is absent.
package kits

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/gpu/internal/azure"
	"github.com/whirmill/loomatic/tools/gpu/internal/bench"
	"github.com/whirmill/loomatic/tools/gpu/internal/colab"
	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/helper"
	"github.com/whirmill/loomatic/tools/gpu/internal/iface"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/pyjson"
	"github.com/whirmill/loomatic/tools/gpu/internal/serving"
	"github.com/whirmill/loomatic/tools/gpu/internal/vast"
)

// commandVariable marks a re-executed test binary as the Go command it names (commandShims).
const commandVariable = "GPU_KITS_COMMAND"

func TestMain(m *testing.M) {
	if name := os.Getenv(commandVariable); name != "" {
		os.Exit(command(name, os.Args[1:]))
	}
	if name := os.Getenv(fakeVariable); name != "" {
		os.Exit(runFake(name, os.Args[1:]))
	}
	os.Exit(gokit.Main(m))
}

// commandShims are the kits' Go commands a launcher or Pi's extension runs by name, each routed to its package's
// Main as its cmd/<name>/main.go does; python3 is the trap for a local Python call left in a launcher.
var commandShims = []string{"gpu-helper", "gpu-provider", "gpu-bench", "vast-profiles", "azure-profiles",
	"colab-profiles", "python3"}

// command plays the Go command name with args (deps.Kit: the launcher's GPU_KIT_DIR, as the real command reads it).
func command(name string, args []string) int {
	deps := kit.Deps{}
	// Never Hugging Face: a test names its fake hub, else a closed local port (hf-size answers 0, as unknown).
	hub := os.Getenv("GPU_KITS_HF_BASE")
	if hub == "" {
		hub = "http://127.0.0.1:9"
	}
	helper.HFBase, serving.HFBase = hub, hub
	switch name {
	case "gpu-helper":
		return helper.Main(args, deps)
	case "gpu-provider":
		return iface.Main(args, deps)
	case "gpu-bench":
		return bench.Main(args, deps)
	case "vast-profiles":
		return vast.Main(args, deps)
	case "azure-profiles":
		return azure.Main(args, deps)
	case "colab-profiles":
		return colab.Main(args, deps)
	}
	fmt.Fprintf(os.Stderr, "%s shim: unrouted call %s %q: a launcher ran Python on this machine\n", name, name, args)
	return 127
}

// fakeVariable names the fake a re-executed test binary plays (the Python suites' fakes written in Python).
const fakeVariable = "GPU_KITS_FAKE"

// runFake plays a fake: "server" (the Python suite's FAKE_SERVER: vLLM's or llama-server's argv and environment,
// as JSON in ARGV_OUT) or "uv" (fake_uv: each call's argv as a JSON line in UV_LOG; `uv venv DIR` makes DIR's
// bin/python).
func runFake(name string, args []string) int {
	switch name {
	case "server":
		value := func(key string) any {
			if text, ok := os.LookupEnv(key); ok {
				return text
			}
			return nil
		}
		data, _ := json.Marshal(map[string]any{"argv": args, "long": value("VLLM_ALLOW_LONG_MAX_MODEL_LEN"),
			"env": map[string]any{"VLLM_ALLOW_LONG_MAX_MODEL_LEN": value("VLLM_ALLOW_LONG_MAX_MODEL_LEN"),
				"FLASHINFER_CUDA_ARCH_LIST": value("FLASHINFER_CUDA_ARCH_LIST"),
				"VLLM_USE_RUST_FRONTEND":    value("VLLM_USE_RUST_FRONTEND")}})
		if err := os.WriteFile(os.Getenv("ARGV_OUT"), data, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "uv":
		if args == nil {
			args = []string{}
		}
		data, _ := json.Marshal(args)
		log, err := os.OpenFile(os.Getenv("UV_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		_, _ = log.Write(append(data, '\n'))
		_ = log.Close()
		if len(args) >= 2 && args[0] == "venv" {
			python := filepath.Join(args[1], "bin/python")
			_ = os.MkdirAll(filepath.Dir(python), 0o755)
			if err := os.WriteFile(python, []byte("#!/usr/bin/env bash\necho vllm ok\n"), 0o755); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		}
		return 0
	case "aztsv": // the fake az's tsv output of one JSON value: Python's str(), booleans lowercased
		value, err := pyjson.Loads(args[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if flag, ok := value.(bool); ok {
			fmt.Println(strings.ToLower(py.Str(flag)))
		} else {
			fmt.Println(py.Str(value))
		}
		return 0
	case "azskus": // az vm list-skus without --all: the rows of stdin without a Location restriction
		data, _ := io.ReadAll(os.Stdin)
		value, err := pyjson.Loads(string(data))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		kept := []any{}
		for _, row := range value.([]any) {
			restricted := false
			for _, item := range py.List(py.Or(py.Get(row, "restrictions"), []any{})) {
				restricted = restricted || py.Eq(py.Get(item, "type"), "Location")
			}
			if !restricted {
				kept = append(kept, row)
			}
		}
		text, _ := pyjson.Dumps(kept, jsonout.Options{})
		fmt.Println(text)
		return 0
	}
	fmt.Fprintf(os.Stderr, "unknown fake %q\n", name)
	return 127
}

// fakeScript writes an executable at path that is this test binary playing the fake name.
func fakeScript(t testing.TB, path, name string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gputest.Executable(t, path, "#!/bin/sh\n"+fakeVariable+"="+name+" exec "+shellQuote(binary)+" \"$@\"\n")
}

// shimDir writes a directory holding the kits' Go commands (this test binary, re-executed in each one's role:
// commandShims) for a launcher's PATH.
func shimDir(t testing.TB, root string) string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "command-bin")
	for _, name := range commandShims {
		gputest.Executable(t, filepath.Join(dir, name),
			"#!/bin/sh\n"+commandVariable+"="+name+" exec "+shellQuote(binary)+" \"$@\"\n")
	}
	return dir
}

// installedCommand writes the Go command name (this test binary in its role) where the installer puts it:
// <home>/.local/bin/name. Pi's extension runs ~/.local/bin/gpu-provider by its path.
func installedCommand(t testing.TB, home, name string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gputest.Executable(t, filepath.Join(home, ".local/bin", name),
		"#!/bin/sh\n"+commandVariable+"="+name+" exec "+shellQuote(binary)+" \"$@\"\n")
}

// uninstalledCommand removes what installedCommand wrote: the Go command name is missing again.
func uninstalledCommand(t testing.TB, home, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(home, ".local/bin", name)); err != nil {
		t.Fatal(err)
	}
}

func shellQuote(text string) string { return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'" }

// pycacheSnapshot is what the checkout's Python caches hold beside the remote scripts (the Python suites'
// bytecode_snapshot): the remote scripts a test runs with python3 must leave none in the checkout.
func pycacheSnapshot(t testing.TB) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, dir := range []string{"tools/gpu/remote", "tools/gpu/providers/vast/remote", "tools/gpu/providers/azure/remote"} {
		entries, _ := filepath.Glob(filepath.Join(gputest.Path(dir), "__pycache__", "*"))
		for _, entry := range entries {
			if info, err := os.Stat(entry); err == nil {
				out[entry] = info.ModTime().UnixNano()
			}
		}
	}
	return out
}

// checkNoBytecode fails the test if it wrote bytecode into the checkout.
func checkNoBytecode(t testing.TB, before map[string]int64) {
	t.Helper()
	for path, stamp := range pycacheSnapshot(t) {
		if previous, ok := before[path]; !ok || previous != stamp {
			t.Errorf("the test wrote bytecode into the checkout: %s", path)
		}
	}
}
