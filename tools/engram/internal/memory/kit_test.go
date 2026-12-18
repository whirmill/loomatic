package memory

// The suites' shared kit (the Python's engram_fixture.py and the fake_install/invoke helpers of each suite): a
// temporary base, memory home and Git repositories, the fake core installed as the core binary (a script that
// re-executes this test binary as the variant), and the CLI run in this process through Main and its Deps.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/engram/internal/fakecore"
)

// holdLock names a file this test binary, run with it set, holds an exclusive flock on for a second ("held" once
// taken), as another process would.
const holdLock = "ENGRAM_TEST_HOLD_LOCK"

func TestMain(m *testing.M) {
	if path := os.Getenv(holdLock); path != "" {
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil || syscall.Flock(int(file.Fd()), syscall.LOCK_EX) != nil {
			os.Exit(1)
		}
		os.Stdout.WriteString("held\n")
		time.Sleep(time.Second)
		os.Exit(0)
	}
	if variant := os.Getenv(fakecore.Variable); variant != "" {
		os.Exit(fakecore.Main(os.Args[1:])) // this binary is a test's fake Engram core
	}
	os.Exit(gokit.Main(m))
}

// m is a decoded JSON object.
type m = map[string]any

// kit is one test's world.
type kit struct {
	t     *testing.T
	base  string // a resolved temporary directory
	root  string // the memory home (PI_ENGRAM_HOME)
	env   []string
	seams *seams
}

func newKit(t *testing.T) *kit {
	t.Helper()
	base := gokit.Home(t)
	k := &kit{t: t, base: base, root: filepath.Join(base, "memory")}
	k.env = gokit.Env(t, "PI_ENGRAM_HOME="+k.root)
	return k
}

// with returns the kit's environment with extra entries set.
func (k *kit) with(extra ...string) []string { return gokit.With(k.env, extra...) }

// app is an app over the kit's environment (for the internals the Python tests call directly).
func (k *kit) app() *app {
	return newApp(Deps{Environ: k.env, Cwd: k.base, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, seams: k.seams})
}

// outcome is one CLI run.
type outcome struct {
	code           int
	stdout, stderr string
}

// runEnv runs the CLI in this process with env in cwd, stdin text.
func (k *kit) runEnv(env []string, cwd, stdin string, args ...string) outcome {
	k.t.Helper()
	var stdout, stderr bytes.Buffer
	tty := false
	code := Main(args, Deps{Environ: env, Cwd: cwd, Stdin: strings.NewReader(stdin), StdinIsTerminal: &tty,
		Stdout: &stdout, Stderr: &stderr, Executable: "/usr/bin/false", seams: k.seams})
	return outcome{code, stdout.String(), stderr.String()}
}

func (k *kit) run(cwd, stdin string, args ...string) outcome {
	return k.runEnv(k.env, cwd, stdin, args...)
}

// invoke is the Python suites' invoke: success is exit 0 with JSON on stdout, failure a nonzero exit with JSON on
// stderr.
func (k *kit) invoke(cwd, stdin string, success bool, args ...string) m {
	k.t.Helper()
	return k.invokeEnv(k.env, cwd, stdin, success, args...)
}

func (k *kit) invokeEnv(env []string, cwd, stdin string, success bool, args ...string) m {
	k.t.Helper()
	done := k.runEnv(env, cwd, stdin, args...)
	if (done.code == 0) != success {
		k.t.Fatalf("%q: exit %d (want success %v)\nstdout %s\nstderr %s", args, done.code, success, done.stdout, done.stderr)
	}
	stream := done.stdout
	if !success {
		stream = done.stderr
	}
	var value m
	if err := json.Unmarshal([]byte(stream), &value); err != nil {
		k.t.Fatalf("%q: no JSON object on %s: %q (%v)", args, map[bool]string{true: "stdout", false: "stderr"}[success], stream, err)
	}
	return value
}

// fakeInstall installs the fake core variant as the verified core of root.
func (k *kit) fakeInstall(root, variant string) {
	k.t.Helper()
	a := k.app()
	if err := a.checkRoot(root, nil); err != nil {
		k.t.Fatal(err)
	}
	k.install(root, variant)
}

// install writes (or rewrites) the core and its receipt.
func (k *kit) install(root, variant string) {
	k.t.Helper()
	self, err := os.Executable()
	if err != nil {
		k.t.Fatal(err)
	}
	k.installScript(root, fakecore.Script(self, variant))
}

// installScript installs data as the verified core.
func (k *kit) installScript(root string, data []byte) {
	k.t.Helper()
	a := k.app()
	if err := initialize(root); err != nil {
		k.t.Fatal(err)
	}
	directory, err := a.runtimeDir(root)
	if err != nil {
		k.t.Fatal(err)
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		k.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "engram"), data, 0o700); err != nil {
		k.t.Fatal(err)
	}
	name, sha, _ := a.archiveSpec()
	if err := atomicJSON(filepath.Join(directory, "receipt.json"), newObject("version", Version, "platform", name,
		"archive_sha256", sha, "binary_sha256", digest(data))); err != nil {
		k.t.Fatal(err)
	}
}

// gitEnv is a hermetic Git environment for the test's own git calls.
func (k *kit) gitEnv() []string {
	return gokit.With(k.env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t",
		"GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
}

// git runs git in dir (fatal on failure); its stdout.
func (k *kit) git(dir string, args ...string) string {
	k.t.Helper()
	return k.gitWith(k.gitEnv(), dir, "", args...)
}

func (k *kit) gitWith(env []string, dir, stdin string, args ...string) string {
	k.t.Helper()
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	command.Env = env
	if stdin != "" {
		command.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		k.t.Fatalf("git %q in %s: %v\n%s", args, dir, err, stderr.String())
	}
	return stdout.String()
}

// repo makes a Git repository (git init) at base/name.
func (k *kit) repo(name string) string {
	k.t.Helper()
	path := filepath.Join(k.base, name)
	if err := os.MkdirAll(path, 0o755); err != nil {
		k.t.Fatal(err)
	}
	k.git(path, "init", "-q")
	return path
}

// write writes text to path, making its directory.
func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// commitMain commits files on main in repo (the Python suites' commit_main).
func (k *kit) commitMain(repo string, files map[string]string) {
	k.t.Helper()
	k.git(repo, "symbolic-ref", "HEAD", "refs/heads/main")
	for name, text := range files {
		write(k.t, filepath.Join(repo, name), text)
	}
	k.git(repo, "add", "-A")
	k.git(repo, "commit", "-q", "-m", "base")
}

// repository is base.repository on dir.
func (k *kit) repository(dir string, recall bool) *Repo {
	k.t.Helper()
	repo, err := k.app().repository(dir, recall)
	if err != nil {
		k.t.Fatal(err)
	}
	return repo
}

// sqlExec runs statements on a store's database (the Python suites' sqlite3.connect(...).execute).
func sqlExec(t *testing.T, database string, statements ...string) {
	t.Helper()
	db, conn, err := openSQLite(database, false, 5e9)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer conn.Close()
	for _, statement := range statements {
		if _, err := conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// sqlExecArgs runs one statement with arguments, once per argument list.
func sqlExecArgs(t *testing.T, database, statement string, rows ...[]any) {
	t.Helper()
	db, conn, err := openSQLite(database, false, 5e9)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer conn.Close()
	transaction, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if _, err := transaction.Exec(statement, row...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
}

// sqlRows returns a query's rows as Go values (int64, string, nil).
func sqlRows(t *testing.T, database, query string, args ...any) [][]any {
	t.Helper()
	db, conn, err := openSQLite(database, true, 5e9)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer conn.Close()
	rows, err := conn.QueryContext(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, _ := rows.Columns()
	var out [][]any
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		out = append(out, values)
	}
	return out
}

func platformSupported() bool {
	_, ok := archives[runtime.GOOS+"/"+runtime.GOARCH]
	return ok
}

// contains reports whether text holds every part.
func contains(text string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(text, part) {
			return false
		}
	}
	return true
}

func str2(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	data, _ := json.Marshal(value)
	return string(data)
}

func TestSmokeSaveReadRecall(t *testing.T) {
	k := newKit(t)
	repo := k.repo("repo-a")
	k.fakeInstall(k.root, "fixture")
	k.invoke(repo, "", true, "enable", "--confirm")
	saved := k.invoke(repo, "project-only marker", true, "save", "--title", "project fact", "--topic", "fixture/topic",
		"--evidence", "Explicit synthetic user request", "--type", "decision", "--confirm")
	if saved["ref"] != "project:1" {
		t.Fatalf("save: %v", saved)
	}
	read := k.invoke(repo, "", true, "read", "project:1")
	if !strings.Contains(str2(read["observation"].(m)["content"]), "project-only marker") {
		t.Fatalf("read: %v", read)
	}
	recall := k.invoke(repo, "", true, "recall")
	if !strings.Contains(recall["text"].(string), "project fact (project:1") {
		t.Fatalf("recall: %v", recall)
	}
}

// sqlConn is the connection metadataSupported checks.
type sqlConn = sql.Conn
