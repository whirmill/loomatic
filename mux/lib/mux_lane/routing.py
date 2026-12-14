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

A candidate role (CANDIDATE_ROLES: test-author) is an ordered list instead, [[roles.<role>]] tables, each a route
with at most one fallback of its own. Its route is relative to the implementer's vendor (vendor()): `start` needs
--implementer <lane> (that lane's start record, else its last start event), --implementer-role <role> (that role's
route in this table: test-first, before the implementer lane exists) or --implementer-vendor, takes the first
candidate of another vendor and prints the vendor pair. With no such candidate it refuses, unless
--same-vendor-approved records the owner's approval; a chosen candidate's fallback of the implementer's vendor is
dropped likewise. The list is no set of alternatives: a candidate that fails is never replaced by the next one.
"""
from __future__ import annotations

import argparse
import os
import tomllib
from dataclasses import dataclass
from pathlib import Path

from .config import ACCESS, CANDIDATE_ROLES, LANE_NAME, ROLES, VENDORS
from .errors import LaneError

FIELDS = ("kind", "model", "effort")
FALLBACK = "fallback"
REFUSED_EFFORTS = ("xhigh", "max")
# The only Pi providers a fallback may name: subscriptions (docs/pi-harness.md). Every other provider, a pay-per-use
# API (OpenRouter, Anthropic, OpenAI, Google's Gemini API, Bedrock, ...) or one of models.json, is refused.
PI_SUBSCRIPTIONS = ("google-ai-ultra", "openai-codex")
EXAMPLE = "config/routing.example.toml"
# A Pi route's vendor by its provider (the part before the first /); any other provider has no known vendor.
PI_VENDORS = {"google-ai-ultra": "google", "openai-codex": "openai", "openai": "openai", "anthropic": "anthropic"}
# An aggregator provider routes <aggregator>/<vendor>/<model>: the vendor is that middle segment, only when listed.
PI_AGGREGATORS = ("openrouter", "openrouter-alt")
AGGREGATED_VENDORS = {"anthropic": "anthropic", "google": "google", "openai": "openai"}
# An agy route's vendor by its model's prefix: the model ID (gemini-3-pro) or agy's display name (Gemini 4 Neon
# (High), Claude Opus 5.5), compared in lowercase; a bare prefix names no model.
AGY_VENDORS = (("gemini-", "google"), ("gemini ", "google"), ("claude-", "anthropic"), ("claude ", "anthropic"))
CANDIDATE_FLAGS = ("--implementer", "--implementer-vendor", "--same-vendor-approved")
# Roles whose grant is the role itself, not a harness: without [roles.<role>] in the table they start on the
# explicit --kind, --model and --effort (issue #128); every other role refuses a missing route.
EXPLICIT_ROLES = ("coordinator",)


def vendor(kind: str | None, model: str | None) -> str | None:
    """The model vendor of a route (one of VENDORS), None when it cannot be told: claude is anthropic and codex
    openai whatever the model; agy by its model ID or display name (gemini-*/"Gemini ..." google, claude-*/"Claude
    ..." anthropic; no model: None, as agy hosts both); pi by the provider of its <provider>/<model> (PI_VENDORS),
    or, for an aggregator (PI_AGGREGATORS), only <aggregator>/<vendor>/<model> exactly (vendor anthropic, google or
    openai; no extra slash, no internal whitespace, no empty ':'-separated part of the model): anything else is
    None."""
    if kind == "claude":
        return "anthropic"
    if kind == "codex":
        return "openai"
    name = (model or "").strip().lower()
    if kind == "agy":
        return next((owner for prefix, owner in AGY_VENDORS if name.startswith(prefix) and len(name) > len(prefix)),
                    None)
    if kind == "pi":
        provider, slash, rest = name.partition("/")
        if provider in PI_AGGREGATORS:
            owner, slash, model_part = rest.partition("/")
            exact = slash and model_part and "/" not in model_part and not any(c.isspace() for c in name)
            return AGGREGATED_VENDORS.get(owner) if exact and all(model_part.split(":")) else None
        return PI_VENDORS.get(provider) if slash and rest else None
    return None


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

    def vendor(self) -> str | None:
        return vendor(self.kind, self.model)


@dataclass(frozen=True)
class Vendors:
    """A candidate role's vendor decision: the implementer's vendor, where it came from, and whether the owner
    approved a test author of that same vendor (--same-vendor-approved)."""
    implementer: str
    source: str
    approved: bool = False

    def record(self, route: Route) -> dict[str, object]:
        """The start record's `vendors`: the pair the lane runs with."""
        author = route.vendor()
        return {"implementer": self.implementer, "author": author, "source": self.source,
                **({"same_vendor_approved": True} if author == self.implementer else {})}

    def line(self, role: str, route: Route) -> str:
        """The vendor pair `start` prints once, for the route it took."""
        author = route.vendor()
        same = (" SAME VENDOR, owner-approved (--same-vendor-approved): record the approval in the PR"
                if author == self.implementer else "")
        return f"VENDORS: role {role}: implementer {self.implementer} ({self.source}) -> {role} {author}{same}"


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
    vendors: Vendors | None = None  # a candidate role's vendor decision (CANDIDATE_ROLES)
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


def checked_candidates(where: str, role: str, entry: object) -> tuple[Route, ...]:
    """A candidate role's [[roles.<role>]] tables, in order: each a route of a known vendor, its fallback too."""
    if not isinstance(entry, list) or not entry:
        raise LaneError(f"{where} lists candidates in order: one or more [[roles.{role}]] tables, each a route "
                        "(kind, model, effort) with at most one fallback of its own")
    routes = []
    for index, item in enumerate(entry, 1):
        here = f"{where[:-1]} #{index}]"
        route = checked_entry(here, role, item)
        for checked, label in ((route, here), (route.fallback, f"{here[:-1]}.fallback]")):
            if checked is not None and checked.vendor() is None:
                raise LaneError(f"{label}: cannot tell the model vendor of {checked.shown()} (known: claude, codex, "
                                f"agy gemini-*/claude-* or \"Gemini ...\"/\"Claude ...\", pi "
                                f"{'/'.join(PI_VENDORS)}/<model>, "
                                f"{' or '.join(f'{a}/<vendor>/<model>' for a in PI_AGGREGATORS)} "
                                f"(<vendor>: {', '.join(AGGREGATED_VENDORS)})); a {role} candidate "
                                "needs one, since its pick depends on the implementer's vendor")
        routes.append(route)
    return tuple(routes)


def load_table(path: Path) -> dict[str, Route | tuple[Route, ...]]:
    """Every route of the table, each checked: a bad entry anywhere refuses the table, so a typo cannot hide.
    A role maps to its Route; a candidate role (CANDIDATE_ROLES) to its candidates in order."""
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
        if role not in ROLES:
            raise LaneError(f"{where}: unknown role (known: {', '.join(ROLES)})")
        routes[role] = (checked_candidates(where, role, entry) if role in CANDIDATE_ROLES
                        else checked_entry(where, role, entry))
    return routes


def implementer_route(lane: str) -> tuple[str, str | None]:
    """The (kind, model) an implementer lane ran on: its start record here, else its last start event (a closed
    lane's, until pruned). LaneError when neither names a kind."""
    if not LANE_NAME.fullmatch(lane):
        raise LaneError(f"--implementer {lane!r} is no lane name")
    from .ledger import events
    from .state import start_record
    record = start_record(lane) or {}
    if not record.get("kind"):
        record = next((row for row in reversed(events(lane)) if row.get("ev") == "start"), {})
    kind, model = record.get("kind"), record.get("model")
    if not isinstance(kind, str) or not kind:
        raise LaneError(f"--implementer {lane}: no start record or start event of that lane here names its "
                        "harness; pass --implementer-vendor instead")
    return kind, model if isinstance(model, str) and model else None


def text_flag(args: argparse.Namespace, name: str) -> str | None:
    value = getattr(args, name, None)
    return value if isinstance(value, str) else None


def role_vendor(name: str, routes: dict[str, Route | tuple[Route, ...]], path: Path, approved: bool) -> Vendors:
    """--implementer-role: the vendor of that role's route in the table (test-first: the implementer lane does not
    exist yet). Fail closed: an unknown, candidate or missing role, or a route of no known vendor."""
    if name not in ROLES or name in CANDIDATE_ROLES:
        raise LaneError(f"--implementer-role {name}: not an implementer role (known: "
                        f"{', '.join(role for role in ROLES if role not in CANDIDATE_ROLES)})")
    route = routes.get(name)
    if not isinstance(route, Route):
        raise LaneError(f"--implementer-role {name}: {path} has no [roles.{name}] to take the implementer's vendor "
                        "from; add it, or pass --implementer-vendor")
    found = route.vendor()
    if found is None:
        raise LaneError(f"--implementer-role {name}: cannot tell the vendor of its route {route.shown()}; pass "
                        "--implementer-vendor instead")
    return Vendors(found, f"role {name}: {route.shown()}", approved)


def implementer_vendor(args: argparse.Namespace, role: str,
                       routes: dict[str, Route | tuple[Route, ...]] | None = None, path: Path | None = None) -> Vendors:
    """The implementer's vendor for a candidate role, from --implementer <lane>, --implementer-role <role> (its
    route in `routes`, the table at `path`) or --implementer-vendor."""
    lane, named = text_flag(args, "implementer"), text_flag(args, "implementer_vendor")
    by_role = text_flag(args, "implementer_role")
    approved = getattr(args, "same_vendor_approved", False) is True
    if sum(bool(flag) for flag in (lane, named, by_role)) > 1:
        raise LaneError("--implementer, --implementer-role and --implementer-vendor exclude each other")
    if named:
        if named not in VENDORS:
            raise LaneError(f"--implementer-vendor {named}: unknown vendor (known: {', '.join(VENDORS)})")
        return Vendors(named, "--implementer-vendor", approved)
    if by_role:
        return role_vendor(by_role, routes or {}, path or table_path(), approved)
    if not lane:
        raise LaneError(f"--role {role} needs the implementer's vendor, to pick a {role} of another one: "
                        f"--implementer <lane> (its start record), --implementer-role <role> (that role's route, "
                        f"before the implementer lane exists) or --implementer-vendor {'|'.join(VENDORS)} (a "
                        "coordinator's direct fix: its own vendor)")
    kind, model = implementer_route(lane)
    found = vendor(kind, model)
    if found is None:
        raise LaneError(f"--implementer {lane}: cannot tell the vendor of its route {kind}"
                        f"{' / ' + model if model else ''}; pass --implementer-vendor instead")
    return Vendors(found, f"lane {lane}: {kind}{' / ' + model if model else ''}", approved)


def pick_candidate(args: argparse.Namespace, role: str, candidates: tuple[Route, ...], path: Path,
                   routes: dict[str, Route | tuple[Route, ...]] | None = None) -> tuple[Route, Vendors, str | None]:
    """The first candidate of another vendor than the implementer's, or with --same-vendor-approved and none of
    another vendor the first one; its fallback dropped when it is the implementer's vendor without that approval.
    (route, vendors, why its fallback was dropped)"""
    if args.kind is not None or args.model is not None:
        raise LaneError(f"--role {role} picks its candidate by vendor: drop --kind and --model (or start without "
                        "--role, with explicit --kind/--model, and record both vendors in the PR yourself)")
    vendors = implementer_vendor(args, role, routes, path)
    others = [route for route in candidates if route.vendor() != vendors.implementer]
    if others:
        route = others[0]
    elif vendors.approved:
        route = candidates[0]
    else:
        raise LaneError(f"every [[roles.{role}]] candidate in {path} is of the implementer's vendor "
                        f"{vendors.implementer} ({vendors.source}): add a candidate of another vendor, or pass "
                        "--same-vendor-approved once the owner approved a same-vendor test author (record it in "
                        "the PR)")
    dropped = None
    fallback = route.fallback
    if fallback is not None and fallback.vendor() == vendors.implementer and not vendors.approved:
        dropped = (f"its fallback {fallback.shown()} is of the implementer's vendor {vendors.implementer} "
                   "(--same-vendor-approved allows it)")
        route = Route(route.role, route.kind, route.model, route.effort)
    return route, vendors, dropped


def plan(args: argparse.Namespace, path: Path | None = None) -> RoutePlan | None:
    """args.role's plan, explicit flags applied to the primary; None without --role. Never changes args and
    prints nothing: `start` takes a route from it (take()). Refuses a missing table or entry, a --kind other
    than the role's, and --fallback where it cannot apply."""
    role = getattr(args, "role", None)
    forced, forbidden = bool(getattr(args, "fallback", False)), bool(getattr(args, "no_fallback", False))
    resume = getattr(args, "resume", None)
    # --same-vendor-approved also goes with --wt-branch: an implementer of the branch's test-author vendor
    # (starting.same_vendor_branch).
    approved_alone = getattr(args, "same_vendor_approved", False) is True and not text_flag(args, "wt_branch")
    if role not in CANDIDATE_ROLES and (text_flag(args, "implementer") or text_flag(args, "implementer_vendor")
                                        or approved_alone):
        raise LaneError(f"{', '.join(CANDIDATE_FLAGS)} need --role {'|'.join(CANDIDATE_ROLES)} "
                        "(--same-vendor-approved also goes with --wt-branch)")
    if role not in CANDIDATE_ROLES and text_flag(args, "implementer_role"):
        raise LaneError(f"--implementer-role needs --role {'|'.join(CANDIDATE_ROLES)}")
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
    entry = routes.get(role)
    if entry is None and role in EXPLICIT_ROLES:
        return explicit_plan(args, role, path, forced, forbidden, resume)
    if entry is None:
        raise LaneError(f"{path} has no [roles.{role}]: add it or pass --kind/--model/--effort (never another role's "
                        "route instead)")
    vendors, dropped = None, None
    if isinstance(entry, tuple):
        route, vendors, dropped = pick_candidate(args, role, entry, path, routes)
    else:
        route = entry
    if args.kind is not None and args.kind != route.kind:
        raise LaneError(f"--kind {args.kind} differs from role {role}'s kind {route.kind} in {path}: its model and "
                        "effort belong to that kind; drop --role and pass --kind/--model/--effort instead")
    explicit = tuple(name for name in ("model", "effort") if getattr(args, name) is not None)
    if forced:
        if route.fallback is None:
            raise LaneError(f"--fallback: {path} declares no [roles.{role}.fallback]"
                            + (f" for the candidate {route.shown()}" if vendors else "")
                            + (f" usable here: {dropped}" if dropped else ""))
        if explicit or args.kind is not None:
            raise LaneError("--fallback takes the declared fallback route as it is: drop --kind, --model and --effort")
    primary = Route(role, route.kind, args.model if args.model is not None else route.model,
                    args.effort if args.effort is not None else route.effort)
    off = (dropped if dropped else "none declared" if route.fallback is None else "--no-fallback" if forbidden
           else "--resume keeps its harness" if resume is not None
           else f"explicit --{', --'.join(explicit)} pin the primary" if explicit else None)
    mode = "forced" if forced else "off" if off else "auto"
    return RoutePlan(role, primary, route.fallback, explicit, path, mode, off, vendors)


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
    return RoutePlan(role, primary, None, FIELDS, path, "off", off, None, routed=False)


def take(args: argparse.Namespace, route: Route) -> None:
    """Start on `route`: its kind, model and effort become the start's."""
    args.kind, args.model, args.effort = route.kind, route.model, route.effort

