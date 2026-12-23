// Package clones finds a repository's clone on this machine by its origin, and says where a new one goes (#407).
//
// A clone is matched by its normalized origin (host/owner/repo, or host/group/subgroup/.../repo for a GitLab subgroup;
// lowercase, whatever URL form the remote is written in), never by a directory's name. The clones of a machine are
// the primary checkouts (a .git directory, not a linked worktree's .git file) under its sources root ($SOURCES_ROOT,
// else ~/Sources) at the depth of the origin's path: <root>/<owner>/<repo> for host/owner/repo,
// <root>/<group>/<subgroup>/<repo> for host/group/subgroup/repo (#443). The walk is bounded by that depth (at most
// MaxDepth) and never enters a checkout, a hidden directory or a symbolic link on the way. A new clone goes to
// <root>/<owner>/<repo>, or <root>/<group>/<subgroup>/.../<repo>. Shared by `lane` (its clone locator, `lane clone`)
// and wt-env (#411).
package clones

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

var (
	// schemeForm is scheme://[user@]host[:port]/path, scpForm the scp-like [user@]host:path (no port: Git reads all
	// after the colon as the path, so git@host:2024/group/repo is the group 2024's), bareForm [user@]host/path.
	schemeForm = regexp.MustCompile(`(?i)^([a-z][a-z0-9+.-]*)://(?:([^@/\s]+)@)?([^/:@\s]+)(?::\d+)?/(.+?)(?:\.git)?/*$`)
	scpForm    = regexp.MustCompile(`(?i)^(?:([^@/:\s]+)@)?([^/:@\s]+):(.+?)(?:\.git)?/*$`)
	bareForm   = regexp.MustCompile(`(?i)^(?:([^@/:\s]+)@)?([^/:@\s]+)/(.+?)(?:\.git)?/*$`)
	// remoteName is host/owner/repo: the host never starts with "-" (an SSH option, not a host).
	remoteName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(/[a-z0-9._-]+)+$`)
	// userStart is how an SSH or URL user starts: never with "-" (an SSH option such as -oProxyCommand=…).
	userStart = regexp.MustCompile(`^[A-Za-z0-9_]`)
)

// networkSchemes are the schemes Git fetches from a network by itself (its native transports and its http(s)
// helpers); any other scheme:// runs a git-remote-<scheme> helper, file:// reads this machine.
var networkSchemes = map[string]bool{"https": true, "http": true, "ssh": true, "git": true, "git+ssh": true,
	"ssh+git": true}

// parsed is a remote URL's parts: its scheme ("" for the scp-like and bare forms), user, host and path, and whether
// it is a clone URL (the scheme or scp-like form); ok false for a local path, a file URL or no URL.
type parsed struct {
	scheme, user, host, path string
	cloneForm, ok            bool
}

func parse(url string) parsed {
	url = strings.TrimSpace(url)
	if url == "" || strings.HasPrefix(strings.ToLower(url), "file:") || strings.HasPrefix(url, "/") ||
		strings.HasPrefix(url, ".") || strings.HasPrefix(url, "~") {
		return parsed{}
	}
	if match := schemeForm.FindStringSubmatch(url); match != nil {
		return parsed{match[1], match[2], match[3], match[4], true, true}
	}
	if strings.Contains(url, "://") {
		return parsed{}
	}
	if match := scpForm.FindStringSubmatch(url); match != nil {
		return parsed{"", match[1], match[2], match[3], true, true}
	}
	if match := bareForm.FindStringSubmatch(url); match != nil {
		return parsed{"", match[1], match[2], match[3], false, true}
	}
	return parsed{}
}

// Normalize is host/owner/repo, lowercase, for a network remote URL (https, http, ssh, git, scp-like user@host:path,
// or the bare host/owner/repo form; a port of the scheme form, a user and a .git suffix dropped); "" for a local path,
// a file URL, another scheme (a remote helper's), a host or user that starts with "-", or a "." or ".." segment.
func Normalize(url string) string {
	parts := parse(url)
	if !parts.ok || (parts.scheme != "" && !networkSchemes[strings.ToLower(parts.scheme)]) ||
		(parts.user != "" && !userStart.MatchString(parts.user)) {
		return ""
	}
	name := strings.ToLower(parts.host + "/" + parts.path)
	if !remoteName.MatchString(name) || strings.Contains(name, "..") || slices.Contains(strings.Split(name, "/"), ".") {
		return ""
	}
	return name
}

// Host is a normalized origin's host.
func Host(origin string) string {
	host, _, _ := strings.Cut(origin, "/")
	return host
}

// CloneURL is whether text is a network URL git clones from by itself (scheme://host/path of a network scheme, spelled
// as Git spells it, or [user@]host:path), not a path, the bare host/owner/repo form or a remote helper's URL.
func CloneURL(text string) bool {
	parts := parse(text)
	return parts.cloneForm && (parts.scheme == "" || networkSchemes[parts.scheme]) && Normalize(text) != ""
}

var authority = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*)://([^/\s]*)`)

// HasCredentials is whether a URL carries a secret in its authority: any user of an http(s) URL (a token there is the
// user part) or a user:password of another scheme. The scp-like user@host:path (an SSH user) carries none.
func HasCredentials(url string) bool {
	match := authority.FindStringSubmatch(strings.TrimSpace(url))
	if match == nil {
		return false
	}
	at := strings.LastIndex(match[2], "@")
	if at < 0 {
		return false
	}
	scheme := strings.ToLower(match[1])
	return scheme == "http" || scheme == "https" || strings.Contains(match[2][:at], ":")
}

// Redact is url for a message: the user part of a URL that carries credentials (HasCredentials, or a user:password
// before the host of any other form) replaced by "<redacted>".
func Redact(url string) string {
	url = strings.TrimSpace(url)
	if match := authority.FindStringSubmatch(url); match != nil {
		if at := strings.LastIndex(match[2], "@"); at >= 0 && HasCredentials(url) {
			return match[1] + "://<redacted>" + url[len(match[1])+len("://")+at:]
		}
		return url
	}
	head, _, _ := strings.Cut(url, "/")
	if at := strings.LastIndex(head, "@"); at >= 0 && strings.Contains(head[:at], ":") {
		return "<redacted>" + url[at:]
	}
	return url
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
	out, err := exec.CommandContext(ctx, "git", "-C", path, "config", "--local", "--get", "remote.origin.url").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// IsPrimary is whether path is a primary checkout: its .git is a directory itself (a linked worktree's is a file; a
// symbolic link is neither).
func IsPrimary(path string) bool {
	info, err := os.Lstat(filepath.Join(path, ".git"))
	return err == nil && info.IsDir()
}

// MaxDepth bounds an origin's path below its host, so the locator's walk: GitLab's deepest project path (a
// top-level group, 20 nested subgroups, the project).
const MaxDepth = 22

// visible is a directory entry the zsh glob */*(N/) matches: a directory itself (no link), not hidden.
func visible(entry os.DirEntry) bool {
	return entry.IsDir() && !strings.HasPrefix(entry.Name(), ".")
}

// isCheckout is whether path is a checkout of some repository (any .git entry: a primary's directory, a linked
// worktree's or a submodule's file, a link): never a group directory the locator walks through.
func isCheckout(path string) bool {
	_, err := os.Lstat(filepath.Join(path, ".git"))
	return err == nil
}

// segments is a normalized origin's path below its host: at least owner and repo, at most MaxDepth names. Locate
// matches them by origin, never by name (a clone of owner/.github may be named anything); Destination makes them.
func segments(origin string) ([]string, error) {
	if Normalize(origin) != origin || origin == "" {
		return nil, fmt.Errorf("%q is not a normalized origin (host/owner/repo)", Redact(origin))
	}
	parts := strings.Split(origin, "/")[1:]
	if len(parts) < 2 {
		return nil, fmt.Errorf("%s has no owner and repository (host/owner/repo)", origin)
	}
	if len(parts) > MaxDepth {
		return nil, fmt.Errorf("%s is nested deeper than %d levels below its host", origin, MaxDepth)
	}
	return parts, nil
}

// Depth is how many directories below a sources root a clone of origin sits (its path's names below the host: 2 for
// host/owner/repo, 3 for host/group/subgroup/repo): the depth Locate walks, for a caller that walks elsewhere (forge-task
// finish's scan of a saved machine, a shell command there).
func Depth(origin string) (int, error) {
	parts, err := segments(origin)
	return len(parts), err
}

// Locate is every primary checkout under root at the depth of origin's path (root/*/* for host/owner/repo,
// root/*/*/* for host/group/subgroup/repo) whose normalized origin is origin (itself normalized), in path order.
// The directories on the way are any visible ones (a clone is matched by its origin, never by a name), never a
// checkout, a hidden directory or a symbolic link. A missing root has none; an unreadable root or directory on the
// way is an error, never "none".
func Locate(root, origin string) ([]string, error) {
	parts, err := segments(origin)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	level := []string{root} // the directories whose entries are at the next depth
	for range parts[:len(parts)-1] {
		var next []string
		for _, dir := range level {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return nil, err
			}
			for _, entry := range entries {
				if path := filepath.Join(dir, entry.Name()); visible(entry) && !isCheckout(path) {
					next = append(next, path)
				}
			}
		}
		level = next
	}
	var found []string
	for _, dir := range level {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			if visible(entry) && IsPrimary(path) && Normalize(OriginURL(path)) == origin {
				found = append(found, path)
			}
		}
	}
	sort.Strings(found)
	return found, nil
}

// Destination is where a new clone of origin goes under root: root/<owner>/<repo>, or root/<group>/<subgroup>/.../
// <repo> for a GitLab subgroup's, where Locate finds it. A directory on the way that exists must be a directory
// itself, visible and no checkout: never a symbolic link (the clone would land elsewhere), a file or another
// repository's working tree, where the locator would never find it.
func Destination(root, origin string) (string, error) {
	parts, err := segments(origin)
	if err != nil {
		return "", err
	}
	for _, part := range parts { // owner, every subgroup and repo alike
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return "", fmt.Errorf("%s: %q is no directory name for a clone", origin, part)
		}
	}
	dir := root
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			break // the rest is made by the clone
		}
		switch {
		case err != nil:
			return "", fmt.Errorf("%s: %w", dir, err)
		case info.Mode()&os.ModeSymlink != 0:
			return "", fmt.Errorf("%s is a symbolic link: a clone of %s through it would not be under %s", dir, origin,
				root)
		case !info.IsDir():
			return "", fmt.Errorf("%s is no directory: a clone of %s cannot go under it", dir, origin)
		case isCheckout(dir):
			return "", fmt.Errorf("%s is a checkout: a clone of %s never goes inside another repository's working "+
				"tree", dir, origin)
		}
	}
	return filepath.Join(append([]string{root}, parts...)...), nil
}

// Remote is a named remote of a checkout.
type Remote struct{ Name, URL string }

var remoteURLKey = regexp.MustCompile(`^remote\.(.+)\.url$`)

// Remotes is every remote of the checkout at path with its fetch URL, in configuration order.
func Remotes(path string) ([]Remote, error) {
	ctx, cancel := context.WithTimeout(context.Background(), GitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", path, "config", "--local", "-z", "--get-regexp", `^remote\..*\.url$`).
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
