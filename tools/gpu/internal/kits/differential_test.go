package kits

// A black-box differential check: every case runs once with python3 on the unchanged Python (the kit's helper script,
// a launcher's inline snippet) and once with the python3 shim (this test binary routed to the Go port), with the same
// arguments, environment, working directory and stdin; exit code, stdout, stderr and the files a command writes must
// be the same. The one normalisation is the deliberate difference of an uncaught exception: Python prints a traceback,
// Go its last line only. It skips where python3 is absent; it never contacts a network service (the prices API is a
// local fake; hf-size and hf-files are left out).

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/helper"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

type diffCase struct {
	name   string
	argv   []string // after python3; a script path is relative to the checkout
	stdin  string
	env    []string
	fresh  bool   // a fresh home per side (the command writes into it)
	output string // a file (home-relative) whose content must also match
}

func scriptArgs(script string, args ...string) []string {
	return append([]string{"-I", gputest.Path(script)}, args...)
}

func snippetArgs(code string, args ...string) []string {
	return append([]string{"-I", "-c", code}, args...)
}

// tracebackTail reduces a Python traceback to its last line (Go prints only that line).
func tracebackTail(stderr string) string {
	index := strings.Index(stderr, "Traceback (most recent call last):\n")
	if index < 0 {
		return stderr
	}
	lines := py.SplitLines(stderr[index:])
	return stderr[:index] + lines[len(lines)-1] + "\n"
}

func TestDifferentialAgainstPython(t *testing.T) {
	python := realPython(t)
	root := gputest.Root(t)
	shim := shimDir(t, root)
	prices := &sync0{}
	pricesURL := pricesServer(t, &prices.queries, &prices.mutex)

	// A home with the three kits installed (read by gpu.py), shared by the cases that do not write.
	shared := newComponentHome(t)
	shared.environ["AZURE_LLM_PORT"], shared.environ["COLAB_LLM_PORT"] = "18082", "18000"
	shared.install(false, "colab-llm", "vast-llm", "azure-llm")
	gputest.Write(t, filepath.Join(shared.home, "prompt.txt"), "x")
	gputest.Write(t, filepath.Join(shared.home, ".config/azure-llm/config.toml"),
		fmt.Sprintf("subscription = %q\nsubscription_name = %q\nregion = \"swedencentral\"\n", azureSub, azureSubName))
	colabProfile := at(gputest.LoadFile(t, filepath.Join(colabKit, "profiles.json")), "profiles").Keys()[0]

	const (
		vastScript  = "tools/gpu/providers/vast/lib/vast_profiles.py"
		azureScript = "tools/gpu/providers/azure/lib/azure_profiles.py"
		colabScript = "tools/gpu/providers/colab/lib/colab_profiles.py"
		gpuScript   = "tools/gpu/lib/gpu.py"
		benchScript = "tools/gpu/lib/bench.py"
	)
	offers := `[{"id": 1, "machine_id": 9, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.0, "inet_down": 500},
		{"id": 2, "machine_id": 10, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.5, "inet_down": 10000, "inet_down_cost": 0.03}]`
	saved := filepath.Join(root, "offers.json")
	gputest.Write(t, saved, `{"profile": "glm-abl-4xa100", "offers": {"4242": {"machine_id": 9, "dph_total": 5.0}}}`)
	cases := []diffCase{
		// The provider interface (lib/gpu.py).
		{name: "gpu describe", argv: scriptArgs(gpuScript, "describe")},
		{name: "gpu no command", argv: scriptArgs(gpuScript)},
		{name: "gpu unknown", argv: scriptArgs(gpuScript, "nope")},
		{name: "gpu plan no provider", argv: scriptArgs(gpuScript, "plan")},
		{name: "gpu plan unknown provider", argv: scriptArgs(gpuScript, "plan", "nope", "status")},
	}
	for _, prefix := range []string{"", "vast", "vast ", "vast up ", "vast up glm", "vast offers ", "azure up ", "azure up qwen4-heretic-fp8-1m-pro6000 ",
		"azure quota ", "colab ", "colab start ", "colab up ", "colab load q", "nope "} {
		cases = append(cases, diffCase{name: "gpu complete " + prefix, argv: scriptArgs(gpuScript, "complete", prefix)})
	}
	for _, words := range [][]string{{"vast", "up", "glm-abl-4xrtx6000d", "55075786", "3"}, {"vast", "up", "nope", "1", "3"},
		{"vast", "up", "glm-abl-4xrtx6000d", "1", "73"}, {"vast", "down"}, {"vast", "offers", "--fast"}, {"vast", "offers", "glm-abl-4xa100"},
		{"vast", "bench", "prompt.txt"}, {"vast", "bench", "/nonexistent"}, {"vast", "extend", "2"}, {"vast", "idle", "15"}, {"vast", "idle", "x"},
		{"vast", "status"}, {"vast", "log"}, {"vast", "tunnel"}, {"vast", "profiles"},
		{"azure", "up", "qwen4-heretic-fp8-1m-pro6000", "2"}, {"azure", "up", "qwen4-heretic-fp8-1m-pro6000", "2", "--on-demand", "--size",
			"Standard_NC36ds_xl_RTXPRO6000BSE_v6"}, {"azure", "up", "qwen4-heretic-fp8-1m-pro6000", "24"}, {"azure", "down"}, {"azure", "quota"},
		{"azure", "allow-ip"}, {"azure", "extend", "23.5"}, {"colab", "start"}, {"colab", "start", "H100"}, {"colab", "up", colabProfile},
		{"colab", "load", colabProfile}, {"colab", "stop"}, {"colab", "down"}, {"colab", "status"}, {"colab", "nope"}} {
		cases = append(cases, diffCase{name: "gpu plan " + strings.Join(words, " "), argv: scriptArgs(gpuScript, append([]string{"plan"}, words...)...)})
	}
	cases = append(cases, diffCase{name: "gpu plan --cwd", argv: scriptArgs(gpuScript, "plan", "vast", "--cwd", shared.home, "bench", "prompt.txt")})
	// vast-llm's profiles helper.
	cases = append(cases,
		diffCase{name: "vast list", argv: scriptArgs(vastScript, "list")},
		diffCase{name: "vast env", argv: scriptArgs(vastScript, "env", "glm-abl-4xa100")},
		diffCase{name: "vast env fp8", argv: scriptArgs(vastScript, "env", fp8)},
		diffCase{name: "vast env override", argv: scriptArgs(vastScript, "env", "glm-abl-4xa100"), env: []string{"VAST_LLM_RUNTIME=nightly"}},
		diffCase{name: "vast env unknown", argv: scriptArgs(vastScript, "env", "nope")},
		diffCase{name: "vast manifest", argv: scriptArgs(vastScript, "manifest", "glm-abl-4xa100")},
		diffCase{name: "vast search-query", argv: scriptArgs(vastScript, "search-query", "glm-abl-4xa100")},
		diffCase{name: "vast search-query floor", argv: scriptArgs(vastScript, "search-query", "glm-abl-4xa100", "5000")},
		diffCase{name: "vast setup-minutes", argv: scriptArgs(vastScript, "setup-minutes", "swift-q8-1x48gb", "800", "4.6")},
		diffCase{name: "vast offer-table", argv: scriptArgs(vastScript, "offer-table", "glm-abl-4xa100", "2", "5"), stdin: offers},
		diffCase{name: "vast offer-table by time", argv: scriptArgs(vastScript, "offer-table", "glm-abl-4xa100", "8", "5", filepath.Join(root, "x.json"), "time"), stdin: offers},
		diffCase{name: "vast offer-table bare", argv: scriptArgs(vastScript, "offer-table"), stdin: offers},
		diffCase{name: "vast offer-table not a list", argv: scriptArgs(vastScript, "offer-table"), stdin: `{"error": 1}`},
		diffCase{name: "vast pick-offer", argv: scriptArgs(vastScript, "pick-offer", "glm-abl-4xa100", "4242", saved), stdin: offers},
		diffCase{name: "vast pick-offer listed", argv: scriptArgs(vastScript, "pick-offer", "glm-abl-4xa100", "2", saved), stdin: offers},
		diffCase{name: "vast pi-sync", argv: scriptArgs(vastScript, "pi-sync"), fresh: true, output: ".pi/agent/models.json"},
		diffCase{name: "vast unknown", argv: scriptArgs(vastScript, "nope")},
	)
	// azure-llm's profiles helper (prices from the local fake).
	pricesEnv := []string{"AZURE_LLM_PRICES_URL=" + pricesURL}
	cases = append(cases,
		diffCase{name: "azure list", argv: scriptArgs(azureScript, "list")},
		diffCase{name: "azure env", argv: scriptArgs(azureScript, "env", "qwen4-heretic-fp8-1m-pro6000")},
		diffCase{name: "azure env size", argv: scriptArgs(azureScript, "env", "qwen4-heretic-q8-1m-pro6000", "Standard_NC36ds_xl_RTXPRO6000BSE_v6")},
		diffCase{name: "azure env wrong size", argv: scriptArgs(azureScript, "env", "qwen4-heretic-q8-1m-pro6000", "Standard_NC24ads_A100_v4")},
		diffCase{name: "azure env override", argv: scriptArgs(azureScript, "env", "qwen4-heretic-q8-1m-pro6000"), env: []string{"AZURE_LLM_RUNTIME=vllm-0.32.0"}},
		diffCase{name: "azure manifest", argv: scriptArgs(azureScript, "manifest", "qwen4-heretic-q8-1m-a100")},
		diffCase{name: "azure config", argv: scriptArgs(azureScript, "config")},
		diffCase{name: "azure offers", argv: scriptArgs(azureScript, "offers", "qwen4-heretic-fp8-1m-pro6000", "3", "northeurope"), env: pricesEnv},
		diffCase{name: "azure price", argv: scriptArgs(azureScript, "price", "qwen4-heretic-fp8-1m-pro6000", "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "spot", "northeurope"), env: pricesEnv},
		diffCase{name: "azure setup-minutes", argv: scriptArgs(azureScript, "setup-minutes", "qwen4-heretic-fp8-1m-pro6000", "Standard_NC36ds_xl_RTXPRO6000BSE_v6")},
		diffCase{name: "azure sku-check", argv: scriptArgs(azureScript, "sku-check", "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "northeurope"), stdin: azureSKUs},
		diffCase{name: "azure sku-check absent", argv: scriptArgs(azureScript, "sku-check", "Standard_X", "northeurope"), stdin: azureSKUs},
		diffCase{name: "azure quota-check spot", argv: scriptArgs(azureScript, "quota-check", "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "spot"), stdin: azureUsage},
		diffCase{name: "azure quota-check regular", argv: scriptArgs(azureScript, "quota-check", "Standard_NC24ads_A100_v4", "regular"), stdin: azureUsage},
		diffCase{name: "azure leftovers", argv: scriptArgs(azureScript, "leftovers", "azure-llm-x"),
			stdin: `[{"type": "Microsoft.Compute/disks", "name": "osdisk", "resourceGroup": "elsewhere", "tags": {"azure-llm-session": "azure-llm-x"}}]`},
		diffCase{name: "azure leftovers none", argv: scriptArgs(azureScript, "leftovers", "azure-llm-x"), stdin: `[]`},
		diffCase{name: "azure vm-state", argv: scriptArgs(azureScript, "vm-state"), stdin: runningView},
		diffCase{name: "azure vm-state garbage", argv: scriptArgs(azureScript, "vm-state"), stdin: "{ not json"},
		diffCase{name: "azure vm-state no power state", argv: scriptArgs(azureScript, "vm-state"),
			stdin: `{"instanceView": {"statuses": [{"code": "ProvisioningState/succeeded"}]}}`},
		diffCase{name: "azure guard-time", argv: scriptArgs(azureScript, "guard-time", fmt.Sprint(time.Now().Unix()+7200))},
		diffCase{name: "azure guard-time too far", argv: scriptArgs(azureScript, "guard-time", fmt.Sprint(time.Now().Unix()+25*3600))},
		diffCase{name: "azure check-account", argv: scriptArgs(azureScript, "check-account"),
			stdin: fmt.Sprintf(`{"id": %q, "name": %q, "state": "Enabled"}`, azureSub, azureSubName)},
		diffCase{name: "azure check-account production", argv: scriptArgs(azureScript, "check-account"),
			stdin: fmt.Sprintf(`{"id": %q, "name": "Contoso Production", "state": "Enabled"}`, azureSub)},
		diffCase{name: "azure cloud-init", argv: scriptArgs(azureScript, "cloud-init")},
		diffCase{name: "azure pi-sync", argv: scriptArgs(azureScript, "pi-sync"), fresh: true, output: ".pi/agent/models.json"},
		diffCase{name: "azure unknown", argv: scriptArgs(azureScript, "nope")},
	)
	// colab-llm's profiles helper.
	cases = append(cases,
		diffCase{name: "colab list", argv: scriptArgs(colabScript, "list")},
		diffCase{name: "colab env", argv: scriptArgs(colabScript, "env", colabProfile)},
		diffCase{name: "colab env unknown", argv: scriptArgs(colabScript, "env", "nope")},
		diffCase{name: "colab cancel-job no record", argv: scriptArgs(colabScript, "cancel-job", "llm")},
		diffCase{name: "colab pi-sync", argv: scriptArgs(colabScript, "pi-sync"), fresh: true, output: ".pi/agent/models.json"},
	)
	// The bench's command line (no server: its refusal).
	cases = append(cases,
		diffCase{name: "bench help", argv: scriptArgs(benchScript, "--help")},
		diffCase{name: "bench kit help", argv: scriptArgs(benchScript, "--kit=azure-llm", "--help")},
		diffCase{name: "bench no args", argv: scriptArgs(benchScript)},
		diffCase{name: "bench down", argv: scriptArgs(benchScript, "--kit", "azure-llm", "--url", "http://127.0.0.1:9/v1", "--model", "m", "--out", "/nonexistent")},
		diffCase{name: "bench prefill missing", argv: scriptArgs(benchScript, "--url", "http://127.0.0.1:9/v1", "--model", "m", "--prefill")},
	)
	// The launchers' inline snippets (flow.sh's json() expressions, at, the record and listing checks).
	vastInstances := `[{"id": 777, "label": "vast-llm-glm"}, {"id": 5, "label": "other"}, "x"]`
	documents := []string{`{}`, `[]`, `[{}]`, `"x"`, `null`, `{"success": false, "new_contract": 777}`,
		`{"actual_status": "running", "dph_total": 1.5, "publicIpAddress": "198.51.100.20", "identity": {"systemAssignedIdentity": "x"}, "success": true, "new_contract": 777}`,
		`[{"dph_total": 0.5, "inet_down": 800, "id": 7, "cpu_cores_effective": 4.6, "compute_cap": 860, "inet_down_cost": 0.01}]`,
		`[{"dph_total": 2, "inet_down": 0, "id": "s", "compute_cap": 75.5}]`}
	expressions := slices.Sorted(maps.Keys(helper.Expressions))
	for _, expression := range expressions {
		for _, document := range documents {
			cases = append(cases, diffCase{name: "json " + expression + " " + document, argv: snippetArgs(jsonPrefix + expression), stdin: document})
		}
	}
	sessions := filepath.Join(root, "sessions.json")
	gputest.Write(t, sessions, `{"llm": {"fixture": true}}`)
	cases = append(cases,
		diffCase{name: "at", argv: snippetArgs(atSnippet, "1765000000"), env: []string{"TZ=UTC"}},
		diffCase{name: "at bad", argv: snippetArgs(atSnippet, "soon"), env: []string{"TZ=UTC"}},
		diffCase{name: "session known", argv: snippetArgs(knownSnippet, "llm", sessions)},
		diffCase{name: "session unknown", argv: snippetArgs(knownSnippetSpaced, "other", sessions)},
		diffCase{name: "tunnel models", argv: snippetArgs(tunnelSnippet), stdin: `{"data": [{"id": "m1", "max_model_len": 4096}, {"id": "m2"}]}`},
		diffCase{name: "vast listed", argv: snippetArgs(listedSnippet, "777"), stdin: vastInstances},
		diffCase{name: "vast not listed", argv: snippetArgs(listedSnippet, "9"), stdin: vastInstances},
		diffCase{name: "vast listed not a list", argv: snippetArgs(listedSnippet, "9"), stdin: `{"error": 1}`},
		diffCase{name: "vast labeled", argv: snippetArgs(labeledSnippet, "vast-llm-glm"), stdin: vastInstances},
		diffCase{name: "vast labeled not a list", argv: snippetArgs(labeledSnippet, "vast-llm-glm"), stdin: `"x"`},
	)

	identical, tracebacks := 0, 0
	for _, c := range cases {
		homes := [2]string{shared.home, shared.home}
		if c.fresh {
			for side := range homes {
				homes[side] = mkdir(t, filepath.Join(gputest.Root(t), "home"))
			}
		}
		var results [2]gputest.Result
		for side, interpreter := range []string{python, filepath.Join(shim, "python3")} {
			environ := append([]string{"HOME=" + homes[side], "PATH=" + systemPath(), "LC_ALL=C.UTF-8"}, c.env...)
			results[side] = gputest.Run(t, environ, c.stdin, homes[side], 60*time.Second, append([]string{interpreter, "-B"}, c.argv...)...)
		}
		pythonStderr := tracebackTail(results[0].Stderr)
		if pythonStderr != results[0].Stderr {
			tracebacks++
		}
		same := results[0].Code == results[1].Code && results[0].Stdout == results[1].Stdout && pythonStderr == results[1].Stderr
		if c.output != "" {
			same = same && gputest.Read(t, filepath.Join(homes[0], c.output)) == gputest.Read(t, filepath.Join(homes[1], c.output))
		}
		if !same {
			t.Errorf("%s differs:\npython: exit %d\n%s\n%s\ngo:     exit %d\n%s\n%s", c.name, results[0].Code, results[0].Stdout,
				pythonStderr, results[1].Code, results[1].Stdout, results[1].Stderr)
			continue
		}
		identical++
	}
	t.Logf("differential: %d of %d cases identical (%d of them modulo the traceback stack)", identical, len(cases), tracebacks)
}

type sync0 struct {
	mutex   sync.Mutex
	queries []string
}
