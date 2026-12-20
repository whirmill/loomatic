package job

// The record directory after the loomux rename's compatibility release (#310, v0.2.0): only loomux-job/<provider> is
// read, a record a release before the switch left under mux-job/<provider> is not; and prune's fail-closed close.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

func TestARecordUnderTheFormerMuxJobDirectoryIsNotRead(t *testing.T) {
	r := newRuns(t)
	former := filepath.Join(r.home, "state/mux-job/fake")
	os.MkdirAll(former, 0o700)
	record := `{"backend": "fake", "name": "old", "state": "done", "token": "t-former", "summary": "former record"}`
	os.WriteFile(filepath.Join(former, "old.json"), []byte(record), 0o600)
	r.fabricate("new", "done", 5)
	want(t, r.names(), []string{"new"})
	status := r.cli([]string{"status"})
	if status.code != 0 || strings.Contains(status.stdout, "old") || !strings.Contains(status.stdout, "new") {
		t.Fatalf("status: %d %q", status.code, status.stdout)
	}
	if r.jobs.Store.ReadRecord("old") != nil {
		t.Fatal("the former record is read")
	}
	want(t, r.cli([]string{"clean"}).code, 0)
	want(t, r.cli([]string{"prune"}).code, 0)
	if data, err := os.ReadFile(filepath.Join(former, "old.json")); err != nil || string(data) != record {
		t.Fatalf("clean or prune touched the former directory: %q %v", data, err)
	}
}

// locateFailsAfterClose is the fake whose Locate fails for a pane once it was asked to close it.
type locateFailsAfterClose struct {
	*fakes.Provider
	closed map[string]bool
}

func (p *locateFailsAfterClose) ClosePane(id string) error {
	p.closed[id] = true
	return p.Provider.ClosePane(id)
}

func (p *locateFailsAfterClose) Locate(ids provider.IDs, label string) (provider.IDs, error) {
	if p.closed[jsonvalue.Str(ids.Value("pane_id"))] {
		return nil, errors.New("fake locate failed")
	}
	return p.Provider.Locate(ids, label)
}

func TestPruneKeepsAJobWhosePaneCannotBeToldClosedAfterItsClose(t *testing.T) {
	r := newRuns(t)
	pane := r.provider.AddPane(LabelOf("old"), "")
	r.fabricate("old", "done", 3*86400, "pane_id", pane, "workspace_id", "ws1")
	r.jobs.Provider = &locateFailsAfterClose{r.provider, map[string]bool{}}
	want(t, r.cli([]string{"prune"}).code, 0)
	if len(r.calls("close_pane")) != 1 {
		t.Fatalf("prune never closed the expired job's pane: %v", r.calls("close_pane"))
	}
	for _, suffix := range []string{".json", ".log"} {
		if _, err := os.Stat(r.files("old", suffix)); err != nil {
			t.Fatalf("prune removed a job whose pane it could not tell closed (old%s): %v", suffix, err)
		}
	}
}
