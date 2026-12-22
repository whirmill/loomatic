package envfiles

// Confined file access (#411, review finding 1): every read in a checkout and every write in a worktree or an archive
// goes through an *os.Root of its directory, so no path escapes it, and every component of the path is Lstat'ed
// first, so none is a symbolic link (a symlinked parent directory never redirects a read or a write).

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrUnreachable is a path that is absent, or one of whose components is a symbolic link or not a directory: never
// the file a caller asked for.
var ErrUnreachable = errors.New("absent, or reached through a symbolic link or a non-directory")

// relParts are a slash-separated relative path's components; an empty, `.` or `..` component is refused, and so is a
// Git directory (#411, review finding 1): never a read or a write inside a checkout's or a nested repository's `.git`.
func relParts(rel string) ([]string, error) {
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsRune(part, 0) || gitDir(part) {
			return nil, fmt.Errorf("unsafe path %q", rel)
		}
	}
	return parts, nil
}

// gitDir is whether a path component names a Git directory on a case-insensitive file system, HFS+ (which ignores
// some zero-width characters in a name) included, as Git's own is_hfs_dotgit does.
func gitDir(part string) bool {
	visible := strings.Map(func(r rune) rune {
		switch {
		case r == 0x200c, r == 0x200d, r == 0x200e, r == 0x200f, r >= 0x202a && r <= 0x202e,
			r >= 0x206a && r <= 0x206f, r == 0xfeff:
			return -1
		}
		return r
	}, part)
	return strings.EqualFold(visible, ".git")
}

// unreachable is whether an Lstat error means the component is not there (absent, or a parent is not a directory).
func unreachable(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// Lstat is the leaf of rel (slash-separated) under root, without following it, once every parent component is a real
// directory (never a symbolic link): ErrUnreachable when a component is absent, a symbolic link (a parent) or not a
// directory (a parent); another error when one cannot be examined.
func Lstat(root *os.Root, rel string) (fs.FileInfo, error) {
	parts, err := relParts(rel)
	if err != nil {
		return nil, err
	}
	for index := range parts {
		info, err := root.Lstat(filepath.Join(parts[:index+1]...))
		if unreachable(err) {
			return nil, ErrUnreachable
		}
		if err != nil {
			return nil, err
		}
		if index == len(parts)-1 {
			return info, nil
		}
		if !info.IsDir() { // a symbolic link's mode is never a directory
			return nil, ErrUnreachable
		}
	}
	return nil, ErrUnreachable
}

// readIn is rel's bytes under root: (nil, false, nil) when it is unreachable (Lstat) or not a regular file; an error
// when it is one but cannot be read (permissions, I/O) or was replaced while being opened.
func readIn(root *os.Root, rel string) ([]byte, bool, error) { return readInMax(root, rel, -1) }

// readInMax is readIn reading at most limit+1 bytes (limit < 0: no bound), so a caller sees a file above limit
// without holding all of it.
func readInMax(root *os.Root, rel string, limit int64) ([]byte, bool, error) {
	info, err := Lstat(root, rel)
	if errors.Is(err, ErrUnreachable) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, nil
	}
	file, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	if !os.SameFile(info, opened) {
		return nil, false, fmt.Errorf("%s changed while it was opened", rel)
	}
	var reader io.Reader = file
	if limit >= 0 {
		reader = io.LimitReader(file, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// ReadFile is rel's (slash-separated) bytes under dir, confined to dir and never through a symbolic link: (nil,
// false, nil) when dir or the file is absent, a component is a symbolic link or the file is not regular; an error
// when it cannot be read.
func ReadFile(dir, rel string) ([]byte, bool, error) { return ReadFileMax(dir, rel, -1) }

// ReadFileMax is ReadFile reading at most limit+1 bytes (limit < 0: no bound): more than limit means the file is
// above it (wt-env push and status never read all of a file above MaxFile).
func ReadFileMax(dir, rel string, limit int64) ([]byte, bool, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	return readInMax(root, rel, limit)
}

// RealDir is whether rel (slash-separated, "." the root itself) is a directory under root reached through real
// directories only; an error when a component cannot be examined.
func RealDir(root *os.Root, rel string) (bool, error) {
	if rel == "." {
		return true, nil
	}
	info, err := Lstat(root, rel)
	if errors.Is(err, ErrUnreachable) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.IsDir(), nil
}

// tempIn creates a new 0600 file in root's directory dir (slash-separated) with data: its slash-separated name.
func tempIn(root *os.Root, dir string, data []byte) (string, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	name := path.Join(dir, ".wt-env-"+hex.EncodeToString(random))
	file, err := root.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		root.Remove(filepath.FromSlash(name))
		return "", err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		root.Remove(filepath.FromSlash(name))
		return "", err
	}
	if err := file.Close(); err != nil {
		root.Remove(filepath.FromSlash(name))
		return "", err
	}
	return name, nil
}

// Place writes data at rel under root only if nothing is there (mode 0600): a temporary file in its directory, then
// a hard link, which fails when rel exists (a concurrent writer included); false when it existed. The caller has
// checked that rel's directory is a real one (RealDir); root confines the write to its tree.
func Place(root *os.Root, rel string, data []byte) (bool, error) {
	if _, err := relParts(rel); err != nil {
		return false, err
	}
	temp, err := tempIn(root, path.Dir(rel), data)
	if err != nil {
		return false, err
	}
	defer root.Remove(filepath.FromSlash(temp))
	if err := root.Link(filepath.FromSlash(temp), filepath.FromSlash(rel)); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Writable is why rel (slash-separated) cannot be written under root ("" when it can): its directory must be a real
// one, reached through real directories only (never a symbolic link), and none of them another repository (a
// `.git`). wt-env hydrate checks it in a worktree, a push's target in that machine's primary checkout.
func Writable(root *os.Root, rel string) (string, error) {
	if _, err := relParts(rel); err != nil {
		return "", err
	}
	dir := path.Dir(rel)
	real, err := RealDir(root, dir)
	if err != nil {
		return "", err
	}
	if !real {
		return "its directory is absent here or reached through a symbolic link", nil
	}
	for ancestor := dir; ancestor != "."; ancestor = path.Dir(ancestor) {
		_, err := root.Lstat(filepath.Join(filepath.FromSlash(ancestor), ".git"))
		if err == nil {
			return "its directory " + ancestor + " is another Git repository", nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}
