package lane

// The loomux rename's state directories after its compatibility release (#310, v0.2.0): a job or service recorded
// under the former mux-job or mux-service no longer holds a worktree nor has its gone pane passed on; the records
// under the loomux directories do.

import (
	"os"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

func TestJobRowsAsksNoBackendWhoseOnlyRecordsAreUnderTheFormerDirectory(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	os.MkdirAll(state+"/loomux-job/herdr", 0o755)
	os.MkdirAll(state+"/mux-job/herdr", 0o755)
	os.WriteFile(state+"/mux-job/herdr/build.json", []byte("{}"), 0o644)
	saved := jobStatus
	t.Cleanup(func() { jobStatus = saved })
	var asked []string
	jobStatus = func(backend string) (int, string, string, error) {
		asked = append(asked, backend)
		return 0, `{"jobs": [{"name": "build", "state": "running", "cwd": "/x"}]}`, "", nil
	}
	if rows, err := JobRows(); err != nil || len(rows) != 0 || len(asked) != 0 {
		t.Fatal(rows, err, asked)
	}
}

func TestAGoneServicePaneOfTheFormerRexDirectoryIsNotPassedOn(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.expectService()
	keys := []string{"block_id", "window_id", "session_id"}
	s.fake.name, s.fake.idKeys = "rex", keys
	s.fake.childEnv = func() ([]provider.KV, error) {
		return []provider.KV{{Key: "CLI", Value: s.base + "/cli-bin/mux-cli"}}, nil
	}
	os.Remove(s.services + "/tunnel.json")
	os.MkdirAll(s.state+"/loomux-service/rex", 0o755)
	writeJSONFile(t, s.state+"/loomux-service/rex/web.json", map[string]any{"block_id": "w1:p2", "token": "new"})
	os.MkdirAll(s.state+"/mux-service/rex", 0o755)
	writeJSONFile(t, s.state+"/mux-service/rex/tunnel.json", map[string]any{"block_id": "w1:p6", "token": "generation"})
	if told := s.fire("w1:p6", "", "pane.exited"); len(told) != 0 || len(s.servicesCalled()) != 0 {
		t.Fatalf("the former record's pane: %v %q", told, s.servicesCalled())
	}
	called := "closed w1:p2 --name web --token new LOOMUX_BACKEND=rex PATH=" + s.base + "/cli-bin"
	if told := s.fire("w1:p2", "", "pane.exited"); len(told) != 0 || strings.Join(s.servicesCalled(), "|") != called {
		t.Fatalf("the loomux record's pane: %v %q", told, s.servicesCalled())
	}
}
