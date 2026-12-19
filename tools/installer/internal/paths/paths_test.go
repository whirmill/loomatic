package paths

import (
	"os"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// test_loomatic_paths.py: the knobs read only their LOOMATIC_ names, and a managed CLI shim is one this bootstrap
// wrote (a DOTFILES_ knob or a "by dotfiles bootstrap" shim is not read as ours).

func TestAKnobIsReadUnderItsLoomaticNameOnly(t *testing.T) {
	if got := KnobName("PROBE_TIMEOUT"); got != "LOOMATIC_PROBE_TIMEOUT" {
		t.Fatalf("KnobName: %q", got)
	}
	variable, value, ok := Knob("PROBE_TIMEOUT", MapEnviron(map[string]string{"LOOMATIC_PROBE_TIMEOUT": "5"}))
	if variable != "LOOMATIC_PROBE_TIMEOUT" || value != "5" || !ok {
		t.Errorf("Knob: %q %q %v", variable, value, ok)
	}
	for _, environ := range []map[string]string{{}, {"LOOMATIC_PROBE_TIMEOUT": ""}, {"DOTFILES_PROBE_TIMEOUT": "5"}} {
		if _, _, ok := Knob("PROBE_TIMEOUT", MapEnviron(environ)); ok {
			t.Errorf("%v: a knob was read", environ)
		}
		if got := KnobValue("PROBE_TIMEOUT", MapEnviron(environ)); got != "" {
			t.Errorf("%v: KnobValue %q", environ, got)
		}
	}
}

func TestAManagedShimIsOneThisBootstrapWrote(t *testing.T) {
	for _, kind := range []string{"Pi", "browser"} {
		header := ShimHeader(kind)
		if !IsManagedShim(header+"exec node cli \"$@\"\n", kind) || !IsManagedShim(header, "") {
			t.Errorf("%s: its own header is not managed", kind)
		}
		if IsManagedShim(header, "other") {
			t.Errorf("%s: matched another kind", kind)
		}
		former := strings.Replace(header, "by loomatic bootstrap.", "by dotfiles bootstrap.", 1)
		if IsManagedShim(former, kind) {
			t.Errorf("%s: the former header is managed", kind)
		}
	}
	if IsManagedShim("#!/bin/sh\nexec node cli\n", "") {
		t.Error("a foreign script is managed")
	}
}
