package lane

// The private refs a forwarded start's base bundle uses (#407): the coordinator's short-lived refs/loomatic/tmp/<token>
// and the target's refs/loomatic/bundles/<start nonce>. A start holds a lock of its ref (one flock-ed file per token,
// in this machine's admission directory) from before it makes the ref to after it removes it, so `lane prune` removes
// only the refs a start killed by a signal left (no live process holds their lock), never one a running start uses.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// refToken is the last part of a private ref this program makes: a random token or a start nonce (hex).
var refToken = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

// refLocksDir holds the private refs' locks, one file per token.
func refLocksDir() string { return filepath.Join(FlightsDir(), "refs") }

func refLockPath(token string) string { return filepath.Join(refLocksDir(), token+".lock") }

// lockRef opens and locks token's lock file (wait: until LockWaitS, else at once): its descriptor, busy when another
// process holds it (no wait). A file unlinked meanwhile by the holder that ended is opened again, so a lock is only
// ever held on the file its path names.
func lockRef(token string, wait bool) (int, bool, error) {
	if err := os.MkdirAll(refLocksDir(), 0o777); err != nil {
		return -1, false, err
	}
	path := refLockPath(token)
	deadline := time.Now().Add(seconds(LockWaitS()))
	for {
		fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o644)
		if err != nil {
			return -1, false, &os.PathError{Op: "open", Path: path, Err: err}
		}
		err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == syscall.EWOULDBLOCK {
			syscall.Close(fd)
			if !wait {
				return -1, true, nil
			}
			if !time.Now().Before(deadline) {
				return -1, false, fmt.Errorf("the lock of %s is busy after %s s", path, jsonvalue.FormatG(LockWaitS()))
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if err != nil {
			syscall.Close(fd)
			return -1, false, &os.PathError{Op: "flock", Path: path, Err: err}
		}
		var held, named syscall.Stat_t
		if syscall.Fstat(fd, &held) == nil && syscall.Stat(path, &named) == nil && held.Ino == named.Ino &&
			held.Dev == named.Dev {
			return fd, false, nil
		}
		syscall.Close(fd) // unlinked by its last holder meanwhile: take the file the path names now
	}
}

// unlockRef removes token's lock file and drops the lock (the file goes first, so nobody locks it after us).
func unlockRef(token string, fd int) {
	os.Remove(refLockPath(token))
	syscall.Close(fd)
}

// holdRefLock locks token's private ref for this start until the returned release (idempotent).
func holdRefLock(token string) (func(), error) {
	fd, _, err := lockRef(token, true)
	if err != nil {
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(func() { unlockRef(token, fd) }) }, nil
}

// refHeld is whether a live process holds token's lock (a dry run's look: nothing is created or taken).
func refHeld(token string) bool { return flightHeld(refLockPath(token)) }

// PrivateRef is one private ref a prune judged.
type PrivateRef struct {
	Ref, Commit, Reason string
	Removed, Failed     bool
}

// privateRefPrefixes are the private namespaces a prune sweeps.
var privateRefPrefixes = []string{BundleRefs, bundleTmpRefs}

// SweepPrivateRefs removes the private refs of repo that no running start holds (dryRun: only says which would go).
// Each is removed under its lock and only at the commit it was listed at (`update-ref -d <ref> <commit>`).
func SweepPrivateRefs(repo string, dryRun bool) ([]*PrivateRef, error) {
	listing, err := gitOK(repo, append([]string{"for-each-ref", "--format=%(objectname) %(refname)"},
		privateRefPrefixes...)...)
	if err != nil {
		return nil, err
	}
	var out []*PrivateRef
	for _, line := range splitLines(strings.TrimRight(listing, "\n")) {
		commit, ref, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		found := &PrivateRef{Ref: ref, Commit: commit}
		out = append(out, found)
		// Exactly <namespace><token>: a token has no "/", so a nested ref is never one lane makes.
		prefix := privatePrefixOf(ref)
		token, ok := strings.CutPrefix(ref, prefix)
		if prefix == "" || !ok || !refToken.MatchString(token) {
			found.Reason = "kept: not a name lane makes (remove it by hand: git update-ref -d " + ref + ")"
			continue
		}
		if dryRun {
			found.Reason = "would remove: no running start holds it"
			if refHeld(token) {
				found.Reason = "kept: a running start holds it"
			}
			continue
		}
		fd, busy, err := lockRef(token, false)
		if err != nil {
			found.Failed, found.Reason = true, "not removed: "+errText(err)
			continue
		}
		if busy {
			found.Reason = "kept: a running start holds it"
			continue
		}
		_, err = gitOK(repo, "update-ref", "-d", ref, commit)
		unlockRef(token, fd)
		if err != nil {
			found.Failed, found.Reason = true, "not removed: "+err.Error()
			continue
		}
		found.Removed, found.Reason = true, "removed: no running start held it"
	}
	return out, nil
}

// privatePrefixOf is the private namespace ref is in ("" for none).
func privatePrefixOf(ref string) string {
	for _, prefix := range privateRefPrefixes {
		if strings.HasPrefix(ref, prefix) {
			return prefix
		}
	}
	return ""
}

// pruneRepo is the clone whose private refs a prune sweeps: --repo PATH (it must be a Git checkout), else the current
// directory's clone, else none ("").
func pruneRepo(repo string, given bool) (string, error) {
	where := "."
	if given {
		where = repo
	}
	code, out, errOut, err := gitHere(where, "rev-parse", "--show-toplevel")
	if err != nil || code != 0 {
		if given {
			return "", Fail("%s is no Git checkout here (%s); nothing pruned", repo,
				runFailure(errOut, code, err))
		}
		return "", nil
	}
	return strings.TrimSpace(out), nil
}
