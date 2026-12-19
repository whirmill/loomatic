"""sync.py verify (installer/lib/loomatic_installer/verify.py): which installed-runtime probes a change calls for, how a
missing runtime is skipped (never passing), the retry of a failed probe, the changed paths and the probes'
environment.  The live suite below also pins that real provider and harness-account operations require explicit local
intent: fake runtime commands only, no real probe runs."""
from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

import verify
from fixture_tree import fixture_repo
from loomatic_paths import INSTALL_RECORD
from loomatic_testkit.environment import source_environment


@pytest.fixture(autouse=True)
def no_install_record(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """A home without an install record unless a test writes one: the backend probes follow the PATH, never the
    caller's real record (one backend per machine, #239)."""
    monkeypatch.setenv("HOME", str(tmp_path / "home"))


def write_record(record: dict) -> None:
    path = Path.home() / INSTALL_RECORD
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({"format": 1, **record}))


def parse_live(*args: str) -> object:
    """The test-side live option guard, so an absent option is an assertion failure on the base, not collection/error."""
    try:
        return verify.parse(["--live", *args])
    except SystemExit as error:
        assert error.code != 2, "sync.py verify must accept the explicit --live opt-in"
        raise


def workstation_live(monkeypatch: pytest.MonkeyPatch) -> None:
    """Allow a test that invokes main(--live) to be hermetic under CI runners."""
    monkeypatch.delenv("CI", raising=False)
    monkeypatch.delenv("GITHUB_ACTIONS", raising=False)


def test_the_probes_run_in_the_test_kits_source_environment() -> None:
    # The installer stays standard-library only, so verify spells the environment itself; it must stay the one the
    # source checks get (check_all.py passed source_environment(os.environ) to its runtime checks).
    caller = {"PATH": "/bin", "HOME": "/home/x", "GIT_CONFIG_GLOBAL": "/home/x/.gitconfig"}
    assert verify.probe_environment(caller) == source_environment(caller)


def test_verify_imports_without_installer_checks_on_sys_path(tmp_path: Path) -> None:
    """The wheel contains the engine, not installer/checks; live-only probe imports must stay lazy."""
    source = Path(verify.__file__).parent
    code = ("import sys; source = sys.argv[1]; "
            "sys.path[:] = [source, *[path for path in sys.path if 'installer/checks' not in path]]; "
            "import verify")

    result = subprocess.run([sys.executable, "-c", code, str(source)], cwd=tmp_path, capture_output=True, text=True,
                            timeout=30)

    assert result.returncode == 0, result.stderr


def test_without_changed_every_probe_runs(monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    # `sync.py verify` alone: every probe, no change listing.
    monkeypatch.setattr(verify, "changed_paths", lambda root, ref: pytest.fail("no change listing without --changed"))
    monkeypatch.setattr(verify.shutil, "which", lambda name: None)
    monkeypatch.setattr(verify, "pinned_claude", lambda: (False, "claude is not installed"))
    assert verify.runtime_checks(Path("/repo"), None, {}) == ([], list(verify.RUNTIME))
    assert capsys.readouterr().out.splitlines()[-1] == (
        "[verify] Runtime checks: none ran; skipped (not passing): pi, claude, worktrunk, herdr, antigravity, rex")


def test_the_closing_lines() -> None:
    # check_all.py --runtime-only's closing line, without its note on the pytest suite (verify runs none).
    assert verify.summary(["rex"], ["pi"]) == ("[verify] passed (runtime checks passed: rex; skipped (not passing): pi)")
    assert verify.summary([], []) == "[verify] passed (no runtime check selected)"
    assert verify.summary(None, failed="check_rex_runtime.py").startswith("[verify] FAILED at check_rex_runtime.py")
    assert verify.flaky_summary(["a.py", "a.py"]) == [f"{verify.FLAKY}a.py{verify.FLAKY_END}"]
    assert verify.parse(["--changed"]).changed == "origin/main"
    assert verify.parse([]).changed is None


def test_live_is_an_explicit_option_and_composes_with_changed(capsys: pytest.CaptureFixture[str]) -> None:
    """Stage 15 VL-1/VL-4: no live operation is implicit, and --changed keeps its ordinary selection semantics."""
    with pytest.raises(SystemExit) as help_exit:
        verify.parse(["--help"])
    assert help_exit.value.code == 0
    assert "--live" in capsys.readouterr().out
    args = parse_live("--changed", "origin/develop")
    assert args.live is True
    assert args.changed == "origin/develop"


@pytest.mark.parametrize(("name", "value"), (("CI", ""), ("CI", "false"), ("CI", "0"),
                                                  ("GITHUB_ACTIONS", "true")))
def test_live_refuses_in_ci_before_any_probe(name: str, value: str, monkeypatch: pytest.MonkeyPatch,
                                              capsys: pytest.CaptureFixture[str]) -> None:
    """VL-3: CI is a hard boundary, so it cannot even begin a retryable live probe (including an empty CI)."""
    parse_live()
    workstation_live(monkeypatch)
    monkeypatch.setenv(name, value)
    monkeypatch.setattr(verify, "runtime_checks", lambda *args, **kwargs: pytest.fail("a CI live probe ran"))

    assert verify.main(["--live"]) == verify.CI_REFUSAL == 3
    output = capsys.readouterr()
    assert "CI" in output.out + output.err
    assert "--live" in output.out + output.err


def test_live_failure_keeps_the_retry_and_closing_status_rules(monkeypatch: pytest.MonkeyPatch,
                                                                capsys: pytest.CaptureFixture[str]) -> None:
    """VL-1: live checks have the same one-retry and final FAILED semantics as ordinary checks."""
    parse_live()
    workstation_live(monkeypatch)

    def failed_live_check(root: Path, ref: str | None, env: dict[str, str], retries: verify.Retries, *, live: bool
                          ) -> tuple[list[str], list[str]]:
        assert live is True
        assert retries.enabled is True
        raise subprocess.CalledProcessError(9, [sys.executable, "/repo/installer/checks/check_provider_smoke.py"])

    monkeypatch.setattr(verify, "runtime_checks", failed_live_check)
    assert verify.main(["--live"]) == 1
    output = capsys.readouterr().out
    assert "[verify] FAILED at check_provider_smoke.py" in output


def test_runtime_selection() -> None:
    assert verify.selected({"dotfiles/rex/init.lua", "docs/x.md"}, "") == ["rex"]
    assert verify.selected({"skills/a/SKILL.md"}, "") == ["pi", "claude", "antigravity"]
    assert verify.selected(set(), "+version = 'worktrunk 1'\n--- a/config\n") == ["worktrunk"]
    assert verify.selected({"scripts/test_x.py"}, "") == []
    # A loomux package or its binary's entry calls for both backends' checks, a backend's own provider for its own.
    for shared in ("tools/loomux/internal/dispatch/dispatch.go", "tools/loomux/internal/provider/provider.go",
                   "tools/loomux/internal/notify/notify.go", "tools/loomux/cmd/loomux/main.go",
                   "tools/loomux/internal/lane/state.go"):
        assert {"herdr", "rex"} <= set(verify.selected({shared}, "")), shared
    assert "herdr" in verify.selected({"tools/loomux/internal/provider/herdr.go"}, "")
    assert "rex" in verify.selected({"tools/loomux/internal/provider/rex.go"}, "")
    assert verify.runtime_summary("main", [], []) == "[verify] No runtime checks selected for paths changed " \
                                                         "since main"
    assert verify.runtime_summary("main", ["rex"], ["pi"]).endswith("passed: rex; skipped (not passing): pi")


def test_a_moved_helper_calls_for_the_runtime_check_of_its_component() -> None:
    # The helper commands left their components' directories for tools/helpers (#174); each still calls for the
    # check its former directory did: the shell ones in bin/, the Go ones (#308) by their command and logic packages.
    for path, check in (("tools/helpers/bin/rex", "rex"), ("tools/helpers/cmd/rex-app-settings/main.go", "rex"),
                        ("tools/helpers/internal/rexappsettings/rexappsettings.go", "rex"),
                        ("tools/helpers/cmd/wt-hydrate/main.go", "worktrunk"),
                        ("tools/helpers/internal/wthydrate/wthydrate.go", "worktrunk"),
                        ("tools/helpers/bin/safe-run", "pi"), ("tools/helpers/cmd/via-egress/main.go", "herdr"),
                        ("tools/helpers/internal/viaegress/viaegress.go", "herdr")):
        assert verify.selected({path}, "") == [check], path
    assert verify.selected({"tools/helpers/bin/agent-aware-ssh-sign"}, "") == []


def test_forge_task_is_the_git_components_command_and_calls_for_no_harness_check() -> None:
    # forge-task left the forge-pr-workflow skill's scripts (tools/forge/lib, #174) for the git component's go sync
    # root (#307), which has no runtime probe, as agent-aware-ssh-sign; the skill itself still calls for the checks of
    # the harnesses that install it.
    for path in ("tools/forge/cmd/forge-task/main.go", "tools/forge/internal/forgetask/watchdog.go"):
        assert verify.selected({path}, "") == [], path
    assert verify.selected({"skills/forge-pr-workflow/SKILL.md"}, "") == ["pi", "claude", "antigravity"]


def test_a_moved_engram_source_calls_for_the_runtime_checks_that_cover_it() -> None:
    # The memory CLI and its hook left engram/ for tools/engram (#174), then became Go commands (#306): their commands
    # and packages call for the checks the Python CLI, launchers and hook did; the skill for the harnesses' that copy
    # it; the fake core of the tests and the bench for none.
    for path in ("tools/engram/cmd/agent-memory/main.go", "tools/engram/cmd/agent-memory-hook/main.go",
                 "tools/engram/internal/memory/store.go", "tools/engram/internal/hook/hook.go",
                 "tools/engram/internal/pyjson/pyjson.go"):
        assert verify.selected({path}, "") == ["pi"], path
    assert verify.selected({"skills/engram-memory/SKILL.md"}, "") == ["pi", "claude", "antigravity"]
    for path in ("tools/engram/internal/fakecore/fakecore.go", "tools/engram/unit.toml",
                 "tools/engram/bench/measure_engram_recall.py"):
        assert verify.selected({path}, "") == [], path


def test_a_moved_pi_package_calls_for_the_pi_runtime_checks() -> None:
    # The Pi packages left pi/.pi/agent/packages for pi-packages/ (#174): a change to one still calls for the Pi checks.
    for path in ("pi-packages/pi-render/index.ts", "pi-packages/pi-gpu/gpu-job.ts", "pi-packages/pi-gpu/index.ts",
                 "pi-packages/pi-loomatic-core/rex-status.ts", "pi-packages/pi-engram-memory/extensions/engram.ts"):
        assert verify.selected({path}, "") == ["pi"], path


def test_a_loomux_source_calls_for_the_runtime_checks_that_cover_it() -> None:
    # tools/mux became the Go unit tools/loomux (#310): the binary's entry and the packages lane and loomux-job import
    # call for Pi's check too (as tools/mux/bin/lane, the lane engine and mux-job's modules did), the other packages for
    # both backends' (as tools/mux/lib did), the Herdr plugins for Herdr's; git-ff-default's package, the provider
    # fakes, the example routing table and the unit's documentation for none (as tools/mux/bin/git-ff-default, its
    # tests and the example did).
    for path in ("tools/loomux/cmd/loomux/main.go", "tools/loomux/internal/lane/state.go",
                 "tools/loomux/internal/job/core.go", "tools/loomux/internal/dispatch/dispatch.go",
                 "tools/loomux/internal/entries/herdr_job.go", "tools/loomux/internal/shared/rename.go"):
        assert verify.selected({path}, "") == ["pi", "herdr", "rex"], path
    for path in ("tools/loomux/internal/notify/notify.go", "tools/loomux/internal/smoke/smoke.go",
                 "tools/loomux/internal/autoname/autoname.go"):
        assert verify.selected({path}, "") == ["herdr", "rex"], path
    for path in ("tools/loomux/herdr-plugins/laneguard/herdr-plugin.toml",
                 "tools/loomux/herdr-plugins/autoname/herdr-plugin.toml"):
        assert verify.selected({path}, "") == ["herdr"], path
    assert verify.selected({"skills/orchestration/SKILL.md"}, "") == ["pi", "claude", "herdr", "antigravity", "rex"]
    for path in ("tools/loomux/internal/gitff/users.go", "tools/loomux/internal/fakes/provider.go",
                 "tools/loomux/internal/fakecli/main.go", "tools/loomux/routing.example.toml",
                 "tools/loomux/README.md", "tools/loomux/unit.toml"):
        assert verify.selected({path}, "") == [], path


def test_a_moved_dotfiles_tree_calls_for_the_runtime_checks_that_cover_it() -> None:
    # The configuration trees left claude/, worktrunk/, herdr/, antigravity/ and rex/ for dotfiles/<tool> (#174); each
    # still calls for the check its former path did, the trees no check covers and the moved tests for none.
    for path, checks in (("dotfiles/claude/.claude/settings.json", ["claude"]),
                         ("dotfiles/worktrunk/.config/worktrunk/config.toml", ["worktrunk"]),
                         ("dotfiles/herdr/.config/herdr/config.toml", ["herdr"]),
                         ("dotfiles/antigravity/.gemini/antigravity-cli/settings.json", ["antigravity"]),
                         ("dotfiles/rex/.config/rex/init.lua", ["rex"])):
        assert verify.selected({path}, "") == checks, path
    for path in ("dotfiles/zsh/.zshrc", "dotfiles/codex/.codex/config.toml", "dotfiles/nvim/.config/nvim/init.lua",
                 "tests/dotfiles/test_zsh_startup.py"):
        assert verify.selected({path}, "") == [], path


def test_the_moved_pi_configuration_calls_for_the_pi_runtime_checks() -> None:
    # The Pi configuration left pi/ for dotfiles/pi, its provenance and project resources for skills/ (#174); each
    # still calls for the Pi checks its former path did.
    for path in ("dotfiles/pi/.pi/agent/settings.json", "dotfiles/pi/.pi/agent/models.json",
                 "dotfiles/pi/.config/rpiv-ask-user-question/config.json"):
        assert verify.selected({path}, "") == ["pi"], path
    for path in ("skills/PROVENANCE.md", "skills/project-resources/README.md"):
        assert "pi" in verify.selected({path}, ""), path


def test_a_moved_installer_source_calls_for_the_runtime_checks_that_cover_it() -> None:
    # The installer's engine left scripts/ for installer/lib/loomatic_installer and its runtime probes for
    # installer/checks (#174); each still calls for the checks its former path did, the entry point, the manifest's
    # path alone and the moved tests for none.
    engine = "installer/lib/loomatic_installer/"
    for path, checks in ((f"{engine}claude_config.py", ["claude"]), (f"{engine}pi_config.py", ["pi"]),
                         (f"{engine}worktrunk_config.py", ["worktrunk"]), (f"{engine}antigravity_config.py", ["antigravity"]),
                         (f"{engine}rex_agents.py", ["rex"]),
                         (f"{engine}skill_selection.py", ["pi", "claude", "antigravity"]),
                         (f"{engine}harness_config.py", ["pi", "claude", "worktrunk", "herdr", "antigravity", "rex"]),
                         ("installer/checks/check_claude_runtime.py", ["claude"]),
                         ("installer/checks/check_worktrunk_runtime.py", ["worktrunk"]),
                         ("installer/checks/check_provider_smoke.py", ["herdr"]),
                         ("installer/checks/check_antigravity_runtime.py", ["antigravity"]),
                         ("installer/checks/check_rex_runtime.py", ["rex"]),
                         ("installer/checks/check_pi_packages.mjs", ["pi"])):
        assert verify.selected({path}, "") == checks, path
    for path in ("installer/sync.py", "installer/tests/test_sync_entry.py", "installer/pyproject.toml"):
        assert verify.selected({path}, "") == [], path


def test_the_provider_smokes_checkout_loomux_calls_for_its_runtime_and_live_probes() -> None:
    # check_provider_smoke.py imports checkout_loomux.py (#310): a change to it alone calls for the Herdr runtime probe
    # and both backends' live smokes.
    path = "installer/checks/checkout_loomux.py"
    assert verify.selected({path}, "") == ["herdr"]
    assert verify.selected({path}, "", verify.live_table()) == ["herdr", "rex"]


def test_selected_uses_word_boundaries_for_manifest_diff() -> None:
    # fable-b #14: substring matching must not select rex/herdr for unrelated words containing them.
    assert verify.selected(set(), "+package = 'rexml'\n+description = 'superherdr'\n") == []
    assert verify.selected(set(), "+[dependencies.rex]\n") == ["rex"]
    assert verify.selected(set(), "+version = 'worktrunk 1'\n") == ["worktrunk"]


def test_selected_includes_harness_config_runtime_checks() -> None:
    # carbon-b F12: harness_config.py is imported by harness installers and must trigger runtime checks.
    selected = set(verify.selected({"installer/lib/loomatic_installer/harness_config.py"}, ""))
    assert {"claude", "antigravity", "worktrunk"} <= selected, selected


def test_selected_includes_harness_registry_runtime_checks() -> None:
    # The harness package (the registry, #239) is imported by every harness installer, as harness_config.py is.
    selected = set(verify.selected({"installer/lib/loomatic_installer/harness/registry.py"}, ""))
    assert {"pi", "claude", "worktrunk", "herdr", "antigravity", "rex"} <= selected, selected


def test_a_skipped_runtime_is_never_passing(monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    monkeypatch.setattr(verify, "changed_paths", lambda root, ref: ({"dotfiles/rex/init.lua", "dotfiles/worktrunk/x"}, ""))
    monkeypatch.setattr(verify.shutil, "which", lambda name: "/bin/true" if name == "wt" else None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))
    assert verify.runtime_checks(Path("/repo"), "main", {}) == (["worktrunk"], ["rex"])
    assert [Path(command[1]).name for command in ran] == ["check_worktrunk_runtime.py"]
    assert "rex runtime check: rex is not installed" in capsys.readouterr().out


def test_bare_verify_never_dispatches_a_provider_or_harness_live_probe(monkeypatch: pytest.MonkeyPatch,
                                                                        capsys: pytest.CaptureFixture[str]) -> None:
    # VL-1: the offline Herdr drift check may retain the component's ordinary coverage, but the old combined provider
    # smoke contacts a server.  It and all account/Codex probes must be behind --live.
    monkeypatch.setattr(verify, "changed_paths", lambda root, ref: ({"dotfiles/herdr/x"}, ""))
    monkeypatch.setattr(verify.shutil, "which", lambda name: "/bin/true" if name == "herdr" else None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))
    verify.runtime_checks(Path("/repo"), "main", {})
    scripts = {Path(argument).name for command in ran for argument in command if argument.endswith(".py")}
    assert "check_provider_smoke.py" not in scripts
    assert not {"check_codex_agents.py", "check_codex_plugins.py", "check_codex_skills.py",
                "check_claude_auth.py", "check_pi_credentials.py"} & scripts
    capsys.readouterr()


def test_live_runs_the_provider_write_smoke_for_the_recorded_backend_only(
        monkeypatch: pytest.MonkeyPatch) -> None:
    # VL-1: --write is deliberate and runs only against the already-selected provider.  Removing either the live
    # selection guard or --write makes this assertion observe the wrong command.
    args = parse_live()
    write_record({"components": ["rex", "mux"]})
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in ("rex", "herdr") else None)
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    verify.runtime_checks(Path("/repo"), args.changed, {"REX_BLOCK": "block:01"}, live=args.live)

    provider = [command[1:] for command in ran if Path(command[1]).name == "check_provider_smoke.py"]
    assert provider == [["/repo/installer/checks/check_provider_smoke.py", "--provider", "rex", "--write"]]


def test_live_runs_only_the_rex_write_smoke_when_both_are_installed_in_a_rex_terminal(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    # VL-1: a development home can record both providers, but --write must not dispatch to the other terminal.  If
    # the terminal guard is removed, this sees the Herdr smoke dispatched from a Rex terminal.
    args = parse_live()
    write_record({"components": ["herdr", "mux", "rex"]})
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in ("rex", "herdr") else None)
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    passed, skipped = verify.runtime_checks(Path("/repo"), args.changed, {"REX_BLOCK": "block:01"}, live=args.live)

    provider = [command[1:] for command in ran if Path(command[1]).name == "check_provider_smoke.py"]
    assert provider == [["/repo/installer/checks/check_provider_smoke.py", "--provider", "rex", "--write"]]
    assert "rex live" in passed
    assert "herdr live" in skipped
    assert "Skipped herdr live check: not in a Herdr pane" in capsys.readouterr().out


@pytest.mark.parametrize("terminal", ({"HERDR_PANE_ID": "w1:p1"},
                                        {"HERDR_PANE_ID": "w1:p1", "REX_BLOCK": "block:01"}),
                         ids=("herdr-pane", "herdr-pane-with-inherited-rex"))
def test_live_runs_only_the_herdr_write_smoke_when_both_are_installed_in_a_herdr_pane(
        terminal: dict[str, str], monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    args = parse_live()
    write_record({"components": ["herdr", "mux", "rex"]})
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in ("rex", "herdr") else None)
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    passed, skipped = verify.runtime_checks(Path("/repo"), args.changed, terminal, live=args.live)

    provider = [command[1:] for command in ran if Path(command[1]).name == "check_provider_smoke.py"]
    assert provider == [["/repo/installer/checks/check_provider_smoke.py", "--provider", "herdr", "--write"]]
    assert "herdr live" in passed
    assert "rex live" in skipped
    assert "Skipped rex live check: not in a Rex terminal" in capsys.readouterr().out


def test_live_treats_herdr_env_without_a_pane_id_as_not_in_a_herdr_pane(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    args = parse_live()
    write_record({"components": ["herdr", "mux", "rex"]})
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in ("rex", "herdr") else None)
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    passed, skipped = verify.runtime_checks(Path("/repo"), args.changed,
                                            {"HERDR_ENV": "1", "REX_BLOCK": "block:01"}, live=args.live)

    provider = [command[1:] for command in ran if Path(command[1]).name == "check_provider_smoke.py"]
    assert provider == [["/repo/installer/checks/check_provider_smoke.py", "--provider", "rex", "--write"]]
    assert "rex live" in passed
    assert "herdr live" in skipped
    assert "Skipped herdr live check: not in a Herdr pane (HERDR_PANE_ID is unset)" in capsys.readouterr().out


def test_live_skips_both_provider_write_smokes_without_a_backend_terminal(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    args = parse_live()
    write_record({"components": ["herdr", "mux", "rex"]})
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in ("rex", "herdr") else None)
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    passed, skipped = verify.runtime_checks(Path("/repo"), args.changed, {}, live=args.live)

    assert not [command for command in ran if Path(command[1]).name == "check_provider_smoke.py"]
    assert "herdr live" in skipped
    assert "rex live" in skipped
    assert "herdr live" not in passed
    assert "rex live" not in passed
    output = capsys.readouterr().out
    assert "Skipped herdr live check: not in a Herdr pane" in output
    assert "Skipped rex live check: not in a Rex terminal" in output


def test_live_skips_an_installed_component_when_its_live_prerequisite_is_missing(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    # VL-2: an absent local CLI/credential is an explicit skip, not a passing live check and never a login attempt.
    args = parse_live()
    write_record({"components": ["codex"]})
    monkeypatch.setattr(verify.shutil, "which", lambda name: None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    passed, skipped = verify.runtime_checks(Path("/repo"), args.changed, {}, live=args.live)

    assert "codex" not in passed
    assert "codex" in skipped
    assert ran == []
    assert "Skipped codex live check" in capsys.readouterr().out


def test_live_changed_filters_the_codex_and_provider_probes(monkeypatch: pytest.MonkeyPatch) -> None:
    # VL-4: --changed must not turn an explicit live run into an every-component sweep.
    args = parse_live("--changed", "develop")
    write_record({"components": ["claude", "pi", "codex", "herdr", "rex", "mux"]})
    monkeypatch.setattr(verify, "changed_paths", lambda root, ref: ({"dotfiles/codex/.codex/config.toml",
                                                                       "dotfiles/rex/init.lua"}, ""))
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in
                        ("claude", "pi", "codex", "herdr", "rex") else None)
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    verify.runtime_checks(Path("/repo"), args.changed, {"REX_BLOCK": "block:01"}, live=args.live)

    scripts = [Path(command[1]).name for command in ran]
    assert scripts == ["check_rex_runtime.py", "check_codex_agents.py", "check_codex_plugins.py",
                       "check_codex_skills.py", "check_provider_smoke.py"]


def test_live_codex_keeps_the_three_existing_runtime_diagnostics_component_aware(
        monkeypatch: pytest.MonkeyPatch) -> None:
    # GF-1: these are adapters for the former repository CLIs, but only a recorded Codex component may dispatch them.
    args = parse_live()
    write_record({"components": ["codex"]})
    monkeypatch.setattr(verify.shutil, "which", lambda name: "/bin/codex" if name == "codex" else None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    verify.runtime_checks(Path("/repo"), args.changed, {}, live=args.live)

    codex = [command[1:] for command in ran if "check_codex_" in Path(command[1]).name]
    assert codex == [
        ["/repo/installer/checks/check_codex_agents.py", "--runtime-models"],
        ["/repo/installer/checks/check_codex_plugins.py"],
        ["/repo/installer/checks/check_codex_skills.py"],
    ]


def test_live_harness_auth_checks_use_only_the_approved_noninteractive_adapters(
        monkeypatch: pytest.MonkeyPatch) -> None:
    # VL-2: Claude's status JSON and Pi's local credential-presence check are the complete approved scope: no prompt,
    # refresh, login or model inference is permitted.  Exact argv makes a broadened adapter fail this test.
    args = parse_live()
    write_record({"components": ["claude", "pi"]})
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in ("claude", "node", "pi") else None)
    monkeypatch.setattr(verify, "pinned_claude", lambda: (False, "a fake claude"))
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    verify.runtime_checks(Path("/repo"), args.changed, {}, live=args.live)

    auth = [command[1:] for command in ran if Path(command[1]).name in {"check_claude_auth.py", "check_pi_credentials.py"}]
    assert auth == [
        ["/repo/installer/checks/check_claude_auth.py"],
        ["/repo/installer/checks/check_pi_credentials.py"],
    ]


def test_rex_as_the_shim_without_rex_app_is_skipped(monkeypatch: pytest.MonkeyPatch,
                                                    capsys: pytest.CaptureFixture[str]) -> None:
    # A Mac with the rex component's shim but no Rex.app (Herdr may be its backend): skipped, never failed.
    monkeypatch.setattr(verify, "changed_paths", lambda root, ref: ({"dotfiles/rex/init.lua"}, ""))
    monkeypatch.setattr(verify.shutil, "which", lambda name: "/home/x/.local/bin/rex" if name == "rex" else None)
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: "the rex on PATH finds no Rex CLI")
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))
    assert verify.runtime_checks(Path("/repo"), "main", {}) == ([], ["rex"])
    assert ran == []
    assert "Skipped check_rex_runtime.py: the rex on PATH finds no Rex CLI" in capsys.readouterr().out
    # A usable Rex runs the check.
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: None)
    assert verify.runtime_checks(Path("/repo"), "main", {}) == (["rex"], [])
    assert [Path(command[1]).name for command in ran] == ["check_rex_runtime.py"]


def test_a_runtime_check_is_retried_once(tmp_path: Path, capsys: pytest.CaptureFixture[str]) -> None:
    counter = tmp_path / "count"
    script = tmp_path / "check_flaky.py"
    script.write_text(f"from pathlib import Path\np = Path({str(counter)!r})\nn = int(p.read_text() if p.exists() "
                      "else 0) + 1\np.write_text(str(n))\nraise SystemExit(0 if n > 1 else 3)\n")
    state = verify.Retries()
    verify.run([sys.executable, str(script)], env={}, retries=state)
    assert state.flaky == ["check_flaky.py"]
    counter.write_text("-5")
    with pytest.raises(subprocess.CalledProcessError):
        verify.run([sys.executable, str(script)], env={}, retries=verify.Retries())
    assert f"{verify.FAILED}check_flaky.py (exit 3)" in capsys.readouterr().out


def _git(cwd: Path, *args: str) -> str:
    env = {
        **os.environ,
        "GIT_CONFIG_GLOBAL": os.devnull,
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_AUTHOR_NAME": "t",
        "GIT_AUTHOR_EMAIL": "t@example.invalid",
        "GIT_COMMITTER_NAME": "t",
        "GIT_COMMITTER_EMAIL": "t@example.invalid",
    }
    return subprocess.run(["git", *args], cwd=cwd, env=env, capture_output=True, text=True, check=True).stdout.strip()


def test_changed_paths_preserves_paths_with_spaces(tmp_path: Path) -> None:
    # fable-b #14 + carbon-b F12: changed_paths must not split git paths on whitespace.
    repo = tmp_path / "repo"
    repo.mkdir()
    _git(repo, "init", "-q", "-b", "main")
    (repo / "README.md").write_text("init\n")
    _git(repo, "add", "README.md")
    _git(repo, "commit", "-qm", "init")
    _git(repo, "checkout", "-qb", "feat/spaces")
    (repo / "docs").mkdir()
    (repo / "docs/with space.md").write_text("tracked\n")
    _git(repo, "add", "docs/with space.md")
    _git(repo, "commit", "-qm", "add file with space")
    (repo / "docs/untracked space.md").write_text("untracked\n")

    paths, _ = verify.changed_paths(repo, "main")
    assert paths == {"docs/with space.md", "docs/untracked space.md"}, paths


def test_a_harness_cli_pin_bump_in_mise_toml_calls_for_its_probe(tmp_path: Path) -> None:
    # #171: the claude and antigravity CLIs' pins live in installer/mise.toml, so its diff names them as the manifest's
    # did; a bump there alone (mise.toml and mise.lock) still calls for their probes.
    repo = tmp_path / "repo"
    (repo / "installer").mkdir(parents=True)
    _git(repo, "init", "-q", "-b", "main")
    toml = repo / "installer/mise.toml"
    toml.write_text('[tools]\n"aqua:anthropics/claude-code" = "2.1.341"\n"aqua:openai/codex" = "0.177.1"\n\n'
                    '[tools."http:antigravity-cli"]\nversion = "1.5.28"\nplatforms = { linux-x64 = { url = '
                    '"https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.28-1/linux-x64/x.tar.gz" } }\n')
    _git(repo, "add", "installer/mise.toml")
    _git(repo, "commit", "-qm", "init")
    _git(repo, "checkout", "-qb", "feat/bump")
    toml.write_text(toml.read_text().replace("2.1.341", "2.1.342").replace("1.5.28", "1.5.29"))
    paths, diff = verify.changed_paths(repo, "main")
    assert paths == {"installer/mise.toml"}, paths
    assert verify.selected(paths, diff) == ["claude", "antigravity"], diff
    # Each line alone: Claude's key, and agy's version table (its url names antigravity-cli).
    assert verify.selected(set(), '+"aqua:anthropics/claude-code" = "2.1.342"\n') == ["claude"]
    assert verify.selected(set(), '+url = "https://x/antigravity-cli/1.5.29-1/linux-x64/x.tar.gz"\n') == ["antigravity"]
    # A Codex-only bump calls for no probe (Codex has none).
    assert verify.selected(set(), '+"aqua:openai/codex" = "0.177.2"\n') == []


def test_changed_paths_on_main_after_a_merge_selects_merge_changes(tmp_path: Path) -> None:
    # carbon-b F12: on main right after a merge (HEAD == origin/main, clean tree), --changed still selects the merge.
    origin = tmp_path / "origin.git"
    repo = tmp_path / "repo"
    _git(tmp_path, "init", "-q", "--bare", "-b", "main", str(origin))
    _git(tmp_path, "clone", "-q", str(origin), str(repo))
    (repo / "README.md").write_text("init\n")
    _git(repo, "add", "README.md")
    _git(repo, "commit", "-qm", "init")
    _git(repo, "push", "-q", "origin", "main")

    _git(repo, "checkout", "-qb", "feat/rex")
    (repo / "dotfiles/rex").mkdir(parents=True)
    (repo / "dotfiles/rex/init.lua").write_text("-- rex\n")
    _git(repo, "add", "dotfiles/rex/init.lua")
    _git(repo, "commit", "-qm", "touch rex")
    _git(repo, "checkout", "-q", "main")
    _git(repo, "merge", "-q", "--no-ff", "feat/rex", "-m", "merge feat/rex")
    _git(repo, "push", "-q", "origin", "main")

    paths, manifest_diff = verify.changed_paths(repo, "origin/main")
    assert "dotfiles/rex/init.lua" in paths, paths
    assert "rex" in verify.selected(paths, manifest_diff)


def test_a_pin_bump_in_mise_toml_calls_for_the_runtime_check_of_its_tool(tmp_path: Path) -> None:
    # The herdr and rex pins live in installer/mise.toml (#171): bumping them there calls for their probes, as a
    # manifest pin bump did; the file's other keys call for none.
    repo = tmp_path / "repo"
    repo.mkdir()
    _git(repo, "init", "-q", "-b", "main")
    mise = repo / "installer/mise.toml"
    mise.parent.mkdir()
    rex_url = "https://blob.superlogical.com/download/rex/stable/{commit}/rex-linux-amd64.tar.gz"
    old_url, new_url = rex_url.format(commit="a" * 40), rex_url.format(commit="b" * 40)
    mise.write_text('[tools]\n"aqua:nektos/act" = "0.2.99"\n"github:herdrdev/herdr" = "0.9.5"\n\n'
                    '[tools."http:rex"]\nversion = "1.0.1"\n'
                    f'platforms = {{ linux-x64 = {{ url = "{old_url}" }} }}\n')
    _git(repo, "add", "installer/mise.toml")
    _git(repo, "commit", "-qm", "init")
    _git(repo, "checkout", "-qb", "feat/bump")
    # Each bump on top of the previous ones: act's names no probe, herdr's its own, rex's (version and URL) rex's.
    for edits, probes in (([('"aqua:nektos/act" = "0.2.99"', '"aqua:nektos/act" = "0.3.0"')], []),
                          ([('herdr" = "0.9.5"', 'herdr" = "0.9.6"')], ["herdr"]),
                          ([('version = "1.0.1"', 'version = "1.0.2"'), (old_url, new_url)], ["herdr", "rex"])):
        text = mise.read_text()
        for old, new in edits:
            text = text.replace(old, new)
        mise.write_text(text)
        paths, diff = verify.changed_paths(repo, "main")
        assert paths == {"installer/mise.toml"}, paths
        # Only the pins' lines name a tool: the file's path alone calls for no probe.
        assert verify.selected(paths, diff) == probes, (edits, diff)



def test_a_backend_the_install_record_does_not_list_is_skipped_never_failed(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    # One backend per machine (#239): a Rex machine with a herdr on PATH (a former copy) never probes Herdr.
    write_record({"components": ["mux", "rex", "zsh"]})
    monkeypatch.setattr(verify, "changed_paths", lambda root, ref: ({"dotfiles/herdr/x", "dotfiles/rex/init.lua"}, ""))
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in ("herdr", "rex") else None)
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))
    assert verify.runtime_checks(Path("/repo"), "main", {}) == (["rex"], ["herdr"])
    assert [Path(command[1]).name for command in ran] == ["check_rex_runtime.py"]
    assert "Skipped herdr runtime check: this home's install record has no herdr backend" in capsys.readouterr().out
    # A development machine has both: both run.
    write_record({"components": ["herdr", "mux", "rex", "zsh"]})
    assert verify.runtime_checks(Path("/repo"), "main", {}) == (["herdr", "rex"], [])
    # A record with no backend (nothing chose one): neither runs.
    write_record({"components": ["mux", "zsh"]})
    assert verify.runtime_checks(Path("/repo"), "main", {}) == ([], ["herdr", "rex"])
    capsys.readouterr()


def test_the_access_only_profile_has_rex_only(monkeypatch: pytest.MonkeyPatch,
                                              capsys: pytest.CaptureFixture[str]) -> None:
    # Its Rex is a manual step, no component: the profile's mux_backend names it, the PATH then decides.
    repo = fixture_repo()
    write_record({"profile": "access-only", "components": ["bash-login", "zsh"]})
    monkeypatch.setattr(verify, "changed_paths", lambda root, ref: ({"dotfiles/herdr/x", "dotfiles/rex/init.lua"}, ""))
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in ("herdr", "rex") else None)
    monkeypatch.setattr(verify, "missing_rex_cli", lambda: None)
    monkeypatch.setattr(verify, "run", lambda command, **_: None)
    assert verify.runtime_checks(repo, "main", {}) == (["rex"], ["herdr"])
    assert verify.home_backends(Path.home(), repo) == {"rex"}
    capsys.readouterr()
    # No record (no install here): the PATH decides, as before.
    (Path.home() / INSTALL_RECORD).unlink()
    assert verify.home_backends(Path.home(), repo) is None


def test_bare_verify_runs_the_offline_herdr_check(monkeypatch: pytest.MonkeyPatch,
                                                  capsys: pytest.CaptureFixture[str]) -> None:
    # Stage 15: the herdr component keeps an ordinary probe, its offline part (no server contact).
    monkeypatch.setattr(verify, "changed_paths", lambda root, ref: ({"dotfiles/herdr/x"}, ""))
    monkeypatch.setattr(verify.shutil, "which", lambda name: "/bin/true" if name == "herdr" else None)
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))
    assert verify.runtime_checks(Path("/repo"), "main", {}) == (["herdr"], [])
    assert [command[1:] for command in ran] == [["/repo/installer/checks/check_herdr_runtime.py"]]
    capsys.readouterr()


def test_live_labels_and_skips_by_record_component(monkeypatch: pytest.MonkeyPatch,
                                                   capsys: pytest.CaptureFixture[str]) -> None:
    # A harness on PATH that the install record does not select gets no live probe: skipped, named, not passing.
    args = parse_live()
    write_record({"components": ["claude"]})
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in ("claude", "codex", "pi") else None)
    monkeypatch.setattr(verify, "pinned_claude", lambda: (False, "a fake claude"))
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    passed, skipped = verify.runtime_checks(Path("/repo"), args.changed, {}, live=args.live)

    assert [Path(command[1]).name for command in ran] == ["check_claude_auth.py"]
    assert "claude live" in passed
    assert {"codex", "pi live"} <= set(skipped)
    output = capsys.readouterr().out
    assert "Skipped codex live check: this home's install record does not select the codex component" in output


def test_live_without_an_install_record_runs_no_live_probe(monkeypatch: pytest.MonkeyPatch,
                                                           capsys: pytest.CaptureFixture[str]) -> None:
    # Fail closed: without a record nothing says which component this home selected, including its mux backend.
    args = parse_live()
    monkeypatch.setattr(verify.shutil, "which", lambda name: f"/bin/{name}" if name in
                        ("claude", "codex", "pi", "herdr", "rex") else None)
    monkeypatch.setattr(verify, "pinned_claude", lambda: (False, "a fake claude"))
    ran: list[list[str]] = []
    monkeypatch.setattr(verify, "run", lambda command, **_: ran.append(command))

    verify.runtime_checks(Path("/repo"), args.changed, {}, live=args.live)

    assert [Path(command[1]).name for command in ran] == ["check_herdr_runtime.py", "check_rex_runtime.py"]
    output = capsys.readouterr().out
    assert "Skipped claude live check: this home has no install record" in output
    assert "Skipped herdr live check: this home has no install record" in output
    assert "Skipped rex live check: this home has no install record" in output


def test_the_codex_adapters_forward_to_the_repository_clis(monkeypatch: pytest.MonkeyPatch) -> None:
    # GF-1: installer/checks/check_codex_*.py run tests/repo's CLIs with their own arguments, nothing else.
    sys.path.insert(0, str(Path(verify.__file__).resolve().parents[2] / "checks"))
    try:
        import codex_live
    finally:
        sys.path.pop(0)
    assert codex_live.command("check_codex_agents.py", ["--runtime-models"]) == [
        sys.executable, str(codex_live.ROOT / "tests/repo/check_codex_agents.py"), "--runtime-models"]
    seen: list[list[str]] = []
    monkeypatch.setattr(codex_live.subprocess, "run",
                        lambda command, check: seen.append(command) or subprocess.CompletedProcess(command, 5))
    assert codex_live.forward("check_codex_skills.py", []) == 5
    assert seen == [[sys.executable, str(codex_live.ROOT / "tests/repo/check_codex_skills.py")]]
    for name in ("agents", "plugins", "skills"):
        adapter = codex_live.ROOT / f"installer/checks/check_codex_{name}.py"
        assert os.access(adapter, os.X_OK)
        assert "sys.dont_write_bytecode = True" in adapter.read_text()
        assert f'forward("check_codex_{name}.py", sys.argv[1:])' in adapter.read_text()
        assert (codex_live.ROOT / f"tests/repo/check_codex_{name}.py").is_file()
