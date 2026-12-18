package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// runMain makes this test binary the forge-task command (its main) when a test starts it with the variable set.
const runMain = "FORGE_TASK_CMD_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) == "1" {
		main()
		return
	}
	os.Exit(gokit.Main(m))
}

// The installed command (one binary, nothing beside it to miss) names itself forge-task, exits 2 on a usage error
// and 0 on --help, outside any repository.
func TestTheInstalledCommandNamesItself(t *testing.T) {
	home := gokit.Home(t)
	tool := filepath.Join(home, ".local/bin/forge-task")
	if err := os.MkdirAll(filepath.Dir(tool), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tool, data, 0o700); err != nil {
		t.Fatal(err)
	}
	help := exec.Command(tool, "--help")
	help.Env, help.Dir = gokit.Env(t, runMain+"=1", "COLUMNS=80"), home
	output, err := help.Output()
	if err != nil {
		t.Fatalf("--help: %v", err)
	}
	if !strings.HasPrefix(string(output), "usage: forge-task [-h] [-R REPO] {start,track,status,open,ready,finish} ...\n") {
		t.Errorf("--help printed %q", output)
	}
	usage := exec.Command(tool, "finish", "9")
	usage.Env, usage.Dir = gokit.Env(t, runMain+"=1", "COLUMNS=80"), home
	output, err = usage.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 || !strings.Contains(string(output),
		"forge-task finish: error: the following arguments are required: --head") {
		t.Errorf("finish without --head: %v: %q", err, output)
	}
}
