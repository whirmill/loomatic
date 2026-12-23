package lane

// The archive of closed lanes, and `lane prune` (pruning.py).

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	ArchiveName = ".archive"
	Removing    = ".removing-"
	goneMark    = "gone"
)

// ArchiveDir is <state dir>/.archive.
func ArchiveDir() string { return filepath.Join(StateDir(), ArchiveName) }

// errNotDirectory is NotADirectoryError: the archive is no real directory (a link is never followed).
type errNotDirectory struct{ Path string }

// notDirectoryReason is the error's strerror.
const notDirectoryReason = "the archive is no real directory: a link is never followed"

func (e *errNotDirectory) Error() string {
	return fmt.Sprintf("[Errno 20] %s: %s", notDirectoryReason, shared.Quote1(e.Path))
}

// realDirectory is whether path is a real directory (false when missing); errNotDirectory for anything else.
func realDirectory(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, &errNotDirectory{path}
	}
	return true, nil
}

var unsafeToken = regexp.MustCompile(`[^A-Za-z0-9_]`)

// tokenOf is the archive name's suffix: the start's generation, else the time of the close.
func tokenOf(generation any) string {
	token := ""
	if text, ok := generation.(string); ok {
		token = cut(unsafeToken.ReplaceAllString(text, "_"), 64)
	}
	return orDefault(token, time.Now().Format("20060102150405"))
}

// ArchiveLane moves the lane's directory to the archive (the caller holds the records lock).
func ArchiveLane(lane string, generation any) error {
	source := LaneDir(lane)
	info, err := os.Lstat(source)
	if err != nil || !info.IsDir() {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	folder := ArchiveDir()
	real, err := realDirectory(folder)
	if err != nil {
		return err
	}
	if !real {
		if err := os.Mkdir(folder, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if _, err := realDirectory(folder); err != nil {
			return err
		}
	}
	base := filepath.Base(source) + "-" + tokenOf(generation)
	target, count := filepath.Join(folder, base), 1
	for lexists(target) {
		count++
		target = filepath.Join(folder, fmt.Sprintf("%s.%d", base, count))
	}
	now := time.Now()
	if err := os.Chtimes(source, now, now); err != nil {
		return err
	}
	if err := archiveRename(source, target); err != nil {
		return err
	}
	ArchivedDirs[source] = target
	return nil
}

// Moved is where path, a file in a lane directory this call archived, is now.
func Moved(path string) string {
	for source, target := range ArchivedDirs {
		if relative, ok := relativeTo(path, source); ok {
			return filepath.Join(target, relative)
		}
	}
	return path
}

// ArchiveEntry is one entry of the archive, as prune judges it.
type ArchiveEntry struct {
	Name     string
	Path     string
	Archived float64
	Prunable bool
	Reason   string
}

// laneOf is the lane an archive's name is of.
func laneOf(name string) string {
	if index := strings.LastIndex(name, "-"); index >= 0 {
		return name[:index]
	}
	return ""
}

// ArchiveEntries is every entry of the archive, oldest first; an errNotDirectory when it is no real directory.
func ArchiveEntries() ([]*ArchiveEntry, error) {
	real, err := realDirectory(ArchiveDir())
	if err != nil {
		var notDir *errNotDirectory
		if errors.As(err, &notDir) {
			return nil, err
		}
		return nil, nil
	}
	if !real {
		return nil, nil
	}
	listing, err := os.ReadDir(ArchiveDir())
	if err != nil {
		return nil, nil
	}
	var found []*ArchiveEntry
	for _, item := range listing {
		path := filepath.Join(ArchiveDir(), item.Name())
		info, err := os.Lstat(path)
		if err != nil {
			continue
		}
		found = append(found, &ArchiveEntry{Name: item.Name(), Path: path,
			Archived: float64(info.ModTime().UnixNano()) / 1e9})
	}
	sort.SliceStable(found, func(a, b int) bool {
		if found[a].Archived != found[b].Archived {
			return found[a].Archived < found[b].Archived
		}
		return found[a].Name < found[b].Name
	})
	return found, nil
}

// Archived is the lane's archives here, newest first.
func Archived(lane string) []string {
	found, err := ArchiveEntries()
	if err != nil {
		return nil
	}
	var out []string
	for index := len(found) - 1; index >= 0; index-- {
		entry := found[index]
		if !strings.HasPrefix(entry.Name, ".") && laneOf(entry.Name) == lane {
			out = append(out, entry.Path)
		}
	}
	return out
}

// makeWritable gives every real directory of the tree owner rwx.
func makeWritable(root string) {
	stack := []string{root}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		info, err := os.Lstat(current)
		if err != nil || !info.IsDir() {
			continue
		}
		if info.Mode().Perm()&0o700 != 0o700 {
			os.Chmod(current, info.Mode().Perm()|0o700)
		}
		listing, err := os.ReadDir(current)
		if err != nil {
			continue
		}
		for _, item := range listing {
			if item.IsDir() {
				stack = append(stack, filepath.Join(current, item.Name()))
			}
		}
	}
}

// removeTree removes root (links unlinked, never followed): "" removed, goneMark, "time bound" or the error.
func removeTree(root string, deadline *time.Time) string {
	info, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return goneMark
	}
	if err != nil {
		return strerrorOf(err)
	}
	if !info.IsDir() {
		if err := os.Remove(root); err != nil {
			return strerrorOf(err)
		}
		return ""
	}
	makeWritable(root)
	var walk func(current string) string
	walk = func(current string) string {
		listing, _ := os.ReadDir(current)
		var dirs, files []string
		for _, item := range listing {
			if item.IsDir() {
				dirs = append(dirs, item.Name())
			} else {
				files = append(files, item.Name())
			}
		}
		for _, name := range dirs {
			if why := walk(filepath.Join(current, name)); why != "" {
				return why
			}
		}
		if deadline != nil && !pruneClock().Before(*deadline) {
			return "time bound"
		}
		for _, name := range files {
			if why := removeOne(filepath.Join(current, name), false); why != "" {
				return why
			}
		}
		for _, name := range dirs {
			if why := removeOne(filepath.Join(current, name), true); why != "" {
				return why
			}
		}
		return ""
	}
	if why := walk(root); why != "" {
		return why
	}
	return removeOne(root, true)
}

func removeOne(path string, directory bool) string {
	var err error
	if directory {
		err = syscall.Rmdir(path)
	} else {
		err = syscall.Unlink(path)
	}
	if err == nil || err == syscall.ENOENT {
		return ""
	}
	return path + ": " + strerrorOf(err)
}

// errBusy is BlockingIOError: another prune removes it.
var errBusy = errors.New("busy")

// hold locks the archive entry for its removal: its descriptor (-1 for no directory); errBusy or not-exist.
func hold(path string) (int, error) {
	flags := syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Open(path, flags, 0)
	if err == syscall.EACCES {
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.IsDir() {
			return -1, &os.PathError{Op: "open", Path: path, Err: err}
		}
		os.Chmod(path, info.Mode().Perm()|0o700)
		fd, err = syscall.Open(path, flags, 0)
	}
	if err != nil {
		if err == syscall.ENOTDIR || err == syscall.ELOOP || err == syscall.EMLINK {
			return -1, nil
		}
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(fd)
		if err == syscall.EWOULDBLOCK {
			return -1, errBusy
		}
		return -1, err
	}
	return fd, nil
}

// pruneClock, pruneEntries and archiveRename are prune's clock, listing and archive move (seams: the Python tests
// patch time.monotonic, pruning.entries and os.rename).
var (
	pruneClock    = time.Now
	pruneEntries  = ArchiveEntries
	archiveRename = os.Rename
)

// Pruned is what one prune judged and did.
type Pruned struct {
	Entries []*ArchiveEntry
	Removed []*ArchiveEntry
	Failed  []prunedFailure
	Left    int
}

type prunedFailure struct {
	Entry *ArchiveEntry
	Why   string
}

// Prune removes the archives older than days (and any interrupted removal), oldest first.
func Prune(days float64, limit *int, boundS *float64, dryRun bool) (*Pruned, error) {
	var deadline *time.Time
	if boundS != nil {
		at := pruneClock().Add(seconds(*boundS))
		deadline = &at
	}
	cutoff := now() - days*86_400
	found, err := pruneEntries()
	if err != nil {
		return nil, err
	}
	for _, entry := range found {
		switch {
		case strings.HasPrefix(entry.Name, Removing):
			entry.Prunable, entry.Reason = true, "an interrupted removal"
		case entry.Archived < cutoff:
			entry.Prunable = true
			entry.Reason = "archived " + time.Unix(0, int64(entry.Archived*1e9)).Format("2006-01-02")
		default:
			entry.Reason = fmt.Sprintf("archived within %s days", jsonvalue.FormatG(days))
		}
	}
	result := &Pruned{Entries: found}
	var candidates []*ArchiveEntry
	for _, entry := range found {
		if entry.Prunable {
			candidates = append(candidates, entry)
		}
	}
	if dryRun {
		return result, nil
	}
	for done, entry := range candidates {
		if (limit != nil && done >= *limit) || (deadline != nil && !pruneClock().Before(*deadline)) {
			result.Left = len(candidates) - done
			break
		}
		path := entry.Path
		held, err := hold(path)
		if errors.Is(err, errBusy) || errors.Is(err, fs.ErrNotExist) {
			entry.Prunable, entry.Reason = false, "taken by another prune"
			continue
		}
		if err != nil {
			result.Failed = append(result.Failed, prunedFailure{entry, fmt.Sprintf("cannot claim it (%s)",
				strerrorOf(err))})
			continue
		}
		why, stop := func() (string, bool) {
			if held >= 0 {
				defer syscall.Close(held)
			}
			if !strings.HasPrefix(entry.Name, Removing) {
				claimed := filepath.Join(filepath.Dir(path), Removing+entry.Name+"-"+tokenHex(4))
				if err := os.Rename(path, claimed); err != nil {
					if errors.Is(err, fs.ErrNotExist) {
						entry.Prunable, entry.Reason = false, "taken by another prune"
						return "", true
					}
					result.Failed = append(result.Failed, prunedFailure{entry, fmt.Sprintf("cannot claim it (%s)",
						strerrorOf(err))})
					return "", true
				}
				path = claimed
			}
			return removeTree(path, deadline), false
		}()
		if stop {
			continue
		}
		switch why {
		case goneMark:
			entry.Prunable, entry.Reason = false, "taken by another prune"
		case "":
			result.Removed = append(result.Removed, entry)
		case "time bound":
			result.Left = len(candidates) - done
			return result, nil
		default:
			result.Failed = append(result.Failed, prunedFailure{entry, fmt.Sprintf("partly removed, the rest is in %s (%s)",
				path, why)})
		}
	}
	return result, nil
}

// AfterClose is close's bounded prune: the close message's tail.
func AfterClose() string {
	days := PruneDays
	if math.IsInf(days, 0) || math.IsNaN(days) || days < 1 {
		return ""
	}
	limit := shared.ConstantInt("mux_lane.config.PRUNE_AT_CLOSE", PruneAtClose)
	bound := shared.ConstantFloat("mux_lane.config.PRUNE_BOUND_S", PruneBoundS)
	done, err := Prune(days, &limit, &bound, false)
	if err != nil {
		var notDir *errNotDirectory
		if errors.As(err, &notDir) {
			return "; archives not pruned (the archive is no real directory: a link is never followed)"
		}
		return fmt.Sprintf("; archives not pruned (%s)", strerrorOf(err))
	}
	tail := ""
	if len(done.Removed) > 0 {
		plural := "s"
		if len(done.Removed) == 1 {
			plural = ""
		}
		tail += fmt.Sprintf("; pruned %d archive%s older than %s days", len(done.Removed), plural, jsonvalue.FormatG(days))
	}
	if len(done.Failed) > 0 {
		var parts []string
		for _, item := range done.Failed {
			parts = append(parts, item.Entry.Name+": "+item.Why)
		}
		tail += "; not pruned: " + strings.Join(parts, "; ")
	}
	return tail
}

// PruneReport prints what a prune did.
func PruneReport(done *Pruned, days float64, asJSON, dryRun bool) {
	pruneReport(done, days, asJSON, dryRun, nil)
}

// prunedRefs is what a prune's sweep of one clone's private refs judged (#407); nil when it swept none.
type prunedRefs struct {
	Repo  string
	Refs  []*PrivateRef
	Error string // why the clone's private refs could not be listed ("" when they were)
}

// pruneReport is PruneReport with the private refs a prune swept.
func pruneReport(done *Pruned, days float64, asJSON, dryRun bool, swept *prunedRefs) {
	verb := "removed"
	removed := done.Removed
	if dryRun {
		verb = "would remove"
		removed = nil
		for _, entry := range done.Entries {
			if entry.Prunable {
				removed = append(removed, entry)
			}
		}
	}
	gone := map[string]bool{}
	for _, entry := range removed {
		gone[entry.Name] = true
	}
	failed := map[string]string{}
	for _, item := range done.Failed {
		failed[item.Entry.Name] = item.Why
	}
	if asJSON {
		rows := []any{}
		for _, entry := range done.Entries {
			row := jsonvalue.NewObject("name", entry.Name, "path", entry.Path, "archived", entry.Archived, "prunable",
				entry.Prunable, "reason", entry.Reason, "removed", gone[entry.Name] && !dryRun)
			if why, ok := failed[entry.Name]; ok {
				row.Set("failure", why)
			}
			rows = append(rows, row)
		}
		left := []any{}
		for _, record := range LeftBehind() {
			left = append(left, record)
		}
		data := jsonvalue.NewObject("archive", ArchiveDir(), "days", days, "dry_run", dryRun, "archives", rows,
			"left_behind", left)
		if swept != nil {
			refs := []any{}
			for _, found := range swept.Refs {
				refs = append(refs, jsonvalue.NewObject("ref", found.Ref, "commit", found.Commit, "removed", found.Removed,
					"failed", found.Failed, "reason", found.Reason))
			}
			private := jsonvalue.NewObject("repo", swept.Repo, "refs", refs)
			if swept.Error != "" {
				private.Set("error", swept.Error) // not swept: no list of what is there
			}
			data.Set("private_refs", private)
		}
		fmt.Fprintln(stdout, jsonvalue.DumpIndent(data, 2, false))
		return
	}
	defer listPrivateRefs(swept)
	defer listLeftBehind()
	if len(done.Entries) == 0 {
		fmt.Fprintf(stdout, "no archived lane directories in %s\n", ArchiveDir())
		return
	}
	width := 0
	for _, entry := range done.Entries {
		width = max(width, len([]rune(entry.Name)))
	}
	for _, entry := range done.Entries {
		verdict := "kept: " + entry.Reason
		if why, ok := failed[entry.Name]; ok {
			verdict = "not removed: " + why
		} else if gone[entry.Name] {
			verdict = verb + ": " + entry.Reason
		}
		fmt.Fprintf(stdout, "%s%s  %s\n", entry.Name, strings.Repeat(" ", width-len([]rune(entry.Name))), verdict)
	}
	plural := "s"
	if len(done.Entries) == 1 {
		plural = ""
	}
	fmt.Fprintf(stdout, "%d archive%s in %s; %s: %d (archived more than %s days ago)\n", len(done.Entries), plural,
		ArchiveDir(), verb, len(removed), jsonvalue.FormatG(days))
}

// listLeftBehind prints the worktrees and branches closed lanes left on other machines (#407): prune never removes
// them, nor their records.
func listLeftBehind() {
	records := LeftBehind()
	if len(records) == 0 {
		return
	}
	fmt.Fprintf(stdout, "left behind on other machines (kept: a close never removes a worktree or branch; %s fetch "+
		"<lane> brings a branch here):\n", Tool)
	for _, record := range records {
		fmt.Fprintln(stdout, "  "+leftBehindText(record))
	}
}

// listPrivateRefs prints the private refs a prune swept, after the archives and the records.
func listPrivateRefs(swept *prunedRefs) {
	if swept == nil || len(swept.Refs) == 0 {
		return
	}
	fmt.Fprintf(stdout, "private refs a killed start left in %s (each held by its start while it runs):\n", swept.Repo)
	for _, found := range swept.Refs {
		fmt.Fprintf(stdout, "  %s at %s: %s\n", found.Ref, cut(found.Commit, 12), found.Reason)
	}
}

// PruneCommand is `lane prune`: the archives, then the private refs of the clone at repo (given: --repo), else of the
// current directory's clone, if any (#407).
func PruneCommand(days float64, dryRun, asJSON bool, repo string, given bool) (int, error) {
	clone, err := pruneRepo(repo, given)
	if err != nil {
		return 0, err
	}
	done, err := Prune(days, nil, nil, dryRun)
	if err != nil {
		var notDir *errNotDirectory
		if errors.As(err, &notDir) {
			fmt.Fprintf(stderr, "%s prune: %s: the archive is no real directory: a link is never followed; nothing "+
				"pruned\n", Tool, notDir.Path)
			return 1, nil
		}
		fmt.Fprintf(stderr, "%s prune: %s\n", Tool, errText(err))
		return 1, nil
	}
	var swept *prunedRefs
	code := 0
	if clone != "" {
		refs, err := SweepPrivateRefs(clone, dryRun)
		swept = &prunedRefs{Repo: clone, Refs: refs}
		if err != nil {
			fmt.Fprintf(stderr, "%s prune: the private refs of %s were not swept: %s\n", Tool, clone, errText(err))
			swept.Error = errText(err)
			code = 1
		}
		for _, found := range refs {
			if found.Failed {
				code = 1
			}
		}
	}
	pruneReport(done, days, asJSON, dryRun, swept)
	if len(done.Failed) > 0 {
		code = 1
	}
	return code, nil
}

// PruneMain is `lane prune` without a clone's private refs.
func PruneMain(days float64, dryRun, asJSON bool) int {
	done, err := Prune(days, nil, nil, dryRun)
	if err != nil {
		var notDir *errNotDirectory
		if errors.As(err, &notDir) {
			fmt.Fprintf(stderr, "%s prune: %s: the archive is no real directory: a link is never followed; nothing "+
				"pruned\n", Tool, notDir.Path)
			return 1
		}
		fmt.Fprintf(stderr, "%s prune: %s\n", Tool, errText(err))
		return 1
	}
	PruneReport(done, days, asJSON, dryRun)
	if len(done.Failed) > 0 {
		return 1
	}
	return 0
}
