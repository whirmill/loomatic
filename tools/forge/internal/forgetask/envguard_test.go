package forgetask

// finish's .env guard (#411, delivery 1): the fixture's feat/x worktree with gitignored .env files (the repository's
// info/exclude, shared by its worktrees) against the primary checkout's; the real internal/envfiles, no fake.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/envfiles"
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

// archiveDir is where the fixture's feat/x archive lands: <org>/<repo> from origin's path.
func (f *fixture) archiveDir() string {
	org, name := envfiles.OriginName(f.origin)
	return filepath.Join(f.base, ".local/state/loomatic/env-pending", org, name, "feat", "x")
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
