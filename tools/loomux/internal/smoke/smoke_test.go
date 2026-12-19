package smoke

// The provider smoke's read-only half against the in-memory fake provider: what it calls, its line, its refusals.
// (check_provider_smoke.py's provider_primitives, which imported the Python providers until #310.)

import (
	"os"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/service"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func run(t *testing.T, fake *fakes.Provider, argv ...string) (int, string, string) {
	t.Helper()
	var out, errs strings.Builder
	code := Main(argv, Deps{Stdout: &out, Stderr: &errs, New: func(name, tool string) provider.Provider {
		if tool != "loomux-job" || (name != "rex" && name != "herdr") {
			t.Fatalf("provider %s %s", name, tool)
		}
		return fake
	}})
	return code, out.String(), errs.String()
}

func TestTheSmokeCallsOnlyTheReadOnlyPrimitivesAndSaysWhatPassed(t *testing.T) {
	fake := fakes.New()
	fake.Hosts = []shared.Host{{Name: "box2"}}
	own := fake.AddPane("lane-x", "ws1")
	fake.Panes[own].Screen = "a\nb\n"
	code, out, errs := run(t, fake, "herdr")
	if code != 0 || out != "herdr provider primitives list_hosts (1)\n" || errs != "" {
		t.Fatalf("hosts only: %d %q %q", code, out, errs)
	}
	code, out, errs = run(t, fake, "rex", "ws1", own)
	if code != 0 || !strings.HasPrefix(out, "rex provider primitives list_hosts (1), list_panes (1), describe (") ||
		!strings.HasSuffix(out, "), capture (200 lines)\n") {
		t.Fatalf("own pane: %d %q %q", code, out, errs)
	}
	for _, call := range fake.Calls {
		if name := call[0]; name != "list_panes" && name != "describe" && name != "capture" {
			t.Errorf("a call that is not read-only: %v", call)
		}
	}
	// It reads as many lines as a --ready poll does: what loomux-service needs of the provider.
	if !fake.Called("capture", own, service.ReadyLines) {
		t.Errorf("no capture of %d lines: %v", service.ReadyLines, fake.Calls)
	}
}

func TestTheSmokeFailsOnAPrimitivesErrorAndRefusesAnotherUsage(t *testing.T) {
	fake := fakes.New()
	if code, out, errs := run(t, fake, "herdr", "ws1", "w9:p9"); code != 1 || out != "" ||
		!strings.HasPrefix(errs, "the herdr provider: ") {
		t.Fatalf("a missing pane: %d %q %q", code, out, errs)
	}
	for _, argv := range [][]string{nil, {"tmux"}, {"rex", "a", "b", "c"}} {
		if code, _, errs := run(t, fake, argv...); code != 2 || !strings.HasPrefix(errs, "usage: ") {
			t.Errorf("%q: %d %q", argv, code, errs)
		}
	}
}
