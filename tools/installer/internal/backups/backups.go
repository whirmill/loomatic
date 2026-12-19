// Package backups is where the installer moves conflicting files aside, and how many runs of them it keeps (the
// Python's bootstrap_backups.py). Each run backs up under ~/.local/state/loomatic/backups/<YYYYmmdd-HHMMSS>[-<label>]/,
// the layout beneath it mirroring the home; after a successful run only the KeepRuns most recent run directories
// stay. Retention removes nothing but real run directories directly under the root, never follows a symlink, and
// leaves the root alone when it is itself a symlink.
package backups

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	Root     = paths.State + "/" + paths.Backups
	KeepRuns = 10
)

// BackupRoot is the home's backup root.
func BackupRoot(home string) string { return filepath.Join(home, Root) }

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// RunBackupDir is this run's directory (not created): a timestamp, an optional label, and a counter on a clash.
func RunBackupDir(home string, now time.Time, label string) (string, error) {
	root := BackupRoot(home)
	name := now.Format("20060102-150405")
	if label != "" {
		name += "-" + label
	}
	if !paths.RunName.MatchString(name) {
		return "", fmt.Errorf("invalid backup label: %s", py.ReprString(label))
	}
	candidate, counter := filepath.Join(root, name), 1
	for lexists(candidate) {
		counter++
		candidate = filepath.Join(root, fmt.Sprintf("%s-%d", name, counter))
	}
	return candidate, nil
}

// RunDirectories is the run directories under root, oldest first: real directories with a run name.
func RunDirectories(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var runs []string
	for _, entry := range entries {
		if paths.RunName.MatchString(entry.Name()) && entry.IsDir() {
			runs = append(runs, filepath.Join(root, entry.Name()))
		}
	}
	sort.Slice(runs, func(i, j int) bool { return filepath.Base(runs[i]) < filepath.Base(runs[j]) })
	return runs
}

func strerror(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		text := errno.Error()
		return strings.ToUpper(text[:1]) + text[1:]
	}
	return err.Error()
}

// Prune removes all but the keep most recent run directories (never current); the names removed (or that would be).
func Prune(home string, keep int, current string, dryRun bool, log func(string)) []string {
	root := BackupRoot(home)
	info, err := os.Lstat(root)
	if err != nil {
		return nil
	}
	if !info.IsDir() {
		log(fmt.Sprintf("WARNING: %s is not a real directory (a symlink?); old backups are not pruned", root))
		return nil
	}
	runs := RunDirectories(root)
	var doomed []string
	for _, path := range runs[:max(len(runs)-keep, 0)] {
		if path != current {
			doomed = append(doomed, path)
		}
	}
	var removed, failed []string
	for _, path := range doomed {
		name := filepath.Base(path)
		if dryRun {
			removed = append(removed, name)
			continue
		}
		// Re-check right before removing: a real directory still, never a link to elsewhere.
		info, err := os.Lstat(path)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s (%s)", name, strerror(err)))
			continue
		}
		if !info.IsDir() {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			failed = append(failed, fmt.Sprintf("%s (%s)", name, strerror(err)))
			continue
		}
		removed = append(removed, name)
	}
	if len(removed) > 0 {
		verb := "Removed"
		if dryRun {
			verb = "Would remove"
		}
		log(fmt.Sprintf("%s %d old backup run(s) from %s, keeping the %d most recent: %s", verb, len(removed), root,
			keep, strings.Join(removed, ", ")))
	}
	if len(failed) > 0 {
		log(fmt.Sprintf("WARNING: could not remove old backup run(s) from %s: %s", root, strings.Join(failed, ", ")))
	}
	return removed
}
