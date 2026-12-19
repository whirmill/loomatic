// Package fakecli is the Go port of the subprocess fakes of mux's former tools/mux/tests/fakes/fake_mux_fixtures.py: FAKE_REX (a
// stateful rex CLI whose `window new` really runs the window's command) and FAKE_HERDR_PANES (a stateful herdr CLI
// whose tabs really run their typed line), with fake_rex_hygiene.py's guard and strict session scoping.
//
// A test binary runs them: Install writes bin/<name>, a wrapper that runs the test binary with MarkerEnv set, and the
// package's TestMain calls Dispatch first, which runs the fake (and exits) when the marker is there. The marker is
// removed before the fake runs, so the programs a fake starts never become fakes themselves. Test support only: no
// command imports this package.
package fakecli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// MarkerEnv names the fake a wrapper runs.
const MarkerEnv = "LOOMUX_GO_FAKE_CLI"

// Dispatch runs the fake MarkerEnv names and exits with its status; without the marker it returns.
func Dispatch() {
	name := os.Getenv(MarkerEnv)
	if name == "" {
		return
	}
	os.Unsetenv(MarkerEnv)
	switch name {
	case "rex":
		os.Exit(Rex(os.Args[1:]))
	case "herdr":
		os.Exit(Herdr(os.Args[1:]))
	}
	fmt.Fprintf(os.Stderr, "fakecli: no fake %q\n", name)
	os.Exit(2)
}

// Install writes bin/<name> for each fake name ("rex", "herdr"): a wrapper running this test binary as that fake.
func Install(bin string, names ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	for _, name := range names {
		script := fmt.Sprintf("#!/bin/sh\n%s=%s exec '%s' \"$@\"\n", MarkerEnv, name, strings.ReplaceAll(self, "'", `'\''`))
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// State is a fake's state file, read and written as plain JSON.
type State = map[string]any

// load reads the state file.
func load(path string) State {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakecli: %v\n", err)
		os.Exit(2)
	}
	state := State{}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	if err := decoder.Decode(&state); err != nil {
		fmt.Fprintf(os.Stderr, "fakecli: %s: %v\n", path, err)
		os.Exit(2)
	}
	return state
}

// save replaces the state file atomically (readers never see a truncated file).
func save(path string, state State) {
	data, _ := json.Marshal(state)
	scratch := path + ".tmp"
	os.WriteFile(scratch, data, 0o644)
	os.Rename(scratch, path)
}

// locked runs change on the state under the state's lock file (<state without its suffix>.lock) and saves it.
func locked[T any](path string, change func(State) T) T {
	lock := strings.TrimSuffix(path, filepath.Ext(path)) + ".lock"
	file, err := os.OpenFile(lock, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		defer file.Close()
		syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
	}
	state := load(path)
	result := change(state)
	save(path, state)
	return result
}

// logCall appends argv as one JSON line to the state's log.
func logCall(state State, argv []string) {
	path, _ := state["log"].(string)
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer file.Close()
	data, _ := json.Marshal(argv)
	file.Write(append(data, '\n'))
}

func option(argv []string, flag string) (string, bool) {
	for index, word := range argv {
		if word == flag && index+1 < len(argv) {
			return argv[index+1], true
		}
	}
	return "", false
}

func has(argv []string, word string) bool {
	for _, item := range argv {
		if item == word {
			return true
		}
	}
	return false
}

func prefix(argv []string, words ...string) bool {
	if len(argv) < len(words) {
		return false
	}
	for index, word := range words {
		if argv[index] != word {
			return false
		}
	}
	return true
}

func printJSON(value any) {
	data, _ := json.Marshal(value)
	fmt.Println(string(data))
}

func object(value any) map[string]any {
	found, _ := value.(map[string]any)
	return found
}

func list(value any) []any {
	found, _ := value.([]any)
	return found
}

func str(value any) string {
	found, _ := value.(string)
	return found
}

func number(value any) int {
	switch v := value.(type) {
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		return v.String() != "0"
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}
