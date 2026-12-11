"""Roles."""
from __future__ import annotations

from typing import Any

from .base import AppBase
from .client import Plan
from .errors import UsageError
from .format import user_label
from .permissions import parse_permissions, permission_names


class Roles(AppBase):
    def cmd_role_create(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        perms = parse_permissions(self.args.permissions)
        body: dict[str, Any] = {"name": self.args.name, "permissions": str(perms),
                                "hoist": self.args.hoist, "mentionable": self.args.mentionable}
        if self.args.color:
            body["color"] = int(self.args.color.removeprefix("#"), 16)
        plan = Plan(f"create role {self.args.name} in {guild['name']} with permissions {permission_names(perms)}",
                    "POST", f"/guilds/{guild['id']}/roles", body, destructive=bool(perms))
        self.done(plan, self.apply(plan))

    def cmd_role_edit(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        role = self.client.role(guild["id"], self.args.role)
        if self.args.position is not None or self.args.above or self.args.below:
            if any(v is not None for v in (self.args.name, self.args.color, self.args.permissions, self.args.grant,
                                           self.args.revoke, self.args.hoist, self.args.mentionable)):
                raise UsageError("move a role on its own (Discord moves roles with a separate request)")
            plan = self.role_move_plan(guild, role)
            if plan is None:
                self.emit({"ok": True, "changed": False}, f"nothing to change: role {role['name']} is already there")
                return
            self.done(plan, self.apply(plan))
            return
        body: dict[str, Any] = {}
        changes: list[str] = []
        if self.args.name is not None and self.args.name != role["name"]:
            body["name"] = self.args.name
            changes.append(f"name {role['name']} -> {self.args.name}")
        if self.args.color is not None:
            color = int(self.args.color.removeprefix("#"), 16)
            body["color"] = color
            changes.append(f"color #{role.get('color', 0):06x} -> #{color:06x}")
        for flag in ("hoist", "mentionable"):
            value = getattr(self.args, flag)
            if value is not None and value != role.get(flag):
                body[flag] = value
                changes.append(f"{flag} {role.get(flag)} -> {value}")
        before = int(role.get("permissions", "0"))
        if self.args.permissions is not None or self.args.grant or self.args.revoke:
            after = parse_permissions(self.args.permissions) if self.args.permissions is not None else before
            after = (after | parse_permissions(self.args.grant)) & ~parse_permissions(self.args.revoke)
            if after != before:
                body["permissions"] = str(after)
                changes.append(f"permissions {permission_names(before)} -> {permission_names(after)}")
        if not changes:
            raise UsageError(f"nothing to change on role {role['name']}; give --name, --color, --permissions, "
                             "--grant, --revoke, --[no-]hoist, --[no-]mentionable or --position")
        plan = Plan(f"edit role {role['name']} ({role['id']}) in {guild['name']}: {'; '.join(changes)}", "PATCH",
                    f"/guilds/{guild['id']}/roles/{role['id']}", body, destructive="permissions" in body)
        self.done(plan, self.apply(plan))

    def role_move_plan(self, guild: dict[str, Any], role: dict[str, Any]) -> Plan | None:
        """Renumber the whole role list with the role at its new place.

        A request with only the moved role lets ties decide (Discord keeps the role where it was when another
        role holds that position), so every role whose position changes is sent: 1..n from the bottom, @everyone
        staying 0. --above/--below name the neighbour; --position N puts the role at N (1 = just above @everyone).
        """
        roles = self.client.request("GET", f"/guilds/{guild['id']}/roles")
        stack = sorted((r for r in roles if r["id"] != guild["id"]), key=lambda r: (r.get("position", 0), -int(r["id"])))
        if role["id"] == guild["id"]:
            raise UsageError("@everyone always stays at the bottom")
        others = [r for r in stack if r["id"] != role["id"]]
        if self.args.above or self.args.below:
            anchor = self.client.role(guild["id"], self.args.above or self.args.below)
            if anchor["id"] == role["id"]:
                raise UsageError("a role cannot go above or below itself")
            if anchor["id"] == guild["id"]:
                index = 0
            else:
                index = next(i for i, r in enumerate(others) if r["id"] == anchor["id"]) + bool(self.args.above)
        else:
            index = min(max(self.args.position, 1), len(others) + 1) - 1
        order = others[:index] + [role] + others[index:]
        entries = [{"id": r["id"], "position": i + 1} for i, r in enumerate(order) if r.get("position") != i + 1]
        if not entries:
            return None
        below = order[index - 1]["name"] if index else "@everyone"
        above = order[index + 1]["name"] if index + 1 < len(order) else "nothing (the top)"
        return Plan(f"move role {role['name']} ({role['id']}) in {guild['name']} from position {role.get('position')} "
                    f"to {index + 1}, above {below} and below {above} ({len(entries)} roles renumbered)", "PATCH",
                    f"/guilds/{guild['id']}/roles", entries, destructive=True)

    def cmd_role_delete(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        role = self.client.role(guild["id"], self.args.role)
        plan = Plan(f"DELETE role {role['name']} ({role['id']}) in {guild['name']}", "DELETE",
                    f"/guilds/{guild['id']}/roles/{role['id']}", destructive=True)
        self.done(plan, self.apply(plan))

    def cmd_role_assign(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        member = self.client.member(guild["id"], self.args.member)
        role = self.client.role(guild["id"], self.args.role)
        adding = self.args.command == "role-add"
        plan = Plan(f"{'give' if adding else 'remove'} role {role['name']} {'to' if adding else 'from'} "
                    f"{user_label(member['user'])} in {guild['name']}",
                    "PUT" if adding else "DELETE",
                    f"/guilds/{guild['id']}/members/{member['user']['id']}/roles/{role['id']}", destructive=True)
        self.done(plan, self.apply(plan))
