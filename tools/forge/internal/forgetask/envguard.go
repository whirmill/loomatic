package forgetask

// finish's .env guard (#411): a worktree whose development .env files differ from the primary checkout's is never
// removed until they are archived (--archive-env, or `wt-env archive` there) or explicitly discarded (--discard-env).
// It reads the files through internal/envfiles, shared with wt-env; only key names reach a message.

import (
	"fmt"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/envfiles"
)

// envGit is envfiles' git seam over this run's commands (its environment and PATH).
func (a *app) envGit(dir string, args ...string) (string, int, error) {
	out, err := a.run(dir, false, append([]string{"git"}, args...)...)
	if err != nil {
		return "", 0, err
	}
	return out.stdout, out.code, nil
}

// envLocate finds the worktree's repository and the home (its state); a nil repo when path is the primary checkout.
func (a *app) envLocate(path string) (*envfiles.Repo, string, error) {
	home := a.getenv("HOME")
	if home == "" {
		return nil, "", stopf("HOME is not set: cannot tell whether the .env files of %s are archived; the "+
			"worktree was kept", path)
	}
	repo, err := envfiles.Locate(a.envGit, path)
	if err != nil {
		return nil, "", envStop(path, err)
	}
	if repo.IsPrimary() {
		return nil, home, nil
	}
	return repo, home, nil
}

func envStop(path string, err error) error {
	return stopf("cannot compare the .env files of %s with the primary checkout's (%s); the worktree was kept", path,
		err)
}

// envReport reads the worktree's .env files against the primary checkout's (an empty report for the primary
// checkout itself).
func (a *app) envReport(path string) (*envfiles.Repo, *envfiles.Report, string, error) {
	repo, home, err := a.envLocate(path)
	if err != nil || repo == nil {
		return repo, &envfiles.Report{}, home, err
	}
	report, err := envfiles.Compare(a.envGit, repo, home)
	if err != nil {
		return nil, nil, "", envStop(path, err)
	}
	return repo, report, home, nil
}

func envDescribe(files []envfiles.Diff) string {
	parts := make([]string, len(files))
	for index, file := range files {
		detail := []string{file.State}
		if len(file.Added) > 0 {
			detail = append(detail, "added keys "+strings.Join(file.Added, " "))
		}
		if len(file.Changed) > 0 {
			detail = append(detail, "changed keys "+strings.Join(file.Changed, " "))
		}
		if file.Restricted {
			detail = append(detail, "staging or production, never archived")
		}
		parts[index] = file.Path + " (" + strings.Join(detail, "; ") + ")"
	}
	return strings.Join(parts, ", ")
}

func envPaths(files []envfiles.Diff) string {
	paths := make([]string, len(files))
	for index, file := range files {
		paths[index] = file.Path
	}
	return strings.Join(paths, ", ")
}

// envPreflight stops before the merge when the worktree removal would later stop on its .env files: unarchived
// diverged files without --archive-env or --discard-env, or staging/production ones that --archive-env cannot keep.
func (a *app) envPreflight(path string, args *Args) error {
	if path == "" || args.DiscardEnv {
		return nil
	}
	repo, report, _, err := a.envReport(path)
	if err != nil {
		return err
	}
	return envRefusal(path, repo, report.Unarchived(), args.ArchiveEnv)
}

func envRefusal(path string, repo *envfiles.Repo, left []envfiles.Diff, archive bool) error {
	var restricted []envfiles.Diff
	for _, file := range left {
		if file.Restricted {
			restricted = append(restricted, file)
		}
	}
	switch {
	case len(left) == 0:
		return nil
	case !archive:
		return stopf("the worktree %s holds .env files that differ from the primary checkout %s and are not archived: "+
			"%s; the worktree was kept: rerun finish with --archive-env (copies them to ~/.local/state/loomatic/"+
			"env-pending) or --discard-env (drops them with the worktree), or run `wt-env archive` there",
			path, repo.Primary, envDescribe(left))
	case len(restricted) > 0:
		return stopf("the worktree %s holds staging or production .env files that differ from the primary checkout "+
			"%s: %s; they are never archived: move them out by hand or rerun finish with --discard-env; the worktree "+
			"was kept", path, repo.Primary, envDescribe(restricted))
	}
	return nil
}

// envGuard runs right before the worktree's removal, under the worktree's wt-env lock (taken before the comparison,
// so nothing changes or is archived meanwhile): nothing when no diverged file is unarchived; with --discard-env it
// names what is dropped; with --archive-env it archives; otherwise it stops.
func (a *app) envGuard(path string) ([]string, error) {
	repo, home, err := a.envLocate(path)
	if err != nil {
		if a.discardEnv {
			return nil, nil // nothing to name; --discard-env never blocks the removal
		}
		return nil, err
	}
	if repo == nil {
		return nil, nil
	}
	unlock, err := envfiles.Lock(home, repo.Worktree)
	if err != nil {
		if a.discardEnv {
			return nil, nil
		}
		return nil, stopf("cannot take the wt-env lock of %s (%s); the worktree was kept", path, err)
	}
	defer unlock()
	report, err := envfiles.Compare(a.envGit, repo, home)
	if a.discardEnv {
		if err != nil || len(report.Unarchived()) == 0 {
			return nil, nil
		}
		return []string{"Env      discarded with the worktree (--discard-env): " + envPaths(report.Unarchived())}, nil
	}
	if err != nil {
		return nil, envStop(path, err)
	}
	left := report.Unarchived()
	if err := envRefusal(path, repo, left, a.archiveEnv); err != nil || len(left) == 0 {
		return nil, err
	}
	archived, skipped, dir, err := envfiles.Archive(home, repo, report, time.Now())
	if err != nil {
		return nil, stopf("archiving the .env files of %s failed (%s); the worktree was kept", path, err)
	}
	if len(skipped) > 0 {
		return nil, envRefusal(path, repo, skipped, true)
	}
	if len(archived) == 0 {
		return nil, nil
	}
	paths := make([]string, len(archived))
	for index, file := range archived {
		paths[index] = file.Path
	}
	return []string{fmt.Sprintf("Env      archived %s to %s (wt-env pending lists them)", strings.Join(paths, ", "),
		dir)}, nil
}
