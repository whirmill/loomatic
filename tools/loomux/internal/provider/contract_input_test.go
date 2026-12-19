package provider_test

// test_mux_provider_contract.py: input and screen, agents.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// test_a_failures_code_is_readable_whatever_error_factory_the_tool_gave (Go has one error type: its code is read with
// provider.CodeOf whatever the tool makes of the message)
func TestAFailuresCodeIsReadableWhateverErrorFactoryTheToolGave(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		expected := map[string]string{"rex": "3", "herdr": "pane_not_found"}[h.name]
		_, captured := h.p.Capture(h.gonePane, 0)
		for _, err := range []error{captured, h.p.SendKeys(h.gonePane, "enter")} {
			code, ok := provider.CodeOf(err)
			if !ok || code != expected {
				t.Fatalf("%v: code %q, want %q", err, code, expected)
			}
		}
	})
}

// test_send_text_reaches_the_pane
func TestSendTextReachesThePane(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		pane := h.paneOf(h.open("", "m1", ""))
		if err := h.p.SendText(pane, "typed words"); err != nil {
			t.Fatal(err)
		}
		want(t, h.input(pane), "typed words")
		if h.name == "herdr" {
			want(t, len(rowsOf(h.calls(), "pane", "send-text", pane, "typed words")), 1)
		}
	})
}

// test_send_text_follows_a_rex_block_that_moved_to_another_session_once
func TestSendTextFollowsARexBlockThatMovedToAnotherSessionOnce(t *testing.T) {
	h := newHarness(t, "rex")
	pane := h.paneOf(h.open("", "m1", otherSession))
	h.edit(func(state map[string]any) { state["stale_inspect"] = map[string]any{pane: session} })
	if err := h.p.SendText(pane, "moved words"); err != nil {
		t.Fatal(err)
	}
	want(t, h.input(pane), "moved words")
	var pastes []string
	for _, row := range rowsOf(h.calls(), "api", "call", "block.event") {
		var request map[string]any
		json.Unmarshal([]byte(row[3]), &request)
		pastes = append(pastes, request["session_id"].(string))
	}
	want(t, pastes, []string{session, otherSession})
}

// test_send_keys_reaches_the_pane_one_key_after_another
func TestSendKeysReachesThePaneOneKeyAfterAnother(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		pane := h.paneOf(h.open("", "m1", ""))
		if err := h.p.SendKeys(pane, "down", "enter"); err != nil {
			t.Fatal(err)
		}
		want(t, h.input(pane), "KEY:down\n\n")
	})
}

// test_capture_reads_the_panes_output
func TestCaptureReadsThePanesOutput(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		pane := h.paneOf(h.open("", "screen", ""))
		h.waitFor("the program's output", func() bool { return strings.Contains(h.output(pane), "hello screen") })
		text, err := h.p.Capture(pane, 0)
		if err != nil || !strings.Contains(text, "hello screen") {
			t.Fatal(text, err)
		}
	})
}

// test_capture_with_lines_reads_the_last_ones
func TestCaptureWithLinesReadsTheLastOnes(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		ids, err := h.p.OpenPane(h.workspace, "job-probe", h.base,
			[]string{"sh", "-c", `printf 'one\ntwo\nthree\n'; sleep 60`}, nil)
		if err != nil {
			t.Fatal(err)
		}
		pane := h.paneOf(ids)
		h.waitFor("the program's output", func() bool { return strings.Contains(h.output(pane), "three") })
		capture := func(lines int) string { text, _ := h.p.Capture(pane, lines); return text }
		want(t, capture(1), "three")
		want(t, capture(2), "two\nthree")
		if !strings.HasSuffix(capture(0), "one\ntwo\nthree") {
			t.Fatalf("%q", capture(0))
		}
	})
}

// setAgent is the agent's state: on Rex the program's own report (program prints one), on Herdr the server's.
func (h *harness) setAgent(pane, state string) {
	if h.name == "rex" {
		h.waitFor("the program's status report", func() bool { return strings.Contains(h.output(pane), "7501") })
		return
	}
	h.edit(func(data map[string]any) { data["panes"].(map[string]any)[pane].(map[string]any)["agent"] = state })
}

func agentState(t *testing.T, p provider.Provider, pane string) string {
	state, err := p.AgentState(pane)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// test_agent_state_is_the_agents_reported_state
func TestAgentStateIsTheAgentsReportedState(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		pane := h.paneOf(h.open("", "m1", ""))
		h.setAgent(pane, "working")
		want(t, agentState(t, h.p, pane), "working")
		h.p.ClosePane(pane)
		want(t, agentState(t, h.p, pane), "")
	})
}

// test_agent_state_of_a_gone_pane_is_none
func TestAgentStateOfAGonePaneIsNone(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) { want(t, agentState(t, h.p, h.gonePane), "") })
}

// test_named_agent_state_is_the_state_of_the_agent_called_so
func TestNamedAgentStateIsTheStateOfTheAgentCalledSo(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		pane := h.paneOf(h.open("fix-auth", "m1", ""))
		named := func(name string) string {
			state, err := h.p.NamedAgentState(name)
			if err != nil {
				t.Fatal(err)
			}
			return state
		}
		switch h.name {
		case "rex":
			h.setAgent(pane, "working")
			want(t, agentState(t, h.p, pane), "working")
			want(t, named("fix-auth"), "")
			return
		case "herdr":
			h.edit(func(data map[string]any) {
				row := data["panes"].(map[string]any)[pane].(map[string]any)
				row["agent"], row["agent_name"] = "blocked", "fix-auth"
			})
		default:
			blocked, name := "blocked", "fix-auth"
			h.fake.Panes[pane].Agent, h.fake.Panes[pane].AgentName = &blocked, &name
		}
		want(t, named("fix-auth"), "blocked")
		want(t, named("fix-other"), "")
	})
}

// test_agent_read_hint_names_the_command_that_reads_a_named_agent
func TestAgentReadHintNamesTheCommandThatReadsANamedAgent(t *testing.T) {
	each(t, every, func(t *testing.T, h *harness) {
		before := len(h.calls())
		here, there := h.p.AgentReadHint("fix-auth", ""), h.p.AgentReadHint("fix-db", "box2")
		switch h.name {
		case "herdr":
			want(t, []string{here, there}, []string{"herdr agent read fix-auth --source recent-unwrapped",
				"herdr --machine box2 agent read fix-db --source recent-unwrapped"})
		case "rex":
			want(t, []string{here, there}, []string{"lane read fix-auth", "lane read fix-db"})
		default:
			if !strings.Contains(here, "fix-auth") || !strings.Contains(there, "fix-db") ||
				!strings.Contains(there, "box2") {
				t.Fatal(here, there)
			}
		}
		want(t, len(h.calls()), before)
	})
}
