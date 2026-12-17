#!/usr/bin/env python3
"""Rerun a nightly run's failed jobs once when no runner acquired them (stage 17, #240; nightly-rerun.yml).

GitHub's hosted macOS runners are scarce: a job no runner picks up ends completed, conclusion `cancelled` (or
`failure`), with no steps, no runner name and the failure annotation "The job was not acquired by Runner of type hosted
even after multiple attempts" (run 49833261073, 2026-12-16). A job that started, whatever ended it (a test, a setup
step, its timeout, a cancellation), has steps and a runner.

The run's failed jobs are rerun with `gh run rerun <id> --failed` only on its first attempt and only when every failed
job is one no runner acquired: never more than once per run, and never for a test failure (`--failed` would rerun it
too, so a run with any started failed job is left as it is). The caller runs after the run completed: GitHub reruns
only a completed run. The run's current attempt is read first: a rerun of this workflow's own first-attempt run
(its event still says attempt 1) acts on nothing once the nightly run has a later attempt. A requested rerun is
logged as a notice annotation naming the jobs, so its attempt 2 shows whether GitHub reran them (whether
`--failed` reruns `cancelled` jobs is undocumented). Standard library only, on the runner's python3; `gh` reads
GH_TOKEN.
"""
from __future__ import annotations

import argparse
import json
import os
import subprocess
import sys
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass

NOT_ACQUIRED = "was not acquired by Runner"
PASSED = frozenset({"success", "skipped", "neutral"})
PAGE = 100

Gh = Callable[[list[str]], str]


@dataclass(frozen=True)
class Decision:
    rerun: bool
    reason: str
    jobs: tuple[str, ...] = ()


def never_started(job: Mapping) -> bool:
    """No step ran and no runner took the job."""
    return not job.get("steps") and not job.get("runner_name")


def not_acquired(job: Mapping, annotations: Sequence[Mapping]) -> bool:
    """A job no runner acquired: ended cancelled or failed without starting, with GitHub's annotation saying so."""
    return (job.get("conclusion") in {"cancelled", "failure"} and never_started(job)
            and any(note.get("annotation_level") == "failure" and NOT_ACQUIRED in str(note.get("message") or "")
                    for note in annotations))


def decide(attempt: int, jobs: Sequence[Mapping], annotations: Mapping[int, Sequence[Mapping]]) -> Decision:
    """Whether to rerun the run's failed jobs: its first attempt, and every failed job one no runner acquired."""
    if attempt != 1:
        return Decision(False, f"attempt {attempt}: a run's failed jobs are rerun at most once, after its first attempt")
    failed = [job for job in jobs if job.get("conclusion") not in PASSED]
    if not failed:
        return Decision(False, "no failed job")
    started = tuple(str(job.get("name")) for job in failed if not not_acquired(job, annotations.get(job["id"], ())))
    if started:
        return Decision(False, "not rerun: these failed jobs were not runner acquisition failures (a test, setup or "
                               "timeout failure, or a cancellation): " + ", ".join(started), started)
    return Decision(True, "every failed job was not acquired by a runner",
                    tuple(str(job.get("name")) for job in failed))


def run_gh(args: list[str]) -> str:
    return subprocess.run(["gh", *args], check=True, capture_output=True, text=True).stdout


def current_attempt(gh: Gh, repo: str, run_id: int) -> int:
    """The run's latest attempt (GitHub's `run_attempt`), which a rerun since the event advanced."""
    return int(json.loads(gh(["api", f"repos/{repo}/actions/runs/{run_id}"]))["run_attempt"])


def attempt_jobs(gh: Gh, repo: str, run_id: int, attempt: int) -> list[dict]:
    jobs: list[dict] = []
    page = 1
    while True:
        data = json.loads(gh(["api", f"repos/{repo}/actions/runs/{run_id}/attempts/{attempt}/jobs"
                                     f"?per_page={PAGE}&page={page}"]))
        batch = data.get("jobs", [])
        jobs.extend(batch)
        if len(batch) < PAGE or len(jobs) >= int(data.get("total_count", 0)):
            return jobs
        page += 1


def job_annotations(gh: Gh, repo: str, jobs: Sequence[Mapping]) -> dict[int, list[dict]]:
    """The annotations of the failed jobs that never started (a job's id is its check run's)."""
    return {job["id"]: json.loads(gh(["api", f"repos/{repo}/check-runs/{job['id']}/annotations?per_page={PAGE}"]))
            for job in jobs if job.get("conclusion") not in PASSED and never_started(job)}


def main(argv: list[str] | None = None, gh: Gh = run_gh) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--repo", default=os.environ.get("GITHUB_REPOSITORY", ""), help="owner/name")
    parser.add_argument("--run-id", type=int, required=True)
    parser.add_argument("--attempt", type=int, required=True, help="the run's attempt that completed")
    parser.add_argument("--dry-run", action="store_true", help="decide and report, rerun nothing")
    args = parser.parse_args(argv)
    if not args.repo:
        parser.error("--repo (or GITHUB_REPOSITORY) is required")
    try:
        latest = current_attempt(gh, args.repo, args.run_id) if args.attempt == 1 else args.attempt
        if latest != args.attempt:
            decision = Decision(False, f"the run is at attempt {latest} already: a run's failed jobs are rerun at most "
                                       "once, after its first attempt")
        elif args.attempt == 1:
            jobs = attempt_jobs(gh, args.repo, args.run_id, args.attempt)
            decision = decide(args.attempt, jobs, job_annotations(gh, args.repo, jobs))
        else:
            decision = decide(args.attempt, [], {})
        print(f"run {args.run_id} attempt {args.attempt}: {decision.reason}")
        for name in decision.jobs:
            print(f"  {name}")
        if decision.rerun and not args.dry_run:
            gh(["run", "rerun", str(args.run_id), "--failed", "--repo", args.repo])
            print(f"::notice title=nightly-rerun::rerun requested (gh run rerun {args.run_id} --failed) for "
                  f"{len(decision.jobs)} job(s) no runner acquired: {', '.join(decision.jobs)}; run {args.run_id} "
                  f"attempt {args.attempt + 1} shows whether GitHub reran them")
    except subprocess.CalledProcessError as error:
        print(f"nightly_rerun: gh {' '.join(error.cmd[1:])} failed: {(error.stderr or '').strip()}", file=sys.stderr)
        return 1
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as handle:
            rerun = "rerun requested" if decision.rerun and not args.dry_run else "no rerun"
            handle.write(f"run {args.run_id} attempt {args.attempt}: {rerun}; {decision.reason}\n")
            for name in decision.jobs:
                handle.write(f"- {name}\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
