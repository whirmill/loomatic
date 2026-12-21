package checks

// check_stale_paths: the home's configuration naming an absolute path under a package or runtime manager (Homebrew,
// /usr/local, nvm, SDKMAN, pyenv, ...) that no longer exists, and the dangling links in ~/.local/bin and the system's
// shared bin directories (an app's CLI link left when the app was removed, #386). A tool moved to
// mise (#249, #255) leaves such a path behind in a file Loomatic never writes (a credential helper in
// ~/.gitconfig.local, an editor's JDK, a LaunchAgent), where it fails silently. Offline and read-only; it prints the
// file, the line and the path, never the line's text (the files may hold secrets).

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

// staleFiles is the configuration files the probe reads, relative to the home; a trailing "/" reads the directory's
// regular files (not recursively).
var staleFiles = []string{
	".zshenv", ".zprofile", ".zshrc", ".zlogin", ".bashrc", ".bash_profile", ".profile", ".config/zsh/",
	".gitconfig", ".gitconfig.local", ".config/git/config", ".ssh/config", ".ssh/config.local",
	".claude/settings.json", ".claude/settings.local.json", ".claude/hooks/", ".codex/config.toml",
	".codex/config.local.toml", ".codex/hooks.json", ".pi/agent/settings.json", ".gemini/settings.json",
	".gemini/antigravity-cli/settings.json", ".gemini/config/hooks.json",
	".config/mise/config.toml", ".config/mise/config.local.toml", ".npmrc", "Library/LaunchAgents/",
	"Library/Application Support/Code/User/settings.json", "Library/Application Support/Cursor/User/settings.json",
	".config/Code/User/settings.json", ".config/Cursor/User/settings.json", ".config/zed/settings.json",
}

// staleFileLimit skips a larger file: configuration, not data.
const staleFileLimit = 1 << 20

// staleTokenRegex is a run of path characters: a path is matched whole, never inside a longer path or a URL.
var staleTokenRegex = regexp.MustCompile(`[A-Za-z0-9._+@/~${}-]+`)

// stalePathRegex is a whole manager path: Homebrew's, linuxbrew's or /usr/local's executables and kegs, or a runtime
// manager's directory (not a sibling such as ~/.sdkman.bak or ~/.nvmrc) in the home spelled as ~, $HOME, ${HOME},
// /Users/NAME, /home/NAME or home itself. A path with a variable or substitution after that ($pkg, ${v}, $(...)) is
// not a literal one and is not matched.
func stalePathRegex(home string) *regexp.Regexp {
	return regexp.MustCompile(`^(?:(?:/opt/homebrew|/home/linuxbrew/\.linuxbrew|/usr/local)/(?:bin|sbin|opt|Cellar)/` +
		`[A-Za-z0-9._+@-][A-Za-z0-9._+@/-]*|(?:~|\$HOME|\$\{HOME\}|/Users/[^/$~{}]+|/home/[^/$~{}]+|` +
		regexp.QuoteMeta(home) + `)/\.(?:nvm|sdkman|pyenv|rbenv|rvm|jenv|goenv|nodenv|asdf|volta|fnm|tfenv|` +
		`terraform\.versions)(?:/[A-Za-z0-9._+@/-]*)?)$`)
}

// staleGuardRegex is a shell existence test (`[[ -x PATH ]]`, `[ -d PATH ]`, `test -r PATH`, negated or not) and
// its operand; a command's flag (`sh -e PATH`) is not one.
var staleGuardRegex = regexp.MustCompile(`(?:\[\[?|\btest)\s+(?:!\s+)?-[rxdefLsh]\s+"?([^\s"\]]+)`)

// staleComment is a whole-line comment (shell, Git, SSH, TOML, npmrc, JSONC): neither a use nor a guard.
func staleComment(line string) bool {
	line = strings.TrimSpace(line)
	return strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "//")
}

// stalePaths is the manager paths text names, trailing "/" and "." trimmed.
func stalePaths(pattern *regexp.Regexp, text string) []string {
	var out []string
	for _, token := range staleTokenRegex.FindAllString(text, -1) {
		if token = strings.TrimRight(token, "/."); pattern.MatchString(token) {
			out = append(out, token)
		}
	}
	return out
}

// staleLinkDirs is the shared bin directories whose dangling links are reported besides ~/.local/bin (a missing one is
// skipped); a variable for the tests.
var staleLinkDirs = []string{"/usr/local/bin", "/opt/homebrew/bin", "/home/linuxbrew/.linuxbrew/bin"}

// staleLinkOwner is a link's owner when it is not the running user ("": the user's, or unknown); a variable for the
// tests.
var staleLinkOwner = func(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) == os.Getuid() {
		return ""
	}
	id := fmt.Sprint(stat.Uid)
	if account, err := user.LookupId(id); err == nil {
		return account.Username
	}
	return "uid " + id
}

// StalePath is a missing path a configuration file names, or a dangling link.
type StalePath struct {
	File  string
	Line  int // 0: a dangling link, Path its target
	Path  string
	Owner string // a dangling link's owner when not the user: removing it is theirs (sudo rm for root)
}

func (s StalePath) String() string {
	if s.Line == 0 && s.Owner != "" {
		return fmt.Sprintf("%s -> %s (dangling link, owned by %s: its removal needs that account, e.g. sudo rm)",
			s.File, s.Path, s.Owner)
	}
	if s.Line == 0 {
		return fmt.Sprintf("%s -> %s (dangling link)", s.File, s.Path)
	}
	return fmt.Sprintf("%s:%d: %s (missing)", s.File, s.Line, s.Path)
}

// staleExpand resolves the home spellings of a matched path.
func staleExpand(home, path string) string {
	for _, prefix := range []string{"~/", "$HOME/", "${HOME}/"} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			return filepath.Join(home, rest)
		}
	}
	return path
}

// FindStalePaths is the home's stale paths, by file and line.
func FindStalePaths(home string) []StalePath {
	var files []string
	for _, entry := range staleFiles {
		path := filepath.Join(home, entry)
		if !strings.HasSuffix(entry, "/") {
			files = append(files, path)
			continue
		}
		children, _ := os.ReadDir(path)
		for _, child := range children {
			files = append(files, filepath.Join(path, child.Name()))
		}
	}
	pattern := stalePathRegex(home)
	var out []StalePath
	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() || info.Size() > staleFileLimit {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		lines := strings.Split(string(data), "\n")
		// A path the file tests itself, or one below a missing directory it tests, is another platform's by design
		// (`[[ -d PATH ]] && ...`).
		var guarded []string
		for _, line := range lines {
			if staleComment(line) {
				continue
			}
			for _, test := range staleGuardRegex.FindAllStringSubmatch(line, -1) {
				for _, path := range stalePaths(pattern, test[1]) {
					guarded = append(guarded, staleExpand(home, path))
				}
			}
		}
		isGuarded := func(path string) bool {
			for _, guard := range guarded {
				if path == guard {
					return true
				}
				// Below a guarded directory only while that directory is missing (the block does not run here).
				if _, err := os.Stat(guard); strings.HasPrefix(path, guard+"/") && os.IsNotExist(err) {
					return true
				}
			}
			return false
		}
		for index, line := range lines {
			if staleComment(line) {
				continue
			}
			seen := map[string]bool{}
			for _, path := range stalePaths(pattern, line) {
				expanded := staleExpand(home, path)
				if seen[path] || isGuarded(expanded) {
					continue
				}
				seen[path] = true
				if _, err := os.Stat(expanded); os.IsNotExist(err) {
					out = append(out, StalePath{File: file, Line: index + 1, Path: path})
				}
			}
		}
	}
	for _, directory := range append([]string{filepath.Join(home, ".local/bin")}, staleLinkDirs...) {
		links, _ := os.ReadDir(directory) // a missing directory has none
		for _, link := range links {
			path := filepath.Join(directory, link.Name())
			if link.Type()&os.ModeSymlink == 0 {
				continue
			}
			if _, err := os.Stat(path); os.IsNotExist(err) {
				target, _ := os.Readlink(path)
				owner := ""
				if info, err := os.Lstat(path); err == nil {
					owner = staleLinkOwner(info)
				}
				out = append(out, StalePath{File: path, Path: target, Owner: owner})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out
}

// StalePaths is check_stale_paths: exit 1 with one line per stale path, else 0.
func StalePaths(_ []string, deps Deps) int {
	found := FindStalePaths(deps.home())
	for _, stale := range found {
		fmt.Fprintln(deps.Stdout, "[check_stale_paths] "+stale.String())
	}
	if len(found) > 0 {
		fmt.Fprintf(deps.Stderr, "[check_stale_paths] %d stale path(s): point each at the tool's current location "+
			"(a mise tool's ~/.local/bin link, never its versioned install) or remove it (docs/cleanup.md)\n", len(found))
		return 1
	}
	fmt.Fprintln(deps.Stdout, "[check_stale_paths] no stale absolute paths")
	return 0
}
