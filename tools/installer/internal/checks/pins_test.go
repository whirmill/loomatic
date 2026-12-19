package checks

// test_package_lists.py (test_the_runtime_probes_check_the_mise_toml_pins): the runtime probes compare the installed
// version with installer/mise.toml's pin (Herdr's in check_provider_smoke.py, which stays Python; Rex's and
// Worktrunk's here), read through misePin.

import (
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
)

func TestTheRuntimeProbesCheckTheMiseTomlPins(t *testing.T) {
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"github:herdrdev/herdr": "0.9.5", "http:rex": "1.0.1", "aqua:max-sixty/worktrunk": "0.84.0"} {
		if got, err := misePin(repo, key); err != nil || got != want {
			t.Errorf("%s: %q %v, want %s", key, got, err, want)
		}
	}
}
