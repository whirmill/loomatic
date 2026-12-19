"""The Pi component."""
from __future__ import annotations

import hashlib
import json
from pathlib import Path

from runner import BootstrapError
from bootstrap_sync import atomic_write_bytes
from loomatic_paths import LOCK_STAMP_NAME, RECEIPT_NAME
from harness.registry import PI
from render_contracts import installed_contract
from pi_config import (
    ASK_USER_CONFIG, ASK_USER_SOURCE, GPU_PACKAGE, PACKAGES_SOURCE, load_api_keys as load_pi_api_keys,
    load_settings as load_pi_settings,
    merge_api_keys as merge_pi_api_keys, merge_ask_user_question as merge_pi_ask_user,
    merge_models as merge_pi_models, merge_settings as merge_pi_settings,
    merge_web_access as merge_pi_web_access, source_roots as pi_source_roots,
)

from .core import CONFIGURATION_ONLY, EXPLICIT_INSTALL


# Written into a local package's node_modules after npm ci: the lockfile and cutoff it installed.
LOCAL_LOCK_STAMP = LOCK_STAMP_NAME


class PiMixin:
    def pi_api_keys(self) -> dict[str, str]:
        if self._pi_api_keys is None:
            self._pi_api_keys = load_pi_api_keys(self.home)
        return self._pi_api_keys

    def pi_auth_target(self) -> Path:
        target = self.home / ".pi/agent/auth.json"
        # Never materialize credential links into the repository or another home.
        if any(path.is_symlink() for path in (target, target.parent, target.parent.parent)):
            raise BootstrapError("Preserving symlinked Pi auth path; use a local regular file before key sync")
        return target

    def validate_pi_target(self, target: Path) -> None:
        current = self.home
        for part in target.relative_to(self.home).parts:
            current = current / part
            if current.is_symlink() and not self.path_resolves_within_repo(current):
                raise BootstrapError(f"Preserving unmanaged Pi symlink; replace it before sync: {current}")

    def former_gpu_kits(self) -> list[str]:
        """The GPU kits this home still runs on their Python-era helpers (#309): a kit's code directory with its
        receipt and its former lib/gpu.py, while ~/.local/bin/gpu-provider (the Go command the pi-gpu extension now
        runs) is missing. Their pi-gpu package stays (keep_former_gpu_package)."""
        if (self.home / ".local/bin/gpu-provider").is_file():
            return []
        kits = []
        for name, config in self.components.items():
            code = self.home / ".local/share" / name
            if (config.get("kind") == "sync_gpu_kit" and (code / RECEIPT_NAME).is_file()
                    and (code / "lib/gpu.py").is_file()):
                kits.append(name)
        return kits

    def keep_former_gpu_package(self) -> Path | None:
        """The installed pi-gpu package directory when this Pi sync keeps it as it is: its index.ts is installed and a
        GPU kit still runs on its Python-era helpers (former_gpu_kits). The new index.ts runs ~/.local/bin/gpu-provider,
        which only the kit's component builds (after Pi, or never without the pinned Go): replacing it now would leave
        /gpu without a kit (stop and down included) on a working kit. The kit's component replaces it, with its
        receipt, once it builds the kit's Go commands; any later Pi sync then syncs it again."""
        package = self.home / ".pi/agent/packages" / Path(GPU_PACKAGE).name
        if not (package / "index.ts").is_file() or not (kits := self.former_gpu_kits()):
            return None
        self.runner.log(f"Keeping the installed Pi package {package}: a GPU kit still runs on its Python-era helpers "
                        f"({', '.join(kits)}); {EXPLICIT_INSTALL} --components {kits[0]} builds its Go commands and "
                        "replaces the package")
        return package

    def sync_pi_component(self) -> None:
        kept = self.keep_former_gpu_package()
        for source, target, directory in pi_source_roots(self.repo_root, self.home, self.optional_skills()):
            if kept is not None and target.is_relative_to(kept):
                continue
            if directory:
                if target.is_dir() and not self.path_resolves_within_repo(target) and any(
                    (target / item.relative_to(source)).exists()
                    and not self.files_match(item, target / item.relative_to(source))
                    for item in source.rglob("*") if item.is_file()
                ):
                    self.backup_directory_copy(target)
                self.sync_directory(source, target, delete=False, exclude=[])
            elif target == self.home / PI.installed_contract:  # the root contract, rendered with this home's profile
                self.sync_rendered(installed_contract(self.repo_root, self.home, "pi"), target, source=source, backup=True)
            else:
                self.sync_file(source, target, backup=True)
        for baseline, relative, merge in (
                (PI.settings_source, PI.settings, merge_pi_settings),
                ("dotfiles/pi/.pi/agent/models.json", ".pi/agent/models.json", merge_pi_models),
                ("dotfiles/pi/.pi/agent/web-search.json", ".pi/agent/web-search.json", merge_pi_web_access),
                (ASK_USER_SOURCE, ASK_USER_CONFIG, merge_pi_ask_user)):
            target = self.home / relative
            self.materialize_repo_backed_target_path(target)
            current = load_pi_settings(target)
            # pi-gpu ships inactive; merge_pi_settings keeps an existing entry's activation (the GPU kits' extensions
            # filter) and maps the kits' former packages onto it.
            value = merge(current, load_pi_settings(self.repo_root / baseline))
            if target.exists() and current == value:
                continue
            self.runner.log(f"Merging managed Pi defaults into {target}")
            if self.runner.dry_run:
                continue
            if target.exists():
                self.backup_before_replace(target)
            content = (json.dumps(value, indent=2) + "\n").encode()
            atomic_write_bytes(target, content, mode=0o600)

        if self.pi_api_keys():
            target = self.pi_auth_target()
            current = load_pi_settings(target)
            value = merge_pi_api_keys(current, self.pi_api_keys())
            if current != value or target.stat().st_mode & 0o777 != 0o600:
                self.runner.log(f"Synchronizing local Pi API credentials into {target}")
                if not self.runner.dry_run:
                    # One atomic rename; no backup of a secret file.
                    atomic_write_bytes(target, (json.dumps(value, indent=2) + "\n").encode(), mode=0o600)

    def pi_node(self) -> Path:
        """mise's Node, which runs the managed Pi, its npm (pi install) and the local packages' npm ci, by resolved
        path; never the node on PATH. A real run stops when it is missing."""
        node = self.mise_node()
        if not node.is_file() and not self.runner.dry_run:
            raise BootstrapError(f"Pi's Node is missing at {node}: {EXPLICIT_INSTALL} --components pi installs it "
                                 "(mise install --locked)")
        return node

    def install_pi_extensions(self) -> None:
        if "pi" in self.pending_components:
            # Pi itself waits on a missing distro package (mise): the rerun that installs it installs these too.
            self.runner.log("Not installing Pi's extensions or its local packages' dependencies now: Pi waits on the "
                            "pending packages above")
            return
        pi = self.home / ".local/bin/pi"
        if not pi.is_file() and not self.runner.dry_run:
            raise BootstrapError("The managed ~/.local/bin/pi is required to install Pi's pinned extensions")
        node = self.pi_node()
        # Pi installs an npm: package with the npm on PATH: the one beside its own Node.
        env = ["env", f"PATH={self.node_path_env(node)}", f"PI_CODING_AGENT_DIR={self.home / '.pi/agent'}"]
        for item in load_pi_settings(self.repo_root / PI.settings_source)["packages"]:
            source = item if isinstance(item, str) else item["source"]
            if source.startswith("npm:"):
                self.runner.run([*env, str(pi), "install", source], cwd=self.home if self.home.exists() else None)
        self.install_local_pi_dependencies()

    def local_pi_lockfiles(self) -> list[tuple[str, Path]]:
        """Local packages of the Pi baseline that ship a package-lock.json, with that lockfile."""
        found: list[tuple[str, Path]] = []
        for item in load_pi_settings(self.repo_root / PI.settings_source)["packages"]:
            source = item if isinstance(item, str) else item["source"]
            name = source.removeprefix("./packages/")
            if name == source or not name or "/" in name or name in {".", ".."}:
                continue
            lockfile = self.repo_root / PACKAGES_SOURCE / name / "package-lock.json"
            if lockfile.is_file():
                found.append((name, lockfile))
        return found

    def install_local_pi_dependencies(self) -> None:
        """npm ci each local package's lockfile into its synced copy, with Pi's Node (mise's, by resolved path: its own
        npm, its bin directory first on PATH) and the npm_before cutoff.

        Pi installs npm packages, never a local package's dependencies: they are the author's to provide.
        A stamp of the lockfile and cutoff skips the step until either changes.
        """
        packages = self.local_pi_lockfiles()
        if not packages:
            return
        cutoff = self.components["pi"].get("npm_before")
        if not cutoff:
            raise BootstrapError("components.pi.npm_before is required for the lockfiles of local Pi packages")
        node = self.pi_node()
        npm, path = str(node.parent / "npm"), self.node_path_env(node)
        for name, lockfile in packages:
            target = self.home / ".pi/agent/packages" / name
            self.validate_pi_target(target / "node_modules")
            digest = hashlib.sha256(lockfile.read_bytes() + b"\0" + str(cutoff).encode()).hexdigest()
            stamp = target / "node_modules" / LOCAL_LOCK_STAMP
            if stamp.is_file() and stamp.read_text().strip() == digest:
                self.runner.log(f"Pi package {name}: dependencies match its lockfile")
                continue
            self.runner.run(["env", f"PATH={path}", npm, "ci", "--omit=dev", "--omit=peer", "--ignore-scripts",
                             "--no-audit", "--no-fund", "--before", str(cutoff)],
                            cwd=target if target.is_dir() else None)
            if not self.runner.dry_run:
                atomic_write_bytes(stamp, f"{digest}\n".encode(), mode=0o644)

    def report_skipped_local_pi_dependencies(self) -> None:
        names = [name for name, _ in self.local_pi_lockfiles()]
        if names:
            self.runner.log(f"{CONFIGURATION_ONLY} skipped npm ci for local Pi packages ({', '.join(names)}); "
                            f"pi-render draws plain text until it runs: {EXPLICIT_INSTALL} --components pi")
