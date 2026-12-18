package lane

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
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
