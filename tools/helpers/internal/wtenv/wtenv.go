// Package wtenv is wt-env (issue #411): it gives a Worktrunk worktree its project's development .env files from the
// primary checkout, byte for byte, and tells or archives what a worktree's files hold that the primary's do not. The
// selection, comparison and archive are internal/envfiles (shared with forge-task finish's cleanup guard). Values are
// never printed, logged or stored in state metadata: only key names and keyed digests (an archived copy, env-pending,
// is the worktree's own bytes).
package wtenv

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/envfiles"
	"github.com/whirmill/loomatic/tools/helpers/internal/py"
)

// Exit codes.
const (
	ExitFail    = 1 // a step failed or was refused
	ExitUsage   = 2
	ExitNewKeys = 3 // check: the worktree holds keys the primary checkout does not
)

const doc = "Development .env files for the current Worktrunk worktree, from the primary checkout.\n" +
	"\n" +
	"  wt-env hydrate [--dry-run]   copy the primary checkout's .env files here\n" +
	"  wt-env check [--json]        key names this worktree added or changed, template keys missing\n" +
	"  wt-env archive               keep this worktree's diverged .env files outside it\n" +
	"  wt-env pending [--json]      list the archived files, for the owner to apply by hand\n" +
	"\n" +
	"The files: the primary checkout's (the first entry of `git worktree list`)\n" +
	"gitignored, untracked, regular (never a symbolic link) .env, .env.* and *.env\n" +
	"files, never a template (a .example, .sample, .template, .tpl or .dist part:\n" +
	"read for its key names only) and never one naming staging or production\n" +
	"(prod, stag, any case). Files inside an ignored directory are not seen.\n" +
	"\n" +
	"hydrate copies them byte for byte, mode 0600, never over an existing file and\n" +
	"only where this worktree's Git ignores the path, never through a symbolic link\n" +
	"or into another repository's directory, under a per-worktree lock; it records\n" +
	"their key names and keyed digests (HMAC-SHA256 with this machine's key,\n" +
	"~/.local/state/loomatic/wt-env/digest.key) in ~/.local/state/loomatic/wt-env/snapshots.\n" +
	"lane start never hydrates: a coordinator runs `wt-env hydrate` in a lane's\n" +
	"worktree when its task needs the secrets.\n" +
	"\n" +
	"check compares this worktree's files with the primary's by key name: added,\n" +
	"changed and removed keys, files the primary lacks, and the keys of a template\n" +
	"(`<file>.example`) its file lacks.\n" +
	"\n" +
	"archive copies the files that differ from the primary's (0600, byte for byte)\n" +
	"to ~/.local/state/loomatic/env-pending/<org>/<repo>/<branch>/<path> with a\n" +
	"key-name record (wt-env-record.json); <org>, <repo> and <branch> are one\n" +
	"directory each, `/` written %2F (feat%2Fx, a GitLab group%2Fsub). An earlier\n" +
	"archive of a path is kept as <path>.replaced-<time> (then -1, -2, ...), never\n" +
	"overwritten. Staging and production files are never archived. A file that\n" +
	"cannot be read stops check, archive and forge-task finish.\n" +
	"forge-task finish refuses to remove a worktree whose diverged files are not\n" +
	"archived (--archive-env archives them, --discard-env drops them).\n" +
	"\n" +
	"Values are never printed, logged or stored in state metadata (snapshots,\n" +
	"records): only key names and keyed digests; an archived file is the\n" +
	"worktree's own bytes, mode 0600.\n" +
	"\n" +
	"Exit: 0 done, 1 a step failed or was refused, 2 usage, 3 (check) this worktree\n" +
	"holds keys the primary checkout does not.\n"

// Deps are the command's seams; the zero value is the real process.
type Deps struct {
	Environ        []string
	Dir            string // the working directory ("": the process's)
	Stdout, Stderr io.Writer
	Now            func() time.Time
}

func (d *Deps) fill() {
	if d.Environ == nil {
		d.Environ = os.Environ()
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if d.Now == nil {
		d.Now = time.Now
	}
}

type refusal struct{ message string }

func (r *refusal) Error() string { return r.message }

func refuse(format string, args ...any) error { return &refusal{fmt.Sprintf(format, args...)} }

type tool struct {
	deps Deps
	home string
}

func (t *tool) say(format string, args ...any) {
	fmt.Fprintf(t.deps.Stdout, "wt-env: "+format+"\n", args...)
}

// git runs git (found on the environment's PATH) with the environment.
func (t *tool) git(dir string, args ...string) (string, int, error) {
	return t.gitInput(dir, "", args...)
}

// gitInput is git with stdin.
func (t *tool) gitInput(dir, stdin string, args ...string) (string, int, error) {
	found := py.Which("git", t.deps.Environ)
	if found == "" {
		return "", 0, errors.New("git is not on PATH")
	}
	command := exec.Command(found, args...)
	command.Args[0] = "git"
	command.Dir, command.Env = dir, t.deps.Environ
	command.Stdin = strings.NewReader(stdin)
	var stdout bytes.Buffer
	command.Stdout = &stdout
	err := command.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.String(), exit.ExitCode(), nil
	}
	if err != nil {
		return "", 0, err
	}
	return stdout.String(), 0, nil
}

func (t *tool) locate() (*envfiles.Repo, error) {
	dir := t.deps.Dir
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return nil, err
		}
	}
	return envfiles.Locate(t.git, dir)
}

func (t *tool) worktree() (*envfiles.Repo, error) {
	repo, err := t.locate()
	if err != nil {
		return nil, err
	}
	if repo.IsPrimary() {
		return nil, refuse("%s is the primary checkout, the source of the files: run wt-env in a worktree", repo.Worktree)
	}
	return repo, nil
}

// ignored are the paths this worktree's Git ignores (a tracked path is never reported ignored).
func (t *tool) ignored(root string, paths []string) (map[string]bool, error) {
	found := map[string]bool{}
	if len(paths) == 0 {
		return found, nil
	}
	stdout, code, err := t.gitInput(root, strings.Join(paths, "\x00")+"\x00", "check-ignore", "-z", "--stdin")
	if err != nil {
		return nil, err
	}
	if code != 0 && code != 1 { // 1: none ignored; a signal's -1 or git's 128 is a failure
		return nil, fmt.Errorf("git check-ignore failed in %s (exit %d)", root, code)
	}
	for _, entry := range strings.Split(stdout, "\x00") {
		if entry != "" {
			found[entry] = true
		}
	}
	return found, nil
}

func (t *tool) hydrate(dryRun bool) error {
	repo, err := t.worktree()
	if err != nil {
		return err
	}
	if !dryRun {
		unlock, err := envfiles.Lock(t.home, repo.Worktree)
		if err != nil {
			return err
		}
		defer unlock()
	}
	files, err := envfiles.Candidates(t.git, repo.Primary)
	if err != nil {
		return err
	}
	var wanted []envfiles.File
	for _, file := range files {
		if file.Name.Restricted {
			t.say("not copying %s: it names staging or production", file.Path)
			continue
		}
		wanted = append(wanted, file)
	}
	if len(wanted) == 0 {
		t.say("nothing to copy from %s", repo.Primary)
		return nil
	}
	// Every write is confined to the worktree and every read to the primary checkout, never through a symbolic link;
	// a path is checked before Git is asked whether it ignores it (git refuses a path beyond a symbolic link).
	root, err := os.OpenRoot(repo.Worktree)
	if err != nil {
		return err
	}
	defer root.Close()
	var open []envfiles.File
	for _, file := range wanted {
		if why, err := target(root, file.Path); err != nil {
			return err
		} else if why != "" {
			t.say("not copying %s: %s", file.Path, why)
			continue
		}
		if _, err := root.Lstat(filepath.FromSlash(file.Path)); err == nil {
			t.say("kept %s: it exists here (never overwritten)", file.Path)
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		open = append(open, file)
	}
	paths := make([]string, len(open))
	for index, file := range open {
		paths[index] = file.Path
	}
	ignored, err := t.ignored(repo.Worktree, paths)
	if err != nil {
		return err
	}
	var key []byte
	if !dryRun {
		if key, err = envfiles.MachineKey(t.home); err != nil {
			return err
		}
	}
	var copied []envfiles.SnapshotFile
	for _, file := range open {
		if !ignored[file.Path] {
			t.say("not copying %s: this worktree's Git does not ignore it", file.Path)
			continue
		}
		data, ok, err := envfiles.ReadFile(repo.Primary, file.Path)
		if err != nil {
			return err
		}
		if !ok {
			t.say("not copying %s: it is no longer a regular file of the primary checkout", file.Path)
			continue
		}
		keys := envfiles.Keys(data)
		if dryRun {
			t.say("would copy %s (%d keys)", file.Path, len(keys))
			continue
		}
		done, err := envfiles.Place(root, file.Path, data)
		if err != nil {
			return err
		}
		if !done {
			t.say("kept %s: it appeared here meanwhile (never overwritten)", file.Path)
			continue
		}
		if keys == nil {
			keys = []string{}
		}
		copied = append(copied, envfiles.SnapshotFile{Path: file.Path, Digest: envfiles.Digest(key, data), Keys: keys})
		t.say("copied %s (%d keys)", file.Path, len(keys))
	}
	if len(copied) > 0 {
		return envfiles.WriteSnapshot(t.home, repo, copied, t.deps.Now())
	}
	return nil
}

// target is why rel cannot be written in the worktree root ("" when it can): its directory must be a real one,
// reached through real directories only (never a symbolic link), and none of them another repository (a `.git`).
func target(root *os.Root, rel string) (string, error) {
	dir := path.Dir(rel)
	real, err := envfiles.RealDir(root, dir)
	if err != nil {
		return "", err
	}
	if !real {
		return "its directory is absent here or reached through a symbolic link", nil
	}
	for ancestor := dir; ancestor != "."; ancestor = path.Dir(ancestor) {
		_, err := root.Lstat(filepath.FromSlash(path.Join(ancestor, ".git")))
		if err == nil {
			return "its directory " + ancestor + " is another Git repository", nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}

func joinOr(items []string, none string) string {
	if len(items) == 0 {
		return none
	}
	return strings.Join(items, ", ")
}

func describe(file envfiles.Diff) string {
	var parts []string
	switch file.State {
	case envfiles.Same:
		return file.Path + ": same as the primary checkout"
	case envfiles.Added:
		parts = append(parts, "not in the primary checkout; keys: "+joinOr(file.Keys, "none"))
	default:
		parts = append(parts, "differs from the primary checkout")
		if len(file.Added) > 0 {
			parts = append(parts, "added keys: "+strings.Join(file.Added, ", "))
		}
		if len(file.Changed) > 0 {
			parts = append(parts, "changed keys: "+strings.Join(file.Changed, ", "))
		}
		if len(file.Removed) > 0 {
			parts = append(parts, "removed keys: "+strings.Join(file.Removed, ", "))
		}
	}
	switch {
	case file.Archived:
		parts = append(parts, "archived")
	case file.Restricted:
		parts = append(parts, "staging or production: never archived")
	default:
		parts = append(parts, "not archived")
	}
	return file.Path + ": " + strings.Join(parts, "; ")
}

func (t *tool) check(asJSON bool) (int, error) {
	repo, err := t.locate()
	if err != nil {
		return 0, err
	}
	if repo.IsPrimary() {
		return 0, refuse("%s is the primary checkout, the reference: run wt-env check in a worktree", repo.Worktree)
	}
	report, err := envfiles.Compare(t.git, repo, t.home)
	if err != nil {
		return 0, err
	}
	code := 0
	if report.NewKeys() {
		code = ExitNewKeys
	}
	if asJSON {
		return code, t.printJSON(map[string]any{"worktree": repo.Worktree, "primary": repo.Primary,
			"files": report.Files, "templates": report.Templates, "new_keys": report.NewKeys()})
	}
	if len(report.Files) == 0 && len(report.Templates) == 0 {
		t.say("no .env files here")
	}
	for _, file := range report.Files {
		t.say("%s", describe(file))
	}
	for _, gap := range report.Templates {
		if gap.Present {
			t.say("%s lacks keys of %s: %s", gap.File, gap.Template, strings.Join(gap.Missing, ", "))
		} else {
			t.say("%s is absent; %s lists keys: %s", gap.File, gap.Template, strings.Join(gap.Missing, ", "))
		}
	}
	if code != 0 {
		t.say("this worktree holds keys the primary checkout does not")
	}
	return code, nil
}

func (t *tool) printJSON(value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = t.deps.Stdout.Write(append(data, '\n'))
	return err
}

func (t *tool) archive() error {
	repo, err := t.worktree()
	if err != nil {
		return err
	}
	unlock, err := envfiles.Lock(t.home, repo.Worktree)
	if err != nil {
		return err
	}
	defer unlock()
	report, err := envfiles.Compare(t.git, repo, t.home)
	if err != nil {
		return err
	}
	if len(report.Unarchived()) == 0 {
		t.say("nothing to archive: no .env file here differs from the primary checkout's, or each is archived")
		return nil
	}
	archived, skipped, dir, err := envfiles.Archive(t.home, repo, report, t.deps.Now())
	if err != nil {
		return err
	}
	for _, file := range archived {
		t.say("archived %s to %s", file.Path, filepath.Join(dir, filepath.FromSlash(file.Path)))
	}
	if len(skipped) > 0 {
		paths := make([]string, len(skipped))
		for index, file := range skipped {
			paths[index] = file.Path
		}
		return refuse("not archived (staging or production): %s; keep or remove them by hand", strings.Join(paths, ", "))
	}
	return nil
}

func (t *tool) pending(asJSON bool) error {
	records, err := envfiles.PendingRecords(t.home)
	if err != nil {
		return err
	}
	if asJSON {
		type entry struct {
			*envfiles.Record
			Dir string `json:"dir"`
		}
		rows := []entry{}
		for _, record := range records {
			rows = append(rows, entry{record, record.Dir})
		}
		return t.printJSON(map[string]any{"pending": rows})
	}
	if len(records) == 0 {
		t.say("no archived .env files")
		return nil
	}
	for _, record := range records {
		for _, file := range record.Files {
			detail := []string{file.State, file.Archived}
			if len(file.Added) > 0 {
				detail = append(detail, "added keys: "+strings.Join(file.Added, ", "))
			}
			if len(file.Changed) > 0 {
				detail = append(detail, "changed keys: "+strings.Join(file.Changed, ", "))
			}
			fmt.Fprintf(t.deps.Stdout, "%s/%s %s: %s (%s) at %s\n", record.Org, record.Repo, record.Branch, file.Path,
				strings.Join(detail, "; "), filepath.Join(record.Dir, filepath.FromSlash(file.Path)))
		}
	}
	return nil
}

// Main runs wt-env with argv (without the program name).
func Main(argv []string, deps Deps) int {
	deps.fill()
	description, epilog, _ := strings.Cut(doc, "\n\n")
	parser := cli.New("wt-env", description)
	parser.RawDescription, parser.Epilog = true, epilog
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	var dryRun, checkJSON, pendingJSON bool
	hydrate := parser.Command("hydrate", "copy the primary checkout's .env files into this worktree")
	hydrate.Flag(&dryRun, "print what would be copied; change nothing", "--dry-run")
	check := parser.Command("check", "key names this worktree added or changed; template keys missing")
	check.Flag(&checkJSON, "print the report as JSON", "--json")
	parser.Command("archive", "keep this worktree's diverged .env files outside it")
	pending := parser.Command("pending", "list the archived .env files")
	pending.Flag(&pendingJSON, "print the list as JSON", "--json")
	if status, ok := parser.Run(argv); !ok {
		if status != 0 {
			return ExitUsage
		}
		return 0
	}
	home, _ := py.Getenv(deps.Environ, "HOME")
	if home == "" {
		fmt.Fprintln(deps.Stderr, "wt-env: HOME is not set")
		return ExitFail
	}
	t := &tool{deps: deps, home: home}
	code := 0
	var err error
	switch parser.Chosen().Name() {
	case "hydrate":
		err = t.hydrate(dryRun)
	case "check":
		code, err = t.check(checkJSON)
	case "archive":
		err = t.archive()
	case "pending":
		err = t.pending(pendingJSON)
	}
	if err != nil {
		fmt.Fprintln(deps.Stderr, "wt-env: "+err.Error())
		return ExitFail
	}
	return code
}
