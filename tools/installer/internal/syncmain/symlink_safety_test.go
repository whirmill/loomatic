package syncmain

// test_bootstrap_symlink_safety.py: the install preserves the repository's files behind legacy (stow-style) links,
// top-level, nested and platform-specific, and keeps machine-local Codex state across repeat syncs.

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/codexcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestBootstrapPreservesRepoFilesBehindLegacySymlinks(t *testing.T) {
	raw, err := os.MkdirTemp("", "bootstrap-symlink-safety-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	fakeHome, nestedHome, platformHome := filepath.Join(root, "home"), filepath.Join(root, "nested-home"),
		filepath.Join(root, "platform-home")
	// A private fixture repository: the legacy links below point into it.
	repo, err := fixture.CopyFixtureRepo(filepath.Join(root, "repo"))
	if err != nil {
		t.Fatal(err)
	}
	ensure := func(condition bool, message string) {
		t.Helper()
		if !condition {
			t.Fatal(message)
		}
	}
	isDir := func(path string) bool { info, err := os.Stat(path); return err == nil && info.IsDir() }
	isFile := func(path string) bool { info, err := os.Stat(path); return err == nil && info.Mode().IsRegular() }
	isLink := func(path string) bool {
		info, err := os.Lstat(path)
		return err == nil && info.Mode()&os.ModeSymlink != 0
	}
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	mkdirs := func(paths ...string) {
		for _, path := range paths {
			if err := os.MkdirAll(path, 0o777); err != nil {
				t.Fatal(err)
			}
		}
	}
	touch := func(path string, text string) {
		mkdirs(filepath.Dir(path))
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, path string) {
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	install := func(home string, packages string) {
		t.Helper()
		// The default components include rex: never run the real Rex CLI (rex skill setup) from a test.
		env := append(os.Environ(), "HOME="+home, "LOOMATIC_REX_AGENT_SETUP=0")
		args := []string{"install", "--yes", "--skip-dependency-install"}
		if packages != "" {
			args = append(args, "--packages", packages)
		}
		if done := runSync(t, repo, env, args...); done.code != 0 {
			t.Fatalf("Bootstrap failed for HOME=%s: %s", home, done.stderr)
		}
	}
	// An opt-in component with a platform-specific target, behind a legacy stow-style symlink.
	harlequinConfig := filepath.Join(repo, "dotfiles/harlequin/.config/harlequin/config.toml")
	harlequinTarget := filepath.Join(platformHome, ".config/harlequin/config.toml")
	if runtime.GOOS == "darwin" {
		harlequinTarget = filepath.Join(platformHome, "Library/Application Support/harlequin/config.toml")
	}

	mkdirs(filepath.Join(fakeHome, ".antidote"), filepath.Join(fakeHome, ".config"), filepath.Join(fakeHome, ".local/bin"),
		filepath.Join(fakeHome, "Library/Application Support"))
	touch(filepath.Join(fakeHome, ".antidote/antidote.zsh"), "")
	link(filepath.Join(repo, "dotfiles/codex/.codex"), filepath.Join(fakeHome, ".codex"))
	link(filepath.Join(repo, "dotfiles/nvim/.config/nvim"), filepath.Join(fakeHome, ".config/nvim"))
	link(filepath.Join(repo, "dotfiles/ssh/.ssh"), filepath.Join(fakeHome, ".ssh"))
	link(filepath.Join(repo, "dotfiles/zsh/.config/zsh"), filepath.Join(fakeHome, ".config/zsh"))
	install(fakeHome, "default,nvim,ssh") // nvim and ssh are opt-in
	for _, relative := range []string{".codex", ".config/nvim", ".config/zsh", ".ssh"} {
		path := filepath.Join(fakeHome, relative)
		ensure(isDir(path), "Expected directory missing after bootstrap: "+path)
		ensure(!isLink(path), "Directory is still a symlink after bootstrap: "+path)
	}
	for _, relative := range []string{".codex/AGENTS.md", ".config/nvim/lua/loomatic/health.lua"} {
		path := filepath.Join(fakeHome, relative)
		ensure(isFile(path), "Expected managed file missing after bootstrap: "+path)
		ensure(!isLink(path), "Managed file is still a symlink after bootstrap: "+path)
	}
	runtimeFiles := []string{".codex/.tmp/plugins/plugins/github/runtime-cache",
		".codex/plugins/cache/openai-curated/github/plugin-cache", ".codex/vendor_imports/local.txt", ".codex/auth.json",
		".codex/history.jsonl", ".codex/state_5.sqlite", ".codex/log/codex-tui.log",
		".codex/sessions/2026/04/16/rollout.jsonl", ".codex/cache/local-tools.json"}
	for _, relative := range runtimeFiles {
		touch(filepath.Join(fakeHome, relative), "")
	}
	touch(filepath.Join(fakeHome, ".local/share/unmanaged-tool/bin/tool"), "")
	link(filepath.Join(fakeHome, ".local/share/unmanaged-tool/bin/tool"), filepath.Join(fakeHome, ".local/bin/local-tool"))
	touch(filepath.Join(fakeHome, ".codex/agents/metis.toml"), "name = \"metis\"\nsource = \"local-user-agent\"\n")
	touch(filepath.Join(fakeHome, ".codex/config.toml"), codexcfg.ManagedMarker+"\n\nmodel = \"local-drift\"\n\n"+
		"[projects.\"/tmp/bootstrap-trusted-workspace\"]\ntrust_level = \"trusted\"\n")
	install(fakeHome, "")
	for _, relative := range runtimeFiles {
		ensure(isFile(filepath.Join(fakeHome, relative)), "Bootstrap removed unmanaged runtime state: "+relative)
	}
	ensure(isLink(filepath.Join(fakeHome, ".local/bin/local-tool")), "Bootstrap removed an unrelated local command symlink")
	ensure(isFile(filepath.Join(fakeHome, ".codex/agents/metis.toml")), "Bootstrap removed a local agent")
	data, _ := os.ReadFile(filepath.Join(fakeHome, ".codex/config.toml"))
	rendered, err := py.LoadsTOML(string(data))
	if err != nil {
		t.Fatal(err)
	}
	ensure(!py.Equal(rendered.Value("model"), "local-drift"), "Bootstrap preserved non-project drift from managed Codex config")
	ensure(py.Equal(py.Dict(py.Dict(rendered.Value("projects")).Value("/tmp/bootstrap-trusted-workspace")).Value("trust_level"),
		"trusted"), "Bootstrap removed managed Codex project trust")
	for _, relative := range []string{"dotfiles/codex/.codex/AGENTS.md", "dotfiles/nvim/.config/nvim/lua/loomatic/statusline.lua"} {
		ensure(exists(filepath.Join(repo, relative)), "Bootstrap removed tracked repo file: "+relative)
	}

	mkdirs(filepath.Join(nestedHome, ".antidote"), filepath.Join(nestedHome, ".config/nvim"),
		filepath.Join(nestedHome, ".local/bin"), filepath.Join(nestedHome, "Library/Application Support"))
	touch(filepath.Join(nestedHome, ".antidote/antidote.zsh"), "")
	for _, name := range []string{"lua", "init.lua", "README.md"} {
		link(filepath.Join(repo, "dotfiles/nvim/.config/nvim", name), filepath.Join(nestedHome, ".config/nvim", name))
	}
	install(nestedHome, "default,nvim") // nvim is opt-in
	ensure(exists(filepath.Join(repo, "dotfiles/nvim/.config/nvim/lua/loomatic/health.lua")),
		"Bootstrap removed tracked repo file in nested symlink scenario")
	for _, name := range []string{"README.md", "init.lua"} {
		ensure(!isLink(filepath.Join(nestedHome, ".config/nvim", name)),
			"Nested repo-backed file symlink was not materialized before bootstrap")
	}
	ensure(!isLink(filepath.Join(nestedHome, ".config/nvim/lua/loomatic/statusline.lua")),
		"Nested repo-backed file under directory sync is still a symlink after bootstrap")

	mkdirs(filepath.Join(platformHome, ".antidote"), filepath.Join(platformHome, ".local/bin"), filepath.Dir(harlequinTarget))
	touch(filepath.Join(platformHome, ".antidote/antidote.zsh"), "")
	link(harlequinConfig, harlequinTarget)
	install(platformHome, "")
	install(platformHome, "harlequin") // opt-in
	ensure(isFile(harlequinConfig), "Bootstrap removed the tracked harlequin config behind the legacy symlink")
	expected, _ := os.ReadFile(harlequinConfig)
	ensure(isFile(harlequinTarget), "harlequin config missing after bootstrap: "+harlequinTarget)
	ensure(!isLink(harlequinTarget), "harlequin config is still a symlink after bootstrap: "+harlequinTarget)
	got, _ := os.ReadFile(harlequinTarget)
	ensure(string(got) == string(expected), "harlequin config does not match repo-managed config after bootstrap")
}
