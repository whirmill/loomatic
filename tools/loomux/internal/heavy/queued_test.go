package heavy

// test_mux_provider_tools.py: lane-heavy's queued wait beside every terminal it runs in, through the provider's
// sidebar status, in process against the in-memory fake provider.

import (
	"fmt"
	"os"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// test_a_queued_wait_is_a_child_status_beside_each_terminal_and_clears
func TestAQueuedWaitIsAChildStatusBesideEachTerminalAndClears(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:01") // a Rex block and a live Herdr pane: both terminals
	t.Setenv("HERDR_PANE_ID", "w1:p2")
	t.Setenv("HERDR_SOCKET_PATH", "/s")
	t.Setenv("HERDR_ENV", "")
	built := map[string]*fakes.Provider{}
	d := Deps{Provider: func(name string) provider.Provider {
		if built[name] == nil {
			built[name] = fakes.New()
		}
		return built[name]
	}}
	d.showQueued("heavy: queued (2 slots busy)")
	d.showQueued("")
	record := fmt.Sprintf("lane-heavy-%d", os.Getpid())
	for name, ids := range map[string]map[string]any{"rex": {"block_id": "block:01"}, "herdr": {"pane_id": "w1:p2"}} {
		rows := built[name].Sidebar
		if len(rows) != 2 {
			t.Fatalf("%s: %+v", name, rows)
		}
		for index, state := range []string{"working", "clear"} {
			text := map[string]string{"working": "heavy: queued (2 slots busy)", "clear": ""}[state]
			row := rows[index]
			if fmt.Sprint(row.IDs) != fmt.Sprint(ids) || row.State != state || row.Text != text || row.Record != record ||
				row.Badge != "heavy: queued" || row.Source != "lane-heavy" {
				t.Fatalf("%s row %d: %+v", name, index, row)
			}
		}
	}
}

// test_a_provider_failure_never_fails_lane_heavy
func TestAProviderFailureNeverFailsLaneHeavy(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:01")
	t.Setenv("HERDR_ENV", "")
	d := Deps{Provider: func(string) provider.Provider { panic("RuntimeError: no multiplexer") }}
	d.showQueued("heavy: queued (1 slots busy)") // display only: nothing raised
}
