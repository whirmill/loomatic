// Package clones finds a repository's clone on this machine by its origin, and says where a new one goes (#407).
//
// A clone is matched by its normalized origin (host/owner/repo, lowercase, whatever URL form the remote is written
// in), never by a directory's name. The clones of a machine are the primary checkouts (a .git directory, not a linked
// worktree's .git file) under its sources root's two levels, <root>/<owner>/<repo>: $SOURCES_ROOT, else ~/Sources. A
// new clone goes to <root>/<owner>/<repo>. Shared by `lane` (its clone locator, `lane clone`) and wt-env (#411).
package clones

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	remotePattern = regexp.MustCompile(`(?i)^(?:[a-z][a-z0-9+.-]*://)?(?:[^@/\s]+@)?([^/:\s]+)(?::\d+)?[:/](.+?)(?:\.git)?/*$`)
	remoteName    = regexp.MustCompile(`^[a-z0-9._-]+(/[a-z0-9._-]+)+$`)
	// urlForm is a URL git can clone from a network: scheme://… or the scp-like [user@]host:path.
	urlForm = regexp.MustCompile(`^(?:[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s]+/\S+|(?:[^@/:\s]+@)?[^/:\s]+:[^/\s]\S*)$`)
)

// Normalize is host/owner/repo, lowercase, for a network remote URL (https, ssh, git, scp-like user@host:path, or the
// bare host/owner/repo form; a port, a user and a .git suffix dropped); "" for a local path or a file URL.
func Normalize(url string) string {
	url = strings.TrimSpace(url)
	if url == "" || strings.HasPrefix(url, "file:") || strings.HasPrefix(url, "/") || strings.HasPrefix(url, ".") ||
		strings.HasPrefix(url, "~") {
		return ""
	}
	match := remotePattern.FindStringSubmatch(url)
	if match == nil {
		return ""
	}
	name := strings.ToLower(match[1] + "/" + match[2])
	if !remoteName.MatchString(name) || strings.Contains(name, "..") {
		return ""
	}
	return name
}

// Host is a normalized origin's host.
func Host(origin string) string {
	host, _, _ := strings.Cut(origin, "/")
	return host
}

// CloneURL is whether text is a network URL git clones from (scheme://host/path or [user@]host:path), not a path or the
// bare host/owner/repo form.
func CloneURL(text string) bool {
	return urlForm.MatchString(strings.TrimSpace(text)) && Normalize(text) != ""
}

var authority = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*)://([^/\s]*)`)

// HasCredentials is whether a URL carries a secret in its authority: any user of an http(s) URL (a token there is the
// user part) or a user:password of another scheme. The scp-like user@host:path (an SSH user) carries none.
func HasCredentials(url string) bool {
	match := authority.FindStringSubmatch(strings.TrimSpace(url))
	if match == nil {
		return false
	}
	userinfo, _, found := strings.Cut(match[2], "@")
	if !found {
		return false
	}
	scheme := strings.ToLower(match[1])
	return scheme == "http" || scheme == "https" || strings.Contains(userinfo, ":")
}

// SourcesRoot is this machine's sources root: $SOURCES_ROOT (a leading ~/ expanded), else $HOME/Sources. getenv reads
// the environment (os.Getenv in a command).
func SourcesRoot(getenv func(string) string) (string, error) {
	home := getenv("HOME")
	if root := getenv("SOURCES_ROOT"); root != "" {
		if root == "~" || strings.HasPrefix(root, "~/") {
			if home == "" {
				return "", errors.New("SOURCES_ROOT starts with ~ and HOME is not set")
			}
			root = filepath.Join(home, strings.TrimPrefix(root, "~"))
		}
		if !filepath.IsAbs(root) {
			return "", fmt.Errorf("SOURCES_ROOT=%s is not an absolute path", root)
		}
		return filepath.Clean(root), nil
	}
	if home == "" {
		return "", errors.New("neither SOURCES_ROOT nor HOME is set")
	}
	return filepath.Join(home, "Sources"), nil
}

// GitTimeout bounds each `git config` a lookup runs.
const GitTimeout = 10 * time.Second

// OriginURL is the raw remote.origin.url of the repository at path ("" for none or an unreadable one).
func OriginURL(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), GitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", path, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// IsPrimary is whether path is a primary checkout: its .git is a directory (a linked worktree's is a file).
func IsPrimary(path string) bool {
	info, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil && info.IsDir()
}

// visible is a directory entry the zsh glob */*(N/) matches: a directory itself (no link), not hidden.
func visible(entry os.DirEntry) bool {
	return entry.IsDir() && !strings.HasPrefix(entry.Name(), ".")
}

// Locate is every primary checkout under root/*/* whose normalized origin is origin (itself normalized), in path
// order. A missing root has none; an unreadable root or owner directory is an error, never "none".
func Locate(root, origin string) ([]string, error) {
	if Normalize(origin) != origin || origin == "" {
		return nil, fmt.Errorf("%q is not a normalized origin (host/owner/repo)", origin)
	}
	owners, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var found []string
	for _, owner := range owners {
		if !visible(owner) {
			continue
		}
		repos, err := os.ReadDir(filepath.Join(root, owner.Name()))
		if err != nil {
			return nil, err
		}
		for _, repo := range repos {
			path := filepath.Join(root, owner.Name(), repo.Name())
			if visible(repo) && IsPrimary(path) && Normalize(OriginURL(path)) == origin {
				found = append(found, path)
			}
		}
	}
	sort.Strings(found)
	return found, nil
}

// Destination is where a new clone of origin goes under root: root/<owner>/<repo>. An origin nested deeper than
// host/owner/repo (a GitLab subgroup) has no such place: the locator would never find it there.
func Destination(root, origin string) (string, error) {
	if Normalize(origin) != origin || origin == "" {
		return "", fmt.Errorf("%q is not a normalized origin (host/owner/repo)", origin)
	}
	parts := strings.Split(origin, "/")
	if len(parts) != 3 {
		return "", fmt.Errorf("%s is nested deeper than host/owner/repo: a clone under %s/<owner>/<repo> cannot hold "+
			"it", origin, root)
	}
	for _, part := range parts[1:] {
		if part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return "", fmt.Errorf("%s: %q is no directory name for a clone", origin, part)
		}
	}
	return filepath.Join(root, parts[1], parts[2]), nil
}

// Remote is a named remote of a checkout.
type Remote struct{ Name, URL string }

var remoteURLKey = regexp.MustCompile(`^remote\.(.+)\.url$`)

// Remotes is every remote of the checkout at path with its fetch URL, in configuration order.
func Remotes(path string) ([]Remote, error) {
	ctx, cancel := context.WithTimeout(context.Background(), GitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", path, "config", "-z", "--get-regexp", `^remote\..*\.url$`).
		Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 { // no remote at all
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("git config in %s: %w", path, err)
	}
	var remotes []Remote
	for _, entry := range strings.Split(string(out), "\x00") {
		key, value, ok := strings.Cut(entry, "\n")
		if match := remoteURLKey.FindStringSubmatch(key); ok && match != nil {
			remotes = append(remotes, Remote{match[1], value})
		}
	}
	return remotes, nil
}

// remoteNamePattern is a remote name a clone recreates: no option, refspec or path syntax.
var remoteNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ForgeRemote is whether a remote a new clone of origin copies: a valid name other than origin, a network URL on
// origin's forge (its host) without credentials; never a local path, a file URL or another host (one of the user's
// machines).
func ForgeRemote(remote Remote, origin string) bool {
	normalized := Normalize(remote.URL)
	return remote.Name != "origin" && remoteNamePattern.MatchString(remote.Name) &&
		!strings.HasSuffix(remote.Name, ".lock") && !strings.Contains(remote.Name, "..") && normalized != "" &&
		CloneURL(remote.URL) && !HasCredentials(remote.URL) && Host(normalized) == Host(origin)
}
