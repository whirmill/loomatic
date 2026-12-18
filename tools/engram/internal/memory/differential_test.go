package memory

// A black-box differential check: the Python CLI (tools/engram/lib/engram_memory.py, run as a script) and this port
// run the same command lines, in the same Git repositories, each on its own memory home with the same fake core;
// exit code, stdout and stderr must be equal once the two homes' paths and the random backup ids are normalized. It
// skips where python3 or the Python CLI is absent (AGENT_MEMORY_PYTHON names another interpreter; python3.14, the
// bootstrap's, is preferred to python3).

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type diffStep struct {
	name  string
	args  []string
	stdin string
	cwd   string // "a" (default), "b", "plain"
	setup func(t *testing.T, d *differential)
}

type differential struct {
	k              *kit
	python, script string
	pyRoot, goRoot string
	repos          map[string]string
}

func pythonFor(t *testing.T) (string, string) {
	python := os.Getenv("AGENT_MEMORY_PYTHON")
	if python == "" {
		for _, name := range []string{"python3.14", "python3"} {
			if found, err := exec.LookPath(name); err == nil {
				python = found
				break
			}
		}
	}
	if python == "" {
		t.Skip("python3 is absent: no differential check")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "lib", "engram_memory.py"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); err != nil {
		t.Skip("the Python engram_memory.py is absent: no differential check")
	}
	return python, script
}

var (
	backupIDs = regexp.MustCompile(`[0-9]{8}T[0-9]{6}Z-[0-9a-f]{32}`)
	shas      = regexp.MustCompile(`"sha256": "[0-9a-f]{64}"`)
	migrated  = regexp.MustCompile(`\.migrated-[0-9]{8}T[0-9]{6}Z`)
)

func (d *differential) normalize(text, root string) string {
	text = strings.ReplaceAll(text, root, "<root>")
	text = backupIDs.ReplaceAllString(text, "<backup>")
	text = shas.ReplaceAllString(text, `"sha256": "<sha>"`)
	return migrated.ReplaceAllString(text, ".migrated-<stamp>")
}

func (d *differential) cwd(step diffStep) string {
	if step.cwd == "" {
		return d.repos["a"]
	}
	return d.repos[step.cwd]
}

func (d *differential) runPython(t *testing.T, step diffStep) outcome {
	command := exec.Command(d.python, "-E", "-s", d.script)
	command.Args = append(command.Args, step.args...)
	command.Dir = d.cwd(step)
	command.Env = d.k.with("PI_ENGRAM_HOME="+d.pyRoot, "COLUMNS=80", "PI_ENGRAM_SYNC=manual")
	command.Stdin = strings.NewReader(step.stdin)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("python: %v", err)
	}
	return outcome{code, stdout.String(), stderr.String()}
}

func (d *differential) runGo(t *testing.T, step diffStep) outcome {
	var stdout, stderr bytes.Buffer
	tty := false
	code := Main(step.args, Deps{Environ: d.k.with("PI_ENGRAM_HOME="+d.goRoot, "COLUMNS=80", "PI_ENGRAM_SYNC=manual"),
		Cwd: d.cwd(step), Stdin: strings.NewReader(step.stdin), StdinIsTerminal: &tty, Stdout: &stdout, Stderr: &stderr,
		Executable: "/usr/bin/false", Prog: "engram_memory.py"})
	return outcome{code, stdout.String(), stderr.String()}
}

// diffSteps run in order: each side's memory home carries the earlier steps' state.
func diffSteps() []diffStep {
	save := func(title, topic string, extra ...string) []string {
		return append([]string{"save", "--title", title, "--topic", topic, "--evidence", "Synthetic request", "--type",
			"decision", "--confirm"}, extra...)
	}
	installed := func(t *testing.T, d *differential) {
		d.k.fakeInstall(d.pyRoot, "fixture")
		d.k.fakeInstall(d.goRoot, "fixture")
	}
	steps := []diffStep{
		{name: "no command", args: []string{}},
		{name: "unknown command", args: []string{"nope"}},
		{name: "save help", args: []string{"save", "--help"}},
		{name: "sync help", args: []string{"sync", "-h"}},
		{name: "search help", args: []string{"search", "--help"}},
		{name: "list help", args: []string{"list", "--help"}},
		{name: "read help", args: []string{"read", "--help"}},
		{name: "delete help", args: []string{"delete", "--help"}},
		{name: "rekey help", args: []string{"rekey", "--help"}},
		{name: "doctor help", args: []string{"doctor", "--help"}},
		{name: "recall help", args: []string{"recall", "--help"}},
		{name: "restore help", args: []string{"restore", "--help"}},
		{name: "limit out of range", args: []string{"search", "x", "--limit", "25"}},
		{name: "limit not an int", args: []string{"search", "x", "--limit", "many"}},
		{name: "list scope both", args: []string{"list", "--scope", "both"}},
		{name: "save missing options", args: []string{"save", "--title", "t"}},
		{name: "delete missing ref", args: []string{"delete"}},
		{name: "rekey missing to", args: []string{"rekey", "--from", "x"}},
		{name: "recall bad source", args: []string{"recall", "--source", "later"}},
		{name: "status outside git", args: []string{"status"}, cwd: "plain"},
		{name: "recall outside git", args: []string{"recall"}, cwd: "plain"},
		{name: "recall before install", args: []string{"recall"}},
		{name: "checkpoint before install", args: []string{"checkpoint"}, stdin: "## Goal\nx"},
		{name: "search before install", args: []string{"search", "x"}},
		{name: "doctor without home", args: []string{"doctor", "--json"}},
		{name: "doctor outside git", args: []string{"doctor"}, cwd: "plain"},
		{name: "search outside git", args: []string{"search", "x"}, cwd: "plain"},
		{name: "status installed", args: []string{"status"}, setup: installed},
		{name: "enable without confirm", args: []string{"enable"}},
		{name: "enable", args: []string{"enable", "--confirm"}},
		{name: "recall empty", args: []string{"recall"}},
		{name: "save nothing piped", args: save("fixture", "fixture/topic")},
		{name: "save too long", args: save("fixture", "fixture/topic"), stdin: strings.Repeat("x", 4001)},
		{name: "save secret", args: save("fixture", "fixture/topic"), stdin: "token=synthetic"},
		{name: "save url secret", args: save("fixture", "fixture/topic"), stdin: "see https://user:pass@host"},
		{name: "save bad topic", args: save("fixture", "Bad/Topic"), stdin: "body"},
		{name: "save sessions topic", args: save("fixture", "sessions/x"), stdin: "body"},
		{name: "save long title", args: save(strings.Repeat("t", 121), "a/b"), stdin: "body"},
		{name: "save without confirm", args: []string{"save", "--title", "t", "--topic", "a/b", "--evidence", "e"}, stdin: "body"},
		{name: "save", args: save("Use uv for Python tooling", "tools/uv"), stdin: "Use uv.\nSecond line, see pkg/alive.py"},
		{name: "save ünïcode", args: save("Ünïcode « title »", "tools/unicode"), stdin: "Body with ünïcode and \"quotes\""},
		{name: "save same area", args: save("Use UV for python tooling!", "tools/uv-twin"), stdin: "twin"},
		{name: "save personal", args: append(save("Editor preference", "prefs/editor"), "--scope", "personal"), stdin: "vim"},
		{name: "save existing topic", args: save("again", "tools/uv"), stdin: "again"},
		{name: "replace stale", args: save("again", "tools/uv", "--replace-ref", "project:9", "--if-hash", "0"), stdin: "x"},
		{name: "replace wrong hash", args: save("again", "tools/uv", "--replace-ref", "project:1", "--if-hash", "0"), stdin: "x"},
		{name: "supersede mismatched", args: save("n", "a/new", "--supersede-ref", "project:1"), stdin: "x"},
		{name: "supersede malformed", args: save("n", "a/new", "--supersede-ref", "x", "--supersede-hash", "0"), stdin: "x"},
		{name: "supersede personal into project", args: save("n", "a/new", "--supersede-ref", "personal:1",
			"--supersede-hash", "0"), stdin: "x"},
		{name: "read ref", args: []string{"read", "project:1"}},
		{name: "read topic", args: []string{"read", "--topic", "tools/uv"}},
		{name: "read personal", args: []string{"read", "--topic", "prefs/editor", "--scope", "personal"}},
		{name: "read both", args: []string{"read", "project:1", "--topic", "tools/uv"}},
		{name: "read malformed", args: []string{"read", "../personal:1"}},
		{name: "read missing", args: []string{"read", "project:99"}},
		{name: "read missing topic", args: []string{"read", "--topic", "none/here"}},
		{name: "search", args: []string{"search", "uv"}},
		{name: "search project", args: []string{"search", "Body", "--scope", "project", "--limit", "3"}},
		{name: "search dash", args: []string{"search", "--", "-x"}},
		{name: "search secret", args: []string{"search", "token=abc"}},
		{name: "search blank", args: []string{"search", "  "}},
		{name: "context", args: []string{"context"}},
		{name: "list", args: []string{"list"}},
		{name: "list filtered", args: []string{"list", "--topic-prefix", "tools", "--title-contains", "UV"}},
		{name: "list personal", args: []string{"list", "--scope", "personal", "--type", "decision"}},
		{name: "checkpoint", args: []string{"checkpoint"}, stdin: "## Goal\nShip it.\n\n## Next Steps\ntoken=abcdefgh12345678 then test\n"}, // gitleaks:allow (synthetic test value)
		{name: "checkpoint again", args: []string{"checkpoint"}, stdin: "<analysis>\n## Goal\nFinish it.\n## Progress\nexcerpt\nmore\n"},
		{name: "recall", args: []string{"recall"}},
		{name: "recall resume", args: []string{"recall", "--source", "resume"}},
		{name: "recall compact", args: []string{"recall", "--source", "compact"}},
		{name: "list checkpoints", args: []string{"list", "--include-checkpoints"}},
		{name: "doctor", args: []string{"doctor"}},
		{name: "doctor json", args: []string{"doctor", "--json", "--stale-days", "30"}},
		{name: "doctor zero days", args: []string{"doctor", "--stale-days", "0"}},
		{name: "delete without hash", args: []string{"delete", "project:2", "--confirm"}},
		{name: "delete malformed", args: []string{"delete", "project:0", "--if-hash", "x", "--confirm"}},
		{name: "delete wrong hash", args: []string{"delete", "project:2", "--if-hash", "x", "--confirm"}},
		{name: "backup", args: []string{"backup"}},
		{name: "backup personal", args: []string{"backup", "--scope", "personal"}},
		{name: "restore bad id", args: []string{"restore", "../x", "--confirm"}},
		{name: "restore over data", args: []string{"restore", "20260101T000000Z-" + strings.Repeat("a", 32), "--confirm"}},
		{name: "export obsidian", args: []string{"export-obsidian"}},
		{name: "migrate without origin", args: []string{"migrate"}},
		{name: "sync unconfigured", args: []string{"sync"}},
		{name: "sync setup bad url", args: []string{"sync", "--setup", "not a url", "--confirm"}},
		{name: "sync setup unconfirmed", args: []string{"sync", "--setup", "file:///x"}},
		{name: "rekey same", args: []string{"rekey", "--from", "github.com/a/b", "--to", "git@github.com:A/B.git"}},
		{name: "rekey local", args: []string{"rekey", "--from", "/srv/x.git", "--to", "github.com/a/b"}},
		{name: "rekey absent", args: []string{"rekey", "--from", "github.com/a/none", "--to", "github.com/a/b", "--confirm"}},
		{name: "other repository recall", args: []string{"recall"}, cwd: "b"},
		{name: "other repository read", args: []string{"read", "project:1"}, cwd: "b"},
		{name: "disable", args: []string{"disable", "--confirm"}},
		{name: "recall disabled", args: []string{"recall"}},
		{name: "search disabled", args: []string{"search", "x"}},
		{name: "doctor disabled", args: []string{"doctor"}},
		{name: "status disabled", args: []string{"status"}},
	}
	return steps
}

func TestDifferentialAgainstPython(t *testing.T) {
	if !platformSupported() {
		t.Skip("no pinned core for this platform")
	}
	python, script := pythonFor(t)
	k := newKit(t)
	d := &differential{k: k, python: python, script: script, pyRoot: filepath.Join(k.base, "py-memory"),
		goRoot: filepath.Join(k.base, "go-memory"), repos: map[string]string{}}
	d.repos["a"], d.repos["b"] = k.repo("repo-a"), k.repo("repo-b")
	d.repos["plain"] = filepath.Join(k.base, "plain")
	if err := os.MkdirAll(d.repos["plain"], 0o755); err != nil {
		t.Fatal(err)
	}
	k.commitMain(d.repos["a"], map[string]string{"pkg/alive.py": "a\n"})
	identical := 0
	steps := diffSteps()
	for _, step := range steps {
		if step.setup != nil {
			step.setup(t, d)
		}
		py, gone := d.runPython(t, step), d.runGo(t, step)
		pyOut, goOut := d.normalize(py.stdout, d.pyRoot), d.normalize(gone.stdout, d.goRoot)
		pyErr, goErr := d.normalize(py.stderr, d.pyRoot), d.normalize(gone.stderr, d.goRoot)
		if py.code != gone.code || pyOut != goOut || pyErr != goErr {
			t.Errorf("%s %q differs\npython exit %d\nstdout %q\nstderr %q\ngo     exit %d\nstdout %q\nstderr %q", step.name,
				step.args, py.code, pyOut, pyErr, gone.code, goOut, goErr)
			continue
		}
		identical++
	}
	t.Logf("%d of %d invocations identical", identical, len(steps))
}
