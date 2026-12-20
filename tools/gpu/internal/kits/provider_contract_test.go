package kits

// The port of tools/gpu/tests/test_provider_contract.py: the provider contract (#227): what every GPU provider behind
// the interface guarantees, pinned on each provider's real launcher with its fakes (no Vast, Azure or Colab call, no
// rental, no credential).
//
//   - Provision is paid: it needs an explicit confirmation (--yes, or a typed answer on a terminal) and, where the
//     provider rents by the hour (Vast, Azure), a deadline within the provider's cap; refused, nothing is created.
//   - Release ends the billing and clears the local record: Vast destroys the instance (disk included) and reads back
//     that it is gone; Azure deletes the session's resource group (its automatic backstop deallocates the VM 10 min
//     after the deadline); Colab releases the VM (colab stop). A destroying release needs a confirmation too.
//   - The release the Pi command runs (the interface's plan) is the launcher's own, confirmed where it destroys.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/iface"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

const (
	contractVastProfile  = "glm-abl-4xa100"
	contractVastOffer    = "4242"
	contractAzureProfile = "qwen4-heretic-fp8-1m-pro6000"
)

// contractPlan is the Pi command's plan in a home where no kit is installed.
func contractPlan(t *testing.T, provider string, words ...string) iface.Action {
	t.Helper()
	home := gputest.Root(t)
	action, err := iface.Plan(iface.Lookup(provider), iface.Context{Home: home, Cwd: home, Env: map[string]string{}}, words[0], words[1:])
	if err != nil {
		t.Fatalf("plan %s %v: %v", provider, words, err)
	}
	return action
}

// VastContract: Vast destroys.

func (c *vastCase) contractUp(stdin string, extra ...string) gputest.Result {
	c.t.Helper()
	if !gputest.Exists(filepath.Join(c.home, ".local/state/vast-llm/ssh/id_ed25519")) {
		c.initKey()
	}
	return c.runInput(stdin, append([]string{"up", contractVastProfile, contractVastOffer}, extra...)...)
}

func TestContractVastProvisionNeedsConfirmationAndACappedDeadline(t *testing.T) {
	c := newVast(t)
	for _, extra := range [][]string{{"--hours", "1"}, {"--yes"}, {"--hours", "73", "--yes"}, {"--hours", "0", "--yes"}} {
		failed(t, c.contractUp("", extra...))
		lacks(t, c.log("vastai.log"), "create instance")
		if len(c.state()) != 0 {
			t.Errorf("%v: state %v", extra, c.state())
		}
	}
	contains(t, c.contractUp("", "--hours", "1").Stderr, "confirmation needs a terminal")
	contains(t, c.contractUp("", "--yes").Stderr, "--hours is required: a deadline between 0 and 72 hours")
}

func TestContractVastReleaseDestroysTheInstanceAndClearsTheRecord(t *testing.T) {
	c := newVast(t)
	ok(t, c.contractUp("", "--hours", "1", "--yes"))
	if c.state()["id"] != "777" {
		t.Fatalf("state %v", c.state())
	}
	refused := c.run("down") // no terminal, no --yes
	contains(t, refused.Stderr, "confirmation needs a terminal")
	lacks(t, c.log("vastai.log"), "destroy instance")
	result := c.run("down", "--yes")
	ok(t, result)
	contains(t, c.log("vastai.log"), "destroy instance 777 -y --raw")
	contains(t, result.Stdout, "destroyed: instance 777 is gone")
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
	contains(t, c.run("down", "--yes").Stderr, "no recorded instance")
}

func TestContractVastThePiCommandReleasesThroughTheLauncher(t *testing.T) {
	action := contractPlan(t, "vast", "down")
	if !py.Eq([]any{py.Get(action, "action"), py.Get(action, "args"), py.Get(action, "stop")}, []any{"run", []any{"down", "--yes"}, "job"}) {
		t.Errorf("action %v", action)
	}
	contains(t, py.Str(py.Get(at(action, "confirm"), "body")), "destroys the recorded instance")
}

// AzureContract: Azure deletes the session's resource group; its backstop deallocates the VM after the deadline.

func TestContractAzureProvisionNeedsConfirmationAndACappedDeadline(t *testing.T) {
	c := newAzure(t)
	c.initKey()
	for _, args := range [][]string{{"--hours", "2"}, {"--yes"}, {"--hours", "24", "--yes"}, {"--hours", "0", "--yes"}} {
		failed(t, c.kit(append([]string{"up", contractAzureProfile}, args...)...))
		if calls := c.azCalls("group create"); len(calls) != 0 || len(c.state()) != 0 {
			t.Errorf("%v: created %v %v", args, calls, c.state())
		}
	}
	contains(t, c.kit("up", contractAzureProfile, "--hours", "2").Stderr, "confirmation needs a terminal")
	contains(t, c.kit("up", contractAzureProfile, "--yes").Stderr, "--hours is required: a deadline between 0 and 23 hours")
}

func TestContractAzureProvisionSetsTheDeallocatingBackstopAfterTheDeadline(t *testing.T) {
	c := newAzure(t)
	result := c.up(nil)
	ok(t, result)
	backstop := c.azCalls("vm auto-shutdown")
	if len(backstop) != 1 {
		t.Fatalf("backstops %v", backstop)
	}
	deadline, _ := strconv.ParseInt(c.state()["deadline"], 10, 64)
	contains(t, backstop[0], backstopFlag(deadline))
	contains(t, result.Stdout, "Azure deallocates the VM at")
}

func TestContractAzureReleaseDeletesTheResourceGroupAndClearsTheRecord(t *testing.T) {
	c := newAzure(t)
	c.record()
	group := c.state()["id"]
	contains(t, c.kit("down").Stderr, "confirmation needs a terminal")
	if len(c.azCalls("group delete")) != 0 {
		t.Errorf("deleted without confirmation")
	}
	result := c.kit("down", "--yes")
	ok(t, result)
	contains(t, c.azCalls("group delete")[0], "-n "+group+" --yes --no-wait")
	contains(t, result.Stdout, "deleted: resource group "+group+" is gone")
	if len(c.state()) != 0 {
		t.Errorf("state %v", c.state())
	}
	contains(t, c.kit("down", "--yes").Stderr, "no recorded session")
}

func TestContractAzureThePiCommandReleasesThroughTheLauncher(t *testing.T) {
	action := contractPlan(t, "azure", "down")
	if !py.Eq([]any{py.Get(action, "action"), py.Get(action, "args"), py.Get(action, "stop")}, []any{"job", []any{"down", "--yes"}, "job"}) {
		t.Errorf("action %v", action)
	}
	contains(t, py.Str(py.Get(at(action, "confirm"), "body")), "deletes the session's resource group")
}

// ColabContract: Colab releases the VM (colab stop); its CLI provisions only from Pi's confirmed plan or a typed
// command.

type colabContract struct {
	*colabCase
	calls string
}

func newColabContract(t *testing.T) *colabContract {
	c := newColab(t)
	custom := filepath.Join(c.home, ".pi/agent")
	c.componentHome.environ["PI_CODING_AGENT_DIR"] = custom
	c.install(false, "colab-llm")
	calls := filepath.Join(c.root, "calls")
	c.fake("colab", `printf "%s\n" "$*" >> `+shellQuote(calls)+"; exit 0")
	c.fake("ssh", `printf "ssh %s\n" "$*" >> `+shellQuote(calls)+"; exit 7")
	c.fake("loomux-job", "exit 0")
	c.componentHome.environ["COLAB_BIN"] = filepath.Join(c.home, ".local/bin/colab")
	return &colabContract{c, calls}
}

func (c *colabContract) runKit(args ...string) gputest.Result {
	c.t.Helper()
	return gputest.Run(c.t, c.environ(), gputest.DevNull, "", 60*time.Second,
		append([]string{filepath.Join(c.home, ".local/bin/colab-llm")}, args...)...)
}

func TestContractColabReleaseStopsTheVMAndClearsTheRecord(t *testing.T) {
	c := newColabContract(t)
	state := filepath.Join(c.home, ".local/state/colab-llm")
	gputest.Write(t, filepath.Join(state, "serving-llm"), "gpu=T4\nprofile=test-t4\n")
	result := c.runKit("stop")
	ok(t, result)
	if first := py.SplitLines(gputest.Read(t, c.calls))[0]; first != "stop -s llm" {
		t.Errorf("first call %q", first)
	}
	if gputest.Exists(filepath.Join(state, "serving-llm")) {
		t.Errorf("the record stayed")
	}
	contains(t, result.Stdout, "stop requested")
}

func TestContractColabProvisionWithoutAKitKeyAllocatesNothing(t *testing.T) {
	c := newColabContract(t)
	failed(t, c.runKit("up", "test-t4"))
	if gputest.Exists(c.calls) {
		t.Errorf("allocated: %s", gputest.Read(t, c.calls))
	}
}

func TestContractColabThePiCommandConfirmsProvisioningAndReleasesThroughTheLauncher(t *testing.T) {
	home := gputest.Root(t)
	gputest.Copy(t, filepath.Join(colabKit, "profiles.json"), filepath.Join(home, ".config/colab-llm/profiles.json"))
	profile := at(gputest.LoadFile(t, filepath.Join(home, ".config/colab-llm/profiles.json")), "profiles").Keys()[0]
	action, err := iface.Plan(iface.Lookup("colab"), iface.Context{Home: home, Cwd: home, Env: map[string]string{}}, "up", []string{profile})
	if err != nil {
		t.Fatal(err)
	}
	if py.Get(action, "action") != "job" || !py.Eq(py.Get(action, "args"), []any{"up", profile}) {
		t.Errorf("action %v", action)
	}
	contains(t, py.Str(py.Get(at(action, "confirm"), "body")), "uses compute units")
	stop := contractPlan(t, "colab", "stop")
	if !py.Eq([]any{py.Get(stop, "action"), py.Get(stop, "args"), py.Get(stop, "confirm")}, []any{"run", []any{"stop"}, nil}) {
		t.Errorf("stop %v", stop)
	}
}

// ContractHygiene: the contract suites leave the environment as they found it (the Python suite patched
// os.environ's PI_CODING_AGENT_DIR; these pass an environment to each call and never set the process's).

func TestContractColabContractRestoresAPreviousPiAgentDir(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "/before/the/contract")
	c := newColabContract(t)
	if got := c.componentHome.environ["PI_CODING_AGENT_DIR"]; got != filepath.Join(c.home, ".pi/agent") {
		t.Errorf("the contract's agent %q", got)
	}
	if got := os.Getenv("PI_CODING_AGENT_DIR"); got != "/before/the/contract" {
		t.Errorf("the process's agent became %q", got)
	}
}

var _ = strings.Contains
