package checks

// check_stale_paths: the home's configuration naming an absolute path under a package or runtime manager (Homebrew,
// /usr/local, nvm, SDKMAN, pyenv, ...) that no longer exists, and the dangling links in ~/.local/bin. A tool moved to
// mise (#249, #255) leaves such a path behind in a file Loomatic never writes (a credential helper in
// ~/.gitconfig.local, an editor's JDK, a LaunchAgent), where it fails silently. Offline and read-only; it prints the
// file, the line and the path, never the line's text (the files may hold secrets).

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// staleFiles is the configuration files the probe reads, relative to the home; a trailing "/" reads the directory's
// regular files (not recursively).
var staleFiles = []string{
	".zshenv", ".zprofile", ".zshrc", ".zlogin", ".bashrc", ".bash_profile", ".profile", ".config/zsh/",
	".gitconfig", ".gitconfig.local", ".config/git/config", ".ssh/config", ".ssh/config.local",
	".claude/settings.json", ".claude/settings.local.json", ".claude/hooks/", ".codex/config.toml",
	".codex/config.local.toml", ".codex/hooks.json", ".pi/agent/settings.json", ".gemini/settings.json",
	".config/mise/config.toml", ".config/mise/config.local.toml", ".npmrc", "Library/LaunchAgents/",
	"Library/Application Support/Code/User/settings.json", "Library/Application Support/Cursor/User/settings.json",
	".config/Code/User/settings.json", ".config/zed/settings.json",
}

// staleFileLimit skips a larger file: configuration, not data.
const staleFileLimit = 1 << 20

// stalePathRegex matches a manager's absolute path, its home directory spelled as ~, $HOME, ${HOME}, /Users/NAME,
// /home/NAME or home itself.
func stalePathRegex(home string) *regexp.Regexp {
	return regexp.MustCompile(`(?:/opt/homebrew|/home/linuxbrew/\.linuxbrew|/usr/local)/(?:bin|sbin|opt|Cellar)/` +
		`[A-Za-z0-9._+@/-]+|(?:~|\$HOME|\$\{HOME\}|/(?:Users|home)/[^/\s"']+|` + regexp.QuoteMeta(home) + `)/\.(?:nvm|` +
		`sdkman|pyenv|rbenv|rvm|jenv|goenv|nodenv|asdf|volta|fnm|tfenv|terraform\.versions)(?:/[A-Za-z0-9._+@/-]*)?`)
}

// staleGuardRegex is a shell existence test and its operand.
var staleGuardRegex = regexp.MustCompile(`(?:^|[\s\[(!])-[xdefLs]\s+("?[^\s"\]]+)`)

// StalePath is a missing path a configuration file names.
type StalePath struct {
	File string
	Line int // 0: a dangling link, Path its target
	Path string
}

func (s StalePath) String() string {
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
		guarded := map[string]bool{} // a path the file tests itself (`[[ -x PATH ]]`): another platform's, by design
		for _, line := range lines {
			for _, test := range staleGuardRegex.FindAllStringSubmatch(line, -1) {
				for _, match := range pattern.FindAllString(test[1], -1) {
					guarded[strings.TrimRight(match, "/.")] = true
				}
			}
		}
		seen := map[string]bool{}
		for index, line := range lines {
			for _, match := range pattern.FindAllString(line, -1) {
				match = strings.TrimRight(match, "/.")
				key := fmt.Sprint(index, match)
				if seen[key] || guarded[match] {
					continue
				}
				seen[key] = true
				if _, err := os.Stat(staleExpand(home, match)); os.IsNotExist(err) {
					out = append(out, StalePath{file, index + 1, match})
				}
			}
		}
	}
	links, _ := os.ReadDir(filepath.Join(home, ".local/bin"))
	for _, link := range links {
		path := filepath.Join(home, ".local/bin", link.Name())
		if link.Type()&os.ModeSymlink == 0 {
			continue
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			target, _ := os.Readlink(path)
			out = append(out, StalePath{path, 0, target})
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
