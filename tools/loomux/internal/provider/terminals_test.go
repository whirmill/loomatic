package provider

import (
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// test_terminals_are_the_providers_this_process_runs_in (test_mux_provider_tools.py)
func TestTerminalsAreTheProvidersThisProcessRunsIn(t *testing.T) {
	rex := Terminal{"rex", jsonvalue.NewObject("block_id", "block:01")}
	herdr := Terminal{"herdr", jsonvalue.NewObject("pane_id", "w1:p2")}
	for _, c := range []struct {
		env  shared.Env
		want []Terminal
	}{
		{shared.Env{"REX_BLOCK": "block:01"}, []Terminal{rex}},
		{shared.Env{"REX_BLOCK": "block:01", "HERDR_ENV": "1", "HERDR_PANE_ID": "w1:p2", "HERDR_SOCKET_PATH": "/s"},
			[]Terminal{herdr}},
		{shared.Env{"REX_BLOCK": "block:01", "HERDR_PANE_ID": "w1:p2", "HERDR_SOCKET_PATH": "/s"},
			[]Terminal{rex, herdr}},
		{shared.Env{"HERDR_PANE_ID": "w1:p2"}, nil}, // no server socket: not a live Herdr pane
		{shared.Env{}, nil},
	} {
		got := Terminals(c.env)
		if len(got) != len(c.want) {
			t.Fatalf("%v: %v", c.env, got)
		}
		for index := range got {
			if got[index].Name != c.want[index].Name || jsonvalue.Dump(got[index].IDs) != jsonvalue.Dump(c.want[index].IDs) {
				t.Fatalf("%v: %v", c.env, got)
			}
		}
	}
}
