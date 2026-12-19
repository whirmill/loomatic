// Package gputest is the GPU unit's test support (imported by its tests only, never by a command): the checkout's
// paths, file and JSON helpers, and bash runs in the hermetic environment (tests/gokit). It imports none of the
// unit's packages, so any of their in-package tests may use it.
package gputest

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/pyjson"
)

// Repo is the checkout's root (the directory of go.mod).
func Repo() string {
	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			panic("gputest: no go.mod above " + file)
		}
		dir = parent
	}
}

// GPU is the checkout's tools/gpu.
func GPU() string { return filepath.Join(Repo(), "tools/gpu") }

// Path is a path in the checkout.
func Path(relative string) string { return filepath.Join(Repo(), relative) }

// Root is a new temporary directory for one test, symlinks resolved (macOS's /var is one).
func Root(t testing.TB) string {
	t.Helper()
	return gokit.Home(t)
}

// Write writes content to path, making its parents.
func Write(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Executable writes an executable script.
func Executable(t testing.TB, path, content string) {
	t.Helper()
	Write(t, path, content)
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// Read is a file's text ("" when absent).
func Read(t testing.TB, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// Copy copies a file, making the target's parents.
func Copy(t testing.TB, source, target string) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	Write(t, target, string(data))
}

// Exists is whether path exists (links not followed).
func Exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// IsFile is whether path is a regular file.
func IsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Loads decodes Python-compatible JSON (ordered objects, Python numbers), failing the test on an error.
func Loads(t testing.TB, text string) any {
	t.Helper()
	value, err := pyjson.Loads(text)
	if err != nil {
		t.Fatalf("invalid JSON (%v): %q", err, text)
	}
	return value
}

// LoadFile decodes a JSON file.
func LoadFile(t testing.TB, path string) any { t.Helper(); return Loads(t, Read(t, path)) }

// Object decodes a JSON object.
func Object(t testing.TB, text string) py.Object {
	t.Helper()
	object, ok := Loads(t, text).(py.Object)
	if !ok {
		t.Fatalf("no JSON object: %q", text)
	}
	return object
}

// Dumps is json.dumps(value) (", " and ": ", ASCII-escaped, a py.Object's key order kept).
func Dumps(t testing.TB, value any) string {
	t.Helper()
	text, err := pyjson.Dumps(value, jsonout.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// JSON writes value as JSON to path.
func JSON(t testing.TB, path string, value any) {
	t.Helper()
	Write(t, path, Dumps(t, value))
}

// Result is a finished process.
type Result struct {
	Code           int
	Stdout, Stderr string
}

// Run runs argv with environ, stdin and a working directory ("" keeps the test's), within timeout.
func Run(t testing.TB, environ []string, stdin, dir string, timeout time.Duration, argv ...string) Result {
	t.Helper()
	command := exec.Command(argv[0], argv[1:]...)
	command.Env, command.Dir = environ, dir
	if stdin == "\x00devnull" {
		command.Stdin = nil
	} else {
		command.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Start(); err != nil {
		t.Fatalf("start %v: %v", argv, err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(timeout):
		_ = command.Process.Kill()
		<-done
		t.Fatalf("%v timed out after %s; stderr: %s", argv, timeout, stderr.String())
	}
	code := 0
	if exitError, ok := err.(*exec.ExitError); ok {
		code = exitError.ExitCode()
	} else if err != nil {
		t.Fatalf("%v: %v", argv, err)
	}
	return Result{code, stdout.String(), stderr.String()}
}

// DevNull as Run's stdin gives the process /dev/null.
const DevNull = "\x00devnull"

// Bash runs `bash -c script - args...` in the hermetic environment (PATH: the system directories).
func Bash(t testing.TB, script string, args ...string) Result {
	t.Helper()
	environ := gokit.Env(t, "PATH="+gokit.SystemPath())
	// The test kit's helper: script is the calling test's own fixture.
	// nosemgrep: subprocess-shell-true-go
	return Run(t, environ, DevNull, "", 30*time.Second, append([]string{"bash", "-c", script, "-"}, args...)...)
}

// Quote is a JSON string (the Python tests' json.dumps(str(path)) in a bash script).
func Quote(text string) string {
	data, _ := json.Marshal(text)
	return string(data)
}

// Capture is a writer whose text a test reads.
type Capture = bytes.Buffer

// Discard is io.Discard.
var Discard io.Writer = io.Discard
