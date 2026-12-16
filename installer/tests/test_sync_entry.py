"""installer/sync.py, the installer's entry point since the installer moved into installer/ (#174, stage 7e); the
one-release forwarding stubs it replaced (scripts/bootstrap.py and scripts/render_contracts.py) retired in stage 8a.

sync.py runs on the standard library alone (no uv, no workspace environment: it finds its lib/ from its own path), with
the engine's commands (install, preview, ...) and render-contracts. forge-task finish runs the post-merge command of the
policy (the configuration-only sync, 8.1, #171) on the merged tree, from a noninteractive `zsh -f -c` whose PATH
python3 is 3.9. The former post-merge strings (`--changed-since installed`) retired with that flag (8b, #171).
Hermetic: temporary homes; the commands run from this checkout.
"""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SYNC = ROOT / "installer/sync.py"
# The post-merge command of the forge policy (.agents/forge.toml).
POST_MERGE = ('py="$HOME/.local/lib/loomatic/python3"; [ -x "$py" ] || py=python3; '
              '"$py" installer/sync.py install --yes --skip-dependency-install')
RECORDED = ".local/lib/loomatic/python3"
INSTALL_RECORD = ".local/state/loomatic/installed.json"
PINNED_PYTHON_DIR = ".local/share/loomatic/python"
# The package tools a configuration-only sync must never run: each fake records its call (git only a clone).
PACKAGE_TOOLS = ("uv", "brew", "mise", "npm", "curl", "sudo", "pacman")
FAKE_TOOL = "#!/bin/sh\nprintf '%s\\n' \"{name} $*\" >> '{calls}'\nexit 0\n"
FAKE_GIT = """#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = clone ]; then printf '%s\\n' "git $*" >> '{calls}'; exit 0; fi
done
exec '{real}' "$@"
"""
# Any download through Python's urllib (a release archive's) fails fast instead of reaching the network.
NO_NETWORK = {name: "http://127.0.0.1:9" for name in ("http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
                                                      "all_proxy", "ALL_PROXY")}
# A python3 that runs the script it is given as Python 3.9 would see itself, on the real interpreter: macOS's
# /usr/bin/python3 (the same fake as test_python_hygiene.py's).
FAKE_OLD = """#!/bin/sh
exec '{real}' -c 'import runpy, sys
sys.version_info = (3, 9, 6, "final", 0)
sys.version = "3.9.6 (fake) [Clang]"
sys.argv = sys.argv[2:] if sys.argv[1:2] == ["-B"] else sys.argv[1:]
runpy.run_path(sys.argv[0], run_name="__main__")' "$@"
"""


def tool_path(directory: Path, *tools: str, python3: str | None = None) -> str:
    """A PATH of one directory holding links to `tools` (found on this PATH) and, when given, `python3`: no uv."""
    directory.mkdir(parents=True, exist_ok=True)
    for tool in tools:
        found = shutil.which(tool)
        if found is None:
            raise AssertionError(f"{tool} is not on PATH: these tests need it")
        (directory / tool).symlink_to(found)
    if python3 is not None:
        (directory / "python3").write_text(python3)
        (directory / "python3").chmod(0o755)
    return str(directory)


def run(command: list[str], home: Path, path: str, cwd: Path = ROOT,
        extra: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
    # mise's directories named explicitly under the temporary home: a fake mise is first on PATH, but a real one never
    # reaches the user's ~/.local/share/mise either.
    mise = {"MISE_DATA_DIR": str(home / ".local/share/mise"), "MISE_CACHE_DIR": str(home / ".cache/mise"),
            "MISE_STATE_DIR": str(home / ".local/state/mise"), "MISE_CONFIG_DIR": str(home / ".config/mise")}
    # The Rex and Herdr agent setups off: on macOS the rex component syncs the rex shim, which would run the host's
    # Rex.app CLI.
    agents = {"LOOMATIC_REX_AGENT_SETUP": "0", "LOOMATIC_HERDR_AGENT_SETUP": "0"}
    env = {"HOME": str(home), "PATH": path, "LANG": "C.UTF-8", "PYTHONDONTWRITEBYTECODE": "1", **mise, **agents,
           **(extra or {})}
    return subprocess.run(command, cwd=cwd, env=env, capture_output=True, text=True, timeout=300)


def fake_package_tools(directory: Path, calls: Path) -> str:
    """A directory of fakes for PACKAGE_TOOLS and git (a pass-through but for clone), each recording into `calls`."""
    directory.mkdir(parents=True, exist_ok=True)
    for name in PACKAGE_TOOLS:
        (directory / name).write_text(FAKE_TOOL.format(name=name, calls=calls))
        (directory / name).chmod(0o755)
    real_git = shutil.which("git")
    if real_git is None:
        raise AssertionError("git is not on PATH: these tests need it")
    (directory / "git").write_text(FAKE_GIT.format(calls=calls, real=os.path.realpath(real_git)))
    (directory / "git").chmod(0o755)
    return str(directory)


def upgraded_home(home: Path, overlay: Path, head: str | None) -> dict[str, object]:
    """A home an earlier Loomatic installed, its package artifacts missing (no pinned CPython, no antigen, no Pi
    node_modules): a pinned selection (zsh, git, pi, the claude, codex and antigravity harnesses, herdr and rex, whose
    CLIs, Herdr TUI and Rex Linux server come from the package lists), a remembered overlay whose [selection] still
    names retired dependency names (the AKS toolchain's, the language servers', the editor toolchain's, full, the
    former opt-in tools, a harness CLI's, herdr and herdr-core, the agent toolbelt's agent-checks and uv, which select
    components now), installed opt-ins (ssh;
    semgrep of the dependencies kind; posting, lazydocker, kubernetes-azure, nvim, lsp-extra, toolkit and herdr-app,
    whose packages come from the package lists, lazydocker, kubernetes-azure, lsp-extra, toolkit and herdr-app of the
    dependencies kind; the AKS toolchain's, the language servers', the editor toolchain's, the harness CLIs', the
    agent toolbelt's and the former herdr and rex dependency names still in the record, as an earlier Loomatic took
    them) and the hooks' Python
    recorded on this interpreter.
    Returns the install record."""
    overlay.mkdir()
    (overlay / "loomatic-overlay.toml").write_text(
        'format = 1\n[files]\n"~/.gitconfig.local" = "gitconfig.local"\n[selection]\ndependencies = ["kubernetes-azure", '
        '"kubectl", "lsp", "lsp-go", "lsp-rust", "full", "pandoc", "act", "psql", "redis-cli", "hadolint", "ty", '
        '"bash", "tfswitch", "1password-cli", "dive", "codex-cli", "herdr", "herdr-core", "neovim", "ruff", '
        '"agent-checks", "uv"]\n')
    (overlay / "gitconfig.local").write_text("[user]\n\tname = Overlay Fixture\n")
    record: dict[str, object] = {
        "format": 1, "repo": str(ROOT),
        "components": ["antigravity", "claude", "codex", "git", "herdr", "herdr-app", "kubernetes-azure", "lazydocker",
                       "lsp-extra", "nvim", "pi", "posting", "rex", "semgrep", "ssh", "toolkit", "zsh"],
        "dependencies": ["actionlint", "antigravity-cli", "argocd", "ast-grep", "az-log-analytics", "azure-cli",
                         "c-compiler", "claude-code", "codex-cli", "fd", "fzf", "gh", "git", "glab", "helm", "herdr",
                         "jq", "k9s", "kubectl", "kubelogin", "lsp-go", "lsp-rust", "lsp-web", "neovim", "rex",
                         "ripgrep", "ruff", "semgrep", "shellcheck", "shfmt", "stern", "stylua", "timeout",
                         "tree-sitter", "uv", "yamllint", "yq", "zsh"],
        "pinned_components": ["zsh", "git", "pi", "claude", "codex", "antigravity", "herdr", "rex"],
        "overlay": {"path": str(overlay)}, **({"commit": head} if head else {}),
    }
    (home / INSTALL_RECORD).parent.mkdir(parents=True, exist_ok=True)
    (home / INSTALL_RECORD).write_text(json.dumps(record))
    for name in ("ssh", "semgrep", "posting", "lazydocker", "kubernetes-azure", "nvim", "lsp-extra", "toolkit",
                 "herdr-app"):
        (home / f".local/state/loomatic/{name}.installed").write_text(f"{name} installed by loomatic bootstrap\n")
    (home / RECORDED).parent.mkdir(parents=True, exist_ok=True)
    (home / RECORDED).symlink_to(sys.executable)
    (home / ".gitconfig").write_text("[user]\n\tname = Before The Sync\n")
    return record


# The files that may still name the removed stubs (#171 review): the docs' history of their retirement and the frozen
# hook lines earlier installs wrote (fixtures the first sync must replace). Anything else is a live reference: a command
# that no longer exists.
RETIRED_STUB = re.compile(r"scripts/(bootstrap|render_contracts)\.py")
STUB_HISTORY = {
    "docs/bootstrap.md": "one-release forwarding stubs|removed `scripts/bootstrap.py` stub",
    "installer/tests/hook_fixtures.py": "",
    "installer/tests/test_python_hygiene.py": "",
    "installer/tests/test_sync_entry.py": "",
    "tests/repo/compare_staged_homes.py": "",
}


class RetiredStubTests(unittest.TestCase):
    def test_nothing_runs_the_removed_forwarding_stubs(self) -> None:
        found = subprocess.run(["git", "grep", "-n", "-E", RETIRED_STUB.pattern], cwd=ROOT, capture_output=True,
                               text=True, check=False)
        self.assertIn(found.returncode, (0, 1), found.stderr)
        live = []
        for line in found.stdout.splitlines():
            path, _, text = line.partition(":")
            history = STUB_HISTORY.get(path)
            if history is None or (history and not re.search(history, text.partition(":")[2])):
                live.append(line)
        self.assertEqual(live, [], "a live reference to a removed forwarding stub: name installer/sync.py")


class SyncEntryTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="sync-entry-")
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        # git, as on any machine; no uv, so nothing outside the standard library can be reached.
        self.path = tool_path(self.base / "bin", "git", "sh", "env")
        self.assertIsNone(shutil.which("uv", path=self.path))

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def sync(self, *args: str) -> subprocess.CompletedProcess[str]:
        # -I -S: no site-packages (the workspace's editable loomatic-installer), no PYTHONPATH, no script directory.
        return run([sys.executable, "-I", "-S", str(SYNC), *args], self.home, self.path)

    def assert_antigen_manual_step(self, stdout: str) -> None:
        """One line names antigen as a manual step with the documented command: bin/antigen.zsh at the pinned commit,
        checked against its sha256 (docs/bootstrap.md, antigen)."""
        named = [line for line in stdout.splitlines() if line.startswith("[bootstrap] Manual step: antigen ")]
        self.assertEqual(len(named), 1, stdout[-4000:])
        self.assertIn("/235311dbd282bd18dce1e965b3e9ffb13af04da2/bin/antigen.zsh", named[0])
        self.assertIn("0f4e32690e75ec2839dacfc2f63447a2a1fe80767f24a1210fa318ff2ae5035e", named[0])

    def test_sync_installs_on_the_standard_library_alone_without_uv(self) -> None:
        result = self.sync("install", "--yes", "--skip-dependency-install", "--components", "git",
                           "--home", str(self.home))
        self.assertEqual(result.returncode, 0, result.stdout[-3000:] + result.stderr[-3000:])
        self.assertTrue((self.home / ".gitconfig").is_file())
        self.assertTrue((self.home / ".local/bin/git-ff-default").is_file())
        record = json.loads((self.home / INSTALL_RECORD).read_text())
        self.assertEqual(record["components"], ["git"])
        self.assertEqual(record["repo"], str(ROOT))

    def test_sync_previews_and_renders_the_contracts(self) -> None:
        preview = self.sync("preview", "--components", "git", "--format", "json")
        self.assertEqual(preview.returncode, 0, preview.stderr)
        self.assertIn("git", json.dumps(json.loads(preview.stdout)))
        self.assertFalse((self.home / INSTALL_RECORD).exists(), "a preview wrote an install record")
        checked = self.sync("render-contracts")
        self.assertEqual(checked.returncode, 0, checked.stderr)
        printed = self.sync("render-contracts", "--print", "claude")
        self.assertEqual(printed.returncode, 0, printed.stderr)
        self.assertEqual(printed.stdout, (ROOT / "dotfiles/claude/.claude/CLAUDE.md").read_text())

    def test_sync_verify_runs_the_runtime_probes_on_the_standard_library_alone(self) -> None:
        # No harness on this PATH: every probe of installer/checks is reported skipped, never passing, and verify
        # passes (stage 7f; it replaced check_all.py --changed --runtime-only).
        verify = self.sync("verify")
        self.assertEqual(verify.returncode, 0, verify.stdout + verify.stderr)
        self.assertEqual(verify.stdout.splitlines()[-1],
                         "[verify] passed (runtime checks passed: none; skipped (not passing): pi, claude, worktrunk, "
                         "herdr, antigravity, rex)")
        # --changed selects by the changes since REF: an unknown ref is refused with its own exit.
        unknown = self.sync("verify", "--changed", "no-such-ref-for-verify")
        self.assertEqual(unknown.returncode, 2, unknown.stdout + unknown.stderr)
        self.assertIn("cannot list the changes since no-such-ref-for-verify", unknown.stderr)

    def test_the_runtime_probes_reach_the_engine_on_a_bare_interpreter(self) -> None:
        # The probes left scripts/ for installer/checks (#174); run by hand on any python3 (-I -S: no workspace
        # environment, no PYTHONPATH; their own directory first, as for a script) they still import the engine's
        # modules they use. Loaded under another name, their checks do not run.
        guarded = [path for path in sorted((ROOT / "installer/checks").glob("check_*.py"))
                   if 'if __name__ == "__main__":' in path.read_text()]
        self.assertGreaterEqual(len(guarded), 6, guarded)
        code = "import os, runpy, sys; sys.path.insert(0, os.path.dirname(sys.argv[1])); runpy.run_path(sys.argv[1], run_name='probe')"
        for probe in guarded:
            with self.subTest(probe=probe.name):
                loaded = run([sys.executable, "-I", "-S", "-B", "-c", code, str(probe)], self.home, self.path)
                self.assertEqual(loaded.returncode, 0, loaded.stderr[-2000:])

    def test_the_pi_sdk_probes_import_files_that_exist(self) -> None:
        # The Node probes left scripts/ for installer/checks (#174): each relative import (the Pi test kit's
        # pi_sdk.mjs and lane_markers.mjs) still names a file, and each repository root they derive is the checkout.
        probes = sorted((ROOT / "installer/checks").glob("check_*.mjs"))
        # Seven when they moved (#174); check_vast_llm.mjs and check_colab_llm.mjs are one probe since #227.
        self.assertGreaterEqual(len(probes), 6, probes)
        for probe in probes:
            with self.subTest(probe=probe.name):
                text = probe.read_text()
                imports = re.findall(r"""from\s+['"](\.{1,2}/[^'"]+)['"]""", text)
                self.assertTrue(imports, "no relative import")
                for relative in imports:
                    self.assertTrue((probe.parent / relative).resolve().is_file(), relative)
                for relative in re.findall(r"""new URL\(\s*['"](\.{1,2}/[^'"]*)['"]\s*,\s*import\.meta\.url""", text):
                    self.assertEqual((probe.parent / relative).resolve(), ROOT, relative)
                for relative in re.findall(r"""fileURLToPath\(import\.meta\.url\)\),\s*['"](\.\.[^'"]*)['"]\)""", text):
                    self.assertEqual((probe.parent / relative).resolve(), ROOT, relative)

    def test_the_policy_post_merge_is_the_configuration_only_sync(self) -> None:
        # From 8.1 (#171) forge-task finish runs the configuration-only sync: the recorded-Python prefix stays.
        command = tomllib.loads((ROOT / ".agents/forge.toml").read_text())["post_merge"]["command"]
        self.assertEqual(command, POST_MERGE)

    def test_every_post_merge_command_syncs_the_recorded_selection_with_no_package_effect(self) -> None:
        # The post-merge string a finish runs (the policy before the merge), as forge-task runs it: a
        # noninteractive `zsh -f -c` whose PATH python3 is 3.9, fakes of the package tools first on PATH recording
        # any call, on an upgraded home whose package artifacts are missing.
        head = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "--verify", "--quiet", "HEAD"],
                              capture_output=True, text=True).stdout.strip() or None
        calls = self.base / "calls.log"
        old = tool_path(self.base / "old-bin", "zsh", "sh", "env",
                        python3=FAKE_OLD.format(real=os.path.realpath(sys.executable)))
        path = os.pathsep.join((fake_package_tools(self.base / "fakes", calls), old))
        probe = self.base / "probe.py"
        probe.write_text("import sys\nprint(tuple(sys.version_info[:2]))\n")
        self.assertEqual(run(["python3", str(probe)], self.home, path).stdout.strip(), "(3, 9)")
        pin = (ROOT / ".python-version").read_text().strip()
        for name, shell_command, program in (("policy", POST_MERGE, "sync"),):
            with self.subTest(command=name):
                home = self.base / f"home-{name.replace(' ', '-')}"
                home.mkdir()
                record = upgraded_home(home, self.base / f"overlay-{name.replace(' ', '-')}", head)
                calls.unlink(missing_ok=True)
                done = run(["zsh", "-f", "-c", shell_command], home, path, extra=NO_NETWORK)
                output = done.stdout + done.stderr
                self.assertEqual(done.returncode, 0, output[-4000:])
                self.assertFalse(calls.exists() and calls.read_text(), calls.read_text() if calls.exists() else "")
                # The configuration synced: the pinned selection, both installed opt-ins and the remembered overlay,
                # with a backup of the file it replaced.
                for relative, source in ((".gitconfig", "dotfiles/git/.gitconfig"), (".zshrc", "dotfiles/zsh/.zshrc"),
                                         (".ssh/config", "dotfiles/ssh/.ssh/config")):
                    self.assertEqual((home / relative).read_bytes(), (ROOT / source).read_bytes(), relative)
                self.assertTrue((home / ".pi/agent/AGENTS.md").is_file())
                # The installed opt-in of the dependencies kind stays selected: its shared skill is synced.
                self.assertTrue((home / ".pi/agent/skills/semgrep/SKILL.md").is_file())
                self.assertIn("Overlay Fixture", (home / ".gitconfig.local").read_text())
                backups = [item for item in (home / ".local/state/loomatic/backups").rglob(".gitconfig")
                           if item.is_file() and "Before The Sync" in item.read_text()]
                self.assertEqual(len(backups), 1, output[-4000:])
                # No package effect: no pinned CPython, no antigen, no Pi package dependencies.
                self.assertFalse((home / PINNED_PYTHON_DIR).exists())
                self.assertFalse((home / ".antigen/antigen.zsh").exists())
                self.assertEqual(list((home / ".pi").rglob("node_modules")), [])
                self.assertEqual(os.readlink(home / RECORDED), sys.executable)
                # The record keeps the machine's selection.
                kept = json.loads((home / INSTALL_RECORD).read_text())
                for key in ("pinned_components", "overlay"):
                    self.assertEqual(kept.get(key), record.get(key), key)
                # Its components, and the agent-shell component its former toolbelt dependencies show it has (the
                # pinned harnesses imply it; adopts_dependencies).
                self.assertEqual(kept["components"], sorted([*record["components"], "agent-shell"]))  # type: ignore[list-item]
                # but not the AKS toolchain's, the language servers', the editor toolchain's, the harness CLIs', the
                # agent toolbelt's, semgrep's, herdr's and rex's, git's, zsh's or Worktrunk's former dependency names:
                # the manifest no longer has them.
                self.assertEqual(kept["dependencies"], [])
                installed = next(line for line in done.stdout.splitlines() if "Installed opt-in components" in line)
                self.assertIn(" agent-shell,", installed)
                self.assertTrue((home / ".config/posting/config.yaml").is_file())
                # The overlay's former AKS dependency names select the kubernetes-azure component instead, each with
                # one deprecation line (docs/bootstrap.md, "Package sources").
                for former in ("kubernetes-azure", "kubectl"):
                    self.assertEqual(done.stderr.count(f"[bootstrap] Deprecated: overlay: [selection] dependencies: "
                                                       f"{former!r} is no longer a dependency"), 1, done.stderr)
                # The component (installed here) is synced and its package-list entries are skipped, not installed.
                self.assertIn("[bootstrap] kubernetes-azure syncs no files", done.stdout)
                self.assertIn("aqua:Azure/kubelogin", "".join(line for line in done.stdout.splitlines()
                                                             if "package lists skipped" in line))
                self.assertTrue((home / ".config/nvim/init.lua").is_file())
                # The overlay's former dependency names still load: one deprecation line each, the components they
                # moved to (nvim, lsp-extra) synced, lsp-rust (now a manual step) selecting nothing.
                for former in ("lsp", "lsp-go", "lsp-rust"):
                    self.assertEqual(done.stderr.count(f"[bootstrap] Deprecated: overlay: [selection] dependencies: "
                                                       f"{former!r} is no longer a dependency"), 1, done.stderr)
                self.assertIn("'lsp-rust' is no longer a dependency: it is a documented manual step", done.stderr)
                self.assertIn("'herdr-core' is no longer a dependency: it is a documented manual step", done.stderr)
                # The Herdr TUI and the Rex Linux server are package-list entries now: the herdr component's
                # configuration syncs, the binaries are skipped (no ~/.local/bin link, no mise), and the herdr-app
                # component stays installed (its marker) with nothing to install.
                self.assertEqual(done.stderr.count("[bootstrap] Deprecated: overlay: [selection] dependencies: 'herdr' "
                                                   "is no longer a dependency"), 1, done.stderr)
                self.assertTrue((home / ".config/herdr/config.toml").is_file())
                for name in ("herdr", "herdr-core", "hc"):
                    self.assertFalse(os.path.lexists(home / ".local/bin" / name), name)
                # rex: on Linux the server binary, skipped (no link); on macOS the rex component's shim (a synced
                # file, never a link into mise) in front of Rex.app's CLI.
                rex = home / ".local/bin/rex"
                if sys.platform == "darwin":
                    self.assertFalse(rex.is_symlink())
                    self.assertEqual(rex.read_bytes(), (ROOT / "tools/helpers/bin/rex").read_bytes())
                else:
                    self.assertFalse(os.path.lexists(rex))
                # The agent setups stayed off (the test's environment): no host Rex.app or Herdr is run.
                self.assertIn("Rex agent setup skipped: LOOMATIC_REX_AGENT_SETUP=0", done.stdout)
                self.assertIn("Herdr agent setup skipped: LOOMATIC_HERDR_AGENT_SETUP=0", done.stdout)
                self.assertTrue((home / ".local/state/loomatic/herdr-app.installed").is_file())
                self.assertIn("herdr-app", kept["components"])
                # The overlay's retired dependency names load: one deprecation line each, naming the new spelling.
                retired = [line for line in done.stderr.splitlines() if line.startswith("[bootstrap] Deprecated: ")]
                self.assertEqual(len(retired), 23, retired)
                for former in ("agent-checks", "uv"):
                    self.assertIn(f"[bootstrap] Deprecated: overlay: [selection] dependencies: {former!r} is no longer "
                                  "a dependency: the package lists install it with the component agent-shell", done.stderr)
                self.assertIn("'codex-cli' is no longer a dependency: the package lists install it with the component "
                              "codex", done.stderr)
                for former in ("neovim", "ruff"):
                    self.assertIn(f"[bootstrap] Deprecated: overlay: [selection] dependencies: {former!r} is no longer "
                                  "a dependency: the package lists install it with the component nvim", done.stderr)
                # One line per skipped effect, naming the explicit command; the package lists' steps (brew bundle,
                # the distro-package check, mise install, uv tool install) are one effect.
                skipped = [line for line in done.stdout.splitlines() if line.startswith("[bootstrap] Configuration only: ")]
                for effect in ("dependency installation", f"CPython {pin}", "npm ci", "package lists"):
                    named = [line for line in skipped if effect in line]
                    self.assertEqual(len(named), 1, f"{effect}: {skipped}")
                    self.assertIn("installer/sync.py ", named[0])
                self.assertEqual(len(skipped), 4, skipped)
                # Antigen is a manual prerequisite (F5), named on every run with its documented command.
                self.assert_antigen_manual_step(done.stdout)
                # The language servers' package-list entries are among the skipped ones.
                lists = next(line for line in skipped if "package lists" in line)
                for entry in ("npm:basedpyright", "github:tamasfe/taplo", "go:golang.org/x/tools/gopls", "marksman",
                              "github:herdrdev/herdr"):
                    self.assertIn(entry, lists)
                # So are the agent toolbelt's (the agent-shell component the harnesses imply) and semgrep's.
                for entry in ("shellcheck", "yamllint", "semgrep"):
                    self.assertIn(f" {entry}", lists)
                self.assertEqual("aqua:astral-sh/uv" in lists, sys.platform.startswith("linux"), lists)
                # So are the harness CLIs' (rows 1, 4, 5 and 18, Pi with the node it runs on), while their harnesses'
                # configuration syncs.
                for entry in ("aqua:anthropics/claude-code", "aqua:openai/codex", "http:antigravity-cli", "node",
                              "npm:@earendil-works/pi-coding-agent", "aqua:max-sixty/worktrunk"):
                    self.assertIn(entry, lists)
                # git and zsh (rows 20 and 21): the git and zsh components' Brewfile or distro entries.
                for entry in ("git", "zsh"):
                    self.assertIn(f" {entry},", lists)
                for relative in (".claude/settings.json", ".codex/config.toml", ".gemini/GEMINI.md"):
                    self.assertTrue((home / relative).is_file(), relative)
                # The Rex server's entry is Linux's only (macOS has Rex.app).
                self.assertEqual("http:rex" in lists, sys.platform.startswith("linux"), lists)
                # So are the editor toolchain's and ruff (nvim's, from Brewfile.optional or the distro list, and
                # uv-tools.toml): the C compiler is base-devel on Linux, a manual step on macOS (whose tar is gnu-tar).
                platform_only = ("gnu-tar", "base-devel") if sys.platform == "darwin" else ("base-devel", "gnu-tar")
                for entry in ("neovim", "tree-sitter-cli", platform_only[0], "ruff"):
                    self.assertIn(f" {entry},", lists)
                self.assertNotIn(f" {platform_only[1]},", lists)
                # Without a recorded Python the PATH python3 (3.9) runs it: one line naming the fix, nothing else.
                (home / RECORDED).unlink()
                refused = run(["zsh", "-f", "-c", shell_command], home, path, extra=NO_NETWORK)
                self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
                self.assertEqual(refused.stdout, "")
                self.assertEqual(len(refused.stderr.splitlines()), 1, refused.stderr)
                self.assertIn(f"{program}: needs Python 3.11+ (tomllib), not 3.9.6", refused.stderr)
                (home / RECORDED).symlink_to(sys.executable)
        # An explicit install on the same home still runs the package effects: the package lists' first (mise install
        # --locked with Worktrunk's key among them, which every harness selects; the fake mise links nothing, which
        # stops the run there), and (its package step past) the pinned CPython through uv; antigen stays a manual step.
        calls.unlink(missing_ok=True)
        explicit = run(["zsh", "-f", "-c", POST_MERGE.replace(" --skip-dependency-install", "")], home, path,
                       extra=NO_NETWORK)
        output = explicit.stdout + explicit.stderr
        self.assertNotEqual(explicit.returncode, 0, output[-4000:])
        self.assertNotIn("Configuration only:", explicit.stdout, output[-4000:])
        mise = [line for line in (calls.read_text() if calls.exists() else "").splitlines()
                if line.startswith("mise install --locked ")]
        self.assertEqual(len(mise), 1, output[-4000:])
        self.assertIn(" aqua:max-sixty/worktrunk", mise[0])
        self.assertIn("shows no executable to link", explicit.stderr, output[-4000:])
        calls.unlink(missing_ok=True)
        explicit = run(["zsh", "-f", "-c", POST_MERGE.replace("--skip-dependency-install",
                                                              "--components zsh,git --dependencies none")],
                       home, path, extra=NO_NETWORK)
        output = (explicit.stdout + explicit.stderr)[-4000:]
        self.assertIn(f"uv python install {pin} --install-dir {home / PINNED_PYTHON_DIR}",
                      calls.read_text() if calls.exists() else "", output)
        # Antigen is a manual prerequisite (F5): an explicit install names its documented command and fetches nothing.
        self.assert_antigen_manual_step(explicit.stdout)
        self.assertNotIn("zsh-users/antigen", calls.read_text() if calls.exists() else "", output)
        self.assertFalse((home / ".antigen/antigen.zsh").exists())
        # And the package lists' steps for a component that names their entries (mise install --locked here).
        calls.unlink(missing_ok=True)
        explicit = run(["zsh", "-f", "-c", POST_MERGE.replace("--skip-dependency-install",
                                                              "--components lazydocker --dependencies none")],
                       home, path, extra=NO_NETWORK)
        self.assertIn("mise install --locked aqua:jesseduffield/lazydocker",
                      calls.read_text() if calls.exists() else "", (explicit.stdout + explicit.stderr)[-4000:])
        # The toolkit's too, its mise key (gitleaks) among them.
        calls.unlink(missing_ok=True)
        explicit = run(["zsh", "-f", "-c", POST_MERGE.replace("--skip-dependency-install",
                                                              "--components toolkit --dependencies none")],
                       home, path, extra=NO_NETWORK)
        self.assertIn("mise install --locked aqua:gitleaks/gitleaks",
                      calls.read_text() if calls.exists() else "", (explicit.stdout + explicit.stderr)[-4000:])
        # And the agent toolbelt's (the agent-shell component): the distro check and its pinned mise keys on Linux (the
        # fake mise links nothing, which stops the run there), the Brewfile and then yamllint from uv-tools.toml on
        # macOS.
        calls.unlink(missing_ok=True)
        explicit = run(["zsh", "-f", "-c", POST_MERGE.replace("--skip-dependency-install",
                                                              "--components agent-shell --dependencies none")],
                       home, path, extra=NO_NETWORK)
        made = calls.read_text() if calls.exists() else ""
        output = (explicit.stdout + explicit.stderr)[-4000:]
        if sys.platform.startswith("linux"):
            self.assertIn("pacman -T shellcheck shfmt actionlint ripgrep fd fzf jq github-cli coreutils", made, output)
            self.assertIn("mise install --locked aqua:astral-sh/uv aqua:mikefarah/yq github:ast-grep/ast-grep "
                          "aqua:gitlab.com/gitlab-org/cli", made, output)
        else:
            self.assertIn("brew bundle install --no-upgrade", made, output)
            self.assertIn("tool install --no-progress --python 3.13 --exclude-newer 2026-01-14T00:00:00Z "
                          "yamllint==1.38.0", made, output)


if __name__ == "__main__":
    unittest.main()
