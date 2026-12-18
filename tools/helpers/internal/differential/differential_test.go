package differential

// A black-box differential check: every command line runs through the Python script (python3.14 -I -X utf8, or
// HELPERS_PYTHON) and through the Go command (this test binary, made the command by commandVariable) in the same
// fresh fixture; exit code, stdout, stderr and the fixture's observable effects (fake tools' call logs, written
// files) must be the same. It skips where no Python 3.11+ or the Python scripts are absent. The deliberate
// differences of the ports (the messages of a TOML or JSON parse error, a crash's traceback, browser-session's
// configuration path) are left out of the cases: they are listed in the unit's PR.

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

var repo, _ = filepath.Abs("../../../..")

type diffCase struct {
	name    string
	args    []string
	setup   func(dir string) (env []string, cwd string) // the fixture, made again for each side in an empty dir
	observe func(dir string) string                     // the fixture's effects to compare
}

type suite struct {
	command, script, prog string
	cases                 []diffCase
}

func write(t *testing.T, name, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func readOr(name string) string {
	data, err := os.ReadFile(name)
	if err != nil {
		return "<absent>"
	}
	return string(data)
}

func linkSystem(t *testing.T, dir string, tools ...string) {
	for _, tool := range tools {
		found, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(dir, 0o755)
		if err := os.Symlink(found, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
}

func gitIn(t *testing.T, env []string, args ...string) {
	t.Helper()
	command := exec.Command("git", args...)
	command.Env = env
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %q: %v %s", args, err, output)
	}
}

// forward is a loopback listener answering each SOCKS5 greeting with answer.
func forward(t *testing.T, answer []byte) int {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			greeting := make([]byte, 3)
			if count, _ := conn.Read(greeting); count == 3 {
				conn.Write(answer)
			}
			conn.Close()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

// refusedPort is a loopback port nothing listens on, held for the test: a bound socket that never listens refuses
// every connection at once, and no other process can bind the port meanwhile.
func refusedPort(t *testing.T) int {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return name.(*syscall.SockaddrInet4).Port
}

func viaEgress(t *testing.T) suite {
	up, http, refused := forward(t, []byte{5, 0}), forward(t, []byte("HTTP/1.1 400\r\n")), refusedPort(t)
	with := func(extra ...string) func(string) ([]string, string) {
		return func(dir string) ([]string, string) {
			return append([]string{"PATH=" + gokit.SystemPath(), "HOME=" + dir}, extra...), dir
		}
	}
	port := func(number int) string { return "VIA_EGRESS_PORT=" + strconv.Itoa(number) }
	return suite{"via-egress", "tools/helpers/bin/via-egress", "", []diffCase{
		{name: "no arguments", setup: with()},
		{name: "help", args: []string{"--help"}, setup: with()},
		{name: "short help with more", args: []string{"-h", "x"}, setup: with()},
		{name: "port not a number", args: []string{"--check"}, setup: with("VIA_EGRESS_PORT=nope")},
		{name: "port zero", args: []string{"--check"}, setup: with("VIA_EGRESS_PORT=0")},
		{name: "port too big", args: []string{"--check"}, setup: with("VIA_EGRESS_PORT=70000")},
		{name: "port signed", args: []string{"--check"}, setup: with("VIA_EGRESS_PORT=+80")},
		{name: "port quote", args: []string{"--check"}, setup: with("VIA_EGRESS_PORT=it's")},
		{name: "check up named", args: []string{"--check"}, setup: with(port(up), "VIA_EGRESS_SERVICE=egress-x")},
		{name: "check up unnamed", args: []string{"--check"}, setup: with(port(up))},
		{name: "check refused", args: []string{"--check"}, setup: with(port(refused), "VIA_EGRESS_SERVICE=box")},
		{name: "check not socks", args: []string{"--check"}, setup: with(port(http))},
		{name: "run proxied", args: []string{"sh", "-c", `echo "$HTTPS_PROXY $https_proxy $ALL_PROXY $all_proxy ${HTTP_PROXY:-none}"; exit 3`},
			setup: with(port(up))},
		{name: "run refused runs nothing", args: []string{"sh", "-c", "echo ran"}, setup: with(port(refused))},
		{name: "missing command", args: []string{"no-such-command-xyz"}, setup: with(port(up))},
		{name: "check with more", args: []string{"--check", "extra"}, setup: with(port(up))},
		{name: "missing path", args: []string{"/nonexistent/x"}, setup: with(port(up))},
		{name: "directory", args: []string{"/tmp"}, setup: with(port(up))},
	}}
}

const fakeRex = `#!/bin/sh
if [ "$1" = client ]; then
  if [ -n "${FAKE_LS_FAIL:-}" ]; then echo "  server not running  " >&2; exit 1; fi
  printf '%s\n' "$FAKE_CLIENTS"; exit 0
fi
if [ "$1" = -C ] && [ "$3" = do ]; then
  if [ -n "${FAKE_REFUSE:-}" ]; then
    echo "Error: Rex.app is not accepting actions. Turn on Remote Control in its Settings under General." >&2
    exit 0
  fi
  if [ -n "${FAKE_FAIL:-}" ]; then exit 4; fi
  printf '%s %s %s\n' "$2" "$4" "$6" >> "$FAKE_LOG"
  exit 0
fi
exit 2
`

func rexAppSettings(t *testing.T) suite {
	clients := `{"clients": [{"client_id": "client:aaa-mac1", "info": {"kind": "app", "platform": "macos"}},` +
		` {"client_id": "client:bbb-ios2", "info": {"kind": "app", "platform": "ios"}},` +
		` {"client_id": "client:ccc-cli", "info": {"kind": "cli", "platform": "macos"}}, {"client_id": "client:ddd"},` +
		` {"client_id": "client:eee-linux", "info": {"kind": "app", "platform": "linux"}},` +
		` {"client_id": "client:fff", "info": {"kind": "app"}}]}`
	settings := "[mac]\n\"terminal.typography.size\" = 15\n\"themes.dark.palette\" = \"x y\"\nunicode = \"é → ✓\"\n" +
		"ratio = 1.5\nbig = 1e300\nflag = true\nneg = -0.0\n[ios]\n\"terminal.typography.size\" = 13\n"
	with := func(text string, extra ...string) func(string) ([]string, string) {
		return func(dir string) ([]string, string) {
			write(t, filepath.Join(dir, "bin/rex"), fakeRex, 0o755)
			if text != "" {
				write(t, filepath.Join(dir, "app-settings.toml"), text, 0o644)
			}
			env := []string{"PATH=" + gokit.SystemPath(filepath.Join(dir, "bin")), "HOME=" + dir,
				"FAKE_LOG=" + filepath.Join(dir, "log"), "FAKE_CLIENTS=" + clients,
				"REX_APP_SETTINGS=" + filepath.Join(dir, "app-settings.toml")}
			return gokit.With(env, extra...), dir
		}
	}
	observe := func(dir string) string { return readOr(filepath.Join(dir, "log")) }
	managed := "REX_APP_SETTINGS=" + filepath.Join(repo, "dotfiles/rex/.config/rex/app-settings.toml")
	cases := []diffCase{
		{name: "no arguments", setup: with(settings)},
		{name: "help", args: []string{"--help"}, setup: with(settings)},
		{name: "apply help", args: []string{"apply", "--help"}, setup: with(settings)},
		{name: "unknown command", args: []string{"bogus"}, setup: with(settings)},
		{name: "show", args: []string{"show"}, setup: with(settings)},
		{name: "show managed", args: []string{"show"}, setup: with("", managed)},
		{name: "show default path", args: []string{"show"}, setup: with("", "REX_APP_SETTINGS=", "XDG_CONFIG_HOME=/nonexistent//cfg/")},
		{name: "apply", args: []string{"apply"}, setup: with(settings)},
		{name: "apply dry run", args: []string{"apply", "--dry-run"}, setup: with(settings)},
		{name: "apply one client", args: []string{"apply", "--client", "ios2", "--dry-run"}, setup: with(settings)},
		{name: "apply no match", args: []string{"apply", "--client", "nope"}, setup: with(settings)},
		{name: "apply empty client", args: []string{"apply", "--client", ""}, setup: with(settings)},
		{name: "remote control off", args: []string{"apply"}, setup: with(settings, "FAKE_REFUSE=1")},
		{name: "action fails", args: []string{"apply"}, setup: with(settings, "FAKE_FAIL=1")},
		{name: "no apps", args: []string{"apply"}, setup: with(settings, `FAKE_CLIENTS={"clients": []}`)},
		{name: "no clients key", args: []string{"apply"}, setup: with(settings, `FAKE_CLIENTS={}`)},
		{name: "listing not json", args: []string{"apply"}, setup: with(settings, "FAKE_CLIENTS=nope")},
		{name: "listing not an object", args: []string{"apply"}, setup: with(settings, "FAKE_CLIENTS=[1]")},
		{name: "listing fails", args: []string{"apply"}, setup: with(settings, "FAKE_LS_FAIL=1")},
		{name: "list value", args: []string{"show"}, setup: with("[mac]\n\"x\" = [1]\n")},
		{name: "table value", args: []string{"show"}, setup: with("[ios]\nx = {a = 1}\n")},
		{name: "not a table", args: []string{"show"}, setup: with("mac = 1\n")},
		{name: "missing file", args: []string{"apply"}, setup: with("")},
		{name: "directory", args: []string{"show"}, setup: with("", "REX_APP_SETTINGS=/tmp")},
		{name: "not utf-8", args: []string{"show"}, setup: with("[mac]\nx = \"\xff\"\n")},
		{name: "no rex", args: []string{"apply"}, setup: with(settings, "PATH="+gokit.SystemPath())},
		{name: "empty tables", args: []string{"apply"}, setup: with("[mac]\n")},
	}
	for index := range cases {
		cases[index].observe = observe
	}
	return suite{"rex-app-settings", "tools/helpers/bin/rex-app-settings", "", cases}
}

const fakeHeavy = `#!/bin/sh
[ "$1" = "--" ] && shift
LANE_HEAVY_SLOT=fake exec "$@"
`

const fakeTool = `#!/bin/sh
tool=$(basename "$0")
if read -r line; then stdin=open; else stdin=closed; fi
printf '{"tool": "%s", "argv": "%s", "slot": "%s", "cwd": "%s", "stdin": "%s"}\n' \
  "$tool" "$*" "${LANE_HEAVY_SLOT:-}" "$(pwd -P)" "$stdin" >> "$FAKE_LOG"
echo "$tool says hi"
eval "exit \${FAKE_EXIT_$tool:-0}"
`

func wtHydrate(t *testing.T) suite {
	self, _ := os.Executable()
	type options struct {
		files   map[string]string // under the tree; "src:" prefix under the source worktree
		entries string
		user    string
		slot    bool
		noHeavy bool
		noGit   bool
		extra   []string
	}
	with := func(o options) func(string) ([]string, string) {
		return func(dir string) ([]string, string) {
			bin, system, tree, source := filepath.Join(dir, "bin"), filepath.Join(dir, "system"), filepath.Join(dir, "lane tree"),
				filepath.Join(dir, "primary")
			os.MkdirAll(source, 0o755)
			write(t, filepath.Join(bin, "wt"), "#!/bin/sh\n"+fakeWtVariable+"=1 exec '"+self+"' \"$@\"\n", 0o755)
			if !o.noHeavy {
				write(t, filepath.Join(bin, "lane-heavy"), fakeHeavy, 0o755)
			}
			for _, tool := range []string{"pnpm", "npm", "yarn", "uv"} {
				write(t, filepath.Join(bin, tool), fakeTool, 0o755)
			}
			linkSystem(t, system, "git", "basename")
			os.MkdirAll(tree, 0o755)
			if !o.noGit {
				gitIn(t, []string{"PATH=" + gokit.SystemPath(), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1"}, "init", "-q", tree)
			}
			for name, text := range o.files {
				if rest, ok := strings.CutPrefix(name, "src:"); ok {
					write(t, filepath.Join(source, rest), text, 0o644)
				} else {
					write(t, filepath.Join(tree, name), text, 0o644)
				}
			}
			entries, user := o.entries, o.user
			if entries == "" {
				entries = "[]"
			}
			if user == "" {
				user = "{}"
			}
			env := []string{"PATH=" + bin + ":" + system, "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1",
				"FAKE_LOG=" + filepath.Join(dir, "calls.jsonl"), "FAKE_WT_FROM=" + source, "FAKE_WT_ENTRIES=" + entries,
				"FAKE_WT_USER=" + user, "GIT_CEILING_DIRECTORIES=" + dir}
			if o.slot {
				env = append(env, "LANE_HEAVY_SLOT=held")
			}
			return gokit.With(env, o.extra...), tree
		}
	}
	observe := func(dir string) string { return readOr(filepath.Join(dir, "calls.jsonl")) }
	dirEntries := func(names ...string) string {
		var items []string
		for _, name := range names {
			kind := "dir"
			if strings.HasSuffix(name, "=file") {
				name, kind = strings.TrimSuffix(name, "=file"), "file"
			}
			items = append(items, fmt.Sprintf(`{"path": %q, "kind": %q}`, name, kind))
		}
		return "[" + strings.Join(items, ", ") + "]"
	}
	secrets := map[string]string{"src:tools/bin/run": "x", "src:tools/conf/.env": "x", "src:pyenv/pyvenv.cfg": "x",
		"src:cache/data": "x", "src:config/master.key": "x", "src:node_modules/pkg/test/cert.pem": "x",
		"src:keys/.ssh/id": "x"}
	cases := []diffCase{
		{name: "help", args: []string{"--help"}, setup: with(options{})},
		{name: "unknown flag", args: []string{"--bogus"}, setup: with(options{})},
		{name: "from without value", args: []string{"--from"}, setup: with(options{})},
		{name: "under lane-heavy", args: []string{"--no-copy"}, setup: with(options{files: map[string]string{"uv.lock": ""}})},
		{name: "no limiter", args: nil, setup: with(options{noHeavy: true, files: map[string]string{"uv.lock": ""}})},
		{name: "dry run", args: []string{"--dry-run"}, setup: with(options{entries: dirEntries("node_modules"),
			files: map[string]string{"pnpm-lock.yaml": "", "src:node_modules/x": ""}})},
		{name: "copy screened", args: []string{"--from", "main"}, setup: with(options{slot: true,
			entries: dirEntries("tools", "pyenv", "cache", "config", "node_modules", "keys", ".env=file", "deploy.pem=file", "notes=file"),
			user:    `{"step": {"copy-ignored": {"exclude": ["build/", "é"]}}}`, files: secrets})},
		{name: "copy dry run screened", args: []string{"--dry-run", "--no-install"}, setup: with(options{
			entries: dirEntries("tools", "cache"), files: secrets})},
		{name: "user excludes not a list", args: []string{"--no-install"}, setup: with(options{slot: true,
			user: `{"step": {"copy-ignored": {"exclude": "x"}}}`})},
		{name: "nothing selected", args: []string{"--no-install"}, setup: with(options{slot: true})},
		{name: "everything excluded", args: []string{"--no-install"}, setup: with(options{slot: true,
			entries: dirEntries(".venv", "x.key=file")})},
		{name: "source missing", args: []string{"--no-install"}, setup: with(options{slot: true, entries: dirEntries("cache"),
			extra: []string{"FAKE_WT_FROM=relative/dir"}})},
		{name: "pnpm and uv", args: []string{"--no-copy"}, setup: with(options{slot: true,
			files: map[string]string{"pnpm-lock.yaml": "", "uv.lock": "", "go.sum": "", "Cargo.lock": ""}})},
		{name: "yarn berry", args: []string{"--no-copy"}, setup: with(options{slot: true,
			files: map[string]string{"package.json": `{"packageManager": "yarn@4.5.0"}`, "yarn.lock": ""}})},
		{name: "yarn classic", args: []string{"--no-copy"}, setup: with(options{slot: true,
			files: map[string]string{"package.json": `{"packageManager": "yarn@1.22.22"}`, "yarn.lock": ""}})},
		{name: "yarn bad manifest", args: []string{"--no-copy"}, setup: with(options{slot: true,
			files: map[string]string{"package.json": `[`, "yarn.lock": ""}})},
		{name: "no lockfile", args: []string{"--no-copy"}, setup: with(options{slot: true,
			files: map[string]string{"package.json": "{}", "pyproject.toml": ""}})},
		{name: "nothing to install", args: []string{"--no-copy"}, setup: with(options{slot: true})},
		{name: "ambiguous lockfiles", args: nil, setup: with(options{slot: true,
			files: map[string]string{"pnpm-lock.yaml": "", "package-lock.json": ""}})},
		{name: "missing package manager", args: []string{"--no-copy"}, setup: with(options{slot: true,
			files: map[string]string{"bun.lock": "", "npm-shrinkwrap.json": "", "uv.lock": ""},
			extra: []string{"FAKE_EXIT_npm=0"}})},
		{name: "failed install", args: []string{"--no-copy"}, setup: with(options{slot: true,
			files: map[string]string{"pnpm-lock.yaml": "", "uv.lock": ""}, extra: []string{"FAKE_EXIT_pnpm=3"}})},
		{name: "outside a worktree", args: []string{"--no-copy"}, setup: with(options{slot: true, noGit: true})},
	}
	for index := range cases {
		cases[index].observe = observe
	}
	// uv is removed for one case: a package manager missing from PATH.
	missing := cases[len(cases)-3].setup
	cases[len(cases)-3].setup = func(dir string) ([]string, string) {
		env, cwd := missing(dir)
		os.Remove(filepath.Join(dir, "bin/uv"))
		return env, cwd
	}
	return suite{"wt-hydrate", "tools/helpers/bin/wt-hydrate", "", cases}
}

const fakeChecker = `#!/bin/sh
[ "$1" = --version ] && echo "yq (https://github.com/mikefarah/yq/) version v4" && exit 0
echo "$(basename "$0") $*" >> "$FAKE_LOG"
case "$*" in *bad*) echo "$(basename "$0"): defect"; printf 'line\r\nnext\n'; exit 1 ;; *warn*) echo "  a warning  "; exit 0 ;; esac
`

func focusedChecks(t *testing.T) suite {
	type options struct {
		files    map[string]string
		fakes    []string
		tracked  map[string]string
		noOrigin bool
	}
	with := func(o options) func(string) ([]string, string) {
		return func(dir string) ([]string, string) {
			bin, root := filepath.Join(dir, "bin"), filepath.Join(dir, "repo")
			linkSystem(t, bin, "git", "sh", "basename")
			for _, name := range o.fakes {
				write(t, filepath.Join(bin, name), fakeChecker, 0o755)
			}
			env := []string{"PATH=" + bin, "HOME=" + dir, "FAKE_LOG=" + filepath.Join(dir, "calls.log"),
				"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
			gitIn(t, env, "init", "-q", "-b", "main", root)
			write(t, filepath.Join(root, "old.sh"), "#!/bin/sh\n", 0o644)
			for name, text := range o.tracked {
				write(t, filepath.Join(root, name), text, 0o644)
			}
			gitIn(t, env, "-C", root, "add", ".")
			gitIn(t, env, "-C", root, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
				"commit", "-qm", "base")
			if !o.noOrigin {
				gitIn(t, env, "-C", root, "update-ref", "refs/remotes/origin/main", "HEAD")
			}
			for name, text := range o.files {
				write(t, filepath.Join(root, name), text, 0o644)
			}
			return env, root
		}
	}
	observe := func(dir string) string { return readOr(filepath.Join(dir, "calls.log")) }
	mixed := map[string]string{"tool": "#!/usr/bin/env bash\n", "a.yaml": "a: 1\n", ".github/workflows/ci.yml": "on: push\n",
		"chart/templates/x.yaml": "a: {{ .b }}\n", "c.toml": "a = 1\n", "x.py": "pass\n", "warn.yml": "a: 1\n",
		"s.zsh": "echo\n", "z": "#!/bin/zsh\n", "k": "#! /bin/env -S ksh -e\n", "link": "", "d.TOML": "[t]\nb = 'x'\n"}
	all := []string{"shellcheck", "shfmt", "yq", "yamllint", "actionlint", "hadolint", "semgrep"}
	docker := map[string]string{"Dockerfile": "FROM alpine:3\n", "Containerfile": "FROM alpine:3\n",
		"build/app.Dockerfile": "FROM alpine:3\n", "Dockerfile.dev": "# syntax=docker/dockerfile:1\n\nARG BASE=alpine:3\nFROM $BASE\n",
		"Dockerfile.md": "# Notes\n\nFROM here on, prose.\n", "dockerfile.py": "import os\n", "Dockerfile.dev.md": "FROM alpine:3\n",
		"Dockerfile.prod": "  from x\n", "bad.Dockerfile": "FROM alpine:3\n"}
	cases := []diffCase{
		{name: "help", args: []string{"--help"}, setup: with(options{})},
		{name: "both shfmt flags", args: []string{"--shfmt", "--no-shfmt"}, setup: with(options{})},
		{name: "base with paths", args: []string{"--base", "main", "old.sh"}, setup: with(options{})},
		{name: "nothing changed", setup: with(options{fakes: all})},
		{name: "mixed files", setup: with(options{fakes: all, files: mixed})},
		{name: "mixed files without tools", setup: with(options{files: mixed})},
		{name: "failures", setup: with(options{fakes: all, files: map[string]string{"bad.sh": "#!/bin/sh\n", "bad.yml": "a: 1\n"}})},
		{name: "shfmt from the project", args: []string{"a.sh"}, setup: with(options{fakes: all,
			tracked: map[string]string{"Makefile": "fmt:\n\tshfmt -d .\n"}, files: map[string]string{"a.sh": "#!/bin/sh\n"}})},
		{name: "no shfmt flag", args: []string{"--no-shfmt", "./a.sh"}, setup: with(options{fakes: all,
			tracked: map[string]string{"Makefile": "shfmt\n"}, files: map[string]string{"a.sh": "#!/bin/sh\n"}})},
		{name: "shfmt flag", args: []string{"--shfmt", "a.sh"}, setup: with(options{fakes: all, files: map[string]string{"a.sh": "x\n"}})},
		{name: "dockerfiles", setup: with(options{fakes: all, files: docker})},
		{name: "semgrep rules", setup: with(options{fakes: all, files: map[string]string{".semgrep/rules.yml": "rules: []\n",
			".semgrep/rules.py": "import os\n", "a.py": "pass\n", "bad.py": "pass\n"}})},
		{name: "path given", args: []string{"old.sh"}, setup: with(options{fakes: all})},
		{name: "missing path", args: []string{"missing.sh"}, setup: with(options{fakes: all})},
		{name: "empty path", args: []string{""}, setup: with(options{fakes: all})},
		{name: "outside path", args: []string{"/etc/hosts"}, setup: with(options{fakes: all})},
		{name: "bad base", args: []string{"--base", "nope"}, setup: with(options{fakes: all})},
		{name: "base main", args: []string{"--base", "main"}, setup: with(options{fakes: all, files: map[string]string{"n.sh": "x\n"}})},
		{name: "no origin", setup: with(options{fakes: all, noOrigin: true})},
		{name: "many uncovered", setup: with(options{files: func() map[string]string {
			files := map[string]string{}
			for index := range 45 {
				files[fmt.Sprintf("f%02d.txt", index)] = "x\n"
			}
			return files
		}()})},
	}
	for index := range cases {
		cases[index].observe = observe
	}
	// A symbolic link among the changed files is skipped.
	mixedSetup := cases[4].setup
	cases[4].setup = func(dir string) ([]string, string) {
		env, root := mixedSetup(dir)
		os.Remove(filepath.Join(root, "link"))
		os.Symlink("tool", filepath.Join(root, "link"))
		return env, root
	}
	return suite{"focused-checks", "skills/implementation/scripts/focused_checks.py", "focused_checks.py", cases}
}

const fakePlaywright = `#!/bin/sh
if [ "$1" = --version ]; then echo "  ${FAKE_VERSION:-0.1.25}"; exit "${FAKE_VERSION_EXIT:-0}"; fi
echo "ran $1 $2 global=${PWTEST_CLI_GLOBAL_CONFIG:+set} session=${PLAYWRIGHT_CLI_SESSION:-unset} mcp=${PLAYWRIGHT_MCP_X:-unset}"
exit 5
`

func browserSession(t *testing.T) suite {
	with := func(extra ...string) func(string) ([]string, string) {
		return func(dir string) ([]string, string) {
			write(t, filepath.Join(dir, "bin/playwright-cli"), fakePlaywright, 0o755)
			os.MkdirAll(filepath.Join(dir, "tmp"), 0o700)
			env := []string{"PATH=" + gokit.SystemPath(filepath.Join(dir, "bin")), "HOME=" + dir, "TMPDIR=" + filepath.Join(dir, "tmp"),
				"PLAYWRIGHT_CLI_SESSION=shared", "PLAYWRIGHT_MCP_X=1"}
			return gokit.With(env, extra...), dir
		}
	}
	observe := func(dir string) string {
		left, _ := filepath.Glob(filepath.Join(dir, "tmp", "*"))
		return fmt.Sprint(len(left))
	}
	session := func(args ...string) []string { return append([]string{"--session", "task-abc"}, args...) }
	cases := []diffCase{
		{name: "help", args: []string{"--help"}, setup: with()},
		{name: "no arguments", setup: with()},
		{name: "no command", args: session(), setup: with()},
		{name: "bad session name", args: []string{"--session", "ab", "snapshot"}, setup: with()},
		{name: "refused command", args: session("attach", "chrome"), setup: with()},
		{name: "dashed command", args: session("--", "open"), setup: with()},
		{name: "persistent", args: session("open", "--persistent"), setup: with()},
		{name: "session override", args: session("snapshot", "-s"), setup: with()},
		{name: "idle zero", args: []string{"--session", "task-abc", "--idle-timeout-ms", "0", "open"}, setup: with()},
		{name: "idle not int", args: []string{"--session", "task-abc", "--idle-timeout-ms", "x", "open"}, setup: with()},
		{name: "option before command", args: session("--headed", "open"), setup: with()},
		{name: "close", args: session("close"), setup: with()},
		{name: "open", args: session("open", "http://localhost:1"), setup: with()},
		{name: "open version mismatch", args: session("open"), setup: with("FAKE_VERSION=0.1.24")},
		{name: "open version fails", args: session("open"), setup: with("FAKE_VERSION_EXIT=1")},
	}
	for index := range cases {
		cases[index].observe = observe
	}
	return suite{"browser-session", "skills/browser-debug/scripts/browser_session.py", "browser_session.py", cases}
}

func nightlyRerun(t *testing.T) suite {
	const run = "49833261073"
	unacquired := `[{"id": 10, "name": "verify (macos-latest)", "status": "completed", "conclusion": "cancelled", "runner_name": "", "steps": []},` +
		` {"id": 11, "name": "units ü", "status": "completed", "conclusion": "failure", "runner_name": null, "steps": []},` +
		` {"id": 1, "name": "ok", "conclusion": "success", "steps": [{}], "runner_name": "r"}]`
	started := `[{"id": 20, "name": "tests", "conclusion": "failure", "runner_name": "r", "steps": [{"name": "x"}]},` +
		` {"id": 21, "name": null, "conclusion": "timed_out", "runner_name": "", "steps": []}]`
	notes := `[{"annotation_level": "failure", "message": "The job was not acquired by Runner of type hosted even after multiple attempts"}]`
	fakeGh := func(jobs string) string {
		total := strconv.Itoa(strings.Count(jobs, `"id"`))
		return "#!/bin/sh\necho \"$*\" >> \"$GH_LOG\"\ncase \"$*\" in\n" +
			"  'api repos/owner/name/actions/runs/" + run + "') printf '%s' '{\"run_attempt\": '\"${FAKE_ATTEMPT:-1}\"'}' ;;\n" +
			"  *attempts/1/jobs*) printf '%s' '{\"total_count\": " + total + ", \"jobs\": " + jobs + "}' ;;\n" +
			"  *check-runs/*) printf '%s' '" + notes + "' ;;\n" +
			"  'run rerun'*) if [ -n \"$GH_FAIL\" ]; then echo ' HTTP 403 ' >&2; exit 1; fi ;;\nesac\n"
	}
	with := func(jobs string, extra ...string) func(string) ([]string, string) {
		return func(dir string) ([]string, string) {
			write(t, filepath.Join(dir, "bin/gh"), fakeGh(jobs), 0o755)
			env := []string{"PATH=" + gokit.SystemPath(filepath.Join(dir, "bin")), "HOME=" + dir,
				"GH_LOG=" + filepath.Join(dir, "gh.log"), "GITHUB_STEP_SUMMARY=" + filepath.Join(dir, "summary.md")}
			return gokit.With(env, extra...), dir
		}
	}
	observe := func(dir string) string {
		return readOr(filepath.Join(dir, "gh.log")) + "|" + readOr(filepath.Join(dir, "summary.md"))
	}
	args := func(attempt string, more ...string) []string {
		return append([]string{"--repo", "owner/name", "--run-id", run, "--attempt", attempt}, more...)
	}
	cases := []diffCase{
		{name: "help", args: []string{"--help"}, setup: with(unacquired)},
		{name: "no arguments", setup: with(unacquired)},
		{name: "no repository", args: []string{"--run-id", run, "--attempt", "1"}, setup: with(unacquired)},
		{name: "run id not int", args: []string{"--run-id", "x", "--attempt", "1"}, setup: with(unacquired)},
		{name: "rerun", args: args("1"), setup: with(unacquired)},
		{name: "rerun from the environment's repository", args: []string{"--run-id", run, "--attempt", "1"},
			setup: with(unacquired, "GITHUB_REPOSITORY=owner/name")},
		{name: "dry run", args: args("1", "--dry-run"), setup: with(unacquired)},
		{name: "started jobs", args: args("1"), setup: with(started)},
		{name: "green", args: args("1"), setup: with(`[{"id": 1, "name": "ok", "conclusion": "success"}]`)},
		{name: "second attempt", args: args("2"), setup: with(unacquired)},
		{name: "already rerun", args: args("1"), setup: with(unacquired, "FAKE_ATTEMPT=3")},
		{name: "gh fails", args: args("1"), setup: with(unacquired, "GH_FAIL=1")},
		{name: "no summary", args: args("1"), setup: with(unacquired, "GITHUB_STEP_SUMMARY=")},
	}
	for index := range cases {
		cases[index].observe = observe
	}
	return suite{"nightly-rerun", ".github/scripts/nightly_rerun.py", "nightly_rerun.py", cases}
}

func auditCodexProcesses(t *testing.T) suite {
	ps := "  101     1  2048   01:02:03 S    node /x/cliDaemon.js --secret-token=abc\n" +
		"  102   101   512      00:05 R    /bin/zsh -lc playwright-cli list\n" +
		"  103     1  1024 1-02:03:04 Ss   node /x/chrome-devtools-mcp/index.js ü\n" +
		"  104     1   100      00:01 S    node ./server.mjs\n  105 1 7 00:02 S    rg playwright-cli\nshort line\n"
	with := func(output string) func(string) ([]string, string) {
		return func(dir string) ([]string, string) {
			write(t, filepath.Join(dir, "bin/ps"), "#!/bin/sh\nprintf '%s' '"+output+"'\n", 0o755)
			return []string{"PATH=" + gokit.SystemPath(filepath.Join(dir, "bin")), "HOME=" + dir}, dir
		}
	}
	return suite{"audit-codex-processes", "tools/helpers/lib/audit_codex_processes.py", "", []diffCase{
		{name: "census", setup: with(ps)},
		{name: "empty", setup: with("")},
	}}
}

// python is HELPERS_PYTHON, else the first python3.14 or python3 on PATH that is Python 3.11 or later (the scripts'
// floor: tomllib); without one the check skips.
func python(t *testing.T) string {
	if found := os.Getenv("HELPERS_PYTHON"); found != "" {
		return found
	}
	for _, name := range []string{"python3.14", "python3"} {
		found, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if exec.Command(found, "-I", "-c", "import sys; sys.exit(sys.version_info < (3, 11))").Run() == nil {
			return found
		}
	}
	t.Skip("no Python 3.11 or later: no differential check")
	return ""
}

func TestDifferentialAgainstPython(t *testing.T) {
	interpreter := python(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	identical, total := 0, 0
	for _, s := range []suite{viaEgress(t), rexAppSettings(t), wtHydrate(t), focusedChecks(t), browserSession(t),
		nightlyRerun(t), auditCodexProcesses(t)} {
		script := filepath.Join(repo, s.script)
		if _, err := os.Stat(script); err != nil {
			t.Logf("%s is absent: no differential check of %s", s.script, s.command)
			continue
		}
		dir := filepath.Join(gokit.Home(t), "fixture")
		for _, c := range s.cases {
			t.Run(s.command+"/"+c.name, func(t *testing.T) {
				side := func(goSide bool) (int, string, string, string) {
					os.RemoveAll(dir)
					os.MkdirAll(dir, 0o755)
					env, cwd := c.setup(dir)
					env = gokit.With(env, "COLUMNS=80")
					argv := append([]string{interpreter, "-I", "-X", "utf8", script}, c.args...)
					if goSide {
						argv = append([]string{self}, c.args...)
						env = append(env, commandVariable+"="+s.command, progVariable+"="+s.prog)
					}
					command := exec.Command(argv[0], argv[1:]...)
					command.Env, command.Dir = env, cwd
					command.Stdin = strings.NewReader("")
					var stdout, stderr bytes.Buffer
					command.Stdout, command.Stderr = &stdout, &stderr
					err := command.Run()
					code := 0
					var exit *exec.ExitError
					if errors.As(err, &exit) {
						code = exit.ExitCode()
					} else if err != nil {
						t.Fatalf("%v", err)
					}
					observed := ""
					if c.observe != nil {
						observed = c.observe(dir)
					}
					return code, stdout.String(), stderr.String(), observed
				}
				pyCode, pyOut, pyErr, pySeen := side(false)
				goCode, goOut, goErr, goSeen := side(true)
				total++
				if pyCode != goCode || pyOut != goOut || pyErr != goErr || pySeen != goSeen {
					t.Errorf("%q differs\npython exit %d\nstdout %q\nstderr %q\nseen   %q\ngo     exit %d\nstdout %q\nstderr %q\nseen   %q",
						c.args, pyCode, pyOut, pyErr, pySeen, goCode, goOut, goErr, goSeen)
					return
				}
				identical++
			})
		}
	}
	t.Logf("%d of %d invocations identical", identical, total)
}
