"""mux-job's generic logic in process, against the in-memory fake provider (tests/fakes/fake_provider.py).

What mux_job.core asks of its provider, whatever the multiplexer: the job's pane opened labeled job-<name> with only
the runner (its command stays in the record), a stray labeled pane refused with the provider's read hint (in any
workspace), a running job refused and a finished one's pane closed, the runner's sidebar status and its own close, the
end notification by capability (program-status: only with --notify; without it always), a moved pane followed and
recorded, a stop before the runner started, a window gone, an owner pane gone, and a failed Codex wake told through
notify after the wait kept what its notices need (prepare_notify). The Rex and Herdr providers' own behavior is the contract suite's
(test_mux_provider_contract.py); the subprocess suites of each provider (test_mux_rex_job, test_mux_herdr_job) stay
until their unique scenarios are mapped (#211, 10d).
"""
from __future__ import annotations

import argparse
import json
import os
import signal
from collections.abc import Iterator
from pathlib import Path

import pytest

from fake_provider import FakeProvider
from mux_job import core
from mux_shared import Capability


@pytest.fixture
def home(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    monkeypatch.setenv("XDG_STATE_HOME", str(tmp_path / "state"))
    for name in list(os.environ):
        if name.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "MUX_JOB_", "CODEX_", "CLAUDE_CODE_")):
            monkeypatch.delenv(name)
    monkeypatch.setenv("MUX_JOB_CLOSE_DELAY_S", "0")
    monkeypatch.setenv("MUX_JOB_AUTO_PRUNE", "0")
    monkeypatch.setenv("MUX_JOB_STOP_RECORD_S", "0.2")
    (tmp_path / "project").mkdir()
    return tmp_path


@pytest.fixture
def signals() -> Iterator[None]:
    """The runner installs its own handlers: put the test process's back."""
    saved = {signum: signal.getsignal(signum) for signum in (signal.SIGHUP, signal.SIGTERM, signal.SIGINT)}
    yield
    for signum, handler in saved.items():
        signal.signal(signum, handler)


def provider(*capabilities: Capability) -> FakeProvider:
    fake = FakeProvider(frozenset(capabilities), error=core.job_error)
    fake.own = fake.add_pane("caller")
    return fake


def run_job(jobs: core.JobCore, home: Path, name: str, *command: str, keep_open: bool = False, notify: bool = False,
            workspace: str | None = None) -> int:
    args = argparse.Namespace(name=name, cwd=str(home / "project"), command=list(command), keep_open=keep_open,
                              notify=notify, workspace=workspace)
    return jobs.run(args)


def run_runner(jobs: core.JobCore, fake: FakeProvider, name: str) -> int:
    """The runner, as the job's pane runs it: this process is that pane (own pane), its command from the record."""
    data = jobs.store.read_record(name) or {}
    fake.own = str(data["pane_id"])
    return core.Runner(jobs, name, str(data["token"]), []).run()


def test_run_opens_a_labeled_pane_with_only_the_runner_and_records_its_ids(home: Path, capsys) -> None:
    fake = provider()
    jobs = core.JobCore(fake, "doc\n\nmore", Path("/runner.py"))
    assert run_job(jobs, home, "build", "sh", "-c", "echo secret=hunter2") == 0
    pane = next(pane for pane in fake.panes.values() if pane.label == "job-build")
    token = jobs.store.read_record("build")["token"]
    assert pane.argv[-5:] == ["/runner.py", "runner", "build", "--token", token]  # no `--`, no command
    assert pane.env["FAKE_CLI"] == "/fake/cli" and pane.env["XDG_STATE_HOME"] == str(home / "state")
    record = jobs.store.read_record("build")
    assert (record["backend"], record["pane_id"], record["workspace_id"]) == ("fake", pane.pane_id, "ws1")
    assert record["command"] == ["sh", "-c", "echo secret=hunter2"]
    assert "owner_pane" not in record  # FAKE_PANE_ID is unset here
    assert f"started job build: sh in pane job-build ({pane.pane_id}, workspace ws1)" in capsys.readouterr().out


def test_a_workspace_is_resolved_by_the_provider_and_outside_a_pane_one_is_needed(home: Path) -> None:
    fake = provider()
    fake.workspaces_by_id["ws2"] = "other"
    jobs = core.JobCore(fake)
    run_job(jobs, home, "lint", "true", workspace="other")
    assert jobs.store.read_record("lint")["workspace_id"] == "ws2"
    fake.own = None
    with pytest.raises(core.JobError, match="pass --workspace"):
        run_job(jobs, home, "docs", "true")


def test_a_stray_labeled_pane_is_refused_with_the_providers_read_hint(home: Path) -> None:
    fake = provider()
    stray = fake.add_pane("job-api")
    jobs = core.JobCore(fake)
    with pytest.raises(core.JobError) as refused:
        run_job(jobs, home, "api", "true")
    assert str(refused.value) == (f"pane {stray} is labeled job-api but mux-job has no record of it (left over or "
                                  f"started by hand); read it (fake read {stray}) and close it yourself, then run "
                                  "again")
    assert jobs.store.read_record("api") is None


def test_a_stray_labeled_pane_in_another_workspace_is_refused_too(home: Path) -> None:
    # The job records are this machine's, whatever workspace a job opened in: the stray check lists every one.
    fake = provider()
    fake.workspaces_by_id["ws2"] = "other"
    stray = fake.add_pane("job-api", "ws2")
    jobs = core.JobCore(fake)
    with pytest.raises(core.JobError, match=f"pane {stray} is labeled job-api but mux-job has no record of it"):
        run_job(jobs, home, "api", "true")
    assert ("list_panes", None) in fake.calls
    assert jobs.store.read_record("api") is None


def test_a_running_job_is_refused_and_a_finished_one_closes_its_previous_pane(home: Path, capsys) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "api", "sleep", "9")
    first = jobs.store.read_record("api")["pane_id"]
    jobs.store.update("api", jobs.store.read_record("api")["token"], runner_pid=os.getpid(),
                      runner_started=core.pid_started(os.getpid()), state="running")
    with pytest.raises(core.JobError, match=r"api is still running \(pane job-api"):
        run_job(jobs, home, "api", "true")
    jobs.store.update("api", jobs.store.read_record("api")["token"], state="done", exit_code=0, runner_pid=None)
    capsys.readouterr()
    run_job(jobs, home, "api", "true")
    assert first not in fake.panes
    assert ("close_pane", first) in fake.calls
    assert "(closed the pane of its previous run, done)" in capsys.readouterr().out


@pytest.mark.parametrize(("capabilities", "notify", "notified"), [
    ((), False, True), ((), True, True),
    ((Capability.PROGRAM_STATUS,), False, False), ((Capability.PROGRAM_STATUS,), True, True)])
def test_the_end_notifies_with_notify_or_always_without_program_status(
        home: Path, signals: None, capabilities: tuple[Capability, ...], notify: bool, notified: bool) -> None:
    fake = provider(*capabilities)
    jobs = core.JobCore(fake)
    run_job(jobs, home, "build", "sh", "-c", "echo ok", notify=notify)
    pane = jobs.store.read_record("build")["pane_id"]
    assert run_runner(jobs, fake, "build") == 0
    assert [row["state"] for row in fake.sidebar] == ["working", "done"]
    assert {row["source"] for row in fake.sidebar} == {"loomatic:mux-job"}
    assert fake.sidebar[-1]["text"].startswith("build: sh finished at")
    assert fake.sidebar[-1]["title"].startswith("job-build: sh finished at")
    if notified:
        assert len(fake.notices) == 1, fake.notices
        [(title, body, sound, here, whole)] = fake.notices
        assert (title, sound, here, whole) == ("Job build done", "done", True, False)  # a job's may be shortened
        assert body.startswith("build: sh finished at")
    else:
        assert fake.notices == []
    assert pane not in fake.panes  # it closed its own pane
    assert jobs.store.read_record("build")["state"] == "done"
    assert (home / "state/mux-job/fake/build.result").read_text().endswith("RESULT: done\n")


def test_a_failure_reports_the_error_with_the_log_hint_only_in_the_notification(home: Path, signals: None) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "tests", "sh", "-c", "exit 3")
    assert run_runner(jobs, fake, "tests") == 3
    error = fake.sidebar[-1]
    assert error["state"] == "error"
    assert error["text"].endswith(". Log: mux-job log tests")
    assert error["title"].startswith("job-tests: sh failed at") and "Log:" not in error["title"]
    [(title, body, sound, _, _)] = fake.notices
    assert (title, sound) == ("Job tests failed", "request")
    assert "exit 3" in body and body.endswith("Log: mux-job log tests")
    assert "RESULT: BLOCKED exit 3" in (home / "state/mux-job/fake/tests.result").read_text()


def test_a_moved_pane_is_followed_recorded_and_closed_where_it_is(home: Path, capsys) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "roam", "sleep", "9", keep_open=True)
    token = jobs.store.read_record("roam")["token"]
    jobs.store.update("roam", token, state="done", exit_code=0)
    moved = fake.move(jobs.store.read_record("roam")["pane_id"])
    capsys.readouterr()
    assert jobs.status(["roam"], as_json=True) == 0
    assert json.loads(capsys.readouterr().out)["jobs"][0]["window_open"] is True
    assert jobs.store.read_record("roam")["pane_id"] == moved  # recorded where it is now
    assert jobs.clean(["roam"], keep_files=False) == 0
    assert moved not in fake.panes
    assert ("close_pane", moved) in fake.calls


def test_a_stop_before_the_runner_started_records_it_and_closes_the_pane(home: Path, capsys) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "early", "sleep", "9")
    pane = jobs.store.read_record("early")["pane_id"]
    capsys.readouterr()
    assert jobs.stop(["early"]) == 0
    assert pane not in fake.panes
    record = jobs.store.read_record("early")
    assert (record["state"], record["exit_code"]) == ("stopped", 143)
    assert "early: stopped (exit 143); pane closed" in capsys.readouterr().out


def test_a_pane_closed_before_its_runner_wrote_is_gone(home: Path) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "lost", "true")
    fake.vanish(jobs.store.read_record("lost")["pane_id"])
    text = jobs.wait_for(["lost"], 0.05)
    assert "its pane closed or its runner died before it finished" in text
    assert text.endswith("RESULT: BLOCKED gone")


def test_an_owner_pane_that_is_gone_is_tagged(home: Path, capsys, monkeypatch: pytest.MonkeyPatch) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    monkeypatch.setenv("FAKE_PANE_ID", str(fake.own))
    run_job(jobs, home, "own", "true")
    token = jobs.store.read_record("own")["token"]
    jobs.store.update("own", token, state="done", exit_code=0)
    fake.vanish(str(fake.own))
    capsys.readouterr()
    jobs.status(["own"], as_json=False)
    assert f"owner {fake.own} (pane gone)" in capsys.readouterr().out


def test_a_detaching_wait_prepares_its_notices_and_a_failed_wake_notifies(
        home: Path, capsys, monkeypatch: pytest.MonkeyPatch) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "quick", "true")
    monkeypatch.setattr(core, "detach", lambda: False)
    parser = jobs.parser()
    args = parser.parse_args(["wait", "quick", "--thread", "thread-1"])
    assert jobs.wait(args, parser) == 0
    assert fake.prepared == 1
    assert "armed: mux-job wait quick wakes Codex thread thread-1" in capsys.readouterr().out
    monkeypatch.setenv("PATH", str(home / "empty"))
    jobs.wake_codex("thread-1", "outcome line")
    assert fake.notices == [("mux-job wait could not wake Codex thread thread-1", "outcome line", "request", False,
                            False)]
