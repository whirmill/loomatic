"""The nightly's automatic rerun (stage 17, #240): .github/workflows/nightly-rerun.yml runs after a nightly run
completes and .github/scripts/nightly_rerun.py reruns the run's failed jobs (`gh run rerun <id> --failed`) only after
its first attempt and only when every failed job is one no runner acquired (ended cancelled or failed with no steps,
no runner and GitHub's "was not acquired by Runner" annotation); never for a job that started (a test failure).
The job shapes are those of run 49833261073 (2026-12-16). Hermetic: a fake `gh`, no network.
"""
from __future__ import annotations

import importlib.util
import json
import os
import subprocess
import sys
from pathlib import Path
from types import ModuleType

import pytest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / ".github/scripts/nightly_rerun.py"
WORKFLOW = ROOT / ".github/workflows/nightly-rerun.yml"
REPO, RUN = "owner/name", 49833261073
NOT_ACQUIRED = [{"annotation_level": "failure", "title": "",
                 "message": "The job was not acquired by Runner of type hosted even after multiple attempts"},
                {"annotation_level": "notice", "title": "",
                 "message": "Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer "
                            "queue times."}]


def script() -> ModuleType:
    assert SCRIPT.is_file(), f"no {SCRIPT.relative_to(ROOT)}"
    spec = importlib.util.spec_from_file_location("nightly_rerun", SCRIPT)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


def job(number: int, name: str, conclusion: str, started: bool = True) -> dict:
    steps = [{"name": "Set up job", "conclusion": "success"}, {"name": "Tests", "conclusion": conclusion}]
    return {"id": number, "name": name, "status": "completed", "conclusion": conclusion,
            "runner_name": "GitHub Actions 1000" if started else "", "steps": steps if started else []}


PASSED = [job(1, "mux-lane-a (ubuntu-latest) / pytest", "success"), job(2, "ruff (ubuntu-latest)", "success"),
          job(3, "skipped", "skipped")]
UNACQUIRED = [job(10, "verify (macos-latest)", "cancelled", started=False),
              job(11, "python-units (macos-latest) / pytest", "cancelled", started=False)]
TEST_FAILURE = job(20, "mux-lane-b (macos-latest) / pytest", "failure")


def test_a_run_whose_failed_jobs_no_runner_acquired_is_rerun() -> None:
    decision = script().decide(1, [*PASSED, *UNACQUIRED], {10: NOT_ACQUIRED, 11: NOT_ACQUIRED})
    assert decision.rerun
    assert decision.jobs == ("verify (macos-latest)", "python-units (macos-latest) / pytest")


@pytest.mark.parametrize("attempt, jobs, annotations, reason", [
    # A test failure: the job started (steps, a runner).
    (1, [*PASSED, TEST_FAILURE], {}, "not runner acquisition failures"),
    # One test failure among unacquired jobs: --failed would rerun it too.
    (1, [*PASSED, *UNACQUIRED, TEST_FAILURE], {10: NOT_ACQUIRED, 11: NOT_ACQUIRED}, "mux-lane-b (macos-latest)"),
    # A job cancelled before it started (a superseded or cancelled run) carries no "not acquired" annotation.
    (1, [*PASSED, UNACQUIRED[0]], {10: NOT_ACQUIRED[1:]}, "verify (macos-latest)"),
    (1, [*PASSED, UNACQUIRED[0]], {}, "verify (macos-latest)"),
    # A started job that timed out or was cancelled.
    (1, [*PASSED, job(21, "installer (ubuntu-latest) / pytest", "cancelled")], {}, "installer"),
    (1, [*PASSED, job(22, "gpu (ubuntu-latest) / pytest", "timed_out")], {}, "gpu"),
    # Never more than once per run: the rerun's own attempt is left as it is.
    (2, [*PASSED, *UNACQUIRED], {10: NOT_ACQUIRED, 11: NOT_ACQUIRED}, "at most once"),
    (1, PASSED, {}, "no failed job"),
])
def test_no_rerun_for_a_started_job_a_second_attempt_or_a_green_run(attempt: int, jobs: list[dict],
                                                                     annotations: dict, reason: str) -> None:
    decision = script().decide(attempt, jobs, annotations)
    assert not decision.rerun
    assert reason in decision.reason


class FakeGh:
    """`gh api` over a run (its current attempt), its jobs (paged) and annotations, and `gh run rerun`, recording every
    call."""

    def __init__(self, jobs: list[dict], annotations: dict[int, list[dict]], current: int = 1) -> None:
        self.jobs, self.annotations, self.current, self.calls = jobs, annotations, current, []

    def __call__(self, args: list[str]) -> str:
        self.calls.append(args)
        if args == ["api", f"repos/{REPO}/actions/runs/{RUN}"]:
            return json.dumps({"id": RUN, "run_attempt": self.current, "status": "completed"})
        if args[:2] == ["api", f"repos/{REPO}/actions/runs/{RUN}/attempts/1/jobs?per_page=100&page=1"]:
            return json.dumps({"total_count": len(self.jobs), "jobs": self.jobs[:100]})
        if args[:2] == ["api", f"repos/{REPO}/actions/runs/{RUN}/attempts/1/jobs?per_page=100&page=2"]:
            return json.dumps({"total_count": len(self.jobs), "jobs": self.jobs[100:200]})
        if args[0] == "api" and "/check-runs/" in args[1]:
            return json.dumps(self.annotations.get(int(args[1].split("/")[-2]), []))
        if args[:2] == ["run", "rerun"]:
            return ""
        raise AssertionError(f"unexpected gh call {args}")


def reruns(gh: FakeGh) -> list[list[str]]:
    return [call for call in gh.calls if call[:2] == ["run", "rerun"]]


def test_main_reruns_the_failed_jobs_once_through_gh(tmp_path: Path, monkeypatch: pytest.MonkeyPatch,
                                                     capsys: pytest.CaptureFixture[str]) -> None:
    summary = tmp_path / "summary.md"
    monkeypatch.setenv("GITHUB_STEP_SUMMARY", str(summary))
    # Two pages of jobs: the unacquired ones on the second.
    many = [job(100 + n, f"job {n}", "success") for n in range(120)]
    gh = FakeGh([*many, *UNACQUIRED], {10: NOT_ACQUIRED, 11: NOT_ACQUIRED})
    assert script().main(["--repo", REPO, "--run-id", str(RUN), "--attempt", "1"], gh=gh) == 0
    assert reruns(gh) == [["run", "rerun", str(RUN), "--failed", "--repo", REPO]]
    # Only the failed jobs that never started are asked for their annotations.
    assert sorted(call[1] for call in gh.calls if "/check-runs/" in call[1]) == [
        f"repos/{REPO}/check-runs/{number}/annotations?per_page=100" for number in (10, 11)]
    # The request is logged as a notice naming the jobs: attempt 2 shows whether GitHub reran them (whether
    # --failed reruns cancelled jobs is undocumented).
    notice = (f"::notice title=nightly-rerun::rerun requested (gh run rerun {RUN} --failed) for 2 job(s) no runner "
              f"acquired: verify (macos-latest), python-units (macos-latest) / pytest; run {RUN} attempt 2 shows "
              "whether GitHub reran them")
    assert notice in capsys.readouterr().out.splitlines()
    text = summary.read_text(encoding="utf-8")
    assert "rerun requested" in text
    assert "- verify (macos-latest)\n- python-units (macos-latest) / pytest\n" in text


@pytest.mark.parametrize("attempt, jobs, calls", [
    ("1", [*PASSED, *UNACQUIRED, TEST_FAILURE], 4),  # the run, the jobs page and two annotations, no rerun
    ("2", [*PASSED, *UNACQUIRED], 0),  # no API call at all
])
def test_main_requests_no_rerun_for_a_test_failure_or_a_second_attempt(attempt: str, jobs: list[dict],
                                                                       calls: int) -> None:
    gh = FakeGh(jobs, {10: NOT_ACQUIRED, 11: NOT_ACQUIRED})
    assert script().main(["--repo", REPO, "--run-id", str(RUN), "--attempt", attempt], gh=gh) == 0
    assert reruns(gh) == []
    assert len(gh.calls) == calls, gh.calls


def test_main_reads_the_runs_current_attempt_and_acts_on_nothing_after_a_rerun(
        capsys: pytest.CaptureFixture[str]) -> None:
    # A rerun of nightly-rerun's own first run: its event still says attempt 1, the nightly run is at attempt 2.
    gh = FakeGh([*PASSED, *UNACQUIRED], {10: NOT_ACQUIRED, 11: NOT_ACQUIRED}, current=2)
    assert script().main(["--repo", REPO, "--run-id", str(RUN), "--attempt", "1"], gh=gh) == 0
    assert reruns(gh) == []
    assert gh.calls == [["api", f"repos/{REPO}/actions/runs/{RUN}"]]
    assert "the run is at attempt 2 already" in capsys.readouterr().out


def test_the_script_runs_gh_from_path_and_fails_when_gh_fails(tmp_path: Path) -> None:
    # The command line the workflow runs, against a fake gh executable: a failing gh fails the step.
    log = tmp_path / "gh.log"
    fake = tmp_path / "bin/gh"
    fake.parent.mkdir()
    fake.write_text("#!/bin/sh\necho \"$*\" >> \"$GH_LOG\"\n"
                    "case \"$*\" in\n"
                    f"  'api repos/{REPO}/actions/runs/{RUN}') printf '%s' '{json.dumps({'run_attempt': 1})}' ;;\n"
                    f"  *attempts/1/jobs*) printf '%s' '{json.dumps({'total_count': 1, 'jobs': UNACQUIRED[:1]})}' ;;\n"
                    f"  *check-runs/10/*) printf '%s' '{json.dumps(NOT_ACQUIRED)}' ;;\n"
                    "  'run rerun'*) if [ -n \"$GH_FAIL\" ]; then echo 'HTTP 403' >&2; exit 1; fi ;;\n"
                    "esac\n", encoding="utf-8")
    fake.chmod(0o755)
    env = {"PATH": system_path(fake.parent), "HOME": str(tmp_path), "GH_LOG": str(log)}
    command = [sys.executable, str(SCRIPT), "--repo", REPO, "--run-id", str(RUN), "--attempt", "1"]
    assert SCRIPT.is_file()
    done = subprocess.run(command, env=env, capture_output=True, text=True, timeout=60, check=False)
    assert done.returncode == 0, done.stderr
    assert f"run rerun {RUN} --failed --repo {REPO}" in log.read_text(encoding="utf-8").splitlines()
    failed = subprocess.run(command, env=env | {"GH_FAIL": "1"}, capture_output=True, text=True, timeout=60,
                            check=False)
    assert failed.returncode == 1 and "HTTP 403" in failed.stderr


def test_the_workflow_runs_after_the_nightly_with_the_minimal_token() -> None:
    assert WORKFLOW.is_file(), f"no {WORKFLOW.relative_to(ROOT)}"
    text = WORKFLOW.read_text(encoding="utf-8")
    lines = text.splitlines()
    assert "\non:\n  workflow_run:\n    workflows: [nightly]\n    types: [completed]\n\n" in text
    # The workflow's token: rerun (actions: write), the jobs' annotations (checks: read: GET check-runs/<id>/annotations)
    # and the script's checkout (contents: read), nothing else.
    assert "\npermissions:\n  actions: write\n  checks: read\n  contents: read\n\njobs:\n" in text
    assert text.count("permissions:") == 1
    # A failed first attempt of the nightly's own scheduled or dispatched run of this repository: `workflows:` matches
    # a name, which a fork's pull request workflow could take (a fork's head branch may be named main too).
    start = lines.index("    if: >-") + 1
    end = next(index for index in range(start, len(lines)) if not lines[index].startswith("      "))
    assert " ".join(" ".join(lines[start:end]).split()) == (
        "${{ github.event.workflow_run.conclusion == 'failure' && github.event.workflow_run.run_attempt == 1"
        " && (github.event.workflow_run.event == 'schedule' || github.event.workflow_run.event == 'workflow_dispatch')"
        " && github.event.workflow_run.head_repository.full_name == github.repository }}")
    assert "GH_TOKEN: ${{ github.token }}" in text and "secrets." not in text
    assert ('run: python3 .github/scripts/nightly_rerun.py --repo "$GITHUB_REPOSITORY" --run-id "$RUN_ID" '
            '--attempt "$RUN_ATTEMPT"') in text
    assert "RUN_ATTEMPT: ${{ github.event.workflow_run.run_attempt }}" in text
    assert os.access(SCRIPT, os.X_OK)
