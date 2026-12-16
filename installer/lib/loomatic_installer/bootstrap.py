#!/usr/bin/env python3
"""Install, sync or inspect Loomatic's files: the command line over the bootstrap_app package."""
import sys


def _is_preview(argv: list[str]) -> bool:
    # argparse may strip a leading -- before the subcommand; it still decides
    # whether that spelling is valid on this Python version.
    return argv[:1] == ["preview"] or argv[:2] == ["--", "preview"]


# Set this before any file-backed import (including __future__) so no command writes import caches into the
# checkout: a standalone preview, and every install, whose imports reach installer/lib and the kits' libraries
# (tools/gpu/providers/{colab,vast,azure}/lib), where the bytecode guards of their tests would find them.
if __name__ == "__main__":
    sys.dont_write_bytecode = True

# One clear line on an old interpreter (macOS's /usr/bin/python3 is 3.9) instead of a tomllib traceback.
if sys.version_info < (3, 11):
    sys.exit(f"bootstrap: needs Python 3.11+ (tomllib), not {sys.version.split()[0]} ({sys.executable}): "
             "run it with a newer python3 (macOS: brew install python, then /opt/homebrew/bin/python3)")

import argparse
import contextlib
import json
import os
from pathlib import Path
from typing import Any

from bootstrap_app import BootstrapApp
from bootstrap_app.dependencies import PENDING_EXIT
from bootstrap_app.overlay import MUX_BACKENDS, configured_mux_backend
from bootstrap_app.profiles import DEFAULT_PROFILE, PROFILES, RECORD_KEY, Profile, load_profile
from bootstrap_app.core import (  # re-exported: tests and tools import them from bootstrap
    CUSTOM_KINDS,
    INSTALL_RECORD,
    CustomKind,
    dedupe,
    load_manifest,
    parse_version,
    split_selector,
    version_at_least,
)
from bootstrap_manifest import pinned_components
from bootstrap_backups import BACKUP_ROOT, KEEP_RUNS, prune_backups, run_backup_dir  # re-exported
from runner import BootstrapError, Runner, RunResult, shlex_quote  # re-exported
from bootstrap_tui import BootstrapTUI, SelectionAborted, should_launch_tui  # re-exported
from loomatic_paths import knob_value


def parse_args(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Python-first Loomatic bootstrap.")
    subparsers = parser.add_subparsers(dest="command")
    # Preview only needs a path label. In particular, don't fall back to an
    # account database lookup via Path.home() when HOME is unset.
    home_default = None if _is_preview(argv) else Path.home()

    install = subparsers.add_parser("install", help="Install dependencies and sync selected components.")
    install.add_argument("--home", type=Path, default=home_default, help="Target home directory.")
    install.add_argument("--packages", "--components", dest="packages", help="Space or comma separated component names.")
    install.add_argument("--dependencies", help="Space or comma separated dependency names or aliases.")
    install.add_argument("--skip-dependency-install", action="store_true",
                         help="Configuration only: sync the files of the machine's selection (without --components, "
                              "the pinned selection or the defaults, every installed opt-in component and the "
                              "remembered overlay's selection) and run no package effect (no dependency install, "
                              "pinned CPython or npm ci); each skipped one is named with the "
                              "explicit command that runs it.")
    install.add_argument("--profile", metavar="NAME",
                         help=f"The install profile ({PROFILES}/NAME.toml), recorded in the install record so later "
                              "installs without --profile reapply it (default: the recorded one, else full). full: "
                              "every component, the platform defaults. access-only: a home-only host without root, "
                              "the zsh configuration started from ~/.bash_profile and nothing else (no package step, "
                              "fetch or root command); zsh, antigen, Rex and Herdr are manual steps (docs/bootstrap.md).")
    install.add_argument("--deps-only", action="store_true", help="Install dependencies only.")
    install.add_argument("--dry-run", action="store_true",
                         help="Log planned actions; planning still reads local files and can run commands. "
                              "Use preview for a metadata-only view.")
    install.add_argument("--yes", action="store_true", help="Accept defaults without interactive TUI.")
    install.add_argument("--overlay", metavar="PATH",
                         help="Install the machine-local files listed in PATH/loomatic-overlay.toml (a directory of your own, "
                              "outside this repository) over the managed baseline, add its [selection] of optional "
                              "components and dependencies to the defaults (unless --components/--dependencies give "
                              "the list), and remember PATH in the install record so later installs, configuration-only "
                              "ones included, reapply it; `none` forgets it. See docs/bootstrap.md, Overlay.")
    install.add_argument("--overlay-machine", metavar="LABEL",
                         help="Also apply the overlay's [machines.LABEL.files] and [machines.LABEL.selection] "
                              "sections (remembered with the overlay).")
    pinning = install.add_mutually_exclusive_group()
    pinning.add_argument("--pin-selection", action="store_true",
                         help="Record the --components list as this machine's pinned selection in the install record: "
                              "later installs without --components select it instead of "
                              "the platform defaults (an overlay's selection still adds to it).")
    pinning.add_argument("--unpin-selection", action="store_true",
                         help="Forget the pinned selection: this install and later ones select the platform defaults.")
    install.add_argument("--mux-backend", choices=MUX_BACKENDS,
                         help="Write backend = rex|herdr to ${XDG_CONFIG_HOME:-~/.config}/mux/config.toml: this "
                              "machine's multiplexer outside a Rex or Herdr session (inside one, the session "
                              "decides; both stay installed). Optional: without it nothing is written, and the "
                              "interactive selector offers the choice while none is set. On Linux, Herdr is the local "
                              "terminal UI and Rex a server. Same as `mux backend set` (docs/mux.md, Backend choice).")

    doctor = subparsers.add_parser("doctor", help="Validate manifest and platform state.")
    doctor.add_argument("--home", type=Path, default=home_default, help="Target home directory.")
    doctor.add_argument("--components", help="Space or comma separated component names; use none to skip component checks.")
    doctor.add_argument("--dependencies", help="Space or comma separated dependency names or aliases; use none to skip dependency checks.")
    doctor.add_argument("--format", choices=("text", "json"), default="text")

    preview = subparsers.add_parser("preview", help="Describe a selection from metadata without inspecting the target home.")
    preview.add_argument("--home", type=Path, default=os.environ.get("HOME") or None,
                         help="Target home for displaying paths (not inspected; defaults to $HOME).")
    preview.add_argument("--packages", "--components", dest="packages", help="Space or comma separated component names.")
    preview.add_argument("--dependencies", help="Space or comma separated dependency names or aliases.")
    preview.add_argument("--format", choices=("text", "json"), default="text")

    list_parser = subparsers.add_parser("list", help="List manifest items.")
    list_parser.add_argument("--kind", choices=("components", "dependencies", "all"), default="all")
    list_parser.add_argument("--format", choices=("text", "json"), default="text")

    pins = subparsers.add_parser("pins", help="Report each pinned version against the latest upstream release "
                                              "(network, read-only; never edits the manifest or installs).")
    pins.add_argument("--dependencies", help="Space or comma separated pinned dependency names (default: every pin).")
    pins.add_argument("--format", choices=("text", "json"), default="text")
    pins.add_argument("--json", dest="format", action="store_const", const="json", help="Same as --format json.")

    deps = subparsers.add_parser("deps", help="Dependency helpers.")
    deps_subparsers = deps.add_subparsers(dest="deps_command")
    deps_install = deps_subparsers.add_parser("install", help="Install dependencies only.")
    deps_install.add_argument("--home", type=Path, default=home_default, help="Target home directory.")
    deps_install.add_argument("--dependencies", help="Space or comma separated dependency names or aliases.")
    deps_install.add_argument("--dry-run", action="store_true", help="Print actions without mutating anything.")
    deps_install.add_argument("--yes", action="store_true", help="Accept defaults without interactive TUI.")

    deps_doctor = deps_subparsers.add_parser("doctor", help="Show dependency availability.")
    deps_doctor.add_argument("--home", type=Path, default=home_default, help="Target home directory.")
    deps_doctor.add_argument("--dependencies", help="Space or comma separated dependency names or aliases.")
    deps_doctor.add_argument("--format", choices=("text", "json"), default="text")

    args = parser.parse_args(argv)
    if args.command == "preview" and args.home is None:
        preview.error("--home is required when HOME is unset")
    if args.command is None:
        args = parser.parse_args(["install", *argv])
    # An absolute home, never resolved (its spelling stays the user's): every path derived from it, the installed
    # launchers' #! line among them, must not depend on the working directory a later command runs in.
    if getattr(args, "home", None) is not None:
        args.home = Path(os.path.abspath(args.home))
    return args


def print_list(app: BootstrapApp, kind: str, output_format: str) -> None:
    payload: dict[str, Any] = {}
    if kind in {"components", "all"}:
        payload["components"] = {
            name: {
                "group": config.get("group"),
                "kind": config.get("kind"),
                "description": config.get("description"),
            }
            for name, config in app.components.items()
        }
    if kind in {"dependencies", "all"}:
        payload["dependencies"] = {
            name: {
                "group": config.get("group"),
                "description": config.get("description"),
                "detect_commands": config.get("detect_commands", []),
            }
            for name, config in app.dependencies.items()
        }

    if output_format == "json":
        print(json.dumps(payload, indent=2, sort_keys=True))
        return

    for section, entries in payload.items():
        print(section.capitalize())
        for name, metadata in entries.items():
            print(f"  {name}: {metadata['description']}")


def print_doctor(report: dict[str, Any], output_format: str) -> None:
    if output_format == "json":
        print(json.dumps(report, indent=2, sort_keys=True))
        return

    print(f"Platform: {report['platform']}")
    print(f"Python: {report['python']}")
    print("Available installers:", ", ".join(report["available_installers"]) or "(none)")
    pins = {name: checks["pin"] for name, checks in report.get("dependencies", {}).items() if checks.get("pin")}
    if pins:
        print("Pinned versions:")
        for name, pin in sorted(pins.items()):
            found = f"{pin['version']} at {pin['command']}" if pin["version"] else pin["command"] or "missing"
            state = ("ok" if pin["exact"] else "not the managed copy; install adds it" if pin.get("unmanaged")
                     else "wrong version; install replaces it")
            print(f"  - {name} {pin['pinned']}: {found} ({state})")
            for copy in pin["shadowed"]:
                print(f"      shadowed, not used: {copy}")
    daemon = report.get("components", {}).get("codex", {}).get("daemon")
    if daemon:
        channel = ", latest channel" if daemon["follows_latest"] else ""
        daemon_state = "ok" if daemon["exact"] else "not pinned; the codex component pins it"
        print(f"Codex app-server daemon package: {daemon['version'] or 'unreadable'}{channel} at "
              f"{daemon['release'] or daemon['package']} ({daemon_state})")
    if report["issues"]:
        print("Issues:")
        for issue in report["issues"]:
            print(f"  - {issue}")
    else:
        print("Issues: none")


def select_overlay(app: BootstrapApp, args: argparse.Namespace) -> None:
    """Load the overlay this install applies: --overlay PATH, else the one the install record remembers;
    `--overlay none` forgets it. Every refusal happens here, before anything is written."""
    if args.overlay == "none":
        if args.overlay_machine:
            raise BootstrapError("--overlay-machine needs an overlay, not --overlay none")
        if app.read_install_record().get("overlay"):
            app.runner.log("Overlay: forgetting the remembered overlay (its installed files stay as they are)")
        app.overlay_record = {}
        return
    if args.overlay:
        if args.deps_only:
            raise BootstrapError("--overlay installs files; --deps-only installs none")
        root, machine = Path(args.overlay).expanduser().resolve(), args.overlay_machine
    else:
        remembered = app.read_install_record().get("overlay")
        if not isinstance(remembered, dict) or not remembered.get("path"):
            if args.overlay_machine:
                raise BootstrapError("--overlay-machine needs --overlay PATH (no overlay is remembered)")
            return
        if args.deps_only:
            return
        root = Path(str(remembered["path"]))
        machine = args.overlay_machine or remembered.get("machine")
        if not root.is_dir():
            raise BootstrapError(f"the remembered overlay {root} is gone: pass --overlay PATH where it is now, "
                                 "or --overlay none to stop applying it")
        app.runner.log(f"Overlay: reapplying the remembered {root}")
    if root.is_relative_to(app.repo_root.resolve()):
        raise BootstrapError(f"overlay: {root} is inside this repository; keep the overlay in a directory of your own")
    plan = app.set_overlay(root, machine)
    app.overlay_record = {"path": str(plan.root), **({"machine": machine} if machine else {})}


def select_pinning(app: BootstrapApp, args: argparse.Namespace, packages_raw: str | None) -> None:
    """--pin-selection needs the --components list it pins; --unpin-selection forgets the recorded one (without
    reading it, so a pin naming a removed component can still be dropped). Every refusal happens here, before
    anything is written."""
    if args.unpin_selection:
        if args.deps_only:
            raise BootstrapError("--unpin-selection selects components; --deps-only installs none")
        if pinned_components(app.read_install_record()) is not None:
            app.runner.log("Pinned selection: forgetting it; this install selects the platform defaults")
        app.pinned_record = []
        return
    if not args.pin_selection:
        return
    if args.deps_only:
        raise BootstrapError("--pin-selection pins components; --deps-only installs none")
    if not split_selector(packages_raw or ""):
        raise BootstrapError("--pin-selection needs --components LIST (the selection it pins)")


def install_exit(app: BootstrapApp) -> int:
    """An install's exit: PENDING_EXIT when package-manager steps were left for an interactive run (synced otherwise,
    but not complete; forge-task reports it as pending), else 0."""
    return PENDING_EXIT if app.pending_sudo or app.pending_packages else 0


def select_profile(app: BootstrapApp, profile_arg: str | None, repo_root: Path, manifest: dict[str, Any]) -> Profile:
    """This install's profile: --profile NAME, else the install record's, else full. Every refusal happens here,
    before anything is written; a given but empty NAME is refused as unknown, never read as no --profile."""
    recorded = app.read_install_record().get(RECORD_KEY)
    recorded = recorded if isinstance(recorded, str) and recorded else None
    given = profile_arg is not None
    name = profile_arg if given else recorded or DEFAULT_PROFILE
    try:
        profile = load_profile(repo_root, name, manifest)
    except ValueError as error:
        hint = "" if given else f" (recorded in {app.install_record_path()}; pass --profile NAME)"
        raise BootstrapError(f"profile: {error}{hint}") from error
    if given and recorded and recorded != name:
        app.runner.log(f"Profile: {name} (was {recorded})")
    elif name != DEFAULT_PROFILE:
        app.runner.log(f"Profile: {name}{'' if given else ' (the install record names it; --profile full leaves it)'}")
    app.profile = profile
    return profile


def restricted_install(app: BootstrapApp, args: argparse.Namespace, profile: Profile) -> int:
    """An install under a profile that lists its components (access-only): exactly those, or the --components subset
    of them; no dependency, overlay, pinned selection or mux backend (each refused before anything is written), and
    no package step when the profile has none."""
    assert profile.components is not None
    refused = [flag for flag, given in (
        ("--deps-only", args.deps_only), ("--dependencies", bool(split_selector(args.dependencies or knob_value("DEPENDENCIES") or ""))),
        ("--pin-selection", args.pin_selection), ("--unpin-selection", args.unpin_selection),
        ("--mux-backend", bool(args.mux_backend)), ("--overlay", bool(args.overlay) and args.overlay != "none"),
        ("--overlay-machine", bool(args.overlay_machine))) if given]
    if refused:
        raise BootstrapError(f"the {profile.name} profile syncs only {', '.join(profile.components)}: "
                             f"{', '.join(refused)} is not available with it")
    if app.read_install_record().get("overlay") and args.overlay != "none":
        raise BootstrapError(f"the {profile.name} profile applies no overlay, and the install record remembers one: "
                             "pass --overlay none to forget it")
    if args.overlay == "none":
        app.overlay_record = {}
    packages_raw = args.packages or knob_value("PACKAGES")
    components = list(profile.components)
    if split_selector(packages_raw or ""):
        components = app.resolve_components(packages_raw)
        if outside := [name for name in components if name not in profile.components]:
            raise BootstrapError(f"the {profile.name} profile syncs only {', '.join(profile.components)}, not "
                                 f"{', '.join(outside)}")
    if outside := [name for name in app.implied_components(components) if name not in profile.components]:
        raise BootstrapError(f"the {profile.name} profile's components imply {', '.join(outside)}, outside it")
    app.apply_install(components=components, dependencies=[],
                      skip_dependency_install=args.skip_dependency_install or not profile.package_steps,
                      deps_only=False)
    return install_exit(app)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv or sys.argv[1:])
    repo_root = Path(__file__).resolve().parents[3]
    manifest = load_manifest(repo_root / "installer/manifest.toml")

    if args.command == "preview":
        from bootstrap_preview import build_preview, print_preview

        report = build_preview(
            manifest, args.home,
            components_raw=args.packages or knob_value("PACKAGES"),
            dependencies_raw=args.dependencies or knob_value("DEPENDENCIES"),
        )
        print_preview(report, args.format)
        return 0

    if args.command == "pins":
        from bootstrap_pins import build_report, render_json, render_text

        names = None if args.dependencies is None else [name for name in args.dependencies.replace(",", " ").split() if name]
        try:
            reports = build_report(manifest, names=names)
        except ValueError as error:
            raise BootstrapError(str(error)) from error
        # A report: pins behind upstream or unreachable sources still exit 0.
        print(render_json(reports) if args.format == "json" else render_text(reports))
        return 0

    if args.command == "list":
        app = BootstrapApp(repo_root=repo_root, home=Path.home(), manifest=manifest, dry_run=False)
        print_list(app, args.kind, args.format)
        return 0

    if args.command == "doctor":
        app = BootstrapApp(repo_root=repo_root, home=args.home, manifest=manifest, dry_run=False)
        components = None if args.components is None else app.resolve_components(args.components)
        dependencies = None if args.dependencies is None else app.resolve_dependencies(
            args.dependencies, no_components="doctor checks no component for a --dependencies name")
        if args.format == "json":
            with contextlib.redirect_stdout(sys.stderr):
                report = app.doctor(components=components, dependencies=dependencies)
        else:
            report = app.doctor(components=components, dependencies=dependencies)
        print_doctor(report, args.format)
        return 0

    if args.command == "deps" and args.deps_command == "doctor":
        app = BootstrapApp(repo_root=repo_root, home=args.home, manifest=manifest, dry_run=False)
        dependencies = None if args.dependencies is None else app.resolve_dependencies(
            args.dependencies, no_components="deps doctor checks no component")
        if args.format == "json":
            with contextlib.redirect_stdout(sys.stderr):
                report = app.doctor(components=[], dependencies=dependencies)
        else:
            report = app.doctor(components=[], dependencies=dependencies)
        report["dependencies"] = {
            name: report["dependencies"][name]
            for name in sorted(report["dependencies"])
        }
        print_doctor(report, args.format)
        return 0

    if args.command == "deps" and args.deps_command == "install":
        app = BootstrapApp(repo_root=repo_root, home=args.home, manifest=manifest, dry_run=args.dry_run)
        if (profile := select_profile(app, None, repo_root, manifest)).restricted:
            raise BootstrapError(f"the {profile.name} profile installs no dependency (docs/bootstrap.md, "
                                 "\"access-only (a no-root Linux host)\")")
        dependency_raw = args.dependencies or knob_value("DEPENDENCIES")
        dependencies = app.resolve_dependencies(dependency_raw, no_components="deps install installs no component")
        app.apply_install(
            components=[],
            dependencies=dependencies,
            skip_dependency_install=False,
            deps_only=True,
        )
        return install_exit(app)

    app = BootstrapApp(repo_root=repo_root, home=args.home, manifest=manifest, dry_run=args.dry_run)
    if select_profile(app, args.profile, repo_root, manifest).restricted:
        return restricted_install(app, args, app.profile)
    select_overlay(app, args)
    packages_raw = args.packages or knob_value("PACKAGES")
    dependencies_raw = args.dependencies or knob_value("DEPENDENCIES")
    select_pinning(app, args, packages_raw)
    pinned = app.pinned_selection()  # fails closed on a recorded name the manifest does not have
    components = app.resolve_components(packages_raw)
    dependencies = app.resolve_dependencies(
        dependencies_raw, no_components="install --deps-only installs no component" if args.deps_only else None)
    if split_selector(dependencies_raw or ""):
        app.explicit_dependencies = ",".join(split_selector(dependencies_raw))  # a pending rerun keeps it
    if pinned is not None and not split_selector(packages_raw or ""):
        app.runner.log(f"Pinned selection: {', '.join(pinned)} (instead of the defaults; --unpin-selection "
                       "returns to them)")
        components = list(pinned)
    elif not split_selector(packages_raw or ""):
        # A former default this home has stays selected (nvim, ssh), with no overlay change.
        if kept := [name for name in app.kept_former_defaults() if name not in components]:
            app.runner.log(f"Former defaults this home has: also syncing {', '.join(kept)}")
            components = [*components, *kept]
    if args.skip_dependency_install and not args.deps_only and not split_selector(packages_raw or ""):
        # Configuration only: the machine's recorded selection, every opt-in component it has included (those of
        # the dependencies kind too, although their dependencies are skipped).
        if installed := [name for name in app.installed_opt_in_components() if name not in components]:
            app.runner.log(f"Installed opt-in components: also syncing {', '.join(installed)}")
            components = [*components, *installed]
    # A retired dependency name in --dependencies selects the components that carry it now ([retired.dependencies]);
    # --deps-only installs no component (its deprecation line names the install command instead).
    if not args.deps_only and (carriers := [name for name in app.retired_dependency_components
                                            if name not in components]):
        app.runner.log(f"Retired dependency names: also installing {', '.join(carriers)}")
        components = [*components, *carriers]
    # The overlay's [selection] (and this machine's) adds to the platform defaults, unless a list is given.
    components, dependencies = app.add_overlay_selection(
        components, dependencies, components_given=bool(split_selector(packages_raw or "")),
        dependencies_given=bool(split_selector(dependencies_raw or "")))

    mux_backend = args.mux_backend
    if mux_backend and args.deps_only:
        raise BootstrapError("--mux-backend writes ~/.config/mux/config.toml; --deps-only writes no file")
    if should_launch_tui(args):
        tui = BootstrapTUI(
            items=app.build_selection_items(),
            component_defaults=components,
            dependency_defaults=dependencies,
            context=app.platform_context(),
            # The choice is offered only while this machine has none; never forced (Enter applies without it).
            offer_mux_backend=mux_backend is None and configured_mux_backend(app.home) is None,
        )
        components, dependencies = tui.run()
        if tui.mux_backend and "mux" in components:
            mux_backend = tui.mux_backend
    if args.pin_selection:
        if not components:
            raise BootstrapError("--pin-selection needs at least one component")
        app.pinned_record = dedupe(components)
        app.runner.log(f"Pinning the selection: {', '.join(app.pinned_record)}")
    if mux_backend:
        app.set_mux_backend(mux_backend)

    if not args.deps_only:
        dependents = app.overlay_dependents(components)
        if dependents:
            # Their files render from an overlay file this run changes (the profile, the Codex config.local.toml).
            app.runner.log(f"Overlay changes files they render from: also syncing {', '.join(dependents)}")
            components = [*components, *dependents]
        dependents = app.skill_dependents(components, args.skip_dependency_install)
        if dependents:
            # A component this run installs carries a shared skill (skills/selection.toml) they do not have yet.
            app.runner.log(f"A selected component carries an optional skill: also syncing {', '.join(dependents)}")
            components = [*components, *dependents]

    app.apply_install(
        components=components,
        dependencies=dependencies,
        skip_dependency_install=args.skip_dependency_install,
        deps_only=args.deps_only,
    )
    # Package-manager steps left for an interactive run: synced otherwise, but not complete (forge-task: pending).
    return install_exit(app)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except SelectionAborted as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
    except BootstrapError as error:
        print(f"bootstrap error: {error}", file=sys.stderr)
        sys.exit(1)
