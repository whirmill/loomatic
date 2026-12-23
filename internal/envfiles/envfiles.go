// Package envfiles finds, compares and archives a worktree's development .env files against the primary checkout of
// its repository (issue #411): the shared logic of wt-env (tools/helpers) and of forge-task finish's cleanup guard
// (tools/forge). Files are handled byte for byte; only key names are ever read for reports, and a value is never
// returned, printed or stored (a value's hash is kept in memory only, to tell a changed key).
package envfiles

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// StateDir is Loomatic's state directory, relative to the home; Snapshots and Pending are under it.
const (
	StateDir  = ".local/state/loomatic"
	Snapshots = "wt-env/snapshots"
	Locks     = "wt-env/locks"
	Pending   = "env-pending"
	// RecordName is the key-name record of one archived branch, beside its files: never a name the selection takes.
	RecordName = "wt-env-record.json"
)

// templateSegments mark a template (`.env.example`): never copied, read only for its key names.
var templateSegments = []string{"example", "sample", "template", "tpl", "dist"}

// restrictedWords mark a staging or production file by name: never copied or archived.
var restrictedWords = []string{"prod", "stag"}

// Name is how the selection classifies a base name.
type Name struct {
	Env        bool // `.env`, `.env.*` or `*.env`
	Template   bool // one of its dot-separated parts is a template marker
	Restricted bool // names staging or production
}

// Classify is the selection's view of a file's base name.
func Classify(name string) Name {
	lower := strings.ToLower(name) // `.ENV`, `.Env.local` and `API.ENV` are env files too (case-insensitive file systems)
	if lower != ".env" && !strings.HasPrefix(lower, ".env.") && !strings.HasSuffix(lower, ".env") {
		return Name{}
	}
	result := Name{Env: true}
	for _, part := range strings.Split(lower, ".") {
		if slices.Contains(templateSegments, part) {
			result.Template = true
		}
	}
	for _, word := range restrictedWords {
		if strings.Contains(lower, word) {
			result.Restricted = true
		}
	}
	return result
}

// Selected is whether wt-env copies a file of this name: an env file, neither a template nor staging or production.
func (n Name) Selected() bool { return n.Env && !n.Template && !n.Restricted }

// Git runs git with args in dir: its stdout and exit code; err only when git could not run.
type Git func(dir string, args ...string) (stdout string, code int, err error)

func gitOK(git Git, dir string, args ...string) (string, error) {
	stdout, code, err := git(dir, args...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git %s failed in %s (exit %d)", strings.Join(args, " "), dir, code)
	}
	return stdout, nil
}

// Repo is a worktree and the primary checkout of its repository on this machine.
type Repo struct {
	Worktree, Primary string
	Org, Name         string // from origin's URL (the archive's <org>/<repo>)
	Branch            string
}

// Locate finds the worktree containing dir, its repository's primary checkout (the first entry of
// `git worktree list --porcelain`), the origin's org and repository name and the branch.
func Locate(git Git, dir string) (*Repo, error) {
	top, code, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	if code != 0 || strings.TrimSpace(top) == "" {
		return nil, errors.New("not inside a Git worktree")
	}
	repo := &Repo{Worktree: filepath.Clean(strings.TrimSpace(top))}
	listing, err := gitOK(git, repo.Worktree, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	// The first stanza (up to its blank line) is the repository's main worktree: never a bare repository.
	stanza, _, _ := strings.Cut(strings.ReplaceAll(listing, "\r", ""), "\n\n")
	bare := false
	for _, line := range strings.Split(stanza, "\n") {
		if rest, ok := strings.CutPrefix(line, "worktree "); ok && repo.Primary == "" {
			repo.Primary = filepath.Clean(rest)
		}
		bare = bare || line == "bare"
	}
	if repo.Primary == "" {
		return nil, errors.New("git worktree list named no primary checkout")
	}
	if bare {
		return nil, fmt.Errorf("the repository of %s is bare (%s): it has no primary checkout to read .env files from",
			repo.Worktree, repo.Primary)
	}
	if info, err := os.Stat(repo.Primary); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("the primary checkout %s of %s is missing or not a directory", repo.Primary, repo.Worktree)
	}
	branch, code, err := git(repo.Worktree, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return nil, err
	}
	repo.Branch = strings.TrimSpace(branch)
	if code != 0 || repo.Branch == "" {
		repo.Branch = "" // detached: no archive path
	}
	url, code, err := git(repo.Worktree, "remote", "get-url", "origin")
	if err != nil {
		return nil, err
	}
	if code == 0 {
		repo.Org, repo.Name = OriginName(strings.TrimSpace(url))
	}
	if repo.Name == "" {
		repo.Org, repo.Name = "_local", filepath.Base(repo.Primary)
	}
	return repo, nil
}

// OriginName is the org and repository name of a Git URL (scp-like, URL or path), `.git` trimmed: a URL's (or
// scp-like address's) every path part after the host, the last the repository and the ones before it the org
// (`group/sub` for a GitLab subgroup); a local path's last two parts; "" when it has fewer than two.
func OriginName(url string) (string, string) {
	rest, remote := url, false
	if index := strings.Index(rest, "://"); index >= 0 && !strings.HasPrefix(rest, "file://") {
		rest, remote = rest[index+3:], true
		if slash := strings.Index(rest, "/"); slash >= 0 {
			rest = rest[slash+1:]
		} else {
			rest = ""
		}
	} else if index >= 0 {
		rest = rest[index+3:]
	} else if colon := strings.Index(rest, ":"); colon >= 0 && !strings.Contains(rest[:colon], "/") {
		rest, remote = rest[colon+1:], true
	}
	var parts []string
	for _, part := range strings.Split(rest, "/") {
		if part != "" && part != "." && part != ".." {
			parts = append(parts, part)
		}
	}
	if len(parts) < 2 {
		return "", ""
	}
	name := strings.TrimSuffix(parts[len(parts)-1], ".git")
	if !remote {
		return parts[len(parts)-2], name
	}
	return strings.Join(parts[:len(parts)-1], "/"), name
}

// IsPrimary is whether the worktree is the primary checkout itself.
func (r *Repo) IsPrimary() bool { return sameDir(r.Worktree, r.Primary) }

func sameDir(a, b string) bool {
	if a == b {
		return true
	}
	left, errLeft := os.Stat(a)
	right, errRight := os.Stat(b)
	return errLeft == nil && errRight == nil && os.SameFile(left, right)
}

// File is an env file of a checkout: its slash-separated path from the root and its name's class.
type File struct {
	Path string
	Name Name
}

// Candidates are root's gitignored, untracked, regular (never a symbolic link, nor reached through one) env files
// that are not templates, sorted by path; staging and production ones are included, marked Restricted. Files inside
// an ignored directory are not listed (Git collapses it). A file that cannot be examined is an error.
func Candidates(git Git, root string) ([]File, error) {
	listing, err := gitOK(git, root, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var files []File
	for _, entry := range strings.Split(listing, "\x00") {
		if entry == "" || strings.HasSuffix(entry, "/") {
			continue
		}
		name := Classify(path.Base(entry))
		if !name.Env || name.Template {
			continue
		}
		if ok, err := regular(dir, entry); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		files = append(files, File{Path: entry, Name: name})
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}

// templates are root's env templates, tracked or not, sorted.
func templates(git Git, root string) ([]string, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var found []string
	for _, args := range [][]string{{"ls-files", "-z", "--cached", "--others", "--exclude-standard"},
		{"ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory"}} {
		listing, err := gitOK(git, root, args...)
		if err != nil {
			return nil, err
		}
		for _, entry := range strings.Split(listing, "\x00") {
			if entry == "" || strings.HasSuffix(entry, "/") || slices.Contains(found, entry) {
				continue
			}
			if name := Classify(path.Base(entry)); !name.Env || !name.Template {
				continue
			}
			if ok, err := regular(dir, entry); err != nil {
				return nil, err
			} else if ok {
				found = append(found, entry)
			}
		}
	}
	slices.Sort(found)
	return found, nil
}

// regular is whether rel under root is a regular file reached through real directories only (Lstat).
func regular(root *os.Root, rel string) (bool, error) {
	info, err := Lstat(root, rel)
	if errors.Is(err, ErrUnreachable) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// Hash is the hex SHA-256 of bytes: for names (a worktree's path), never a file's contents (Digest).
func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Digest is a file's contents keyed with the machine's digest key (MachineKey): hex HMAC-SHA256. State records it to
// tell a file's version without the plain hash of a low-entropy file, which could be guessed offline.
func Digest(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

// parsed are an env file's key names in first-seen order and each value's hash (the last assignment wins).
type parsed struct {
	order  []string
	values map[string][32]byte
}

func (p parsed) has(key string) bool { _, ok := p.values[key]; return ok }

// Keys are an env file's key names, in first-seen order: never a value.
func Keys(data []byte) []string { return parse(data).order }

func validKey(key string) bool {
	if key == "" {
		return false
	}
	for index, char := range key {
		letter := char == '_' || (char >= 'A' && char <= 'Z') || (char >= 'a' && char <= 'z')
		if !letter && (index == 0 || !(char >= '0' && char <= '9' || char == '.' || char == '-')) {
			return false
		}
	}
	return true
}

// parse reads KEY=value lines (an `export ` prefix, comments and blank lines allowed; a quoted value may span
// lines); values are hashed (SHA-256, in memory only), never kept.
func parse(data []byte) parsed { return parseWith(data, sha256.Sum256) }

// keyedHash is HMAC-SHA256 with key, as parseWith's hash: a value's digest that may cross to a saved machine (status).
func keyedHash(key []byte) func([]byte) [32]byte {
	return func(value []byte) [32]byte {
		mac := hmac.New(sha256.New, key)
		mac.Write(value)
		var sum [32]byte
		copy(sum[:], mac.Sum(nil))
		return sum
	}
}

// parseWith is parse with each value hashed by hash.
func parseWith(data []byte, hash func([]byte) [32]byte) parsed {
	result := parsed{values: map[string][32]byte{}}
	lines := strings.Split(string(data), "\n")
	for index := 0; index < len(lines); index++ {
		line := strings.TrimLeft(strings.TrimRight(lines[index], "\r"), " \t")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimLeft(strings.TrimPrefix(line, "export "), " \t")
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !validKey(key) {
			continue
		}
		value = strings.TrimSpace(value)
		if value != "" && strings.ContainsRune("\"'`", rune(value[0])) && !closed(value) {
			for index+1 < len(lines) {
				index++
				value += "\n" + strings.TrimRight(lines[index], "\r")
				if closed(value) {
					break
				}
			}
		}
		if !result.has(key) {
			result.order = append(result.order, key)
		}
		result.values[key] = hash([]byte(value))
	}
	return result
}

// closed is whether a quoted value has its closing quote (a double-quoted one honours backslash escapes).
func closed(value string) bool {
	quote := value[0]
	for index := 1; index < len(value); index++ {
		switch {
		case quote == '"' && value[index] == '\\':
			index++
		case value[index] == quote:
			return true
		}
	}
	return false
}

// States of a worktree file against the primary checkout.
const (
	Same    = "same"    // byte for byte the primary's
	Changed = "changed" // the primary has the file, with other bytes
	Added   = "added"   // the primary has no such file
)

// Diff is one worktree env file against the primary checkout's: key names only.
type Diff struct {
	Path       string   `json:"path"`
	State      string   `json:"state"`
	Restricted bool     `json:"restricted"`   // staging or production by name: never archived
	Added      []string `json:"added_keys"`   // keys the primary's file lacks
	Changed    []string `json:"changed_keys"` // keys with another value
	Removed    []string `json:"removed_keys"` // keys only the primary's file has
	Archived   bool     `json:"archived"`     // an archive of exactly these bytes exists
	Keys       []string `json:"keys"`         // the worktree file's key names
	digest     string   // the worktree file's keyed digest (Digest): never printed
	data       []byte   // the worktree file's bytes, for Archive
}

// Diverged is whether the file holds anything the primary checkout's does not (a removal would lose it).
func (d Diff) Diverged() bool { return d.State != Same }

// Template is an env template whose file lacks some of its keys.
type Template struct {
	Template string   `json:"template"`
	File     string   `json:"file"`
	Present  bool     `json:"file_present"`
	Missing  []string `json:"missing_keys"`
}

// Report is a worktree's env files against the primary checkout.
type Report struct {
	Files     []Diff     `json:"files"`
	Templates []Template `json:"templates"`
}

// NewKeys is whether a worktree file holds keys the primary checkout's files do not.
func (r *Report) NewKeys() bool {
	for _, file := range r.Files {
		if len(file.Added) > 0 {
			return true
		}
	}
	return false
}

// Unarchived are the diverged files no archive holds: what a worktree removal would lose.
func (r *Report) Unarchived() []Diff {
	var found []Diff
	for _, file := range r.Files {
		if file.Diverged() && !file.Archived {
			found = append(found, file)
		}
	}
	return found
}

// Compare reads the worktree's env files (Candidates) against the primary checkout's and the templates' key names;
// home locates the archive, to mark what is already archived, and the machine's digest key. Every read is confined
// to its checkout and never follows a symbolic link; a file that cannot be read is an error, never skipped.
func Compare(git Git, repo *Repo, home string) (*Report, error) {
	key, err := MachineKey(home)
	if err != nil {
		return nil, err
	}
	files, err := Candidates(git, repo.Worktree)
	if err != nil {
		return nil, err
	}
	worktree, err := os.OpenRoot(repo.Worktree)
	if err != nil {
		return nil, err
	}
	defer worktree.Close()
	primaryRoot, err := os.OpenRoot(repo.Primary)
	if err != nil {
		return nil, err
	}
	defer primaryRoot.Close()
	record, _ := ReadRecord(home, repo)
	report := &Report{Files: []Diff{}, Templates: []Template{}}
	for _, file := range files {
		data, ok, err := readIn(worktree, file.Path)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s in the worktree: %w", file.Path, err)
		}
		if !ok {
			continue // gone or replaced by a link since Candidates: nothing a removal would lose here
		}
		mine := parse(data)
		diff := Diff{Path: file.Path, Restricted: file.Name.Restricted, digest: Digest(key, data),
			Keys: nonNil(mine.order), Added: []string{}, Changed: []string{}, Removed: []string{}, data: data}
		theirsData, primary, err := readIn(primaryRoot, file.Path)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s in the primary checkout: %w", file.Path, err)
		}

		switch {
		case primary && bytes.Equal(data, theirsData):
			diff.State = Same
		case primary:
			diff.State = Changed
		default:
			diff.State = Added
		}
		theirs := parse(theirsData)
		for _, key := range mine.order {
			if !theirs.has(key) {
				diff.Added = append(diff.Added, key)
			} else if mine.values[key] != theirs.values[key] {
				diff.Changed = append(diff.Changed, key)
			}
		}
		for _, key := range theirs.order {
			if !mine.has(key) {
				diff.Removed = append(diff.Removed, key)
			}
		}
		if diff.Diverged() && record != nil {
			diff.Archived = record.holds(key, diff.Path, diff.digest)
		}
		report.Files = append(report.Files, diff)
	}
	found, err := templates(git, repo.Worktree)
	if err != nil {
		return nil, err
	}
	for _, template := range found {
		base := path.Base(template)
		dot := strings.LastIndex(base, ".")
		if dot <= 0 || !slices.Contains(templateSegments, strings.ToLower(base[dot+1:])) {
			continue // only `<file>.<marker>` names a file
		}
		target := path.Join(path.Dir(template), base[:dot])
		if name := Classify(path.Base(target)); !name.Env || name.Template || name.Restricted {
			continue // a staging or production file is never wt-env's to complete
		}
		templateData, _, err := readIn(worktree, template)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s in the worktree: %w", template, err)
		}
		fileData, present, err := readIn(worktree, target)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s in the worktree: %w", target, err)
		}
		have := parse(fileData)
		var missing []string
		for _, key := range parse(templateData).order {
			if !have.has(key) {
				missing = append(missing, key)
			}
		}
		if len(missing) > 0 {
			report.Templates = append(report.Templates, Template{template, target, present, missing})
		}
	}
	return report, nil
}

func nonNil(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}
