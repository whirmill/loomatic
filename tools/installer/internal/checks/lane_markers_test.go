package checks

// WithoutLaneMarkers, the Go probes' copy of the test kit's lane_markers (#311: tests/pi-testkit/test_lane_markers.mjs
// read the Python worktrunk probe; this holds the Go one to the same cases).

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func envMap(environ []string) map[string]string {
	out := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		out[name] = value
	}
	return out
}

func TestWithoutLaneMarkersDropsEveryMarkerAndKeepsTheRest(t *testing.T) {
	base := t.TempDir()
	shims := filepath.Join(base, "lane-shims")
	lookalike := filepath.Join(base, "shims")
	for _, directory := range []string{shims, lookalike} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(shims, "lane-shim.sh"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	sep := string(os.PathListSeparator)
	caller := []string{
		"PATH=" + strings.Join([]string{"/before", shims, "/middle", shims, lookalike, "/after"}, sep),
		"LOOMATIC_LANE=test-lane", "LOOMATIC_LANE_ALLOW=push", "LOOMATIC_LANE_SHIMS=" + shims,
		"LOOMATIC_LANE_GENERATION=4", "LOOMATIC_LANE_PYTHON=/python", "LOOMATIC_LANE_SERVICE=1",
		"DOTFILES_LANE=test-lane", "DOTFILES_LANE_ALLOW=push", "DOTFILES_LANE_SHIMS=" + shims,
		"DOTFILES_LANE_GENERATION=4", "DOTFILES_LANE_PYTHON=/python", "DOTFILES_LANE_FUTURE=x",
		"DOTFILES_LANES_NOT_A_MARKER=kept", "LOOMATIC_LANES_NOT_A_MARKER=kept",
		"GIT_CONFIG_COUNT=5",
		"GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=caller",
		"GIT_CONFIG_KEY_1=hook.dotfiles-lane-guard.event", "GIT_CONFIG_VALUE_1=pre-push",
		"GIT_CONFIG_KEY_2=diff.external", "GIT_CONFIG_VALUE_2=/caller/diff",
		"GIT_CONFIG_KEY_3=hook.dotfiles-lane-guard.command", "GIT_CONFIG_VALUE_3=/lane/hook",
		"GIT_CONFIG_KEY_4=hook.loomatic-lane-guard.enabled", "GIT_CONFIG_VALUE_4=true",
		"HOME=/home/example-user", "KEEP=yes",
	}
	want := map[string]string{
		"PATH":                        strings.Join([]string{"/before", "/middle", lookalike, "/after"}, sep),
		"DOTFILES_LANES_NOT_A_MARKER": "kept", "LOOMATIC_LANES_NOT_A_MARKER": "kept",
		"GIT_CONFIG_COUNT": "2",
		"GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "caller",
		"GIT_CONFIG_KEY_1": "diff.external", "GIT_CONFIG_VALUE_1": "/caller/diff",
		"HOME": "/home/example-user", "KEEP": "yes",
	}
	original := slices.Clone(caller)
	if got := envMap(WithoutLaneMarkers(caller)); !mapsEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if !slices.Equal(caller, original) {
		t.Fatal("the caller's environment changed")
	}
	// Only guard pairs: no Git config pair is left, nor its count.
	onlyGuard := []string{"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=hook.loomatic-lane-guard.event",
		"GIT_CONFIG_VALUE_0=pre-push", "GIT_CONFIG_KEY_1=hook.dotfiles-lane-guard.event", "GIT_CONFIG_VALUE_1=pre-push"}
	if got := WithoutLaneMarkers(onlyGuard); len(got) != 0 {
		t.Fatalf("only guard pairs: %v", got)
	}
	// A count Git would not read leaves the pairs alone.
	odd := []string{"GIT_CONFIG_COUNT=x", "GIT_CONFIG_KEY_0=hook.dotfiles-lane-guard.event", "GIT_CONFIG_VALUE_0=y"}
	if got := envMap(WithoutLaneMarkers(odd)); !mapsEqual(got, envMap(odd)) {
		t.Fatalf("odd count: %v", got)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if other, ok := b[key]; !ok || other != value {
			return false
		}
	}
	return true
}
