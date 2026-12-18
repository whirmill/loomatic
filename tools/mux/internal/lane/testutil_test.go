package lane

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/mux/internal/pyjson"
)

// mustObject is a JSON object literal.
func mustObject(text string) *pyjson.Object {
	object := pyjson.LoadsObject(text)
	if object == nil {
		panic("not a JSON object: " + text)
	}
	return object
}

var _ = testing.Verbose

// runProgram runs program with args in environ: its exit code and output (bounded by 60 s).
func runProgram(t *testing.T, program string, args []string, environ []string) laneRun {
	t.Helper()
	command := exec.Command(program, args...)
	command.Env = environ
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	timer := time.AfterFunc(60*time.Second, func() { command.Process.Kill() })
	err := command.Run()
	timer.Stop()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return laneRun{code, out.String(), errOut.String()}
}

// jsonRows is a JSON list of objects (status --json).
func jsonRows(t *testing.T, text string) []map[string]any {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal([]byte(text), &rows); err != nil {
		t.Fatalf("%v: %q", err, text)
	}
	return rows
}

// writeScript writes an executable file.
func writeScript(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

// assign writes a lane's assignment record as a send's, keyed to the pane identity its start record names (a server
// and an instance are added to the start record when it has none). sent: the send's time.
func assign(t *testing.T, directory, lane string, sent float64, resultFile, sendID string, fields map[string]any) map[string]any {
	t.Helper()
	startPath := filepath.Join(directory, lane, ".meta", "lane.json")
	start := map[string]any{}
	data, err := os.ReadFile(startPath)
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(data, &start)
	if _, ok := start["server"]; !ok {
		start["server"] = "fake-server"
	}
	if _, ok := start["instance"]; !ok {
		start["instance"] = "fake-instance-" + lane
	}
	data, _ = json.Marshal(start)
	os.WriteFile(startPath, data, 0o644)
	provider := "herdr"
	if backend, ok := start["backend"].(string); ok && backend != "" {
		provider = backend
	}
	if sendID == "" {
		sendID = "send-" + lane
	}
	var result any
	if resultFile != "" {
		result = resultFile
	}
	record := map[string]any{"v": 1, "target": lane, "provider": provider, "server": start["server"],
		"pane": start["pane_id"], "instance": start["instance"], "send_id": sendID, "result_path": result, "sent": sent,
		"submitted": nil, "checkpoints": nil, "announced": nil, "delivered": nil, "failure": nil,
		"updated": float64(time.Now().UnixNano()) / 1e9}
	for key, value := range fields {
		record[key] = value
	}
	data, _ = json.Marshal(record)
	os.MkdirAll(filepath.Dir(startPath), 0o755)
	if err := os.WriteFile(filepath.Join(directory, lane, ".meta", "assignment.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return record
}
