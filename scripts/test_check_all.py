"""check_all.py, the thin gate around pytest: its flags, the retry of the failed tests, the runtime selection. A
fake pytest and fake runtime commands; no real suite runs."""
from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

import check_all

# Stands for `python -m pytest`: logs its argv; the first run fails tests/b and tests/a[sub] (recorded as the testkit's
# plugin records them), the retry (test ids as arguments) exits with the code in $FAKE_DIR/retry.code.
FAKE_PYTEST = """
import json, os, sys
from pathlib import Path
fake = Path(os.environ["FAKE_DIR"])
with (fake / "calls.log").open("a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\\n")
cache = Path(next(arg for arg in sys.argv if arg.startswith("cache_dir=")).split("=", 1)[1])
record = cache / "v/check_all/failed"
record.parent.mkdir(parents=True, exist_ok=True)
if any(arg.startswith("tests/") for arg in sys.argv):  # the retry, by test id
    code = int((fake / "retry.code").read_text())
    record.write_text(json.dumps(["tests/b"] if code else []))
    raise SystemExit(code)
record.write_text(json.dumps(["tests/b", "tests/a[sub]"]))
raise SystemExit(int((fake / "first.code").read_text()))
"""


@pytest.fixture
def fake_pytest(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    script = tmp_path / "fake_pytest.py"
    script.write_text(FAKE_PYTEST)
    monkeypatch.setattr(check_all, "pytest_command", lambda: [sys.executable, str(script)])
    monkeypatch.setenv("FAKE_DIR", str(tmp_path))
    return tmp_path


def calls(directory: Path) -> list[list[str]]:
    return [json.loads(line) for line in (directory / "calls.log").read_text().splitlines()]


def gate(directory: Path, first: int, retry: int, *, retries: bool = True, jobs: str = "auto",
         extra: tuple[str, ...] = ()) -> tuple[bool, check_all.Retries]:
    (directory / "first.code").write_text(str(first))
    (directory / "retry.code").write_text(str(retry))
    state = check_all.Retries(enabled=retries)
    return check_all.pytest_suite(jobs, list(extra), dict(os.environ), state), state


def test_a_passing_suite_runs_once_with_its_workers(fake_pytest: Path, capsys: pytest.CaptureFixture[str]) -> None:
    passed, state = gate(fake_pytest, 0, 1, jobs="3", extra=("-k", "x"))
    assert passed and state.flaky == []
    [argv] = calls(fake_pytest)
    assert argv[argv.index("-n") + 1] == "3" and argv[-2:] == ["-k", "x"]
    assert check_all.FAILED not in capsys.readouterr().out


def test_one_job_runs_without_workers(fake_pytest: Path) -> None:
    gate(fake_pytest, 0, 0, jobs="1")
    assert "-n" not in calls(fake_pytest)[0]


def test_the_failed_tests_pass_on_their_retry_without_workers(fake_pytest: Path,
                                                              capsys: pytest.CaptureFixture[str]) -> None:
    passed, state = gate(fake_pytest, 1, 0, extra=("-k", "x"))
    assert passed and state.flaky == ["tests/a[sub]", "tests/b"]
    first, retry = calls(fake_pytest)
    assert "-n" in first and "-n" not in retry
    assert retry[-2:] == ["tests/a[sub]", "tests/b"] and "-k" not in retry  # only the failed ids
    out = capsys.readouterr().out
    assert f"{check_all.RETRY}tests/a[sub]" in out and check_all.FAILED not in out
    assert check_all.flaky_summary(state.flaky) == [f"{check_all.FLAKY}tests/a[sub]{check_all.FLAKY_END}",
                                                    f"{check_all.FLAKY}tests/b{check_all.FLAKY_END}"]


def test_a_failure_on_the_retry_fails_the_gate_naming_what_failed_again(
        fake_pytest: Path, capsys: pytest.CaptureFixture[str]) -> None:
    passed, state = gate(fake_pytest, 1, 1)
    assert not passed and state.flaky == []
    assert f"{check_all.FAILED}tests/b" in capsys.readouterr().out


def test_no_retry_and_failures_without_failed_tests_are_not_retried(
        fake_pytest: Path, capsys: pytest.CaptureFixture[str]) -> None:
    assert not gate(fake_pytest, 1, 0, retries=False)[0]
    assert len(calls(fake_pytest)) == 1
    (fake_pytest / "calls.log").unlink()
    # An exit other than 1 (interrupted, usage error, nothing collected) is no test failure to retry.
    assert not gate(fake_pytest, 2, 0)[0]
    assert len(calls(fake_pytest)) == 1
    assert "FAILED tests/a[sub], tests/b" in capsys.readouterr().out


@pytest.mark.parametrize("extra", [("-x",), ("-vx",), ("--exitfirst",), ("--maxfail=1",), ("--maxfail", "2"),
                                   ("--sw",), ("--stepwise-skip",)])
def test_a_run_stopped_early_is_never_retried(fake_pytest: Path, capsys: pytest.CaptureFixture[str],
                                               extra: tuple[str, ...]) -> None:
    # The first failure stopped the run: a passing retry of it alone would pass tests that never ran.
    passed, state = gate(fake_pytest, 1, 0, extra=extra)
    assert not passed and state.flaky == []
    assert len(calls(fake_pytest)) == 1
    out = capsys.readouterr().out
    assert "stops the run early" in out and f"{check_all.FAILED}tests/a[sub], tests/b" in out


def test_what_stops_a_run_early() -> None:
    assert check_all.stops_early(["-q", "-x"]) == "-x"
    assert check_all.stops_early(["--maxfail=3"]) == "--maxfail=3"
    # A value-taking short option ends its cluster; a bare `--` ends the options; -k's value is no flag.
    assert check_all.stops_early(["-kx", "-n", "1", "-k", "max", "--", "-x"]) is None
    assert check_all.stops_early(["-q", "scripts/test_x.py"]) is None


def test_flags_and_pytest_arguments() -> None:
    args = check_all.parse(["--jobs", "2", "--", "scripts/test_x.py", "--jobs", "-k", "y"])
    assert (args.jobs, args.pytest_args) == ("2", ["scripts/test_x.py", "--jobs", "-k", "y"])
    args = check_all.parse([])
    assert (args.jobs, args.pytest_args, args.changed) == ("auto", [], None)
    assert check_all.parse(["--changed"]).changed == "origin/main"
    with pytest.raises(SystemExit):
        check_all.parse(["--jobs", "0"])


@pytest.mark.parametrize("argv, refused", [
    (["--runtime-only"], "needs --changed"),
    (["--changed", "--runtime-only", "--jobs", "2"], "--jobs"),
    (["--changed", "--runtime-only", "--", "-k", "x"], "pytest arguments"),
])
def test_runtime_only_refuses_what_runs_the_suite(argv: list[str], refused: str,
                                                  capsys: pytest.CaptureFixture[str]) -> None:
    with pytest.raises(SystemExit) as raised:
        check_all.parse(argv)
    assert raised.value.code == 2 and refused in capsys.readouterr().err


def test_runtime_only_lines() -> None:
    assert check_all.parse(["--changed", "main", "--runtime-only"]).runtime_only
    assert check_all.runtime_only_summary(["rex"], ["pi"]) == (
        "[check_all] RUNTIME-ONLY passed (runtime checks passed: rex; skipped (not passing): pi; the pytest suite "
        "not run here, CI is its gate)")
    assert check_all.runtime_only_summary(None, failed="check_rex_runtime.py").startswith(
        "[check_all] RUNTIME-ONLY FAILED at check_rex_runtime.py")


def test_runtime_selection() -> None:
    assert check_all.selected({"dotfiles/rex/init.lua", "docs/x.md"}, "") == ["rex"]
    assert check_all.selected({"skills/a/SKILL.md"}, "") == ["pi", "claude", "antigravity"]
    assert check_all.selected(set(), "+version = 'worktrunk 1'\n--- a/config\n") == ["worktrunk"]
    assert check_all.selected({"scripts/test_x.py"}, "") == []
    # A shared mux module or launcher calls for both backends' checks, as a backend's own package does for its own.
    for shared in ("tools/mux/lib/mux_dispatch/core.py", "tools/mux/lib/mux_layout_presets.py",
                   "tools/mux/lib/mux_notify.py", "tools/mux/bin/mux", "tools/mux/lib/mux_lane/state.py"):
        assert {"herdr", "rex"} <= set(check_all.selected({shared}, "")), shared
    assert "herdr" in check_all.selected({"tools/mux/lib/mux_herdr/job.py"}, "")
    assert "rex" in check_all.selected({"tools/mux/lib/mux_rex/job.py"}, "")
    assert check_all.runtime_summary("main", [], []) == "[check_all] No runtime checks selected for paths changed " \
                                                         "since main"
    assert check_all.runtime_summary("main", ["rex"], ["pi"]).endswith("passed: rex; skipped (not passing): pi")


def test_a_moved_helper_calls_for_the_runtime_check_of_its_component() -> None:
    # The helper commands left their components' directories for tools/helpers/bin (#174); each still calls for the
    # check its former directory did.
    for path, check in (("tools/helpers/bin/rex", "rex"), ("tools/helpers/bin/rex-app-settings", "rex"),
                        ("tools/helpers/bin/wt-hydrate", "worktrunk"), ("tools/helpers/bin/safe-run", "pi"),
                        ("tools/helpers/bin/via-mac-egress", "herdr")):
        assert check_all.selected({path}, "") == [check], path
    assert check_all.selected({"tools/helpers/bin/agent-aware-ssh-sign"}, "") == []


def test_the_moved_forge_scripts_call_for_the_runtime_check_of_each_harness_that_installs_them() -> None:
    # forge-task left skills/forge-pr-workflow/scripts for tools/forge/lib (#174); it still calls for the checks of the
    # harnesses with runtime checks that install the skill, as skills/ did.
    for path in ("tools/forge/lib/forge_task.py", "tools/forge/lib/forge/finishing.py"):
        assert check_all.selected({path}, "") == check_all.selected({"skills/forge-pr-workflow/SKILL.md"}, "") \
            == ["pi", "claude", "antigravity"], path

def test_a_moved_engram_source_calls_for_the_runtime_checks_that_cover_it() -> None:
    # The memory CLI, its launchers and hook left engram/ and the Pi package for tools/engram, its skill for
    # skills/engram-memory (#174); each still calls for the checks its former path did, the tests and bench for none.
    for path in ("tools/engram/bin/agent-memory", "tools/engram/bin/pi-memory", "tools/engram/hooks/agent-memory-hook",
                 "tools/engram/lib/engram_memory.py", "tools/engram/lib/engram_app/store.py"):
        assert check_all.selected({path}, "") == ["pi"], path
    assert check_all.selected({"skills/engram-memory/SKILL.md"}, "") == ["pi", "claude", "antigravity"]
    for path in ("tools/engram/tests/test_engram_list.py", "tools/engram/bench/measure_engram_recall.py"):
        assert check_all.selected({path}, "") == [], path


def test_a_moved_pi_package_calls_for_the_pi_runtime_checks() -> None:
    # The Pi packages left pi/.pi/agent/packages for pi-packages/ (#174): a change to one still calls for the Pi checks.
    for path in ("pi-packages/pi-render/index.ts", "pi-packages/pi-gpu/gpu-job.ts", "pi-packages/pi-gpu/vast/index.ts",
                 "pi-packages/pi-loomatic-core/rex-status.ts", "pi-packages/pi-engram-memory/extensions/engram.ts"):
        assert check_all.selected({path}, "") == ["pi"], path


def test_a_moved_mux_source_calls_for_the_runtime_checks_that_cover_it() -> None:
    # The mux launchers, modules and Herdr plugins left mux/ and herdr/ for tools/mux, the orchestration skill for
    # skills/orchestration (#174); each still calls for the checks its former path did, git-ff-default, the example
    # routing table, the member's pyproject and its tests for none.
    for path in ("tools/mux/bin/lane", "tools/mux/bin/lane-heavy", "tools/mux/bin/mux-job",
                 "tools/mux/lib/mux_lane/state.py", "tools/mux/lib/mux_job/core.py"):
        assert check_all.selected({path}, "") == ["pi", "herdr", "rex"], path
    for path in ("tools/mux/bin/mux", "tools/mux/bin/mux-layout", "tools/mux/bin/mux-service",
                 "tools/mux/lib/mux_notify.py", "tools/mux/lib/mux_rex/layout.py"):
        assert check_all.selected({path}, "") == ["herdr", "rex"], path
    assert check_all.selected({"tools/mux/bin/herdr-job"}, "") == ["pi", "herdr"]
    for path in ("tools/mux/bin/herdr-layout", "tools/mux/bin/herdr-service",
                 "tools/mux/herdr-plugins/laneguard/laneguard.py", "tools/mux/herdr-plugins/autoname/autoname.py"):
        assert check_all.selected({path}, "") == ["herdr"], path
    assert check_all.selected({"skills/orchestration/SKILL.md"}, "") == ["pi", "claude", "herdr", "antigravity", "rex"]
    for path in ("tools/mux/bin/git-ff-default", "tools/mux/routing.example.toml", "tools/mux/pyproject.toml",
                 "tools/mux/tests/conftest.py", "tools/mux/tests/fakes/fake_rex_hygiene.py",
                 "tools/mux/tests/check_lane_types.py", "tools/mux/tests/lane/test_lane_core.py"):
        assert check_all.selected({path}, "") == [], path


def test_a_moved_dotfiles_tree_calls_for_the_runtime_checks_that_cover_it() -> None:
    # The configuration trees left claude/, worktrunk/, herdr/, antigravity/ and rex/ for dotfiles/<tool> (#174); each
    # still calls for the check its former path did, the trees no check covers and the moved tests for none.
    for path, checks in (("dotfiles/claude/.claude/settings.json", ["claude"]),
                         ("dotfiles/worktrunk/.config/worktrunk/config.toml", ["worktrunk"]),
                         ("dotfiles/herdr/.config/herdr/config.toml", ["herdr"]),
                         ("dotfiles/antigravity/.gemini/antigravity-cli/settings.json", ["antigravity"]),
                         ("dotfiles/rex/.config/rex/init.lua", ["rex"])):
        assert check_all.selected({path}, "") == checks, path
    for path in ("dotfiles/zsh/.zshrc", "dotfiles/codex/.codex/config.toml", "dotfiles/nvim/.config/nvim/init.lua",
                 "tests/dotfiles/test_zsh_startup.py"):
        assert check_all.selected({path}, "") == [], path


def test_the_moved_pi_configuration_calls_for_the_pi_runtime_checks() -> None:
    # The Pi configuration left pi/ for dotfiles/pi, its provenance and project resources for skills/ (#174); each
    # still calls for the Pi checks its former path did.
    for path in ("dotfiles/pi/.pi/agent/settings.json", "dotfiles/pi/.pi/agent/models.json",
                 "dotfiles/pi/.config/rpiv-ask-user-question/config.json", "installer/legacy/pi/retired-settings.toml"):
        assert check_all.selected({path}, "") == ["pi"], path
    for path in ("skills/PROVENANCE.md", "skills/project-resources/README.md"):
        assert "pi" in check_all.selected({path}, ""), path


def test_a_skipped_runtime_is_never_passing(monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    monkeypatch.setattr(check_all, "changed_paths", lambda root, ref: ({"dotfiles/rex/init.lua", "dotfiles/worktrunk/x"}, ""))
    monkeypatch.setattr(check_all.shutil, "which", lambda name: "/bin/true" if name == "wt" else None)
    ran: list[list[str]] = []
    monkeypatch.setattr(check_all, "run", lambda command, **_: ran.append(command))
    assert check_all.runtime_checks(Path("/repo"), "main", {}) == (["worktrunk"], ["rex"])
    assert [Path(command[1]).name for command in ran] == ["check_worktrunk_runtime.py"]
    assert "rex runtime check: rex is not installed" in capsys.readouterr().out


def test_rex_as_the_shim_without_rex_app_is_skipped(monkeypatch: pytest.MonkeyPatch,
                                                    capsys: pytest.CaptureFixture[str]) -> None:
    # A Mac with the rex component's shim but no Rex.app (Herdr may be its backend): skipped, never failed.
    monkeypatch.setattr(check_all, "changed_paths", lambda root, ref: ({"dotfiles/rex/init.lua"}, ""))
    monkeypatch.setattr(check_all.shutil, "which", lambda name: "/home/x/.local/bin/rex" if name == "rex" else None)
    monkeypatch.setattr(check_all, "missing_rex_cli", lambda: "the rex on PATH finds no Rex CLI")
    ran: list[list[str]] = []
    monkeypatch.setattr(check_all, "run", lambda command, **_: ran.append(command))
    assert check_all.runtime_checks(Path("/repo"), "main", {}) == ([], ["rex"])
    assert ran == []
    assert "Skipped check_rex_runtime.py: the rex on PATH finds no Rex CLI" in capsys.readouterr().out
    # A usable Rex runs the check.
    monkeypatch.setattr(check_all, "missing_rex_cli", lambda: None)
    assert check_all.runtime_checks(Path("/repo"), "main", {}) == (["rex"], [])
    assert [Path(command[1]).name for command in ran] == ["check_rex_runtime.py"]


def test_a_runtime_check_is_retried_once(tmp_path: Path, capsys: pytest.CaptureFixture[str]) -> None:
    counter = tmp_path / "count"
    script = tmp_path / "check_flaky.py"
    script.write_text(f"from pathlib import Path\np = Path({str(counter)!r})\nn = int(p.read_text() if p.exists() "
                      "else 0) + 1\np.write_text(str(n))\nraise SystemExit(0 if n > 1 else 3)\n")
    state = check_all.Retries()
    check_all.run([sys.executable, str(script)], env={}, retries=state)
    assert state.flaky == ["check_flaky.py"]
    counter.write_text("-5")
    with pytest.raises(subprocess.CalledProcessError):
        check_all.run([sys.executable, str(script)], env={}, retries=check_all.Retries())
    assert f"{check_all.FAILED}check_flaky.py (exit 3)" in capsys.readouterr().out


def test_the_hermetic_environment() -> None:
    env = check_all.hermetic_env(check_all.source_environment({
        "PATH": "/bin", "XDG_CONFIG_HOME": "/home/x/.config", "LANE_HEAVY_DIR": "/shared", "LOOMATIC_LANE": "l"}))
    assert env == {"PATH": "/bin", "PYTHONDONTWRITEBYTECODE": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
                   "LOOMATIC_REX_AGENT_SETUP": "0", "LOOMATIC_HERDR_AGENT_SETUP": "0", "MUX_NOTICE_TTY": "none",
                   "LANE_HEAVY_DIR_REQUIRED": "1", "LANE_HEAVY_CPU_SAMPLE_S": "0"}


def test_the_conftest_records_failed_tests_and_subtests_under_xdist(tmp_path: Path) -> None:
    """The real record check_all retries from: a plain failure and a unittest subTest failure, replayed from xdist
    workers; a passing test is not in it. The testkit's plugin writes it, loaded by its entry point alone (no -p)."""
    (tmp_path / "test_sample.py").write_text(
        "import unittest\n"
        "class T(unittest.TestCase):\n"
        "    def test_ok(self):\n        pass\n"
        "    def test_plain(self):\n        self.fail('no')\n"
        "    def test_sub(self):\n"
        "        for i in range(2):\n"
        "            with self.subTest(i=i):\n                self.assertEqual(i, 0)\n")
    cache = tmp_path / "cache"
    result = subprocess.run([sys.executable, "-m", "pytest", "-c", os.devnull, "--rootdir",
                             str(tmp_path), "-o", f"cache_dir={cache}", "-n", "1", "-q", str(tmp_path)],
                            cwd=tmp_path, env=dict(os.environ), capture_output=True, text=True, check=False)
    assert result.returncode == 1, result.stdout + result.stderr
    assert check_all.failed_tests(cache) == ["test_sample.py::T::test_plain", "test_sample.py::T::test_sub"]


def test_a_moved_installer_source_calls_for_the_runtime_checks_that_cover_it() -> None:
    # The installer's engine left scripts/ for installer/lib/loomatic_installer, its runtime probes for installer/checks
    # and the harnesses' retirement lists for installer/legacy (#174); each still calls for the checks its former path
    # did, the entry point, the manifest's path alone and the moved tests for none.
    engine = "installer/lib/loomatic_installer/"
    for path, checks in ((f"{engine}claude_config.py", ["claude"]), (f"{engine}pi_config.py", ["pi"]),
                         (f"{engine}worktrunk_config.py", ["worktrunk"]), (f"{engine}antigravity_config.py", ["antigravity"]),
                         (f"{engine}rex_agents.py", ["rex"]),
                         (f"{engine}skill_selection.py", ["pi", "claude", "antigravity"]),
                         (f"{engine}harness_config.py", ["pi", "claude", "worktrunk", "herdr", "antigravity", "rex"]),
                         ("installer/checks/check_claude_runtime.py", ["claude"]),
                         ("installer/checks/check_worktrunk_runtime.py", ["worktrunk"]),
                         ("installer/checks/check_herdr_runtime.py", ["herdr"]),
                         ("installer/checks/check_antigravity_runtime.py", ["antigravity"]),
                         ("installer/checks/check_rex_runtime.py", ["rex"]),
                         ("installer/checks/check_pi_packages.mjs", ["pi"]),
                         ("installer/legacy/claude/retired-settings.toml", ["claude"]),
                         ("installer/legacy/pi/retired-settings.toml", ["pi"]),
                         ("installer/legacy/antigravity/retired-settings.toml", ["antigravity"])):
        assert check_all.selected({path}, "") == checks, path
    for path in ("installer/sync.py", "installer/tests/test_sync_entry.py", "installer/pyproject.toml"):
        assert check_all.selected({path}, "") == [], path


def test_selected_uses_word_boundaries_for_manifest_diff() -> None:
    # fable-b #14: substring matching must not select rex/herdr for unrelated words containing them.
    assert check_all.selected(set(), "+package = 'rexml'\n+description = 'superherdr'\n") == []
    assert check_all.selected(set(), "+[dependencies.rex]\n") == ["rex"]
    assert check_all.selected(set(), "+version = 'worktrunk 1'\n") == ["worktrunk"]


def test_selected_includes_harness_config_runtime_checks() -> None:
    # carbon-b F12: harness_config.py is imported by harness installers and must trigger runtime checks.
    selected = set(check_all.selected({"installer/lib/loomatic_installer/harness_config.py"}, ""))
    assert {"claude", "antigravity", "worktrunk"} <= selected, selected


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

    paths, _ = check_all.changed_paths(repo, "main")
    assert paths == {"docs/with space.md", "docs/untracked space.md"}, paths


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

    paths, manifest_diff = check_all.changed_paths(repo, "origin/main")
    assert "dotfiles/rex/init.lua" in paths, paths
    assert "rex" in check_all.selected(paths, manifest_diff)


def test_hermetic_env_strips_multiplexer_and_harness_variables() -> None:
    # fable-b #10: local hermetic_env drops the same multiplexer and harness overrides as REMOTE_SUITE.
    dirty = {
        "PATH": "/bin",
        "HERDR_ENV": "1",
        "HERDR_SOCKET_PATH": "/tmp/herdr.sock",
        "HERDR_PANE_ID": "w1:p1",
        "REX_BLOCK": "block:01",
        "REX_SESSION": "session:01",
        "REX_SERVER": "box",
        "REX_BIN_DIR": "/opt/rex",
        "REX_APP": "/Applications/Rex.app",
        "MUX_BACKEND": "rex",
        "CODEX_HOME": "/real/codex",
        "CLAUDE_CONFIG_DIR": "/real/claude",
        "PI_CODING_AGENT_DIR": "/real/pi",
        "PI_ENGRAM_HOME": "/real/engram",
    }
    cleaned = check_all.hermetic_env(check_all.source_environment(dirty))
    leaked = {key: cleaned[key] for key in dirty if key != "PATH" and key in cleaned}
    assert leaked == {}, f"hermetic_env leaked caller variables: {leaked}"


def test_conftest_isolates_home_and_strips_caller_mux_and_harness_vars(tmp_path: Path) -> None:
    # fable-b #10: the local pytest gate must not inherit the caller's real HOME or mux/harness variables. Any pytest
    # run of the workspace gets that from the testkit's plugin, loaded by its entry point alone (no -p, no PYTHONPATH).
    caller_home = tmp_path / "real-home"
    caller_home.mkdir()
    uv_cache = tmp_path / "uv-cache"
    uv_cache.mkdir()
    out_file = tmp_path / "observed.json"
    probe_vars = (
        "HERDR_ENV", "HERDR_SOCKET_PATH", "HERDR_PANE_ID", "REX_BLOCK", "REX_SESSION", "REX_SERVER",
        "REX_BIN_DIR", "REX_APP", "MUX_BACKEND", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR",
        "PI_ENGRAM_HOME",
    )
    (tmp_path / "test_probe.py").write_text(
        "import json, os\n"
        "from pathlib import Path\n"
        f"PROBE = {probe_vars!r}\n"
        "def test_env():\n"
        "    data = {\n"
        "        'home': os.environ.get('HOME'),\n"
        "        'uv_cache_dir': os.environ.get('UV_CACHE_DIR'),\n"
        "        'leaked': {k: os.environ[k] for k in PROBE if k in os.environ},\n"
        "    }\n"
        f"    Path({str(out_file)!r}).write_text(json.dumps(data))\n"
    )
    cache = tmp_path / "cache"
    caller_env = {
        **os.environ,
        "HOME": str(caller_home),
        "UV_CACHE_DIR": str(uv_cache),
        "HERDR_ENV": "1",
        "HERDR_SOCKET_PATH": "/tmp/herdr.sock",
        "HERDR_PANE_ID": "w1:p1",
        "REX_BLOCK": "block:01",
        "REX_SESSION": "session:01",
        "REX_SERVER": "box",
        "REX_BIN_DIR": "/opt/rex",
        "REX_APP": "/Applications/Rex.app",
        "MUX_BACKEND": "rex",
        "CODEX_HOME": str(caller_home / ".codex"),
        "CLAUDE_CONFIG_DIR": str(caller_home / ".claude"),
        "PI_CODING_AGENT_DIR": str(caller_home / ".pi/agent"),
        "PI_ENGRAM_HOME": str(caller_home / ".engram"),
    }
    result = subprocess.run(
        [sys.executable, "-m", "pytest", "-c", os.devnull, "--rootdir", str(tmp_path),
         "-o", f"cache_dir={cache}", "-q", str(tmp_path / "test_probe.py")],
        cwd=tmp_path, env=caller_env, capture_output=True, text=True, check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    observed = json.loads(out_file.read_text())
    assert observed["home"] and observed["home"] != str(caller_home), (
        f"the plugin inherited caller HOME {caller_home!s}"
    )
    assert observed["leaked"] == {}, f"the plugin leaked caller mux/harness vars: {observed['leaked']}"
    assert observed["uv_cache_dir"] == str(uv_cache)


# ---- Package T (#43): pytest-xdist --dist=worksteal ----

def _uses_worksteal(argv: list[str]) -> bool:
    return "--dist=worksteal" in argv or any(
        argv[i] == "--dist" and i + 1 < len(argv) and argv[i + 1] == "worksteal"
        for i in range(len(argv))
    )


def _has_dist_flag(argv: list[str]) -> bool:
    return any(arg == "--dist" or arg.startswith("--dist=") for arg in argv)


def test_workers_use_worksteal_distribution_and_serial_runs_omit_it(fake_pytest: Path) -> None:
    # Package T item 6: parallel pytest-xdist runs pass --dist=worksteal; -n 1 / serial retries omit it.
    passed, _ = gate(fake_pytest, 0, 1, jobs="3")
    assert passed
    first = calls(fake_pytest)[0]
    assert "-n" in first and first[first.index("-n") + 1] == "3"
    assert _uses_worksteal(first), f"expected --dist=worksteal with -n 3, got: {first}"

    (fake_pytest / "calls.log").unlink()
    passed, _ = gate(fake_pytest, 0, 1, jobs="auto")
    assert passed
    auto_argv = calls(fake_pytest)[0]
    assert _uses_worksteal(auto_argv), f"expected --dist=worksteal with -n auto, got: {auto_argv}"

    (fake_pytest / "calls.log").unlink()
    passed, _ = gate(fake_pytest, 0, 0, jobs="1")
    assert passed
    serial = calls(fake_pytest)[0]
    assert "-n" not in serial and not _has_dist_flag(serial), f"unexpected xdist flags on --jobs 1: {serial}"

    (fake_pytest / "calls.log").unlink()
    passed, _ = gate(fake_pytest, 1, 0, jobs="3")
    assert passed
    run1, retry = calls(fake_pytest)
    assert _uses_worksteal(run1), f"expected --dist=worksteal on initial worker run: {run1}"
    assert "-n" not in retry and not _has_dist_flag(retry), f"unexpected xdist flags on serial retry: {retry}"


