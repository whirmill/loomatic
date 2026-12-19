package notify

import (
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// test_the_notifier_names_the_terminal_through_describe (test_mux_provider_tools.py)
func TestTheNotifierNamesTheTerminalThroughDescribe(t *testing.T) {
	fake := fakes.New()
	fake.WorkspaceList = [][2]string{{"ws1", "loomatic"}} // FakeProvider(workspaces={"ws1": "loomatic"})
	pane := fake.AddPane("coord", "")
	var asked [][2]string
	saved := newProvider
	t.Cleanup(func() { newProvider = saved })
	newProvider = func(name, tool string) provider.Provider {
		asked = append(asked, [2]string{name, tool})
		return fake
	}
	if m := compose("Claude Code", "repo", "Why?", "", "question", nil, pane); !strings.HasPrefix(m.body,
		"Herdr loomatic / coord on ") {
		t.Fatalf("%q", m.body)
	}
	if m := compose("Claude Code", "repo", "Why?", pane, "question", nil, ""); !strings.HasPrefix(m.body,
		"Rex loomatic / coord on ") {
		t.Fatalf("%q", m.body)
	}
	if !slices.Equal(asked, [][2]string{{"herdr", "loomux-notify"}, {"rex", "loomux-notify"}}) {
		t.Fatalf("asked %v", asked)
	}
	fake.Vanish(pane)
	if m := compose("Codex", "repo", "", pane, "question", nil, ""); !strings.HasPrefix(m.body, "Rex "+pane+" on ") {
		t.Fatalf("%q", m.body)
	}
}
