package wthydrate

// The harness of the Python suite (tools/helpers/tests/test_wt_hydrate.py): wt-hydrate runs as a process (this test
// binary, made the command by runMain) in a Git worktree, with fakes on PATH: wt (this test binary again, by fakeWt),
// lane-heavy and the package managers (shell scripts that log their calls).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

const (
	runMain = "WT_HYDRATE_TEST_RUN_MAIN"
	fakeWt  = "WT_HYDRATE_TEST_FAKE_WT"
)

func TestMain(m *testing.M) {
	switch {
	case os.Getenv(fakeWt) == "1":
		os.Exit(runFakeWt(os.Args[1:]))
	case os.Getenv(runMain) == "1":
		os.Exit(Main(os.Args[1:], Deps{}))
	}
	os.Exit(gokit.Main(m))
}

// runFakeWt logs its argv; `config show` prints FAKE_WT_USER; `step copy-ignored` plans FAKE_WT_ENTRIES minus the
// --config-set excludes (by name, or anchored /path/), as Worktrunk does at the entry level.
func runFakeWt(argv []string) int {
	slot := any(nil)
	if value, ok := os.LookupEnv("LANE_HEAVY_SLOT"); ok {
		slot = value
	}
	line, _ := json.Marshal(map[string]any{"tool": "wt", "argv": argv, "slot": slot})
	log, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 3
	}
	log.Write(append(line, '\n'))
	log.Close()
	if len(argv) >= 2 && argv[0] == "config" && argv[1] == "show" {
		user := os.Getenv("FAKE_WT_USER")
		if user == "" {
			user = "{}"
		}
		fmt.Printf("{\"user\": {\"config\": %s}, \"project\": {}}\n", user)
		return 0
	}
	var excludes []string
	for index, arg := range argv {
		if arg == "--config-set" && index+1 < len(argv) {
			_, raw, _ := strings.Cut(argv[index+1], "=")
			if err := json.Unmarshal([]byte(raw), &excludes); err != nil {
				return 4
			}
			break
		}
	}
	var plan []map[string]string
	if raw := os.Getenv("FAKE_WT_ENTRIES"); raw != "" {
		json.Unmarshal([]byte(raw), &plan)
	}
	excluded := func(item map[string]string) bool {
		for _, pattern := range excludes {
			if strings.HasPrefix(pattern, "/") {
				if strings.Trim(pattern, "/") == item["path"] {
					return true
				}
				continue
			}
			name := item["path"][strings.LastIndex(item["path"], "/")+1:]
			if matched, _ := path.Match(strings.TrimRight(pattern, "/"), name); matched &&
				(!strings.HasSuffix(pattern, "/") || item["kind"] == "dir") {
				return true
			}
		}
		return false
	}
	kept := []map[string]string{}
	for _, item := range plan {
		if !excluded(item) {
			kept = append(kept, item)
		}
	}
	dry := false
	for _, arg := range argv {
		dry = dry || arg == "--dry-run"
	}
	outcome := "copied"
	if dry {
		outcome = "planned"
	}
	cwd, _ := os.Getwd()
	out, _ := json.Marshal(map[string]any{"outcome": outcome, "dry_run": dry, "from": os.Getenv("FAKE_WT_FROM"),
		"to": cwd, "entries": kept, "files": len(kept), "written": len(kept)})
	fmt.Println(string(out))
	return 0
}

const fakeHeavy = `#!/bin/sh
printf '{"tool": "lane-heavy", "argv": "%s"}\n' "$*" >> "$FAKE_LOG"
[ "$1" = "--" ] && shift
LANE_HEAVY_SLOT=fake exec "$@"
`

const fakeTool = `#!/bin/sh
tool=$(basename "$0")
if read -r line; then stdin=open; else stdin=closed; fi
printf '{"tool": "%s", "argv": "%s", "slot": "%s", "cwd": "%s", "stdin": "%s"}\n' \
  "$tool" "$*" "${LANE_HEAVY_SLOT:-}" "$(pwd -P)" "$stdin" >> "$FAKE_LOG"
eval "exit \${FAKE_EXIT_$tool:-0}"
`

type fixture struct {
	t                                      *testing.T
	tmp, home, bin, log, source, tree, sys string
	self                                   string
}

type item = map[string]string

func setUp(t *testing.T) *fixture {
	t.Helper()
	tmp := filepath.Join(gokit.Home(t), "wt hydrate")
	f := &fixture{t: t, tmp: tmp, home: filepath.Join(tmp, "home"), bin: filepath.Join(tmp, "bin"),
		log: filepath.Join(tmp, "calls.jsonl"), source: filepath.Join(tmp, "primary"), tree: filepath.Join(tmp, "lane tree"),
		sys: filepath.Join(tmp, "system")}
	for _, dir := range []string{f.home, f.bin, f.source, f.tree, f.sys} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if f.self, err = os.Executable(); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("git", "init", "-q", f.tree)
	git.Env = []string{"PATH=" + gokit.SystemPath(), "HOME=" + f.home, "GIT_CONFIG_NOSYSTEM=1"}
	if output, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, output)
	}
	f.tools("wt", "lane-heavy", "pnpm", "npm", "yarn", "uv")
	// Only the fakes, git and basename: a real package manager on this machine must never run.
	for _, name := range []string{"git", "basename"} {
		found, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(found, filepath.Join(f.sys, name)); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *fixture) tools(names ...string) {
	for _, name := range names {
		text := fakeTool
		switch name {
		case "wt":
			text = "#!/bin/sh\n" + fakeWt + "=1 exec '" + f.self + "' \"$@\"\n"
		case "lane-heavy":
			text = fakeHeavy
		}
		if err := os.WriteFile(filepath.Join(f.bin, name), []byte(text), 0o755); err != nil {
			f.t.Fatal(err)
		}
	}
}

type result struct {
	code           int
	stdout, stderr string
}

type options struct {
	entries []item
	user    any
	slot    bool
	extra   []string
}

func (f *fixture) hydrate(o options, args ...string) result {
	f.t.Helper()
	entries, _ := json.Marshal(append([]item{}, o.entries...))
	user := o.user
	if user == nil {
		user = map[string]any{}
	}
	users, _ := json.Marshal(user)
	env := []string{"PATH=" + f.bin + ":" + f.sys, "HOME=" + f.home, "GIT_CONFIG_NOSYSTEM=1", "FAKE_LOG=" + f.log,
		"FAKE_WT_FROM=" + f.source, "FAKE_WT_ENTRIES=" + string(entries), "FAKE_WT_USER=" + string(users),
		runMain + "=1"}
	if o.slot {
		env = append(env, "LANE_HEAVY_SLOT=held")
	}
	command := exec.Command(f.self, args...)
	command.Dir = f.tree
	command.Env = gokit.With(env, o.extra...)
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

func (f *fixture) calls(tool string) []map[string]any {
	data, err := os.ReadFile(f.log)
	if err != nil {
		return nil
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			f.t.Fatalf("log line %q: %v", line, err)
		}
		if tool == "" || row["tool"] == tool {
			rows = append(rows, row)
		}
	}
	return rows
}

// copies are the argv lists of wt's copy-ignored calls.
func (f *fixture) copies() [][]string {
	var found [][]string
	for _, row := range f.calls("wt") {
		var argv []string
		for _, arg := range row["argv"].([]any) {
			argv = append(argv, arg.(string))
		}
		if contains(argv, "copy-ignored") {
			found = append(found, argv)
		}
	}
	return found
}

func excludes(t *testing.T, argv []string) []string {
	for index, arg := range argv {
		if arg == "--config-set" {
			_, raw, _ := strings.Cut(argv[index+1], "=")
			var patterns []string
			if err := json.Unmarshal([]byte(raw), &patterns); err != nil {
				t.Fatal(err)
			}
			return patterns
		}
	}
	t.Fatalf("no --config-set in %q", argv)
	return nil
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func (f *fixture) write(relative, text, root string) {
	if root == "" {
		root = f.tree
	}
	target := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}
