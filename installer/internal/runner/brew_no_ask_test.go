package runner

// test_package_lists.py (BrewNoAskTests, moved there from test_package_batching.py): Homebrew 7 asks before
// installing unless HOMEBREW_NO_ASK is set; the runner sets it for brew only. Python's patch of subprocess.run is a
// command that prints the environment it got.

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// runEnv is the environment command (by name, a stub printing its environment) ran in, through Run.
func runEnv(t *testing.T, name string, env []string) []string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec /usr/bin/env\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	result, err := (&Runner{Out: &out}).Run([]string{path, "install", "x"}, Options{Capture: true, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(result.Stdout), "\n")
}

func TestBrewGetsNoAsk(t *testing.T) {
	for _, command := range [][]string{{"brew", "install", "redis"}, {"/opt/homebrew/bin/brew", "install", "--cask", "x"}} {
		env := UnattendedEnv(command, nil)
		if !slices.Contains(env, "HOMEBREW_NO_ASK=1") || !slices.Contains(env, "PATH="+os.Getenv("PATH")) {
			t.Errorf("%v: %v", command, env)
		}
	}
	if got := runEnv(t, "brew", nil); !slices.Contains(got, "HOMEBREW_NO_ASK=1") || !slices.Contains(got, "PATH="+os.Getenv("PATH")) {
		t.Errorf("brew ran in %v", got)
	}
}

func TestCallerEnvIsKept(t *testing.T) {
	want := []string{"PATH=/bin", "A=b", "HOMEBREW_NO_ASK=1"}
	if got := UnattendedEnv([]string{"brew", "install", "x"}, []string{"PATH=/bin", "A=b"}); !slices.Equal(got, want) {
		t.Errorf("env %v", got)
	}
	// The shell adds its own PWD and SHLVL; nothing else is added.
	got := slices.DeleteFunc(runEnv(t, "brew", []string{"PATH=/bin", "A=b"}), func(entry string) bool {
		return strings.HasPrefix(entry, "PWD=") || strings.HasPrefix(entry, "SHLVL=") || strings.HasPrefix(entry, "_=")
	})
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("brew ran in %v", got)
	}
}

func TestOtherCommandsUnchanged(t *testing.T) {
	if got := UnattendedEnv([]string{"yay", "-S", "x"}, nil); got != nil {
		t.Errorf("yay env %v", got)
	}
	if got := UnattendedEnv([]string{"git", "status"}, []string{"A=b"}); !slices.Equal(got, []string{"A=b"}) {
		t.Errorf("git env %v", got)
	}
	if got := runEnv(t, "git", []string{"A=b"}); slices.Contains(got, "HOMEBREW_NO_ASK=1") {
		t.Errorf("git ran in %v", got)
	}
}
