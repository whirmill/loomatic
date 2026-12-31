package lane

// PR #661 review B1 (money): on an opted-in openai OAuth route, OPENAI_API_KEY is unset before Pi starts, on both
// backends: Herdr's pane shell (its login shell sourced the user's secrets) unsets it after the lane's exports, Rex's
// runner unsets it before it starts the harness. Pi's model runtime reads it before any extension runs, so
// pi-loomatic-core's own delete is only defense in depth. Any other route keeps the environment as it is.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const openaiOptIn = "[billing]\nmetered = \"deny\"\npi_oauth_subscriptions = [\"openai\"]\n"

func TestTheScrubbedKeysAreAnOAuthRoutesOnly(t *testing.T) {
	for route, want := range map[string]string{
		"": "",
		`{"provider": "openai", "canonical": "openai", "model": "gpt-6.2-sol"}`:                     "OPENAI_API_KEY",
		`{"provider": "openai-codex-alt", "canonical": "openai-codex", "model": "gpt-6-luna"}`:      "",
		`{"provider": "google-ai-ultra", "canonical": "google-ai-ultra", "model": "gemini-4-neon"}`: "",
		"not json": "OPENAI_API_KEY", // fails closed
	} {
		if got := strings.Join(piScrubbedKeys(route), " "); got != want {
			t.Errorf("%q: %q, want %q", route, got, want)
		}
	}
}

func TestHerdrUnsetsAnOAuthRoutesAPIKeyBeforePiStarts(t *testing.T) {
	l := newLifecycle(t)
	agent := l.base + "/agent"
	os.MkdirAll(agent, 0o700)
	os.WriteFile(agent+"/auth.json", []byte(`{"openai": {"type": "oauth"}, "openai-codex-alt": {"type": "oauth"}}`), 0o600)
	for name, model := range map[string]string{"pi-oauth": "openai/gpt-6.2-sol", "pi-alt": "openai-codex-alt/gpt-6-luna"} {
		done := l.start(name, []string{"--kind", "pi", "--model", model, "--effort", "high", "--cwd", l.cwd, "--share-cwd"},
			"FAKE_BUDGET=50", l.routing(openaiOptIn+"\n[billing.pi_aliases]\nopenai-codex-alt = \"openai-codex\"\n", true),
			"PI_CODING_AGENT_DIR="+agent, "OPENAI_API_KEY=sk-from-the-shell")
		if done.code != 0 {
			t.Fatal(name, done)
		}
		typed := stringsOf(l.pane(name)["typed"])
		unset := len(typed) == 1 && strings.HasSuffix(typed[0], "; unset OPENAI_API_KEY")
		if unset != (name == "pi-oauth") || strings.Contains(strings.Join(typed, "\n"), "sk-from-the-shell") {
			t.Errorf("%s: %q", name, typed)
		}
	}
}

func TestRexsRunnerUnsetsAnOAuthRoutesAPIKeyBeforePiStarts(t *testing.T) {
	f := newRexFixture(t)
	config := filepath.Join(f.tmp, "config")
	os.MkdirAll(config+"/loomux", 0o755)
	os.WriteFile(config+"/loomux/routing.toml", []byte(openaiOptIn+"\n[billing.pi_aliases]\nopenai-codex-alt = \"openai-codex\"\n"), 0o644)
	agent := filepath.Join(f.tmp, "agent")
	os.MkdirAll(agent, 0o700)
	os.WriteFile(agent+"/auth.json", []byte(`{"openai": {"type": "oauth"}, "openai-codex-alt": {"type": "oauth"}}`), 0o600)
	for name, model := range map[string]string{"pi-oauth": "openai/gpt-6.2-sol", "pi-alt": "openai-codex-alt/gpt-6-luna"} {
		done := f.lane([]string{"start", name, "--kind", "pi", "--model", model, "--effort", "high", "--cwd", f.cwd},
			"FAKE_AGENT_MODE=idle", "XDG_CONFIG_HOME="+config, "PI_CODING_AGENT_DIR="+agent, "OPENAI_API_KEY=sk-from-the-shell")
		if done.code != 0 {
			t.Fatalf("%s: %s%s", name, done, f.startEvidence(name))
		}
		seen := f.agentEnv(f.record(name)["pane_id"].(string))
		if seen[PiRouteVar] == nil {
			t.Fatalf("%s: no route env: %v", name, seen)
		}
		if key := seen["OPENAI_API_KEY"]; (key == nil) != (name == "pi-oauth") {
			t.Errorf("%s: the harness's OPENAI_API_KEY is %v", name, key)
		}
	}
}

// PR #661 review N1: the admitted route's effort is the one the lane engine ranks (case and spaces ignored), so Pi's
// exact check never refuses a table's "HIGH".
func TestTheAdmittedRoutesEffortIsNormalized(t *testing.T) {
	billing := Billing{MaxEffort: "high", Aliases: PiAliases{"openai-codex-alt": "openai-codex"}}
	for _, args := range []*StartArgs{{RoleArgs: RoleArgs{Kind: "pi", Model: "openai-codex-alt/gpt-6-luna", Effort: " HIGH ", Billing: &billing}},
		{RoleArgs: RoleArgs{Kind: "pi", Model: "openai-codex-alt/gpt-6-luna:High", Billing: &billing}}} {
		env := piRouteEnv(args)
		if len(env) != 1 || !strings.Contains(env[0][1], `"effort": "high"`) {
			t.Errorf("%s %q: %v", args.Model, args.Effort, env)
		}
	}
}
