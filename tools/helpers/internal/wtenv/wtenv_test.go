package wtenv

// wt-env's tests (#411, delivery 1): a temporary home with a real primary checkout and a linked worktree (git, no
// fakes), wt-env run in process through its Deps. A sentinel value planted in every .env file must appear in no
// output and no state file other than an archived copy (which is the worktree's own bytes).

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/envfiles"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/helpers/internal/wthydrate"
)

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "lane" { // the fake lane of push and status (remote_test.go)
		os.Exit(fakeLane(os.Args[1:]))
	}
	os.Exit(gokit.Main(m))
}

const sentinel = "s3ntinel-VALUE-9f2c"

type fixture struct {
	t                   *testing.T
	home, primary, tree string
	env                 []string
	stdout, stderr      string
}

func run(t *testing.T, env []string, dir string, args ...string) {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir, command.Env = dir, env
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, output)
	}
}

// setUp makes a primary checkout (origin git@github.com:acme/widget.git) whose .gitignore ignores every env file
// except .env.shared, with a tracked .env.example and apps/web, and a linked worktree on feat/x.
func setUp(t *testing.T) *fixture {
	t.Helper()
	base := gokit.Home(t)
	f := &fixture{t: t, home: filepath.Join(base, "home"), primary: filepath.Join(base, "src", "widget"),
		tree: filepath.Join(base, "src", "widget.feat-x")}
	if err := os.MkdirAll(f.home, 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = []string{"PATH=" + gokit.SystemPath(), "HOME=" + f.home, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid"}
	run(t, f.env, base, "init", "-q", "-b", "main", f.primary)
	run(t, f.env, f.primary, "remote", "add", "origin", "git@github.com:acme/widget.git")
	f.write(f.primary, ".gitignore", ".env\n.env.*\n*.env\n!.env.shared\n!.env.example\nignored_dir/\n")
	f.write(f.primary, ".env.example", "# template\nDATABASE_URL=\nAPI_TOKEN=\nTEMPLATE_ONLY=\n")
	f.write(f.primary, "apps/web/README", "web\n")
	run(t, f.env, f.primary, "add", ".")
	run(t, f.env, f.primary, "commit", "-qm", "init")
	run(t, f.env, f.primary, "worktree", "add", "-q", "-b", "feat/x", f.tree)
	return f
}

func (f *fixture) write(root, rel, text string) {
	f.t.Helper()
	target := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) read(root, rel string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func exists(name string) bool { _, err := os.Lstat(name); return err == nil }

func (f *fixture) wtenv(dir string, args ...string) int {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(args, Deps{Environ: f.env, Dir: dir, Stdout: &stdout, Stderr: &stderr,
		Now: func() time.Time { return time.Date(2026, 12, 22, 15, 40, 3, 0, time.UTC) }})
	f.stdout, f.stderr = stdout.String(), stderr.String()
	return code
}

func (f *fixture) expect(code, want int) {
	f.t.Helper()
	if code != want {
		f.t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", code, want, f.stdout, f.stderr)
	}
}

// primaryFiles plants the primary checkout's env files: the selected ones carry the sentinel; .env is CRLF without a
// final newline (byte for byte).
func (f *fixture) primaryFiles() map[string]string {
	selected := map[string]string{
		".env":          "DATABASE_URL=postgres://dev\r\nAPI_TOKEN=" + sentinel + "\r\nexport DEBUG=1",
		".env.local":    "LOCAL_ONLY=" + sentinel + "\n",
		"app.env":       "APP_MODE=dev\n",
		"apps/web/.env": "WEB_SECRET=\"" + sentinel + "\nsecond line\"\nWEB_PORT=3000\n",
	}
	for rel, text := range selected {
		f.write(f.primary, rel, text)
	}
	for rel, text := range map[string]string{
		".env.production":  "PROD_TOKEN=" + sentinel + "\n",
		".env.Staging":     "STAGE_TOKEN=" + sentinel + "\n",
		"api.prod.env":     "PROD=" + sentinel + "\n",
		".env.sample":      "SAMPLE=1\n",         // an ignored, untracked template
		".env.shared":      "SHARED=1\n",         // untracked, not ignored
		"ignored_dir/.env": "IN_IGNORED_DIR=1\n", // inside an ignored directory
		"notes.txt":        "NOT_AN_ENV=1\n",     // not an env name
	} {
		f.write(f.primary, rel, text)
	}
	if err := os.Symlink(".env", filepath.Join(f.primary, ".env.link")); err != nil {
		f.t.Fatal(err)
	}
	// A tracked env file (force-added past the ignore rule): never a candidate.
	f.write(f.primary, ".env.tracked", "TRACKED=1\n")
	run(f.t, f.env, f.primary, "add", "-f", ".env.tracked")
	run(f.t, f.env, f.primary, "commit", "-qm", "tracked env")
	return selected
}

// Acceptance (#411 d1): hydrate copies only gitignored, untracked, non-template, non-staging/production files, byte
// for byte with mode 0600.
func TestHydrateCopiesOnlyTheSelectedFilesByteForByteMode0600(t *testing.T) {
	f := setUp(t)
	selected := f.primaryFiles()
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	for rel, text := range selected {
		target := filepath.Join(f.tree, filepath.FromSlash(rel))
		if got := f.read(f.tree, rel); got != text {
			t.Fatalf("%s is not byte for byte the primary's: %q", rel, got)
		}
		info, err := os.Lstat(target)
		if err != nil || info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
			t.Fatalf("%s mode %v (%v), want a regular 0600 file", rel, info.Mode(), err)
		}
	}
	for _, rel := range []string{".env.production", ".env.Staging", "api.prod.env", ".env.sample", ".env.shared",
		"ignored_dir/.env", "notes.txt", ".env.link"} {
		if exists(filepath.Join(f.tree, filepath.FromSlash(rel))) {
			t.Fatalf("%s was copied\n%s", rel, f.stdout)
		}
	}
	// The tracked file is the branch's own checkout, never a copy: the worktree branched before it was committed.
	if exists(filepath.Join(f.tree, ".env.tracked")) {
		t.Fatalf(".env.tracked was copied")
	}
	for _, line := range []string{"not copying .env.production: it names staging or production",
		"not copying api.prod.env: it names staging or production", "copied apps/web/.env (2 keys)"} {
		if !strings.Contains(f.stdout, line) {
			t.Fatalf("output lacks %q:\n%s", line, f.stdout)
		}
	}
	// No temporary file left behind.
	entries, _ := os.ReadDir(f.tree)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".wt-env-") {
			t.Fatalf("temporary %s left in the worktree", entry.Name())
		}
	}
	// The snapshot is outside the worktree, key names and keyed digests (never a file's plain hash, which a
	// low-entropy file's values could be guessed from).
	snapshot := f.read("/", envfiles.SnapshotPath(f.home, f.tree))
	key, err := envfiles.MachineKey(f.home)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\"API_TOKEN\"", "\"WEB_SECRET\"", envfiles.Digest(key, []byte(selected[".env"]))} {
		if !strings.Contains(snapshot, want) {
			t.Fatalf("snapshot lacks %s:\n%s", want, snapshot)
		}
	}
	for rel, text := range selected {
		if strings.Contains(snapshot, envfiles.Hash([]byte(text))) {
			t.Fatalf("the snapshot holds the plain SHA-256 of %s:\n%s", rel, snapshot)
		}
	}
	info, err := os.Lstat(filepath.Join(f.home, ".local/state/loomatic", envfiles.KeyName))
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() != 32 {
		t.Fatalf("the digest key is not a 0600 32-byte file: %v %v", info, err)
	}
}

func TestHydrateDryRunCopiesNothing(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	f.expect(f.wtenv(f.tree, "hydrate", "--dry-run"), 0)
	if !strings.Contains(f.stdout, "would copy .env (3 keys)") || exists(filepath.Join(f.tree, ".env")) {
		t.Fatalf("dry run: %s", f.stdout)
	}
	if exists(envfiles.SnapshotPath(f.home, f.tree)) {
		t.Fatal("a dry run wrote a snapshot")
	}
}

// Acceptance (#411 d1): hydrate never overwrites.
func TestHydrateNeverOverwritesAnExistingFile(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	f.write(f.tree, ".env", "MINE=kept\n")
	if err := os.Symlink("elsewhere", filepath.Join(f.tree, ".env.local")); err != nil {
		t.Fatal(err)
	}
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	if got := f.read(f.tree, ".env"); got != "MINE=kept\n" {
		t.Fatalf(".env overwritten: %q", got)
	}
	if target, err := os.Readlink(filepath.Join(f.tree, ".env.local")); err != nil || target != "elsewhere" {
		t.Fatalf(".env.local replaced: %q %v", target, err)
	}
	if !strings.Contains(f.stdout, "kept .env: it exists here (never overwritten)") {
		t.Fatalf("output: %s", f.stdout)
	}
}

func TestPlaceNeverReplacesAFileThatAppeared(t *testing.T) {
	dir := gokit.Home(t)
	target := filepath.Join(dir, ".env")
	if err := os.WriteFile(target, []byte("THEIRS=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	done, err := envfiles.Place(root, ".env", []byte("MINE=1\n"))
	if err != nil || done {
		t.Fatalf("place over an existing file: done %v, err %v", done, err)
	}
	if data, _ := os.ReadFile(target); string(data) != "THEIRS=1\n" {
		t.Fatalf("replaced: %q", data)
	}
}

// Acceptance (#411 d1): concurrent hydrates never clobber: each file is written once, whole.
func TestConcurrentHydratesNeverClobber(t *testing.T) {
	f := setUp(t)
	selected := f.primaryFiles()
	const runs = 6
	outputs := make([]string, runs)
	codes := make([]int, runs)
	var wait sync.WaitGroup
	for index := range runs {
		wait.Add(1)
		go func() {
			defer wait.Done()
			var stdout, stderr bytes.Buffer
			codes[index] = Main([]string{"hydrate"}, Deps{Environ: f.env, Dir: f.tree, Stdout: &stdout, Stderr: &stderr})
			outputs[index] = stdout.String() + stderr.String()
		}()
	}
	wait.Wait()
	all := strings.Join(outputs, "")
	for index, code := range codes {
		if code != 0 {
			t.Fatalf("run %d exit %d: %s", index, code, outputs[index])
		}
	}
	for rel, text := range selected {
		if got := strings.Count(all, "copied "+rel+" "); got != 1 {
			t.Fatalf("%s copied %d times:\n%s", rel, got, all)
		}
		if got := f.read(f.tree, rel); got != text {
			t.Fatalf("%s clobbered: %q", rel, got)
		}
	}
}

func TestHydrateSkipsAPathTheWorktreeDoesNotIgnore(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	f.write(f.tree, ".gitignore", ".env.local\n")
	run(t, f.env, f.tree, "commit", "-qam", "narrower ignore")
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	if exists(filepath.Join(f.tree, ".env")) || !exists(filepath.Join(f.tree, ".env.local")) {
		t.Fatalf("copied by the primary's ignore rules, not the worktree's:\n%s", f.stdout)
	}
	if !strings.Contains(f.stdout, "not copying .env: this worktree's Git does not ignore it") {
		t.Fatalf("output: %s", f.stdout)
	}
}

func TestWtEnvRefusesThePrimaryCheckout(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	for _, command := range []string{"hydrate", "check", "archive"} {
		f.expect(f.wtenv(f.primary, command), ExitFail)
		if !strings.Contains(f.stderr, "is the primary checkout") {
			t.Fatalf("%s: %s", command, f.stderr)
		}
	}
}

// diverge hydrates, then edits the worktree: .env changes API_TOKEN, adds NEW_KEY, drops DEBUG; .env.extra is new.
func (f *fixture) diverge() {
	f.t.Helper()
	f.primaryFiles()
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	f.edit()
}

func (f *fixture) edit() {
	f.write(f.tree, ".env", "DATABASE_URL=postgres://dev\nAPI_TOKEN="+sentinel+"-changed\nNEW_KEY="+sentinel+"\n")
	f.write(f.tree, ".env.extra", "EXTRA_KEY="+sentinel+"\n")
}

// Acceptance (#411 d1): check reports added/changed and missing-template keys by name only, non-zero when the
// worktree holds keys the primary does not.
func TestCheckReportsKeysByNameAndExitsNonZeroOnNewKeys(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	f.expect(f.wtenv(f.tree, "check"), 0) // just hydrated: the same files
	if !strings.Contains(f.stdout, ".env: same as the primary checkout") {
		t.Fatalf("output: %s", f.stdout)
	}
	// Only a value changed: reported, but no key the primary lacks.
	f.write(f.tree, ".env.local", "LOCAL_ONLY=other\n")
	f.expect(f.wtenv(f.tree, "check"), 0)
	if !strings.Contains(f.stdout, ".env.local: differs from the primary checkout; changed keys: LOCAL_ONLY; not archived") {
		t.Fatalf("output: %s", f.stdout)
	}
	f.edit()
	f.expect(f.wtenv(f.tree, "check"), ExitNewKeys)
	for _, line := range []string{
		".env: differs from the primary checkout; added keys: NEW_KEY; changed keys: API_TOKEN; removed keys: DEBUG; not archived",
		".env.extra: not in the primary checkout; keys: EXTRA_KEY; not archived",
		".env lacks keys of .env.example: TEMPLATE_ONLY",
		"this worktree holds keys the primary checkout does not",
	} {
		if !strings.Contains(f.stdout, line) {
			t.Fatalf("output lacks %q:\n%s", line, f.stdout)
		}
	}
	// A template whose file is absent here.
	f.write(f.tree, "apps/web/.env.local.example", "WEB_ONLY=\n")
	run(t, f.env, f.tree, "add", "-f", "apps/web/.env.local.example")
	f.expect(f.wtenv(f.tree, "check"), ExitNewKeys)
	if !strings.Contains(f.stdout, "apps/web/.env.local is absent; apps/web/.env.local.example lists keys: WEB_ONLY") {
		t.Fatalf("output: %s", f.stdout)
	}
	f.expect(f.wtenv(f.tree, "check", "--json"), ExitNewKeys)
	for _, want := range []string{`"added_keys": [`, `"NEW_KEY"`, `"missing_keys": [`, `"TEMPLATE_ONLY"`, `"new_keys": true`} {
		if !strings.Contains(f.stdout, want) {
			t.Fatalf("JSON lacks %s:\n%s", want, f.stdout)
		}
	}
	if strings.Contains(f.stdout+f.stderr, sentinel) || strings.Contains(f.stdout, "postgres://dev") {
		t.Fatalf("a value was printed:\n%s", f.stdout)
	}
}

// Acceptance (#411 d1): archive preserves diverged files (0600, byte for byte) with a key-name record; pending lists
// them; check then marks them archived.
func TestArchivePreservesDivergedFilesAndPendingListsThem(t *testing.T) {
	f := setUp(t)
	f.diverge()
	f.write(f.tree, ".env.production", "PROD_TOKEN=local-"+sentinel+"\n")
	f.expect(f.wtenv(f.tree, "archive"), ExitFail) // the production file is never archived
	if !strings.Contains(f.stderr, "not archived (staging or production): .env.production") {
		t.Fatalf("stderr: %s", f.stderr)
	}
	dir := filepath.Join(f.home, ".local/state/loomatic/env-pending/acme/widget/feat%2Fx")
	for _, rel := range []string{".env", ".env.extra"} {
		archived := filepath.Join(dir, rel)
		if got, want := f.read("/", archived), f.read(f.tree, rel); got != want {
			t.Fatalf("%s archived %q, want %q", rel, got, want)
		}
		if info, err := os.Stat(archived); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s archive mode %v %v", rel, info.Mode(), err)
		}
	}
	for _, rel := range []string{".env.local", "app.env", "apps/web/.env", ".env.production"} {
		if exists(filepath.Join(dir, filepath.FromSlash(rel))) {
			t.Fatalf("%s archived though it is the primary's or production", rel)
		}
	}
	record := f.read("/", filepath.Join(dir, envfiles.RecordName))
	for _, want := range []string{`"NEW_KEY"`, `"EXTRA_KEY"`, `"branch": "feat/x"`} {
		if !strings.Contains(record, want) {
			t.Fatalf("record lacks %s:\n%s", want, record)
		}
	}
	f.expect(f.wtenv(f.tree, "check"), ExitNewKeys)
	if !strings.Contains(f.stdout, ".env.extra: not in the primary checkout; keys: EXTRA_KEY; archived") {
		t.Fatalf("check after archive: %s", f.stdout)
	}
	f.expect(f.wtenv(f.tree, "pending"), 0)
	if !strings.Contains(f.stdout, "acme/widget feat/x: .env.extra (added; 2026-12-22T15:40:03Z; added keys: EXTRA_KEY) at "+
		filepath.Join(dir, ".env.extra")) {
		t.Fatalf("pending: %s", f.stdout)
	}
	// A later change is archived again; the earlier archive is kept beside it.
	f.write(f.tree, ".env.extra", "EXTRA_KEY=again\n")
	f.expect(f.wtenv(f.tree, "archive"), ExitFail)
	if got := f.read("/", filepath.Join(dir, ".env.extra")); got != "EXTRA_KEY=again\n" {
		t.Fatalf("re-archive: %q", got)
	}
	if got := f.read("/", filepath.Join(dir, ".env.extra.replaced-20261222T154003Z")); got != "EXTRA_KEY="+sentinel+"\n" {
		t.Fatalf("the earlier archive was not kept: %q", got)
	}
	// Review finding 2: a third version within the same second keeps the second beside the first, never over it.
	f.write(f.tree, ".env.extra", "EXTRA_KEY=third\n")
	f.expect(f.wtenv(f.tree, "archive"), ExitFail)
	for rel, want := range map[string]string{".env.extra": "EXTRA_KEY=third\n",
		".env.extra.replaced-20261222T154003Z":   "EXTRA_KEY=" + sentinel + "\n",
		".env.extra.replaced-20261222T154003Z-1": "EXTRA_KEY=again\n"} {
		if got := f.read("/", filepath.Join(dir, rel)); got != want {
			t.Fatalf("%s: %q, want %q", rel, got, want)
		}
	}
}

// Acceptance (#411 d1): a sentinel value never appears in output, logs or state files (an archived copy is the
// worktree's own bytes, the one place a value is kept).
func TestSentinelValueAppearsInNoOutputOrStateFile(t *testing.T) {
	f := setUp(t)
	var outputs []string
	collect := func(code int, args ...string) {
		outputs = append(outputs, strings.Join(args, " ")+"\n"+f.stdout+f.stderr)
	}
	f.primaryFiles()
	collect(f.wtenv(f.tree, "hydrate", "--dry-run"), "hydrate --dry-run")
	collect(f.wtenv(f.tree, "hydrate"), "hydrate")
	f.write(f.tree, ".env", "DATABASE_URL=postgres://dev\nAPI_TOKEN="+sentinel+"-changed\nNEW_KEY="+sentinel+"\n")
	f.write(f.tree, ".env.extra", "EXTRA_KEY="+sentinel+"\n")
	for _, args := range [][]string{{"check"}, {"check", "--json"}, {"archive"}, {"pending"}, {"pending", "--json"}} {
		collect(f.wtenv(f.tree, args...), args...)
	}
	for _, output := range outputs {
		if strings.Contains(output, sentinel) {
			t.Fatalf("a value was printed:\n%s", output)
		}
	}
	state := filepath.Join(f.home, ".local/state/loomatic")
	pending := filepath.Join(state, envfiles.Pending)
	var checked []string
	err := filepath.WalkDir(state, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if strings.HasPrefix(name, pending+"/") && entry.Name() != envfiles.RecordName {
			return nil // an archived copy: the worktree's own bytes
		}
		checked = append(checked, strings.TrimPrefix(name, state+"/"))
		if data, _ := os.ReadFile(name); bytes.Contains(data, []byte(sentinel)) {
			return fmt.Errorf("%s holds the value", name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(checked)
	if len(checked) < 3 || !slices.Contains(checked, "env-pending/acme/widget/feat%2Fx/"+envfiles.RecordName) {
		t.Fatalf("expected the snapshot, the lock and the record among %v", checked)
	}
}

// Acceptance (#411): wt-hydrate's deny list is unchanged: wt-env is a separate command, so .worktreeinclude can never
// authorize copying secrets.
func TestWtHydrateDenyListIsUnchanged(t *testing.T) {
	want := []string{
		".env", ".env.*", "*.env", ".envrc", ".netrc", ".npmrc", ".pypirc", ".git-credentials", ".pgpass",
		"*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.kdbx", "*.tfvars", "*.tfstate",
		"*.tfstate.*", "id_rsa*", "id_ecdsa*", "id_ed25519*", "id_dsa*", "credentials*", "*secret*",
		"*kubeconfig*", ".aws/", ".ssh/", ".gnupg/", ".docker/", ".kube/", ".secrets/",
		".venv/", "venv/", ".virtualenv/", ".direnv/", ".tox/", ".nox/", ".conda/", "__pypackages__/",
	}
	if !slices.Equal(wthydrate.Deny, want) {
		t.Fatalf("wt-hydrate's deny list changed:\n got %q\nwant %q", wthydrate.Deny, want)
	}
}

// The source selection by itself (wt-env hydrate also requires the worktree's Git to ignore a path): the primary
// checkout's gitignored, untracked, regular env files that are not templates, staging and production marked.
func TestCandidatesAreTheGitignoredUntrackedRegularEnvFiles(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	git := (&tool{deps: Deps{Environ: f.env}}).git
	files, err := envfiles.Candidates(git, f.primary)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, file := range files {
		got = append(got, fmt.Sprintf("%s restricted=%v", file.Path, file.Name.Restricted))
	}
	want := []string{".env restricted=false", ".env.Staging restricted=true", ".env.local restricted=false",
		".env.production restricted=true", "api.prod.env restricted=true", "app.env restricted=false",
		"apps/web/.env restricted=false"}
	if !slices.Equal(got, want) {
		t.Fatalf("candidates %q, want %q", got, want)
	}
}

// outsideDir is a directory outside both checkouts, with an .env of its own.
func (f *fixture) outsideDir(text string) string {
	f.t.Helper()
	dir := filepath.Join(filepath.Dir(f.home), "outside")
	f.write(dir, ".env", text)
	return dir
}

// Review finding 1: hydrate never writes through a symlinked directory of the worktree (outside it or not), nor into
// another repository's directory inside it.
func TestHydrateNeverWritesThroughASymlinkedDirectory(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	outside := filepath.Join(filepath.Dir(f.home), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.tree, "apps")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside), filepath.Join(f.tree, "apps")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(outside, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	if exists(filepath.Join(outside, "web", ".env")) {
		t.Fatalf("hydrate wrote the primary's apps/web/.env outside the worktree:\n%s", f.stdout)
	}
	if entries, _ := os.ReadDir(filepath.Join(outside, "web")); len(entries) != 0 {
		t.Fatalf("hydrate left %v outside the worktree", entries)
	}
	if !strings.Contains(f.stdout, "not copying apps/web/.env: its directory is absent here or reached through a symbolic link") {
		t.Fatalf("output: %s", f.stdout)
	}
	if !exists(filepath.Join(f.tree, ".env")) {
		t.Fatalf("the other files were not copied:\n%s", f.stdout)
	}
}

func TestHydrateNeverWritesIntoANestedRepository(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	run(t, f.env, filepath.Join(f.tree, "apps", "web"), "init", "-q")
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	if exists(filepath.Join(f.tree, "apps", "web", ".env")) {
		t.Fatalf("hydrate wrote into a nested repository:\n%s", f.stdout)
	}
	if !strings.Contains(f.stdout, "not copying apps/web/.env: its directory apps/web is another Git repository") {
		t.Fatalf("output: %s", f.stdout)
	}
}

// Review finding 1: check reads the primary checkout's file only through real directories: a symlinked directory there
// pointing outside is no primary file, so the worktree's copy of the outside file is not "the same".
func TestCheckNeverReadsThroughASymlinkedPrimaryDirectory(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	outside := f.outsideDir("OUTSIDE_KEY=" + sentinel + "\n")
	if err := os.RemoveAll(filepath.Join(f.primary, "apps", "web")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.primary, "apps", "web")); err != nil {
		t.Fatal(err)
	}
	f.write(f.tree, "apps/web/.env", "OUTSIDE_KEY="+sentinel+"\n")
	f.expect(f.wtenv(f.tree, "check"), ExitNewKeys)
	if !strings.Contains(f.stdout, "apps/web/.env: not in the primary checkout; keys: OUTSIDE_KEY; not archived") {
		t.Fatalf("check read the primary's file through a symbolic link:\n%s", f.stdout)
	}
}

// Review finding 3: an uppercase env name is selected (a case-insensitive file system ignores `.ENV` like `.env`).
func TestCheckSeesAnUppercaseEnvFile(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	commonDir := filepath.Join(f.primary, ".git")
	f.write(commonDir, "info/exclude", "API.ENV\n")
	f.write(f.tree, "API.ENV", "UPPER_KEY="+sentinel+"\n")
	f.expect(f.wtenv(f.tree, "check"), ExitNewKeys)
	if !strings.Contains(f.stdout, "API.ENV: not in the primary checkout; keys: UPPER_KEY; not archived") {
		t.Fatalf("output: %s", f.stdout)
	}
}

// Review finding 4: an env file that cannot be read stops check and archive (never skipped as absent).
func TestCheckAndArchiveStopOnAnUnreadableFile(t *testing.T) {
	f := setUp(t)
	f.diverge()
	unreadable := filepath.Join(f.tree, ".env.extra")
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(unreadable, 0o600)
	for _, command := range []string{"check", "archive"} {
		f.expect(f.wtenv(f.tree, command), ExitFail)
		if !strings.Contains(f.stderr, "cannot read .env.extra in the worktree") {
			t.Fatalf("%s: %s%s", command, f.stdout, f.stderr)
		}
	}
	if exists(filepath.Join(f.home, ".local/state/loomatic/env-pending")) {
		t.Fatal("archive archived part of the worktree's files")
	}
}

// Review finding 9: a template of a staging or production file is not reported (wt-env never completes one).
func TestCheckSkipsTheTemplateOfAProductionFile(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	f.expect(f.wtenv(f.tree, "hydrate"), 0)
	f.write(f.tree, ".env.production.example", "PROD_ONLY=\n")
	run(t, f.env, f.tree, "add", "-f", ".env.production.example")
	f.expect(f.wtenv(f.tree, "check"), 0)
	if strings.Contains(f.stdout, ".env.production is absent") || strings.Contains(f.stdout, "PROD_ONLY") {
		t.Fatalf("output: %s", f.stdout)
	}
}

// Review finding 9: an archived file that was changed or removed holds nothing: check reports it not archived.
func TestAChangedOrRemovedArchiveIsNotArchived(t *testing.T) {
	f := setUp(t)
	f.diverge()
	f.expect(f.wtenv(f.tree, "archive"), 0)
	dir := filepath.Join(f.home, ".local/state/loomatic/env-pending/acme/widget/feat%2Fx")
	f.expect(f.wtenv(f.tree, "check"), ExitNewKeys)
	if !strings.Contains(f.stdout, ".env.extra: not in the primary checkout; keys: EXTRA_KEY; archived") {
		t.Fatalf("check after archive: %s", f.stdout)
	}
	f.write(dir, ".env.extra", "EXTRA_KEY=tampered\n")
	f.expect(f.wtenv(f.tree, "check"), ExitNewKeys)
	if !strings.Contains(f.stdout, ".env.extra: not in the primary checkout; keys: EXTRA_KEY; not archived") {
		t.Fatalf("a changed archive still holds the file: %s", f.stdout)
	}
	if err := os.Remove(filepath.Join(dir, ".env")); err != nil {
		t.Fatal(err)
	}
	f.expect(f.wtenv(f.tree, "check"), ExitNewKeys)
	if !strings.Contains(f.stdout, "removed keys: DEBUG; not archived") {
		t.Fatalf("a removed archive still holds the file: %s", f.stdout)
	}
}

// Review finding 6: no plain SHA-256 of a file reaches stdout (check --json, pending --json).
func TestJSONOutputHoldsNoPlainFileHash(t *testing.T) {
	f := setUp(t)
	f.diverge()
	f.expect(f.wtenv(f.tree, "archive"), 0)
	var outputs string
	f.expect(f.wtenv(f.tree, "check", "--json"), ExitNewKeys)
	outputs += f.stdout
	f.expect(f.wtenv(f.tree, "pending", "--json"), 0)
	outputs += f.stdout
	for _, rel := range []string{".env", ".env.extra", ".env.local", "app.env", "apps/web/.env"} {
		if hash := envfiles.Hash([]byte(f.read(f.tree, rel))); strings.Contains(outputs, hash) {
			t.Fatalf("the plain SHA-256 of %s was printed:\n%s", rel, outputs)
		}
	}
	if strings.Contains(outputs, `"sha256"`) {
		t.Fatalf("a sha256 field was printed:\n%s", outputs)
	}
}

// Review finding 9: a git check-ignore killed by a signal (exit code -1) fails hydrate; it never reads as "nothing is
// ignored".
func TestHydrateFailsWhenGitCheckIgnoreIsKilled(t *testing.T) {
	f := setUp(t)
	f.primaryFiles()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(filepath.Dir(f.home), "killed-bin")
	f.write(bin, "git", "#!/bin/sh\nif [ \"$1\" = check-ignore ]; then kill -KILL $$; fi\nexec '"+real+"' \"$@\"\n")
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = gokit.With(f.env, "PATH="+bin+string(os.PathListSeparator)+gokit.SystemPath())
	f.expect(f.wtenv(f.tree, "hydrate"), ExitFail)
	if !strings.Contains(f.stderr, "git check-ignore failed") || exists(filepath.Join(f.tree, ".env")) {
		t.Fatalf("stdout: %s\nstderr: %s", f.stdout, f.stderr)
	}
}
