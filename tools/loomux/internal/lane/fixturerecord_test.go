package lane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// The fixture's assign rewrites the records of a lane that a watch may follow already (#584): each is another file
// renamed into place, as the engine's own writes are, never the same one truncated and written again, which that watch
// may read empty.
func TestTheFixturesAssignReplacesTheLanesRecordsWhole(t *testing.T) {
	lanes := stateDirFixture(t)
	meta := filepath.Join(lanes, "lane-o", ".meta")
	os.MkdirAll(meta, 0o755)
	writeJSONFile(t, meta+"/lane.json", jsonvalue.NewObject("pane_id", "w1:p1"))
	assign(t, lanes, "lane-o", 1, "", "send-1", nil)
	for _, name := range []string{"lane.json", "assignment.json"} {
		before, err := os.Open(meta + "/" + name) // held open: its inode is no other file's meanwhile
		if err != nil {
			t.Fatal(err)
		}
		defer before.Close()
		assign(t, lanes, "lane-o", 2, "", "send-2", nil)
		was, _ := before.Stat()
		now, err := os.Stat(meta + "/" + name)
		if err != nil || os.SameFile(was, now) {
			t.Errorf("%s was written in place (%v): a watch may read it empty", name, err)
		}
	}
	if now := jsonvalue.ReadObject(meta + "/assignment.json"); now.Value("send_id") != "send-2" ||
		jsonvalue.ReadObject(meta+"/lane.json").Value("pane_id") != "w1:p1" {
		t.Error("the records:", now, fileText(meta+"/lane.json"))
	}
}
