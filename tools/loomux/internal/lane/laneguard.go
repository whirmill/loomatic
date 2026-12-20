package lane

// The laneguard Herdr plugin's hook (herdr-plugins/laneguard/laneguard.py): each pane-state event of this Herdr server
// (pane.agent_status_changed, pane.exited, pane.closed) goes to the lane guard (Hook) over the Herdr provider. The
// event is in HERDR_PLUGIN_EVENT_JSON (`event` and `data`; HERDR_PLUGIN_EVENT names the event when set). Silent on any
// failure. Run as `loomux --as=herdr_laneguard` (the multi-call binary's entry; the plugin's manifest names it in the
// switchover). The Python's library lookup (lib_dir, laneguard.LAUNCHER) has no Go counterpart: the engine is in the
// binary.

import (
	"encoding/json"
	"os"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// LaneguardEntry is the multi-call binary's entry name for the plugin's hook.
const LaneguardEntry = "herdr_laneguard"

// LaneguardMain runs the hook on the event in the environment: always 0.
func LaneguardMain() (code int) {
	defer func() {
		if recover() != nil {
			code = 0
		}
	}()
	raw := os.Getenv("HERDR_PLUGIN_EVENT_JSON")
	if raw == "" {
		raw = "{}"
	}
	var event map[string]any
	if json.Unmarshal([]byte(raw), &event) != nil || event == nil {
		return 0
	}
	data, _ := event["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	var kind any = os.Getenv("HERDR_PLUGIN_EVENT")
	if kind == "" {
		kind = event["event"]
		if kind == nil {
			kind = ""
		}
	}
	resetCtx()
	if loadConfig() != nil {
		return 0
	}
	return Hook(provider.New("herdr", "laneguard"), kind, data["pane_id"], data["agent_status"])
}
