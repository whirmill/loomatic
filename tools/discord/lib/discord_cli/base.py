"""What every command shares: output, dry run and confirmation."""
from __future__ import annotations

import argparse
import json
from typing import Any, TextIO

from .client import Client, Plan
from .errors import ConfirmationRequired, DiscordError
from .format import channel_label
from .layout import LayoutChange
from .transport import Fetch, urllib_fetch


# Commands -------------------------------------------------------------------------
class AppBase:
    def __init__(self, args: argparse.Namespace, client: Client, out: TextIO, stdin: TextIO,
                 fetch: Fetch = urllib_fetch) -> None:
        self.args = args
        self.client = client
        self.out = out
        self.stdin = stdin
        self.fetch = fetch

    def emit(self, data: Any, human: str | list[str]) -> None:
        if self.args.json:
            print(json.dumps(data, indent=2, ensure_ascii=False), file=self.out)
        else:
            lines = human if isinstance(human, list) else [human]
            for line in lines:
                print(line, file=self.out)

    def apply(self, plan: Plan) -> Any:
        """Dry-run prints the plan; a destructive plan without --yes is refused; otherwise it runs."""
        if self.args.dry_run:
            self.emit({"dry_run": True, **plan.as_dict()},
                      [f"dry run: would {plan.description}", f"  {plan.method} {plan.path}"]
                      + ([f"  body: {json.dumps(plan.body, ensure_ascii=False)}"] if plan.body is not None else [])
                      + [f"  attach: {f.filename}  {len(f.data)} bytes  {f.content_type}" for f in plan.files or []])
            return None
        if plan.destructive and not self.args.yes:
            self.emit({"refused": True, "needs": "--yes", **plan.as_dict()},
                      [f"refused: this would {plan.description}", f"  {plan.method} {plan.path}"]
                      + ([f"  body: {json.dumps(plan.body, ensure_ascii=False)}"] if plan.body is not None else [])
                      + ["  re-run with --yes to apply"])
            raise ConfirmationRequired()
        try:
            return self.client.request(plan.method, plan.path, body=plan.body, reason=plan.reason or self.args.reason,
                                       files=plan.files)
        except DiscordError as error:
            if plan.thread_hint and str(error).startswith("HTTP 403"):
                raise DiscordError(f"{error}; for threads the bot needs {plan.thread_hint}") from None
            raise

    def done(self, plan: Plan, result: Any) -> None:
        if result is None and self.args.dry_run:
            return
        self.emit(result if result is not None else {"ok": True, **plan.as_dict()}, f"ok: {plan.description}")

    def apply_all(self, description: str, plans: list[Plan], lines: list[str]) -> list[Any] | None:
        """Several requests behind one confirmation: dry-run and refusal print them all; they run in order."""
        destructive = any(p.destructive for p in plans)
        data = {"description": description, "changes": lines, "destructive": destructive,
                "requests": [p.as_dict() for p in plans]}
        human = [f"  {line}" for line in lines] + [f"requests ({len(plans)}):"] + [
            f"  {p.method} {p.path}: {p.description}"
            + (f"  body: {json.dumps(p.body, ensure_ascii=False)}" if isinstance(p.body, dict) else "")
            for p in plans]
        if self.args.dry_run:
            self.emit({"dry_run": True, **data}, [f"dry run: would {description}"] + human)
            return None
        if destructive and not self.args.yes:
            self.emit({"refused": True, "needs": "--yes", **data},
                      [f"refused: this would {description}"] + human + ["  re-run with --yes to apply"])
            raise ConfirmationRequired()
        results = []
        for index, plan in enumerate(plans):
            try:
                results.append(self.client.request(plan.method, plan.path, body=plan.body,
                                                   reason=plan.reason or self.args.reason))
            except DiscordError as error:
                if not index:
                    raise
                raise DiscordError(f"{error}; {index} of {len(plans)} requests were already applied "
                                   f"(the last one: {plans[index - 1].description}); rerun to finish: "
                                   "what is already in place is skipped") from None
        return results

    def role_names(self, guild_id: str) -> dict[str, str]:
        roles = self.client.request("GET", f"/guilds/{guild_id}/roles") or []
        return {r["id"]: "@" + r["name"].removeprefix("@") for r in roles} | {guild_id: "@everyone"}

    def change_plans(self, guild_id: str, change: LayoutChange) -> list[Plan]:
        """Discord changes the parent of only one channel per bulk request (error 40009): each channel that
        changes category gets its own request, then one request sets every position."""
        path = f"/guilds/{guild_id}/channels"
        plans = [Plan(f"move #{change.names.get(e['id'], e['id'])} into {change.names.get(e['parent_id'], e['parent_id'])}"
                      + (" with its permissions synced" if e.get("lock_permissions") else ""), "PATCH", path,
                      [e], destructive=True) for e in change.positions if "parent_id" in e]
        places = [{"id": e["id"], "position": e["position"]} for e in change.positions if "position" in e]
        if places and (len(places) > 1 or not plans):
            plans.append(Plan(f"set the place of {len(places)} channels", "PATCH", path, places, destructive=True))
        plans += [Plan(f"sync the permissions of {channel_label(c)} with category {p.get('name')}", "PATCH",
                       f"/channels/{c['id']}", {"permission_overwrites": p.get("permission_overwrites", [])},
                       destructive=True) for c, p in change.syncs]
        return plans
