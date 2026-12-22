package envfiles

// The state outside the worktree, under ~/.local/state/loomatic: the per-worktree lock, the hydrate snapshot and the
// archive of diverged files (env-pending). Every record holds key names and hashes, never a value; only an archived
// file itself holds values, byte for byte the worktree's, mode 0600.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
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
func Lock(home, worktree string) (func(), error) {
	dir := filepath.Join(stateRoot(home), filepath.FromSlash(Locks))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, worktreeID(worktree)+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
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

func writeJSON(name string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(name, append(data, '\n'))
}

// SnapshotFile is one hydrated file: its path, hash and key names.
type SnapshotFile struct {
	Path string   `json:"path"`
	Hash string   `json:"sha256"`
	Keys []string `json:"keys"`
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

// RecordFile is one archived file: its path in the repository, hash, state and key names.
type RecordFile struct {
	Path     string   `json:"path"`
	Hash     string   `json:"sha256"`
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

// ArchiveDir is the branch's archive: ~/.local/state/loomatic/env-pending/<org>/<repo>/<branch>.
func ArchiveDir(home string, repo *Repo) (string, error) {
	if repo.Branch == "" {
		return "", errors.New("the worktree has no branch checked out (detached HEAD): nowhere to archive")
	}
	parts := []string{stateRoot(home), Pending}
	for _, text := range []string{repo.Org, repo.Name, repo.Branch} {
		safe, err := safeParts(text)
		if err != nil {
			return "", err
		}
		parts = append(parts, safe...)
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

// holds is whether the record lists the path at this hash and the archived file still has exactly those bytes.
func (r *Record) holds(rel, hash string) bool {
	for _, file := range r.Files {
		if file.Path == rel && file.Hash == hash {
			data, ok := read(filepath.Join(r.Dir, filepath.FromSlash(rel)))
			return ok && Hash(data) == hash
		}
	}
	return false
}

// Archive copies the report's unarchived diverged files into the branch's archive (0600, byte for byte, an earlier
// archive of a path kept as <path>.replaced-<time>) and records their key names; staging and production files are
// never copied: they are returned as skipped. The caller holds the worktree's Lock.
func Archive(home string, repo *Repo, report *Report, now time.Time) (archived []RecordFile, skipped []Diff, dir string, err error) {
	dir, err = ArchiveDir(home, repo)
	if err != nil {
		return nil, nil, "", err
	}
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
	for _, file := range report.Unarchived() {
		if file.Restricted {
			skipped = append(skipped, file)
			continue
		}
		parts, err := safeParts(file.Path)
		if err != nil {
			return nil, nil, "", err
		}
		target := filepath.Join(append([]string{dir}, parts...)...)
		entry := RecordFile{Path: file.Path, Hash: file.Hash, State: file.State, Keys: file.Keys, Added: file.Added,
			Changed: file.Changed, Removed: file.Removed, Archived: now.UTC().Format(time.RFC3339)}
		if old, exists := read(target); exists && !bytes.Equal(old, file.data) {
			entry.Replaced = filepath.Base(target) + ".replaced-" + stamp
			if err := os.Rename(target, filepath.Join(filepath.Dir(target), entry.Replaced)); err != nil {
				return nil, nil, "", err
			}
		} else if _, err := os.Lstat(target); err == nil && !exists {
			return nil, nil, "", fmt.Errorf("%s exists and is not a regular file; not archiving over it", target)
		}
		if err := writeFile(target, file.data); err != nil {
			return nil, nil, "", err
		}
		if back, ok := read(target); !ok || !bytes.Equal(back, file.data) {
			return nil, nil, "", fmt.Errorf("the archive of %s does not read back byte for byte", file.Path)
		}
		record.Files = slices.DeleteFunc(record.Files, func(old RecordFile) bool { return old.Path == file.Path })
		record.Files = append(record.Files, entry)
		archived = append(archived, entry)
	}
	if len(archived) == 0 {
		return nil, skipped, dir, nil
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
