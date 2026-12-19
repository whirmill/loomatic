package focusedchecks

// The Python suite's tests (tests/repo/test_focused_checks.py), one to one: the command runs as a process (this test
// binary, made the command by runMain) in a Git repository, with fake checkers on a PATH of their own.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

const runMain = "FOCUSED_CHECKS_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) == "1" {
		os.Exit(Main(os.Args[1:], Deps{}))
	}
	os.Exit(gokit.Main(m))
}

const fake = `#!/bin/sh
[ "$1" = --version ] && echo "yq (https://github.com/mikefarah/yq/) version v4" && exit 0
echo "$(basename "$0") $*" >> "$FAKE_LOG"
case "$*" in *bad*) echo "$(basename "$0"): defect"; exit 1 ;; esac
`

type fixture struct {
	t                    *testing.T
	bin, repo, log, home string
	env                  []string
}

func setUp(t *testing.T) *fixture {
	base := gokit.Home(t)
	f := &fixture{t: t, bin: filepath.Join(base, "bin"), repo: filepath.Join(base, "repo"),
		log: filepath.Join(base, "calls.log"), home: filepath.Join(base, "home")}
	os.MkdirAll(f.bin, 0o755)
	os.MkdirAll(f.home, 0o755)
	for _, tool := range []string{"git", "sh", "basename"} {
		found, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(found, filepath.Join(f.bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	f.env = []string{"PATH=" + f.bin, "HOME=" + f.home, "FAKE_LOG=" + f.log, "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1"}
	f.git("", "init", "-q", "-b", "main", f.repo)
	f.write("old.sh", "#!/bin/sh\n")
	f.git(f.repo, "add", ".")
	f.git(f.repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "base")
	f.git(f.repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	return f
}

func (f *fixture) git(dir string, args ...string) {
	f.t.Helper()
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	command := exec.Command(filepath.Join(f.bin, "git"), args...)
	command.Env = f.env
	if output, err := command.CombinedOutput(); err != nil {
		f.t.Fatalf("git %q: %v %s", args, err, output)
	}
}

func (f *fixture) write(name, text string) {
	target := filepath.Join(f.repo, name)
	os.MkdirAll(filepath.Dir(target), 0o755)
	if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) fake(names ...string) {
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(f.bin, name), []byte(fake), 0o755); err != nil {
			f.t.Fatal(err)
		}
	}
}

type result struct {
	code           int
	stdout, stderr string
}

func (f *fixture) run(args ...string) result {
	f.t.Helper()
	self, _ := os.Executable()
	command := exec.Command(self, args...)
	command.Dir = f.repo
	command.Env = append(append([]string{}, f.env...), runMain+"=1")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		f.t.Fatal(err)
	}
	return result{code, stdout.String(), stderr.String()}
}

func (f *fixture) calls() string {
	data, _ := os.ReadFile(f.log)
	return string(data)
}

func expect(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("lacks %q in:\n%s", want, text)
		}
	}
}

func TestChangedFilesSelectTheirChecks(t *testing.T) {
	f := setUp(t)
	f.fake("shellcheck", "shfmt", "yq", "yamllint", "actionlint")
	f.write("tool", "#!/usr/bin/env bash\n")
	f.write("a.yaml", "a: 1\n")
	f.write(".github/workflows/ci.yml", "on: push\n")
	f.write("chart/templates/x.yaml", "a: {{ .b }}\n")
	f.write("c.toml", "a = 1\n")
	f.write("x.py", "pass\n")
	done := f.run()
	if done.code != 0 {
		t.Fatalf("%+v", done)
	}
	calls := f.calls()
	expect(t, calls, "shellcheck --format=gcc --exclude=SC1091 -- tool", "yamllint -f parsable -d relaxed --no-warnings -- a.yaml")
	if strings.Contains(calls, "old.sh") || strings.Contains(calls, "shfmt") || strings.Count(calls, "actionlint") != 1 {
		t.Errorf("calls:\n%s", calls)
	}
	expect(t, done.stdout, "passed   tomllib    c.toml", "not run  yaml       chart/templates/x.yaml: a Go template",
		"6 file(s): 7 passed, 0 failed, 1 not run; 1 without a generic check",
		"no generic check (use the project's own): x.py")
}

func TestFailuresFailWithTheirDiagnostics(t *testing.T) {
	f := setUp(t)
	f.fake("shellcheck", "yq", "yamllint")
	f.write("bad.sh", "#!/bin/sh\n")
	f.write("broken.toml", "a = \n")
	done := f.run()
	if done.code != 1 {
		t.Errorf("exit %d", done.code)
	}
	expect(t, done.stdout, "failed   shellcheck bad.sh\n    shellcheck: defect", "failed   tomllib    broken.toml",
		"0 passed, 2 failed, 0 not run")
}

func TestAMissingToolOrUnsupportedShellIsNotRunNeverPassed(t *testing.T) {
	f := setUp(t)
	f.write("a.sh", "#!/bin/sh\n")
	f.write("a.zsh", "echo\n")
	f.write("a.yml", "a: 1\n")
	done := f.run()
	if done.code != 0 {
		t.Errorf("exit %d", done.code)
	}
	expect(t, done.stdout, "not run  shellcheck a.sh: shellcheck is not installed",
		"not run  shellcheck a.zsh: zsh is not supported", "not run  yq         a.yml: mikefarah/yq is not installed",
		"0 passed, 0 failed, 4 not run")
}

func TestShfmtFollowsTheProjectAndTheFlags(t *testing.T) {
	f := setUp(t)
	f.fake("shellcheck", "shfmt")
	f.write("Makefile", "fmt:\n\tshfmt -d .\n")
	f.git(f.repo, "add", "Makefile")
	f.write("a.sh", "#!/bin/sh\n")
	expect(t, f.run().stdout, "passed   shfmt")
	if out := f.run("--no-shfmt", "a.sh").stdout; strings.Contains(out, "shfmt") {
		t.Errorf("--no-shfmt ran shfmt:\n%s", out)
	}
	f.git(f.repo, "rm", "-qf", "Makefile")
	if out := f.run("a.sh").stdout; strings.Contains(out, "shfmt") {
		t.Errorf("shfmt without the project using it:\n%s", out)
	}
	expect(t, f.run("--shfmt", "a.sh").stdout, "passed   shfmt")
}

func TestDockerfilesGetHadolintAndLookalikesDoNot(t *testing.T) {
	f := setUp(t)
	f.fake("hadolint")
	f.write("Dockerfile", "FROM alpine:3\n")
	f.write("Containerfile", "FROM alpine:3\n")
	f.write("build/app.Dockerfile", "FROM alpine:3\n")
	f.write("Dockerfile.dev", "# syntax=docker/dockerfile:1\n\nARG BASE=alpine:3\nFROM $BASE\n")
	f.write("Dockerfile.md", "# Notes\n\nFROM here on, prose.\n")
	f.write("dockerfile.py", "import os\n")
	f.write("Dockerfile.dev.md", "FROM alpine:3 is the base image.\n")
	done := f.run()
	if done.code != 0 {
		t.Fatalf("%+v", done)
	}
	calls := f.calls()
	for _, path := range []string{"Dockerfile", "Containerfile", "build/app.Dockerfile", "Dockerfile.dev"} {
		expect(t, calls, "hadolint --no-color -- "+path+"\n")
	}
	if strings.Count(calls, "hadolint") != 4 {
		t.Errorf("calls:\n%s", calls)
	}
	expect(t, done.stdout, "no generic check (use the project's own): Dockerfile.dev.md, Dockerfile.md, dockerfile.py")
	f.write("bad.Dockerfile", "FROM alpine:3\n")
	failed := f.run("bad.Dockerfile")
	if failed.code != 1 {
		t.Errorf("exit %d", failed.code)
	}
	expect(t, failed.stdout, "failed   hadolint   bad.Dockerfile\n    hadolint: defect")
	os.Remove(filepath.Join(f.bin, "hadolint"))
	expect(t, f.run("Dockerfile").stdout, "not run  hadolint   Dockerfile: hadolint is not installed")
}

func TestProjectSemgrepRulesScanTheChangedFilesOnce(t *testing.T) {
	f := setUp(t)
	f.fake("semgrep", "shellcheck")
	f.write("a.py", "pass\n")
	f.write("b.sh", "#!/bin/sh\n")
	f.run()
	if strings.Contains(f.calls(), "semgrep") {
		t.Errorf("semgrep ran without the project's .semgrep/ rules")
	}
	f.write(".semgrep/rules.yml", "rules: []\n")
	f.write(".semgrep/rules.py", "import os\n")
	done := f.run()
	if done.code != 0 {
		t.Fatalf("%+v", done)
	}
	calls := f.calls()
	if strings.Count(calls, "semgrep scan") != 1 {
		t.Errorf("calls:\n%s", calls)
	}
	expect(t, calls, "semgrep scan --config .semgrep --error --metrics off --disable-version-check --quiet --emacs -- a.py b.sh\n")
	expect(t, done.stdout, "passed   semgrep    .semgrep/ rules on 2 file(s)")
	f.write("bad.py", "pass\n")
	failed := f.run("bad.py")
	if failed.code != 1 {
		t.Errorf("exit %d", failed.code)
	}
	expect(t, failed.stdout, "failed   semgrep    .semgrep/ rules on 1 file(s)\n    semgrep: defect")
	os.Remove(filepath.Join(f.bin, "semgrep"))
	expect(t, f.run("a.py").stdout, "not run  semgrep    .semgrep/ rules on 1 file(s): semgrep is not installed")
}

func TestPathsBaseAndGitErrors(t *testing.T) {
	f := setUp(t)
	f.fake("shellcheck")
	expect(t, f.run().stdout, "0 file(s)")
	expect(t, f.run("old.sh").stdout, "1 passed")
	for _, args := range [][]string{{"missing.sh"}, {"--base", "nope"}, {"--base", "main", "old.sh"}} {
		if done := f.run(args...); done.code != 2 {
			t.Errorf("%q: exit %d, want 2", args, done.code)
		}
	}
	f.git(f.repo, "update-ref", "-d", "refs/remotes/origin/main")
	expect(t, f.run().stderr, "focused-checks: ", "pass --base REF or the paths")
}
