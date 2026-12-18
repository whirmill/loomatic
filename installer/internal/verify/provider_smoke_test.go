package verify

// test_check_provider_smoke.py, its Go part: verify asks check_provider_smoke.py's terminal guard (which stays
// Python until the mux unit's port) before a --write smoke, and gives its answers as they are
// (ProviderWriteTerminalGuardTests, through the bridge). The rest of that suite tests check_provider_smoke.py and
// check_herdr_runtime.py themselves, which stay Python with their tests (PR B: their port is the mux unit's).

import (
	"strings"
	"testing"
)

func TestTheProviderWriteTerminalGuardIsThePythonGuardsAnswer(t *testing.T) {
	for _, item := range []struct {
		name, provider string
		environ        []string
		reason         string // "": the write proceeds
	}{
		{"herdr write requires a pane id, not HERDR_ENV", "herdr", []string{"HERDR_ENV=1"}, "HERDR_PANE_ID is unset"},
		{"herdr write proceeds from its own pane with an inherited Rex block", "herdr",
			[]string{"HERDR_PANE_ID=w1:p1", "REX_BLOCK=block:01"}, ""},
		{"rex write refuses a Herdr pane even with its inherited block", "rex",
			[]string{"HERDR_PANE_ID=w1:p1", "REX_BLOCK=block:01"}, "current Herdr pane owns it"},
		{"rex write proceeds when only HERDR_ENV is inherited", "rex", []string{"HERDR_ENV=1", "REX_BLOCK=block:01"}, ""},
	} {
		t.Run(item.name, func(t *testing.T) {
			v, _ := guardRun(t)
			v.env(item.environ...)
			r := &runner{deps: v.deps, out: &v.out, err: &v.out}
			got := r.providerTerminalReason(item.provider)
			if (item.reason == "" && got != "") || !strings.Contains(got, item.reason) {
				t.Errorf("reason %q, want %q", got, item.reason)
			}
		})
	}
}
