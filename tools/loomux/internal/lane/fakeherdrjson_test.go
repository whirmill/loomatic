package lane

// FAKE_HERDR_JSON of tools/mux/tests/fakes/fake_mux_fixtures.py: a Herdr beside Rex (pane list, agent get, pane close
// over a JSON state file of panes and agents).

import (
	"encoding/json"
	"fmt"
	"os"
)

func herdrAnswer(result any, code string) int {
	if code != "" {
		data, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code}})
		fmt.Println(string(data))
		return 1
	}
	data, _ := json.Marshal(map[string]any{"result": result})
	fmt.Println(string(data))
	return 0
}

func herdrJSONMain(argv []string) int {
	path := os.Getenv("FAKE_HERDR_STATE")
	state := map[string]any{}
	data, _ := os.ReadFile(path)
	json.Unmarshal(data, &state)
	line, _ := json.Marshal(argv)
	appendLine(fmt.Sprint(state["log"]), string(line))
	panes, agents := anyList(state["panes"]), anyList(state["agents"])
	switch {
	case prefixed(argv, "pane", "list"):
		return herdrAnswer(map[string]any{"panes": panes}, "")
	case prefixed(argv, "agent", "get") && len(argv) > 2:
		for _, item := range agents {
			agent := item.(map[string]any)
			if agent["name"] == argv[2] || agent["pane_id"] == argv[2] {
				return herdrAnswer(map[string]any{"agent": agent}, "")
			}
		}
		return herdrAnswer(nil, "agent_not_found")
	case prefixed(argv, "pane", "close") && len(argv) > 2:
		found := false
		var keptPanes, keptAgents []any
		for _, item := range panes {
			if item.(map[string]any)["pane_id"] == argv[2] {
				found = true
			} else {
				keptPanes = append(keptPanes, item)
			}
		}
		if !found {
			return herdrAnswer(nil, "pane_not_found")
		}
		for _, item := range agents {
			if item.(map[string]any)["pane_id"] != argv[2] {
				keptAgents = append(keptAgents, item)
			}
		}
		state["panes"], state["agents"] = orEmptyList(keptPanes), orEmptyList(keptAgents)
		scratch := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
		data, _ := json.Marshal(state)
		os.WriteFile(scratch, data, 0o644)
		os.Rename(scratch, path)
		return herdrAnswer(map[string]any{}, "")
	}
	fmt.Fprintf(os.Stderr, "fake herdr: unexpected %v\n", argv)
	return herdrAnswer(nil, "unexpected")
}

func orEmptyList(items []any) []any {
	if items == nil {
		return []any{}
	}
	return items
}
