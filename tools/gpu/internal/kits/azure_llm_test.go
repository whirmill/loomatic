package kits

// The port of tools/gpu/tests/test_azure_llm.py: hermetic azure-llm checks with fake az/ssh/scp, a local fake
// Retail Prices API and IMDS/ARM and a temporary HOME; no network, credentials, Azure calls or paid resources.

import (
	"fmt"
	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/tools/gpu/internal/install"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/azure"
	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/serving"
)

var azureKit = gputest.Path("tools/gpu/providers/azure")

const (
	azureSub     = "00000000-1111-2222-3333-444444444444"
	azureSubName = "Example Dev"
	azureCaller  = "203.0.113.7"
)

// fakeAz is the Python suite's FAKE_AZ; its two `python3 -I -c` helpers (tsv output, the list-skus filter) are this
// test binary playing a fake ($AZ_FAKE_HELPER), since python3 on the launcher's PATH is the shim.
const fakeAz = `#!/usr/bin/env bash
# Logs every call; answers from $FAKE/responses. A VM "evicted" by the fake ssh is gone; a deleted group is gone.
# Like az: the output format is -o/--output, else AZURE_CORE_OUTPUT (else json), and only json and tsv parse; a
# configured default group (AZURE_DEFAULTS_GROUP) scopes resource list; list-skus hides restricted sizes without --all.
printf '%s\n' "$*" >> "$FAKE/az.log"
printf '%s\n' "${AZURE_DEFAULTS_GROUP:-}" >> "$FAKE/az-defaults.log"
fmt=${AZURE_CORE_OUTPUT:-json} prev='' all=''
for arg in "$@"; do
  case "$prev" in -o|--output) fmt=$arg ;; esac
  [ "$arg" != --all ] || all=1
  prev=$arg
done
emit() {  # emit JSON: what az prints for that value in $fmt
  case "$fmt" in
    json) printf '%s\n' "$1" ;;
    tsv) GPU_KITS_FAKE=aztsv "$AZ_FAKE_HELPER" "$1" ;;
    none) : ;;
    *) printf 'Result\n--------\n%s\n' "$1" | sed 's/true/True/; s/false/False/' ;;  # table, yaml...: not JSON
  esac
}
case "$1 $2" in
  "account show") [ -f "$FAKE/responses/account.json" ] || exit 1; emit "$(cat "$FAKE/responses/account.json")" ;;
  "vm list-skus")
    if [ -n "$all" ]; then emit "$(cat "$FAKE/responses/skus.json")"
    else emit "$(GPU_KITS_FAKE=azskus "$AZ_FAKE_HELPER" < "$FAKE/responses/skus.json")"; fi ;;
  "vm list-usage") emit "$(cat "$FAKE/responses/usage.json")" ;;
  "group create"|"network nsg"|"vm auto-shutdown"|"group update") : ;;
  "vm create")
    [ -z "${FAKE_VM_CREATE_FAIL:-}" ] || { echo "ERROR: SkuNotAvailable" >&2; exit 1; }
    touch "$FAKE/vm-created"
    [ -z "${FAKE_VM_CREATE_WARN:-}" ] || echo "WARNING: a notice az writes on stderr while the VM is created" >&2
    if [ -n "${FAKE_VM_CREATE_GARBLED:-}" ]; then echo "{ not json"; else emit "$(cat "$FAKE/responses/vm-create.json")"; fi ;;
  "vm show")
    [ -z "${FAKE_VM_SHOW_FAIL:-}" ] || { echo "ERROR: (ResourceNotFound) not yet" >&2; exit 3; }
    case "$*" in
      *"--query publicIps"*) emit '"198.51.100.21"' ;;
      *"--query identity.principalId"*) emit '"99999999-aaaa-bbbb-cccc-dddddddddddd"' ;;
      *) echo "unexpected vm show: $*" >&2; exit 9 ;;
    esac ;;
  "role assignment") exit "${FAKE_ROLE_RC:-0}" ;;
  "vm get-instance-view")
    if [ -n "${FAKE_VIEW_FLAKY:-}" ] || [ -f "$FAKE/view-flaky" ]; then echo "ERROR: Connection aborted" >&2; exit 1; fi
    if [ -n "${FAKE_VIEW_ERROR:-}" ]; then echo "$FAKE_VIEW_ERROR" >&2; exit 1; fi
    if [ -f "$FAKE/vm-evicted" ] || [ -f "$FAKE/deleted" ]; then printf 'ERROR: (ResourceNotFound) The Resource was not found.\nCode: ResourceNotFound\n' >&2; exit 3; fi
    emit "$(cat "$FAKE/responses/instance-view.json")" ;;
  "group exists")
    if [ -f "$FAKE/deleted" ] && [ -z "${FAKE_GROUP_STAYS:-}" ]; then emit false
    elif [ -f "$FAKE/group-gone" ]; then emit false
    else emit true; fi ;;
  "group delete") touch "$FAKE/deleted" ;;
  "resource list")
    [ -z "${FAKE_LIST_FAIL:-}" ] || { echo "ERROR: (AuthorizationFailed)" >&2; exit 1; }
    if [ -n "${AZURE_DEFAULTS_GROUP:-}" ] && ! [[ " $* " == *" -g "* || " $* " == *" --resource-group "* ]]; then
      echo "ERROR: (ResourceGroupNotFound) Resource group '$AZURE_DEFAULTS_GROUP' could not be found." >&2; exit 3
    fi
    emit "$(cat "$FAKE/responses/resources.json")" ;;
  *) echo "unexpected az call: $*" >&2; exit 9 ;;
esac
`

const fakeAzureSSH = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/ssh.log"
case "$*" in
  *"-O exit"*) exit 0 ;;
  *"arm-guard-azure.sh"*) [ -z "${FAKE_ARM_FAIL:-}" ] || { echo "supervisord did not start"; exit 7; } ;;
  *probe.sh*)
    if [ -n "${FAKE_EVICT:-}" ]; then touch "$FAKE/vm-evicted"; exit 255; fi
    if [ -n "${FAKE_LOSE_SSH:-}" ]; then touch "$FAKE/view-flaky"; exit 255; fi
    cat "$FAKE/responses/probe.txt" ;;
  *"azure_guard.py"*"--status"*) exit "${FAKE_GUARD_RC:-0}" ;;
  *"cloud-init status"*) exit "${FAKE_CLOUDINIT_RC:-0}" ;;
  *"nvidia-smi -L"*) echo "GPU 0: NVIDIA RTX PRO 6000 Blackwell Server Edition (UUID: GPU-x)" ;;
  *"v1/chat/completions"*) echo "200 1.5" ;;
  *"status vast_llm"*) echo "vast_llm RUNNING pid 42, uptime 0:01:00" ;;
  *nvidia-smi*) exit 255 ;;
esac
exit 0
`

const azureProbeReady = "build=done\ndownload=done\nmodel_bytes=111958454159\nserver=ready\nguard=RUNNING\n"

// azureSKUs are az vm list-skus --all rows (trimmed): the zones the size is offered in, and a Zone restriction for
// this subscription.
const azureSKUs = `[{"name": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "locations": ["northeurope"],
  "locationInfo": [{"location": "northeurope", "zones": ["3", "2"], "zoneDetails": []}],
  "restrictions": [{"type": "Zone", "reasonCode": "NotAvailableForSubscription", "values": ["northeurope"],
                    "restrictionInfo": {"locations": ["northeurope"], "zones": ["3"]}}]},
 {"name": "Standard_NC24lds_xl_RTXPRO6000BSE_v6", "locations": ["northeurope"],
  "locationInfo": [{"location": "northeurope", "zones": ["2"], "zoneDetails": []}], "restrictions": []}]`

const azureUsage = `[{"name": {"value": "lowPriorityCores"}, "currentValue": 0, "limit": 100},
 {"name": {"value": "cores"}, "currentValue": 0, "limit": 100},
 {"name": {"value": "StandardNCdsRTXPRO6000BSEv6XLFamily"}, "currentValue": 0, "limit": 72},
 {"name": {"value": "StandardNCADSA100v4Family"}, "currentValue": 0, "limit": 0}]`

const runningView = `{"instanceView": {"statuses": [{"code": "ProvisioningState/succeeded"}, {"code": "PowerState/running"}]}}`

// priceItems are Retail Prices API rows as the public API returns them (northeurope, trimmed to the fields the kit
// reads).
const priceItems = `[
 {"armSkuName": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "skuName": "NC36dsxlRTX6kv6", "productName": "Virtual Machines NCdsxlRTX6kv6",
  "retailPrice": 2.062, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-10-01T00:00:00Z"},
 {"armSkuName": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "skuName": "NC36dsxlRTX6kv6 Spot", "productName": "Virtual Machines NCdsxlRTX6kv6",
  "retailPrice": 0.381058, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-10-01T00:00:00Z"},
 {"armSkuName": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "skuName": "NC36dsxlRTX6kv6 Spot", "productName": "Virtual Machines NCdsxlRTX6kv6",
  "retailPrice": 0.5, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-06-01T00:00:00Z"},
 {"armSkuName": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "skuName": "NC36dsxlRTX6kv6 Spot", "productName": "Virtual Machines NCdsxlRTX6kv6 Windows",
  "retailPrice": 0.687086, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-10-01T00:00:00Z"},
 {"armSkuName": "Standard_NC24ads_A100_v4", "skuName": "Standard_NC24ads_A100_v4 Low Priority", "productName": "NCads A100 v4 Series Linux",
  "retailPrice": 0.882, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2022-06-01T00:00:00Z"},
 {"armSkuName": "Standard_NC24ads_A100_v4", "skuName": "Standard_NC24ads_A100_v4", "productName": "NCads A100 v4 Series Linux",
  "retailPrice": 4.408, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2022-06-01T00:00:00Z"},
 {"armSkuName": "Standard_NC24ads_A100_v4", "skuName": "Standard_NC24ads_A100_v4 Spot", "productName": "NCads A100 v4 Series Linux",
  "retailPrice": 0.814598, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-06-01T00:00:00Z"},
 {"armSkuName": "Standard_NC72lds_xl_RTXPRO6000BSE_v6", "skuName": "NC72ldsxlRTX6kv6 Spot", "productName": "Virtual Machines NCdsxlRTX6kv6",
  "retailPrice": 0.586186, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-10-01T00:00:00Z"}]`

const diskItems = `[{"skuName": "P15 LRS", "productName": "Premium SSD Managed Disks", "meterName": "P15 LRS Disk Mount",
  "retailPrice": 2.19, "unitOfMeasure": "1/Month"},
 {"skuName": "P15 LRS", "productName": "Premium SSD Managed Disks", "meterName": "P15 LRS Disk",
  "retailPrice": 73.0, "unitOfMeasure": "1/Month"}]`

// serveHTTP serves handler on 127.0.0.1 (port 0: the server holds the port it got) for the test; it returns the port.
func serveHTTP(t testing.TB, handler http.Handler) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return listener.Addr().(*net.TCPAddr).Port
}

// pricesServer is a fake Retail Prices API: VM rows on two pages, disk rows on one; it records each $filter.
func pricesServer(t testing.TB, queries *[]string, mutex *sync.Mutex) string {
	items := gputest.Loads(t, priceItems).([]any)
	disks := gputest.Loads(t, diskItems)
	var port int
	port = serveHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		filter, has := r.URL.Query()["$filter"]
		mutex.Lock()
		if has {
			*queries = append(*queries, filter[0])
		} else {
			*queries = append(*queries, "page2")
		}
		mutex.Unlock()
		var page py.Object
		switch {
		case strings.Contains(r.URL.RequestURI(), "page=2"):
			page = py.NewObject("Items", items[4:], "NextPageLink", nil)
		case has && strings.Contains(filter[0], "Virtual Machines"):
			page = py.NewObject("Items", items[:4], "NextPageLink", fmt.Sprintf("http://127.0.0.1:%d/prices?page=2", port))
		default:
			page = py.NewObject("Items", disks, "NextPageLink", nil)
		}
		data := gputest.Dumps(t, page)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(200)
		_, _ = io.WriteString(w, data)
	}))
	return fmt.Sprintf("http://127.0.0.1:%d/prices", port)
}

// azureCase is the Python suite's KitTestCase: a temporary HOME, fake az/ssh/scp, a pinned subscription and helpers.
type azureCase struct {
	t                *testing.T
	root, home, fake string
	config           string
	port             int
	pricesMutex      sync.Mutex
	prices           []string
	env              []string
}

func newAzure(t *testing.T) *azureCase {
	t.Helper()
	before := pycacheSnapshot(t)
	t.Cleanup(func() { checkNoBytecode(t, before) })
	root := gputest.Root(t)
	c := &azureCase{t: t, root: root, home: mkdir(t, filepath.Join(root, "home with spaces")), fake: filepath.Join(root, "fake")}
	mkdir(t, filepath.Join(c.fake, "responses"))
	python := shimDir(t, root)
	for name, body := range map[string]string{"az": fakeAz, "ssh": fakeAzureSSH, "scp": fakeVastSCP} {
		gputest.Executable(t, filepath.Join(c.fake, name), body)
	}
	helper := filepath.Join(root, "az-helper")
	binary, _ := os.Executable()
	gputest.Executable(t, helper, "#!/bin/sh\nexec "+shellQuote(binary)+" \"$@\"\n")
	spaced := mkdir(t, filepath.Join(root, "bin with spaces"))
	if err := os.Symlink(filepath.Join(c.fake, "az"), filepath.Join(spaced, "az")); err != nil {
		t.Fatal(err)
	}
	c.respond("account.json", fmt.Sprintf(`{"id": %q, "name": %q, "state": "Enabled", "isDefault": false}`, azureSub, azureSubName))
	c.respond("skus.json", azureSKUs)
	c.respond("usage.json", azureUsage)
	c.respond("vm-create.json", `{"publicIpAddress": "198.51.100.20", "powerState": "VM running",
		"identity": {"systemAssignedIdentity": "99999999-aaaa-bbbb-cccc-dddddddddddd"}}`)
	c.respond("instance-view.json", runningView)
	c.respond("resources.json", `[{"type": "Microsoft.Storage/storageAccounts", "name": "other", "resourceGroup": "keep-me", "tags": {}}]`)
	gputest.Write(t, filepath.Join(c.fake, "responses/probe.txt"), azureProbeReady)
	c.config = filepath.Join(c.home, ".config/azure-llm/config.toml")
	c.pin(azureSub, azureSubName, "")
	c.port = closedPort(t)
	c.env = []string{"HOME=" + c.home, "PATH=" + python + ":" + systemPath(), "PYTHONDONTWRITEBYTECODE=1", "FAKE=" + c.fake,
		"AZ_FAKE_HELPER=" + helper, "AZURE_LLM_AZ=" + filepath.Join(spaced, "az"), "AZURE_LLM_SSH=" + filepath.Join(c.fake, "ssh"),
		"AZURE_LLM_SCP=" + filepath.Join(c.fake, "scp"), "AZURE_LLM_POLL=0", "AZURE_LLM_PORT=" + strconv.Itoa(c.port),
		"AZURE_LLM_CALLER_IP=" + azureCaller, "AZURE_LLM_PRICES_URL=" + pricesServer(t, &c.prices, &c.pricesMutex)}
	return c
}

func (c *azureCase) pin(sub, name, extra string) {
	gputest.Write(c.t, c.config, fmt.Sprintf("subscription = %q\nsubscription_name = %q\n%s", sub, name, extra))
}

func (c *azureCase) respond(name, value string) {
	gputest.Write(c.t, filepath.Join(c.fake, "responses", name), value)
}

// run runs the launcher; extra KEY=VALUE entries are set for this call only.
func (c *azureCase) run(args []string, extra ...string) gputest.Result {
	c.t.Helper()
	return gputest.Run(c.t, withEnv(c.env, extra...), "", "", 120*time.Second,
		append([]string{filepath.Join(azureKit, "azure-llm")}, args...)...)
}

func (c *azureCase) kit(args ...string) gputest.Result { c.t.Helper(); return c.run(args) }

func (c *azureCase) kitInput(stdin string, args ...string) gputest.Result {
	c.t.Helper()
	return gputest.Run(c.t, c.env, stdin, "", 120*time.Second, append([]string{filepath.Join(azureKit, "azure-llm")}, args...)...)
}

func (c *azureCase) log(name string) string { return gputest.Read(c.t, filepath.Join(c.fake, name)) }

func (c *azureCase) azCalls(verb string) []string {
	var out []string
	for _, line := range py.SplitLines(c.log("az.log")) {
		if strings.HasPrefix(line, verb) {
			out = append(out, line)
		}
	}
	return out
}

func (c *azureCase) state() map[string]string {
	return stateFile(c.t, filepath.Join(c.home, ".local/state/azure-llm/session"))
}

func (c *azureCase) initKey() {
	c.t.Helper()
	if gputest.Exists(filepath.Join(c.home, ".local/state/azure-llm/ssh/id_ed25519")) {
		return
	}
	ok(c.t, c.kit("init-key"))
}

// up is `up qwen4-heretic-fp8-1m-pro6000 --hours 2 --yes ARGS`; extra KEY=VALUE entries are set for this call.
func (c *azureCase) up(args []string, extra ...string) gputest.Result {
	c.t.Helper()
	c.initKey()
	return c.run(append([]string{"up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--yes"}, args...), extra...)
}

const azureSessionID = "azure-llm-qwen4-heretic-fp8-1m-pro6000-20261205-120000"

// record is a recorded session, as up leaves it, without running up; values override fields (KEY=VALUE).
func (c *azureCase) record(values ...string) {
	state := filepath.Join(c.home, ".local/state/azure-llm")
	fields := [][2]string{{"id", azureSessionID}, {"subscription", azureSub}, {"region", "northeurope"},
		{"profile", "qwen4-heretic-fp8-1m-pro6000"}, {"size", "Standard_NC36ds_xl_RTXPRO6000BSE_v6"},
		{"priority", "spot"}, {"dph", "0.4331"}, {"deadline", strconv.FormatInt(time.Now().Unix()+3600, 10)}, {"extra", ""},
		{"idle", "30"}, {"user", "azureuser"}, {"ip", "198.51.100.20"}, {"identity", "1"}}
	for _, value := range values {
		key, text, _ := strings.Cut(value, "=")
		replaced := false
		for index := range fields {
			if fields[index][0] == key {
				fields[index][1], replaced = text, true
			}
		}
		if !replaced {
			fields = append(fields, [2]string{key, text})
		}
	}
	var out strings.Builder
	for _, field := range fields {
		out.WriteString(field[0] + "=" + field[1] + "\n")
	}
	gputest.Write(c.t, filepath.Join(state, "session"), out.String())
	gputest.Write(c.t, filepath.Join(state, "ssh/config"), "Host azure-llm\n")
}

// azureLoad is azure_profiles.load(path): the checkout's vast profiles and catalog.
func azureLoad(path string) py.Object {
	return azure.Load(path, filepath.Join(vastKit, "profiles.json"), vastCatalog)
}

func azureEnv(doc py.Object, name, size string, environ ...string) serving.Env {
	return azure.ProfileEnv(doc, name, size, kit.Deps{Environ: environ}.Env())
}

// --- ProfileTests ---------------------------------------------------------------------------

func TestAzureRepositoryProfilesAreValidAndFollowTheirVastProfile(t *testing.T) {
	doc := azureLoad(filepath.Join(azureKit, "profiles.json"))
	for _, name := range at(doc, "profiles").Keys() {
		profile := at(doc, "profiles", name)
		for _, size := range list(profile, "vm_sizes") {
			env := azureEnv(doc, name, py.Str(size))
			base := at(doc, "vast", "profiles", py.Str(py.Get(profile, "vast_profile")))
			served := py.Get(base, "served")
			if served == nil {
				served = py.Get(base, "model")
			}
			if env.Get("VM_SIZE") != size || env.Get("SERVED") != served || env.Get("CTX_PER_SLOT") != py.Str(py.Get(base, "ctx_per_slot")) {
				t.Errorf("%s %v: env %v", name, size, env)
			}
			if env.Get("RUNTIME_KIND") == "llama.cpp" && env.Get("CUDA_ARCH") != py.Str(py.Get(at(doc, "vm_sizes", py.Str(size)), "cuda_arch")) {
				t.Errorf("%s %v: CUDA_ARCH %s", name, size, env.Get("CUDA_ARCH")) // only the size's GPU arch is built
			}
			lacks(t, env.Get("IMAGE"), "latest")
		}
	}
	if py.Get(doc, "region") != "northeurope" {
		t.Errorf("region %v", py.Get(doc, "region"))
	}
}

func TestAzureVllmFP8ProfileRentsOnlySizesWithEnoughHostRAM(t *testing.T) {
	doc := azureLoad(filepath.Join(azureKit, "profiles.json"))
	floor := py.Float(py.Get(at(doc, "vast", "profiles", "qwen4-heretic-fp8-1m-1xpro6000"), "min_container_ram_gb"))
	for _, size := range list(doc, "profiles", "qwen4-heretic-fp8-1m-pro6000", "vm_sizes") {
		if memory := py.Float(py.Get(at(doc, "vm_sizes", py.Str(size)), "memory_gb")); memory < floor {
			t.Errorf("%v: %v GB under %v", size, memory, floor)
		}
	}
}

func TestAzureInvalidProfilesFailClosed(t *testing.T) {
	root := gputest.Root(t)
	good := gputest.Read(t, filepath.Join(azureKit, "profiles.json"))
	p := func(d py.Object, name string) py.Object { return at(d, "profiles", name) }
	cases := map[string]func(py.Object){
		"unknown vast profile": func(d py.Object) { p(d, "qwen4-heretic-q8-1m-a100").Set("vast_profile", "nope") },
		"unknown size":         func(d py.Object) { p(d, "qwen4-heretic-q8-1m-a100").Set("vm_sizes", []any{"Standard_NC999"}) },
		"no sizes":             func(d py.Object) { p(d, "qwen4-heretic-q8-1m-a100").Set("vm_sizes", []any{}) },
		"duplicate size": func(d py.Object) {
			p(d, "qwen4-heretic-q8-1m-a100").Set("vm_sizes", []any{"Standard_NC24ads_A100_v4", "Standard_NC24ads_A100_v4"})
		},
		"GPU arch outside the profile": func(d py.Object) { p(d, "qwen4-heretic-q8-1m-a100").Set("vast_profile", "qwen4-heretic-q8-1x48gb") },
		"host RAM under the profile's floor": func(d py.Object) {
			p(d, "qwen4-heretic-fp8-1m-pro6000").Set("vm_sizes", []any{"Standard_NC24lds_xl_RTXPRO6000BSE_v6"})
		},
		"GPU count mismatch":     func(d py.Object) { at(d, "vm_sizes", "Standard_NC24ads_A100_v4").Set("gpus", number("2")) },
		"unpinned image":         func(d py.Object) { d.Set("image", "microsoft-dsvm:ubuntu-hpc:2404:latest") },
		"root admin":             func(d py.Object) { d.Set("admin_user", "root") },
		"bad region":             func(d py.Object) { d.Set("region", "North Europe") },
		"two arches on one size": func(d py.Object) { at(d, "vm_sizes", "Standard_NC24ads_A100_v4").Set("cuda_arch", "80;90") },
		"bad default":            func(d py.Object) { d.Set("default", "nope") },
		"boolean RAM":            func(d py.Object) { at(d, "vm_sizes", "Standard_NC24ads_A100_v4").Set("memory_gb", true) },
	}
	for label, mutate := range cases {
		path := filepath.Join(root, "profiles.json")
		gputest.Write(t, path, mutated(t, good, mutate))
		if !raises("ValueError", func() { azureLoad(path) }) {
			t.Errorf("%s: no ValueError", label)
		}
	}
}

func TestAzureRuntimeOverrideIsAzureScopedAndKeepsTheKind(t *testing.T) {
	doc := azureLoad(filepath.Join(azureKit, "profiles.json"))
	// A stray vast-llm override never changes an Azure session.
	if got := azureEnv(doc, "qwen4-heretic-q8-1m-pro6000", "", "VAST_LLM_RUNTIME=vllm-0.32.0").Get("RUNTIME_KIND"); got != "llama.cpp" {
		t.Errorf("kind %q", got)
	}
	if !raisesWith("ValueError", "AZURE_LLM_RUNTIME", func() {
		azureEnv(doc, "qwen4-heretic-q8-1m-pro6000", "", "AZURE_LLM_RUNTIME=vllm-0.32.0")
	}) {
		t.Errorf("the override's error does not name AZURE_LLM_RUNTIME")
	}
}

func TestAzurePiProviderListsAzureModelsWithAliases(t *testing.T) {
	doc := azureLoad(filepath.Join(azureKit, "profiles.json"))
	provider := azure.Provider(doc, "18082")
	if py.Get(provider, "baseUrl") != "http://127.0.0.1:18082/v1" {
		t.Errorf("baseUrl %v", py.Get(provider, "baseUrl"))
	}
	models, _ := modelsByID(provider)
	if models["qwen4-35b-a3b-heretic-q8-1m"] == nil || models["qwen4-35b-a3b-heretic-fp8-1m-lane"] == nil {
		t.Fatalf("models %v", models)
	}
	if got := py.Str(py.Get(models["qwen4-35b-a3b-heretic-fp8-1m-lane"], "contextWindow")); got != "262144" {
		t.Errorf("lane window %s", got)
	}
	for id, model := range models {
		if !strings.Contains(py.Str(py.Get(model, "name")), "(Azure)") {
			t.Errorf("%s: name %v", id, py.Get(model, "name"))
		}
	}
}

func TestAzureRetailRowsGiveLinuxSpotAndOnDemandNewestMeter(t *testing.T) {
	prices := azure.VMPrices(gputest.Loads(t, priceItems).([]any))
	if got := prices.Rates["Standard_NC36ds_xl_RTXPRO6000BSE_v6"]; !reflect.DeepEqual(got, map[string]float64{"regular": 2.062, "spot": 0.381058}) {
		t.Errorf("RTX PRO 6000 %v", got)
	}
	if got := prices.Rates["Standard_NC24ads_A100_v4"]; !reflect.DeepEqual(got, map[string]float64{"regular": 4.408, "spot": 0.814598}) {
		t.Errorf("A100 %v", got) // Low Priority skipped
	}
	if azure.DiskTier(180) != "P15" {
		t.Errorf("tier %s", azure.DiskTier(180))
	}
	price := azure.DiskPrice(gputest.Loads(t, diskItems).([]any), "P15")
	if price == nil || *price < 0.0999999 || *price > 0.1000001 {
		t.Errorf("disk price %v", price)
	}
}

func TestAzureVMStateAndLeftoversParseAzOutput(t *testing.T) {
	for view, want := range map[string]string{runningView: "running",
		`{"instanceView": {"statuses": [{"code": "PowerState/deallocated"}]}}`:     "deallocated",
		`{"instanceView": {"statuses": [{"code": "ProvisioningState/deleting"}]}}`: "deleting"} {
		if got := azure.VMState(gputest.Loads(t, view)); got != want {
			t.Errorf("VMState(%s) = %q", view, got)
		}
	}
	rows := gputest.Loads(t, `[{"type": "Microsoft.Network/publicIPAddresses", "name": "pip", "resourceGroup": "AZURE-LLM-X"},
		{"type": "Microsoft.Compute/disks", "name": "osdisk", "resourceGroup": "elsewhere", "tags": {"azure-llm-session": "azure-llm-x"}},
		{"type": "Microsoft.Network/networkInterfaces", "name": "nic", "resourceGroup": "other"}]`)
	if got := azure.Leftovers(rows, "azure-llm-x"); !reflect.DeepEqual(got, []string{"Microsoft.Network/publicIPAddresses pip",
		"Microsoft.Compute/disks osdisk"}) {
		t.Errorf("leftovers %v", got)
	}
}

func TestAzureBackstopTimeIsTenMinutesAfterTheDeadlineInUTC(t *testing.T) {
	if got := azure.GuardTime(1764936000, 1764936000-3600); got != "1210" { // 2025-12-05 12:00 UTC
		t.Errorf("guard time %s", got)
	}
}

func TestAzureBackstopNeverFiresBeforeTheDeadlineAtTheLongestSession(t *testing.T) {
	// The daily UTC time fires next at its first occurrence after it is set: never before the deadline, and at most
	// the backstop delay (plus the minute it is truncated to) after it.
	nextFiring := func(hhmm string, after int64) int64 {
		day := after - after%86400
		at := day + py.Int(hhmm[:2])*3600 + py.Int(hhmm[2:])*60
		if at > after {
			return at
		}
		return at + 86400
	}
	for _, now := range []int64{1764936000, 1764936000 + 37, 1764979199, 1765000000} {
		for _, hours := range []float64{0.1, 1, 12.5, 22.99, azure.MaxHours} {
			deadline := now + int64(hours*3600)
			firing := nextFiring(azure.GuardTime(deadline, float64(now)), now)
			if firing < deadline || firing > deadline+azure.BackstopDelay {
				t.Errorf("now %d hours %v: fires at %d, deadline %d", now, hours, firing, deadline)
			}
		}
	}
	if !raises("ValueError", func() { azure.GuardTime(1764936000+24*3600, 1764936000) }) { // 24 h would wrap
		t.Errorf("a 24 h deadline passed")
	}
	if azure.MaxHours*3600+azure.BackstopDelay >= 24*3600-1800 {
		t.Errorf("the cap leaves no margin")
	}
}

func TestAzureSKUCheckPicksAnUnrestrictedOfferedZone(t *testing.T) {
	size := "Standard_NC36ds_xl_RTXPRO6000BSE_v6"
	skus := gputest.Loads(t, azureSKUs)
	for _, region := range []string{"northeurope", "NorthEurope"} {
		if got := azure.SKUCheck(skus, size, region); got != "2" { // 3 is restricted
			t.Errorf("%s: zone %q", region, got)
		}
	}
	regional := gputest.Loads(t, `[{"name": "`+size+`", "locationInfo": [{"location": "swedencentral", "zones": []}], "restrictions": []}]`)
	if got := azure.SKUCheck(regional, size, "swedencentral"); got != "" { // no zones: none passed
		t.Errorf("regional zone %q", got)
	}
	first := func(restrictions string) []any {
		row := clone(t, skus.([]any)[0]).(py.Object)
		row.Set("restrictions", gputest.Loads(t, restrictions))
		return []any{row}
	}
	every := first(`[{"type": "Zone", "reasonCode": "NotAvailableForSubscription", "restrictionInfo": {"zones": ["2", "3"]}}]`)
	if !raisesWith("ValueError", "restricted in every zone", func() { azure.SKUCheck(every, size, "northeurope") }) {
		t.Errorf("every zone restricted passed")
	}
	located := first(`[{"type": "Location", "reasonCode": "NotAvailableForSubscription"}]`)
	if !raisesWith("ValueError", "NotAvailableForSubscription", func() { azure.SKUCheck(located, size, "northeurope") }) {
		t.Errorf("a location restriction passed")
	}
	if !raisesWith("ValueError", "not offered", func() { azure.SKUCheck([]any{}, size, "northeurope") }) {
		t.Errorf("an unoffered size passed")
	}
}

func TestAzureProfilesPinNoZone(t *testing.T) {
	good := gputest.LoadFile(t, filepath.Join(azureKit, "profiles.json"))
	for _, name := range at(good, "vm_sizes").Keys() {
		if at(good, "vm_sizes", name).Has("zones") {
			t.Errorf("%s pins zones", name)
		}
	}
	at(good, "vm_sizes", "Standard_NC24ads_A100_v4").Set("zones", []any{"2"})
	path := filepath.Join(gputest.Root(t), "profiles.json")
	gputest.JSON(t, path, good)
	if !raisesWith("ValueError", "zones are read from az vm list-skus", func() { azureLoad(path) }) {
		t.Errorf("pinned zones passed")
	}
}

func TestAzurePricePagesNeverLeaveTheAPIHost(t *testing.T) {
	var link string
	port := serveHTTP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := gputest.Dumps(t, py.NewObject("Items", []any{}, "NextPageLink", link))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(200)
		_, _ = io.WriteString(w, data)
	}))
	for _, next := range []string{"file:///etc/passwd", fmt.Sprintf("https://127.0.0.1:%d/prices?page=2", port),
		"http://198.51.100.1/prices?page=2"} {
		link = next
		deps := kit.Deps{Environ: []string{}}.Fill()
		if !raisesWith("ValueError", "another host", func() {
			azure.FetchItems(deps, fmt.Sprintf("http://127.0.0.1:%d/prices", port), "serviceName eq 'Virtual Machines'", 20)
		}) {
			t.Errorf("%s: followed", next)
		}
	}
}

func TestAzurePortErrorNamesTheAzureVariable(t *testing.T) {
	doc := azureLoad(filepath.Join(azureKit, "profiles.json"))
	if !raisesWith("ValueError", "AZURE_LLM_PORT", func() { azure.Provider(doc, "0") }) {
		t.Errorf("the port error does not name AZURE_LLM_PORT")
	}
}

func TestAzureProductionNamesAreRefusedAbbreviatedToo(t *testing.T) {
	account := func(name string) py.Object { return py.NewObject("id", azureSub, "name", name, "state", "Enabled") }
	for _, name := range []string{"Contoso Prod", "PROD", "contoso-prod-eu", "my_prod", "Production"} {
		if !raisesWith("ValueError", "production", func() {
			azure.CheckAccount(account(name), serving.NewEnv("SUBSCRIPTION", azureSub, "SUBSCRIPTION_NAME", name))
		}) {
			t.Errorf("%q passed", name)
		}
	}
	for _, name := range []string{"Product Dev", "Example Dev", "Reproducibility"} {
		if err := py.Catch(func() {
			azure.CheckAccount(account(name), serving.NewEnv("SUBSCRIPTION", azureSub, "SUBSCRIPTION_NAME", name))
		}); err != nil {
			t.Errorf("%q refused: %v", name, err)
		}
	}
}

func TestAzureCloudInitPreparesWhatTheSharedScriptsNeed(t *testing.T) {
	doc := azureLoad(filepath.Join(azureKit, "profiles.json"))
	text := azure.CloudInit(doc)
	if !strings.HasPrefix(text, "#cloud-config\n") {
		t.Errorf("no cloud-config header")
	}
	for _, want := range []string{"supervisor", "python3-venv", "cmake", "build-essential", "/var/lib/azure-llm-ready",
		"[/usr/local/sbin/azure-llm-workspace, azureuser]"} {
		contains(t, text, want)
	}
	script := filepath.Join(gputest.Root(t), "workspace.sh")
	gputest.Write(t, script, azure.Workspace)
	ok(t, gputest.Run(t, []string{"PATH=" + systemPath()}, "", "", 30*time.Second, "bash", "-n", script))
}

// --- SubscriptionTests: the pinned subscription: every az call names it, and the kit refuses to create anything
// without it or in a production subscription.

func (c *azureCase) assertRefused(result gputest.Result, needle string) {
	c.t.Helper()
	failed(c.t, result)
	contains(c.t, result.Stderr, needle)
	contains(c.t, result.Stderr, "nothing was created")
	for _, verb := range []string{"group create", "network nsg", "vm create", "role assignment"} {
		if calls := c.azCalls(verb); len(calls) != 0 {
			c.t.Errorf("%s: %v", verb, calls)
		}
	}
	if len(c.state()) != 0 {
		c.t.Errorf("state %v", c.state())
	}
}

func TestAzureMissingConfigRefusesBeforeAnyAzCall(t *testing.T) {
	c := newAzure(t)
	_ = os.Remove(c.config)
	c.assertRefused(c.up(nil), "no subscription pinned")
	if c.log("az.log") != "" {
		t.Errorf("az called: %s", c.log("az.log"))
	}
}

func TestAzureEmptyTemplateRefuses(t *testing.T) {
	c := newAzure(t)
	gputest.Write(t, c.config, gputest.Read(t, filepath.Join(azureKit, "config.example.toml")))
	c.assertRefused(c.up(nil), "set subscription and subscription_name")
	if c.log("az.log") != "" {
		t.Errorf("az called: %s", c.log("az.log"))
	}
}

func TestAzureProductionNameInConfigRefusesBeforeAnyAzCall(t *testing.T) {
	c := newAzure(t)
	for _, name := range []string{"Contoso Production", "PRODUCTION", "prod-Production-eu", "Contoso Prod"} {
		c.pin(azureSub, name, "")
		c.assertRefused(c.up(nil), "refusing a production subscription")
		if c.log("az.log") != "" {
			t.Errorf("%s: az called", name)
		}
	}
}

func TestAzureProductionNameReportedByAzureRefuses(t *testing.T) {
	c := newAzure(t)
	c.respond("account.json", fmt.Sprintf(`{"id": %q, "name": "Contoso Production", "state": "Enabled"}`, azureSub))
	c.assertRefused(c.up(nil), "refusing a production subscription")
}

func TestAzureOtherSubscriptionOrRenamedOneRefuses(t *testing.T) {
	c := newAzure(t)
	c.respond("account.json", fmt.Sprintf(`{"id": "99999999-1111-2222-3333-444444444444", "name": %q, "state": "Enabled"}`, azureSubName))
	c.assertRefused(c.up(nil), "another subscription than the pinned one")
	c.respond("account.json", fmt.Sprintf(`{"id": %q, "name": "Renamed", "state": "Enabled"}`, azureSub))
	c.assertRefused(c.up(nil), "is now named")
}

func TestAzureNonGUIDOrUnparsableConfigRefuses(t *testing.T) {
	c := newAzure(t)
	c.pin("Example Dev", azureSubName, "")
	c.assertRefused(c.up(nil), "must be the subscription ID")
	gputest.Write(t, c.config, "subscription = [")
	c.assertRefused(c.up(nil), "not valid TOML")
}

var (
	_ = slices.Contains[[]string]
	_ = time.Now
)

func TestAzureLoggedOutAzRefuses(t *testing.T) {
	c := newAzure(t)
	_ = os.Remove(filepath.Join(c.fake, "responses/account.json"))
	c.assertRefused(c.up(nil), "az login")
}

func TestAzureEveryAzCallNamesThePinnedSubscription(t *testing.T) {
	c := newAzure(t)
	ok(t, c.up(nil))
	calls := py.SplitLines(c.log("az.log"))
	if len(calls) <= 8 {
		t.Errorf("%d az calls", len(calls))
	}
	for _, call := range calls {
		contains(t, call, "--subscription "+azureSub)
	}
	if c.state()["subscription"] != azureSub {
		t.Errorf("state %v", c.state())
	}
}

var outputFlag = regexpMust(` -o (json|tsv|none) `)

func TestAzureEveryAzCallNamesItsOutputAndIgnoresConfiguredDefaults(t *testing.T) {
	// A user's core.output (table, yaml, none...) or default group never changes what the kit parses or scopes.
	c := newAzure(t)
	defaults := []string{"AZURE_CORE_OUTPUT=table", "AZURE_DEFAULTS_GROUP=other-rg", "AZURE_DEFAULTS_LOCATION=westus"}
	c.respond("resources.json", `[]`)
	ok(t, c.up(nil, defaults...))
	status := c.run([]string{"status"}, defaults...)
	ok(t, status)
	contains(t, status.Stdout, ": running,")
	down := c.run([]string{"down", "--yes"}, defaults...)
	ok(t, down)
	contains(t, down.Stdout, "no disk, NIC, public IP or other resource of the session is left")
	calls := py.SplitLines(c.log("az.log"))
	contains(t, strings.Join(calls, "\n"), "group exists")
	for _, call := range calls {
		if !outputFlag.MatchString(call) {
			t.Errorf("no output flag: %s", call)
		}
	}
	for _, line := range py.SplitLines(c.log("az-defaults.log")) {
		if line != "" {
			t.Errorf("a default group reached az: %q", line)
		}
	}
}

func TestAzureStatusAndDownRefuseASessionOfAnotherSubscription(t *testing.T) {
	c := newAzure(t)
	c.record("subscription=99999999-1111-2222-3333-444444444444")
	for _, args := range [][]string{{"status"}, {"down", "--yes"}} {
		result := c.kit(args...)
		failed(t, result)
		contains(t, result.Stderr, "another subscription")
	}
	if calls := c.azCalls("group delete"); len(calls) != 0 {
		t.Errorf("deleted: %v", calls)
	}
}

// --- LauncherTests --------------------------------------------------------------------------

func TestAzureOffersReadsPublicPricesWithoutAz(t *testing.T) {
	c := newAzure(t)
	result := c.kit("offers", "qwen4-heretic-fp8-1m-pro6000", "3")
	ok(t, result)
	if c.log("az.log") != "" {
		t.Errorf("az called")
	}
	line := ""
	for _, item := range py.SplitLines(result.Stdout) {
		if strings.HasPrefix(item, "Standard_NC36ds_xl") {
			line = item
			break
		}
	}
	contains(t, line, "0.381")
	contains(t, line, "2.062")
	contains(t, result.Stdout, "P15 Premium SSD for 180 GB at $0.100/h")
	c.pricesMutex.Lock()
	defer c.pricesMutex.Unlock()
	if !slices.ContainsFunc(c.prices, func(query string) bool {
		return strings.Contains(query, "northeurope") && strings.Contains(query, "Standard_NC72lds_xl_RTXPRO6000BSE_v6")
	}) {
		t.Errorf("queries %v", c.prices)
	}
	if !slices.Contains(c.prices, "page2") { // NextPageLink followed
		t.Errorf("the next page was not read: %v", c.prices)
	}
}

func TestAzureOffersFollowsTheConfigRegion(t *testing.T) {
	c := newAzure(t)
	c.pin(azureSub, azureSubName, "region = \"swedencentral\"\n")
	result := c.kit("offers")
	ok(t, result)
	contains(t, result.Stdout, "in swedencentral")
}

func TestAzureUpRequiresAShortDeadlineTheKeyAndConfirmation(t *testing.T) {
	c := newAzure(t)
	for _, hours := range []string{"", "0", "0.0", "23.01", "24", "25", "abc"} {
		args := []string{"up", "qwen4-heretic-fp8-1m-pro6000"}
		if hours != "" {
			args = append(args, "--hours", hours)
		}
		result := c.kit(append(args, "--yes")...)
		failed(t, result)
		contains(t, result.Stderr, "between 0 and 23 hours")
	}
	contains(t, c.kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--yes").Stderr, "init-key")
	c.initKey()
	contains(t, c.kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2").Stderr, "confirmation needs a terminal")
	if calls := c.azCalls("group create"); len(calls) != 0 {
		t.Errorf("created: %v", calls)
	}
}

func TestAzureUpSpotCreatesOneTaggedGroupWithSSHFromTheCallerOnly(t *testing.T) {
	c := newAzure(t)
	result := c.up(nil)
	ok(t, result)
	state := c.state()
	group := state["id"]
	if !strings.HasPrefix(group, "azure-llm-qwen4-heretic-fp8-1m-pro6000-") || state["priority"] != "spot" {
		t.Errorf("state %v", state)
	}
	create := c.azCalls("group create")[0]
	contains(t, create, "-n "+group+" -l northeurope")
	contains(t, create, "azure-llm-session="+group)
	rule := c.azCalls("network nsg rule create")[0]
	contains(t, rule, "--source-address-prefixes "+azureCaller+"/32")
	contains(t, rule, "--destination-port-ranges 22")
	vm := c.azCalls("vm create")[0]
	for _, flag := range []string{"--priority Spot --eviction-policy Delete --max-price -1", "--size Standard_NC36ds_xl_RTXPRO6000BSE_v6",
		"--zone 2", "--image microsoft-dsvm:ubuntu-hpc:2404:24.04.2026110201", "--nsg azure-llm-nsg",
		"--os-disk-delete-option Delete", "--nic-delete-option Delete", "--assign-identity [system]",
		"--authentication-type ssh", "--os-disk-size-gb 180", "--security-type Standard"} {
		contains(t, vm, flag)
	}
	contains(t, c.azCalls("role assignment create")[0], "--role Contributor --scope /subscriptions/"+azureSub+"/resourceGroups/"+group)
	if n := len(c.azCalls("vm auto-shutdown")); n != 1 {
		t.Errorf("%d backstops", n)
	}
	contains(t, c.azCalls("vm list-skus")[0], "--all")
	if state["zone"] != "2" {
		t.Errorf("zone %q", state["zone"])
	}
	contains(t, c.log("ssh.log"), "arm-guard-azure.sh /subscriptions/"+azureSub+"/resourceGroups/"+group+" azure-llm "+state["deadline"]+" 30")
	contains(t, result.Stdout, "guard: armed")
	contains(t, result.Stdout, "ready: azure/qwen4-35b-a3b-heretic-fp8-1m")
	contains(t, result.Stdout, "azure/qwen4-35b-a3b-heretic-fp8-1m-orch azure/qwen4-35b-a3b-heretic-fp8-1m-lane")
	entries, _ := os.ReadDir(filepath.Join(c.fake, "pushed"))
	pushed := map[string]bool{}
	for _, entry := range entries {
		pushed[entry.Name()] = true
	}
	for _, name := range []string{"setup.sh", "serve.sh", "probe.sh", "sv.sh", "fetch.py", "watch.py", "azure_guard.py",
		"arm-guard-azure.sh", "setup.env", "serve.env", "manifest.json"} {
		if !pushed[name] {
			t.Errorf("%s not pushed", name)
		}
	}
	if pushed["guard.py"] { // the shared watch, never Vast's guard, on an Azure VM
		t.Errorf("Vast's guard pushed")
	}
	contains(t, gputest.Read(t, filepath.Join(c.fake, "pushed/serve.env")), "qwen4-35b-a3b-heretic-fp8-1m-orch")
	config := gputest.Read(t, filepath.Join(c.home, ".local/state/azure-llm/ssh/config"))
	contains(t, config, "HostName 198.51.100.20")
	contains(t, config, "User azureuser")
}

func TestAzureUpOnDemandRentsRegularPriority(t *testing.T) {
	c := newAzure(t)
	result := c.up([]string{"--on-demand"})
	ok(t, result)
	vm := c.azCalls("vm create")[0]
	contains(t, vm, "--priority Regular")
	lacks(t, vm, "Spot")
	lacks(t, vm, "--eviction-policy")
	if c.state()["priority"] != "regular" {
		t.Errorf("priority %q", c.state()["priority"])
	}
	lacks(t, result.Stdout, "spot: Azure may evict")
}

func TestAzureSpotPriceCapAndItsLimits(t *testing.T) {
	c := newAzure(t)
	c.initKey()
	for _, price := range []string{"0", "0.0", "-2", "abc"} {
		contains(t, c.kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--max-price", price, "--yes").Stderr,
			"--max-price takes USD per hour above 0")
	}
	if c.log("az.log") != "" { // refused before any az call
		t.Errorf("az called")
	}
	ok(t, c.up([]string{"--max-price", "0.5"}))
	contains(t, c.azCalls("vm create")[0], "--max-price 0.5")
	contains(t, c.kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--on-demand", "--max-price", "1", "--yes").Stderr,
		"for spot VMs only")
}

func backstopFlag(deadline int64) string {
	return "--time " + time.Unix(deadline+600, 0).UTC().Format("1504")
}

func TestAzureLongestSessionSetsABackstopAfterItsDeadline(t *testing.T) {
	c := newAzure(t)
	c.initKey()
	ok(t, c.kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "23", "--yes"))
	deadline := py.Int(c.state()["deadline"])
	if deadline-time.Now().Unix() > 23*3600 {
		t.Errorf("deadline %d", deadline)
	}
	contains(t, c.azCalls("vm auto-shutdown")[0], backstopFlag(deadline))
}

func TestAzureVMCreateStderrIsNeverParsed(t *testing.T) {
	c := newAzure(t)
	result := c.up(nil, "FAKE_VM_CREATE_WARN=1")
	ok(t, result)
	contains(t, result.Stderr, "[azure-llm] az: WARNING: a notice az writes on stderr")
	if c.state()["ip"] != "198.51.100.20" {
		t.Errorf("ip %q", c.state()["ip"])
	}
	contains(t, result.Stdout, "guard: armed")
}

func TestAzureUnreadableCreateOutputReadsTheVMBackOrDeletesIt(t *testing.T) {
	// The VM exists and bills: its IP comes from az vm show, and the guard is armed as usual.
	c := newAzure(t)
	result := c.up(nil, "FAKE_VM_CREATE_GARBLED=1")
	ok(t, result)
	if c.state()["ip"] != "198.51.100.21" {
		t.Errorf("ip %q", c.state()["ip"])
	}
	if len(c.azCalls("role assignment create")) == 0 {
		t.Errorf("no role assignment")
	}
	contains(t, result.Stdout, "guard: armed")
	// Nor can az show it: never left running unguarded, the session is deleted and read back empty.
	_ = os.Remove(filepath.Join(c.home, ".local/state/azure-llm/session"))
	c.respond("resources.json", `[]`)
	result = c.up(nil, "FAKE_VM_CREATE_GARBLED=1", "FAKE_VM_SHOW_FAIL=1")
	failed(t, result)
	contains(t, result.Stderr, "its public IP could not be read: the session was deleted")
	if n := len(c.azCalls("group delete")); n != 1 {
		t.Errorf("%d deletes", n)
	}
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
}

func TestAzureLlamaProfileBuildsOnlyTheSizeArch(t *testing.T) {
	c := newAzure(t)
	c.initKey()
	ok(t, c.kit("up", "qwen4-heretic-q8-1m-pro6000", "--hours", "1", "--size", "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "--yes"))
	contains(t, gputest.Read(t, filepath.Join(c.fake, "pushed/setup.env")), "CUDA_ARCH=120")
	contains(t, c.azCalls("vm create")[0], "--size Standard_NC36ds_xl_RTXPRO6000BSE_v6")
	_ = os.Remove(filepath.Join(c.home, ".local/state/azure-llm/session"))
	contains(t, c.kit("up", "qwen4-heretic-q8-1m-pro6000", "--hours", "1", "--size", "Standard_NC24ads_A100_v4", "--yes").Stderr,
		"runs on")
}

// usageWith is the fake usage with each row whose name passes match given limit.
func usageWith(t *testing.T, match func(string) bool, limit string) string {
	rows := gputest.Loads(t, azureUsage).([]any)
	for _, row := range rows {
		if match(py.Str(py.Get(at(row, "name"), "value"))) {
			row.(py.Object).Set("limit", number(limit))
		}
	}
	return gputest.Dumps(t, rows)
}

func TestAzureUnavailableSizeOrMissingQuotaCreatesNothing(t *testing.T) {
	// az hides restricted sizes without --all: the reason shows only because up asks for all of them.
	c := newAzure(t)
	c.respond("skus.json", `[{"name": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "locationInfo": [{"location": "northeurope", "zones": ["2"]}],
		"restrictions": [{"type": "Location", "reasonCode": "NotAvailableForSubscription", "restrictionInfo": {"locations": ["northeurope"]}}]}]`)
	contains(t, c.up(nil).Stderr, "NotAvailableForSubscription")
	if len(c.azCalls("group create")) != 0 {
		t.Errorf("created")
	}
	first := clone(t, gputest.Loads(t, azureSKUs).([]any)[0]).(py.Object)
	first.Set("restrictions", gputest.Loads(t, `[{"type": "Zone", "reasonCode": "NotAvailableForSubscription", "restrictionInfo": {"zones": ["2", "3"]}}]`))
	c.respond("skus.json", gputest.Dumps(t, []any{first}))
	contains(t, c.up(nil).Stderr, "restricted in every zone")
	if len(c.azCalls("group create")) != 0 {
		t.Errorf("created")
	}
	c.respond("skus.json", azureSKUs)
	c.respond("usage.json", usageWith(t, func(name string) bool { return name == "lowPriorityCores" }, "3"))
	contains(t, c.kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--yes").Stderr,
		"quota lowPriorityCores has 3 free vCPUs, the size needs 36")
	if len(c.azCalls("group create")) != 0 || len(c.state()) != 0 {
		t.Errorf("created")
	}
}

func TestAzureOnDemandChecksTheFamilyQuota(t *testing.T) {
	c := newAzure(t)
	c.respond("usage.json", usageWith(t, func(name string) bool { return strings.HasPrefix(name, "StandardNCds") }, "0"))
	ok(t, c.up(nil)) // spot draws on the low-priority quota only
	_ = os.Remove(filepath.Join(c.home, ".local/state/azure-llm/session"))
	contains(t, c.kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--on-demand", "--yes").Stderr,
		"quota StandardNCdsRTXPRO6000BSEv6XLFamily has 0 free vCPUs")
}

func TestAzureFailedVMCreatePointsToDown(t *testing.T) {
	c := newAzure(t)
	result := c.up(nil, "FAKE_VM_CREATE_FAIL=1")
	failed(t, result)
	contains(t, result.Stderr, "SkuNotAvailable")
	contains(t, result.Stderr, "azure-llm down")
	if !strings.HasPrefix(c.state()["id"], "azure-llm-") { // recorded: down removes the group
		t.Errorf("state %v", c.state())
	}
}

func TestAzureUpFailsClosedWhenGuardCannotAuthenticate(t *testing.T) {
	// fable-b #7 & carbon-b F10: an unguarded paid Azure VM must not exit 0 or report ready.
	c := newAzure(t)
	for _, item := range []struct {
		label string
		extra []string
	}{{"missing role assignment", []string{"FAKE_ROLE_RC=1", "FAKE_GUARD_RC=1"}},
		{"identity status check fails", []string{"FAKE_GUARD_RC=1"}}} {
		for _, path := range []string{filepath.Join(c.home, ".local/state/azure-llm/session"), filepath.Join(c.fake, "deleted"),
			filepath.Join(c.fake, "az.log"), filepath.Join(c.fake, "ssh.log")} {
			_ = os.Remove(path)
		}
		c.respond("resources.json", `[]`)
		result := c.up(nil, item.extra...)
		failed(t, result)
		lacks(t, result.Stdout, "ready:")
		lacks(t, c.log("ssh.log"), "setup.sh")
		contains(t, strings.ToLower(result.Stdout+result.Stderr), "guard")
		if len(c.azCalls("group delete")) == 0 && c.state()["id"] == "" {
			t.Errorf("%s: an unguarded VM must either be deleted or remain recorded for azure-llm down", item.label)
		}
	}
}

func TestAzureFailedGuardArmingStops(t *testing.T) {
	c := newAzure(t)
	result := c.up(nil, "FAKE_ARM_FAIL=1")
	failed(t, result)
	contains(t, result.Stderr, "guard: arming failed on the VM: supervisord did not start")
}

func TestAzureSpotEvictionDuringSetupIsReportedAndCleaned(t *testing.T) {
	c := newAzure(t)
	c.respond("resources.json", `[]`)
	result := c.up(nil, "FAKE_EVICT=1", "AZURE_LLM_LOST_MIN=0")
	failed(t, result)
	contains(t, result.Stdout, "Azure evicted the spot VM")
	contains(t, result.Stderr, "the VM was evicted or deleted before the model answered")
	if n := len(c.azCalls("group delete")); n != 1 {
		t.Errorf("%d deletes", n)
	}
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
}

func TestAzureStatusReportsEvictionAndAGoneGroup(t *testing.T) {
	c := newAzure(t)
	c.record()
	gputest.Write(t, filepath.Join(c.fake, "vm-evicted"), "")
	result := c.kit("status")
	ok(t, result)
	contains(t, result.Stdout, ": vm-gone,")
	contains(t, result.Stdout, "Azure evicted the spot VM (policy Delete)")
	if len(c.azCalls("group delete")) != 0 { // status only reports
		t.Errorf("status deleted")
	}
	gputest.Write(t, filepath.Join(c.fake, "group-gone"), "")
	contains(t, c.kit("status").Stdout, "the guard deleted it")
}

func TestAzureAnAzErrorIsNeverReadAsAnEviction(t *testing.T) {
	c := newAzure(t)
	c.record()
	result := c.run([]string{"status"}, "FAKE_VIEW_FLAKY=1")
	contains(t, result.Stdout, ": unknown,")
	lacks(t, result.Stdout, "evicted")
	// Other "...NotFound" errors (subscription, host) are not the VM or its group being gone.
	gputest.Write(t, filepath.Join(c.fake, "group-gone"), "")
	for _, message := range []string{"ERROR: (SubscriptionNotFound) The subscription could not be found.",
		"ERROR: HostNotFound: management.azure.com", "ERROR: (ParentResourceNotFound) Code: ParentResourceNotFound"} {
		result := c.run([]string{"status"}, "FAKE_VIEW_ERROR="+message)
		contains(t, result.Stdout, ": unknown,")
		if len(c.state()) == 0 {
			t.Errorf("%s: the record was dropped", message)
		}
	}
	if calls := c.azCalls("group exists"); len(calls) != 0 {
		t.Errorf("group exists asked: %v", calls)
	}
	_ = os.Remove(filepath.Join(c.fake, "group-gone"))
	// Lost over SSH during up while az cannot read the VM: report and stop, never delete.
	_ = os.Remove(filepath.Join(c.home, ".local/state/azure-llm/session"))
	result = c.up(nil, "FAKE_LOSE_SSH=1", "AZURE_LLM_LOST_MIN=0")
	failed(t, result)
	contains(t, result.Stderr, "has not answered over SSH")
	contains(t, result.Stderr, "(Azure: unknown")
	if len(c.azCalls("group delete")) != 0 || len(c.state()) == 0 {
		t.Errorf("deleted or dropped: %v", c.state())
	}
}

func TestAzureStatusReportsADeallocatedVMAsStillBillingStorage(t *testing.T) {
	c := newAzure(t)
	c.record()
	c.respond("instance-view.json", `{"instanceView": {"statuses": [{"code": "PowerState/deallocated"}]}}`)
	contains(t, c.kit("status").Stdout, "the disk and public IP still bill")
}

func TestAzureDownDeletesTheGroupAndReadsBackNothingIsLeft(t *testing.T) {
	c := newAzure(t)
	c.record()
	group := c.state()["id"]
	result := c.kit("down", "--yes")
	ok(t, result)
	contains(t, c.azCalls("group delete")[0], "-n "+group+" --yes --no-wait --force-deletion-types Microsoft.Compute/virtualMachines")
	if len(c.azCalls("group exists")) == 0 || len(c.azCalls("resource list")) == 0 {
		t.Errorf("not read back")
	}
	contains(t, result.Stdout, "no disk, NIC, public IP or other resource of the session is left")
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
}

// PR #326 review #1: whatever the caller's PATH (system directories only), the launcher finds its Go binary loomgpu in
// ~/.local/bin, so down checks the pinned subscription, deletes the group and reads back that nothing is left.
func TestAzureDownFindsTheInstalledCommandsWithASystemPathOnly(t *testing.T) {
	c := newAzure(t)
	c.record()
	group := c.state()["id"]
	installedCommand(t, c.home, "loomgpu")
	c.env = withEnv(c.env, "PATH="+systemPath())
	result := c.kit("down", "--yes")
	ok(t, result)
	lacks(t, result.Stderr, "command not found")
	if calls := c.azCalls("group delete"); len(calls) != 1 || !strings.Contains(calls[0], "-n "+group+" ") {
		t.Errorf("group delete calls %v", calls)
	}
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
}

// A missing Go binary stops the launcher loudly before anything runs (PR #326 re-review #2; one binary since #334):
// up creates nothing without loomgpu, and down keeps the record without it (loomgpu profiles azure: the pinned
// subscription, the leftover check), then deletes with it. The former command names alone are not loomgpu.
func TestAzureWithoutItsGoCommandsStopsBeforeCreatingAndKeepsTheRecord(t *testing.T) {
	c := newAzure(t)
	c.initKey()
	c.env = withEnv(c.env, "PATH="+systemPath())
	for _, name := range []string{"gpu-helper", "gpu-bench", "azure-profiles"} {
		installedCommand(t, c.home, name)
	}
	result := c.up(nil)
	failed(t, result)
	contains(t, result.Stderr, "missing the kit's Go commands: loomgpu (not on PATH")
	contains(t, result.Stderr, "install --yes --components azure-llm")
	if c.log("az.log") != "" {
		t.Errorf("az ran: %s", c.log("az.log"))
	}
	installedCommand(t, c.home, "loomgpu")
	ok(t, c.up(nil))
	if len(c.azCalls("vm create")) != 1 {
		t.Errorf("vm create calls %v", c.azCalls("vm create"))
	}
	group := c.state()["id"]
	uninstalledCommand(t, c.home, "loomgpu")
	result = c.kit("down", "--yes")
	failed(t, result)
	contains(t, result.Stderr, "missing the kit's Go commands: loomgpu (not on PATH")
	if len(c.azCalls("group delete")) != 0 || c.state()["id"] != group {
		t.Errorf("deleted %v, state %v", c.azCalls("group delete"), c.state())
	}
	installedCommand(t, c.home, "loomgpu")
	for _, name := range []string{"gpu-helper", "gpu-bench", "azure-profiles"} {
		uninstalledCommand(t, c.home, name)
	}
	result = c.kit("down", "--yes")
	ok(t, result)
	lacks(t, result.Stderr, "command not found")
	if calls := c.azCalls("group delete"); len(calls) != 1 || !strings.Contains(calls[0], "-n "+group+" ") {
		t.Errorf("group delete calls %v", calls)
	}
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
}

// The read-only and running-session subcommands check loomgpu only where they run it (PR #326 re-review #2): status,
// offers and allow-ip (loomgpu profiles azure), idle (loomgpu helper), extend (both) and bench (loomgpu bench); tunnel,
// logs and ssh none.
func TestAzureReadOnlyAndSessionSubcommandsCheckOnlyTheirGoCommands(t *testing.T) {
	c := newAzure(t)
	c.record()
	c.env = withEnv(c.env, "PATH="+systemPath())
	for _, args := range [][]string{{"status"}, {"offers", "qwen4-heretic-fp8-1m-pro6000", "3"}, {"idle", "0"},
		{"extend", "1", "--yes"}, {"bench"}} {
		result := c.kit(args...)
		failed(t, result)
		contains(t, result.Stderr, "missing the kit's Go commands: loomgpu (not on PATH")
	}
	if c.log("az.log") != "" {
		t.Errorf("az ran: %s", c.log("az.log"))
	}
	logs := c.kit("logs", "5")
	ok(t, logs)
	lacks(t, logs.Stderr, "missing the kit's Go commands")
	installedCommand(t, c.home, "loomgpu")
	result := c.kit("status")
	ok(t, result)
	contains(t, result.Stdout, "session "+azureSessionID)
	ok(t, c.kit("offers", "qwen4-heretic-fp8-1m-pro6000", "3"))
	ok(t, c.kit("idle", "0"))
	if c.state()["idle"] != "0" {
		t.Errorf("idle %q", c.state()["idle"])
	}
}

func TestAzureDownKeepsTheRecordWhenSomethingIsLeft(t *testing.T) {
	c := newAzure(t)
	c.record()
	group := c.state()["id"]
	c.respond("resources.json", `[{"type": "Microsoft.Network/publicIPAddresses", "name": "azure-llmPublicIP",
		"resourceGroup": "else", "tags": {"azure-llm-session": "`+group+`"}}]`)
	result := c.kit("down", "--yes")
	failed(t, result)
	contains(t, result.Stderr, "Microsoft.Network/publicIPAddresses azure-llmPublicIP")
	if c.state()["id"] != group {
		t.Errorf("state %v", c.state())
	}
}

func TestAzureDownChecksTheWholeSubscriptionOrSaysItCouldNot(t *testing.T) {
	c := newAzure(t)
	c.record()
	group := c.state()["id"]
	// A configured default group never narrows the leftover check: a tagged disk elsewhere is still found.
	c.respond("resources.json", `[{"type": "Microsoft.Compute/disks", "name": "osdisk", "resourceGroup": "elsewhere",
		"tags": {"azure-llm-session": "`+group+`"}}]`)
	result := c.run([]string{"down", "--yes"}, "AZURE_DEFAULTS_GROUP=other-rg")
	failed(t, result)
	contains(t, result.Stderr, "Microsoft.Compute/disks osdisk")
	lacks(t, c.log("az.log"), "-g other-rg")
	if len(c.state()) == 0 {
		t.Errorf("the record was dropped")
	}
	// A failed list is reported as unverified, never as an empty list of leftovers.
	result = c.run([]string{"down", "--yes"}, "FAKE_LIST_FAIL=1")
	failed(t, result)
	contains(t, result.Stderr, "could not list the subscription's resources to check for leftovers")
	lacks(t, result.Stderr, "these resources of the session remain")
	if len(c.state()) == 0 {
		t.Errorf("the record was dropped")
	}
}

func TestAzureDownKeepsTheRecordWhileTheGroupStillExists(t *testing.T) {
	c := newAzure(t)
	c.record()
	result := c.run([]string{"down", "--yes"}, "FAKE_GROUP_STAYS=1", "AZURE_LLM_DELETE_POLLS=2")
	failed(t, result)
	contains(t, result.Stderr, "still exists")
	if len(c.state()) == 0 {
		t.Errorf("the record was dropped")
	}
}

func TestAzureDownNeedsConfirmationAndASession(t *testing.T) {
	c := newAzure(t)
	contains(t, c.kit("down", "--yes").Stderr, "no recorded session")
	c.record()
	contains(t, c.kit("down").Stderr, "confirmation needs a terminal")
	if len(c.azCalls("group delete")) != 0 {
		t.Errorf("deleted without confirmation")
	}
}

func TestAzureExtendMovesGuardBackstopAndTagWithin24Hours(t *testing.T) {
	c := newAzure(t)
	c.record()
	deadline := py.Int(c.state()["deadline"])
	ok(t, c.kit("extend", "2", "--yes"))
	moved := deadline + 7200
	if got := py.Int(c.state()["deadline"]); got != moved {
		t.Errorf("deadline %d, want %d", got, moved)
	}
	contains(t, c.log("ssh.log"), fmt.Sprintf("azure-llm %d", moved))
	contains(t, c.azCalls("vm auto-shutdown")[0], "--time "+azure.GuardTime(moved, float64(time.Now().Unix())))
	contains(t, c.azCalls("group update")[0], fmt.Sprintf("tags.azure-llm-deadline=%d", moved))
	for _, hours := range []string{"24", "0", "0.0", "-1"} {
		result := c.kit("extend", hours, "--yes")
		failed(t, result)
		contains(t, result.Stderr, "within 23 h")
	}
	// 1 h left + 22.5 h would pass 23 h from now: refused before anything moves.
	contains(t, c.kit("extend", "22.5", "--yes").Stderr, "the deadline stays within 23 h from now")
	if got := py.Int(c.state()["deadline"]); got != moved {
		t.Errorf("deadline moved to %d", got)
	}
}

func TestAzureExtendWithAnUnknownPriceSaysSo(t *testing.T) {
	c := newAzure(t)
	c.record("dph=?")
	result := c.kit("extend", "1", "--yes")
	ok(t, result)
	contains(t, result.Stdout, "extend by 1 h: price unknown")
	lacks(t, result.Stdout, "$0.00")
}

func TestAzureIdleUpdatesTheGuard(t *testing.T) {
	c := newAzure(t)
	c.record()
	result := c.kit("idle", "0")
	ok(t, result)
	if c.state()["idle"] != "0" {
		t.Errorf("idle %q", c.state()["idle"])
	}
	contains(t, result.Stdout, "never when idle")
}

func TestAzureAllowIPMovesTheSSHRule(t *testing.T) {
	c := newAzure(t)
	c.record()
	ok(t, c.run([]string{"allow-ip"}, "AZURE_LLM_CALLER_IP=192.0.2.9"))
	contains(t, c.azCalls("network nsg rule update")[0], "--source-address-prefixes 192.0.2.9/32")
}

func TestAzureQuotaListsSpotAndRegularPerSize(t *testing.T) {
	c := newAzure(t)
	result := c.kit("quota", "qwen4-heretic-q8-1m-a100")
	ok(t, result)
	contains(t, result.Stdout, "Standard_NC24ads_A100_v4 spot: ok")
	contains(t, result.Stdout, "Standard_NC24ads_A100_v4 regular: quota StandardNCADSA100v4Family has 0 free vCPUs")
}

func TestAzurePiSyncIsAdditive(t *testing.T) {
	c := newAzure(t)
	agent := mkdir(t, filepath.Join(c.home, ".pi/agent"))
	gputest.Write(t, filepath.Join(agent, "models.json"), `{"providers": {"zai": {"apiKey": "keep-me"}, "azure": {"apiKey": "mine"}}}`)
	ok(t, c.kit("pi-sync"))
	providers := at(gputest.LoadFile(t, filepath.Join(agent, "models.json")), "providers")
	if !py.Eq(py.Get(providers, "zai"), py.NewObject("apiKey", "keep-me")) || py.Get(at(providers, "azure"), "apiKey") != "mine" {
		t.Errorf("providers %v", providers)
	}
	if got := py.Get(at(providers, "azure"), "baseUrl"); got != fmt.Sprintf("http://127.0.0.1:%d/v1", c.port) {
		t.Errorf("baseUrl %v", got)
	}
}

func TestAzureLogsRejectsNonNumericLineCountWithoutCallingSSH(t *testing.T) {
	// carbon-b F14: azure-llm logs must validate its line count instead of interpolating shell metacharacters.
	c := newAzure(t)
	c.record()
	for _, bad := range []string{"40; touch /tmp/pwn", "$(id)", "abc", "-5", "10 20"} {
		if c.kit("logs", bad).Code == 0 {
			t.Errorf("accepted invalid line count %q", bad)
		}
		if got := c.log("ssh.log"); got != "" {
			t.Errorf("ssh called for %q", bad)
		}
	}
	ok(t, c.kit("logs", "25"))
	contains(t, c.log("ssh.log"), "tail -n 25 /workspace/vast-llm/logs/server.log")
}

// --- RemoteTests: providers/azure/remote (it stays Python: it runs on the VM): the guard against a local fake IMDS
// + ARM, and the arming script.

type fakeAzureCloud struct {
	mutex        sync.Mutex
	calls        [][3]string
	deleteStatus int
	events       []any
	token        string
}

func (f *fakeAzureCloud) reply(w http.ResponseWriter, status int, body any) {
	data := fmt.Sprint(body)
	if text, ok := body.(string); ok {
		data = text
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = io.WriteString(w, data)
}

func (f *fakeAzureCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.RequestURI()
	auth := r.Header.Get("Authorization")
	if auth == "" {
		auth = r.Header.Get("Metadata")
	}
	f.mutex.Lock()
	f.calls = append(f.calls, [3]string{r.Method, path, auth})
	token, deleteStatus, events := f.token, f.deleteStatus, f.events
	f.mutex.Unlock()
	switch {
	case strings.HasPrefix(path, "/metadata/identity/oauth2/token"):
		if r.Header.Get("Metadata") != "true" || token == "" {
			f.reply(w, 400, "{}")
			return
		}
		f.reply(w, 200, fmt.Sprintf(`{"access_token": %q, "expires_in": "3599"}`, token))
	case strings.HasPrefix(path, "/metadata/scheduledevents"):
		data, _ := jsonMarshal(map[string]any{"DocumentIncarnation": 1, "Events": events})
		f.reply(w, 200, data)
	case path == "/metrics":
		f.reply(w, 503, "{}")
	case r.Header.Get("Authorization") != "Bearer "+token:
		f.reply(w, 401, "{}")
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/subscriptions/"+azureSub+"/resourceGroups/azure-llm-x?"):
		f.reply(w, 200, `{"name": "azure-llm-x", "location": "northeurope"}`)
	case r.Method == http.MethodDelete:
		f.reply(w, deleteStatus, "{}")
	default:
		f.reply(w, 404, "{}")
	}
}

type azureRemote struct {
	t                    *testing.T
	python, root, remote string
	deadline, group      string
	cloud                *fakeAzureCloud
	env                  []string
}

func newAzureRemote(t *testing.T) *azureRemote {
	python := realPython(t)
	root := gputest.Root(t)
	cloud := &fakeAzureCloud{deleteStatus: 202, events: []any{}, token: "secret-token"}
	port := serveHTTP(t, cloud)
	r := &azureRemote{t: t, python: python, root: root, deadline: filepath.Join(root, "deadline"),
		group: "/subscriptions/" + azureSub + "/resourceGroups/azure-llm-x", cloud: cloud}
	r.env = []string{"PATH=" + systemPath(), "HOME=" + root,
		fmt.Sprintf("AZURE_LLM_GUARD_IMDS=http://127.0.0.1:%d", port), fmt.Sprintf("AZURE_LLM_GUARD_ARM=http://127.0.0.1:%d", port),
		"VAST_LLM_GUARD_DEADLINE=" + r.deadline, "VAST_LLM_GUARD_IDLE=" + filepath.Join(root, "idle"),
		fmt.Sprintf("VAST_LLM_GUARD_METRICS=http://127.0.0.1:%d/metrics", port), "VAST_LLM_GUARD_POLL=0.05"}
	// On the VM, the shared watch.py is pushed next to azure_guard.py.
	r.remote = mkdir(t, filepath.Join(root, "remote"))
	gputest.Copy(t, filepath.Join(remoteDir, "watch.py"), filepath.Join(r.remote, "watch.py"))
	gputest.Copy(t, filepath.Join(azureKit, "remote/azure_guard.py"), filepath.Join(r.remote, "azure_guard.py"))
	return r
}

func (r *azureRemote) guard(group string, args ...string) gputest.Result {
	r.t.Helper()
	if group == "" {
		group = r.group
	}
	return runLauncher(r.t, r.env, "", append([]string{r.python, "-I", filepath.Join(r.remote, "azure_guard.py"), group, "azure-llm"}, args...)...)
}

func (r *azureRemote) calls() [][3]string {
	r.cloud.mutex.Lock()
	defer r.cloud.mutex.Unlock()
	return slices.Clone(r.cloud.calls)
}

// logged is the last JSON line of the guard's output naming action.
func logged(t *testing.T, result gputest.Result, action string) py.Object {
	var found py.Object
	for _, line := range py.SplitLines(result.Stdout) {
		if strings.Contains(line, `"`+action+`"`) {
			found = gputest.Object(t, line)
		}
	}
	if found == nil {
		t.Fatalf("no %s line in:\n%s", action, result.Stdout)
	}
	return found
}

func TestAzureRemoteDeletesTheGroupAtTheDeadlineWithoutPrintingTheToken(t *testing.T) {
	r := newAzureRemote(t)
	gputest.Write(t, r.deadline, nowPlus(-1))
	result := r.guard("")
	ok(t, result)
	var deletes [][2]string
	for _, call := range r.calls() {
		if call[0] == "DELETE" {
			deletes = append(deletes, [2]string{call[1], call[2]})
		}
	}
	want := [][2]string{{r.group + "?api-version=2021-04-01&forceDeletionTypes=Microsoft.Compute/virtualMachines", "Bearer secret-token"}}
	if !reflect.DeepEqual(deletes, want) {
		t.Errorf("deletes %v", deletes)
	}
	if reason := py.Get(logged(t, result, "delete_group"), "reason"); reason != "deadline" {
		t.Errorf("reason %v", reason)
	}
	lacks(t, result.Stdout+result.Stderr, "secret-token")
}

func TestAzureRemoteScheduledPreemptDeletesTheGroupBeforeTheDeadline(t *testing.T) {
	r := newAzureRemote(t)
	gputest.Write(t, r.deadline, nowPlus(600))
	r.cloud.events = []any{map[string]any{"EventId": "e1", "EventType": "Preempt", "Resources": []any{"azure-llm"}, "NotBefore": "soon"}}
	result := r.guard("")
	ok(t, result)
	if reason := py.Get(logged(t, result, "delete_group"), "reason"); reason != "spot-eviction" {
		t.Errorf("reason %v", reason)
	}
	if event := py.Get(logged(t, result, "eviction_scheduled"), "event"); event != "e1" {
		t.Errorf("event %v", event)
	}
}

func TestAzureRemoteOtherEventsOrVMsDoNotTrigger(t *testing.T) {
	r := newAzureRemote(t)
	gputest.Write(t, r.deadline, nowPlus(1))
	r.cloud.events = []any{map[string]any{"EventId": "e2", "EventType": "Freeze", "Resources": []any{"azure-llm"}},
		map[string]any{"EventId": "e3", "EventType": "Preempt", "Resources": []any{"someone-else"}}}
	if reason := py.Get(logged(t, r.guard(""), "delete_group"), "reason"); reason != "deadline" {
		t.Errorf("reason %v", reason)
	}
}

func TestAzureRemoteFailedDeleteSaysTheVMStillBills(t *testing.T) {
	r := newAzureRemote(t)
	gputest.Write(t, r.deadline, "0")
	r.cloud.deleteStatus = 403
	result := r.guard("")
	if result.Code != 1 {
		t.Errorf("exit %d", result.Code)
	}
	deletes := 0
	for _, call := range r.calls() {
		if call[0] == "DELETE" {
			deletes++
		}
	}
	if deletes != 3 {
		t.Errorf("%d deletes", deletes)
	}
	contains(t, result.Stdout, "the VM still bills")
}

func TestAzureRemoteStatusReadsItsGroupWithTheManagedIdentity(t *testing.T) {
	r := newAzureRemote(t)
	result := r.guard("", "--status")
	ok(t, result)
	contains(t, result.Stdout, `"reads_this_group": true`)
	r.cloud.mutex.Lock()
	r.cloud.token = ""
	r.cloud.mutex.Unlock()
	result = r.guard("", "--status")
	if result.Code != 1 {
		t.Errorf("exit %d", result.Code)
	}
	contains(t, result.Stdout, `"reads_this_group": false`)
}

func TestAzureRemoteBadArgumentsAreRefused(t *testing.T) {
	r := newAzureRemote(t)
	result := r.guard("/subscriptions/x/resourceGroups/y; rm -rf /")
	failed(t, result)
	contains(t, result.Stderr, "usage")
	if len(r.calls()) != 0 {
		t.Errorf("calls %v", r.calls())
	}
}

func (r *azureRemote) arm(args ...string) gputest.Result {
	r.t.Helper()
	work := filepath.Join(r.root, "work")
	mkdir(r.t, filepath.Join(work, "supervisor"))
	// A stand-in for vast-llm's sv.sh: no supervisord in the test.
	gputest.Write(r.t, filepath.Join(work, "sv.sh"),
		"sv() { echo \"$*\" >> \"$VAST_LLM_WORKDIR/sv.log\"; [ \"$1\" != status ] || echo \"vast_llm_guard RUNNING\"; }\nsv_up() { :; }\n")
	return gputest.Run(r.t, withEnv(r.env, "VAST_LLM_WORKDIR="+work), "", "", 30*time.Second,
		append([]string{"bash", filepath.Join(azureKit, "remote/arm-guard-azure.sh")}, args...)...)
}

func TestAzureRemoteArmingWritesDeadlineIdleAndTheAzureGuardProgram(t *testing.T) {
	r := newAzureRemote(t)
	ok(t, r.arm(r.group, "azure-llm", "1765000000", "30"))
	work := filepath.Join(r.root, "work")
	if strings.TrimSpace(gputest.Read(t, filepath.Join(work, "deadline"))) != "1765000000" ||
		strings.TrimSpace(gputest.Read(t, filepath.Join(work, "idle"))) != "30" {
		t.Errorf("deadline or idle not written")
	}
	conf := gputest.Read(t, filepath.Join(work, "supervisor/vast-llm-guard.conf"))
	contains(t, conf, "azure_guard.py "+r.group+" azure-llm")
	contains(t, conf, "[program:vast_llm_guard]")
	for _, bad := range [][]string{{"/subscriptions/x/resourceGroups/y", "azure-llm", "1"}, {r.group, "a b", "1"},
		{r.group, "azure-llm", "soon"}} {
		if code := r.arm(bad...).Code; code != 2 {
			t.Errorf("%v: exit %d", bad, code)
		}
	}
}

// A guard that already runs is not started again, however much supervisorctl prints after its state: under pipefail a
// `sv status | grep -q` lost to SIGPIPE read as "not running" (SC2337), and starting a running program fails the arming.
func TestArmingLeavesARunningGuardAlone(t *testing.T) {
	r := newAzureRemote(t)
	for script, args := range map[string][]string{
		filepath.Join(azureKit, "remote/arm-guard-azure.sh"): {r.group, "azure-llm", "1765000000"},
		filepath.Join(vastKit, "remote/arm-guard.sh"):        {"777", "1765000000"},
	} {
		for state, starts := range map[string]int{"RUNNING": 0, "STOPPED": 1} {
			work := t.TempDir()
			mkdir(t, filepath.Join(work, "supervisor"))
			// More output than a pipe holds after the state (not newlines: $(...) drops trailing ones), then supervisorctl's
			// exit status (3: not running).
			gputest.Write(t, filepath.Join(work, "sv.sh"), "sv_up() { :; }\nsv() {\n  echo \"$*\" >> \"$VAST_LLM_WORKDIR/sv.log\"\n"+
				"  [ \"$1\" = status ] || return 0\n  echo \"vast_llm_guard $STATE\"\n  head -c 300000 /dev/zero | tr '\\0' 'x' || return\n  echo\n"+
				"  [ \"$STATE\" = RUNNING ] || grep -q '^start' \"$VAST_LLM_WORKDIR/sv.log\" || return 3\n}\n")
			// arm-guard.sh removes the image's own supervisor files: never the test machine's.
			gputest.Executable(t, filepath.Join(work, "bin/rm"), "#!/bin/sh\nexit 0\n")
			ok(t, gputest.Run(t, withEnv(r.env, "VAST_LLM_WORKDIR="+work, "STATE="+state,
				"PATH="+filepath.Join(work, "bin")+":"+systemPath()), "", "", 30*time.Second, append([]string{"bash", script}, args...)...))
			if got := strings.Count(gputest.Read(t, filepath.Join(work, "sv.log")), "start vast_llm_guard"); got != starts {
				t.Errorf("%s, guard %s: %d starts, want %d", filepath.Base(script), state, got, starts)
			}
		}
	}
}

// --- ComponentTests: the opt-in component: file-only install of launcher, kit, config template and the Pi package
// (the Go planner, as in the vast suite).

func newAzureComponentHome(t *testing.T) *componentHome {
	h := newComponentHome(t)
	delete(h.environ, "VAST_LLM_PORT")
	delete(h.environ, "VAST_API_KEY")
	h.environ["AZURE_LLM_PORT"] = "18082"
	return h
}

func TestAzureComponentOptInAndDeclared(t *testing.T) {
	manifest := readManifest(t)
	if manifest.Components["azure-llm"].Kind != "sync_gpu_kit" {
		t.Errorf("kind %q", manifest.Components["azure-llm"].Kind)
	}
	for _, platform := range []string{"darwin", "linux", "default"} {
		if slices.Contains(manifest.Defaults.Components[platform], "azure-llm") {
			t.Errorf("azure-llm is a %s default", platform)
		}
	}
	baseline := gputest.LoadFile(t, gputest.Path("dotfiles/pi/.pi/agent/settings.json"))
	if !slices.ContainsFunc(list(baseline, "packages"), func(item any) bool {
		return py.Eq(item, py.NewObject("source", "./packages/pi-gpu", "extensions", []any{}))
	}) { // the kits' package (#174)
		t.Errorf("the baseline lacks the inactive pi-gpu package")
	}
}

func TestAzureComponentInstallIsFileOnlyIdempotentAndSeedsAnEmptyPin(t *testing.T) {
	h := newAzureComponentHome(t)
	agent := mkdir(t, filepath.Join(h.home, ".pi/agent"))
	gputest.Write(t, filepath.Join(agent, "models.json"), `{"providers": {"zai": {"apiKey": "keep-me"}}}`)
	h.install(false, "azure-llm")
	code := filepath.Join(h.home, ".local/share/azure-llm")
	for _, file := range install.LoadSpec(install.SpecPath(gputest.Repo())).Files("azure-llm") {
		if gputest.Read(t, filepath.Join(code, file.Name)) != gputest.Read(t, gputest.Path(file.Path)) {
			t.Errorf("%s differs", file.Name)
		}
		info, _ := os.Stat(filepath.Join(code, file.Name))
		if (info.Mode()&0o111 != 0) != file.Executable {
			t.Errorf("%s: mode %o", file.Name, info.Mode())
		}
	}
	// The generic layer's files, never another provider's code (no cross-provider reach-over).
	if gputest.Exists(filepath.Join(code, "lib/vast_profiles.py")) || gputest.Exists(filepath.Join(code, "remote/guard.py")) {
		t.Errorf("another provider's files installed")
	}
	for _, name := range install.PackageFiles {
		if gputest.Read(t, filepath.Join(agent, "packages/pi-gpu", name)) != gputest.Read(t, gputest.Path("pi-packages/pi-gpu/"+name)) {
			t.Errorf("package file %s differs", name)
		}
	}
	if !slices.ContainsFunc(list(gputest.LoadFile(t, filepath.Join(agent, "settings.json")), "packages"), func(item any) bool {
		return py.Eq(item, py.NewObject("source", "./packages/pi-gpu", "extensions", []any{"index.ts"}))
	}) {
		t.Errorf("the extension is not enabled")
	}
	models := at(gputest.LoadFile(t, filepath.Join(agent, "models.json")), "providers")
	if !py.Eq(py.Get(models, "zai"), py.NewObject("apiKey", "keep-me")) || py.Get(at(models, "azure"), "baseUrl") != "http://127.0.0.1:18082/v1" {
		t.Errorf("models %v", models)
	}
	config := filepath.Join(h.home, ".config/azure-llm/config.toml")
	if info, _ := os.Stat(config); info.Mode().Perm() != 0o600 {
		t.Errorf("config mode %o", info.Mode().Perm())
	}
	var pinned map[string]any
	if _, err := toml.DecodeFile(config, &pinned); err != nil || !reflect.DeepEqual(pinned, map[string]any{"subscription": "", "subscription_name": ""}) {
		t.Errorf("config %v (%v)", pinned, err)
	}
	if gputest.Exists(filepath.Join(h.home, ".local/state/azure-llm")) {
		t.Errorf("a state directory was made")
	}
	h.clean("azure-llm")
	// The user's pin is never overwritten.
	gputest.Write(t, config, fmt.Sprintf("subscription = %q\nsubscription_name = %q\n", azureSub, azureSubName))
	h.install(false, "azure-llm")
	contains(t, gputest.Read(t, config), azureSub)
	// The installed launcher works without the checkout (its own copies of the generic layer's pieces).
	shim := shimDir(t, gputest.Root(t))
	result := runLauncher(t, []string{"HOME=" + h.home, "PATH=" + shim + ":" + systemPath()}, "",
		filepath.Join(h.home, ".local/bin/azure-llm"), "profiles")
	ok(t, result)
	contains(t, result.Stdout, "qwen4-heretic-fp8-1m-pro6000")
	ok(t, runLauncher(t, []string{"HOME=" + h.home, "PATH=" + systemPath(), "GPU_KIT_DIR=" + code}, "",
		filepath.Join(shim, "loomgpu"), "profiles", "azure", "manifest", "qwen4-heretic-q8-1m-a100"))
}

// TestAzureComponentDefaultPiSyncKeepsTheAzurePackageEnabled drove the Python engine's Pi sync until #311; the
// installer's own test of it is tools/installer/internal/app/pi_test.go (a GPU kit's enabled pi-gpu entry survives the
// default Pi sync).

func TestAzureComponentModifiedInstalledFileIsPreserved(t *testing.T) {
	h := newAzureComponentHome(t)
	h.install(false, "azure-llm")
	gputest.Write(t, filepath.Join(h.home, ".local/share/azure-llm/azure-llm"), "# mine\n")
	if !raises("ValueError", func() { h.planner().Plan("azure-llm") }) {
		t.Errorf("a modified file was not refused")
	}
}

// AzurePiExtensionTests: /gpu azure with offline fakes: up passes spot or on-demand to the launcher and switches to
// the profile's served model only on success.

const fakeMuxJobBusy = `#!/usr/bin/env bash
dir=${FAKE_MUX_DIR:?}; mkdir -p "$dir"
action=$1 name=$2; shift 2
case "$action" in
  run) if [ -f "$dir/$name.state" ] && [ "$(cat "$dir/$name.state")" = running ]; then
         echo "loomux-job run: $name is still running" >&2
         exit 1
       fi
       while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done; shift
       "$@" >"$dir/$name.out" 2>&1; echo done >"$dir/$name.state" ;;
  status) [ -f "$dir/$name.state" ] || { echo "loomux-job status: no job named $name" >&2; exit 1; }
          printf '{"jobs": [{"name": "%s", "state": "%s"}]}\n' "$name" "$(cat "$dir/$name.state")" ;;
  stop) [ -f "$dir/$name.state" ] || { echo "$name: no such job"; exit 1; }
        if [ -n "${FAKE_MUX_STOP_FAIL:-}" ]; then echo "$name: failed to stop" >&2; exit 1; fi
        echo stopped >"$dir/$name.state" ;;
esac
`

const fakeAzureLauncher = `#!/usr/bin/env bash
# Its knobs are AZURE_LLM_* so that they reach a job (the runner passes the kit's prefix, not FAKE_*).
echo "fake azure-llm $*" >> "$AZURE_LLM_FAKE_LOG"
exit "${AZURE_LLM_FAKE_RC:-0}"
`

const piAzureDriver = `
import { pathToFileURL } from "node:url";
const [, , index, command] = process.argv;
const handlers = new Map();
const commands = new Map();
const notices = [];
const switches = [];
const pi = {
  on: (name, handler) => handlers.set(name, handler),
  registerCommand: (name, definition) => commands.set(name, definition),
  setModel: async (model) => { switches.push(model.id); },
};
const ctx = {
  hasUI: true,
  cwd: process.cwd(),
  ui: { setWidget() {}, notify: (message, level = "info") => notices.push({ message, level }), confirm: async () => true },
  modelRegistry: { find: (provider, id) => (provider === "azure" && id ? { provider, id } : undefined) },
};
(await import(pathToFileURL(index).href)).default(pi);
await commands.get("gpu").handler(` + "`azure ${command}`" + `, ctx);
const deadline = Date.now() + 20000;
while (notices.length === 0 && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 50));
await new Promise(resolve => setTimeout(resolve, 300));
await handlers.get("session_shutdown")({}, ctx);
process.stdout.write(JSON.stringify({ notices, switches }) + "\n");
process.exit(0);
`

type piAzureCase struct {
	t                                      *testing.T
	node, root, home, fakes, calls, driver string
	path                                   string
}

func newPiAzure(t *testing.T) *piAzureCase {
	node := nodeBinary(t)
	root := gputest.Root(t)
	c := &piAzureCase{t: t, node: node, root: root, home: filepath.Join(root, "home"), fakes: filepath.Join(root, "fakes"),
		calls: filepath.Join(root, "calls.log"), driver: filepath.Join(root, "drive-azure.mjs")}
	gputest.Executable(t, filepath.Join(c.home, ".local/bin/azure-llm"), fakeAzureLauncher)
	gputest.Executable(t, filepath.Join(c.fakes, "loomux"), fakeMux)
	gputest.Executable(t, filepath.Join(c.fakes, "loomux-job"), fakeMuxJobBusy)
	// The installed kit /gpu finds: its launcher next to its receipt, and the provider interface ~/.local/bin/loomgpu.
	code := filepath.Join(c.home, ".local/share/azure-llm")
	gputest.Executable(t, filepath.Join(code, "azure-llm"), "#!/bin/sh\nexit 0\n")
	gputest.Write(t, filepath.Join(code, ".loomatic-managed.json"), "{}")
	installedCommand(t, c.home, "loomgpu")
	gputest.Write(t, c.driver, piAzureDriver)
	c.path = piPath(t, c.fakes, node, shimDir(t, root))
	return c
}

func (c *piAzureCase) runExtension(command, rc string, extra ...string) py.Object {
	c.t.Helper()
	env := append([]string{"HOME=" + c.home, "PATH=" + c.path,
		"AZURE_LLM_PROFILES=" + filepath.Join(azureKit, "profiles.json"), "AZURE_LLM_VAST_PROFILES=" + filepath.Join(vastKit, "profiles.json"),
		"AZURE_LLM_FAKE_RC=" + rc, "AZURE_LLM_FAKE_LOG=" + c.calls, "FAKE_MUX_DIR=" + filepath.Join(c.root, "mux")}, extra...)
	result := gputest.Run(c.t, env, "", "", 90*time.Second, c.node, c.driver, piGPUIndex, command)
	if result.Code != 0 {
		c.t.Fatalf("exit %d: %s", result.Code, py.Slice(result.Stderr, -2000, py.NoEnd))
	}
	return gputest.Object(c.t, result.Stdout)
}

func TestAzurePiUpSpotSwitchesToTheServedModelOnSuccess(t *testing.T) {
	c := newPiAzure(t)
	out := c.runExtension("up qwen4-heretic-fp8-1m-pro6000 2", "0")
	if !py.Eq(py.Get(out, "switches"), []any{"qwen4-35b-a3b-heretic-fp8-1m"}) {
		t.Errorf("switches %v", py.Get(out, "switches"))
	}
	if got := strings.TrimSpace(gputest.Read(t, c.calls)); got != "fake azure-llm up qwen4-heretic-fp8-1m-pro6000 --hours 2 --yes" {
		t.Errorf("calls %q", got)
	}
}

func TestAzurePiUpOnDemandWithASize(t *testing.T) {
	c := newPiAzure(t)
	c.runExtension("up qwen4-heretic-q8-1m-pro6000 1 --on-demand --size Standard_NC36ds_xl_RTXPRO6000BSE_v6", "0")
	if got := strings.TrimSpace(gputest.Read(t, c.calls)); got != "fake azure-llm up qwen4-heretic-q8-1m-pro6000 --hours 1 "+
		"--on-demand --size Standard_NC36ds_xl_RTXPRO6000BSE_v6 --yes" {
		t.Errorf("calls %q", got)
	}
}

func TestAzurePiFailedUpKeepsTheModel(t *testing.T) {
	c := newPiAzure(t)
	out := c.runExtension("up qwen4-heretic-fp8-1m-pro6000 2", "1")
	if len(list(out, "switches")) != 0 || !reflect.DeepEqual(levels(out), []any{"warning"}) {
		t.Errorf("out %v", out)
	}
}

func TestAzurePiDownRunsAsATrackedJob(t *testing.T) {
	c := newPiAzure(t)
	out := c.runExtension("down", "0")
	if got := strings.TrimSpace(gputest.Read(t, c.calls)); got != "fake azure-llm down --yes" {
		t.Errorf("calls %q", got)
	}
	// ran under the job wrapper (loomux-job), not a timed execFile
	contains(t, gputest.Read(t, filepath.Join(c.home, ".local/state/azure-llm/job.log")), "[azure-llm] exit 0")
	if !reflect.DeepEqual(levels(out), []any{"info"}) {
		t.Errorf("levels %v", levels(out))
	}
	if out := c.runExtension("down", "1"); !reflect.DeepEqual(levels(out), []any{"warning"}) {
		t.Errorf("levels %v", levels(out))
	}
}

func TestAzurePiDownKeepsRunningJobRecordAndStillRunsDownWhenStopFails(t *testing.T) {
	// fable-b #8: /gpu azure down must keep job.json while loomux-job stop fails and still run azure-llm down --yes.
	c := newPiAzure(t)
	jobPath := filepath.Join(c.home, ".local/state/azure-llm/job.json")
	gputest.Write(t, jobPath, `{"run": "azure-llm-1-2", "job": "azure-llm", "backend": "rex", "command": "up",
		"args": ["up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--yes"]}`)
	gputest.Write(t, filepath.Join(c.root, "mux/azure-llm.state"), "running\n")
	c.runExtension("down", "0", "FAKE_MUX_STOP_FAIL=1")
	if !gputest.Exists(jobPath) {
		t.Errorf("running job record must not be deleted before loomux-job stop succeeds")
	}
	if !gputest.Exists(c.calls) {
		t.Fatalf("azure-llm down --yes must still execute when loomux-job run is busy")
	}
	contains(t, gputest.Read(t, c.calls), "fake azure-llm down --yes")
}

func TestAzurePiBadUpIsRefusedWithoutCallingTheLauncher(t *testing.T) {
	c := newPiAzure(t)
	for _, command := range []string{"up nope 2", "up qwen4-heretic-fp8-1m-pro6000 30", "up qwen4-heretic-fp8-1m-pro6000 24",
		"up qwen4-heretic-fp8-1m-pro6000 23.5", "extend 24", "extend 0",
		"up qwen4-heretic-fp8-1m-pro6000 2 --size Standard_NC24ads_A100_v4", "up qwen4-heretic-fp8-1m-pro6000 2 --fast"} {
		if out := c.runExtension(command, "0"); !reflect.DeepEqual(levels(out), []any{"error"}) {
			t.Errorf("%s: levels %v", command, levels(out))
		}
	}
	if gputest.Exists(c.calls) {
		t.Errorf("the launcher was called: %s", gputest.Read(t, c.calls))
	}
}
