package repo

// The port of test_cleanup_doc.py (#312): docs/cleanup.md's commands, run as written (each `sh` block of the page,
// found by a marker it holds) by `sh` in a temporary home: the removals of what the retired installer code would have
// retired (stage 8c, #171) take only what they name, keep what is not theirs and never break a settings file. And no
// runbook or manifest still says the installer retires what no code retires since.

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

var cleanupBlock = regexp.MustCompile("(?ms)^```sh\n(.*?)^```$")

// cleanupBlockOf is the one `sh` block of docs/cleanup.md that holds marker.
func cleanupBlockOf(t *testing.T, marker string) string {
	t.Helper()
	var found []string
	for _, match := range cleanupBlock.FindAllStringSubmatch(readRepo(t, "docs/cleanup.md"), -1) {
		if strings.Contains(match[1], marker) {
			found = append(found, match[1])
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d sh blocks of docs/cleanup.md hold %q", len(found), marker)
	}
	return found[0]
}

type cleanupHome struct {
	t                  *testing.T
	home, scratch, cwd string
	env                []string
}

func newCleanupHome(t *testing.T) *cleanupHome {
	t.Helper()
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Fatal("docs/cleanup.md's settings commands need jq on PATH")
	}
	base := gokit.Home(t)
	h := &cleanupHome{t: t, home: filepath.Join(base, "home"), scratch: filepath.Join(base, "tmp"), cwd: filepath.Join(base, "cwd")}
	for _, directory := range []string{h.home, h.scratch, h.cwd} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.env = []string{"HOME=" + h.home, "TMPDIR=" + h.scratch, "LC_ALL=C", "PATH=" + gokit.SystemPath(filepath.Dir(jq))}
	return h
}

type shResult struct {
	code           int
	stdout, stderr string
}

// run runs script after the page's jqi helper, by sh in the temporary home's environment.
func (h *cleanupHome) run(script string) shResult {
	h.t.Helper()
	command := exec.Command("sh", "-c", cleanupBlockOf(h.t, "jqi() {")+"\n"+script)
	command.Dir, command.Env = h.cwd, h.env
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		h.t.Fatal(err)
	}
	return shResult{code, stdout.String(), stderr.String()}
}

// ok runs script and fails the test unless it exits 0.
func (h *cleanupHome) ok(script string) shResult {
	h.t.Helper()
	result := h.run(script)
	if result.code != 0 {
		h.t.Fatalf("exit %d: %s", result.code, result.stderr)
	}
	return result
}

func (h *cleanupHome) path(relative string) string { return filepath.Join(h.home, relative) }

func (h *cleanupHome) file(relative, text string, mode os.FileMode) string {
	h.t.Helper()
	path := h.path(relative)
	writeFile(h.t, path, text)
	if err := os.Chmod(path, mode); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func (h *cleanupHome) link(relative, target string) string {
	h.t.Helper()
	path := h.path(relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		h.t.Fatal(err)
	}
	return path
}

// writeJSON writes a JSON text (indented, as json.dumps(indent=2) does) with mode 0600.
func (h *cleanupHome) writeJSON(relative, value string) string {
	h.t.Helper()
	var decoded any
	if err := json.Unmarshal([]byte(value), &decoded); err != nil {
		h.t.Fatalf("%s: %v", value, err)
	}
	data, _ := json.MarshalIndent(decoded, "", "  ")
	return h.file(relative, string(data)+"\n", 0o600)
}

// expectJSON fails unless path holds the JSON value of want.
func (h *cleanupHome) expectJSON(path, want string) {
	h.t.Helper()
	var got, expected any
	if err := json.Unmarshal([]byte(readFile(h.t, path)), &got); err != nil {
		h.t.Fatalf("%s: %v", path, err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		h.t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		h.t.Errorf("%s: %s, want %s", path, readFile(h.t, path), want)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		found = append(found, entry.Name())
	}
	return found
}

func TestTheFormerForgeScriptsGoAndTheSkillStays(t *testing.T) {
	// #307: the forge-pr-workflow skill's former Python command (scripts/forge_task.py, scripts/forge/ and its
	// bytecode) goes from every harness's copy; its SKILL.md, a file someone added and other skills stay.
	h := newCleanupHome(t)
	script := cleanupBlockOf(t, `"$skills/forge-pr-workflow/scripts/forge_task.py"`)
	roots := []string{".claude/skills", ".codex/skills", ".pi/agent/skills", ".gemini/config/skills"}
	var kept []string
	for _, skills := range roots {
		for _, relative := range []string{"scripts/forge_task.py", "scripts/forge/__init__.py", "scripts/forge/core.py",
			"scripts/__pycache__/forge_task.cpython-314.pyc", "SKILL.md"} {
			h.file(skills+"/forge-pr-workflow/"+relative, "x\n", 0o644)
		}
		kept = append(kept, h.path(skills+"/forge-pr-workflow/SKILL.md"), h.file(skills+"/implementation/SKILL.md", "x\n", 0o644))
	}
	mine := h.file(".claude/skills/forge-pr-workflow/scripts/mine.sh", "x\n", 0o644)
	h.ok(script)
	for _, skills := range roots[1:] {
		if lexists(h.path(skills + "/forge-pr-workflow/scripts")) {
			t.Errorf("%s: the scripts stay", skills)
		}
	}
	if got := names(t, filepath.Dir(mine)); !slices.Equal(got, []string{"mine.sh"}) {
		t.Errorf("claude's scripts: %v", got)
	}
	for _, path := range kept {
		if !isFile(path) {
			t.Errorf("%s is gone", path)
		}
	}
}

func TestTheGPUKitsPythonCachesGoAndEditedHelpersAreListedOnceGPUProviderIsInstalled(t *testing.T) {
	// #309: a kit's former bytecode cache goes, and each Python helper the sync kept (edited by hand) is named, only
	// where gpu-provider is installed; the helpers themselves, the remote scripts and other files stay.
	h := newCleanupHome(t)
	script := cleanupBlockOf(t, `"$HOME/.local/share/$kit/lib"`)
	lib := h.path(".local/share/vast-llm/lib")
	cache := h.file(".local/share/vast-llm/lib/__pycache__/vast_profiles.cpython-314.pyc", "x\n", 0o644)
	kept := []string{h.file(".local/share/vast-llm/lib/vast_profiles.py", "x\n", 0o644),
		h.file(".local/share/vast-llm/lib/flow.sh", "x\n", 0o644), h.file(".local/share/vast-llm/remote/guard.py", "x\n", 0o644)}
	// Without gpu-provider (a sync that could not build it): the kit still runs its Python, nothing goes.
	if result := h.ok(script); result.stdout != "" || !isFile(cache) {
		t.Errorf("without gpu-provider: %q, cache kept %v", result.stdout, isFile(cache))
	}
	h.file(".local/bin/gpu-provider", "go\n", 0o755)
	if result := h.ok(script); result.stdout != "edited by hand, kept: "+filepath.Join(lib, "vast_profiles.py")+"\n" {
		t.Errorf("stdout %q", result.stdout)
	}
	if lexists(filepath.Dir(cache)) {
		t.Error("the cache stays")
	}
	for _, path := range kept {
		if !isFile(path) {
			t.Errorf("%s is gone", path)
		}
	}
	// #334: loomgpu alone (a home past the release that stops linking gpu-provider) runs them too.
	if err := os.Remove(h.path(".local/bin/gpu-provider")); err != nil {
		t.Fatal(err)
	}
	h.file(".local/share/vast-llm/lib/__pycache__/vast_profiles.cpython-314.pyc", "x\n", 0o644)
	if result := h.ok(script); result.stdout != "" || !isFile(cache) {
		t.Errorf("without loomgpu or gpu-provider: %q", result.stdout)
	}
	h.file(".local/bin/loomgpu", "go\n", 0o755)
	if result := h.ok(script); result.stdout != "edited by hand, kept: "+filepath.Join(lib, "vast_profiles.py")+"\n" ||
		lexists(filepath.Dir(cache)) {
		t.Errorf("with loomgpu: %q, cache kept %v", result.stdout, lexists(cache))
	}
}

func TestTheFormerEngramPythonCLIGoesOnceTheGoHookIsInstalled(t *testing.T) {
	// #306: the Python CLI an earlier sync copied into ~/.local/share/agent-memory goes, and the directory once empty,
	// only where the Go hook is installed; a file someone added there, the Go commands and the memory stores stay.
	h := newCleanupHome(t)
	script := cleanupBlockOf(t, `"$HOME/.local/share/agent-memory"`)
	share := h.path(".local/share/agent-memory")
	former := []string{"engram_memory.py", "agent-memory-hook", "engram_app/__init__.py", "engram_app/store.py",
		"engram_app/__pycache__/store.cpython-314.pyc", "__pycache__/engram_memory.cpython-314.pyc"}
	layOut := func() {
		for _, relative := range former {
			h.file(".local/share/agent-memory/"+relative, "x\n", 0o644)
		}
	}
	store := h.file(".local/share/pi-engram-memory/projects/p/data/engram.db", "db\n", 0o644)
	layOut()
	// Without the Go hook (a sync that could not build it): nothing goes, the former launchers still need it.
	h.ok(script)
	for _, relative := range former {
		if !isFile(filepath.Join(share, relative)) {
			t.Errorf("without the Go hook %s is gone", relative)
		}
	}
	hook := h.file(".local/bin/agent-memory-hook", "go\n", 0o755)
	h.ok(script)
	if lexists(share) {
		t.Error("the former CLI stays")
	}
	layOut()
	h.file(".local/share/agent-memory/mine.txt", "x\n", 0o644)
	h.ok(script)
	if got := names(t, share); !slices.Equal(got, []string{"mine.txt"}) {
		t.Errorf("left: %v", got)
	}
	if !isFile(hook) || !isFile(store) {
		t.Error("the hook or the store is gone")
	}
	// #334: loomem alone (its agent-memory-hook link removed after the compatibility release) is the Go hook too.
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	h.file(".local/bin/loomem", "go\n", 0o755)
	layOut()
	h.ok(script)
	if got := names(t, share); !slices.Equal(got, []string{"mine.txt"}) {
		t.Errorf("with loomem only, left: %v", got)
	}
}

func TestTheFormerMuxPythonGoesOnceLoomuxIsInstalledAndLaneLinksToIt(t *testing.T) {
	// #310: mux's Python library goes, and its directories once empty, only where the loomux binary is installed and
	// `lane` is its link (no launcher or hook still runs the Python); a file someone added there stays.
	h := newCleanupHome(t)
	script := cleanupBlockOf(t, `lib="$HOME/.local/lib/mux"`)
	lib := h.path(".local/lib/mux")
	former := []string{"mux_shared.py", "lane_authority.py", "lane_session.py", "mux_notify.py", "mux_lane/__init__.py",
		"mux_lane/engine.py", "mux_lane/__pycache__/engine.cpython-314.pyc", "__pycache__/mux_shared.cpython-314.pyc"}
	layOut := func() {
		for _, relative := range former {
			h.file(".local/lib/mux/"+relative, "x\n", 0o644)
		}
	}
	allThere := func(when string) {
		for _, relative := range former {
			if !isFile(filepath.Join(lib, relative)) {
				t.Errorf("%s: %s is gone", when, relative)
			}
		}
	}
	layOut()
	lane := h.file(".local/bin/lane", "#!/usr/bin/env python3\n# the former lane\n", 0o755)
	loomux := h.file(".local/bin/loomux", "binary\n", 0o755)
	// loomux built but `lane` still the former launcher (a sync that never linked it): nothing goes.
	h.ok(script)
	allThere("lane still the former launcher")
	if err := os.Remove(lane); err != nil {
		t.Fatal(err)
	}
	h.link(".local/bin/lane", "loomux")
	h.ok(script)
	if lexists(lib) {
		t.Error("the former library stays")
	}
	layOut()
	h.file(".local/lib/mux/mux_lane/mine.txt", "x\n", 0o644)
	h.ok(script)
	var left []string
	_ = filepath.WalkDir(lib, func(path string, _ os.DirEntry, err error) error {
		if err == nil && path != lib {
			left = append(left, rel(t, lib, path))
		}
		return err
	})
	if !slices.Equal(left, []string{"mux_lane", "mux_lane/mine.txt"}) || !isFile(loomux) {
		t.Errorf("left: %v, loomux kept %v", left, isFile(loomux))
	}
	// Without the binary (a Go-less sync): nothing goes.
	layOut()
	if err := os.Remove(loomux); err != nil {
		t.Fatal(err)
	}
	h.ok(script)
	allThere("without loomux")
}

func TestTheFormerMuxConfigMovesOnlyWhereTheLoomuxFileIsAbsent(t *testing.T) {
	// #310 after its compatibility release: each ~/.config/mux file moves to ~/.config/loomux (its mode kept) only where
	// the loomux one does not exist (that one is what loomux reads); a link is left as it is, and the former directory
	// goes once empty.
	h := newCleanupHome(t)
	script := cleanupBlockOf(t, `old="${XDG_CONFIG_HOME:-$HOME/.config}/mux"`)
	h.file(".config/mux/config.toml", "backend = \"rex\"\n", 0o644)
	h.file(".config/mux/notify.toml", "enabled = true\n", 0o600)
	h.file(".config/mux/routing.toml", "# former\n", 0o644)
	h.file(".config/loomux/routing.toml", "# current\n", 0o644)
	h.ok(script)
	if readFile(t, h.path(".config/loomux/config.toml")) != "backend = \"rex\"\n" ||
		readFile(t, h.path(".config/loomux/routing.toml")) != "# current\n" {
		t.Error("the loomux files")
	}
	if info, err := os.Stat(h.path(".config/loomux/notify.toml")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("notify.toml: %v %v", info, err)
	}
	if got := names(t, h.path(".config/mux")); !slices.Equal(got, []string{"routing.toml"}) {
		t.Errorf("left: %v", got)
	}
	if err := os.Remove(h.path(".config/mux/routing.toml")); err != nil {
		t.Fatal(err)
	}
	h.link(".config/mux/config.toml", "/elsewhere/config.toml")
	if err := os.Remove(h.path(".config/loomux/config.toml")); err != nil {
		t.Fatal(err)
	}
	h.ok(script)
	if lexists(h.path(".config/loomux/config.toml")) || !lexists(h.path(".config/mux/config.toml")) {
		t.Error("a link was moved")
	}
	if err := os.Remove(h.path(".config/mux/config.toml")); err != nil {
		t.Fatal(err)
	}
	h.ok(script)
	if lexists(h.path(".config/mux")) {
		t.Error("the empty former directory stays")
	}
}

// The helper.

func TestJqiRewritesInPlaceKeepingTheMode(t *testing.T) {
	h := newCleanupHome(t)
	path := h.writeJSON("settings.json", `{"a": 1, "b": 2}`)
	h.ok("jqi 'del(.a)' '" + path + "'")
	h.expectJSON(path, `{"b": 2}`)
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode().Perm())
	}
	if left := names(t, h.scratch); len(left) > 0 {
		t.Errorf("left in TMPDIR: %v", left)
	}
}

func TestJqiReportsAFailedJqAndLeavesTheFile(t *testing.T) {
	h := newCleanupHome(t)
	path := h.writeJSON("settings.json", `{"a": 1}`)
	before := readFile(t, path)
	result := h.run("jqi '.a |= error(\"no\")' '" + path + "'; echo \"status=$?\"")
	if strings.Contains(result.stdout, "status=0") || !regexp.MustCompile(`status=[1-9]`).MatchString(result.stdout) {
		t.Errorf("stdout %q", result.stdout)
	}
	if readFile(t, path) != before {
		t.Error("the file changed")
	}
	if left := names(t, h.scratch); len(left) > 0 {
		t.Errorf("left in TMPDIR: %v", left)
	}
}

// Claude Code, Antigravity: the single-value removals.

func TestTheEffortPinGoesOnlyAtHigh(t *testing.T) {
	h := newCleanupHome(t)
	command := cleanupBlockOf(t, "CLAUDE_CODE_EFFORT_LEVEL")
	for _, check := range [][2]string{{`{"CLAUDE_CODE_EFFORT_LEVEL": "high", "X": "1"}`, `{"X": "1"}`},
		{`{"CLAUDE_CODE_EFFORT_LEVEL": "max"}`, `{"CLAUDE_CODE_EFFORT_LEVEL": "max"}`}} {
		path := h.writeJSON(".claude/settings.json", `{"env": `+check[0]+`, "model": "m"}`)
		h.ok(command)
		h.expectJSON(path, `{"env": `+check[1]+`, "model": "m"}`)
	}
	path := h.writeJSON(".claude/settings.json", `{"model": "m"}`)
	h.ok(command)
	h.expectJSON(path, `{"model": "m"}`)
}

func TestAntigravityTelemetryGoesOnlyAtFalse(t *testing.T) {
	h := newCleanupHome(t)
	command := cleanupBlockOf(t, "enableTelemetry")
	for _, check := range [][2]string{{`{"enableTelemetry": false, "x": 1}`, `{"x": 1}`},
		{`{"enableTelemetry": true}`, `{"enableTelemetry": true}`}, {`{"x": 1}`, `{"x": 1}`}} {
		path := h.writeJSON(".gemini/antigravity-cli/settings.json", check[0])
		h.ok(command)
		h.expectJSON(path, check[1])
	}
}

func TestAntigravityFormerGroupsGoAndTheRestStays(t *testing.T) {
	h := newCleanupHome(t)
	path := h.writeJSON(".gemini/config/hooks.json", `{"dotfiles-yolo": {"a": 1}, "loomatic-lane-authority": {},
		"loomatic-engram": {"b": 2}, "mine": {"c": 3}}`)
	h.ok(cleanupBlockOf(t, `"dotfiles-yolo"`))
	h.expectJSON(path, `{"loomatic-engram": {"b": 2}, "mine": {"c": 3}}`)
}

// The pinned release directories and their ~/.local/bin links.

func TestReleaseLinksGoOnlyWhileTheyPointIntoTheirRelease(t *testing.T) {
	h := newCleanupHome(t)
	share, bin := h.path(".local/share"), h.path(".local/bin")
	for _, release := range []string{"delta/0.23.0", "glow/3.1.0", "yazi/26.9.1", "lnav/0.14.1"} {
		h.file(".local/share/"+release+"/"+strings.Split(release, "/")[0], "binary\n", 0o644)
	}
	for name, target := range map[string]string{
		"delta": share + "/delta/0.23.0/delta", // absolute, as the archive installer wrote it
		"glow":  "../share/glow/3.1.0/glow",    // relative, by hand
		"yazi":  "/opt/homebrew/bin/yazi",      // a package manager's
		"lnav":  "../share/lnav/9.9/lnav",      // another release
		"jless": "jless-mine",                  // yours
	} {
		h.link(".local/bin/"+name, target)
	}
	h.run(cleanupBlockOf(t, "for release in"))
	if got := names(t, bin); !slices.Equal(got, []string{"jless", "lnav", "yazi"}) {
		t.Errorf("bin: %v", got)
	}
	if got := names(t, share); !slices.Equal(got, []string{"delta", "glow", "lnav", "yazi"}) {
		t.Errorf("share: %v", got)
	}
	if releases := glob(t, share, "*/*"); len(releases) > 0 {
		t.Errorf("releases left: %v", releases)
	}
}

func TestTheTfswitchLinkGoesOnlyWhileItPointsIntoItsMiseInstall(t *testing.T) {
	// The retired tfswitch component (#255): its marker and its mise install go (mise stubbed: the command it runs is
	// recorded), and its ~/.local/bin link only while it points into that install.
	h := newCleanupHome(t)
	command := "mise() { echo \"mise $*\" >> \"$HOME/mise-calls\"; }\n" + cleanupBlockOf(t, "terraform-switcher")
	installs := h.path(".local/share/mise/installs")
	for _, check := range []struct {
		target string
		kept   bool
	}{{installs + "/github-warrensbox-terraform-switcher/1.21.0/tfswitch", false},
		{"/opt/homebrew/bin/tfswitch", true}, {"tfswitch-mine", true}} {
		marker := h.file(".local/state/loomatic/tfswitch.installed", "", 0o644)
		_ = os.Remove(h.path(".local/bin/tfswitch"))
		_ = os.Remove(h.path("mise-calls"))
		link := h.link(".local/bin/tfswitch", check.target)
		h.ok(command)
		if info, err := os.Lstat(link); (err == nil && info.Mode()&os.ModeSymlink != 0) != check.kept {
			t.Errorf("%s: kept %v", check.target, !check.kept)
		}
		if lexists(marker) {
			t.Errorf("%s: the marker stays", check.target)
		}
		if calls := readFile(t, h.path("mise-calls")); calls != "mise uninstall github:warrensbox/terraform-switcher@1.21.0\n" {
			t.Errorf("%s: mise calls %q", check.target, calls)
		}
	}
}

func TestTheK9sLinkGoesOnlyWhileItPointsIntoItsMiseInstall(t *testing.T) {
	// k9s left kubernetes-azure (#610): its mise install goes (mise stubbed: the command it runs is recorded), and its
	// ~/.local/bin link only while it points into that install; a Homebrew k9s, the user's link and a regular file stay.
	h := newCleanupHome(t)
	command := "mise() { echo \"mise $*\" >> \"$HOME/mise-calls\"; }\n" + cleanupBlockOf(t, "aqua-derailed-k9s")
	installs := h.path(".local/share/mise/installs")
	for _, check := range []struct {
		target string
		kept   bool
	}{{installs + "/aqua-derailed-k9s/0.60.0/k9s", false}, {"/opt/homebrew/bin/k9s", true}, {"k9s-mine", true},
		{installs + "/aqua-derailed-k9s-fork/0.60.0/k9s", true}, {"", true}} {
		link := h.path(".local/bin/k9s")
		_ = os.Remove(link)
		_ = os.Remove(h.path("mise-calls"))
		if check.target == "" {
			h.file(".local/bin/k9s", "#!/bin/sh\n", 0o755)
		} else {
			h.link(".local/bin/k9s", check.target)
		}
		h.ok(command)
		if info, err := os.Lstat(link); (err == nil) != check.kept || (check.target != "" && err == nil &&
			info.Mode()&os.ModeSymlink == 0) {
			t.Errorf("%q: kept %v", check.target, !check.kept)
		}
		if calls := readFile(t, h.path("mise-calls")); calls != "mise uninstall aqua:derailed/k9s@0.60.0\n" {
			t.Errorf("%q: mise calls %q", check.target, calls)
		}
	}
}

func TestTheTypescriptLanguageServerLinkGoesOnlyWhileItPointsIntoItsMiseInstall(t *testing.T) {
	// nvim dropped the wrapper for TypeScript 7's own server (#663): the k9s rules, on its npm install. mise installs
	// npm packages in directories with an "~aube~<digest>" suffix.
	h := newCleanupHome(t)
	command := "mise() { echo \"mise $*\" >> \"$HOME/mise-calls\"; }\n" +
		cleanupBlockOf(t, "installs/npm-typescript-language-server")
	const name = "typescript-language-server"
	installs := h.path(".local/share/mise/installs")
	for _, check := range []struct {
		target string
		kept   bool
	}{{installs + "/npm-" + name + "/5.3.0~aube~0/node_modules/.bin/" + name, false}, {"/opt/homebrew/bin/" + name, true},
		{installs + "/npm-typescript/7.1.2~aube~0/node_modules/.bin/tsc", true}, {"", true}} {
		link := h.path(".local/bin/" + name)
		_ = os.Remove(link)
		_ = os.Remove(h.path("mise-calls"))
		if check.target == "" {
			h.file(".local/bin/"+name, "#!/bin/sh\n", 0o755)
		} else {
			h.link(".local/bin/"+name, check.target)
		}
		h.ok(command)
		if _, err := os.Lstat(link); (err == nil) != check.kept {
			t.Errorf("%q: kept %v", check.target, !check.kept)
		}
		if calls := readFile(t, h.path("mise-calls")); calls != "mise uninstall npm:"+name+"@5.3.0\n" {
			t.Errorf("%q: mise calls %q", check.target, calls)
		}
	}
}

// The Codex skill catalog.

func TestTheSkillCatalogGoesWithWhatItsReceiptListsOnly(t *testing.T) {
	h := newCleanupHome(t)
	catalog := h.path(".codex/skill-catalog")
	for _, name := range []string{"a", "b", "keep", "../x"} {
		if err := os.MkdirAll(filepath.Join(catalog, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.writeJSON(".codex/skill-catalog/.dotfiles-managed.json", `{"managed_skill_dirs": ["a", "b", "../x", "", ".", ".."]}`)
	result := h.run(cleanupBlockOf(t, "managed_skill_dirs"))
	if !strings.Contains(result.stderr, "Directory not empty") { // rmdir: what the receipt does not list stays
		t.Errorf("stderr %q", result.stderr)
	}
	if got := names(t, catalog); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("catalog: %v", got)
	}
	if !isDir(h.path(".codex/x")) {
		t.Error("a directory outside the catalog is gone")
	}
}

func TestAReceiptThatNamesItselfGoesLastWithTheCatalog(t *testing.T) {
	h := newCleanupHome(t)
	catalog := h.path(".codex/skill-catalog")
	if err := os.MkdirAll(filepath.Join(catalog, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.writeJSON(".codex/skill-catalog/.dotfiles-managed.json", `{"managed_skill_dirs": [".dotfiles-managed.json", "a"]}`)
	h.ok(cleanupBlockOf(t, "managed_skill_dirs"))
	if lexists(catalog) {
		t.Error("the catalog stays")
	}
}

// Pi's former package directories.

func TestPiFormerPackageDirectoriesGoAndTheShellStaysWhereItWas(t *testing.T) {
	h := newCleanupHome(t)
	packages := h.path(".pi/agent/packages")
	for _, name := range []string{"loomatic-core", "pi-gpu-common", "pi-loomatic-core", "pi-gpu"} {
		if err := os.MkdirAll(filepath.Join(packages, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	result := h.ok(cleanupBlockOf(t, "pi-gpu-common") + "\npwd")
	if got := names(t, packages); !slices.Equal(got, []string{"pi-gpu", "pi-loomatic-core"}) {
		t.Errorf("packages: %v", got)
	}
	if lines := strings.Split(strings.TrimSuffix(result.stdout, "\n"), "\n"); lines[len(lines)-1] != h.cwd {
		t.Error("the command left the caller's directory")
	}
}

// The hooks' former interpreter link.

func (h *cleanupHome) formerInterpreter(make func(path string)) (string, shResult) {
	h.link(".local/lib/loomatic/python3", "/usr/bin/python3")
	former := h.path(".local/lib/dotfiles/python3")
	if err := os.MkdirAll(filepath.Dir(former), 0o755); err != nil {
		h.t.Fatal(err)
	}
	make(former)
	return former, h.run(cleanupBlockOf(h.t, `rmdir -- "$HOME/.local/lib/dotfiles"`))
}

func TestTheFormerInterpreterLinkGoesWhileItPointsWhereTheCurrentOneDoes(t *testing.T) {
	h := newCleanupHome(t)
	former, result := h.formerInterpreter(func(path string) { _ = os.Symlink("/usr/bin/python3", path) })
	if result.code != 0 {
		t.Fatal(result.stderr)
	}
	if lexists(filepath.Dir(former)) {
		t.Error("the former interpreter's directory stays")
	}
}

func TestAnythingElseAtTheFormerInterpreterPathStays(t *testing.T) {
	for name, make := range map[string]func(path string){
		"a link elsewhere":          func(path string) { _ = os.Symlink("/opt/python3/bin/python3", path) },
		"a dangling link elsewhere": func(path string) { _ = os.Symlink("../loomatic/python3.old", path) },
		"a file":                    func(path string) { writeFile(t, path, "mine\n") },
	} {
		h := newCleanupHome(t)
		if former, _ := h.formerInterpreter(make); !lexists(former) {
			t.Errorf("%s: removed though it is not the former link", name)
		}
	}
}

// Claude Code and Codex: the retired scripts' hook entries.

func (h *cleanupHome) hook(script string) string {
	data, _ := json.Marshal(map[string]string{"type": "command",
		"command": fmt.Sprintf("'%s/.local/lib/loomatic/python3' -I '%s/%s'", h.home, h.home, script)})
	return string(data)
}

func TestRetiredHookEntriesGoAndEveryOtherHookStays(t *testing.T) {
	h := newCleanupHome(t)
	advice, guard := h.hook(".local/lib/mux/foreground_advice.py"), h.hook(".local/lib/mux/lane_authority.py")
	unattended := h.hook(".local/lib/herdr/unattended.py")
	formerData, _ := json.Marshal(map[string]string{"type": "command",
		"command": "'" + h.home + "/.local/lib/dotfiles/python3' -I '/x/engram_hook.py'"})
	former := string(formerData)
	mine := `{"type": "command", "command": "my-hook"}`
	prompt := `{"type": "prompt", "prompt": "Is the task done?"}`
	agent := `{"type": "agent", "agent": "reviewer"}`
	hooks := `{"PreToolUse": [{"matcher": "^Bash$", "hooks": [` + advice + `]},
		{"matcher": "^(Bash|Edit)$", "description": "mine", "hooks": [` + mine + `, ` + guard + `, ` + prompt + `]},
		{"matcher": "^Edit$", "hooks": []}],
		"Stop": [{"hooks": [` + unattended + `, ` + former + `]}],
		"SubagentStop": [{"hooks": [` + agent + `]}],
		"SessionStart": [{"hooks": [` + mine + `]}, {"matcher": "x"}]}`
	kept := `{"PreToolUse": [{"matcher": "^(Bash|Edit)$", "description": "mine", "hooks": [` + mine + `, ` + prompt + `]},
		{"matcher": "^Edit$", "hooks": []}],
		"SubagentStop": [{"hooks": [` + agent + `]}],
		"SessionStart": [{"hooks": [` + mine + `]}, {"matcher": "x"}]}`
	claude := h.writeJSON(".claude/settings.json", `{"model": "m", "hooks": `+hooks+`}`)
	codex := h.writeJSON(".codex/hooks.json", `{"hooks": `+hooks+`}`)
	if result := h.ok(cleanupBlockOf(t, "foreground_advice|lane_authority")); result.stderr != "" {
		t.Errorf("stderr %q", result.stderr)
	}
	h.expectJSON(claude, `{"model": "m", "hooks": `+kept+`}`)
	h.expectJSON(codex, `{"hooks": `+kept+`}`)
}

func TestSettingsWithoutAHooksObjectStayAsTheyAre(t *testing.T) {
	h := newCleanupHome(t)
	for _, settings := range []string{`{"model": "m"}`, `{"hooks": null}`, `{"hooks": []}`, `{"hooks": {"Stop": null}}`} {
		claude := h.writeJSON(".claude/settings.json", settings)
		codex := h.writeJSON(".codex/hooks.json", settings)
		h.ok(cleanupBlockOf(t, "foreground_advice|lane_authority"))
		h.expectJSON(claude, settings)
		h.expectJSON(codex, settings)
	}
}

// Pi: the package entries and the dropped models, and a settings.json without the key.

const piSettings = ".pi/agent/settings.json"

func TestPiFormerPackageEntriesGoAndOtherFormsStay(t *testing.T) {
	h := newCleanupHome(t)
	mine := `{"source": "./packages/pi-colab", "extensions": ["colab/index.ts"]}`
	path := h.writeJSON(piSettings, `{"packages": ["./packages/herdr-lane-wait", "./packages/pi-loomatic-core",
		{"source": "./packages/pi-vast", "extensions": []}, `+mine+`, "npm:x"]}`)
	h.ok(cleanupBlockOf(t, ".packages"))
	h.expectJSON(path, `{"packages": ["./packages/pi-loomatic-core", `+mine+`, "npm:x"]}`)
}

func TestPiDroppedModelsGoFromBothKeys(t *testing.T) {
	h := newCleanupHome(t)
	// Sonnet 5.5 goes; Opus 5.5, Opus 5.6 and Sonnet 5.6, the baseline's models, stay in both keys.
	path := h.writeJSON(piSettings, `{"enabledModels": ["zai/glm-5.3", "anthropic/claude-sonnet-5-5", "anthropic/claude-opus-5-5",
		"anthropic/claude-opus-5-6", "anthropic/claude-sonnet-5-6"],
		"modelThinkingLevels": {"anthropic/claude-opus-5": "high", "anthropic/claude-opus-5-5": "high",
		"anthropic/claude-sonnet-5-5": "high", "anthropic/claude-opus-5-6": "high", "anthropic/claude-sonnet-5-6": "high"}}`)
	h.ok(cleanupBlockOf(t, ".enabledModels"))
	h.expectJSON(path, `{"enabledModels": ["anthropic/claude-opus-5-5", "anthropic/claude-opus-5-6", "anthropic/claude-sonnet-5-6"],
		"modelThinkingLevels": {"anthropic/claude-opus-5-5": "high", "anthropic/claude-opus-5-6": "high",
		"anthropic/claude-sonnet-5-6": "high"}}`)
}

func TestPiSettingsWithoutTheKeyStayAsTheyAre(t *testing.T) {
	// A key the settings do not hold is never written (Pi's merge refuses a `null` packages or enabledModels on the
	// next sync), and its absence is no error.
	h := newCleanupHome(t)
	for _, check := range [][2]string{{".packages", `{"theme": "dark"}`}, {".enabledModels", `{"theme": "dark"}`},
		{".enabledModels", `{"enabledModels": ["zai/glm-5.3"]}`},
		{".enabledModels", `{"modelThinkingLevels": {"zai/glm-5.3": "low", "m": "high"}}`}} {
		path := h.writeJSON(piSettings, check[1])
		h.ok(cleanupBlockOf(t, check[0]))
		var kept, settings map[string]any
		_ = json.Unmarshal([]byte(readFile(t, path)), &kept)
		_ = json.Unmarshal([]byte(check[1]), &settings)
		for key, value := range kept {
			if value == nil {
				t.Errorf("%s %s: %s became null", check[0], check[1], key)
			}
		}
		if !slices.Equal(slices.Sorted(maps.Keys(kept)), slices.Sorted(maps.Keys(settings))) {
			t.Errorf("%s %s: keys %v", check[0], check[1], kept)
		}
	}
}

// retiredClaims are what the installer, its probes and its runbooks said the retired code did, which no code does
// since stage 8c (#171): (file, claim), matched with whitespace runs folded to one space.
var retiredClaims = [][2]string{
	{"installer/manifest.toml", "the retired lane authority guard's and foreground advice's hook groups are dropped"},
	{"docs/codex.md", "leave `~/.codex/hooks.json` at the next sync"},
	{"docs/discord.md", "an unedited `~/.local/bin/discord` of the former name moves into the bootstrap backup"},
	{"docs/antigravity.md", "with no retired group"},
	{"tools/installer/internal/checks/antigravity.go", "and no retired group"},
	{"docs/bootstrap.md", "Retirement tests that rebuild formerly installed files from pre-snapshot Git history"},
}

func TestNoRunbookOrManifestSaysTheInstallerStillRetires(t *testing.T) {
	for _, claim := range retiredClaims {
		if strings.Contains(flat(readRepo(t, claim[0])), claim[1]) {
			t.Errorf("%s still says: %s", claim[0], claim[1])
		}
	}
}

// retiredFormerLinks are the former command names whose compatibility release is over (#310: mux and mux-job after
// v0.2.0; #334: the rest after v0.3.0), each with the binary its link ran: no longer installed, refused by that binary,
// and listed in docs/cleanup.md for removal by hand.
var retiredFormerLinks = map[string]string{"mux": "loomux", "mux-job": "loomux", "mux-service": "loomux",
	"herdr-service": "loomux", "herdr-job": "loomux", "agent-memory": "loomem", "pi-memory": "loomem",
	"agent-memory-hook": "loomem", "discord-bot": "loomcord", "gpu-provider": "loomgpu", "gpu-helper": "loomgpu",
	"gpu-bench": "loomgpu", "gpu-eval": "loomgpu", "vast-profiles": "loomgpu", "azure-profiles": "loomgpu",
	"colab-profiles": "loomgpu"}

// #334: every former command name, a go sync root's former_links (kept for one compatibility release) and each retired
// one, is listed in docs/cleanup.md's former command names section, on a line naming the binary it links to, and in
// its removal list: the release after its compatibility release stops installing the link, which then stays until
// removed by hand (nothing removes it automatically).
func TestEveryFormerLinkIsListedInTheCleanupPage(t *testing.T) {
	page := readRepo(t, "docs/cleanup.md")
	start := strings.Index(page, "\n## Former command names")
	if start < 0 {
		t.Fatal("docs/cleanup.md has no ## Former command names section")
	}
	section := page[start+1:]
	if end := strings.Index(section[1:], "\n## "); end >= 0 {
		section = section[:end+1]
	}
	lines := strings.Split(section, "\n")
	block := cleanupBlockOf(t, "<<'FORMER'")
	listed := strings.Split(strings.SplitN(strings.SplitN(block, "<<'FORMER'\n", 2)[1], "\nFORMER", 2)[0], "\n")
	former := map[string]string{}
	for name, binary := range retiredFormerLinks {
		former["~/.local/bin/"+name] = binary
	}
	for _, component := range table(tomlMap(t, "installer/manifest.toml"), "components") {
		config, _ := component.(map[string]any)
		roots, _ := config["sync_roots"].([]map[string]any)
		for _, root := range roots {
			target, _ := root["target"].(string)
			for _, link := range stringList(t, root["former_links"]) {
				former[link] = path.Base(target)
			}
		}
	}
	for link, binary := range former {
		want := []string{"`" + link + "`", "`" + binary + "`"}
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, want[0]) && strings.Contains(line, want[1])
		}) {
			t.Errorf("the former link %s (to %s) is not listed in docs/cleanup.md's former command names", link, binary)
		}
		if !slices.Contains(listed, path.Base(link)+" "+binary) {
			t.Errorf("the former link %s is not in docs/cleanup.md's removal list", link)
		}
	}
}

// #334 (release N+1): the manifest installs none of the retired former names, as a link, a former link, a sync root's
// target, a target or a backup target, in any component.
func TestTheManifestInstallsNoRetiredFormerName(t *testing.T) {
	for name, component := range table(tomlMap(t, "installer/manifest.toml"), "components") {
		config, _ := component.(map[string]any)
		paths := append(stringList(t, config["targets"]), stringList(t, config["backup_targets"])...)
		roots, _ := config["sync_roots"].([]map[string]any)
		for _, root := range roots {
			target, _ := root["target"].(string)
			paths = append(append(append(paths, target), stringList(t, root["links"])...),
				stringList(t, root["former_links"])...)
		}
		for _, item := range paths {
			if _, retired := retiredFormerLinks[path.Base(item)]; retired && strings.HasPrefix(item, "~/.local/bin/") {
				t.Errorf("components.%s installs the retired former name %s", name, item)
			}
		}
	}
}

// #334: the former links' removal takes a former name only while it is still the link to its binary: a link elsewhere,
// a file of yours under the name and every other command stay.
func TestAFormerLinkGoesOnlyWhileItLinksToItsBinary(t *testing.T) {
	h := newCleanupHome(t)
	h.file(".local/bin/loomux", "binary\n", 0o755)
	h.link(".local/bin/mux", "loomux")
	h.link(".local/bin/mux-job", "/elsewhere/mux-job")
	h.file(".local/bin/mux-service", "#!/bin/sh\n# yours\n", 0o755)
	h.link(".local/bin/lane", "loomux")
	h.ok(cleanupBlockOf(t, "<<'FORMER'"))
	if got := names(t, h.path(".local/bin")); !slices.Equal(got, []string{"lane", "loomux", "mux-job", "mux-service"}) {
		t.Errorf("bin: %v", got)
	}
}
