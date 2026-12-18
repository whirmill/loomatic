package memory

// Files, Git and the memory root: locking, registration and repository identity (the Python's engram_app/base.py).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/engram/internal/pyjson"
)

// LockWait is how long a command waits for the root lock before "Memory is busy".
const LockWait = 10 * time.Second

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func digestString(text string) string { return digest([]byte(text)) }

// parents are Path.parents of an absolute, clean path: its directories up to "/".
func parents(path string) []string {
	var out []string
	for current := filepath.Dir(path); ; current = filepath.Dir(current) {
		out = append(out, current)
		if current == "/" || current == "." {
			return out
		}
	}
}

// plain refuses a path any of whose components is a symlink (Path.is_symlink on it and each parent).
func plain(path string) error {
	for _, candidate := range append([]string{path}, parents(path)...) {
		if info, err := os.Lstat(candidate); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return valueError("Memory paths must not contain symlinks")
		}
	}
	return nil
}

// exists is Path.exists(): it follows symlinks, and any error is false.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// lexists is os.path.lexists.
func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// pathName is Path(p).name: the last component ("" for "/" or "").
func pathName(path string) string {
	path = strings.TrimRight(path, "/")
	if path == "" {
		return ""
	}
	return path[strings.LastIndex(path, "/")+1:]
}

// resolve is Path.resolve() (strict=False) against cwd: symlinks followed as far as the path exists, the rest kept.
func resolve(path, cwd string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	path = filepath.Clean(path)
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	resolved := "/"
	for index, part := range parts {
		if part == "" {
			continue
		}
		next := filepath.Join(resolved, part)
		info, err := os.Lstat(next)
		if err != nil {
			return filepath.Join(append([]string{resolved}, parts[index:]...)...)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if real, err := filepath.EvalSymlinks(next); err == nil {
				resolved = real
				continue
			}
			return filepath.Join(append([]string{resolved}, parts[index:]...)...)
		}
		resolved = next
	}
	return resolved
}

// isRelativeTo is PurePath.is_relative_to: path is other or under it, lexically.
func isRelativeTo(path, other string) bool {
	return path == other || strings.HasPrefix(path, strings.TrimRight(other, "/")+"/")
}

// readJSON is read_json: no symlink, then json.loads of the file's text.
func readJSON(path string) (any, error) {
	if err := plain(path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return decodeJSON(data)
}

// decodeJSON is json.loads of UTF-8 text (an invalid byte is a UnicodeDecodeError, bad JSON a JSONDecodeError).
func decodeJSON(data []byte) (any, error) {
	if !utf8.Valid(data) {
		return nil, pyErrorf("UnicodeDecodeError", "invalid UTF-8")
	}
	value, err := pyjson.Decode(data)
	if err != nil {
		return nil, pyError("JSONDecodeError", err)
	}
	return value, nil
}

// dumpsIndent is json.dumps(value, indent=2, ensure_ascii=False).
func dumpsIndent(value any) string {
	text, err := pyjson.Dumps(value, jsonout.Options{Indent: 2, UTF8: true})
	if err != nil {
		panic(err)
	}
	return text
}

// pyjsonIndentASCII is json.dumps(value, indent=2).
func pyjsonIndentASCII(value any) (string, error) {
	return pyjson.Dumps(value, jsonout.Options{Indent: 2})
}

// dumps is json.dumps(value) (ensure_ascii, ", " and ": ").
func dumps(value any) string {
	text, err := pyjson.Dumps(value, jsonout.Options{})
	if err != nil {
		panic(err)
	}
	return text
}

// atomicJSON writes value (indented, then a newline) through a synced temporary file renamed over path.
func atomicJSON(path string, value any) error {
	if err := plain(path); err != nil {
		return err
	}
	stream, err := os.CreateTemp(filepath.Dir(path), ".write-")
	if err != nil {
		return err
	}
	temp := stream.Name()
	defer os.Remove(temp)
	if _, err := stream.WriteString(dumpsIndent(value) + "\n"); err != nil {
		stream.Close()
		return err
	}
	if err := stream.Sync(); err != nil {
		stream.Close()
		return err
	}
	if err := stream.Close(); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

// mkdir is Path.mkdir(mode, exist_ok=True): an existing directory is fine, another file is FileExistsError.
func mkdir(path string, mode os.FileMode) error {
	err := os.Mkdir(path, mode)
	if err != nil && errors.Is(err, os.ErrExist) && isDir(path) {
		return nil
	}
	return err
}

// mkdirParents is Path.mkdir(mode, parents=True, exist_ok=True): missing parents with the default mode.
func mkdirParents(path string, mode os.FileMode) error {
	if isDir(path) {
		return nil
	}
	parent := filepath.Dir(path)
	if parent != path && !exists(parent) {
		if err := mkdirParents(parent, 0o777); err != nil {
			return err
		}
	}
	return mkdir(path, mode)
}

// withoutGit is the environment without any GIT_* variable (no inherited repository, index or config state).
func withoutGit(environ []string) []string {
	var out []string
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "GIT_") {
			out = append(out, entry)
		}
	}
	return out
}

// lookPath finds name on a PATH value, as subprocess does with the PATH of the environment it is given.
func lookPath(name, path string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	for _, directory := range filepath.SplitList(path) {
		if directory == "" {
			directory = "."
		}
		candidate := filepath.Join(directory, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

// result is a finished subprocess: its exit status (124 on a timeout, as sync_git records one) and output.
type result struct {
	code           int
	stdout, stderr string
	timedOut       bool
}

// run runs a command with env, in cwd, stdin text, bounded by timeout (0: none); a missing program is an error.
func (a *app) run(env []string, cwd string, stdin string, timeout time.Duration, name string, args ...string) (result, error) {
	program, err := lookPath(name, lookup(env, "PATH", os.Getenv("PATH")))
	if err != nil {
		return result{}, err
	}
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	command := exec.CommandContext(ctx, program, args...)
	command.Args[0] = name
	command.Env, command.Dir = env, cwd
	if stdin != "" {
		command.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = time.Second
	err = command.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return result{code: 124, stdout: stdout.String(), stderr: stderr.String(), timedOut: true}, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return result{code: exit.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}, nil
	}
	if err != nil {
		return result{}, err
	}
	return result{stdout: stdout.String(), stderr: stderr.String()}, nil
}

// GitTimeout bounds one identity git call.
const GitTimeout = 10 * time.Second

// git runs `git --no-optional-locks -C cwd args` without GIT_* variables; its stdout without trailing newlines. A
// failure is "Cannot establish the current Git repository" unless optional (then ok is false).
func (a *app) git(cwd string, optional bool, args ...string) (string, bool, error) {
	if a.seams.git != nil {
		return a.seams.git(cwd, optional, args...)
	}
	done, err := a.run(withoutGit(a.environ), "", "", GitTimeout, "git", append([]string{"--no-optional-locks", "-C", cwd}, args...)...)
	if err != nil {
		return "", false, err
	}
	if done.timedOut {
		return "", false, pyErrorf("TimeoutExpired", "git timed out")
	}
	if done.code != 0 {
		if optional {
			return "", false, nil
		}
		return "", false, valueError("Cannot establish the current Git repository; no memory operation performed")
	}
	return strings.TrimRight(universalNewlines(done.stdout), "\n"), true, nil
}

var (
	remotePattern = regexp.MustCompile(`^(?:` + ciRange + `[a-zA-Z0-9+.\-\x{130}\x{131}\x{17f}\x{212a}]*://)?(?:[^@/` +
		spaceClass + `]+@)?([^/:` + spaceClass + `]+)(?::` + digitClass + `+)?[:/](.+?)(?:\.[gG][iIİı][tT])?/*$`)
	remoteName = regexp.MustCompile(`^[a-z0-9._-]+(/[a-z0-9._-]+)+$`)
)

// ciRange is [a-z] under re.IGNORECASE: the 52 ASCII letters and İ, ı, ſ, K.
const ciRange = `[a-zA-Z\x{130}\x{131}\x{17f}\x{212a}]`

// normalizeRemote is `host/owner/repo`, lowercase, for a network remote; "" (None) for a local path or file URL.
func normalizeRemote(url string) string {
	raw := strip(url)
	low := lower(raw)
	if raw == "" || strings.HasPrefix(low, "file:") || strings.HasPrefix(low, "/") || strings.HasPrefix(low, ".") {
		return ""
	}
	match := remotePattern.FindStringSubmatch(raw)
	if match == nil {
		return ""
	}
	name := lower(match[1] + "/" + match[2])
	if !remoteName.MatchString(name) || strings.Contains(name, "..") {
		return ""
	}
	for _, part := range strings.Split(name, "/") {
		if part == "." {
			return ""
		}
	}
	return name
}

// headQuery is one rev-parse for the common dir, the worktree, the HEAD commit, origin's HEAD and the branch (see
// the Python's HEAD_QUERY): it fails outside a worktree, on an unborn branch and with an ambiguous HEAD.
var headQuery = []string{"rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel", "HEAD",
	"--symbolic-full-name", "--glob=refs/remotes/origin/HEA[D]", "--is-inside-work-tree", "--abbrev-ref=loose", "HEAD"}

const (
	headSeparator = "true"
	originHead    = "refs/remotes/origin/HEAD"
)

var commitPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// headBatch is head_query's answer.
type headBatch struct {
	commonDir, worktree, commit string
	originHead, branch          *string
}

// headQueryOf returns the batch, or nil to ask one value at a time.
func (a *app) headQueryOf(cwd string) (*headBatch, error) {
	out, _, err := a.git(cwd, true, headQuery...)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(out, "\n")
	if (len(lines) != 5 && len(lines) != 6) || lines[len(lines)-2] != headSeparator ||
		!strings.HasPrefix(lines[0], "/") || !strings.HasPrefix(lines[1], "/") || !commitPattern.MatchString(lines[2]) {
		return nil, nil
	}
	var target *string
	if len(lines) == 6 {
		target = &lines[3]
		if !strings.HasPrefix(*target, "refs/") {
			return nil, nil
		}
	}
	batch := &headBatch{commonDir: lines[0], worktree: lines[1], commit: lines[2]}
	if target != nil && *target != originHead {
		batch.originHead = target
	}
	if last := lines[len(lines)-1]; last != "HEAD" {
		batch.branch = &last
	}
	return batch, nil
}

// Repo is the current repository's identity and state (base.repository).
type Repo struct {
	ID, CommonDir, Worktree string
	Origin                  string // "" is None
	Name                    string
	Worktrees               []string
	Commit, Branch          *string
	// recall: OriginHead set (HasOriginHead) when the batch query answered; otherwise Dirty is set.
	HasOriginHead bool
	OriginHead    *string
	Recall        bool
	Dirty         bool
}

func optional(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func noneIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// object is the repository as the Python's dict.
func (r *Repo) object() object {
	worktrees := make([]any, len(r.Worktrees))
	for index, tree := range r.Worktrees {
		worktrees[index] = tree
	}
	o := newObject("id", r.ID, "common_dir", r.CommonDir, "worktree", r.Worktree, "origin", noneIfEmpty(r.Origin),
		"name", r.Name, "worktrees", worktrees, "commit", optional(r.Commit), "branch", optional(r.Branch))
	if r.Recall {
		if r.HasOriginHead {
			o.Set("origin_head", optional(r.OriginHead))
		}
	} else {
		o.Set("dirty", r.Dirty)
	}
	return o
}

// repository is base.repository: recall skips the dirty check and keeps origin/HEAD's target.
func (a *app) repository(cwd string, recall bool) (*Repo, error) {
	batch, err := a.headQueryOf(cwd)
	if err != nil {
		return nil, err
	}
	repo := &Repo{Recall: recall}
	var commonDir string
	if batch != nil {
		commonDir, repo.Worktree, repo.Commit, repo.Branch = batch.commonDir, batch.worktree, &batch.commit, batch.branch
	} else {
		if commonDir, _, err = a.git(cwd, false, "rev-parse", "--path-format=absolute", "--git-common-dir"); err != nil {
			return nil, err
		}
		if repo.Worktree, _, err = a.git(cwd, false, "rev-parse", "--show-toplevel"); err != nil {
			return nil, err
		}
		commit, ok, err := a.git(cwd, true, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return nil, err
		}
		if ok {
			repo.Commit = &commit
		}
		branch, ok, err := a.git(cwd, true, "symbolic-ref", "--quiet", "--short", "HEAD")
		if err != nil {
			return nil, err
		}
		if ok {
			repo.Branch = &branch
		}
	}
	repo.CommonDir = resolve(commonDir, a.cwd)
	trees, _, err := a.git(cwd, false, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	repo.ID = digestString(repo.CommonDir)
	origin, _, err := a.git(cwd, true, "config", "--get", "remote.origin.url")
	if err != nil {
		return nil, err
	}
	repo.Origin = normalizeRemote(origin)
	repo.Name = pathName(repo.Worktree)
	repo.Worktrees = []string{}
	for _, field := range strings.Split(trees, "\x00") {
		if strings.HasPrefix(field, "worktree ") {
			repo.Worktrees = append(repo.Worktrees, field[9:])
		}
	}
	if recall {
		if batch != nil {
			repo.HasOriginHead, repo.OriginHead = true, batch.originHead
		}
	} else {
		status, _, err := a.git(cwd, false, "status", "--porcelain", "--untracked-files=no")
		if err != nil {
			return nil, err
		}
		repo.Dirty = status != ""
	}
	return repo, nil
}

// memoryRoot is PI_ENGRAM_HOME, else ~/.local/share/pi-engram-memory: a nonempty absolute path.
func (a *app) memoryRoot() (string, error) {
	value, set := lookupSet(a.environ, "PI_ENGRAM_HOME")
	if !set {
		value = filepath.Join(a.home(), ".local/share/pi-engram-memory")
	}
	if value == "" || !filepath.IsAbs(value) {
		return "", valueError("PI_ENGRAM_HOME must be a nonempty absolute path")
	}
	return filepath.Clean(value), nil
}

// gitMarked is whether Git could find a repository from directory: it or a parent holds a .git or a HEAD entry (one
// that cannot be checked counts as present). The resolved path is walked, as Git walks the physical one.
func (a *app) gitMarked(directory string) bool {
	physical := resolve(directory, a.cwd)
	for _, candidate := range append([]string{physical}, parents(physical)...) {
		for _, name := range []string{".git", "HEAD"} {
			_, err := os.Lstat(filepath.Join(candidate, name))
			if err == nil {
				return true
			}
			if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			return true
		}
	}
	return false
}

// marker is memory.json's content.
func marker() object { return newObject("format", 1, "application", "pi-engram-memory") }

// checkRoot refuses a memory root inside Git metadata, a worktree or any checkout, and an existing directory that is
// not a memory home.
func (a *app) checkRoot(root string, repo *Repo) error {
	if err := plain(root); err != nil {
		return err
	}
	if repo != nil {
		for _, location := range append([]string{repo.CommonDir}, repo.Worktrees...) {
			if isRelativeTo(root, resolve(location, a.cwd)) {
				return valueError("Memory storage must be outside Git metadata and worktrees")
			}
		}
	}
	parent := root
	for !exists(parent) {
		parent = filepath.Dir(parent)
	}
	if a.gitMarked(parent) {
		if _, ok, err := a.git(parent, true, "rev-parse", "--absolute-git-dir"); err != nil {
			return err
		} else if ok {
			return valueError("Memory storage must be outside every Git checkout and metadata directory")
		}
	}
	if exists(root) {
		bad := !isDir(root) || !exists(filepath.Join(root, "memory.json"))
		if !bad {
			data, err := readJSON(filepath.Join(root, "memory.json"))
			if err != nil {
				return err
			}
			bad = !pyEq(data, marker())
		}
		if bad {
			return valueError("Unrecognized memory home; choose a fresh directory, never an existing Engram store")
		}
	}
	return nil
}

// initialize makes the memory home (and its marker) and its runtime, projects and backups directories.
func initialize(root string) error {
	if !exists(root) {
		if err := mkdirParents(root, 0o700); err != nil {
			return err
		}
		if err := atomicJSON(filepath.Join(root, "memory.json"), marker()); err != nil {
			return err
		}
	}
	for _, name := range []string{"runtime", "projects", "backups"} {
		path := filepath.Join(root, name)
		if err := plain(path); err != nil {
			return err
		}
		if err := mkdir(path, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// lockFile opens path for flock (created 0600, never through a symlink).
func lockFile(path string) (*os.File, error) {
	if err := plain(path); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
}

// flock is syscall.Flock (a variable for the test of an interrupted call).
var flock = syscall.Flock

// tryLock waits up to wait for an exclusive flock on file, polling every step; false when it is still held.
func tryLock(file *os.File, wait, step time.Duration) (bool, error) {
	deadline := time.Now().Add(wait)
	for {
		err := flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return true, nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue // a signal interrupted the call: retried, as Python's fcntl.flock does (PEP 475)
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return false, os.NewSyscallError("flock", err)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, nil
		}
		time.Sleep(min(step, remaining))
	}
}

// locked takes the one root-wide lock (registry, personal store, exporter): it waits briefly, never forever. The
// caller closes the file to release it.
func (a *app) locked(root string, wait time.Duration) (*os.File, error) {
	if a.seams.locked != nil {
		if err := a.seams.locked(); err != nil {
			return nil, err
		}
	}
	file, err := lockFile(filepath.Join(root, "operation.lock"))
	if err != nil {
		return nil, err
	}
	ok, err := tryLock(file, wait, 100*time.Millisecond)
	if err != nil || !ok {
		file.Close()
		if err != nil {
			return nil, err
		}
		return nil, valueError("Memory is busy in another process; no operation was dispatched")
	}
	return file, nil
}

// registry is repositories.json, validated: the per-repository memory switches.
func registry(root string) (object, error) {
	path := filepath.Join(root, "repositories.json")
	if !exists(path) {
		return newObject("format", 1, "repositories", newObject()), nil
	}
	data, err := readJSON(path)
	if err != nil {
		return nil, err
	}
	o, ok := data.(object)
	repos, isDict := get(o, "repositories").(object)
	if !ok || !pyEq(get(o, "format"), 1) || !isDict {
		return nil, valueError("Invalid repository registry; refusing memory access")
	}
	for _, key := range repos.Keys() {
		value, _ := repos.Get(key)
		entry, ok := value.(object)
		if !ok || entry.Len() != 2 || !entry.Has("common_dir") || !entry.Has("enabled") {
			return nil, valueError("Invalid repository registry entry; refusing memory access")
		}
		common, isString := get(entry, "common_dir").(string)
		_, isBool := get(entry, "enabled").(bool)
		if !isString || !filepath.IsAbs(common) || !isBool || key != digestString(common) {
			return nil, valueError("Invalid repository registry entry; refusing memory access")
		}
	}
	return o, nil
}

// enabled is whether memory is on for the repository: on unless explicitly disabled there.
func enabled(root string, repo *Repo) (bool, error) {
	data, err := registry(root)
	if err != nil {
		return false, err
	}
	value, found := get(data, "repositories").(object).Get(repo.ID)
	if !found {
		return true, nil
	}
	entry := value.(object)
	if !isStr(get(entry, "common_dir"), repo.CommonDir) {
		return false, valueError("Repository registry identity mismatch; refusing memory access")
	}
	return get(entry, "enabled").(bool), nil
}

// toggle records the repository's switch.
func toggle(root string, repo *Repo, value bool) (object, error) {
	data, err := registry(root)
	if err != nil {
		return nil, err
	}
	get(data, "repositories").(object).Set(repo.ID, newObject("common_dir", repo.CommonDir, "enabled", value))
	if err := atomicJSON(filepath.Join(root, "repositories.json"), data); err != nil {
		return nil, err
	}
	return newObject("enabled", value, "repository", repo.Name, "id", repo.ID, "data_deleted", false), nil
}

// foreign is true unless an Engram export or chunk holds only this store's project (and its scope).
func foreign(payload any, store *Store) bool {
	o, ok := payload.(object)
	if !ok {
		return true
	}
	var sections [][]any
	for _, key := range []string{"sessions", "observations", "prompts"} {
		value := get(o, key)
		if !truthy(value) {
			sections = append(sections, nil)
			continue
		}
		rows, isList := value.([]any)
		if !isList {
			return true
		}
		sections = append(sections, rows)
	}
	for _, rows := range sections {
		for _, row := range rows {
			entry, ok := row.(object)
			if !ok || !isStr(get(entry, "project"), store.Project) {
				return true
			}
		}
	}
	for _, row := range sections[1] {
		if !isStr(get(row.(object), "scope"), store.Scope) {
			return true
		}
	}
	return false
}
