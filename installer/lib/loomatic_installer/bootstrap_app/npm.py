"""Node from installer/mise.toml (F7: nvm retired) and the managed shims that run npm: tools on it.

mise installs Node and the npm: keys (mise install --locked, packages.py); every consumer then runs that Node by its
resolved path (MISE_DATA_DIR/installs/node/<pin>/bin/node), never the node on PATH, a project's or nvm's: the Pi and
Playwright CLIs through a managed ~/.local/bin shim (`exec <node> <cli> "$@"`), the local Pi packages' npm ci and Pi's
own `pi install` through that Node's npm.
"""
from __future__ import annotations

import json
import os
from pathlib import Path

import package_lists
from runner import BootstrapError, shlex_quote
from bootstrap_sync import atomic_write_bytes
from loomatic_paths import is_managed_shim, shim_header

# npm: keys whose executables are managed shims onto mise's Node instead of links to their package's own bin script
# (which runs the node on PATH): key -> (the shim's kind, its exports). Pi never self-updates here; its latest-version
# notice only nags.
NODE_SHIMS: dict[str, tuple[str, dict[str, str]]] = {
    "npm:@earendil-works/pi-coding-agent": ("Pi", {"PI_SKIP_VERSION_CHECK": "1"}),
    "npm:@playwright/cli": ("browser", {}),
}

# nvm retired for mise's Node (F7), and Pi and the Playwright CLI moved from npm install -g --prefix ~/.local to mise
# (#171): Loomatic never deletes their former copies under the home. The ~/.local/bin commands that ran on them before
# an explicit install moves them onto mise's Node, each with the component whose install does it.
RETIRED_NODE_PATHS = (".nvm", ".local/lib/node_modules/@earendil-works/pi-coding-agent",
                      ".local/lib/node_modules/@playwright/cli")
RETIRED_NODE_COMMANDS = {"pi": "pi", "playwright-cli": "browser-debug"}


class NpmMixin:
    def runs_on_retired_node(self, target: Path) -> bool:
        """Whether ~/.local/bin's target runs on a former nvm or npm --prefix ~/.local copy (RETIRED_NODE_PATHS): a
        link resolving into one, or a script naming one (an earlier install's shim) as the home spells it or resolved
        (a home reached through a link)."""
        roots = [self.home / relative for relative in RETIRED_NODE_PATHS]
        if target.is_symlink():
            resolved = Path(os.path.realpath(target))
            return any(resolved.is_relative_to(Path(os.path.realpath(root))) for root in roots)
        try:
            text = target.read_text() if target.is_file() else ""
        except (OSError, UnicodeError):
            return False
        return any(spelling in text for root in roots for spelling in {str(root), os.path.realpath(root)})

    def retired_node_users(self) -> list[str]:
        """The ~/.local/bin commands (RETIRED_NODE_COMMANDS) that still run on a former nvm or npm copy."""
        return [name for name in RETIRED_NODE_COMMANDS if self.runs_on_retired_node(self.home / ".local/bin" / name)]

    def mise_node(self, env: dict[str, str] | None = None) -> Path:
        """The node installer/mise.toml pins, by its resolved path under mise's installs (in env, default this run's
        mise data directory); it may not be installed yet."""
        version = str(self.package_lists().mise.get(package_lists.NODE, {}).get("version", ""))
        if not version:
            raise BootstrapError(f"{package_lists.MISE_CONFIG} pins no {package_lists.NODE}")
        installs = self.mise_installs(self.mise_data_env() if env is None else env)
        return installs / package_lists.NODE / version / "bin/node"

    def node_path_env(self, node: Path) -> str:
        """PATH with node's bin directory first: its npm (a script that runs `node`) and npx then run on it."""
        return f"{node.parent}{os.pathsep}{os.environ.get('PATH', '')}"

    def write_node_shims(self, mise: str, key: str, env: dict[str, str], cwd: Path) -> None:
        """Write a managed shim in ~/.local/bin for each executable of npm: key (its package.json `bin`), running it on
        mise's Node by resolved path; a former link or file there (an npm --prefix ~/.local link, a hand-placed copy)
        moves to this run's backup, our own shim is rewritten, a link into mise's installs is replaced."""
        kind, exports = NODE_SHIMS[key]
        package = key.removeprefix("npm:")
        if self.runner.dry_run:
            self.runner.log(f"Would write the managed {kind} shims of {key} into {self.home / '.local/bin'}, "
                            f"running mise's node {self.mise_node(env)}")
            return
        node = self.mise_node(env)
        if not node.is_file():
            raise BootstrapError(f"mise installed {key} but its node is not at {node}")
        root = Path(self.runner.run([mise, "where", key], cwd=cwd, env=env, capture_output=True).stdout.strip())
        manifest = root / "node_modules" / package / "package.json"
        try:
            declared = json.loads(manifest.read_text()).get("bin")
        except (OSError, ValueError) as error:
            raise BootstrapError(f"mise installed {key} but {manifest} is unreadable: {error}") from error
        bins = {package.rpartition("/")[2]: declared} if isinstance(declared, str) else declared
        if not isinstance(bins, dict) or not bins:
            raise BootstrapError(f"{manifest} declares no executable to shim")
        written, current = [], []
        for name, relative in sorted(bins.items()):
            cli = (manifest.parent / str(relative)).resolve()
            if not cli.is_file():
                raise BootstrapError(f"{key}'s {name} is missing: {cli}")
            changed = self.write_node_shim(kind, name, node, cli, exports, installs=self.mise_installs(env))
            (written if changed else current).append(name)
        where = f"in {self.home / '.local/bin'} (node {node})"
        if written:
            self.runner.log(f"{key}: wrote the managed shims {', '.join(written)} {where}")
        if current:
            self.runner.log(f"{key}: the managed shims {', '.join(current)} are current {where}")

    def write_node_shim(self, kind: str, name: str, node: Path, cli: Path, exports: dict[str, str], *,
                        installs: Path) -> bool:
        """~/.local/bin/<name>: `exec <node> <cli> "$@"` after exports, written atomically; unchanged when equal.
        Whether it wrote it."""
        from .packages import lies_under  # packages imports this module's NODE_SHIMS

        target = self.home / ".local/bin" / name
        body = shim_header(kind) + "".join(f"export {variable}={shlex_quote(value)}\n"
                                           for variable, value in exports.items())
        body += f'exec {shlex_quote(str(node))} {shlex_quote(str(cli))} "$@"\n'
        if self.runs_on_retired_node(target):
            self.retired_node_moved.append(name)  # this run moves it off nvm or npm's copy: report_retired_node
        if target.is_symlink():
            if lies_under(target, installs):
                target.unlink()  # a link of a mise version of it: replaced, not backed up
            else:
                self.backup_path(target)
        elif target.exists():
            try:
                text = target.read_text()
            except (OSError, UnicodeError):
                text = ""
            if text == body:
                return False
            if not is_managed_shim(text, kind):
                self.backup_path(target)
        self.ensure_directory(target.parent)
        atomic_write_bytes(target, body.encode(), mode=0o755)
        return True
