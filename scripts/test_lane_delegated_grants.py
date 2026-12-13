#!/usr/bin/env python3
"""Issue #116: delegated authority grants (#103 phase 1).

Pins:
- CLI contract:
  - `lane grant add <sub> --repo <path|*> --cap <cap>... [--answers <class>...] [--expires <date|Nd>] --quote <text>`
    writes an atomic machine-local JSON grant record under `${XDG_STATE_HOME:-~/.local/state}/lane/grants/<id>.json`
    (never inside the repository); prints the grant id; attaches `grant`, `expires` and capabilities to `<sub>`'s
    record.
  - `lane grant list` lists grants (with id, subject, capabilities and status).
  - `lane grant show <id>` shows the grant to its owning root, and verifies it fail-closed for the subject sub
    (active, not expired, not revoked, bound to sub's pane + generation, matching sub's coordinator pane);
    answers flow down by `lane send <sub>` citing the grant id.
  - `lane grant revoke <id>` marks the grant revoked (keeps the record on disk for audit) and cascades
    `set_record_allow` to the sub and every lane carrying that grant (local records and remote mirrors,
    reporting unreachable mirrors). `lane close <sub>` revokes the sub's active grants.
- Writer / revoker authorization: only a depth-0 root whose pane is `<sub>`'s recorded coordinator may add or
  revoke a grant; refused inside any lane (including a bound depth-1 sub-coordinator and depth-2 children) and
  refused from another depth-0 root. Subject must be a live coordinator lane.
- Mandatory expiry and quote: default expiry 14 days when `--expires` is omitted, maximum 90 days (`Nd` or ISO
  date `YYYY-MM-DD`); `<= 0d`, `> 90d`, past dates, `never`/`none`, missing/empty `--quote` and missing `--repo`
  are refused with zero side effects.
- Capability subset chain: `allow <= sub.allow <= grant`; child lanes inherit `grant` and `expires` on `start
  --allow` and `lane allow`; narrowing `sub.allow` narrows what `sub` may delegate; `lane allow <sub> +cap`
  beyond its grant is refused; expired or revoked grants cannot be delegated.
- Never-grantable set (fixed in code): capabilities `push-force`, `kube-production` and unknown capabilities;
  answer classes `credentials`, `login`, `billing`, `paid-usage`, `delete-unmerged`, `production-data`, `funds`,
  `settings-access`, `principle-change`; plus repository-declared narrowing in `.agents/forge.toml`
  (`[authority] never_delegate` and `owner_only_classes`, read from `origin/main` so worktree edits cannot
  widen; invalid TOML fails closed and blocks delegation).
- Parity across text guard (`recorded_allow`), exec-time guard (`exec_lane`) and `forge-task`
  (`recorded_lane_allow` / `lane_refusal`): active grant honored, expired `expires`, malformed `expires`,
  revoked local grant, expired local grant file, missing or corrupt local grant file all yield `set()` (never
  `None`, so `LOOMATIC_LANE_ALLOW` env cannot bypass); remote `.mirror` honors future `expires` without a local
  grant file and stops honoring past `expires` or a locally present revoked grant.
- Rex and Herdr parity, locally and with `--machine`.
"""
from __future__ import annotations

import datetime as dt
import json
import os
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import fake_rex_hygiene as hygiene  # noqa: E402
from test_lane_authority import GIT_ENV, ROOT, lane_authority  # noqa: E402
from test_lane_core import TOOL, LifecycleTestCase, no_auto_prune  # noqa: E402
from test_lane_exec_guard import HERDR_SOCKET, REX_SERVER, Sandbox  # noqa: E402
from test_lane_machines import (  # noqa: E402
    FAKE_CLAUDE, FAKE_HERDR, FAKE_SSH as MACHINE_FAKE_SSH, FAKE_ZSH as MACHINE_FAKE_ZSH,
)
from test_lane_rex import CALLER, HERDR_LANE, LaneRexTestCase  # noqa: E402
from test_lane_rex_remote import FAKE_SSH as REX_FAKE_SSH, FAKE_ZSH as REX_FAKE_ZSH  # noqa: E402
from test_lane_sub_coordinator import (  # noqa: E402
    COORDINATOR_ROUTES, OTHER_HERDR_PANE, OTHER_HERDR_SESSION, OTHER_REX_BLOCK,
    SSH_STRIP_LANE_ENV_WRAPPER, _SubCoordAssertionsMixin, clean_lane_env,
    herdr_pane_pid_wrapper, python_shebang, rex_local_route_wrapper, run_in_herdr_pane, run_in_rex_block,
    set_pane_pid, wrap_executable, write_config,
)

NO_AUTO_PRUNE = no_auto_prune()
FORGE_SCRIPTS = ROOT / "skills/forge-pr-workflow/scripts"
FORGE_TASK = FORGE_SCRIPTS / "forge_task.py"
DAY_S = 86_400

DELEGABLE_CAPS = ("merge", "forge-ready", "forge-finish", "push-mirror", "delete-merged")
NEVER_GRANTABLE_CAPS = ("push-force", "kube-production", "admin", "release-all")
DELEGABLE_CLASSES = ("scope", "sequencing", "routine-forge", "merged-branch-cleanup")
NEVER_GRANTABLE_CLASSES = (
    "credentials", "login", "billing", "paid-usage", "delete-unmerged",
    "production-data", "funds", "settings-access", "principle-change",
)


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()


def parse_timestamp(value: object) -> float | None:
    """Parse a grant or lane record timestamp: Unix epoch float/int or ISO-8601 string."""
    if type(value) in (int, float):
        return float(value)
    if isinstance(value, str) and value:
        text = value[:-1] + "+00:00" if value.endswith("Z") else value
        try:
            parsed = dt.datetime.fromisoformat(text)
        except ValueError:
            return None
        if parsed.tzinfo is None:
            parsed = parsed.replace(tzinfo=dt.timezone.utc)
        return parsed.timestamp()
    return None


def past_like(sample: object, seconds_ago: float = 3600.0) -> object:
    """Return a timestamp in the past matching the representation of `sample` (epoch float or ISO-8601)."""
    target = time.time() - seconds_ago
    if isinstance(sample, str):
        return dt.datetime.fromtimestamp(target, tz=dt.timezone.utc).isoformat().replace("+00:00", "Z")
    return target


def list_grant_files(lanes_dir: Path) -> dict[str, Path]:
    grants_dir = lanes_dir / "grants"
    if not grants_dir.is_dir():
        return {}
    return {path.stem: path for path in sorted(grants_dir.glob("*.json"))}


def make_git_repo(base: Path, *, forge_toml: str | None = None, name: str = "repo") -> tuple[Path, Path]:
    """Create a hermetic bare origin + local checkout with optional `.agents/forge.toml` committed on `origin/main`."""
    origin = base / f"{name}-origin.git"
    work = base / name
    env = {**os.environ, **GIT_ENV, "HOME": str(base)}

    def git(*args: str, cwd: Path) -> None:
        done = subprocess.run(["git", *args], cwd=cwd, env=env, capture_output=True, text=True, check=False)
        if done.returncode != 0:
            raise AssertionError(f"git {' '.join(args)} failed:\n{done.stdout}{done.stderr}")

    git("init", "-q", "--bare", "-b", "main", str(origin), cwd=base)
    git("clone", "-q", str(origin), str(work), cwd=base)
    git("checkout", "-q", "-B", "main", cwd=work)
    (work / "README.md").write_text("demo\n")
    if forge_toml is not None:
        (work / ".agents").mkdir(parents=True, exist_ok=True)
        (work / ".agents/forge.toml").write_text(forge_toml)
    git("add", ".", cwd=work)
    git("commit", "-q", "-m", "init", cwd=work)
    git("push", "-q", "-u", "origin", "main", cwd=work)
    git("remote", "set-head", "origin", "main", cwd=work)
    return work, origin


def load_forge_lanes():
    written, sys.dont_write_bytecode = sys.dont_write_bytecode, True
    sys.path.insert(0, str(FORGE_SCRIPTS))
    try:
        import forge.lanes as forge_lanes  # noqa: PLC0415
    finally:
        sys.path.remove(str(FORGE_SCRIPTS))
        sys.dont_write_bytecode = written
    return forge_lanes


class _GrantTestHelpers(_SubCoordAssertionsMixin):
    """Shared grant extraction and assertion helpers."""

    lanes: Path

    def extract_new_grant(self, before: dict[str, Path], result: subprocess.CompletedProcess[str],
                          context: str) -> tuple[str, Path, dict]:
        self.assertEqual(result.returncode, 0, f"{context} failed:\n{result.stdout}{result.stderr}")
        after = list_grant_files(self.lanes)
        added = sorted(set(after) - set(before))
        self.assertEqual(len(added), 1, f"{context}: expected 1 new grant JSON in {self.lanes / 'grants'}, got {added}")
        grant_id = added[0]
        path = after[grant_id]
        self.assertEqual([p.name for p in (self.lanes / "grants").glob("*.tmp*")], [],
                         f"{context}: atomic write must leave no temp files")
        data = json.loads(path.read_text())
        self.assertIsInstance(data, dict, f"{context}: grant file must be a JSON object")
        self.assertEqual(data.get("id"), grant_id, f"{context}: grant record id must match filename stem")
        self.assertIn(grant_id, result.stdout, f"{context}: grant add stdout must print grant id {grant_id}")
        return grant_id, path, data


class HerdrDelegatedGrantsTests(_GrantTestHelpers, LifecycleTestCase):
    """Local Herdr delegated grants: CLI contract, depth-0 ownership, expiry/quote, show verification,
    never-grantable set + repo narrowing, subset chain, cascade revocation and close revocation."""

    def setUp(self) -> None:
        super().setUp()
        clean_lane_env(self.env)
        self.pane_pids = self.base / "pane-pids.json"
        self.pane_pids.write_text("{}")
        wrap_executable(self.bin_dir, "herdr", "herdr-real", herdr_pane_pid_wrapper(self.pane_pids))
        self.env["FAKE_PANE_PIDS"] = str(self.pane_pids)
        self.config_home = self.base / "config"
        self.env["XDG_CONFIG_HOME"] = str(self.config_home)
        self.env.pop("MUX_GUARD_LANE_OWNERSHIP", None)
        write_config(self.config_home, "mux/routing.toml", COORDINATOR_ROUTES)
        state = json.loads(self.state.read_text())
        state["panes"].append({
            "pane_id": OTHER_HERDR_PANE, "tab_id": "w1:t99", "workspace_id": "w1",
            "label": "other-root", "agent_session": {"value": OTHER_HERDR_SESSION},
        })
        self.state.write_text(json.dumps(state))
        self.lanes = self.base / "xdg/lane"
        self.repo, self.repo_origin = make_git_repo(self.base, forge_toml='repo = "o/demo"\nremote = "origin"\n')

    def run_in_pane(self, pane_id: str, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return run_in_herdr_pane(self.pane_pids, pane_id, TOOL, args, {**self.env, **env})

    def lane_env(self, name: str, record: dict, **extra: str) -> dict[str, str]:
        return {
            "CLAUDE_CODE_SESSION_ID": "",
            "HERDR_PANE_ID": str(record["pane_id"]),
            "LOOMATIC_LANE": name,
            "LOOMATIC_LANE_GENERATION": str(record.get("generation", "")),
            "LOOMATIC_LANE_ALLOW": ",".join(record.get("allow") or []),
            **({"LOOMATIC_LANE_DEPTH": str(record["depth"])} if "depth" in record else {}),
            **({"LOOMATIC_LANE_PARENT": str(record["parent"])} if record.get("parent") else {}),
            **extra,
        }

    def start_sub(self, name: str, *extra: str, cwd: Path | None = None, **env: str) -> tuple[dict, dict[str, str]]:
        res = self.run_tool("start", name, "--role", "coordinator", "--cwd", str(cwd or self.repo), "--force",
                            *extra, **env)
        self.assertEqual(res.returncode, 0, f"start sub {name} failed:\n{res.stdout}{res.stderr}")
        rec = self.record(name)
        set_pane_pid(self.pane_pids, rec["pane_id"], os.getpid())
        return rec, self.lane_env(name, rec)

    def start_child(self, sub_env: dict[str, str], name: str, *extra: str, cwd: Path | None = None,
                    **env: str) -> tuple[dict, dict[str, str]]:
        res = self.run_tool("start", name, "--kind", "claude", "--cwd", str(cwd or self.repo), "--force",
                            *extra, **{**sub_env, **env})
        self.assertEqual(res.returncode, 0, f"start child {name} failed:\n{res.stdout}{res.stderr}")
        rec = self.record(name)
        set_pane_pid(self.pane_pids, rec["pane_id"], os.getpid())
        return rec, self.lane_env(name, rec)

    def test_grant_cli_add_list_show_revoke_and_downward_answer_flow(self) -> None:
        """`lane grant add|list|show|revoke` writes machine-local grant JSON (never in repo),
        lists and shows grants, verifies downward `lane send` grant ids from the sub, and revokes."""
        sub_rec, sub_env = self.start_sub("sub-a")
        _, sub_b_env = self.start_sub("sub-b")
        quote = "Owner: yes, sub-a may merge and delete merged branches in o/demo for 14 days."
        before = list_grant_files(self.lanes)
        repo_status_before = subprocess.run(
            ["git", "-C", str(self.repo), "status", "--porcelain"], capture_output=True, text=True, check=True,
        ).stdout

        added = self.run_tool(
            "grant", "add", "sub-a", "--repo", str(self.repo),
            "--cap", "merge", "--cap", "delete-merged",
            "--answers", "scope", "--answers", "routine-forge",
            "--expires", "14d", "--quote", quote,
        )
        grant_id, grant_path, grant_data = self.extract_new_grant(before, added, "herdr grant add")

        # Machine-local only: repo working tree untouched and nothing committed.
        repo_status_after = subprocess.run(
            ["git", "-C", str(self.repo), "status", "--porcelain"], capture_output=True, text=True, check=True,
        ).stdout
        self.assertEqual(repo_status_after, repo_status_before, "grant add must never write inside the repository")

        # Grant record fields.
        self.assertIsNotNone(parse_timestamp(grant_data.get("issued_at")), grant_data)
        expires_ts = parse_timestamp(grant_data.get("expires_at"))
        self.assertIsNotNone(expires_ts, grant_data)
        assert expires_ts is not None
        self.assertAlmostEqual(expires_ts - time.time(), 14 * DAY_S, delta=DAY_S / 2, msg=repr(grant_data))
        self.assertEqual(set(grant_data.get("capabilities") or []), {"merge", "delete-merged"}, grant_data)
        self.assertEqual(set(grant_data.get("answer_classes") or []), {"scope", "routine-forge"}, grant_data)
        self.assertIn(quote, json.dumps(grant_data), "verbatim owner quote must be recorded")
        self.assertIn("sub-a", json.dumps(grant_data.get("subject")), grant_data)
        self.assertIn(sub_rec["generation"], json.dumps(grant_data.get("subject")), grant_data)
        self.assertIn("w1:p1", json.dumps(grant_data.get("issuer")), grant_data)
        self.assertIsNone(grant_data.get("revoked_at"), grant_data)

        # `lane grant list` from root and sub-a shows it; sibling sub-b does not see sub-a's grant.
        listed_root = self.run_tool("grant", "list")
        self.assertEqual(listed_root.returncode, 0, listed_root.stdout + listed_root.stderr)
        self.assertIn(grant_id, listed_root.stdout)
        self.assertIn("sub-a", listed_root.stdout)

        listed_sub = self.run_in_pane(sub_rec["pane_id"], "grant", "list", **sub_env)
        self.assertEqual(listed_sub.returncode, 0, listed_sub.stdout + listed_sub.stderr)
        self.assertIn(grant_id, listed_sub.stdout)

        sub_b_rec = self.record("sub-b")
        listed_sub_b = self.run_in_pane(sub_b_rec["pane_id"], "grant", "list", **sub_b_env)
        self.assertEqual(listed_sub_b.returncode, 0, listed_sub_b.stdout + listed_sub_b.stderr)
        self.assertNotIn(grant_id, listed_sub_b.stdout, "sibling sub must not list another sub's grant")

        # Downward answer flow: main sends grant id via `lane send`, sub verifies with `lane grant show`.
        sent = self.run_tool("send", "sub-a", f"Approved: proceed with merge (grant {grant_id})", "--no-wait")
        self.assertEqual(sent.returncode, 0, sent.stdout + sent.stderr)

        shown_root = self.run_tool("grant", "show", grant_id)
        self.assertEqual(shown_root.returncode, 0, shown_root.stdout + shown_root.stderr)
        self.assertIn(grant_id, shown_root.stdout)
        self.assertIn(quote, shown_root.stdout)

        shown_sub = self.run_in_pane(sub_rec["pane_id"], "grant", "show", grant_id, **sub_env)
        self.assertEqual(shown_sub.returncode, 0, shown_sub.stdout + shown_sub.stderr)
        self.assertIn(grant_id, shown_sub.stdout)
        self.assertIn("merge", shown_sub.stdout)
        self.assertIn(quote, shown_sub.stdout)

        # Revoke keeps record on disk with revoked_at and makes sub verification fail closed.
        revoked = self.run_tool("grant", "revoke", grant_id)
        self.assertEqual(revoked.returncode, 0, revoked.stdout + revoked.stderr)
        self.assertTrue(grant_path.exists(), "revoked grant record must remain on disk for audit")
        after_revoke = json.loads(grant_path.read_text())
        self.assertIsNotNone(parse_timestamp(after_revoke.get("revoked_at")), after_revoke)
        self.assert_refused_clean(
            self.run_in_pane(sub_rec["pane_id"], "grant", "show", grant_id, **sub_env),
            "sub grant show after revoke",
        )

    def test_grant_writer_and_revoker_authorization_depth0_owner_only(self) -> None:
        """Only the depth-0 root that owns `<sub>` may add or revoke grants; refused from inside any lane
        (including bound sub-coordinator and depth-2 children), from another depth-0 root, and for non-sub subjects."""
        sub_rec, sub_env = self.start_sub("sub-a")
        child_rec, child_env = self.start_child(sub_env, "child-1")
        plain = self.run_tool("start", "plain-1", "--kind", "claude", "--cwd", str(self.repo), "--force")
        self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
        plain_rec = self.record("plain-1")
        plain_env = self.lane_env("plain-1", plain_rec)
        set_pane_pid(self.pane_pids, plain_rec["pane_id"], os.getpid())

        # Positive control: owning depth-0 root succeeds.
        before = list_grant_files(self.lanes)
        ok = self.run_tool(
            "grant", "add", "sub-a", "--repo", str(self.repo), "--cap", "delete-merged",
            "--expires", "7d", "--quote", "Owner approved delete-merged for 7d",
        )
        grant_id, grant_path, _ = self.extract_new_grant(before, ok, "owning root grant add")
        before_refusals = list_grant_files(self.lanes)

        # Refused callers for `grant add` and `grant revoke`.
        other_root_env = {"CLAUDE_CODE_SESSION_ID": OTHER_HERDR_SESSION, "HERDR_PANE_ID": OTHER_HERDR_PANE}
        stripped_child_env = {"CLAUDE_CODE_SESSION_ID": "", "HERDR_PANE_ID": child_rec["pane_id"]}
        add_argv = ("grant", "add", "sub-a", "--repo", str(self.repo), "--cap", "merge",
                    "--expires", "7d", "--quote", "Forged quote")
        revoke_argv = ("grant", "revoke", grant_id)

        for label, runner in (
            ("bound depth-1 sub-coordinator", lambda argv: self.run_in_pane(sub_rec["pane_id"], *argv, **sub_env)),
            ("depth-2 child lane", lambda argv: self.run_in_pane(child_rec["pane_id"], *argv, **child_env)),
            ("depth-2 child stripped env", lambda argv: self.run_in_pane(child_rec["pane_id"], *argv, **stripped_child_env)),
            ("ordinary depth-1 plain lane", lambda argv: self.run_in_pane(plain_rec["pane_id"], *argv, **plain_env)),
            ("non-owning depth-0 root", lambda argv: self.run_tool(*argv, **other_root_env)),
        ):
            with self.subTest(caller=label, op="add"):
                self.assert_refused_clean(runner(add_argv), f"{label} grant add")
            with self.subTest(caller=label, op="revoke"):
                self.assert_refused_clean(runner(revoke_argv), f"{label} grant revoke")

        # Refused non-coordinator subjects even from depth-0 root.
        for label, target in (("missing lane", "no-such-sub"), ("ordinary plain lane", "plain-1"),
                              ("depth-2 child lane", "child-1")):
            with self.subTest(subject=label):
                res = self.run_tool(
                    "grant", "add", target, "--repo", str(self.repo), "--cap", "merge",
                    "--expires", "7d", "--quote", "Owner approved",
                )
                self.assert_refused_clean(res, f"grant add subject {label}")

        # Zero side effects from any refusal: no new grant files, original grant still active.
        self.assertEqual(list_grant_files(self.lanes), before_refusals)
        self.assertIsNone(json.loads(grant_path.read_text()).get("revoked_at"))
        self.assertEqual(self.record("sub-a").get("allow"), ["delete-merged"])

    def test_grant_expiry_validation_and_quote_required(self) -> None:
        """Expiry is mandatory (default 14 days when omitted, max 90 days; accepts `Nd` and `YYYY-MM-DD`);
        out-of-range/unbounded expiries, missing/empty quote and missing repo are refused with zero side effects."""
        self.start_sub("sub-a")

        # Positive: default 14d (when --expires omitted), explicit 7d, max 90d, and ISO date 30 days out.
        iso_30d = (dt.datetime.now(dt.timezone.utc) + dt.timedelta(days=30)).strftime("%Y-%m-%d")
        for label, extra_args, expected_days in (
            ("default 14d", (), 14),
            ("explicit 7d", ("--expires", "7d"), 7),
            ("max 90d", ("--expires", "90d"), 90),
            ("ISO date 30d", ("--expires", iso_30d), 30),
        ):
            with self.subTest(valid_expiry=label):
                before = list_grant_files(self.lanes)
                res = self.run_tool(
                    "grant", "add", "sub-a", "--repo", "*", "--cap", "delete-merged",
                    *extra_args, "--quote", f"Owner approved ({label})",
                )
                _, _, data = self.extract_new_grant(before, res, f"valid expiry {label}")
                exp = parse_timestamp(data.get("expires_at"))
                self.assertIsNotNone(exp, data)
                assert exp is not None
                self.assertAlmostEqual(exp - time.time(), expected_days * DAY_S, delta=DAY_S * 1.5, msg=repr(data))

        before_bad = list_grant_files(self.lanes)
        iso_95d = (dt.datetime.now(dt.timezone.utc) + dt.timedelta(days=95)).strftime("%Y-%m-%d")
        bad_cases = (
            ("91d over max", ("--repo", "*", "--cap", "merge", "--expires", "91d", "--quote", "ok")),
            ("365d over max", ("--repo", "*", "--cap", "merge", "--expires", "365d", "--quote", "ok")),
            ("ISO > 90d", ("--repo", "*", "--cap", "merge", "--expires", iso_95d, "--quote", "ok")),
            ("0d zero", ("--repo", "*", "--cap", "merge", "--expires", "0d", "--quote", "ok")),
            ("-5d negative", ("--repo", "*", "--cap", "merge", "--expires", "-5d", "--quote", "ok")),
            ("never", ("--repo", "*", "--cap", "merge", "--expires", "never", "--quote", "ok")),
            ("none", ("--repo", "*", "--cap", "merge", "--expires", "none", "--quote", "ok")),
            ("past ISO date", ("--repo", "*", "--cap", "merge", "--expires", "2020-01-01", "--quote", "ok")),
            ("missing quote", ("--repo", "*", "--cap", "merge", "--expires", "7d")),
            ("empty quote", ("--repo", "*", "--cap", "merge", "--expires", "7d", "--quote", "")),
            ("whitespace quote", ("--repo", "*", "--cap", "merge", "--expires", "7d", "--quote", "   ")),
            ("missing repo", ("--cap", "merge", "--expires", "7d", "--quote", "ok")),
        )
        for label, args in bad_cases:
            with self.subTest(invalid=label):
                res = self.run_tool("grant", "add", "sub-a", *args)
                self.assert_refused_clean(res, f"grant add {label}")
        self.assertEqual(list_grant_files(self.lanes), before_bad, "refused grant add must create no grant file")

    def test_grant_show_verification_fail_closed(self) -> None:
        """`lane grant show <id>` inside a sub fails closed for missing, expired, revoked, foreign,
        stale-generation, depth-2, or non-bound (spoofed-env) callers."""
        sub_a_rec, sub_a_env = self.start_sub("sub-a")
        sub_b_rec, sub_b_env = self.start_sub("sub-b")
        child_rec, child_env = self.start_child(sub_a_env, "child-1")
        plain = self.run_tool("start", "plain-1", "--kind", "claude", "--cwd", str(self.repo), "--force")
        self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
        plain_rec = self.record("plain-1")

        before = list_grant_files(self.lanes)
        added = self.run_tool(
            "grant", "add", "sub-a", "--repo", str(self.repo), "--cap", "merge",
            "--expires", "14d", "--quote", "Owner approved sub-a merge",
        )
        grant_id, grant_path, grant_data = self.extract_new_grant(before, added, "grant add for show tests")

        # Positive control: bound sub-a verifies its own active grant.
        ok = self.run_in_pane(sub_a_rec["pane_id"], "grant", "show", grant_id, **sub_a_env)
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)

        # Missing grant id.
        self.assert_refused_clean(
            self.run_in_pane(sub_a_rec["pane_id"], "grant", "show", "G-does-not-exist", **sub_a_env),
            "missing grant id",
        )
        # Sibling sub-b cannot verify sub-a's grant.
        self.assert_refused_clean(
            self.run_in_pane(sub_b_rec["pane_id"], "grant", "show", grant_id, **sub_b_env),
            "sibling sub-b showing sub-a grant",
        )
        # Depth-2 child cannot verify its parent's grant.
        self.assert_refused_clean(
            self.run_in_pane(child_rec["pane_id"], "grant", "show", grant_id, **child_env),
            "depth-2 child showing parent grant",
        )
        # Spoofed env from plain-1's process tree (not bound to sub-a's pane) is refused.
        self.assert_refused_clean(
            self.run_in_pane(plain_rec["pane_id"], "grant", "show", grant_id, **sub_a_env),
            "spoofed env from plain-1 pane",
        )

        # Expired grant file fails closed.
        original_text = grant_path.read_text()
        try:
            expired = {**grant_data, "expires_at": past_like(grant_data.get("expires_at"))}
            grant_path.write_text(json.dumps(expired))
            self.assert_refused_clean(
                self.run_in_pane(sub_a_rec["pane_id"], "grant", "show", grant_id, **sub_a_env),
                "expired grant show",
            )
        finally:
            grant_path.write_text(original_text)

        # Close and restart sub-a (new generation): old grant is stale and refused.
        self.assertEqual(self.run_tool("close", "sub-a", "--cascade").returncode, 0)
        sub_a_new, sub_a_new_env = self.start_sub("sub-a")
        self.assertNotEqual(sub_a_new["generation"], sub_a_rec["generation"])
        # Even if someone cleared revoked_at on disk, generation mismatch must refuse.
        grant_path.write_text(original_text)
        self.assert_refused_clean(
            self.run_in_pane(sub_a_new["pane_id"], "grant", "show", grant_id, **sub_a_new_env),
            "restarted sub-a stale generation",
        )

    def test_grant_never_grantable_caps_classes_and_repo_narrowing(self) -> None:
        """Never-grantable capabilities and answer classes are refused in code; `.agents/forge.toml`
        `[authority]` narrows (never widens), is read from `origin/main`, and invalid TOML fails closed."""
        narrow_toml = (
            'repo = "o/restricted"\n'
            'remote = "origin"\n'
            '[authority]\n'
            'never_delegate = ["merge", "forge-finish"]\n'
            'owner_only_classes = ["node-actions", "cutover"]\n'
        )
        restricted_repo, _ = make_git_repo(self.base, forge_toml=narrow_toml, name="restricted")
        bad_toml_repo, _ = make_git_repo(self.base, forge_toml="[authority\nbroken = [\n", name="broken")

        sub_rec, sub_env = self.start_sub("sub-a", cwd=self.repo)

        # Positive controls: all delegable capabilities and answer classes accepted on unrestricted repo.
        before = list_grant_files(self.lanes)
        cap_args = [arg for cap in DELEGABLE_CAPS for arg in ("--cap", cap)]
        cls_args = [arg for cls in DELEGABLE_CLASSES for arg in ("--answers", cls)]
        ok = self.run_tool(
            "grant", "add", "sub-a", "--repo", str(self.repo), *cap_args, *cls_args,
            "--expires", "14d", "--quote", "Owner approved delegable set",
        )
        _, _, ok_data = self.extract_new_grant(before, ok, "all delegable caps and classes")
        self.assertEqual(set(ok_data.get("capabilities") or []), set(DELEGABLE_CAPS))
        self.assertEqual(set(ok_data.get("answer_classes") or []), set(DELEGABLE_CLASSES))

        # Fixed never-grantable capabilities refused (allow-list: unknown caps refused too).
        before_refusals = list_grant_files(self.lanes)
        for cap in NEVER_GRANTABLE_CAPS:
            with self.subTest(never_cap=cap):
                res = self.run_tool(
                    "grant", "add", "sub-a", "--repo", str(self.repo), "--cap", cap,
                    "--expires", "7d", "--quote", f"Owner tried {cap}",
                )
                self.assert_refused_clean(res, f"never-grantable cap {cap}")

        # Fixed never-grantable answer classes refused.
        for cls in NEVER_GRANTABLE_CLASSES:
            with self.subTest(never_class=cls):
                res = self.run_tool(
                    "grant", "add", "sub-a", "--repo", str(self.repo), "--cap", "delete-merged",
                    "--answers", cls, "--expires", "7d", "--quote", f"Owner tried {cls}",
                )
                self.assert_refused_clean(res, f"never-grantable class {cls}")

        # Repo narrowing: [authority] never_delegate and owner_only_classes block restricted caps/classes.
        for cap in ("merge", "forge-finish"):
            with self.subTest(repo_never_delegate=cap):
                res = self.run_tool(
                    "grant", "add", "sub-a", "--repo", str(restricted_repo), "--cap", cap,
                    "--expires", "7d", "--quote", f"Owner tried {cap} in restricted repo",
                )
                self.assert_refused_clean(res, f"repo never_delegate {cap}")
        for cls in ("node-actions", "cutover"):
            with self.subTest(repo_owner_only_class=cls):
                res = self.run_tool(
                    "grant", "add", "sub-a", "--repo", str(restricted_repo), "--cap", "delete-merged",
                    "--answers", cls, "--expires", "7d", "--quote", f"Owner tried {cls}",
                )
                self.assert_refused_clean(res, f"repo owner_only_classes {cls}")

        # Editing the worktree's `.agents/forge.toml` cannot remove `never_delegate` (origin/main wins).
        (restricted_repo / ".agents/forge.toml").write_text('repo = "o/restricted"\nremote = "origin"\n')
        tampered = self.run_tool(
            "grant", "add", "sub-a", "--repo", str(restricted_repo), "--cap", "merge",
            "--expires", "7d", "--quote", "After worktree edit",
        )
        self.assert_refused_clean(tampered, "worktree edit must not bypass origin/main never_delegate")

        # Unreadable / invalid TOML `.agents/forge.toml` fails closed and blocks delegation for that repo.
        broken = self.run_tool(
            "grant", "add", "sub-a", "--repo", str(bad_toml_repo), "--cap", "delete-merged",
            "--expires", "7d", "--quote", "Broken forge.toml",
        )
        self.assert_refused_clean(broken, "invalid forge.toml must block delegation")
        self.assertEqual(list_grant_files(self.lanes), before_refusals)

        # Positive control on restricted repo: capability NOT in never_delegate still succeeds.
        ok_narrow = self.run_tool(
            "grant", "add", "sub-a", "--repo", str(restricted_repo), "--cap", "delete-merged",
            "--answers", "scope", "--expires", "7d", "--quote", "Allowed cap in restricted repo",
        )
        self.extract_new_grant(before_refusals, ok_narrow, "allowed cap in restricted repo")

        # Wildcard `--repo *` grant intersected with `[authority] never_delegate` when sub delegates in restricted_repo.
        sub_wild, sub_wild_env = self.start_sub("sub-wild", cwd=restricted_repo)
        before_wild = list_grant_files(self.lanes)
        wild_grant = self.run_tool(
            "grant", "add", "sub-wild", "--repo", "*", "--cap", "merge", "--cap", "delete-merged",
            "--expires", "7d", "--quote", "Wildcard grant",
        )
        self.extract_new_grant(before_wild, wild_grant, "wildcard grant add")
        sub_wild_env = self.lane_env("sub-wild", self.record("sub-wild"))
        blocked_child = self.run_in_pane(
            sub_wild["pane_id"], "start", "child-restricted", "--kind", "claude",
            "--cwd", str(restricted_repo), "--allow", "merge", "--force", **sub_wild_env,
        )
        self.assert_refused_clean(blocked_child, "wildcard grant must intersect restricted repo never_delegate")
        self.assertFalse((self.lanes / "child-restricted.lane").exists())

    def test_grant_subset_chain_propagation_cascade_revoke_and_close_revokes(self) -> None:
        """Enforces `allow <= sub.allow <= grant`, propagates `grant` and `expires` to child lanes,
        refuses delegation once narrowed/expired/revoked, cascades revoke to sub + children, and
        revokes active grants on `lane close <sub>`."""
        sub_rec, sub_env = self.start_sub("sub-a")
        before = list_grant_files(self.lanes)
        added = self.run_tool(
            "grant", "add", "sub-a", "--repo", str(self.repo),
            "--cap", "merge", "--cap", "delete-merged",
            "--expires", "14d", "--quote", "Owner approved merge and delete-merged",
        )
        grant_id, grant_path, grant_data = self.extract_new_grant(before, added, "grant add for subset chain")

        sub_after = self.record("sub-a")
        self.assertEqual(sub_after.get("grant"), grant_id, sub_after)
        self.assertIsNotNone(parse_timestamp(sub_after.get("expires")), sub_after)
        self.assertEqual(set(sub_after.get("allow") or []), {"merge", "delete-merged"}, sub_after)
        sub_env = self.lane_env("sub-a", sub_after)

        # Sub starts child with subset capability: child record inherits `grant` and `expires`.
        child1, _ = self.start_child(sub_env, "child-1", "--allow", "delete-merged")
        self.assertEqual(child1.get("allow"), ["delete-merged"], child1)
        self.assertEqual(child1.get("grant"), grant_id, child1)
        self.assertIsNotNone(parse_timestamp(child1.get("expires")), child1)
        self.assertLessEqual(parse_timestamp(child1.get("expires")) or 0.0,
                             (parse_timestamp(sub_after.get("expires")) or 0.0) + 1.0)

        # Sub widens child within grant via `lane allow`.
        widen_ok = self.run_in_pane(sub_rec["pane_id"], "allow", "child-1", "+merge", **sub_env)
        self.assertEqual(widen_ok.returncode, 0, widen_ok.stdout + widen_ok.stderr)
        child1_after = self.record("child-1")
        self.assertEqual(set(child1_after.get("allow") or []), {"merge", "delete-merged"}, child1_after)
        self.assertEqual(child1_after.get("grant"), grant_id, child1_after)

        # Sub starts child-2 with empty allow, then adds delete-merged via `lane allow`: grant/expires stamped.
        self.start_child(sub_env, "child-2")
        allow_c2 = self.run_in_pane(sub_rec["pane_id"], "allow", "child-2", "+delete-merged", **sub_env)
        self.assertEqual(allow_c2.returncode, 0, allow_c2.stdout + allow_c2.stderr)
        child2_after = self.record("child-2")
        self.assertEqual(child2_after.get("grant"), grant_id, child2_after)
        self.assertIsNotNone(parse_timestamp(child2_after.get("expires")), child2_after)

        # Sub cannot grant capability outside grant on start or allow.
        self.calls.unlink(missing_ok=True)
        self.assert_refused_clean(
            self.run_in_pane(sub_rec["pane_id"], "start", "child-bad", "--kind", "claude",
                             "--cwd", str(self.repo), "--allow", "forge-ready", "--force", **sub_env),
            "sub start beyond grant",
        )
        self.assertFalse((self.lanes / "child-bad.lane").exists())
        self.assertEqual(self.calls_of("tab create"), [])
        self.assert_refused_clean(
            self.run_in_pane(sub_rec["pane_id"], "allow", "child-1", "+forge-ready", **sub_env),
            "sub allow beyond grant",
        )

        # Root cannot widen sub beyond its active grant (`sub.allow <= grant`).
        self.assert_refused_clean(
            self.run_tool("allow", "sub-a", "+forge-finish"),
            "root allow sub-a beyond grant",
        )
        self.assert_refused_clean(
            self.run_tool("allow", "sub-a", "+push-force"),
            "root allow sub-a never-grantable push-force under grant",
        )

        # Root narrows `sub.allow` below `grant` (`sub.allow < grant`): sub can no longer delegate narrowed cap.
        narrowed = self.run_tool("allow", "sub-a", "-merge")
        self.assertEqual(narrowed.returncode, 0, narrowed.stdout + narrowed.stderr)
        sub_env = self.lane_env("sub-a", self.record("sub-a"))
        self.assert_refused_clean(
            self.run_in_pane(sub_rec["pane_id"], "start", "child-narrow", "--kind", "claude",
                             "--cwd", str(self.repo), "--allow", "merge", "--force", **sub_env),
            "sub start narrowed cap",
        )
        self.assertFalse((self.lanes / "child-narrow.lane").exists())
        self.assert_refused_clean(
            self.run_in_pane(sub_rec["pane_id"], "allow", "child-2", "+merge", **sub_env),
            "sub allow narrowed cap",
        )

        # Expired grant stops sub from delegating remaining cap (`delete-merged`).
        saved_grant = grant_path.read_text()
        try:
            grant_path.write_text(json.dumps({**grant_data, "expires_at": past_like(grant_data.get("expires_at"))}))
            self.assert_refused_clean(
                self.run_in_pane(sub_rec["pane_id"], "start", "child-exp", "--kind", "claude",
                                 "--cwd", str(self.repo), "--allow", "delete-merged", "--force", **sub_env),
                "sub start after grant expiry",
            )
            self.assertFalse((self.lanes / "child-exp.lane").exists())
        finally:
            grant_path.write_text(saved_grant)

        # `lane grant revoke <id>` cascades `set_record_allow` to sub-a AND both children.
        revoked = self.run_tool("grant", "revoke", grant_id)
        self.assertEqual(revoked.returncode, 0, revoked.stdout + revoked.stderr)
        for lane_name in ("sub-a", "child-1", "child-2"):
            self.assertEqual(self.record(lane_name).get("allow"), [],
                             f"revoke must cascade and strip capabilities from {lane_name}: {self.record(lane_name)!r}")

        # `lane close <sub>` revokes active grants belonging to `<sub>`.
        self.start_sub("sub-close")
        before_close = list_grant_files(self.lanes)
        g_close_res = self.run_tool(
            "grant", "add", "sub-close", "--repo", str(self.repo), "--cap", "delete-merged",
            "--expires", "7d", "--quote", "Owner approved sub-close",
        )
        _, g_close_path, _ = self.extract_new_grant(before_close, g_close_res, "grant add for sub-close")
        closed = self.run_tool("close", "sub-close")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIsNotNone(parse_timestamp(json.loads(g_close_path.read_text()).get("revoked_at")),
                             "closing a sub-coordinator must revoke its active grants")


class RexDelegatedGrantsTests(_GrantTestHelpers, LaneRexTestCase):
    """Local Rex parity for delegated grants: add, list, show, depth-0 ownership, subset chain,
    cascade revocation and close revocation."""

    def setUp(self) -> None:
        super().setUp()
        wrap_executable(self.bin, "rex", "rex-real", rex_local_route_wrapper(self.state))
        self.config_home = self.tmp / "config"
        write_config(self.config_home, "mux/routing.toml", COORDINATOR_ROUTES)
        with self.edit_state() as state:
            state["blocks"][OTHER_REX_BLOCK] = {"window_id": "window:99", "session": state["session"], "label": "root2"}
        self.repo, _ = make_git_repo(self.tmp, forge_toml='repo = "o/rex-demo"\nremote = "origin"\n')

    def env(self, **extra: str) -> dict[str, str]:
        base = super().env(XDG_CONFIG_HOME=str(self.config_home))
        clean_lane_env(base)
        return {**base, **extra}

    def lane_in_block(self, block_id: str, *args: str, state_path: Path | None = None,
                      **extra: str) -> subprocess.CompletedProcess[str]:
        return run_in_rex_block(state_path or self.state, block_id, HERDR_LANE, args, self.env(**extra))

    def sub_env(self, name: str, record: dict, **extra: str) -> dict[str, str]:
        return {
            "REX_BLOCK": str(record["pane_id"]),
            "LOOMATIC_LANE": name,
            "LOOMATIC_LANE_GENERATION": str(record.get("generation", "")),
            "LOOMATIC_LANE_ALLOW": ",".join(record.get("allow") or []),
            **({"LOOMATIC_LANE_DEPTH": str(record["depth"])} if "depth" in record else {}),
            **({"LOOMATIC_LANE_PARENT": str(record["parent"])} if record.get("parent") else {}),
            **extra,
        }

    def test_rex_grant_lifecycle_ownership_subset_show_and_cascade_revoke(self) -> None:
        """Full Rex parity: add/list/show/revoke, depth-0 owner check, subset propagation to depth-2 child,
        cascade revocation and revocation on close."""
        started = self.lane("start", "sub-rx", "--role", "coordinator", "--cwd", str(self.repo), "--force",
                            FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        sub_rec = self.record("sub-rx")
        self.assertEqual(sub_rec.get("coordinator"), CALLER)

        before = list_grant_files(self.lanes)
        quote = "Owner: Rex sub-rx may merge and delete merged branches for 10 days."
        added = self.lane(
            "grant", "add", "sub-rx", "--repo", str(self.repo),
            "--cap", "merge", "--cap", "delete-merged",
            "--answers", "scope", "--expires", "10d", "--quote", quote,
        )
        grant_id, grant_path, _ = self.extract_new_grant(before, added, "rex grant add")
        sub_rec = self.record("sub-rx")
        self.assertEqual(sub_rec.get("grant"), grant_id, sub_rec)
        self.assertIsNotNone(parse_timestamp(sub_rec.get("expires")), sub_rec)
        sub_env = self.sub_env("sub-rx", sub_rec)

        # List and show from root and bound Rex sub block.
        self.assertIn(grant_id, self.lane("grant", "list").stdout)
        shown_sub = self.lane_in_block(sub_rec["pane_id"], "grant", "show", grant_id, **sub_env)
        self.assertEqual(shown_sub.returncode, 0, shown_sub.stdout + shown_sub.stderr)
        self.assertIn(quote, shown_sub.stdout)

        # Child inherits grant + expires within subset; broadening beyond grant refused.
        child_ok = self.lane_in_block(
            sub_rec["pane_id"], "start", "child-rx", "--kind", "claude", "--cwd", str(self.repo),
            "--allow", "delete-merged", "--force", FAKE_AGENT_MODE="idle", **sub_env,
        )
        self.assertEqual(child_ok.returncode, 0, child_ok.stdout + child_ok.stderr)
        child_rec = self.record("child-rx")
        self.assertEqual(child_rec.get("allow"), ["delete-merged"], child_rec)
        self.assertEqual(child_rec.get("grant"), grant_id, child_rec)
        self.assertIsNotNone(parse_timestamp(child_rec.get("expires")), child_rec)

        child_bad = self.lane_in_block(
            sub_rec["pane_id"], "start", "child-rx-bad", "--kind", "claude", "--cwd", str(self.repo),
            "--allow", "forge-ready", "--force", FAKE_AGENT_MODE="idle", **sub_env,
        )
        self.assert_refused_clean(child_bad, "rex sub start beyond grant")
        self.assertFalse((self.lanes / "child-rx-bad.lane").exists())

        # Writer/revoker refusals: inside sub, inside child, and from OTHER_REX_BLOCK.
        child_env = self.sub_env("child-rx", child_rec)
        for label, res in (
            ("rex sub add", self.lane_in_block(
                sub_rec["pane_id"], "grant", "add", "sub-rx", "--repo", "*", "--cap", "merge",
                "--expires", "7d", "--quote", "self", **sub_env)),
            ("rex sub revoke", self.lane_in_block(sub_rec["pane_id"], "grant", "revoke", grant_id, **sub_env)),
            ("rex child revoke", self.lane_in_block(child_rec["pane_id"], "grant", "revoke", grant_id, **child_env)),
            ("other rex root add", self.lane(
                "grant", "add", "sub-rx", "--repo", "*", "--cap", "merge",
                "--expires", "7d", "--quote", "other", REX_BLOCK=OTHER_REX_BLOCK)),
            ("other rex root revoke", self.lane("grant", "revoke", grant_id, REX_BLOCK=OTHER_REX_BLOCK)),
        ):
            with self.subTest(refused=label):
                self.assert_refused_clean(res, label)

        # Owning root revokes: cascades to sub-rx and child-rx; sub show fails closed.
        revoked = self.lane("grant", "revoke", grant_id)
        self.assertEqual(revoked.returncode, 0, revoked.stdout + revoked.stderr)
        self.assertIsNotNone(parse_timestamp(json.loads(grant_path.read_text()).get("revoked_at")))
        self.assertEqual(self.record("sub-rx").get("allow"), [])
        self.assertEqual(self.record("child-rx").get("allow"), [])
        self.assert_refused_clean(
            self.lane_in_block(sub_rec["pane_id"], "grant", "show", grant_id, **sub_env),
            "rex sub show after revoke",
        )

        # Close revokes a newly granted active grant.
        before2 = list_grant_files(self.lanes)
        g2 = self.lane("grant", "add", "sub-rx", "--repo", str(self.repo), "--cap", "delete-merged",
                       "--expires", "7d", "--quote", "Owner second grant")
        _, g2_path, _ = self.extract_new_grant(before2, g2, "rex second grant")
        closed = self.lane("close", "sub-rx", "--cascade")
        self.assertEqual(closed.returncode, 0, closed.stdout + closed.stderr)
        self.assertIsNotNone(parse_timestamp(json.loads(g2_path.read_text()).get("revoked_at")),
                             "rex close sub must revoke its active grants")


def herdr_local_panes_wrapper(pids_path: Path, local_panes_path: Path) -> str:
    """Wrap `FAKE_HERDR` so local `pane process-info` and local `pane list`/`tab create`/`pane close`
    read and update file-backed state (never caller env), while `--machine` and peer calls pass through."""
    lock_path = local_panes_path.with_suffix(".lock")
    return (
        python_shebang()
        + "import fcntl, json, os, subprocess, sys\n"
        + "from pathlib import Path\n"
        + f"PIDS_PATH = Path({str(pids_path)!r})\n"
        + f"LOCAL_PANES_PATH = Path({str(local_panes_path)!r})\n"
        + f"LOCK_PATH = Path({str(lock_path)!r})\n"
        + r'''
real = str(Path(__file__).with_name("herdr-real"))
args = sys.argv[1:]
rest = args
machine = None
session = "default"
while len(rest) >= 2 and rest[0] in ("--session", "--machine"):
    if rest[0] == "--machine":
        machine = rest[1]
    else:
        session = rest[1]
    rest = rest[2:]
if rest[:2] == ["pane", "process-info"]:
    pane = rest[rest.index("--pane") + 1] if "--pane" in rest and rest.index("--pane") + 1 < len(rest) else None
    pids = {}
    if pane and PIDS_PATH.exists():
        try:
            pids = json.loads(PIDS_PATH.read_text())
        except (OSError, ValueError):
            pids = {}
    if pane in pids and isinstance(pids[pane], int):
        print(json.dumps({"result": {"process_info": {"shell_pid": pids[pane]}}}))
        sys.exit(0)
    print(json.dumps({"error": {"code": "pane_not_found"}}), file=sys.stderr)
    sys.exit(1)
is_local = machine is None and not os.environ.get("FAKE_ON_PEER")
if is_local and rest[:2] == ["pane", "list"]:
    if fake_log := os.environ.get("FAKE_LOG"):
        with open(fake_log, "a") as fh:
            fh.write(f"local: herdr {' '.join(rest)}\n")
    if route_log := os.environ.get("FAKE_ROUTE_LOG"):
        with open(route_log, "a") as fh:
            fh.write(f"local/{session}: {' '.join(rest)}\n")
    with LOCK_PATH.open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_SH)
        panes = json.loads(LOCAL_PANES_PATH.read_text()) if LOCAL_PANES_PATH.exists() else []
    print(json.dumps({"result": {"panes": panes}}))
    sys.exit(0)
if is_local and rest[:2] == ["tab", "create"]:
    done = subprocess.run([real, *args], capture_output=True, text=True)
    if done.returncode == 0:
        try:
            payload = json.loads(done.stdout)
            pane_id = payload.get("result", {}).get("root_pane", {}).get("pane_id")
        except ValueError:
            pane_id = None
        ws = rest[rest.index("--workspace") + 1] if "--workspace" in rest and rest.index("--workspace") + 1 < len(rest) else "w9"
        if isinstance(pane_id, str) and pane_id:
            with LOCK_PATH.open("a") as lock:
                fcntl.flock(lock, fcntl.LOCK_EX)
                panes = json.loads(LOCAL_PANES_PATH.read_text()) if LOCAL_PANES_PATH.exists() else []
                if not any(row.get("pane_id") == pane_id for row in panes):
                    panes.append({"pane_id": pane_id, "workspace_id": ws, "agent_session": None, "label": None})
                    tmp = LOCAL_PANES_PATH.with_name(f"{LOCAL_PANES_PATH.name}.{os.getpid()}.tmp")
                    tmp.write_text(json.dumps(panes))
                    os.replace(tmp, LOCAL_PANES_PATH)
    sys.stdout.write(done.stdout)
    sys.stderr.write(done.stderr)
    sys.exit(done.returncode)
if is_local and rest[:2] == ["pane", "close"]:
    done = subprocess.run([real, *args], capture_output=True, text=True)
    if done.returncode == 0:
        pane_id = None
        if "--pane" in rest and rest.index("--pane") + 1 < len(rest):
            pane_id = rest[rest.index("--pane") + 1]
        elif len(rest) >= 3 and not rest[2].startswith("-"):
            pane_id = rest[2]
        if pane_id:
            with LOCK_PATH.open("a") as lock:
                fcntl.flock(lock, fcntl.LOCK_EX)
                panes = json.loads(LOCAL_PANES_PATH.read_text()) if LOCAL_PANES_PATH.exists() else []
                panes = [row for row in panes if row.get("pane_id") != pane_id]
                tmp = LOCAL_PANES_PATH.with_name(f"{LOCAL_PANES_PATH.name}.{os.getpid()}.tmp")
                tmp.write_text(json.dumps(panes))
                os.replace(tmp, LOCAL_PANES_PATH)
    sys.stdout.write(done.stdout)
    sys.stderr.write(done.stderr)
    sys.exit(done.returncode)
os.execv(real, [real, *args])
'''
    )


class RemoteHerdrDelegatedGrantsTests(_GrantTestHelpers, unittest.TestCase):
    """Remote Herdr `--machine` grant mirror propagation, revoke cascade, and unreachable mirror reporting."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.bin_dir = self.base / "bin"
        self.bin_dir.mkdir()
        for name, body in (("herdr", FAKE_HERDR), ("ssh", MACHINE_FAKE_SSH), ("zsh", MACHINE_FAKE_ZSH),
                           ("claude", FAKE_CLAUDE),
                           ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{TOOL}" "$@"\n')):
            (self.bin_dir / name).write_text(body)
            (self.bin_dir / name).chmod(0o755)
        self.pane_pids = self.base / "pane-pids.json"
        self.pane_pids.write_text("{}")
        self.local_panes = self.base / "local-panes.json"
        self.local_panes.write_text(json.dumps([
            {"pane_id": "w9:p1", "workspace_id": "w9", "agent_session": None, "label": None},
        ]))
        wrap_executable(self.bin_dir, "herdr", "herdr-real",
                        herdr_local_panes_wrapper(self.pane_pids, self.local_panes))
        wrap_executable(self.bin_dir, "ssh", "ssh-real", SSH_STRIP_LANE_ENV_WRAPPER)
        self.calls = self.base / "calls.log"
        self.routes = self.base / "routes.log"
        self.state = self.base / "state"
        self.lanes = self.state / "lane"
        self.peer = self.base / "peer-state/lane"
        self.worktree = self.base / "remote-worktree"
        self.worktree.mkdir()
        self.config_home = self.base / "config"
        write_config(self.config_home, "mux/routing.toml", COORDINATOR_ROUTES)
        heavy = self.base / "heavy-status.py"
        heavy.write_text('import json, os\nprint(json.dumps({"max": 4, "slots": [], "cores": 16, "lane_budget": 10, '
                         '"load": [float(os.environ.get("FAKE_LOAD", "0.5"))] * 3}))\n')
        path = os.pathsep.join([str(self.bin_dir), *(d for d in os.environ["PATH"].split(os.pathsep)
                                                     if d and not (Path(d) / "git-ff-default").exists())])
        self.env = {
            **os.environ, "MUX_BACKEND": "herdr", "PATH": path, "HOME": str(self.base / "home"),
            "XDG_CONFIG_HOME": str(self.config_home), "XDG_STATE_HOME": str(self.state),
            "FAKE_LOG": str(self.calls), "FAKE_DIR": str(self.base), "FAKE_PEER_STATE": str(self.peer.parent),
            "FAKE_COORD_STATE": str(self.state), "FAKE_ROUTE_LOG": str(self.routes),
            "HERDR_SOCKET_PATH": str(self.base / "no.sock"), "HERDR_PANE_ID": "w9:p1",
            "LANE_HEAVY_BIN": str(heavy),
        }
        for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "FAKE_SSH_DOWN", "FAKE_REMOTE_PROTOCOL",
                    "CLAUDE_CONFIG_DIR", "MUX_GUARD_LANE_OWNERSHIP"):
            self.env.pop(key, None)
        for key in [k for k in self.env if k.startswith("LANE_HEAVY_") and k != "LANE_HEAVY_BIN"]:
            del self.env[key]
        clean_lane_env(self.env)

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.env, **env},
                              capture_output=True, text=True, timeout=60)

    def run_in_pane(self, pane_id: str, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return run_in_herdr_pane(self.pane_pids, pane_id, TOOL, args, {**self.env, **env})

    def record(self, lane: str) -> dict:
        return json.loads((self.lanes / f"{lane}.lane").read_text())

    def mirror(self, lane: str) -> dict:
        return json.loads((self.peer / f"{lane}.mirror").read_text())

    def test_remote_herdr_grant_mirror_propagation_revoke_cascade_and_unreachable_report(self) -> None:
        """Grant on a remote Herdr sub (and a local sub's remote child) propagates `grant` and `expires` to
        mirrors; `lane grant revoke` cascades to mirrors, and reports unreachable mirrors while still revoking
        locally."""
        # Case 1: local sub starts a remote child on box2 -> remote child mirror carries grant + expires; revoke cascades.
        sub_loc = self.run_tool("start", "sub-loc", "--role", "coordinator", "--cwd", str(self.worktree), "--force")
        self.assertEqual(sub_loc.returncode, 0, sub_loc.stdout + sub_loc.stderr)
        sub_rec = self.record("sub-loc")
        before = list_grant_files(self.lanes)
        g1_res = self.run_tool(
            "grant", "add", "sub-loc", "--repo", "*", "--cap", "delete-merged",
            "--expires", "14d", "--quote", "Owner approved remote delete-merged",
        )
        g1_id, _, _ = self.extract_new_grant(before, g1_res, "herdr grant add for local sub")
        sub_rec = self.record("sub-loc")
        sub_env = {
            "HERDR_PANE_ID": sub_rec["pane_id"],
            "LOOMATIC_LANE": "sub-loc", "LOOMATIC_LANE_GENERATION": sub_rec["generation"],
        }
        child_rem = self.run_in_pane(
            sub_rec["pane_id"], "start", "child-rem", "--kind", "claude", "--machine", "box2",
            "--cwd", str(self.worktree), "--allow", "delete-merged", "--force", **sub_env,
        )
        self.assertEqual(child_rem.returncode, 0, child_rem.stdout + child_rem.stderr)
        child_mirror = self.mirror("child-rem")
        self.assertEqual(child_mirror.get("allow"), ["delete-merged"], child_mirror)
        self.assertEqual(child_mirror.get("grant"), g1_id, child_mirror)
        self.assertIsNotNone(parse_timestamp(child_mirror.get("expires")), child_mirror)

        rev1 = self.run_tool("grant", "revoke", g1_id)
        self.assertEqual(rev1.returncode, 0, rev1.stdout + rev1.stderr)
        self.assertEqual(self.record("sub-loc").get("allow"), [])
        self.assertEqual(self.record("child-rem").get("allow"), [])
        self.assertEqual(self.mirror("child-rem").get("allow"), [],
                         "revoke must cascade to remote Herdr mirror")

        # Case 2: unreachable remote mirror during revoke still marks grant revoked locally and reports box2.
        sub_r = self.run_tool("start", "sub-r", "--role", "coordinator", "--machine", "box2",
                              "--cwd", str(self.worktree))
        self.assertEqual(sub_r.returncode, 0, sub_r.stdout + sub_r.stderr)
        before2 = list_grant_files(self.lanes)
        g2_res = self.run_tool(
            "grant", "add", "sub-r", "--repo", "*", "--cap", "delete-merged",
            "--expires", "14d", "--quote", "Owner approved remote sub-r",
        )
        g2_id, g2_path, _ = self.extract_new_grant(before2, g2_res, "herdr grant add for remote sub")
        self.assertEqual(self.mirror("sub-r").get("allow"), ["delete-merged"])
        self.assertEqual(self.mirror("sub-r").get("grant"), g2_id)

        rev_down = self.run_tool("grant", "revoke", g2_id, FAKE_SSH_DOWN="1")
        self.assertIsNotNone(parse_timestamp(json.loads(g2_path.read_text()).get("revoked_at")),
                             "grant must still be marked revoked locally when remote mirror is unreachable")
        self.assertEqual(self.record("sub-r").get("allow"), [],
                         "local start record must still have capabilities stripped when mirror is unreachable")
        combined = (rev_down.stdout + "\n" + rev_down.stderr).lower()
        self.assertTrue("box2" in combined or "unreachable" in combined or "mirror" in combined,
                        f"revoke with unreachable mirror must report it:\n{rev_down.stdout}{rev_down.stderr}")


class RemoteRexDelegatedGrantsTests(_GrantTestHelpers, LaneRexTestCase):
    """Remote Rex `--machine` grant mirror propagation and cascade revocation."""

    def setUp(self) -> None:
        super().setUp()
        self.peer_state = self.tmp / "rex-peer-state.json"
        wrap_executable(self.bin, "rex", "rex-real", rex_local_route_wrapper(self.state, self.peer_state))
        for name, body in (("ssh", REX_FAKE_SSH), ("zsh", REX_FAKE_ZSH),
                           ("lane", f'#!/bin/sh\nexec "{sys.executable}" "{HERDR_LANE}" "$@"\n')):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)
        wrap_executable(self.bin, "ssh", "ssh-real", SSH_STRIP_LANE_ENV_WRAPPER)
        self.peer_home = self.tmp / "peer-state"
        self.peer_lanes = self.peer_home / "lane"
        self.peer_dir = self.tmp / "peer"
        self.peer_dir.mkdir()
        self.peer_log = self.tmp / "rex-peer-calls.jsonl"
        self.peer_log.touch()
        self.ssh_log = self.tmp / "ssh-calls.log"
        self.peer_state.write_text(json.dumps({
            "session": None, "sessions": [], "prefix": "p", "serial": 0, "windows": [], "pids": [],
            "dir": str(self.peer_dir), "log": str(self.peer_log), "blocks": {},
        }))
        self.config_home = self.tmp / "config"
        write_config(self.config_home, "mux/routing.toml", COORDINATOR_ROUTES)

    def kill_spawned(self) -> None:
        super().kill_spawned()
        if self.peer_state.exists():
            for pid in json.loads(self.peer_state.read_text()).get("pids", []):
                try:
                    os.killpg(pid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass

    def env(self, **extra: str) -> dict[str, str]:
        base = super().env(
            FAKE_REX_PEER_STATE=str(self.peer_state),
            FAKE_PEER_XDG=str(self.peer_home),
            FAKE_SSH_LOG=str(self.ssh_log),
            XDG_CONFIG_HOME=str(self.config_home),
        )
        clean_lane_env(base)
        return {**base, **extra}

    def lane_in_block(self, block_id: str, *args: str, state_path: Path | None = None,
                      **extra: str) -> subprocess.CompletedProcess[str]:
        return run_in_rex_block(state_path or self.state, block_id, HERDR_LANE, args, self.env(**extra))

    def mirror(self, name: str) -> dict:
        return json.loads((self.peer_lanes / f"{name}.mirror").read_text())

    def test_remote_rex_grant_mirror_propagation_and_revoke_cascade(self) -> None:
        """On Rex, a local sub's remote child on `--machine box2` carries `grant` and `expires` on its mirror,
        and `lane grant revoke` cascades to both local start records and the remote Rex mirror."""
        sub = self.lane("start", "sub-loc", "--role", "coordinator", "--cwd", str(self.cwd), "--force",
                        FAKE_AGENT_MODE="idle")
        self.assertEqual(sub.returncode, 0, sub.stdout + sub.stderr)
        before = list_grant_files(self.lanes)
        g_res = self.lane(
            "grant", "add", "sub-loc", "--repo", "*", "--cap", "delete-merged",
            "--expires", "14d", "--quote", "Owner approved Rex remote delete-merged",
        )
        grant_id, _, _ = self.extract_new_grant(before, g_res, "rex grant add for local sub")
        sub_rec = self.record("sub-loc")
        sub_env = {
            "REX_BLOCK": sub_rec["pane_id"],
            "LOOMATIC_LANE": "sub-loc",
            "LOOMATIC_LANE_GENERATION": sub_rec["generation"],
        }
        child = self.lane_in_block(
            sub_rec["pane_id"], "start", "child-rx-rem", "--kind", "claude", "--machine", "box2",
            "--cwd", str(self.cwd), "--allow", "delete-merged", "--force", FAKE_AGENT_MODE="idle", **sub_env,
        )
        self.assertEqual(child.returncode, 0, child.stdout + child.stderr)
        child_mirror = self.mirror("child-rx-rem")
        self.assertEqual(child_mirror.get("allow"), ["delete-merged"], child_mirror)
        self.assertEqual(child_mirror.get("grant"), grant_id, child_mirror)
        self.assertIsNotNone(parse_timestamp(child_mirror.get("expires")), child_mirror)

        revoked = self.lane("grant", "revoke", grant_id)
        self.assertEqual(revoked.returncode, 0, revoked.stdout + revoked.stderr)
        self.assertEqual(self.record("sub-loc").get("allow"), [])
        self.assertEqual(self.record("child-rx-rem").get("allow"), [])
        self.assertEqual(self.mirror("child-rx-rem").get("allow"), [],
                         "rex revoke must cascade to remote Rex mirror")


class GrantGuardExecAndForgeParityTests(unittest.TestCase):
    """Parity matrix across text guard (`recorded_allow`), exec-time guard (`exec_lane`) and `forge-task`
    (`recorded_lane_allow` / `lane_refusal`), on both Herdr and Rex records."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.sandbox = Sandbox(self.base)
        self.forge_lanes = load_forge_lanes()

    def write_grant(self, grants_dir: Path, grant_id: str, payload: dict | str) -> None:
        grants_dir.mkdir(parents=True, exist_ok=True)
        text = payload if isinstance(payload, str) else json.dumps(payload)
        (grants_dir / f"{grant_id}.json").write_text(text)

    def make_record(self, *, pane: str, allow: list[str], extra: dict | None = None) -> dict:
        rex = pane.startswith("block:")
        return {
            "pane_id": pane,
            "backend": "rex" if rex else "herdr",
            "allow": allow,
            "multiplexer": {
                "program": str(self.sandbox.fake / ("rex" if rex else "herdr")),
                "server": REX_SERVER if rex else HERDR_SOCKET,
            },
            **(extra or {}),
        }

    def test_grant_expiry_revocation_missing_parity_across_guard_exec_and_forge(self) -> None:
        """One parameterized table runs every grant/expiry state through `recorded_allow`, `exec_lane`,
        `forge.lanes.recorded_lane_allow` and `forge.lanes.lane_refusal`, on both Herdr and Rex."""
        now = time.time()
        future = now + 3600.0
        past = now - 60.0
        caps = ["merge", "forge-ready", "forge-finish"]
        all_caps = set(caps)

        active_grant = {"id": "G-active", "issued_at": now - 10, "expires_at": future, "capabilities": caps}
        revoked_grant = {**active_grant, "id": "G-revoked", "revoked_at": now - 5}
        expired_grant = {**active_grant, "id": "G-expired", "expires_at": past}

        cases: tuple[tuple[str, str, dict, tuple[str, dict | str] | None, set[str]], ...] = (
            ("active grant + future expires (.lane)", ".lane",
             {"grant": "G-active", "expires": future}, ("G-active", active_grant), all_caps),
            ("expired record expires (.lane, active grant file)", ".lane",
             {"grant": "G-active", "expires": past}, ("G-active", active_grant), set()),
            ("expired record expires without grant field (.lane)", ".lane",
             {"expires": past}, None, set()),
            ("malformed expires string (.lane)", ".lane",
             {"grant": "G-active", "expires": "not-a-timestamp"}, ("G-active", active_grant), set()),
            ("malformed expires bool (.lane)", ".lane",
             {"grant": "G-active", "expires": True}, ("G-active", active_grant), set()),
            ("revoked local grant (.lane, future record expires)", ".lane",
             {"grant": "G-revoked", "expires": future}, ("G-revoked", revoked_grant), set()),
            ("expired local grant file (.lane, future record expires)", ".lane",
             {"grant": "G-expired", "expires": future}, ("G-expired", expired_grant), set()),
            ("missing local grant file (.lane, fail closed)", ".lane",
             {"grant": "G-missing", "expires": future}, None, set()),
            ("corrupt local grant file (.lane, fail closed)", ".lane",
             {"grant": "G-corrupt", "expires": future}, ("G-corrupt", "{not-json"), set()),
            ("remote mirror with future expires and no local grant file", ".mirror",
             {"grant": "G-remote", "expires": future}, None, all_caps),
            ("remote mirror with past expires", ".mirror",
             {"grant": "G-remote", "expires": past}, None, set()),
            ("remote mirror with locally present revoked grant", ".mirror",
             {"grant": "G-revoked", "expires": future}, ("G-revoked", revoked_grant), set()),
            ("plain record without grant or expires", ".lane",
             {}, None, all_caps),
        )

        backends = (
            ("herdr", "w1:p7", "HERDR_PANE_ID"),
            ("rex", "block:07-lane", "REX_BLOCK"),
        )
        for backend, pane, pane_var in backends:
            self.sandbox.set_roots({pane: os.getpid()})
            for label, suffix, rec_extra, grant_spec, expected in cases:
                with self.subTest(backend=backend, case=label):
                    state_home = self.base / f"state-{backend}-{abs(hash(label))}"
                    lanes_dir = state_home / "lane"
                    lanes_dir.mkdir(parents=True, exist_ok=True)
                    rec = self.make_record(pane=pane, allow=caps, extra=rec_extra)
                    (lanes_dir / f"lane-x{suffix}").write_text(json.dumps(rec))
                    if grant_spec is not None:
                        self.write_grant(lanes_dir / "grants", grant_spec[0], grant_spec[1])

                    # Include LOOMATIC_LANE_ALLOW in environ: expired/revoked/missing grant must yield set(),
                    # NEVER None, so env fallback cannot grant capabilities!
                    environ = {
                        "HOME": str(self.sandbox.home),
                        "XDG_STATE_HOME": str(state_home),
                        "LOOMATIC_LANE": "lane-x",
                        "LOOMATIC_LANE_ALLOW": ",".join(caps),
                        pane_var: pane,
                    }

                    got_text = lane_authority.recorded_allow("lane-x", environ)
                    got_lane_allows = lane_authority.lane_allows(environ)[1]
                    _, got_exec = lane_authority.exec_lane(environ)
                    got_forge = self.forge_lanes.recorded_lane_allow("lane-x", environ)
                    refusal_ready = self.forge_lanes.lane_refusal("ready", environ)
                    refusal_finish = self.forge_lanes.lane_refusal("finish", environ)

                    self.assertEqual(got_text, expected, f"recorded_allow mismatch ({backend} / {label})")
                    self.assertEqual(got_lane_allows, expected, f"lane_allows env-bypass check ({backend} / {label})")
                    self.assertEqual(got_exec, expected, f"exec_lane mismatch ({backend} / {label})")
                    self.assertEqual(got_forge, expected, f"forge.lanes.recorded_lane_allow mismatch ({backend} / {label})")
                    if expected:
                        self.assertIsNone(refusal_ready, f"forge ready should pass ({backend} / {label})")
                        self.assertIsNone(refusal_finish, f"forge finish should pass ({backend} / {label})")
                    else:
                        self.assertIsNotNone(refusal_ready, f"forge ready must refuse ({backend} / {label})")
                        self.assertIsNotNone(refusal_finish, f"forge finish must refuse ({backend} / {label})")

    def test_end_to_end_guard_exec_and_forge_task_stop_honoring_revoked_and_expired_grants(self) -> None:
        """Through the real `lane_authority.py check`, `gh` shim (`exec`) and `forge_task.py ready`,
        an active grant allows the command and a revoked or expired grant refuses it even when
        `LOOMATIC_LANE_ALLOW` still lists the capability."""
        now = time.time()
        future = now + 3600.0
        past = now - 60.0
        pane = "block:91-lane"
        self.sandbox.set_roots({pane: os.getpid()})
        state_home = self.base / "e2e-state"
        lanes_dir = state_home / "lane"
        grants_dir = lanes_dir / "grants"
        lanes_dir.mkdir(parents=True)
        grants_dir.mkdir(parents=True)

        rec = self.make_record(pane=pane, allow=["merge", "forge-ready"],
                               extra={"grant": "G-e2e", "expires": future})
        (lanes_dir / "lane-x.lane").write_text(json.dumps(rec))
        grant_file = grants_dir / "G-e2e.json"
        active = {"id": "G-e2e", "issued_at": now - 10, "expires_at": future,
                  "capabilities": ["merge", "forge-ready"]}
        grant_file.write_text(json.dumps(active))

        env = {
            **os.environ,
            "HOME": str(self.sandbox.home),
            "XDG_STATE_HOME": str(state_home),
            "PATH": self.sandbox.path(),
            "FAKE_LOG": str(self.sandbox.log),
            "LOOMATIC_LANE": "lane-x",
            "LOOMATIC_LANE_ALLOW": "merge,forge-ready",
            "LOOMATIC_LANE_PYTHON": sys.executable,
            "REX_BLOCK": pane,
        }
        guard_script = str(ROOT / "mux/lib/lane_authority.py")

        # Active grant: text guard check passes, gh shim exec passes, forge_lanes allows ready.
        check_ok = subprocess.run([sys.executable, "-B", guard_script, "check", "gh", "pr", "merge", "1"],
                                  env=env, capture_output=True, text=True, check=False)
        self.assertEqual(check_ok.returncode, 0, check_ok.stdout + check_ok.stderr)
        exec_ok = subprocess.run(["gh", "pr", "merge", "1"], env=env, capture_output=True, text=True, check=False)
        self.assertEqual(exec_ok.returncode, 0, exec_ok.stdout + exec_ok.stderr)
        self.assertIsNone(self.forge_lanes.lane_refusal("ready", env))

        # Revoke grant on disk (record still has future expires and allow, env still has LOOMATIC_LANE_ALLOW):
        # all three layers must refuse!
        grant_file.write_text(json.dumps({**active, "revoked_at": now - 1}))
        self.sandbox.log.write_text("")
        check_rev = subprocess.run([sys.executable, "-B", guard_script, "check", "gh", "pr", "merge", "1"],
                                   env=env, capture_output=True, text=True, check=False)
        self.assertNotEqual(check_rev.returncode, 0, "text guard must refuse revoked grant")
        exec_rev = subprocess.run(["gh", "pr", "merge", "1"], env=env, capture_output=True, text=True, check=False)
        self.assertNotEqual(exec_rev.returncode, 0, "exec shim must refuse revoked grant")
        self.assertEqual(self.sandbox.log.read_text(), "", "fake gh must not run under revoked grant")
        forge_rev = subprocess.run([sys.executable, "-B", str(FORGE_TASK), "ready"],
                                   env=env, capture_output=True, text=True, check=False)
        self.assertNotEqual(forge_rev.returncode, 0, "forge-task ready must refuse revoked grant")
        self.assertIn("forge-ready", forge_rev.stdout + forge_rev.stderr)

        # Restore active grant file, but expire the record's `expires`: all three layers must refuse!
        grant_file.write_text(json.dumps(active))
        (lanes_dir / "lane-x.lane").write_text(json.dumps({**rec, "expires": past}))
        self.sandbox.log.write_text("")
        check_exp = subprocess.run([sys.executable, "-B", guard_script, "check", "gh", "pr", "merge", "1"],
                                   env=env, capture_output=True, text=True, check=False)
        self.assertNotEqual(check_exp.returncode, 0, "text guard must refuse expired record")
        exec_exp = subprocess.run(["gh", "pr", "merge", "1"], env=env, capture_output=True, text=True, check=False)
        self.assertNotEqual(exec_exp.returncode, 0, "exec shim must refuse expired record")
        self.assertEqual(self.sandbox.log.read_text(), "", "fake gh must not run under expired record")
        forge_exp = subprocess.run([sys.executable, "-B", str(FORGE_TASK), "ready"],
                                   env=env, capture_output=True, text=True, check=False)
        self.assertNotEqual(forge_exp.returncode, 0, "forge-task ready must refuse expired record")
        self.assertIn("forge-ready", forge_exp.stdout + forge_exp.stderr)


if __name__ == "__main__":
    unittest.main()
