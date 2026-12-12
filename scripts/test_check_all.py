"""check_all.py, the thin gate around pytest: its flags, the retry of the failed tests, the runtime selection and the
--machine lines. A fake pytest and fake runtime commands; no real suite runs."""
from __future__ import annotations

import json
import os
import shlex
import subprocess
import sys
from pathlib import Path

import pytest

import check_all
import gate_python

# Stands for `python -m pytest`: logs its argv; the first run fails tests/b and tests/a[sub] (recorded as conftest.py
# records them), the retry (test ids as arguments) exits with the code in $FAKE_DIR/retry.code.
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
    assert (args.jobs, args.machine_jobs, args.pytest_args) == ("2", "2", ["scripts/test_x.py", "--jobs", "-k", "y"])
    args = check_all.parse([])
    assert (args.jobs, args.machine_jobs, args.pytest_args, args.changed) == ("auto", "auto", [], None)
    assert check_all.parse(["--changed"]).changed == "origin/main"
    with pytest.raises(SystemExit):
        check_all.parse(["--jobs", "0"])


@pytest.mark.parametrize("argv, refused", [
    (["--runtime-only"], "needs --changed"),
    (["--changed", "--runtime-only", "--jobs", "2"], "--jobs"),
    (["--changed", "--runtime-only", "--machine", "all"], "--machine"),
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
    assert check_all.selected({"rex/init.lua", "docs/x.md"}, "") == ["rex"]
    assert check_all.selected({"skills/a/SKILL.md"}, "") == ["pi", "claude", "antigravity"]
    assert check_all.selected(set(), "+version = 'worktrunk 1'\n--- a/config\n") == ["worktrunk"]
    assert check_all.selected({"scripts/test_x.py"}, "") == []
    # A shared mux module or launcher calls for both backends' checks, as a backend's own package does for its own.
    for shared in ("mux/lib/mux_dispatch/handoff.py", "mux/lib/mux_layout_presets.py", "mux/lib/mux_notify.py",
                   "mux/bin/mux", "mux/lib/mux_lane/state.py"):
        assert {"herdr", "rex"} <= set(check_all.selected({shared}, "")), shared
    assert "herdr" in check_all.selected({"mux/lib/mux_herdr/job.py"}, "")
    assert "rex" in check_all.selected({"mux/lib/mux_rex/job.py"}, "")
    assert check_all.runtime_summary("main", [], []) == "[check_all] No runtime checks selected for paths changed " \
                                                         "since main"
    assert check_all.runtime_summary("main", ["rex"], ["pi"]).endswith("passed: rex; skipped (not passing): pi")


def test_a_skipped_runtime_is_never_passing(monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    monkeypatch.setattr(check_all, "changed_paths", lambda root, ref: ({"rex/init.lua", "worktrunk/x"}, ""))
    monkeypatch.setattr(check_all.shutil, "which", lambda name: "/bin/true" if name == "wt" else None)
    ran: list[list[str]] = []
    monkeypatch.setattr(check_all, "run", lambda command, **_: ran.append(command))
    assert check_all.runtime_checks(Path("/repo"), "main", {}) == (["worktrunk"], ["rex"])
    assert [Path(command[1]).name for command in ran] == ["check_worktrunk_runtime.py"]
    assert "rex runtime check: rex is not installed" in capsys.readouterr().out


def test_rex_as_the_shim_without_rex_app_is_skipped(monkeypatch: pytest.MonkeyPatch,
                                                    capsys: pytest.CaptureFixture[str]) -> None:
    # A Mac with the rex component's shim but no Rex.app (Herdr may be its backend): skipped, never failed.
    monkeypatch.setattr(check_all, "changed_paths", lambda root, ref: ({"rex/init.lua"}, ""))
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
        "PATH": "/bin", "XDG_CONFIG_HOME": "/home/x/.config", "HERDR_HEAVY_DIR": "/shared", "LOOMATIC_LANE": "l"}))
    assert env == {"PATH": "/bin", "PYTHONDONTWRITEBYTECODE": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
                   "LOOMATIC_REX_AGENT_SETUP": "0", "LOOMATIC_HERDR_AGENT_SETUP": "0", "MUX_NOTICE_TTY": "none",
                   "HERDR_HEAVY_DIR_REQUIRED": "1"}


def test_the_remote_suite_script() -> None:
    script = check_all.remote_script(False, "2", ["-k", "a b"])
    assert script.endswith("python3 scripts/check_all.py --no-retry --jobs 2 -- -k 'a b'\n")
    assert check_all.remote_script(True).endswith("scripts/check_all.py --jobs auto\n")
    assert 'UV_CACHE_DIR="${UV_CACHE_DIR:-' in script  # uv's cache survives the temporary HOME
    # Neither backend's pane, server or choice leaks into the remote suite.
    for name in ("HERDR_ENV", "HERDR_SOCKET_PATH", "HERDR_PANE_ID", "REX_BLOCK", "REX_SESSION", "REX_SERVER",
                 "REX_BIN_DIR", "REX_APP", "MUX_BACKEND"):
        assert f" -u {name} " in script, name
    assert check_all.ssh_command("me@box", "echo hi")[-2:] == ["me@box", "zsh -lc 'echo hi'"]


def test_suite_lines() -> None:
    passed = f"x\n{check_all.PASSED}\n===== 10 passed in 3.2s =====\n{check_all.FLAKY}t::a{check_all.FLAKY_END}\n"
    assert check_all.suite_line("box", 0, passed) == "machine box: hermetic suite passed (10 passed in 3.2s; " \
                                                     "flaky: t::a)"
    failed = check_all.suite_line("box", 1, f"  {check_all.FAILED}quoted\n{check_all.FAILED}t::b\n")
    assert failed.startswith("WARNING machine box: hermetic suite failed (exit 1) at t::b\n")
    assert check_all.suite_line("box", 255, "ssh: connect refused").startswith("WARNING machine box: unreachable")


def test_the_conftest_records_failed_tests_and_subtests_under_xdist(tmp_path: Path) -> None:
    """The real record check_all retries from: a plain failure and a unittest subTest failure, replayed from xdist
    workers; a passing test is not in it."""
    (tmp_path / "test_sample.py").write_text(
        "import unittest\n"
        "class T(unittest.TestCase):\n"
        "    def test_ok(self):\n        pass\n"
        "    def test_plain(self):\n        self.fail('no')\n"
        "    def test_sub(self):\n"
        "        for i in range(2):\n"
        "            with self.subTest(i=i):\n                self.assertEqual(i, 0)\n")
    cache = tmp_path / "cache"
    scripts = Path(check_all.__file__).resolve().parent
    result = subprocess.run([sys.executable, "-m", "pytest", "-p", "conftest", "-c", os.devnull, "--rootdir",
                             str(tmp_path), "-o", f"cache_dir={cache}", "-n", "1", "-q", str(tmp_path)],
                            cwd=tmp_path, env=os.environ | {"PYTHONPATH": str(scripts)}, capture_output=True,
                            text=True, check=False)
    assert result.returncode == 1, result.stdout + result.stderr
    assert check_all.failed_tests(cache) == ["test_sample.py::T::test_plain", "test_sample.py::T::test_sub"]


def test_selected_uses_word_boundaries_for_manifest_diff() -> None:
    # fable-b #14: substring matching must not select rex/herdr for unrelated words containing them.
    assert check_all.selected(set(), "+package = 'rexml'\n+description = 'superherdr'\n") == []
    assert check_all.selected(set(), "+[dependencies.rex]\n") == ["rex"]
    assert check_all.selected(set(), "+version = 'worktrunk 1'\n") == ["worktrunk"]


def test_selected_includes_harness_config_runtime_checks() -> None:
    # carbon-b F12: scripts/harness_config.py is imported by harness installers and must trigger runtime checks.
    selected = set(check_all.selected({"scripts/harness_config.py"}, ""))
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
    (repo / "rex").mkdir()
    (repo / "rex/init.lua").write_text("-- rex\n")
    _git(repo, "add", "rex/init.lua")
    _git(repo, "commit", "-qm", "touch rex")
    _git(repo, "checkout", "-q", "main")
    _git(repo, "merge", "-q", "--no-ff", "feat/rex", "-m", "merge feat/rex")
    _git(repo, "push", "-q", "origin", "main")

    paths, manifest_diff = check_all.changed_paths(repo, "origin/main")
    assert "rex/init.lua" in paths, paths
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
    # fable-b #10: the local pytest gate must not inherit the caller's real HOME or mux/harness variables.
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
    scripts = Path(check_all.__file__).resolve().parent
    caller_env = {
        **os.environ,
        "PYTHONPATH": str(scripts),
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
        [sys.executable, "-m", "pytest", "-p", "conftest", "-c", os.devnull, "--rootdir", str(tmp_path),
         "-o", f"cache_dir={cache}", "-q", str(tmp_path / "test_probe.py")],
        cwd=tmp_path, env=caller_env, capture_output=True, text=True, check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    observed = json.loads(out_file.read_text())
    assert observed["home"] and observed["home"] != str(caller_home), (
        f"conftest inherited caller HOME {caller_home!s}"
    )
    assert observed["leaked"] == {}, f"conftest leaked caller mux/harness vars: {observed['leaked']}"
    assert observed["uv_cache_dir"] == str(uv_cache)


# ---- Package T (#43): pytest-xdist --dist=worksteal and check_all.py --impacted [REF] ----

FAST_CORE_TESTS = frozenset({
    "scripts/test_root_contracts.py",
    "scripts/test_skill_sizes.py",
    "scripts/test_skill_frontmatter.py",
    "scripts/test_bootstrap_manifest.py",
    "scripts/test_script_checks.py",
})


def _uses_worksteal(argv: list[str]) -> bool:
    return "--dist=worksteal" in argv or any(
        argv[i] == "--dist" and i + 1 < len(argv) and argv[i + 1] == "worksteal"
        for i in range(len(argv))
    )


def _has_dist_flag(argv: list[str]) -> bool:
    return any(arg == "--dist" or arg.startswith("--dist=") for arg in argv)


def _run_main(argv: list[str], capsys: pytest.CaptureFixture[str]) -> tuple[int, str, str]:
    try:
        code = check_all.main(argv)
    except SystemExit as raised:
        code = raised.code if isinstance(raised.code, int) else 1
    captured = capsys.readouterr()
    return code, captured.out, captured.err


def _pytest_test_files(argv: list[str]) -> list[str]:
    """Normalize explicit `scripts/test_*.py` file targets passed to pytest."""
    root = check_all.repo_root().resolve()
    files: list[str] = []
    for arg in argv:
        if arg.startswith("-") or "=" in arg:
            continue
        p = Path(arg)
        if p.is_absolute():
            try:
                rel = p.resolve().relative_to(root).as_posix()
            except ValueError:
                rel = arg
        else:
            rel = arg.removeprefix("./")
        if rel.startswith("scripts/test_") and rel.endswith(".py"):
            files.append(rel)
    return files


def _all_repo_test_files() -> set[str]:
    root = check_all.repo_root().resolve()
    return {p.relative_to(root).as_posix() for p in (root / "scripts").glob("test_*.py")}


def _is_full_suite(targets: list[str]) -> bool:
    return not targets or _all_repo_test_files() <= set(targets)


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


def _parse_checked(argv: list[str], capsys: pytest.CaptureFixture[str]) -> check_all.argparse.Namespace:
    args = None
    code = 0
    try:
        args = check_all.parse(argv)
    except SystemExit as raised:
        code = raised.code if isinstance(raised.code, int) else 1
    captured = capsys.readouterr()
    assert code == 0 and args is not None, f"parse({argv!r}) exited {code}: {captured.err}"
    return args


def test_impacted_flag_parsing_defaults_and_refuses_runtime_only(capsys: pytest.CaptureFixture[str]) -> None:
    # Package T item 5: --impacted [REF] defaults to origin/main, accepts an explicit REF, and clashes with --runtime-only.
    default_args = _parse_checked(["--impacted"], capsys)
    assert getattr(default_args, "impacted", None) == "origin/main"

    explicit_args = _parse_checked(["--impacted", "main"], capsys)
    assert getattr(explicit_args, "impacted", None) == "main"

    with pytest.raises(SystemExit) as raised:
        check_all.parse(["--changed", "--runtime-only", "--impacted"])
    err = capsys.readouterr().err
    assert raised.value.code == 2 and "--impacted" in err, err


def test_impacted_selects_mapped_component_tests_and_fast_core_with_reasons(
        fake_pytest: Path, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    # Package T item 5: a mapped component change runs its tests + always-on fast core (not unrelated suites) and prints why.
    (fake_pytest / "first.code").write_text("0")
    monkeypatch.setattr(check_all, "changed_paths", lambda root, ref: ({"discord/bin/discord"}, ""))

    code, out, err = _run_main(["--impacted", "main", "--no-retry"], capsys)
    assert code == 0, f"exit {code}\nstdout:\n{out}\nstderr:\n{err}"
    logged = calls(fake_pytest)
    assert len(logged) == 1, logged
    targets = _pytest_test_files(logged[0])
    assert targets, f"expected targeted test files for discord/bin/discord, got full suite: {logged[0]}"
    assert "scripts/test_discord_cli.py" in targets, targets
    assert FAST_CORE_TESTS <= set(targets), f"fast core missing from impacted targets: {FAST_CORE_TESTS - set(targets)}"
    assert "scripts/test_vast_llm.py" not in targets and "scripts/test_azure_llm.py" not in targets, targets
    assert "discord/bin/discord" in out and "test_discord_cli.py" in out, out


def test_impacted_selects_direct_test_and_imported_script_modules(
        fake_pytest: Path, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    # Package T item 5: changed test files, scripts modules, and forge modules map to their tests + fast core.
    (fake_pytest / "first.code").write_text("0")
    cases = [
        ({"scripts/test_discord_cli.py"}, {"scripts/test_discord_cli.py"}, "scripts/test_vast_llm.py"),
        ({"scripts/skill_selection.py"}, {"scripts/test_skill_selection.py"}, "scripts/test_vast_llm.py"),
        ({"skills/forge-pr-workflow/scripts/forge/testing.py"},
         {"scripts/test_forge_task.py", "scripts/test_forge_task_tests.py"}, "scripts/test_vast_llm.py"),
    ]
    for changed, expected, excluded in cases:
        (fake_pytest / "calls.log").unlink(missing_ok=True)
        monkeypatch.setattr(check_all, "changed_paths", lambda root, ref, paths=changed: (set(paths), ""))
        code, out, err = _run_main(["--impacted", "main", "--no-retry"], capsys)
        assert code == 0, f"{changed}: exit {code}\nstdout:\n{out}\nstderr:\n{err}"
        targets = _pytest_test_files(calls(fake_pytest)[0])
        assert expected <= set(targets), (changed, expected - set(targets), targets)
        assert FAST_CORE_TESTS <= set(targets), (changed, FAST_CORE_TESTS - set(targets))
        assert excluded not in targets, (changed, excluded, targets)
        for path in changed:
            assert path in out, (path, out)


def test_impacted_fails_closed_to_full_suite_on_unmapped_path(
        fake_pytest: Path, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    # Package T item 5: any changed path outside the path map fails closed to the full suite and prints why.
    (fake_pytest / "first.code").write_text("0")
    unmapped = "unmapped-area/new_tool.py"
    monkeypatch.setattr(check_all, "changed_paths", lambda root, ref: ({unmapped}, ""))

    code, out, err = _run_main(["--impacted", "main", "--no-retry"], capsys)
    assert code == 0, f"exit {code}\nstdout:\n{out}\nstderr:\n{err}"
    targets = _pytest_test_files(calls(fake_pytest)[0])
    assert _is_full_suite(targets), f"expected fail-closed full suite for unmapped path, got subset: {targets}"
    assert unmapped in out, out
    assert "full" in out.lower(), out


@pytest.mark.parametrize("infra_path", [
    "pyproject.toml",
    "uv.lock",
    ".github/workflows/ci.yml",
    "scripts/conftest.py",
    "scripts/check_all.py",
    "scripts/gate_python.py",
])
def test_impacted_fails_closed_to_full_suite_on_infrastructure_paths(
        infra_path: str, fake_pytest: Path, monkeypatch: pytest.MonkeyPatch,
        capsys: pytest.CaptureFixture[str]) -> None:
    # Package T item 5: infrastructure changes always select the full suite and print the triggering path.
    (fake_pytest / "first.code").write_text("0")
    monkeypatch.setattr(check_all, "changed_paths", lambda root, ref: ({infra_path}, ""))

    code, out, err = _run_main(["--impacted", "main", "--no-retry"], capsys)
    assert code == 0, f"{infra_path}: exit {code}\nstdout:\n{out}\nstderr:\n{err}"
    targets = _pytest_test_files(calls(fake_pytest)[0])
    assert _is_full_suite(targets), f"expected full suite for {infra_path}, got subset: {targets}"
    assert infra_path in out, out
    assert "full" in out.lower(), out


def test_impacted_handles_paths_with_spaces_from_nul_separated_diff(
        tmp_path: Path, fake_pytest: Path, monkeypatch: pytest.MonkeyPatch,
        capsys: pytest.CaptureFixture[str]) -> None:
    # Package T item 5: NUL-separated git diff preserves paths with spaces through --impacted selection and fallback.
    real_changed_paths = check_all.changed_paths
    repo = tmp_path / "repo"
    repo.mkdir()
    _git(repo, "init", "-q", "-b", "main")
    (repo / "README.md").write_text("init\n")
    _git(repo, "add", "README.md")
    _git(repo, "commit", "-qm", "init")
    _git(repo, "checkout", "-qb", "feat/spaces-impacted")

    # 1) Mapped docs path with spaces: stays targeted (fast core, no unrelated GPU suites) and prints full path.
    (repo / "docs").mkdir()
    mapped_space = "docs/guide with spaces.md"
    (repo / mapped_space).write_text("notes\n")
    _git(repo, "add", mapped_space)
    _git(repo, "commit", "-qm", "add doc with spaces")
    mapped_paths, _ = real_changed_paths(repo, "main")
    assert mapped_paths == {mapped_space}, mapped_paths

    (fake_pytest / "first.code").write_text("0")
    monkeypatch.setattr(check_all, "changed_paths", lambda root, ref: (set(mapped_paths), ""))
    code, out, err = _run_main(["--impacted", "main", "--no-retry"], capsys)
    assert code == 0, f"exit {code}\nstdout:\n{out}\nstderr:\n{err}"
    targets = _pytest_test_files(calls(fake_pytest)[0])
    assert FAST_CORE_TESTS <= set(targets), targets
    assert "scripts/test_vast_llm.py" not in targets, targets
    assert mapped_space in out, out

    # 2) Unmapped path with spaces: fails closed to the full suite and prints the intact path.
    unmapped_space = "weird dir/tool with spaces.py"
    (repo / "weird dir").mkdir()
    (repo / unmapped_space).write_text("# unmapped\n")
    unmapped_paths, _ = real_changed_paths(repo, "main")
    assert unmapped_space in unmapped_paths, unmapped_paths

    (fake_pytest / "calls.log").unlink(missing_ok=True)
    monkeypatch.setattr(check_all, "changed_paths", lambda root, ref: (set(unmapped_paths), ""))
    code, out, err = _run_main(["--impacted", "main", "--no-retry"], capsys)
    assert code == 0, f"exit {code}\nstdout:\n{out}\nstderr:\n{err}"
    targets = _pytest_test_files(calls(fake_pytest)[0])
    assert _is_full_suite(targets), f"expected full suite for {unmapped_space!r}, got subset: {targets}"
    assert unmapped_space in out, out
    assert "full" in out.lower(), out


# ---- Issue #2: --machine reports missing zsh clearly instead of generic exit-127, with no shell fallback ----

NO_ZSH_FIX = "install zsh there; on umbrelOS after every OS update: sudo apt-get install -y zsh"


def _fake_remote_ssh_env(tmp_path: Path, monkeypatch: pytest.MonkeyPatch, *, has_zsh: bool,
                         ssh_down: bool = False) -> None:
    """Fake ssh on PATH running `sh -c "$last"` on a remote PATH with or without zsh (or exit 255 when down)."""
    no_zsh_system = tmp_path / "no-zsh-system"
    no_zsh_system.mkdir(exist_ok=True)
    for raw in gate_python.SYSTEM_DIRS:
        directory = Path(raw)
        for entry in directory.iterdir() if directory.is_dir() else ():
            if entry.name != "zsh" and not entry.name.startswith("python") \
                    and not os.path.lexists(no_zsh_system / entry.name):
                (no_zsh_system / entry.name).symlink_to(entry)
    no_zsh_path = os.pathsep.join([str(gate_python.python_dir()), str(no_zsh_system)])
    with_zsh_bin = tmp_path / "with-zsh-bin"
    with_zsh_bin.mkdir(exist_ok=True)
    fake_zsh = with_zsh_bin / "zsh"
    fake_zsh.write_text('#!/bin/sh\n[ "$1" = "-lc" ] && exec sh -c "$2"\nexit 2\n')
    fake_zsh.chmod(0o755)
    remote_path = os.pathsep.join([str(with_zsh_bin), no_zsh_path]) if has_zsh else no_zsh_path

    bin_dir = tmp_path / "fake-ssh-bin"
    bin_dir.mkdir(exist_ok=True)
    ssh = bin_dir / "ssh"
    ssh.write_text(
        '#!/bin/sh\n'
        'for last; do :; done\n'
        'if [ -n "$FAKE_SSH_DOWN" ]; then echo "ssh: connect to host box: Connection refused" >&2; exit 255; fi\n'
        'PATH="$FAKE_REMOTE_PATH" exec sh -c "$last"\n'
    )
    ssh.chmod(0o755)
    monkeypatch.setenv("PATH", os.pathsep.join([str(bin_dir), no_zsh_path]))
    monkeypatch.setenv("FAKE_REMOTE_PATH", remote_path)
    if ssh_down:
        monkeypatch.setenv("FAKE_SSH_DOWN", "1")
    else:
        monkeypatch.delenv("FAKE_SSH_DOWN", raising=False)


def test_remote_suite_missing_zsh_fails_clearly_without_fallback(
        tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    marker = tmp_path / "ran-in-fallback"
    _fake_remote_ssh_env(tmp_path, monkeypatch, has_zsh=False)
    monkeypatch.setattr(
        check_all, "remote_script",
        lambda *_, **__: (f"touch {shlex.quote(str(marker))}; "
                          f"printf '%s\\n===== 1 passed in 0.1s =====\\n' {shlex.quote(check_all.PASSED)}\n"),
    )
    line = check_all.RemoteSuites(tmp_path, ["umbrel"]).one("umbrel", "me@box", b"")
    assert not marker.exists(), "remote suite ran under a fallback shell instead of refusing missing zsh"
    assert line.startswith("WARNING machine umbrel:"), line
    assert "zsh is not installed" in line, line
    assert NO_ZSH_FIX in line, line
    assert "unreachable over SSH" not in line, line
    assert "hermetic suite failed" not in line, line


def test_remote_suite_ssh_unreachable_keeps_unreachable_wording(
        tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    marker = tmp_path / "ran"
    _fake_remote_ssh_env(tmp_path, monkeypatch, has_zsh=False, ssh_down=True)
    monkeypatch.setattr(check_all, "remote_script", lambda *_, **__: f"touch {shlex.quote(str(marker))}\n")
    line = check_all.RemoteSuites(tmp_path, ["umbrel"]).one("umbrel", "me@box", b"")
    assert not marker.exists()
    assert line.startswith("WARNING machine umbrel: unreachable over SSH"), line
    assert "zsh is not installed" not in line, line


def test_remote_suite_zsh_present_passes_and_other_exit_127_is_not_missing_zsh(
        tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    marker = tmp_path / "ran"
    _fake_remote_ssh_env(tmp_path, monkeypatch, has_zsh=True)
    monkeypatch.setattr(
        check_all, "remote_script",
        lambda *_, **__: (f"touch {shlex.quote(str(marker))}; "
                          f"printf '%s\\n===== 1 passed in 0.1s =====\\n' {shlex.quote(check_all.PASSED)}\n"),
    )
    ok_line = check_all.RemoteSuites(tmp_path, ["umbrel"]).one("umbrel", "me@box", b"")
    assert marker.exists()
    assert ok_line == "machine umbrel: hermetic suite passed (1 passed in 0.1s)", ok_line

    # When zsh is installed, another exit-127 inside the suite must stay a suite failure, not a missing-zsh warning.
    monkeypatch.setattr(check_all, "remote_script", lambda *_, **__: "echo 'uv: command not found' >&2; exit 127\n")
    fail_line = check_all.RemoteSuites(tmp_path, ["umbrel"]).one("umbrel", "me@box", b"")
    assert fail_line.startswith("WARNING machine umbrel: hermetic suite failed (exit 127)"), fail_line
    assert "zsh is not installed" not in fail_line, fail_line
