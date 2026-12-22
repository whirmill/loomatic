// Package envfiles finds, compares and archives a worktree's development .env files against the primary checkout of
// its repository (issue #411): the shared logic of wt-env (tools/helpers) and of forge-task finish's cleanup guard
// (tools/forge). Files are handled byte for byte; only key names are ever read for reports, and a value is never
// returned, printed or stored (a value's hash is kept in memory only, to tell a changed key).
package envfiles

import (
	"bytes"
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
	env := name == ".env" || strings.HasPrefix(name, ".env.") || (strings.HasSuffix(name, ".env") && name != ".env")
	if !env {
		return Name{}
	}
	lower := strings.ToLower(name)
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
	for _, line := range strings.Split(listing, "\n") {
		if rest, ok := strings.CutPrefix(line, "worktree "); ok {
			repo.Primary = filepath.Clean(strings.TrimRight(rest, "\r"))
			break
		}
	}
	if repo.Primary == "" {
		return nil, errors.New("git worktree list named no primary checkout")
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

// OriginName is the org and repository name of a Git URL (scp-like, URL or path): its last two path parts, `.git`
// trimmed; "" when it has fewer.
func OriginName(url string) (string, string) {
	rest := url
	if index := strings.Index(rest, "://"); index >= 0 {
		rest = rest[index+3:]
		if slash := strings.Index(rest, "/"); slash >= 0 {
			rest = rest[slash+1:]
		} else {
			rest = ""
		}
	} else if colon := strings.Index(rest, ":"); colon >= 0 && !strings.Contains(rest[:colon], "/") {
		rest = rest[colon+1:]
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
	return parts[len(parts)-2], strings.TrimSuffix(parts[len(parts)-1], ".git")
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

// Candidates are root's gitignored, untracked, regular (never a symbolic link) env files that are not templates,
// sorted by path; staging and production ones are included, marked Restricted. Files inside an ignored directory are
// not listed (Git collapses it).
func Candidates(git Git, root string) ([]File, error) {
	listing, err := gitOK(git, root, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil, err
	}
	var files []File
	for _, entry := range strings.Split(listing, "\x00") {
		if entry == "" || strings.HasSuffix(entry, "/") {
			continue
		}
		name := Classify(path.Base(entry))
		if !name.Env || name.Template {
			continue
		}
		if !regular(filepath.Join(root, filepath.FromSlash(entry))) {
			continue
		}
		files = append(files, File{Path: entry, Name: name})
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}

// templates are root's env templates, tracked or not, sorted.
func templates(git Git, root string) ([]string, error) {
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
			if name := Classify(path.Base(entry)); name.Env && name.Template &&
				regular(filepath.Join(root, filepath.FromSlash(entry))) {
				found = append(found, entry)
			}
		}
	}
	slices.Sort(found)
	return found, nil
}

func regular(name string) bool {
	info, err := os.Lstat(name)
	return err == nil && info.Mode().IsRegular()
}

// read is a regular file's bytes, or nil and false when it is absent or not a regular file.
func read(name string) ([]byte, bool) {
	if !regular(name) {
		return nil, false
	}
	data, err := os.ReadFile(name)
	return data, err == nil
}

// Hash is the hex SHA-256 of a file's bytes.
func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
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
// lines); values are hashed, never kept.
func parse(data []byte) parsed {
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
		result.values[key] = sha256.Sum256([]byte(value))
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
	Hash       string   `json:"sha256"`       // the worktree file's
	Archived   bool     `json:"archived"`     // an archive of exactly these bytes exists
	Keys       []string `json:"keys"`         // the worktree file's key names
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
// home locates the archive, to mark what is already archived.
func Compare(git Git, repo *Repo, home string) (*Report, error) {
	files, err := Candidates(git, repo.Worktree)
	if err != nil {
		return nil, err
	}
	record, _ := ReadRecord(home, repo)
	report := &Report{Files: []Diff{}, Templates: []Template{}}
	for _, file := range files {
		data, ok := read(filepath.Join(repo.Worktree, filepath.FromSlash(file.Path)))
		if !ok {
			continue
		}
		mine := parse(data)
		diff := Diff{Path: file.Path, Restricted: file.Name.Restricted, Hash: Hash(data), Keys: nonNil(mine.order),
			Added: []string{}, Changed: []string{}, Removed: []string{}, data: data}
		theirsData, primary := read(filepath.Join(repo.Primary, filepath.FromSlash(file.Path)))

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
			diff.Archived = record.holds(diff.Path, diff.Hash)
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
		if name := Classify(path.Base(target)); !name.Env || name.Template {
			continue
		}
		templateData, _ := read(filepath.Join(repo.Worktree, filepath.FromSlash(template)))
		fileData, present := read(filepath.Join(repo.Worktree, filepath.FromSlash(target)))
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
