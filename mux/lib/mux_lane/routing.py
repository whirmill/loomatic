"""`lane start --role`: a role's harness, model and effort from the machine's routing table.

The table is ${XDG_CONFIG_HOME:-~/.config}/mux/routing.toml (machine-local; config/routing.example.toml in the
Loomatic repository documents it): one [roles.<role>] table per role with `kind` and optionally `model` and
`effort`, and at most one [roles.<role>.fallback] with the same three keys (one level: no fallback of a
fallback, no list, no alternative). The fallback is the user's declared second route: `start` takes it only
when the primary's login check fails or an unexpired quota marker names the primary (quota.py), or with
--fallback, and always says so. It is never identical to the primary, and a Pi fallback names one of
PI_SUBSCRIPTIONS as its provider.
Explicit --model and --effort win over the table and pin the primary (no automatic switch); an explicit
--kind must be the role's own. A role missing from the table is refused, except an EXPLICIT_ROLES one
(coordinator: the role is the record's grant, not a harness), which then starts on explicit --kind, --model and
--effort, all three, with no fallback (explicit_plan).
"""
from __future__ import annotations

import argparse
import os
import tomllib
from dataclasses import dataclass
from pathlib import Path

from .config import ACCESS, RETIRED_ROLES, ROLES
from .errors import LaneError

FIELDS = ("kind", "model", "effort")
FALLBACK = "fallback"
REFUSED_EFFORTS = ("xhigh", "max")
# The only Pi providers a fallback may name: subscriptions (docs/pi-harness.md). Every other provider, a pay-per-use
# API (OpenRouter, Anthropic, OpenAI, Google's Gemini API, Bedrock, ...) or one of models.json, is refused.
PI_SUBSCRIPTIONS = ("google-ai-ultra", "openai-codex")
EXAMPLE = "config/routing.example.toml"
# Roles whose grant is the role itself, not a harness: without [roles.<role>] in the table they start on the
# explicit --kind, --model and --effort (issue #128); every other role refuses a missing route.
EXPLICIT_ROLES = ("coordinator",)


@dataclass(frozen=True)
class Route:
    role: str
    kind: str
    model: str | None
    effort: str | None
    fallback: Route | None = None

    def same(self, other: Route) -> bool:
        return (self.kind, self.model, self.effort) == (other.kind, other.model, other.effort)

    def shown(self) -> str:
        return " / ".join(value for value in (self.kind, self.model, self.effort) if value)

    def fields(self) -> dict[str, str]:
        return {key: value for key, value in (("kind", self.kind), ("model", self.model), ("effort", self.effort))
                if value}


@dataclass(frozen=True)
class RoutePlan:
    """What --role resolved to, before anything is checked: the primary with the explicit flags applied, the
    declared fallback, which flags were explicit and what --fallback/--no-fallback/--resume allow."""
    role: str
    primary: Route
    fallback: Route | None
    explicit: tuple[str, ...]
    path: Path
    mode: str  # "auto" (switch on a login failure or quota marker), "forced" (--fallback) or "off"
    off_reason: str | None = None  # why mode is off: --no-fallback, --resume, explicit flags, none declared
    routed: bool = True  # False: no [roles.<role>] in path, the harness is the explicit flags' (EXPLICIT_ROLES)

    def line(self, route: Route) -> str:
        """The route line `start` prints once, for the route it took."""
        if not self.routed:
            return (f"role {self.role}: {route.shown()} (explicit --kind, --model, --effort; no [roles.{self.role}] "
                    f"route in {self.path})")
        pinned = f"; explicit --{', --'.join(self.explicit)}" if self.explicit and route is self.primary else ""
        which = " fallback" if route is self.fallback else ""
        return f"role {self.role}{which}: {route.shown()} (from {self.path}{pinned})"


def table_path(env: dict[str, str] | None = None) -> Path:
    """${XDG_CONFIG_HOME:-$HOME/.config}/mux/routing.toml, as mux's notify.toml."""
    env = os.environ if env is None else env
    base = env.get("XDG_CONFIG_HOME") or str(Path(env.get("HOME") or Path.home()) / ".config")
    return Path(base) / "mux/routing.toml"


def checked_route(where: str, role: str, entry: dict, keys: tuple[str, ...]) -> Route:
    """One route's keys and values, each checked as a route (a primary or its fallback)."""
    unknown = sorted(set(entry) - set(keys))
    if unknown:
        raise LaneError(f"{where}: unknown key(s) {', '.join(unknown)}; a role has one route (kind, model, "
                        "effort) and at most one [roles.<role>.fallback] with the same keys, never a list, an "
                        "alternative or a fallback of a fallback")
    for key, value in entry.items():
        if key == FALLBACK:
            continue
        if not isinstance(value, str) or not value.strip():
            raise LaneError(f"{where}: {key} must be a non-empty string (one value, never a list)")
    kind, model, effort = entry.get("kind"), entry.get("model"), entry.get("effort")
    if kind is None:
        raise LaneError(f"{where}: kind is required ({', '.join(sorted(ACCESS))})")
    if kind not in ACCESS:
        raise LaneError(f"{where}: unknown kind {kind} (known: {', '.join(sorted(ACCESS))})")
    if kind == "pi" and model is None:
        raise LaneError(f"{where}: a pi route needs a model (Pi's login check needs it)")
    if effort is not None and effort.lower() in REFUSED_EFFORTS:
        raise LaneError(f"{where}: effort {effort} is refused (never xhigh or max from a table; an explicit "
                        "--effort is the user's own choice)")
    return Route(role, kind, model, effort)


def checked_fallback(where: str, primary: Route, entry: object) -> Route:
    """[roles.<role>.fallback]: a route like the primary, one level only, never the primary itself; a Pi one
    names a subscription provider (PI_SUBSCRIPTIONS) as `<provider>/<model>`, never a provider billed per use."""
    if not isinstance(entry, dict):
        raise LaneError(f"{where} must be a table, [roles.<role>.fallback] (one route, never a list)")
    route = checked_route(where, primary.role, entry, FIELDS)
    if route.same(primary):
        raise LaneError(f"{where} is identical to the role's own route: a fallback is another route")
    if route.kind == "pi":
        model = route.model or ""
        provider, slash, name = model.partition("/")
        if not slash or not provider or not name or any(char.isspace() for char in model):
            raise LaneError(f"{where}: a pi fallback is <provider>/<model> (no space), so its billing can be checked: "
                            f"{model!r}")
        if provider.lower() not in PI_SUBSCRIPTIONS:
            raise LaneError(f"{where}: pi provider {provider} is no subscription: a fallback is only a subscription "
                            f"route (pi providers allowed: {', '.join(PI_SUBSCRIPTIONS)})")
    return route


def checked_entry(where: str, role: str, entry: object) -> Route:
    """One [roles.<role>] table: its route, with its fallback when declared."""
    if not isinstance(entry, dict):
        raise LaneError(f"{where} must be a table")
    route = checked_route(where, role, entry, (*FIELDS, FALLBACK))
    if FALLBACK in entry:
        fallback = checked_fallback(f"{where[:-1]}.fallback]", route, entry[FALLBACK])
        route = Route(role, route.kind, route.model, route.effort, fallback)
    return route


def load_table(path: Path) -> dict[str, Route]:
    """Every route of the table, each checked: a bad entry anywhere refuses the table, so a typo cannot hide.
    A retired role (RETIRED_ROLES) is refused like an unknown one, naming its retirement."""
    if not path.is_file():
        raise LaneError(f"--role needs a routing table and {path} does not exist: copy {EXAMPLE} from the Loomatic "
                        "repository there and set your routes, or pass --kind/--model/--effort")
    try:
        data = tomllib.loads(path.read_text())
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError) as error:
        raise LaneError(f"{path}: unreadable routing table ({error})") from None
    extra = sorted(set(data) - {"roles"})
    if extra:
        raise LaneError(f"{path}: unknown top-level key(s) {', '.join(extra)}; routes go in [roles.<role>]")
    roles = data.get("roles", {})
    if not isinstance(roles, dict):
        raise LaneError(f"{path}: `roles` must be tables, [roles.<role>]")
    routes = {}
    for role, entry in roles.items():
        where = f"{path}: [roles.{role}]"
        if role in RETIRED_ROLES:
            raise LaneError(f"{where}: role {role} is retired ({RETIRED_ROLES[role]}): remove the section, and start "
                            f"such a lane with another role or explicit --kind/--model/--effort (known: "
                            f"{', '.join(ROLES)})")
        if role not in ROLES:
            raise LaneError(f"{where}: unknown role (known: {', '.join(ROLES)})")
        routes[role] = checked_entry(where, role, entry)
    return routes


def text_flag(args: argparse.Namespace, name: str) -> str | None:
    value = getattr(args, name, None)
    return value if isinstance(value, str) else None


def plan(args: argparse.Namespace, path: Path | None = None) -> RoutePlan | None:
    """args.role's plan, explicit flags applied to the primary; None without --role. Never changes args and
    prints nothing: `start` takes a route from it (take()). Refuses a missing table or entry, a --kind other
    than the role's, and --fallback where it cannot apply."""
    role = getattr(args, "role", None)
    forced, forbidden = bool(getattr(args, "fallback", False)), bool(getattr(args, "no_fallback", False))
    resume = getattr(args, "resume", None)
    if role is None:
        if forced or forbidden:
            raise LaneError("--fallback and --no-fallback need --role (the fallback is the role's, in its table)")
        return None
    if forced and forbidden:
        raise LaneError("--fallback and --no-fallback exclude each other")
    if resume is not None and (forced or forbidden):
        raise LaneError("--fallback and --no-fallback are refused with --resume: a resumed session keeps its own "
                        "harness (pass the --kind/--model it ran on)")
    path = path or table_path()
    # An EXPLICIT_ROLES role needs no table at all: without one it starts on the explicit flags (explicit_plan).
    routes = {} if role in EXPLICIT_ROLES and not path.is_file() else load_table(path)
    route = routes.get(role)
    if route is None and role in EXPLICIT_ROLES:
        return explicit_plan(args, role, path, forced, forbidden, resume)
    if route is None:
        raise LaneError(f"{path} has no [roles.{role}]: add it or pass --kind/--model/--effort (never another role's "
                        "route instead)")
    if args.kind is not None and args.kind != route.kind:
        raise LaneError(f"--kind {args.kind} differs from role {role}'s kind {route.kind} in {path}: its model and "
                        "effort belong to that kind; drop --role and pass --kind/--model/--effort instead")
    explicit = tuple(name for name in ("model", "effort") if getattr(args, name) is not None)
    if forced:
        if route.fallback is None:
            raise LaneError(f"--fallback: {path} declares no [roles.{role}.fallback]")
        if explicit or args.kind is not None:
            raise LaneError("--fallback takes the declared fallback route as it is: drop --kind, --model and --effort")
    primary = Route(role, route.kind, args.model if args.model is not None else route.model,
                    args.effort if args.effort is not None else route.effort)
    off = ("none declared" if route.fallback is None else "--no-fallback" if forbidden
           else "--resume keeps its harness" if resume is not None
           else f"explicit --{', --'.join(explicit)} pin the primary" if explicit else None)
    mode = "forced" if forced else "off" if off else "auto"
    return RoutePlan(role, primary, route.fallback, explicit, path, mode, off)


def explicit_plan(args: argparse.Namespace, role: str, path: Path, forced: bool, forbidden: bool,
                  resume: str | None) -> RoutePlan:
    """An EXPLICIT_ROLES role without [roles.<role>] in `path`: the role is a capability (its record's grant), the
    harness the caller's --kind, --model and --effort, all three; no fallback. Refused without them, naming both
    ways: an empty or whitespace-only flag counts as missing, never a silent harness default."""
    missing = [f"--{name}" for name in FIELDS if not (text_flag(args, name) or "").strip()]
    lacks = f"{path} has no [roles.{role}]" if path.is_file() else f"{path} does not exist (no [roles.{role}])"
    if missing:
        raise LaneError(f"{lacks} and {', '.join(missing)} {'was' if len(missing) == 1 else 'were'} "
                        f"not passed (or blank): add [roles.{role}] to it, or pass --kind, --model and --effort with "
                        f"--role {role} (never another role's route instead)")
    if forced:
        raise LaneError(f"--fallback: {lacks}, so no fallback is declared: drop --fallback")
    off = ("--no-fallback" if forbidden else "--resume keeps its harness" if resume is not None
           else f"no [roles.{role}]: explicit --kind, --model, --effort")
    primary = Route(role, args.kind, args.model, args.effort)
    return RoutePlan(role, primary, None, FIELDS, path, "off", off, routed=False)


def take(args: argparse.Namespace, route: Route) -> None:
    """Start on `route`: its kind, model and effort become the start's."""
    args.kind, args.model, args.effort = route.kind, route.model, route.effort

