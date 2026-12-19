package pitestkit

// The Go twin of test_lane_markers.mjs's Python comparison: on the same simulated lane environment (its variables,
// a shim directory twice on PATH, guard hook pairs between unrelated Git config pairs) lane_markers.mjs's
// withoutLaneMarkers and the Go test kit's gokit.WithoutLaneMarkers (the twin of tests/testkit's lane_markers.py)
// agree key for key, and both give the expected environment.

import (
	"encoding/json"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func asMap(environ []string) map[string]string {
	env := map[string]string{}
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	return env
}

func asList(env map[string]string) []string {
	var environ []string
	for key, value := range env {
		environ = append(environ, key+"="+value)
	}
	return environ
}

func TestGoAndNodeLaneMarkersAgree(t *testing.T) {
	nodePath(t)
	base := tempRoot(t)
	shims := filepath.Join(base, "lane-shims")
	executable(t, filepath.Join(shims, "lane-shim.sh"), "")
	// A directory merely named like a shim directory, without the marker file, stays.
	lookalike := filepath.Join(base, "shims")
	if err := os.Mkdir(lookalike, 0o755); err != nil {
		t.Fatal(err)
	}
	join := func(entries ...string) string { return strings.Join(entries, string(os.PathListSeparator)) }
	caller := map[string]string{
		"PATH":          join("/before", shims, "/middle", shims, lookalike, "/after"),
		"LOOMATIC_LANE": "test-lane", "LOOMATIC_LANE_ALLOW": "push", "LOOMATIC_LANE_SHIMS": shims,
		"LOOMATIC_LANE_GENERATION": "4", "LOOMATIC_LANE_PYTHON": "/python", "LOOMATIC_LANE_SERVICE": "1",
		"DOTFILES_LANE": "test-lane", "DOTFILES_LANE_ALLOW": "push", "DOTFILES_LANE_SHIMS": shims,
		"DOTFILES_LANE_GENERATION": "4", "DOTFILES_LANE_PYTHON": "/python", "DOTFILES_LANE_FUTURE": "x",
		"DOTFILES_LANES_NOT_A_MARKER": "kept", "LOOMATIC_LANES_NOT_A_MARKER": "kept",
		"GIT_CONFIG_COUNT": "5",
		"GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "caller",
		"GIT_CONFIG_KEY_1": "hook.dotfiles-lane-guard.event", "GIT_CONFIG_VALUE_1": "pre-push",
		"GIT_CONFIG_KEY_2": "diff.external", "GIT_CONFIG_VALUE_2": "/caller/diff",
		"GIT_CONFIG_KEY_3": "hook.dotfiles-lane-guard.command", "GIT_CONFIG_VALUE_3": "/lane/hook",
		"GIT_CONFIG_KEY_4": "hook.loomatic-lane-guard.enabled", "GIT_CONFIG_VALUE_4": "true",
		"HOME": "/home/example-user", "KEEP": "yes",
	}
	expected := map[string]string{
		"PATH":                        join("/before", "/middle", lookalike, "/after"),
		"DOTFILES_LANES_NOT_A_MARKER": "kept", "LOOMATIC_LANES_NOT_A_MARKER": "kept",
		"GIT_CONFIG_COUNT": "2",
		"GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "caller",
		"GIT_CONFIG_KEY_1": "diff.external", "GIT_CONFIG_VALUE_1": "/caller/diff",
		"HOME": "/home/example-user", "KEEP": "yes",
	}
	onlyGuard := map[string]string{"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "hook.loomatic-lane-guard.event",
		"GIT_CONFIG_VALUE_0": "pre-push", "GIT_CONFIG_KEY_1": "hook.dotfiles-lane-guard.event", "GIT_CONFIG_VALUE_1": "pre-push"}
	// A count Git would not read leaves the pairs alone.
	odd := map[string]string{"GIT_CONFIG_COUNT": "x", "GIT_CONFIG_KEY_0": "hook.dotfiles-lane-guard.event", "GIT_CONFIG_VALUE_0": "y"}
	module := (&url.URL{Scheme: "file", Path: filepath.Join(here(t), "lane_markers.mjs")}).String()
	script := "const {withoutLaneMarkers} = await import(process.argv[1]); let input = '';" +
		"for await (const chunk of process.stdin) input += chunk;" +
		"console.log(JSON.stringify(withoutLaneMarkers(JSON.parse(input))));"
	for _, check := range []struct {
		name string
		env  map[string]string
		want map[string]string
	}{{"caller", caller, expected}, {"only guard pairs", onlyGuard, map[string]string{}}, {"odd count", odd, odd},
		{"only a shim", map[string]string{"PATH": shims}, map[string]string{"PATH": ""}}, {"empty", map[string]string{}, map[string]string{}}} {
		input, _ := json.Marshal(check.env)
		done := runNode(t, gokit.Env(t), string(input), script, module)
		var fromNode map[string]string
		if err := json.Unmarshal([]byte(done.stdout), &fromNode); done.code != 0 || err != nil {
			t.Fatalf("%s: node: exit %d: %v: %s", check.name, done.code, err, done.stderr)
		}
		fromGo := asMap(gokit.WithoutLaneMarkers(asList(check.env)))
		if !maps.Equal(fromGo, fromNode) {
			t.Errorf("%s: Go %v, Node %v", check.name, fromGo, fromNode)
		}
		if !maps.Equal(fromGo, check.want) {
			t.Errorf("%s: %v, want %v", check.name, fromGo, check.want)
		}
	}
}
