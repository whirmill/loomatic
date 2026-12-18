// Package kits holds the GPU kits' launcher suites (the ports of tools/gpu/tests/test_vast_llm.py,
// test_azure_llm.py, test_colab_llm.py and test_provider_contract.py): the unchanged bash launchers run with their
// fakes, and every `python3` they start on this machine is this test binary, re-executed as a shim that routes the
// call to the Go port (the kit's lib/*_profiles.py, lib/hfsize.py, lib/bench.py, lib/gpu.py and the launchers'
// inline -c snippets). A call it does not know fails loudly (exit 127), so a launcher's Python left unported shows.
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

// shimVariable marks a re-executed test binary as the python3 shim.
const shimVariable = "GPU_KITS_PYTHON3_SHIM"

func TestMain(m *testing.M) {
	if os.Getenv(shimVariable) != "" {
		os.Exit(python3(os.Args[1:]))
	}
	if name := os.Getenv(fakeVariable); name != "" {
		os.Exit(runFake(name, os.Args[1:]))
	}
	os.Exit(gokit.Main(m))
}

// The launchers' inline snippets, exactly as they pass them (flow.sh's json() appends its expression to jsonPrefix).
const (
	jsonPrefix   = "import json,sys; d=json.load(sys.stdin); "
	atSnippet    = `import sys, time; print(time.strftime("%H:%M %d/%m", time.localtime(int(sys.argv[1]))))`
	knownSnippet = `import json,sys; sys.exit(0 if sys.argv[1] in json.load(open(sys.argv[2])) else 1)`
	// proxy.sh's spelling of the same check.
	knownSnippetSpaced = `import json, sys; sys.exit(0 if sys.argv[1] in json.load(open(sys.argv[2])) else 1)`
	tunnelSnippet      = `import json,sys; [print("[colab-llm] tunnel ok:", m["id"], "ctx", m.get("max_model_len")) for m in json.load(sys.stdin)["data"]]`
	listedSnippet      = "import json, sys\nd = json.load(sys.stdin)\nif not isinstance(d, list): sys.exit(2)\n" +
		`print("yes" if any(isinstance(r, dict) and str(r.get("id")) == sys.argv[1] for r in d) else "no")`
	labeledSnippet = "import json, sys\nd = json.load(sys.stdin)\nif not isinstance(d, list): sys.exit(2)\n" +
		`print(" ".join(str(r.get("id")) for r in d if isinstance(r, dict) and r.get("label") == sys.argv[1]))`
)

// python3 is the shim: `python3 [-I] [-B] SCRIPT ARGS` or `python3 [-I] -c SNIPPET ARGS`, routed to the Go port.
func python3(args []string) int {
	deps := kit.Deps{}
	// Never Hugging Face: a test names its fake hub, else a closed local port (hf-size answers 0, as unknown).
	hub := os.Getenv("GPU_KITS_HF_BASE")
	if hub == "" {
		hub = "http://127.0.0.1:9"
	}
	helper.HFBase, serving.HFBase = hub, hub
	original := args
	for len(args) > 0 && (args[0] == "-I" || args[0] == "-B" || args[0] == "-u" || args[0] == "-IB") {
		args = args[1:]
	}
	if len(args) >= 2 && args[0] == "-c" {
		code, rest := args[1], args[2:]
		switch {
		case strings.HasPrefix(code, jsonPrefix):
			return helper.Main(append([]string{"json", strings.TrimPrefix(code, jsonPrefix)}, rest...), deps)
		case code == atSnippet:
			return helper.Main(append([]string{"at"}, rest...), deps)
		case code == knownSnippet || code == knownSnippetSpaced:
			return helper.Main(append([]string{"session-known"}, rest...), deps)
		case code == tunnelSnippet:
			return helper.Main(append([]string{"tunnel-models"}, rest...), deps)
		case code == listedSnippet:
			return helper.Main(append([]string{"vast-listed"}, rest...), deps)
		case code == labeledSnippet:
			return helper.Main(append([]string{"vast-labeled"}, rest...), deps)
		}
	} else if len(args) >= 1 {
		script, rest := args[0], args[1:]
		if real, err := filepath.EvalSymlinks(script); err == nil {
			script = real
		}
		if absolute, err := filepath.Abs(script); err == nil {
			script = absolute
		}
		deps.Kit = filepath.Dir(filepath.Dir(script)) // the Python module's KIT: parents[1]
		switch filepath.Base(script) {
		case "vast_profiles.py":
			return vast.Main(rest, deps)
		case "azure_profiles.py":
			return azure.Main(rest, deps)
		case "colab_profiles.py":
			return colab.Main(rest, deps)
		case "hfsize.py":
			return helper.Main(append([]string{"hf-size"}, rest...), deps)
		case "bench.py":
			return bench.Main(rest, deps)
		case "gpu.py":
			return iface.Main(rest, deps)
		}
	}
	fmt.Fprintf(os.Stderr, "python3 shim: unrouted call python3 %q: port it or route it in tools/gpu/internal/kits\n", original)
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

// shimDir writes a directory holding the python3 shim (this test binary, re-executed) for a launcher's PATH.
func shimDir(t testing.TB, root string) string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "python-bin")
	gputest.Executable(t, filepath.Join(dir, "python3"),
		"#!/bin/sh\n"+shimVariable+"=1 exec "+shellQuote(binary)+" \"$@\"\n")
	return dir
}

func shellQuote(text string) string { return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'" }

// pycacheSnapshot is what the checkout's Python caches hold (the Python suites' bytecode_snapshot): the launchers'
// helpers are Go here, so none may appear while a test runs.
func pycacheSnapshot(t testing.TB) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, dir := range []string{"tools/gpu/lib", "tools/gpu/providers/colab/lib", "tools/gpu/providers/vast/lib",
		"tools/gpu/providers/azure/lib", "tools/gpu/remote"} {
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
