package main

// #334: herdr-service and herdr-job are no longer public commands. loomux-service and loomux-job run the Herdr entries
// in this process, as they run the Rex ones: with only the launchers installed (no herdr-service or herdr-job beside
// them or on PATH) they work on the Herdr fake as the former commands did.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestLoomuxServiceAndJobRunOnHerdrWithoutTheHerdrCommands(t *testing.T) {
	n := newNeutral(t)
	installFake(t, n.bin, "herdr", "herdr-service")
	jobBin := filepath.Join(n.root, "job-bin")
	installFake(t, jobBin, "herdr", "herdr-job")
	launchers := filepath.Join(n.root, "launchers")
	os.MkdirAll(launchers, 0o755)
	self, _ := os.Executable()
	for _, name := range []string{"loomux-service", "loomux-job"} {
		if err := os.Symlink(self, filepath.Join(launchers, name)); err != nil {
			t.Fatal(err)
		}
	}
	servicePath, jobPath := gokit.SystemPath(n.bin), gokit.SystemPath(jobBin)
	for _, path := range []string{servicePath, jobPath, launchers} {
		for _, former := range []string{"herdr-service", "herdr-job"} {
			if found := shared.LookPathIn(former, path); found != "" {
				t.Fatalf("%s is reachable at %s", former, found)
			}
		}
	}
	run := func(name, path string, args []string, extra ...string) (int, string, string) {
		t.Helper()
		command := exec.Command(filepath.Join(launchers, name), args...)
		command.Env = n.env(append([]string{"LOOMUX_BACKEND=herdr", "PATH=" + path}, extra...)...)
		var stdout, stderr strings.Builder
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return code, stdout.String(), stderr.String()
	}

	// Each tool's help is its Herdr entry's.
	for name, first := range map[string]string{
		"loomux-service": "Run a persistent service in its own owned Herdr tab",
		"loomux-job":     "loomux-job on the Herdr provider",
	} {
		if code, out, stderr := run(name, servicePath, []string{"--help"}); code != 0 || !strings.Contains(out, first) {
			t.Fatalf("%s --help: %d %q %q", name, code, out, stderr)
		}
	}

	// loomux-service lists a Herdr service through the herdr CLI.
	n.write(n.state("herdr-service/web.json"), herdrRecord(n, []any{"sleep", "9"}, false))
	code, out, stderr := run("loomux-service", servicePath, []string{"list"},
		"FAKE_HERDR_STATE="+herdrState(n, svcWeb()))
	if code != 0 || !strings.HasPrefix(listState(t, out, "web"), "running") {
		t.Fatalf("loomux-service list: %d %q %q", code, out, stderr)
	}

	// loomux-job runs a job in a Herdr tab and records it under the Herdr backend.
	marker := filepath.Join(n.root, "used.log")
	code, out, stderr = run("loomux-job", jobPath, []string{"run", "inproc", "--cwd", n.work, "--", "true"},
		"HERDR_PANE_ID=w1:p0", "FAKE_HERDR_MARKER="+marker)
	used, _ := os.ReadFile(marker)
	if code != 0 || !strings.Contains(string(used), "herdr") {
		t.Fatalf("loomux-job run: %d %q %q (herdr calls: %q)", code, out, stderr, used)
	}
	var record map[string]any
	data, err := os.ReadFile(n.state("loomux-job/herdr/inproc.json"))
	if err != nil || json.Unmarshal(data, &record) != nil || record["name"] != "inproc" {
		t.Fatalf("job record: %v %q", err, data)
	}
}
