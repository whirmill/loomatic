"""`lane start --role`: a role's harness, model and effort from the machine's routing table.

The table is ${XDG_CONFIG_HOME:-~/.config}/mux/routing.toml (machine-local; tools/mux/routing.example.toml in
the Loomatic repository documents it): one [roles.<role>] table per role with `kind` and optionally `model` and
`effort`, and at most one [roles.<role>.fallback] with the same three keys (one level: no fallback of a
fallback, no list, no alternative). The fallback is the user's declared second route: `start` takes it only
when the primary's login check fails or an unexpired quota marker names the primary (quota.py), or with
--fallback, and always says so. It is never identical to the primary, and a Pi fallback names one of
PI_SUBSCRIPTIONS as its provider.
Explicit --model and --effort win over the table and pin the primary (no automatic switch); an explicit
--kind must be the role's own. A role missing from the table is refused, except an EXPLICIT_ROLES one
(coordinator: the role is the record's grant, not a harness), which then starts on explicit --kind, --model and
--effort, all three, with no fallback (explicit_plan).

The same table's [billing] table holds the billing settings (Billing, issue #160): `metered` ("deny", the
default; "listed", only the [[billing.listed]] role/provider/model routes; "allow"), `max_effort` (default
"high") and the listed routes. check_billing() is the one validator every attempted route of a start passes at
the login boundary (starting.login_check): the role's route, explicit flags, a resume and a declared fallback.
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
BILLING = "billing"
# Effort levels, lowest first, as the harnesses name them (Pi --thinking off..xhigh, Codex none..xhigh, Claude
# low..max); an effort outside them is refused, so a typo cannot slip past max_effort.
EFFORT_RANK = {"off": 0, "none": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5, "max": 6}
METERED_MODES = ("deny", "listed", "allow")
DEFAULT_METERED = "deny"
DEFAULT_MAX_EFFORT = "high"
# The efforts the default max_effort refuses.
REFUSED_EFFORTS = tuple(level for level, rank in EFFORT_RANK.items() if rank > EFFORT_RANK[DEFAULT_MAX_EFFORT])
LISTED_KEYS = ("role", "provider", "model")
# The only Pi providers a fallback may name: subscriptions (docs/pi-harness.md). Every other provider, a pay-per-use
# API (OpenRouter, Anthropic, OpenAI, Google's Gemini API, Bedrock, ...) or one of models.json, is refused.
PI_SUBSCRIPTIONS = ("google-ai-ultra", "openai-codex")
EXAMPLE = "tools/mux/routing.example.toml"
# Roles whose grant is the role itself, not a harness: without [roles.<role>] in the table they start on the
# explicit --kind, --model and --effort (issue #128); every other role refuses a missing route.
EXPLICIT_ROLES = ("coordinator",)


@dataclass(frozen=True)
class Listed:
    """One [[billing.listed]] route: a metered Pi provider and model approved for one role."""
    role: str
    provider: str
    model: str


@dataclass(frozen=True)
class Billing:
    """The table's [billing] settings; the defaults without a table or a [billing] table."""
    metered: str = DEFAULT_METERED
    max_effort: str = DEFAULT_MAX_EFFORT
    listed: tuple[Listed, ...] = ()
    path: Path | None = None  # the table they come from, None: the defaults (no table)

    def source(self) -> str:
        return f"[billing] in {self.path}" if self.path else "the default billing settings (no routing table)"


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


def effort_rank(effort: str) -> int | None:
    return EFFORT_RANK.get(effort.strip().lower())


def checked_route(where: str, role: str, entry: dict, keys: tuple[str, ...],
                  max_effort: str = DEFAULT_MAX_EFFORT) -> Route:
    """One route's keys and values, each checked as a route (a primary or its fallback); an effort above the
    table's max_effort is refused."""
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
    if effort is not None:
        rank = effort_rank(effort)
        if rank is None:
            raise LaneError(f"{where}: unknown effort {effort} (known: {', '.join(EFFORT_RANK)})")
        if rank > EFFORT_RANK[max_effort]:
            raise LaneError(f"{where}: effort {effort} is refused: above max_effort {max_effort} ([billing] in the "
                            "table; raising it there is the user's decision)")
    return Route(role, kind, model, effort)


def checked_fallback(where: str, primary: Route, entry: object, max_effort: str = DEFAULT_MAX_EFFORT) -> Route:
    """[roles.<role>.fallback]: a route like the primary, one level only, never the primary itself; a Pi one
    names a subscription provider (PI_SUBSCRIPTIONS) as `<provider>/<model>`, never a provider billed per use."""
    if not isinstance(entry, dict):
        raise LaneError(f"{where} must be a table, [roles.<role>.fallback] (one route, never a list)")
    route = checked_route(where, primary.role, entry, FIELDS, max_effort)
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


def checked_entry(where: str, role: str, entry: object, max_effort: str = DEFAULT_MAX_EFFORT) -> Route:
    """One [roles.<role>] table: its route, with its fallback when declared."""
    if not isinstance(entry, dict):
        raise LaneError(f"{where} must be a table")
    route = checked_route(where, role, entry, (*FIELDS, FALLBACK), max_effort)
    if FALLBACK in entry:
        fallback = checked_fallback(f"{where[:-1]}.fallback]", route, entry[FALLBACK], max_effort)
        route = Route(role, route.kind, route.model, route.effort, fallback)
    return route


def checked_billing(path: Path, entry: object) -> Billing:
    """[billing]: `metered` (METERED_MODES), `max_effort` (EFFORT_RANK) and [[billing.listed]] routes, each a
    role, a Pi provider and a model; any other key or value refuses the table."""
    where = f"{path}: [billing]"
    if not isinstance(entry, dict):
        raise LaneError(f"{where} must be a table")
    unknown = sorted(set(entry) - {"metered", "max_effort", "listed"})
    if unknown:
        raise LaneError(f"{where}: unknown key(s) {', '.join(unknown)} (known: metered, max_effort, listed)")
    metered = entry.get("metered", DEFAULT_METERED)
    if metered not in METERED_MODES:
        raise LaneError(f"{where}: metered must be one of {', '.join(METERED_MODES)}, not {metered!r}")
    max_effort = entry.get("max_effort", DEFAULT_MAX_EFFORT)
    if not isinstance(max_effort, str) or effort_rank(max_effort) is None:
        raise LaneError(f"{where}: max_effort must be one of {', '.join(EFFORT_RANK)}, not {max_effort!r}")
    listed = entry.get("listed", [])
    if not isinstance(listed, list):
        raise LaneError(f"{where}: listed must be an array of tables, [[billing.listed]]")
    routes = []
    for item in listed:
        if not isinstance(item, dict) or sorted(item) != sorted(LISTED_KEYS) or any(
                not isinstance(item[key], str) or not item[key].strip() or any(c.isspace() for c in item[key])
                for key in LISTED_KEYS):
            raise LaneError(f"{where}: each [[billing.listed]] has exactly role, provider and model, non-empty "
                            "strings without spaces")
        if item["role"] not in ROLES:
            raise LaneError(f"{where}: listed role {item['role']} is unknown (known: {', '.join(ROLES)})")
        routes.append(Listed(item["role"], item["provider"], item["model"]))
    return Billing(metered, max_effort.strip().lower(), tuple(routes), path)


def read_table(path: Path) -> tuple[dict[str, Route], Billing]:
    """Every route of the table and its billing settings, each checked: a bad entry anywhere refuses the table, so
    a typo cannot hide. A retired role (RETIRED_ROLES) is refused like an unknown one, naming its retirement."""
    if not path.is_file():
        raise LaneError(f"--role needs a routing table and {path} does not exist: copy {EXAMPLE} from the Loomatic "
                        "repository there and set your routes, or pass --kind/--model/--effort")
    try:
        data = tomllib.loads(path.read_text())
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError) as error:
        raise LaneError(f"{path}: unreadable routing table ({error})") from None
    extra = sorted(set(data) - {"roles", BILLING})
    if extra:
        raise LaneError(f"{path}: unknown top-level key(s) {', '.join(extra)}; routes go in [roles.<role>], the "
                        "billing settings in [billing]")
    billing = checked_billing(path, data.get(BILLING, {}))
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
        routes[role] = checked_entry(where, role, entry, billing.max_effort)
    return routes, billing


def load_table(path: Path) -> dict[str, Route]:
    """Every route of the table, each checked (read_table)."""
    return read_table(path)[0]


def load_billing(path: Path) -> Billing:
    """The billing settings of the table at path, the whole table checked; the defaults when there is no table."""
    return read_table(path)[1] if path.is_file() else Billing()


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



@dataclass(frozen=True)
class PiRoute:
    provider: str
    model: str  # without the thinking suffix
    thinking: str | None  # Pi's `<provider>/<model>:<thinking>` suffix, an EFFORT_RANK level


def pi_route(model: str | None) -> PiRoute | None:
    """A Pi --model as provider, model and thinking suffix; None when it names no provider (ambiguous: Pi would
    pick one from its own settings, so its billing cannot be checked)."""
    if not model or any(char.isspace() for char in model):
        return None
    provider, slash, name = model.partition("/")
    if not slash or not provider or not name:
        return None
    base, colon, suffix = name.rpartition(":")
    if colon and base and effort_rank(suffix) is not None:  # a colon in a model ID (`...:free`) is no thinking level
        return PiRoute(provider, base, suffix.lower())
    return PiRoute(provider, name, None)


def metered(kind: str, pi: PiRoute | None) -> bool:
    """A Pi provider outside PI_SUBSCRIPTIONS is billed per use, an aggregator (OpenRouter and the like) always; a
    claude, codex or agy route runs on its CLI's subscription login (the installer's billing settings)."""
    return kind == "pi" and (pi is None or pi.provider.lower() not in PI_SUBSCRIPTIONS)


def check_billing(args: argparse.Namespace, billing: Billing | None = None) -> str | None:
    """The one billing validator, run once per attempted route (args.kind, args.model, args.effort as start took
    them) before its login check, so a refused start creates nothing and never reaches a remote login.
    Refused: a Pi route without <provider>/<model> (ambiguous; a resumed one is unresolvable), an effort or Pi
    thinking suffix above max_effort or unknown, a metered route under `metered = "deny"`, one not listed for this
    role under "listed" (an explicit --model/--effort, a resume or a start without --role never is), and any
    metered route with --machine (remote forwarding comes later: start it on this machine). Returns the line to
    print for an allowed metered route, else None."""
    plan = getattr(args, "route_plan", None)
    if billing is None:
        billing = load_billing(plan.path if plan is not None else table_path())
    kind, model, effort = args.kind, args.model, args.effort
    resume = getattr(args, "resume", None)
    shown = " / ".join(value for value in (kind, model, effort) if value)
    pi = pi_route(model) if kind == "pi" else None
    if kind == "pi" and pi is None:
        if resume is not None:
            raise LaneError("--resume on pi needs --model <provider>/<model> (the provider and model the session ran "
                            "on): an unresolvable resumed route is refused, its billing cannot be checked")
        raise LaneError(f"pi route {shown}: --model must be <provider>/<model> (no space), so its billing can be "
                        "checked: Pi's own default provider is refused as ambiguous")
    for what, level in (("effort", effort), ("pi thinking suffix", pi.thinking if pi else None)):
        if level is None:
            continue
        rank = effort_rank(level)
        if rank is None:
            raise LaneError(f"route {shown}: unknown {what} {level} (known: {', '.join(EFFORT_RANK)})")
        if rank > EFFORT_RANK[billing.max_effort]:
            raise LaneError(f"route {shown}: {what} {level} is above max_effort {billing.max_effort} "
                            f"({billing.source()}): raising it there is the user's decision")
    if not metered(kind, pi):
        return None
    assert pi is not None
    what = f"metered route pi {pi.provider}/{pi.model} (provider {pi.provider} is no subscription: billed per use)"
    if billing.metered == "deny":
        raise LaneError(f"{what} is refused: metered = \"deny\" ({billing.source()})")
    if billing.metered == "listed":
        role = getattr(args, "role", None)
        explicit = () if plan is None else plan.explicit if plan.routed else FIELDS
        why = ("it was started without --role" if plan is None
               else f"role {role} has no table route (explicit --kind, --model, --effort)" if not plan.routed
               else "--resume is never a listed route" if resume is not None
               else f"explicit --{', --'.join(explicit)} override the role's route" if explicit
               else None)
        listed = Listed(role or "", pi.provider, pi.model) in billing.listed
        if why is None and not listed:
            why = f"no [[billing.listed]] has role {role}, provider {pi.provider}, model {pi.model}"
        if why is not None:
            raise LaneError(f"{what} is refused: metered = \"listed\" and {why} ({billing.source()})")
    if getattr(args, "machine", None):
        raise LaneError(f"{what} is refused with --machine {args.machine}: a metered route starts only on this "
                        "machine for now (its routing table and keys are here): drop --machine")
    return f"billing: {what} allowed (metered = \"{billing.metered}\", {billing.source()})"
