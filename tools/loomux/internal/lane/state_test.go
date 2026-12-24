package lane

// tools/mux/tests/lane/test_lane_state.py: lane's state records (atomic writes) and the state directory's lock
// (re-entrant, bounded, traced on request).

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// recordWriterMain writes the record argv[1] 299 times (n 1..299, a 400 kB pad), as the Python test's writer.
func recordWriterMain() int {
	pad := strings.Repeat("x", 400_000)
	for n := 1; n < 300; n++ {
		if err := writeJSON(os.Args[1], jsonvalue.NewObject("pane_id", "w1:p1", "allow", []any{"merge"}, "pad", pad, "n", n)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return 0
}

func stateDirFixture(t *testing.T, extra ...string) string {
	base := t.TempDir()
	os.MkdirAll(base+"/lane", 0o755)
	t.Setenv("XDG_STATE_HOME", base)
	for _, entry := range extra {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	resetCtx()
	loadConfig()
	t.Cleanup(resetCtx)
	return base + "/lane"
}

func dirNames(directory string) string {
	entries, _ := os.ReadDir(directory)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return strings.Join(names, ",")
}

func TestAReaderNeverSeesAPartialRecord(t *testing.T) {
	osTest(t, "it starts a real child process")
	directory := stateDirFixture(t)
	record := directory + "/lane-r/.meta/lane.json"
	os.MkdirAll(filepath.Dir(record), 0o755)
	pad := strings.Repeat("x", 400_000)
	writeJSON(record, jsonvalue.NewObject("pane_id", "w1:p1", "allow", []any{"merge"}, "pad", pad, "n", 0))
	self, _ := os.Executable()
	writer := exec.Command(self, record)
	writer.Env = append(os.Environ(), laneFakeEnv+"=record-writer")
	writer.Stderr = os.Stderr
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- writer.Wait() }()
	reads := 0
	for finished := false; !finished || reads == 0; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			finished = true
		default:
		}
		data := jsonvalue.ReadObject(record)
		if data == nil || data.Value("pad") != pad {
			t.Fatal("a partial record")
		}
		reads++
	}
	if floatOf(jsonvalue.ReadObject(record).Value("n")) != 299 || dirNames(filepath.Dir(record)) != "lane.json" {
		t.Error(dirNames(filepath.Dir(record)))
	}
}

func TestAFailedWriteKeepsTheOldRecordAndNoTemporary(t *testing.T) {
	directory := stateDirFixture(t)
	record := directory + "/lane-f/.meta/lane.json"
	os.MkdirAll(filepath.Dir(record), 0o755)
	writeJSON(record, jsonvalue.NewObject("pane_id", "w1:p1", "allow", []any{}))
	if info, _ := os.Stat(record); info.Mode().Perm() != 0o644 {
		t.Fatal(info.Mode())
	}
	savedSync, savedRename := shared.Fsync, shared.Rename
	t.Cleanup(func() { shared.Fsync, shared.Rename = savedSync, savedRename })
	shared.Fsync = func(*os.File) error { return errors.New("disk full") }
	if err := writeJSON(record, jsonvalue.NewObject("pane_id", "w1:p1", "allow", []any{"merge"})); err == nil {
		t.Fatal("the write never flushed: no error")
	}
	shared.Fsync = savedSync
	if jsonvalue.Dump(jsonvalue.ReadObject(record)) != `{"pane_id": "w1:p1", "allow": []}` || dirNames(filepath.Dir(record)) != "lane.json" {
		t.Fatal(fileText(record), dirNames(filepath.Dir(record)))
	}
	shared.Rename = func(string, string) error { return errors.New("read-only") }
	if _, err := UpdateRecord(record, func(data *jsonvalue.Object) bool { data.Set("allow", []any{"merge"}); return true }, false,
		nil); err == nil {
		t.Fatal("no error")
	}
	if len(anyList(jsonValue(fileText(record))["allow"])) != 0 || dirNames(filepath.Dir(record)) != "lane.json" {
		t.Error(fileText(record))
	}
}

func jsonValue(text string) map[string]any {
	rows := []map[string]any{}
	if err := json.Unmarshal([]byte("["+text+"]"), &rows); err != nil || len(rows) == 0 {
		return nil
	}
	return rows[0]
}

func TestUpdateRecordSkipsARecordBeingCreatedOrGone(t *testing.T) {
	directory := stateDirFixture(t)
	record := directory + "/lane-e/.meta/lane.json"
	os.MkdirAll(filepath.Dir(record), 0o755)
	os.WriteFile(record, nil, 0o644)
	change := func(data *jsonvalue.Object) bool { data.Set("brief", "b"); return true }
	if written, _ := UpdateRecord(record, change, false, nil); written != nil || fileText(record) != "" {
		t.Fatal(written)
	}
	os.Remove(record)
	if written, _ := UpdateRecord(record, change, false, nil); written != nil || exists(record) {
		t.Error(written)
	}
}

var _ = bufio.NewReader
var _ = syscall.EPERM
var _ = time.Now

// TestTheLaneRecordsArePutOnDiskBeforeTheirReplace: every lane record write flushes its temporary file before the
// rename, as mux_shared's write_json, write_private and replace_file do by default (Go-only: the fsync parity fix).
func TestTheLaneRecordsArePutOnDiskBeforeTheirReplace(t *testing.T) {
	stateDirFixture(t)
	fake := fakes.New()
	where := instanceOn(t, fake, fake.AddPane("editor", ""))
	directory, _ := LaneMeta("lane-a")
	saved := shared.Fsync
	t.Cleanup(func() { shared.Fsync = saved })
	flushed := 0
	shared.Fsync = func(file *os.File) error { flushed++; return saved(file) }
	for _, test := range []struct {
		what  string
		write func() error
	}{
		{"assignment record", func() error { _, err := Rotate(directory, where, "lane-a", "/r.md", ""); return err }},
		{"cursor", func() error {
			_, err := WriteCursor(directory, "block:01", "s1", jsonvalue.NewObject("checkpoint", 1))
			return err
		}},
		{"put", func() error { _, _, err := PutLocal("lane-a", "note.txt", []byte("x")); return err }},
		{"state record", func() error { return writeJSON(directory+"/lane.json", jsonvalue.NewObject("pane_id", "w1:p1")) }},
	} {
		before := flushed
		if err := test.write(); err != nil || flushed == before {
			t.Errorf("%s: written without a flush (%v)", test.what, err)
		}
	}
}
