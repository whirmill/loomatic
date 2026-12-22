package envfiles

// The state outside the worktree, under ~/.local/state/loomatic: the per-worktree and per-archive locks, the machine's
// digest key, the hydrate snapshot and the archive of diverged files (env-pending). Every record (snapshot, archive
// record) holds key names and keyed digests (Digest), never a value nor a file's plain hash; only an archived file
// itself holds values, byte for byte the worktree's, mode 0600.

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

func stateRoot(home string) string { return filepath.Join(home, filepath.FromSlash(StateDir)) }

// worktreeID names a worktree's lock and snapshot: a hash of its path.
func worktreeID(worktree string) string { return Hash([]byte(filepath.Clean(worktree)))[:20] }

// Lock takes the worktree's exclusive lock (flock, waiting for a holder), released by the returned function.
func Lock(home, worktree string) (func(), error) { return lockFile(home, worktreeID(worktree)) }

// lockArchive takes the exclusive lock of an archive directory (two clones of a repository on one branch share it),
// always after a worktree's Lock, never before.
func lockArchive(home, dir string) (func(), error) {
	return lockFile(home, "archive-"+Hash([]byte(filepath.Clean(dir)))[:20])
}

func lockFile(home, id string) (func(), error) {
	if home == "" {
		return nil, errors.New("HOME is not set: no wt-env lock")
	}
	dir := filepath.Join(stateRoot(home), filepath.FromSlash(Locks))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, id+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return func() { file.Close() }, nil
}

// writeFile writes data to name through a temporary file in its directory and a rename, mode 0600.
func writeFile(name string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(name), ".wt-env-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), name)
}

// KeyName is the machine's digest key (32 random bytes, mode 0600), relative to the state directory.
const KeyName = "wt-env/digest.key"

// MachineKey is the machine's digest key, created once (a temporary file and a hard link, so a concurrent creator's
// key wins whole); a key that is not a regular 32-byte file is an error, never replaced.
func MachineKey(home string) ([]byte, error) {
	if home == "" {
		return nil, errors.New("HOME is not set: no digest key")
	}
	name := filepath.Join(stateRoot(home), filepath.FromSlash(KeyName))
	for attempt := 0; attempt < 2; attempt++ {
		info, err := os.Lstat(name)
		if err == nil {
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s is not a regular file", name)
			}
			key, err := os.ReadFile(name)
			if err != nil {
				return nil, err
			}
			if len(key) != 32 {
				return nil, fmt.Errorf("%s is not a 32-byte key; remove it to make a new one (the archive's "+
					"records then tell no file as archived)", name)
			}
			return key, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return nil, err
		}
		temp, err := os.CreateTemp(filepath.Dir(name), ".wt-env-*")
		if err != nil {
			return nil, err
		}
		_, writeErr := temp.Write(key)
		chmodErr := temp.Chmod(0o600)
		closeErr := temp.Close()
		if err := errors.Join(writeErr, chmodErr, closeErr); err != nil {
			os.Remove(temp.Name())
			return nil, err
		}
		err = os.Link(temp.Name(), name)
		os.Remove(temp.Name())
		if err == nil {
			return key, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("cannot read or create %s", name)
}

func writeJSON(name string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(name, append(data, '\n'))
}

// SnapshotFile is one hydrated file: its path, keyed digest (Digest) and key names.
type SnapshotFile struct {
	Path   string   `json:"path"`
	Digest string   `json:"hmac_sha256"`
	Keys   []string `json:"keys"`
}

// Snapshot is what a hydrate copied into a worktree.
type Snapshot struct {
	Worktree string         `json:"worktree"`
	Primary  string         `json:"primary"`
	Origin   string         `json:"origin"`
	Branch   string         `json:"branch"`
	Time     string         `json:"hydrated_at"`
	Files    []SnapshotFile `json:"files"`
}

// SnapshotPath is the worktree's snapshot file.
func SnapshotPath(home, worktree string) string {
	return filepath.Join(stateRoot(home), filepath.FromSlash(Snapshots), worktreeID(worktree)+".json")
}

// WriteSnapshot records the files a hydrate copied (merged into an earlier snapshot of the worktree by path).
func WriteSnapshot(home string, repo *Repo, files []SnapshotFile, now time.Time) error {
	name := SnapshotPath(home, repo.Worktree)
	snapshot := Snapshot{}
	if data, err := os.ReadFile(name); err == nil {
		_ = json.Unmarshal(data, &snapshot)
	}
	for _, file := range files {
		snapshot.Files = slices.DeleteFunc(snapshot.Files, func(old SnapshotFile) bool { return old.Path == file.Path })
		snapshot.Files = append(snapshot.Files, file)
	}
	slices.SortFunc(snapshot.Files, func(a, b SnapshotFile) int { return strings.Compare(a.Path, b.Path) })
	if snapshot.Files == nil {
		snapshot.Files = []SnapshotFile{}
	}
	snapshot.Worktree, snapshot.Primary, snapshot.Branch = repo.Worktree, repo.Primary, repo.Branch
	snapshot.Origin, snapshot.Time = repo.Org+"/"+repo.Name, now.UTC().Format(time.RFC3339)
	return writeJSON(name, snapshot)
}

// RecordFile is one archived file: its path in the repository, keyed digest (Digest), state and key names.
type RecordFile struct {
	Path     string   `json:"path"`
	Digest   string   `json:"hmac_sha256"`
	State    string   `json:"state"`
	Keys     []string `json:"keys"`
	Added    []string `json:"added_keys"`
	Changed  []string `json:"changed_keys"`
	Removed  []string `json:"removed_keys"`
	Archived string   `json:"archived_at"`
	Replaced string   `json:"replaced,omitempty"` // an earlier archive of the path, kept under this name
}

// Record is the key-name record of one branch's archived files.
type Record struct {
	Org      string       `json:"org"`
	Repo     string       `json:"repo"`
	Branch   string       `json:"branch"`
	Worktree string       `json:"worktree"`
	Primary  string       `json:"primary"`
	Files    []RecordFile `json:"files"`
	Dir      string       `json:"-"` // where the archived files are
}

func safeParts(text string) ([]string, error) {
	parts := strings.Split(text, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsRune(part, 0) {
			return nil, fmt.Errorf("unsafe archive path component in %q", text)
		}
	}
	return parts, nil
}

// Segment is one path component naming text: `%` as `%25` and `/` as `%2F`, so a branch (`feat/x`) or a GitLab
// subgroup org (`group/sub`) stays one component and never reaches into an archived file's path.
func Segment(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "%", "%25"), "/", "%2F")
}

// ArchiveDir is the branch's archive: ~/.local/state/loomatic/env-pending/<org>/<repo>/<branch>, each of the three
// one component (Segment), the archived files' paths below it.
func ArchiveDir(home string, repo *Repo) (string, error) {
	if repo.Branch == "" {
		return "", errors.New("the worktree has no branch checked out (detached HEAD): nowhere to archive")
	}
	parts := []string{stateRoot(home), Pending}
	for _, text := range []string{repo.Org, repo.Name, repo.Branch} {
		if _, err := safeParts(text); err != nil {
			return "", err
		}
		parts = append(parts, Segment(text))
	}
	return filepath.Join(parts...), nil
}

// ReadRecord is the branch's archive record (nil when there is none).
func ReadRecord(home string, repo *Repo) (*Record, error) {
	dir, err := ArchiveDir(home, repo)
	if err != nil {
		return nil, err
	}
	return readRecord(dir)
}

func readRecord(dir string) (*Record, error) {
	data, err := os.ReadFile(filepath.Join(dir, RecordName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	record := &Record{}
	if err := json.Unmarshal(data, record); err != nil {
		return nil, fmt.Errorf("%s: %v", filepath.Join(dir, RecordName), err)
	}
	record.Dir = dir
	return record, nil
}

// holds is whether the record lists the path at this digest and the archived file still has exactly those bytes
// (read confined to the archive, never through a symbolic link; an unreadable one holds nothing).
func (r *Record) holds(key []byte, rel, digest string) bool {
	for _, file := range r.Files {
		if file.Path == rel && file.Digest == digest {
			data, ok, err := ReadFile(r.Dir, rel)
			return err == nil && ok && Digest(key, data) == digest
		}
	}
	return false
}

// keep moves an earlier archive rel aside to a new name, <base>.replaced-<stamp> (then -1, -2, ...): a hard link,
// which never replaces an existing file, then the removal of rel. Its name, relative to rel's directory.
func keep(root *os.Root, rel, stamp string) (string, error) {
	base := path.Base(rel) + ".replaced-" + stamp
	for index := 0; index < 1000; index++ {
		name := base
		if index > 0 {
			name = fmt.Sprintf("%s-%d", base, index)
		}
		err := root.Link(filepath.FromSlash(rel), filepath.FromSlash(path.Join(path.Dir(rel), name)))
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return name, root.Remove(filepath.FromSlash(rel))
	}
	return "", fmt.Errorf("no free name to keep the earlier archive of %s", rel)
}

// archiveFile writes data at rel under the archive root (0600): its directories made, each a real one, an earlier
// different archive kept aside (keep), then a temporary file renamed into place and read back byte for byte.
func archiveFile(root *os.Root, rel string, data []byte, stamp string) (replaced string, err error) {
	if _, err := relParts(rel); err != nil {
		return "", err
	}
	parent := path.Dir(rel)
	if parent != "." {
		if err := root.MkdirAll(filepath.FromSlash(parent), 0o700); err != nil {
			return "", err
		}
	}
	if real, err := RealDir(root, parent); err != nil {
		return "", err
	} else if !real {
		return "", fmt.Errorf("the archive directory of %s is reached through a symbolic link; not archiving", rel)
	}
	info, err := Lstat(root, rel)
	switch {
	case errors.Is(err, ErrUnreachable):
	case err != nil:
		return "", err
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("the archive of %s exists and is not a regular file; not archiving over it", rel)
	default:
		old, ok, err := readIn(root, rel)
		if err != nil {
			return "", err
		}
		if ok && bytes.Equal(old, data) {
			return "", nil
		}
		if replaced, err = keep(root, rel, stamp); err != nil {
			return "", err
		}
	}
	temp, err := tempIn(root, parent, data)
	if err != nil {
		return "", err
	}
	defer root.Remove(filepath.FromSlash(temp))
	if err := root.Rename(filepath.FromSlash(temp), filepath.FromSlash(rel)); err != nil {
		return "", err
	}
	if back, ok, err := readIn(root, rel); err != nil || !ok || !bytes.Equal(back, data) {
		return "", fmt.Errorf("the archive of %s does not read back byte for byte", rel)
	}
	return replaced, nil
}

// Archive copies the report's unarchived diverged files into the branch's archive (0600, byte for byte, confined to
// the archive directory, an earlier archive of a path kept as <path>.replaced-<time>, never overwritten) and records
// their key names; staging and production files are never copied: they are returned as skipped. The caller holds the
// worktree's Lock; Archive takes the archive directory's.
func Archive(home string, repo *Repo, report *Report, now time.Time) (archived []RecordFile, skipped []Diff, dir string, err error) {
	dir, err = ArchiveDir(home, repo)
	if err != nil {
		return nil, nil, "", err
	}
	var wanted []Diff
	for _, file := range report.Unarchived() {
		if file.Restricted {
			skipped = append(skipped, file)
		} else {
			wanted = append(wanted, file)
		}
	}
	if len(wanted) == 0 {
		return nil, skipped, dir, nil
	}
	unlock, err := lockArchive(home, dir)
	if err != nil {
		return nil, nil, "", err
	}
	defer unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, "", err
	}
	defer root.Close()
	record, err := readRecord(dir)
	if err != nil {
		return nil, nil, "", err
	}
	if record == nil {
		record = &Record{Files: []RecordFile{}}
	}
	record.Org, record.Repo, record.Branch = repo.Org, repo.Name, repo.Branch
	record.Worktree, record.Primary = repo.Worktree, repo.Primary
	stamp := now.UTC().Format("20060102T150405Z")
	for _, file := range wanted {
		if file.digest == "" {
			return nil, nil, "", fmt.Errorf("%s has no digest: archive a report of Compare", file.Path)
		}
		entry := RecordFile{Path: file.Path, Digest: file.digest, State: file.State, Keys: file.Keys, Added: file.Added,
			Changed: file.Changed, Removed: file.Removed, Archived: now.UTC().Format(time.RFC3339)}
		if entry.Replaced, err = archiveFile(root, file.Path, file.data, stamp); err != nil {
			return nil, nil, "", err
		}
		record.Files = slices.DeleteFunc(record.Files, func(old RecordFile) bool { return old.Path == file.Path })
		record.Files = append(record.Files, entry)
		archived = append(archived, entry)
	}
	slices.SortFunc(record.Files, func(a, b RecordFile) int { return strings.Compare(a.Path, b.Path) })
	if err := writeJSON(filepath.Join(dir, RecordName), record); err != nil {
		return nil, nil, "", err
	}
	return archived, skipped, dir, nil
}

// PendingRecords are every archive record under the home, sorted by org, repository and branch.
func PendingRecords(home string) ([]*Record, error) {
	root := filepath.Join(stateRoot(home), Pending)
	var records []*Record
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && name == root {
				return filepath.SkipAll
			}
			return err
		}
		if entry.IsDir() || entry.Name() != RecordName || !entry.Type().IsRegular() {
			return nil
		}
		record, err := readRecord(filepath.Dir(name))
		if err != nil {
			return err
		}
		records = append(records, record)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(records, func(a, b *Record) int {
		return strings.Compare(a.Org+"\x00"+a.Repo+"\x00"+a.Branch, b.Org+"\x00"+b.Repo+"\x00"+b.Branch)
	})
	return records, nil
}
