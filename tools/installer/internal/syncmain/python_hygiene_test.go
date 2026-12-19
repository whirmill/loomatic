package syncmain

// test_python_hygiene.py (test_an_install_records_it_and_a_dry_run_does_not): an install records the hooks' Python
// link, a dry run names it and writes nothing, and the former link is never written. The rest of the suite is in
// hconfig/python_hygiene_test.go. Adapted: the recorded interpreter is a python3 3.11+ stub first on PATH (the Go
// installer runs no Python; the Python one recorded itself).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnInstallRecordsItAndADryRunDoesNot(t *testing.T) {
	f := newEntryFixture(t)
	python := filepath.Join(f.path, "python3")
	if err := os.WriteFile(python, []byte("#!/bin/sh\necho 3 12\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.home, ".local/lib/loomatic/python3")
	base := []string{"install", "--yes", "--packages", "git", "--skip-dependency-install", "--home", f.home}
	dry := f.sync(t, append(base, "--dry-run")...)
	if dry.code != 0 {
		t.Fatal(dry.stdout + dry.stderr)
	}
	if _, err := os.Lstat(link); err == nil {
		t.Error("a dry run recorded the link")
	}
	if !strings.Contains(dry.stdout+dry.stderr, "Would record the hooks' Python") {
		t.Errorf("the dry run did not name the link: %s", dry.stdout)
	}
	real := f.sync(t, base...)
	if real.code != 0 {
		t.Fatal(real.stdout + real.stderr)
	}
	if got, _ := filepath.EvalSymlinks(link); got != python {
		t.Errorf("the link resolves to %q, want %s", got, python)
	}
	if _, err := os.Lstat(filepath.Join(f.home, ".local/lib/dotfiles/python3")); err == nil {
		t.Error("the former link is never written")
	}
}
