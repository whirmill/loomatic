package lane

// An alias lane's route and its configuration refusal (#644). `lane start` exports the route it admitted to a Pi lane
// on an alias or a declared OAuth subscription provider (PiRouteVar); pi-loomatic-core (pi-aliases.ts) holds the lane to it, and when it refuses it
// writes the lane's failure record with class configuration (PiFailureFile) and Pi exits: that start is a
// configuration refusal here, on either backend: rolled back, never a successful start, a login failure, a quota or a
// walk to the next entry.

import (
	"os"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// PiRouteVar is the admitted route of a Pi lane on an alias or a declared OAuth subscription provider: {"provider",
// "canonical" (the built-in provider it runs on: an alias's target, the OAuth provider itself), "model", "effort" (None
// when the route has none), "max_effort"}.
const PiRouteVar = shared.LaneVar + "_PI_ROUTE"

// PiFailureFile is a Pi lane's failure record in its metadata directory (pi-failure.ts writes it).
const PiFailureFile = ".pi-failure"

// piRouteEnv is the PiRouteVar pair of a Pi start on a subscription route of billing's Pi routes (the start's
// snapshot); nil otherwise.
func piRouteEnv(args *StartArgs) [][2]string {
	pi := PiRouteOf(args.Model)
	if args.Kind != "pi" || pi == nil {
		return nil
	}
	billing := args.Billing
	if billing == nil {
		loaded, err := LoadBilling(TablePath())
		if err != nil {
			return nil // the start's own billing check refused it already
		}
		billing = &loaded
	}
	canonical := billing.Pi().Canonical(pi.Provider)
	if canonical == "" {
		return nil
	}
	effort := any(nil)
	if level := strings.ToLower(strings.TrimSpace(args.Effort)); level != "" { // --thinking wins over the suffix in Pi
		effort = level
	} else if level := strings.ToLower(strings.TrimSpace(pi.Thinking)); level != "" {
		effort = level
	}
	route := jsonvalue.NewObject("provider", pi.Provider, "canonical", canonical, "model", pi.Model, "effort", effort,
		"max_effort", billing.MaxEffort)
	return [][2]string{{PiRouteVar, jsonvalue.Dump(route)}}
}

// piAPIKeyVars is the API-key environment variable of each declared OAuth subscription provider: unset before Pi
// starts on that route, on both backends (Herdr's pane shell, Rex's runner), since Pi's model runtime reads it
// before any extension runs (#644, PR #661 review B1); pi-loomatic-core drops it too.
var piAPIKeyVars = map[string]string{"openai": "OPENAI_API_KEY"}

// piScrubbedKeys is the API-key variables a lane's route (PiRouteVar's value) needs unset before its harness starts:
// an OAuth route's, and every one when the value cannot be read (failing closed); none without a route.
func piScrubbedKeys(route string) []string {
	if strings.TrimSpace(route) == "" {
		return nil
	}
	value, err := jsonvalue.DecodeString(route)
	object, ok := value.(*jsonvalue.Object)
	if err != nil || !ok {
		var every []string
		for _, provider := range PIOAuthProviders {
			if key := piAPIKeyVars[provider]; key != "" {
				every = append(every, key)
			}
		}
		return every
	}
	provider := jsonvalue.Str(object.Value("provider"))
	if key := piAPIKeyVars[provider]; key != "" && contains(PIOAuthProviders, provider) {
		return []string{key}
	}
	return nil
}

// envValue is key's value in env ("" without it).
func envValue(env [][2]string, key string) string {
	for _, pair := range env {
		if pair[0] == key {
			return pair[1]
		}
	}
	return ""
}

// PiFailure is the lane's failure record when it is this generation's ({"v": 1, "generation", "at", "attempt",
// "route", "class", "code"?, "resets_at"?, "message"}); nil for none, another generation's or a malformed one.
func PiFailure(lane, generation string) *jsonvalue.Object {
	if generation == "" {
		return nil
	}
	record := shared.ReadJSON(StatePath(lane, PiFailureFile))
	if record == nil || !jsonvalue.Eq(record.Value("v"), 1) || !jsonvalue.Eq(record.Value("generation"), generation) {
		return nil
	}
	if _, ok := record.Value("class").(string); !ok {
		return nil
	}
	if _, ok := jsonvalue.Float(record.Value("at")); !ok {
		return nil
	}
	return record
}

// piConfigurationRefusal is the start's refusal when its Pi lane recorded a configuration refusal at startup (its
// record removed with the rollback); nil otherwise.
func piConfigurationRefusal(args *StartArgs, env [][2]string) error {
	if args.Kind != "pi" {
		return nil
	}
	record := PiFailure(args.Name, envValue(env, shared.LaneVar+"_GENERATION"))
	if record == nil || !jsonvalue.Eq(record.Value("class"), "configuration") {
		return nil
	}
	os.Remove(StatePath(args.Name, PiFailureFile))
	return Fail("%s: pi refused its route at startup, before any prompt (a configuration refusal: no request was sent, "+
		"the chain is not walked on; rolled back): %s", args.Name, cut(jsonvalue.Str(record.Value("message")), 300))
}
