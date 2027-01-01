package lane

// #644 on both backends: an alias lane gets its admitted route (PiRouteVar), and a configuration refusal Pi records
// at startup fails the start: rolled back, never a success, a login failure, a quota or a walk to the next entry.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const aliasEngineTable = "[billing]\nmetered = \"deny\"\nmax_effort = \"high\"\n\n[billing.pi_aliases]\n" +
	"openai-codex-luna = \"openai-codex\"\nopenai-codex-team = \"openai-codex\"\n\n" +
	"[roles.ops]\nclass = \"read\"\n\n" +
	"[[roles.ops.routes]]\nkind = \"pi\"\nmodel = \"openai-codex-luna/gpt-6-luna\"\neffort = \"high\"\n\n" +
	"[[roles.ops.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n"

// aliasLogin is an OAuth credential of both aliases in a Pi agent dir of the test's.
func aliasLogin(t *testing.T) {
	agent := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agent)
	os.WriteFile(filepath.Join(agent, "auth.json"), []byte(`{"openai-codex-luna": {"type": "oauth"}, "openai-codex-team": {"type": "oauth"}}`), 0o600)
}

func TestAnAliasLaneGetsItsAdmittedRoute(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		aliasLogin(t)
		e.routing(aliasEngineTable)
		var route string
		e.fake.onStartAgent = func(_ string, env [][2]string) { route = envValue(env, PiRouteVar) }
		if code, out, errs := e.start(checks, "ops-a", "--role", "ops"); code != 0 {
			t.Fatal(code, out, errs)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(route), &got); err != nil || got["provider"] != "openai-codex-luna" || got["canonical"] != "openai-codex" ||
			got["model"] != "gpt-6-luna" || got["effort"] != "high" || got["max_effort"] != "high" {
			t.Errorf("%q: %v", route, err)
		}
		for _, asked := range checks.asked {
			if strings.HasPrefix(asked, "pi ") {
				t.Errorf("an alias route ran %q", asked)
			}
		}
		// An opted-in openai route gets its own (OAuth only, pi-loomatic-core); without the opt-in it is metered: the table
		// is refused (a metered entry before a subscription one).
		optIn := strings.Replace(strings.Replace(aliasEngineTable, "openai-codex-luna/gpt-6-luna", "openai/gpt-6.2-sol", 1),
			"max_effort = \"high\"\n", "max_effort = \"high\"\npi_oauth_subscriptions = [\"openai\"]\n", 1)
		e.routing(optIn)
		os.WriteFile(filepath.Join(os.Getenv("PI_CODING_AGENT_DIR"), "auth.json"), []byte(`{"openai": {"type": "oauth"}}`), 0o600)
		route = ""
		if code, out, errs := e.start(checks, "ops-o", "--role", "ops"); code != 0 || !strings.Contains(route, `"provider": "openai"`) ||
			!strings.Contains(route, `"canonical": "openai"`) {
			t.Error(code, out, errs, route)
		}
		e.routing(strings.Replace(optIn, "pi_oauth_subscriptions = [\"openai\"]\n", "", 1))
		if code, _, errs := e.start(checks, "ops-p", "--role", "ops"); code == 0 || !strings.Contains(errs, "has the metered entry 1 (pi / openai/gpt-6.2-sol") {
			t.Error("not opted in:", code, errs)
		}
		aliasLogin(t)
		// A route on the built-in provider, or another kind, gets none.
		e.routing(strings.Replace(aliasEngineTable, "openai-codex-luna/gpt-6-luna", "openai-codex/gpt-6-luna", 1))
		route = "unset"
		if code, out, errs := e.start(checks, "ops-b", "--role", "ops"); code != 0 || route != "" {
			t.Error(code, out, errs, route)
		}
	})
}

func TestAConfigurationRefusalPiRecordsAtStartupFailsTheStart(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		aliasLogin(t)
		e.routing(aliasEngineTable)
		write := func(class string) func(string, [][2]string) {
			return func(name string, env [][2]string) {
				path := shared.LaneFile(name, PiFailureFile, nil)
				os.MkdirAll(filepath.Dir(path), 0o700)
				record := `{"v": 1, "generation": "` + envValue(env, shared.LaneVar+"_GENERATION") + `", "at": 1.5, "attempt": 1, ` +
					`"route": "openai-codex-luna/gpt-6-luna", "class": "` + class + `", "message": "alias route refused: model gpt-6-luna is not in openai-codex's catalog"}`
				os.WriteFile(path, []byte(record), 0o600)
			}
		}
		e.fake.onStartAgent = write("configuration")
		code, out, errs := e.start(checks, "ops-c", "--role", "ops")
		if code == 0 || !strings.Contains(errs, "a configuration refusal") || !strings.Contains(errs, "not in openai-codex's catalog") ||
			strings.Contains(out, "FALLBACK") || exists(e.statePath("ops-c", ".lane")) {
			t.Fatal(code, out, errs)
		}
		if exists(e.statePath("ops-c", PiFailureFile)) {
			t.Error("the record goes with the rollback")
		}
		starts := 0
		for _, call := range e.fake.callList() {
			if len(call) > 0 && call[0] == "start_agent" {
				starts++
			}
		}
		if starts != 1 {
			t.Errorf("the walk went on to another entry: %v", e.fake.callList())
		}
		// Another generation's record, or another class, is no refusal of this start.
		e.fake.onStartAgent = func(name string, env [][2]string) {
			write("configuration")(name, [][2]string{{shared.LaneVar + "_GENERATION", "older"}})
		}
		if code, out, errs := e.start(checks, "ops-d", "--role", "ops"); code != 0 {
			t.Error("another generation's record:", code, out, errs)
		}
		e.fake.onStartAgent = write("unclassified")
		if code, out, errs := e.start(checks, "ops-e", "--role", "ops"); code != 0 {
			t.Error("an unclassified record:", code, out, errs)
		}
	})
}
