package forgetask

// finish's .env guard (#411, delivery 1): the fixture's feat/x worktree with gitignored .env files (the repository's
// info/exclude, shared by its worktrees) against the primary checkout's; the real internal/envfiles, no fake.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/envfiles"
	"github.com/whirmill/loomatic/tests/gokit"
)

const envSentinel = "s3ntinel-forge-VALUE"

// envFixture ignores env files in the repository and gives the primary checkout a .env; the feature worktree's .env
// is that one's bytes plus extra.
func envFixture(t *testing.T, extra string) *fixture {
	t.Helper()
	f := newFixture(t)
	commonDir := f.git(f.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	f.write(filepath.Join(commonDir, "info", "exclude"), ".env\n.env.*\n")
	primary := "DATABASE_URL=postgres://dev\nAPI_TOKEN=" + envSentinel + "\n"
	f.write(filepath.Join(f.main, ".env"), primary)
	f.write(filepath.Join(f.feat, ".env"), primary+extra)
	return f
}

// archiveDir is where the fixture's feat/x archive lands: <org>/<repo> from origin's path, the branch one directory.
func (f *fixture) archiveDir() string {
	org, name := envfiles.OriginName(f.origin)
	return filepath.Join(f.base, ".local/state/loomatic/env-pending", org, name, "feat%2Fx")
}

func TestFinishKeepsAWorktreeWithUnarchivedDivergedEnvBeforeMerging(t *testing.T) {
	f := envFixture(t, "NEW_KEY="+envSentinel+"\n")
	result := f.finish()
	code(t, result, 1)
	contains(t, result.stderr, "the worktree "+f.feat+" holds .env files that differ from the primary checkout "+f.main+
		" and are not archived: .env (changed; added keys NEW_KEY)")
	contains(t, result.stderr, "--archive-env")
	notContains(t, result.stderr+result.stdout, envSentinel)
	truth(t, !f.called("pr", "merge"), "stopped before the merge")
	truth(t, f.exists(filepath.Join(f.feat, ".env")))
}

func TestFinishArchiveEnvArchivesThenRemovesTheWorktree(t *testing.T) {
	f := envFixture(t, "NEW_KEY="+envSentinel+"\n")
	want := f.read(filepath.Join(f.feat, ".env"))
	result := f.finish("--archive-env")
	code(t, result, 0)
	truth(t, !f.exists(f.feat))
	archived := filepath.Join(f.archiveDir(), ".env")
	equal(t, f.read(archived), want)
	info, err := os.Stat(archived)
	must(t, err)
	equal(t, info.Mode().Perm(), os.FileMode(0o600))
	contains(t, result.stdout, "Env      archived .env to "+f.archiveDir())
	notContains(t, result.stdout+result.stderr, envSentinel)
	record := f.read(filepath.Join(f.archiveDir(), envfiles.RecordName))
	contains(t, record, `"NEW_KEY"`)
	notContains(t, record, envSentinel)
}

func TestFinishDiscardEnvRemovesTheWorktreeAndSaysSo(t *testing.T) {
	f := envFixture(t, "NEW_KEY=x\n")
	result := f.finish("--discard-env")
	code(t, result, 0)
	truth(t, !f.exists(f.feat))
	contains(t, result.stdout, "Env      discarded with the worktree (--discard-env): .env")
	truth(t, !f.exists(f.archiveDir()))
}

func TestFinishRemovesAWorktreeWhoseEnvIsThePrimarysOrArchived(t *testing.T) {
	f := envFixture(t, "")
	result := f.finish()
	code(t, result, 0)
	truth(t, !f.exists(f.feat))
	notContains(t, result.stdout, "Env ")

	// Archived beforehand (wt-env archive): no flag needed.
	g := envFixture(t, "NEW_KEY=x\n")
	repo, err := envfiles.Locate(g.app().envGit, g.feat)
	must(t, err)
	report, err := envfiles.Compare(g.app().envGit, repo, g.base)
	must(t, err)
	_, _, _, err = envfiles.Archive(g.base, repo, report, time.Date(2026, 12, 22, 15, 40, 3, 0, time.UTC))
	must(t, err)
	result = g.finish()
	code(t, result, 0)
	truth(t, !g.exists(g.feat))
}

func TestFinishArchiveEnvStillStopsOnAProductionFile(t *testing.T) {
	f := envFixture(t, "")
	f.write(filepath.Join(f.feat, ".env.production"), "PROD_TOKEN="+envSentinel+"\n")
	result := f.finish("--archive-env")
	code(t, result, 1)
	contains(t, result.stderr, "staging or production .env files that differ from the primary checkout")
	contains(t, result.stderr, ".env.production (added; added keys PROD_TOKEN; staging or production, never archived)")
	notContains(t, result.stderr, envSentinel)
	truth(t, !f.called("pr", "merge"))
	truth(t, f.exists(f.feat))
}

func TestFinishEnvFlagsAreExclusive(t *testing.T) {
	f := newFixture(t)
	result := f.finish("--archive-env", "--discard-env")
	code(t, result, 2)
	truth(t, strings.Contains(result.stderr, "not allowed with argument"), result.stderr)
}

// guardApp is a run of the fixture for envGuard itself (finish's second checkpoint, right before the removal), with
// its flags and environment.
func (f *fixture) guardApp(archive bool, environ []string) *app {
	a := newApp(Deps{Environ: environ, Dir: f.feat, Stdout: os.Stdout, Stderr: os.Stderr, Sleep: func(time.Duration) {}})
	a.settings()
	a.archiveEnv = archive
	return a
}

// Review finding 9: the second checkpoint refuses by itself (a divergence after the preflight) and keeps the worktree.
func TestEnvGuardRefusesUnarchivedDivergedFilesRightBeforeTheRemoval(t *testing.T) {
	f := envFixture(t, "NEW_KEY="+envSentinel+"\n")
	lines, err := f.guardApp(false, f.env).envGuard(f.feat)
	truth(t, err != nil && lines == nil, "the guard let the removal go on")
	contains(t, err.Error(), "holds .env files that differ from the primary checkout "+f.main+" and are not archived: "+
		".env (changed; added keys NEW_KEY)")
	notContains(t, err.Error(), envSentinel)
	truth(t, f.exists(filepath.Join(f.feat, ".env")))
	truth(t, !f.exists(f.archiveDir()))
}

// Review finding 5: the guard takes the wt-env lock before it compares: a change made while another process held the
// lock is what it archives, never the bytes read before.
func TestEnvGuardComparesUnderTheWtEnvLock(t *testing.T) {
	f := envFixture(t, "NEW_KEY=before\n")
	unlock, err := envfiles.Lock(f.base, f.feat)
	must(t, err)
	done := make(chan []string, 1)
	failed := make(chan error, 1)
	go func() {
		lines, err := f.guardApp(true, f.env).envGuard(f.feat)
		failed <- err
		done <- lines
	}()
	time.Sleep(500 * time.Millisecond) // the guard runs up to the lock meanwhile
	after := "DATABASE_URL=postgres://dev\nAPI_TOKEN=" + envSentinel + "\nNEW_KEY=after\n"
	f.write(filepath.Join(f.feat, ".env"), after)
	unlock()
	must(t, <-failed)
	lines := <-done
	equal(t, f.read(filepath.Join(f.archiveDir(), ".env")), after)
	truth(t, len(lines) == 1 && strings.HasPrefix(lines[0], "Env      archived .env to "), lines)
}

// Review finding 5: when another process archived the files while the guard waited for the lock, it archives nothing
// and prints no archived line.
func TestEnvGuardPrintsNoArchivedLineWhenNothingIsLeft(t *testing.T) {
	f := envFixture(t, "NEW_KEY=x\n")
	unlock, err := envfiles.Lock(f.base, f.feat)
	must(t, err)
	done := make(chan []string, 1)
	failed := make(chan error, 1)
	go func() {
		lines, err := f.guardApp(true, f.env).envGuard(f.feat)
		failed <- err
		done <- lines
	}()
	time.Sleep(500 * time.Millisecond)
	a := f.app()
	repo, err := envfiles.Locate(a.envGit, f.feat)
	must(t, err)
	report, err := envfiles.Compare(a.envGit, repo, f.base)
	must(t, err)
	_, _, _, err = envfiles.Archive(f.base, repo, report, time.Now())
	must(t, err)
	unlock()
	must(t, <-failed)
	lines := <-done
	truth(t, !slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "archived") }), lines)
}

// Review finding 4: an unreadable diverged .env file stops finish before the merge; the worktree is kept.
func TestFinishKeepsAWorktreeWithAnUnreadableEnvFile(t *testing.T) {
	f := envFixture(t, "")
	unreadable := filepath.Join(f.feat, ".env.local")
	f.write(unreadable, "LOCAL="+envSentinel+"\n")
	must(t, os.Chmod(unreadable, 0o000))
	defer os.Chmod(unreadable, 0o600)
	result := f.finish("--archive-env")
	code(t, result, 1)
	contains(t, result.stderr, "cannot compare the .env files of "+f.feat)
	contains(t, result.stderr, "cannot read .env.local in the worktree")
	truth(t, !f.called("pr", "merge"))
	truth(t, f.exists(unreadable))
	// The second checkpoint stops on it too.
	_, err := f.guardApp(true, f.env).envGuard(f.feat)
	truth(t, err != nil && strings.Contains(err.Error(), "the worktree was kept"), err)
}

// Review finding 9: no HOME, or a git that fails, stops the guard (the worktree is kept), never lets it remove.
func TestEnvGuardFailsClosedWithoutHomeOrGit(t *testing.T) {
	f := envFixture(t, "NEW_KEY=x\n")
	var withoutHome []string
	for _, entry := range f.env {
		if !strings.HasPrefix(entry, "HOME=") {
			withoutHome = append(withoutHome, entry)
		}
	}
	for _, archive := range []bool{false, true} {
		_, err := f.guardApp(archive, withoutHome).envGuard(f.feat)
		truth(t, err != nil && strings.Contains(err.Error(), "HOME is not set: cannot tell whether the .env files of "+
			f.feat+" are archived; the worktree was kept"), err)
		err = f.guardApp(archive, withoutHome).envPreflight(f.feat, &Args{ArchiveEnv: archive})
		truth(t, err != nil && strings.Contains(err.Error(), "HOME is not set: cannot tell whether"), err)
	}
	broken := filepath.Join(f.base, "broken-bin")
	f.write(filepath.Join(broken, "git"), "#!/bin/sh\nexit 128\n")
	must(t, os.Chmod(filepath.Join(broken, "git"), 0o755))
	failing := gokit.With(f.env, "PATH="+broken+string(os.PathListSeparator)+gokit.SystemPath())
	for _, archive := range []bool{false, true} {
		_, err := f.guardApp(archive, failing).envGuard(f.feat)
		truth(t, err != nil && strings.Contains(err.Error(), "the worktree was kept"), err)
		err = f.guardApp(archive, failing).envPreflight(f.feat, &Args{ArchiveEnv: archive})
		truth(t, err != nil && strings.Contains(err.Error(), "the worktree was kept"), err)
	}
	truth(t, f.exists(filepath.Join(f.feat, ".env")))
}

// Review finding 9: the promotion PR (develop -> main) keeps its develop worktree, so its .env files never stop it.
func TestFinishPromotionPRIsExemptFromTheEnvGuard(t *testing.T) {
	f := envFixture(t, "")
	f.config("develop = \"develop\"\n", false, "")
	dev := f.promotionPR()
	f.write(filepath.Join(dev, ".env"), "DATABASE_URL=postgres://dev\nDEV_ONLY="+envSentinel+"\n")
	result := f.finish()
	code(t, result, 0)
	truth(t, f.exists(dev), "the develop worktree is kept")
	equal(t, f.read(filepath.Join(dev, ".env")), "DATABASE_URL=postgres://dev\nDEV_ONLY="+envSentinel+"\n")
	notContains(t, result.stdout+result.stderr, ".env")
	notContains(t, result.stdout+result.stderr, envSentinel)
}
