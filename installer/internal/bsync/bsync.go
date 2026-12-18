// Package bsync holds the planning and failure-atomic primitives of the installer's synchronizer (the Python's
// bootstrap_sync.py) and the shutil copies it relies on. The planner inventories each side of a directory root once;
// the applier builds the new tree beside the live target and only swaps it in after every copy and deletion has
// succeeded, keeping the previous tree until the swap has completed (a rollback path when a rename fails).
package bsync

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

// IsTransientPythonCache reports a __pycache__ part or a .pyc file (Path.suffix: the name's leading dots are no
// suffix, so .pyc is none and .pyc.pyc is one).
func IsTransientPythonCache(relative string) bool {
	for _, part := range strings.Split(relative, "/") {
		if part == "__pycache__" {
			return true
		}
	}
	name := strings.TrimLeft(filepath.Base(relative), ".")
	dot := strings.LastIndex(name, ".")
	return dot >= 0 && name[dot:] == ".pyc"
}

// FnMatch is fnmatch.fnmatch on POSIX (case-sensitive; * and ? match a / too).
func FnMatch(name, pattern string) bool {
	return translate(pattern).MatchString(name)
}

// translate is fnmatch.translate.
func translate(pattern string) *regexp.Regexp {
	var out strings.Builder
	runes := []rune(pattern)
	for index := 0; index < len(runes); index++ {
		r := runes[index]
		switch r {
		case '*':
			out.WriteString(".*")
			for index+1 < len(runes) && runes[index+1] == '*' {
				index++
			}
		case '?':
			out.WriteString(".")
		case '[':
			end := index + 1
			if end < len(runes) && runes[end] == '!' {
				end++
			}
			if end < len(runes) && runes[end] == ']' {
				end++
			}
			for end < len(runes) && runes[end] != ']' {
				end++
			}
			if end >= len(runes) {
				out.WriteString(`\[`)
				continue
			}
			body := string(runes[index+1 : end])
			index = end
			body = strings.ReplaceAll(body, `\`, `\\`)
			if strings.HasPrefix(body, "!") {
				body = "^" + body[1:]
			} else if strings.HasPrefix(body, "^") {
				body = `\` + body
			}
			out.WriteString("[" + body + "]")
		default:
			out.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	compiled, err := regexp.Compile(`(?s)^(?:` + out.String() + `)$`)
	if err != nil {
		return regexp.MustCompile(`^` + regexp.QuoteMeta(pattern) + `$`)
	}
	return compiled
}

// IsExcluded reports a relative path matched by an exclude pattern (a dir/*** pattern: the directory and all below).
func IsExcluded(relative string, patterns []string) bool {
	relative = strings.Trim(relative, "/")
	for _, pattern := range patterns {
		normalized := strings.Trim(pattern, "/")
		if strings.HasSuffix(normalized, "/***") {
			prefix := strings.TrimRight(normalized[:len(normalized)-4], "/")
			if relative == prefix || strings.HasPrefix(relative, prefix+"/") {
				return true
			}
		}
		if FnMatch(relative, normalized) {
			return true
		}
	}
	return false
}

// Plan is a complete, deterministic directory sync plan: the source's directories and files to install (relative,
// slash-separated) and the target's paths to remove, deepest first.
type Plan struct {
	Source, Target string
	Directories    []string
	Files          []string
	Removals       []string
}

func join(root, name string) string {
	if root == "." {
		return name
	}
	return root + "/" + name
}

// readDir, walkDir and rename are os.ReadDir, filepath.WalkDir and os.Rename (variables: the suites count a plan's
// traversals and fail a write's rename).
var (
	readDir = os.ReadDir
	walkDir = filepath.WalkDir
	rename  = os.Rename
)

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// PlanDirectorySync returns a sync plan without changing either tree (os.walk of the source: a link to a directory
// is a directory, not descended).
func PlanDirectorySync(source, target string, deleteStale bool, exclude []string) Plan {
	directories := map[string]bool{".": true}
	files := map[string]bool{}
	var walk func(root string)
	walk = func(root string) {
		entries, err := readDir(filepath.Join(source, root))
		if err != nil {
			return
		}
		var dirs, names []string
		for _, entry := range entries {
			path := filepath.Join(source, root, entry.Name())
			if entry.IsDir() || (entry.Type()&fs.ModeSymlink != 0 && isDir(path)) {
				dirs = append(dirs, entry.Name())
			} else {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(dirs)
		sort.Strings(names)
		var kept []string
		for _, name := range dirs {
			relative := join(root, name)
			if !IsExcluded(relative, exclude) && !IsTransientPythonCache(relative) {
				kept = append(kept, name)
				directories[relative] = true
			}
		}
		for _, name := range names {
			relative := join(root, name)
			if !IsExcluded(relative, exclude) && !IsTransientPythonCache(relative) {
				files[relative] = true
			}
		}
		for _, name := range kept {
			relative := join(root, name)
			if info, err := os.Lstat(filepath.Join(source, relative)); err == nil && info.Mode()&fs.ModeSymlink == 0 {
				walk(relative)
			}
		}
	}
	if isDir(source) {
		walk(".")
	}
	var removals []string
	if _, err := os.Stat(target); deleteStale && err == nil {
		// A single target walk: decisions never change while files are being copied.
		_ = walkDir(target, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || path == target {
				return nil
			}
			relative, _ := filepath.Rel(target, path)
			relative = filepath.ToSlash(relative)
			if IsExcluded(relative, exclude) {
				return nil
			}
			if isDir(path) {
				if !directories[relative] {
					removals = append(removals, relative)
				}
			} else if !files[relative] {
				removals = append(removals, relative)
			}
			return nil
		})
	}
	plan := Plan{Source: source, Target: target}
	for name := range directories {
		plan.Directories = append(plan.Directories, name)
	}
	for name := range files {
		plan.Files = append(plan.Files, name)
	}
	sort.Strings(plan.Directories)
	sort.Strings(plan.Files)
	sort.Slice(removals, func(i, j int) bool {
		a, b := removals[i], removals[j]
		if depth(a) != depth(b) {
			return depth(a) > depth(b)
		}
		return a > b
	})
	plan.Removals = removals
	return plan
}

func depth(path string) int { return strings.Count(path, "/") + 1 }

// AtomicWriteBytes writes a file through a sibling temporary file (mode 0600 unless mode is given), leaving the old
// file intact on failure.
func AtomicWriteBytes(path string, data []byte, mode *os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	handle, err := os.CreateTemp(filepath.Dir(path), "tmp")
	if err != nil {
		return err
	}
	temporary := handle.Name()
	done := false
	defer func() {
		if !done {
			_ = os.Remove(temporary)
		}
	}()
	if _, err := handle.Write(data); err != nil {
		handle.Close()
		return err
	}
	if err := handle.Sync(); err != nil {
		handle.Close()
		return err
	}
	if err := handle.Close(); err != nil {
		return err
	}
	if mode != nil {
		if err := os.Chmod(temporary, *mode); err != nil {
			return err
		}
	}
	if err := rename(temporary, path); err != nil {
		return err
	}
	done = true
	return nil
}

// Mode returns a mode pointer (AtomicWriteBytes' mode).
func Mode(mode os.FileMode) *os.FileMode { return &mode }

// Copy2 is shutil.copy2: the source's content (links followed), permission bits and times.
func Copy2(source, destination string) error {
	if isDir(destination) {
		destination = filepath.Join(destination, filepath.Base(source))
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if err := copyContent(source, destination); err != nil {
		return err
	}
	return copyStat(info, destination)
}

func copyContent(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyStat(info fs.FileInfo, destination string) error {
	if err := os.Chmod(destination, info.Mode().Perm()|info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)); err != nil {
		return err
	}
	atime := info.ModTime()
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		atime = accessTime(stat)
	}
	return os.Chtimes(destination, atime, info.ModTime())
}

// CopyFile is shutil.copyfile + copymode (shutil.copy).
func CopyFile(source, destination string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if err := copyContent(source, destination); err != nil {
		return err
	}
	return os.Chmod(destination, info.Mode().Perm())
}

// CopyTree is shutil.copytree(source, destination, symlinks=True, dirs_exist_ok=True): links copied as links,
// files with Copy2, directories with their permission bits and times.
func CopyTree(source, destination string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destination, 0o777); err != nil {
		return err
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from, to := filepath.Join(source, entry.Name()), filepath.Join(destination, entry.Name())
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(from)
			if err != nil {
				return err
			}
			_ = os.Remove(to)
			if err := os.Symlink(link, to); err != nil {
				return err
			}
		case entry.IsDir():
			if err := CopyTree(from, to); err != nil {
				return err
			}
		default:
			if err := Copy2(from, to); err != nil {
				return err
			}
		}
	}
	return copyStat(info, destination)
}

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

func token() string {
	data := make([]byte, 16)
	_, _ = rand.Read(data)
	return hex.EncodeToString(data)
}

// ApplyPlan applies plan all-or-nothing at the target-root level; copyFile nil is Copy2. Cleanup of the old tree
// happens only after the new tree is live; if a rename fails, the old target is restored before the error returns.
func ApplyPlan(plan Plan, copyFile func(source, destination string) error) (err error) {
	if copyFile == nil {
		copyFile = Copy2
	}
	target := plan.Target
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(filepath.Dir(target), "."+filepath.Base(target)+".bootstrap-")
	if err != nil {
		return err
	}
	oldTarget := ""
	installed := false
	defer func() {
		if !installed && oldTarget != "" && lexists(oldTarget) && !lexists(target) {
			_ = os.Rename(oldTarget, target)
		}
		if lexists(staging) {
			if isDir(staging) && !isLink(staging) {
				_ = os.RemoveAll(staging)
			} else {
				_ = os.Remove(staging)
			}
		}
	}()
	if lexists(target) {
		if isDir(target) && !isLink(target) {
			if err := CopyTree(target, staging); err != nil {
				return err
			}
		}
		// A file target is represented as an empty root; callers that require collision backups handle that
		// before committing.
	}
	for _, directory := range plan.Directories {
		managed := filepath.Join(staging, directory)
		// Never traverse a copied target symlink on a managed write path.
		if isLink(managed) || (lexists(managed) && !isDir(managed)) {
			if err := os.Remove(managed); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(managed, 0o777); err != nil {
			return err
		}
	}
	for _, relative := range plan.Files {
		destination := filepath.Join(staging, relative)
		if err := os.MkdirAll(filepath.Dir(destination), 0o777); err != nil {
			return err
		}
		if isLink(destination) {
			if err := os.Remove(destination); err != nil {
				return err
			}
		} else if isDir(destination) {
			if err := os.RemoveAll(destination); err != nil {
				return err
			}
		}
		if err := copyFile(filepath.Join(plan.Source, relative), destination); err != nil {
			return err
		}
	}
	for _, relative := range plan.Removals {
		stale := filepath.Join(staging, relative)
		if isDir(stale) && !isLink(stale) {
			if err := os.RemoveAll(stale); err != nil {
				return err
			}
		} else if lexists(stale) {
			if err := os.Remove(stale); err != nil {
				return err
			}
		}
	}
	if lexists(target) {
		oldTarget = filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".bootstrap-rollback-"+token())
		if err := os.Rename(target, oldTarget); err != nil {
			oldTarget = ""
			return err
		}
	}
	if err := os.Rename(staging, target); err != nil {
		if oldTarget != "" && lexists(oldTarget) {
			_ = os.Rename(oldTarget, target)
			oldTarget = ""
		}
		return err
	}
	installed = true
	// Delayed cleanup: never discard the rollback evidence before the new tree is live.
	if oldTarget != "" {
		if isDir(oldTarget) && !isLink(oldTarget) {
			err = os.RemoveAll(oldTarget)
		} else {
			err = os.Remove(oldTarget)
		}
		oldTarget = ""
	}
	return err
}

// CopyTreeFollow is shutil.copytree(source, destination, dirs_exist_ok=True, ignore=ignore) with symlinks=False:
// links are followed (their content copied), ignore names the entries of a directory to leave out.
func CopyTreeFollow(source, destination string, ignore func(directory string, names []string) map[string]bool) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destination, 0o777); err != nil {
		return err
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	skip := map[string]bool{}
	if ignore != nil {
		skip = ignore(source, names)
	}
	var failures []error
	for _, name := range names {
		if skip[name] {
			continue
		}
		from, to := filepath.Join(source, name), filepath.Join(destination, name)
		if isDir(from) {
			if err := CopyTreeFollow(from, to, ignore); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if err := Copy2(from, to); err != nil {
			failures = append(failures, err)
		}
	}
	if err := copyStat(info, destination); err != nil {
		failures = append(failures, err)
	}
	if len(failures) > 0 {
		return failures[0]
	}
	return nil
}

// CopyLink is shutil.copy2(source, destination, follow_symlinks=False): a link is copied as a link.
func CopyLink(source, destination string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		link, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(link, destination)
	}
	return Copy2(source, destination)
}

// Move is shutil.move: a rename, else (another file system) a copy that keeps links, then the source removed.
func Move(source, destination string) error {
	if err := os.Rename(source, destination); err == nil {
		return nil
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := CopyTree(source, destination); err != nil {
			return err
		}
		return os.RemoveAll(source)
	}
	if err := CopyLink(source, destination); err != nil {
		return err
	}
	return os.Remove(source)
}

// CopyStat is shutil.copystat (permission bits and times).
func CopyStat(source, destination string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	return copyStat(info, destination)
}
