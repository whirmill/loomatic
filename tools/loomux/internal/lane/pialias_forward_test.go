package lane

// #644 across machines: each host's own [billing.pi_aliases] decides. A forwarded alias route is refused on a target
// that does not declare the alias (never billed there as a metered route), and an origin that does not declare it
// refuses its own table before anything is forwarded.

import (
	"os"
	"strings"
	"testing"
)

const (
	aliasForwardBilling = "[billing]\nmetered = \"deny\"\n\n[billing.pi_aliases]\nopenai-codex-alt = \"openai-codex\"\n\n"
	aliasForwardRoutes  = "[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = \"openai-codex-alt/gpt-6.2-sol\"\n"
	aliasForwardBare    = "[billing]\nmetered = \"allow\"\n\n"
)

func TestAForwardedAliasRouteIsDecidedByEachHostsOwnAliases(t *testing.T) {
	f := newForward(t)
	agent := f.base + "/pi-agent"
	os.MkdirAll(agent, 0o700)
	os.WriteFile(agent+"/auth.json", []byte(`{"openai-codex-alt": {"type": "oauth"}}`), 0o600)
	extra := "PI_CODING_AGENT_DIR=" + agent
	// Declared here, not there (metered = "allow" there): refused there, never a paid route, nothing made.
	f.tables(aliasForwardBilling+aliasForwardRoutes, aliasForwardBare+aliasForwardRoutes)
	refused := f.roleStartThere(extra)
	if refused.code == 0 || !strings.Contains(refused.stderr, "declares no [billing.pi_aliases] openai-codex-alt") ||
		!strings.Contains(refused.stderr, f.base+"/peer-config/loomux/routing.toml") || exists(f.base+"/pi.log") ||
		!f.noTabThere() || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(refused)
	}
	// Declared there, not here: this machine's own table is refused before anything is forwarded.
	f.tables(aliasForwardBare+aliasForwardRoutes, aliasForwardBilling+aliasForwardRoutes)
	before := len(f.peerCalls())
	here := f.roleStartThere(extra)
	if here.code == 0 || !strings.Contains(here.stderr, "openai-codex-alt is named like an OpenAI subscription alias") ||
		len(f.peerCalls()) != before {
		t.Fatal(here, f.peerCalls())
	}
	// Declared on both: a subscription route there, its login the credential's type.
	f.tables(aliasForwardBilling+aliasForwardRoutes, aliasForwardBilling+aliasForwardRoutes)
	started := f.roleStartThere(extra)
	if started.code != 0 || strings.Contains(started.stdout, "billing: metered") {
		t.Fatal(started)
	}
	if record := f.peerRecord("fix-x"); record["model"] != "openai-codex-alt/gpt-6.2-sol" {
		t.Error(record)
	}
}

// PR #661 review N6: pi_oauth_subscriptions is each host's own too: an origin that opted openai in forwards its route,
// and a target that did not (metered = "deny") refuses it as the metered route it is there, with nothing made.
func TestAForwardedOpenAIOAuthRouteIsDecidedByEachHostsOwnOptIn(t *testing.T) {
	f := newForward(t)
	agent := f.base + "/pi-agent"
	os.MkdirAll(agent, 0o700)
	os.WriteFile(agent+"/auth.json", []byte(`{"openai": {"type": "oauth"}}`), 0o600)
	routes := "[roles.review]\nclass = \"review\"\nkind = \"pi\"\nmodel = \"openai/gpt-6.2-sol\"\n"
	f.tables("[billing]\nmetered = \"deny\"\npi_oauth_subscriptions = [\"openai\"]\n\n"+routes, "[billing]\nmetered = \"deny\"\n\n"+routes)
	refused := f.roleStartThere("PI_CODING_AGENT_DIR=" + agent)
	if refused.code == 0 || !strings.Contains(refused.stderr, "metered route pi openai/gpt-6.2-sol") ||
		!strings.Contains(refused.stderr, f.base+"/peer-config/loomux/routing.toml") || exists(f.base+"/pi.log") ||
		!f.noTabThere() || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(refused)
	}
}
