package forgetask

// A black-box differential check: the Python forge-task (tools/forge/lib/forge_task.py) and this port, each the
// command a user runs (this test binary re-executed as forge-task), run the same command lines against twin fixtures
// (the same commits, made at a pinned date, so the same SHAs) and the same fakes; exit code, stdout, stderr, the
// calls the fakes received and the fake GitHub's final state must be the same, the fixtures' paths aside. It skips
// where python3 (3.11+) or the Python forge-task is absent.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type differentialCase struct {
	name  string
	cwd   string // "main" or "feat" (default)
	args  []string
	setup func(f *fixture)
}

var (
	tempBody = regexp.MustCompile(`tmp[A-Za-z0-9_]+\.md`)
	// The TOML parsers word their errors differently (tomllib, BurntSushi/toml): a deliberate difference.
	tomlDetail = regexp.MustCompile(`is not valid TOML: [^\n]*`)
)

// normalized is text with the fixture's paths and temporary names replaced.
func normalized(text, base string) string {
	text = tempBody.ReplaceAllString(strings.ReplaceAll(text, base, "<BASE>"), "tmp*.md")
	return tomlDetail.ReplaceAllString(text, "is not valid TOML: <detail>")
}

type outcome struct {
	code                  int
	stdout, stderr, calls string
	state                 string
}

func runSide(t *testing.T, c differentialCase, python bool) outcome {
	t.Helper()
	f := newFixture(t)
	if c.setup != nil {
		c.setup(f)
	}
	_ = os.Remove(f.log)
	args := make([]string, len(c.args))
	for index, arg := range c.args {
		args[index] = arg
		if arg == "HEAD" { // the fixture's PR head, after the setup (the same in both twins)
			args[index] = f.head
		}
	}
	cwd := f.feat
	if c.cwd == "main" {
		cwd = f.main
	}
	var command *exec.Cmd
	if python {
		command = exec.Command(remotePython, append([]string{"-E", "-s", filepath.Join(repoRoot(t), "tools/forge/lib/forge_task.py")},
			args...)...)
	} else {
		self, err := os.Executable()
		must(t, err)
		command = exec.Command(self, args...)
		command.Args[0] = "forge-task"
		command.Path = self
	}
	command.Dir = cwd
	command.Env = append(append([]string{}, f.env...), runMain+"="+map[bool]string{true: "", false: "1"}[python],
		"COLUMNS=80", "PYTHONDONTWRITEBYTECODE=1")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	calls, _ := os.ReadFile(f.log)
	state, _ := os.ReadFile(f.statePath)
	var decoded any
	_ = json.Unmarshal(state, &decoded)
	canonical, _ := json.Marshal(decoded)
	return outcome{code, normalized(stdout.String(), f.base), normalized(stderr.String(), f.base),
		parallelSorted(normalized(string(calls), f.base)), normalized(string(canonical), f.base)}
}

// parallelSorted is a call log with its ssh calls sorted in place: the machines are reached in parallel (both
// implementations), so their calls' order is not part of the contract; which calls are made is.
func parallelSorted(log string) string {
	lines := strings.Split(log, "\n")
	var indexes []int
	var ssh []string
	for index, line := range lines {
		if strings.HasPrefix(line, `["ssh"`) {
			indexes = append(indexes, index)
			ssh = append(ssh, line)
		}
	}
	slices.Sort(ssh)
	for position, index := range indexes {
		lines[index] = ssh[position]
	}
	return strings.Join(lines, "\n")
}

func differentialCases() []differentialCase {
	develop := func(f *fixture) { f.develop(false, "") }
	return []differentialCase{
		{name: "help", args: []string{"-h"}},
		{name: "finish help", args: []string{"finish", "-h"}},
		{name: "start help", args: []string{"start", "--help"}},
		{name: "track help", args: []string{"track", "-h"}},
		{name: "status help", args: []string{"status", "-h"}},
		{name: "open help", args: []string{"open", "-h"}},
		{name: "ready help", args: []string{"ready", "-h"}},
		{name: "no command", args: []string{}},
		{name: "unknown command", args: []string{"merge"}},
		{name: "finish without head", args: []string{"finish", "9"}},
		{name: "finish bad number", args: []string{"finish", "nine", "--head", "x"}},
		{name: "status missing step", args: []string{"status", "7"}},
		{name: "open missing options", args: []string{"open", "--issue", "7"}},
		{name: "unrecognized", args: []string{"ready", "9", "--bogus"}},
		{name: "abbreviated option", args: []string{"finish", "9", "--he", "abc", "--allow"}},
		{name: "start reuse", args: []string{"start", "--issue", "7"}},
		{name: "start create", args: []string{"start", "--title", "New task", "--body-file", "../body.md"},
			setup: func(f *fixture) { f.bodyFile("") }},
		{name: "start without body", args: []string{"start", "--title", "New task"}},
		{name: "start closed issue", args: []string{"start", "--issue", "7"},
			setup: func(f *fixture) { f.edit(func(s jsonMap) { issue(s, "7")["state"] = "CLOSED" }) }},
		{name: "track planned milestone", args: []string{"track", "--issue", "7", "--milestone", "M2"},
			setup: func(f *fixture) {
				f.config("[status]\nplanned = \"Backlog\"\n", false, "")
				f.update(jsonMap{"milestones": []any{"M1", "M2"}})
			}},
		{name: "track missing milestone", args: []string{"track", "--issue", "7", "--milestone", "M9"}},
		{name: "status move", args: []string{"status", "7", "start", "--comment", "go"}},
		{name: "status done", args: []string{"status", "7", "Done"}},
		{name: "status unknown", args: []string{"status", "7", "planned"}},
		{name: "ready", args: []string{"ready", "9"}, setup: func(f *fixture) {
			f.config("[status]\nready = \"Review\"\n", false, "")
			f.edit(func(s jsonMap) { pr(s)["body"] = "Refs #7\n" })
		}},
		{name: "open", args: []string{"open", "--issue", "7", "--title", "Change", "--body-file", "../body.md", "--closes"},
			setup: func(f *fixture) { f.bodyFile(""); f.edit(func(s jsonMap) { delete(s["prs"].(jsonMap), "9") }) }},
		{name: "open from main", cwd: "main", args: []string{"open", "--issue", "7", "--title", "x", "--body-file", "b"}},
		{name: "finish", args: []string{"finish", "9", "--head", "HEAD"}},
		{name: "finish head mismatch", args: []string{"finish", "9", "--head", "0000000"}},
		{name: "finish no checks", args: []string{"finish", "9", "--head", "HEAD"},
			setup: func(f *fixture) { f.update(jsonMap{"checks": nil}) }},
		{name: "finish failing checks", args: []string{"finish", "9", "--head", "HEAD"},
			setup: func(f *fixture) { f.update(jsonMap{"checks": []any{check("gate", "pass"), check("ci", "fail")}}) }},
		{name: "finish garbage checks", args: []string{"finish", "9", "--head", "HEAD"},
			setup: func(f *fixture) { f.update(jsonMap{"checks": "garbage"}) }},
		{name: "finish delete branches", args: []string{"finish", "9", "--head", "HEAD", "--delete-branches"}},
		{name: "finish queued", args: []string{"finish", "9", "--head", "HEAD"}, setup: func(f *fixture) {
			f.config("merge_queue = true\n", false, "")
			f.update(jsonMap{"merge_result": "QUEUED"})
		}},
		{name: "finish into develop", args: []string{"finish", "9", "--head", "HEAD"}, setup: develop},
		{name: "finish config from head", args: []string{"finish", "9", "--head", "HEAD", "--config-from-head"},
			setup: func(f *fixture) { f.config("required_checks = [\"gate\"]\n", true, "") }},
		{name: "finish post merge", args: []string{"finish", "9", "--head", "HEAD"},
			setup: func(f *fixture) { f.postMerge("echo synced", 60) }},
		{name: "finish machines", args: []string{"finish", "9", "--head", "HEAD"}, setup: func(f *fixture) {
			f.machines([]machineSpec{{"m1", "Sources/o/r", true}, {"m-down", "", true}, {"m-off", "Sources/o/r", true}}, nil)
			f.postMerge("echo synced", 60)
		}},
		{name: "finish expected jobs", args: []string{"finish", "9", "--head", "HEAD"}, setup: func(f *fixture) {
			f.expected("", "tools/mux/a.py")
			f.update(jsonMap{"runs": []any{f.runOf(101, muxWorkflow, "", 1, passed("mux (1)"))}})
		}},
		{name: "bad policy", args: []string{"ready", "9"},
			setup: func(f *fixture) { f.config("", false, "repo = \"o/r\"\nmerge_method = \"fast\"\n") }},
		{name: "invalid TOML", args: []string{"ready", "9"},
			setup: func(f *fixture) { f.config("", false, "repo = \"o/r\"\nrepo = 1\n") }},
		{name: "retired tests table", args: []string{"ready", "9"},
			setup: func(f *fixture) { f.config("[tests]\npolicy = \"required\"\n", false, "") }},
		{name: "develop policy invalid", args: []string{"ready", "9"},
			setup: func(f *fixture) { f.config("develop = \" dev\"\n", false, "") }},
		{name: "skip policy invalid", args: []string{"ready", "9"}, setup: func(f *fixture) {
			f.config("", false, config+"[post_merge]\ncommand = \"true\"\n[post_merge.skip]\nfile = \"/etc/x\"\nkey = \"k\"\nvalues = [\"v\"]\n")
		}},
		{name: "expected jobs invalid", args: []string{"ready", "9"}, setup: func(f *fixture) {
			f.config("", false, config+"[[expected_jobs]]\nworkflow = \"x.yml\"\njobs = [\"a\"]\npaths = [\"a\"]\n")
		}},
		{name: "promotion keeps develop", args: []string{"finish", "9", "--head", "HEAD"}, setup: func(f *fixture) {
			f.config("develop = \"develop\"\n", false, "")
			f.promotionPR()
		}},
		{name: "required checks", args: []string{"finish", "9", "--head", "HEAD"}, setup: func(f *fixture) {
			f.config("required_checks = [\"gate\", \"lint\"]\n", false, "")
			f.update(jsonMap{"checks": []any{check("gate", "pass"), check("other", "skipping")}})
		}},
		{name: "merge method not allowed", args: []string{"finish", "9", "--head", "HEAD"}, setup: func(f *fixture) {
			f.edit(func(s jsonMap) { s["repo"].(jsonMap)["mergeCommitAllowed"] = false })
		}},
		{name: "first allowed method", args: []string{"finish", "9", "--head", "HEAD"}, setup: func(f *fixture) {
			f.config("", false, "repo = \"o/r\"\n")
			f.edit(func(s jsonMap) { s["repo"].(jsonMap)["mergeCommitAllowed"] = false })
		}},
		{name: "unchecked boxes", args: []string{"finish", "9", "--head", "HEAD"}, setup: func(f *fixture) {
			f.edit(func(s jsonMap) { s["autoclose"] = false; issue(s, "7")["body"] = "- [ ] two\n" })
		}},
		{name: "unreachable remote", args: []string{"ready", "9"},
			setup: func(f *fixture) { f.git(f.main, "remote", "set-url", "origin", filepath.Join(f.base, "gone.git")) }},
	}
}

func TestDifferentialAgainstThePython(t *testing.T) {
	if remotePython == "" {
		t.Skip("python3 >= 3.11 is absent: no differential check")
	}
	if _, err := os.Stat(filepath.Join(repoRoot(t), "tools/forge/lib/forge_task.py")); err != nil {
		t.Skip("the Python forge-task is absent: no differential check")
	}
	identical := 0
	cases := differentialCases()
	for _, c := range cases {
		python, port := runSide(t, c, true), runSide(t, c, false)
		if python == port {
			identical++
			continue
		}
		for _, field := range [][3]any{{"code", python.code, port.code}, {"stdout", python.stdout, port.stdout},
			{"stderr", python.stderr, port.stderr}, {"calls", python.calls, port.calls}, {"state", python.state, port.state}} {
			if field[1] != field[2] {
				t.Errorf("%s %q: %s differs:\npython: %v\nport:   %v", c.name, c.args, field[0], field[1], field[2])
			}
		}
	}
	t.Logf("%d of %d invocations identical", identical, len(cases))
}
