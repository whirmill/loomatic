package provider

// test_mux_provider_contract.py's cases that stub a provider's own CLI call (Python: monkeypatch.setattr): a stand-in
// herdr script on the seam's variable, or the Rex provider's RunHook.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// standIn puts a herdr script answering every call with answer (a shell case body may refine it) on LOOMUX_JOB_HERDR.
func standIn(t *testing.T, script string) string {
	bin := t.TempDir()
	log := filepath.Join(bin, "calls.log")
	os.WriteFile(filepath.Join(bin, "herdr"), []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\n"+script), 0o755)
	t.Setenv("LOOMUX_JOB_HERDR", filepath.Join(bin, "herdr"))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH")) // loomux-service's seam has no variable: PATH finds it first
	return log
}

// test_herdr_identity_never_takes_a_bool_for_a_pid
func TestHerdrIdentityNeverTakesABoolForAPid(t *testing.T) {
	standIn(t, `echo '{"result": {"process_info": {"shell_pid": true}}}'`+"\n")
	p := NewHerdr("loomux-job")
	if pid := p.PanePID("w1:p2"); pid != 0 {
		t.Fatalf("a bool taken for pid %d", pid)
	}
	standIn(t, `echo '{"result": {"process_info": {"shell_pid": 1}}}'`+"\n")
	for _, c := range []struct {
		recorded string
		owned    bool
	}{{`{"pane_pid": true}`, false}, {`{"pane_pid": 1}`, true}} {
		owned, err := p.owned(jsonvalue.DecodeObject(c.recorded), "w1:p2", "job-x", "job-x")
		if err != nil || owned != c.owned {
			t.Fatalf("%s: owned %v (%v)", c.recorded, owned, err)
		}
	}
}

// test_rex_names_only_a_missing_session_workspace_gone
func TestRexNamesOnlyAMissingSessionWorkspaceGone(t *testing.T) {
	p := NewRex("loomux-job")
	for _, c := range []struct {
		message string
		status  int
		gone    bool
	}{{`Error: session target "session:01" not found`, 3, true}, {"Error: command not found", 1, false},
		{`Error: session target "session:01" not found`, 1, false}, {`Error: block target "block:01" not found`, 3, false}} {
		p.RunHook = func([]string, float64, bool, []string) (string, error) {
			return "", RexError("rex window failed: "+c.message, c.status)
		}
		_, err := p.OpenPane("session:01-test", "svc-probe", "/tmp", []string{"true"}, nil)
		code, _ := CodeOf(err)
		if (code == WorkspaceGone) != c.gone {
			t.Fatalf("%s (%d): code %q", c.message, c.status, code)
		}
	}
}

// test_herdr_open_workspace_refuses_an_answer_without_a_workspace_and_closes_its_idle_pane
func TestHerdrOpenWorkspaceRefusesAnAnswerWithoutAWorkspaceAndClosesItsIdlePane(t *testing.T) {
	log := standIn(t, `case "$1 $2" in
  "workspace create") echo '{"result": {"workspace": {}, "root_pane": {"pane_id": "ws3:idle"}}}' ;;
  *) echo '{"result": {}}' ;;
esac
`)
	p := NewHerdr("loomux-service")
	_, err := p.OpenWorkspace("services", "svc-web", "/tmp", []string{"true"}, nil)
	if err == nil || !strings.Contains(err.Error(), "herdr workspace create returned no workspace_id") {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(log)
	calls := strings.Split(strings.TrimSpace(string(data)), "\n")
	if calls[len(calls)-1] != "pane close ws3:idle" || strings.Contains(string(data), "tab create") {
		t.Fatal(calls)
	}
}

// test_rex_agent_state_is_the_latest_root_record_whatever_its_stamps_form
func TestRexAgentStateIsTheLatestRootRecordWhateverItsStampsForm(t *testing.T) {
	records := []string{`{"state": "idle", "updated_at": "2026-12-16T09:00:00.123456789Z"}`,
		`{"state": "working", "updated_at": "2026-12-16T10:00:00.5+01:00"}`,
		`{"state": "blocked", "updated_at": "2026-12-16T08:59:59.999Z"}`,
		`{"state": "done", "updated_at": "not a time"}`,
		`{"state": "error", "updated_at": "2026-12-16T09:30:00Z", "id": "child"}`}
	root := func(indexes ...int) string {
		var parts []string
		for _, index := range indexes {
			parts = append(parts, records[index])
		}
		found := RootStatus(jsonvalue.DecodeObject(`{"records": [` + strings.Join(parts, ", ") + `]}`))
		if found == nil {
			return ""
		}
		return found.Str("state")
	}
	for _, c := range []struct {
		indexes []int
		state   string
	}{{[]int{0, 1, 2, 3, 4}, "working"}, {[]int{3, 2}, "blocked"}, {[]int{3}, "done"}, {[]int{4}, ""}} {
		if got := root(c.indexes...); got != c.state {
			t.Fatalf("%v: %q, want %q", c.indexes, got, c.state)
		}
	}
	objects := make([]*jsonvalue.Object, 4)
	for index := range objects {
		objects[index] = jsonvalue.DecodeObject(records[index])
	}
	order := []int{3, 2, 0, 1} // unreadable first, then by time
	for index := 0; index+1 < len(order); index++ {
		if !stampLess(objects[order[index]], objects[order[index+1]]) {
			t.Fatalf("%d not before %d", order[index], order[index+1])
		}
	}
}

// test_all_tool_backends_expose_matching_capabilities (loomux-job's and loomux-service's providers; the lane engine's
// backends are the engine lane's)
func TestAllToolBackendsExposeMatchingCapabilities(t *testing.T) {
	for _, backend := range shared.BackendNames {
		for _, tool := range []string{"loomux-job", "loomux-service"} {
			got := New(backend, tool).Capabilities()
			if len(got) != len(shared.Capabilities[backend]) {
				t.Fatalf("%s %s: %v", backend, tool, got)
			}
		}
	}
}
