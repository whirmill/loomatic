"""`lane start --role`: a role's harness, model and effort from the machine's routing table.

The table is ${XDG_CONFIG_HOME:-~/.config}/mux/routing.toml (machine-local; tools/mux/routing.example.toml in
the Loomatic repository documents it). A role holds an ordered route chain, [[roles.<role>.routes]] (issue #221):
entry 1 is its primary, the others the fallbacks the user declared, at most MAX_CHAIN entries, never two
identical, each a route of `kind` and optionally `model` and `effort`. A single [roles.<role>] table with those
keys is the chain of one route (sugar). The former [roles.<role>] with one [roles.<role>.fallback] is read for one
release as a chain of two, with a deprecation warning; a table mixing both shapes is refused. `start` walks the
chain (starting.routed_check): it skips an entry an unexpired quota marker names (quota.py), whose login check
answers "logged out" or whose harness came up on its quota error before any prompt (that start rolled back), stops
on any other error (a billing refusal among them), and always says which it took; `lane reroute` walks it from the
entry after a failed lane's (RoutePlan.first, rerouting.py).
A fallback entry (2 and later) on a metered route must be in [[billing.listed]] for its role, whatever `metered`
says: the listing is the user's consent to that route being taken automatically; an unlisted one refuses the table.
Explicit --model and --effort win over the table and pin entry 1 (no walk); so do --no-fallback and --resume;
--route N starts entry N as it is; an explicit --kind must be the role's own. A role missing from the table is
refused, except an EXPLICIT_ROLES one (coordinator: the role is the record's grant, not a harness), which then
starts on explicit --kind, --model and --effort, all three, with no chain (explicit_plan).

The same table's [billing] table holds the billing settings (Billing, issue #160): `metered` ("deny", the
default; "listed", only the [[billing.listed]] role/provider/model routes; "allow"), `max_effort` (default
"high") and the listed routes. check_billing() is the one validator every attempted route of a start passes at
the login boundary (starting.login_check): each chain entry the walk reaches, explicit flags and a resume.
"""
from __future__ import annotations

import argparse
import os
import sys
import tomllib
from dataclasses import dataclass
from pathlib import Path

from .config import ACCESS, RETIRED_ROLES, ROLES
from .errors import LaneError

FIELDS = ("kind", "model", "effort")
FALLBACK = "fallback"  # the deprecated single fallback, [roles.<role>.fallback] (read for one release)
ROUTES = "routes"  # the route chain, [[roles.<role>.routes]]
MAX_CHAIN = 6  # a primary and up to five declared fallbacks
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
# Pi's subscription providers (docs/pi-harness.md). Every other provider, a pay-per-use API (OpenRouter, Anthropic,
# OpenAI, Google's Gemini API, Bedrock, ...) or one of models.json, is metered (metered()).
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

    def same(self, other: Route) -> bool:
        return (self.kind, self.model, self.effort) == (other.kind, other.model, other.effort)

    def shown(self) -> str:
        return " / ".join(value for value in (self.kind, self.model, self.effort) if value)

    def fields(self) -> dict[str, str]:
        return {key: value for key, value in (("kind", self.kind), ("model", self.model), ("effort", self.effort))
                if value}


@dataclass(frozen=True)
class RoutePlan:
    """What --role resolved to, before anything is checked: the role's chain with the explicit flags applied to
    entry 1, which flags were explicit and how start may walk it."""
    role: str
    routes: tuple[Route, ...]  # the chain, entry 1 first (never empty)
    explicit: tuple[str, ...]
    path: Path
    mode: str  # "auto" (walk the chain), "pinned" (--route N) or "off" (entry 1 only)
    off_reason: str | None = None  # why it does not walk: --no-fallback, --resume, explicit flags, none declared
    routed: bool = True  # False: no [roles.<role>] in path, the harness is the explicit flags' (EXPLICIT_ROLES)
    pinned: int = 0  # the entry (0-based) --route N or an off plan starts
    first: int = 0  # the entry (0-based) an auto plan's walk starts from (`lane reroute`: after the failed one)
    first_whys: tuple[str, ...] = ()  # the skip recorded for each entry before `first`, in order

    @property
    def primary(self) -> Route:
        return self.routes[0]

    def line(self, index: int) -> str:
        """The route line `start` prints once, for the entry (0-based) it took."""
        route = self.routes[index]
        if not self.routed:
            return (f"role {self.role}: {route.shown()} (explicit --kind, --model, --effort; no [roles.{self.role}] "
                    f"route in {self.path})")
        pinned = f"; explicit --{', --'.join(self.explicit)}" if self.explicit and index == 0 else ""
        which = f" route {index + 1}/{len(self.routes)}" if index else ""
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
    """One route's keys and values, each checked as a route (any entry of a chain); an effort above the table's
    max_effort is refused."""
    unknown = sorted(set(entry) - set(keys))
    if unknown:
        raise LaneError(f"{where}: unknown key(s) {', '.join(unknown)}; a route has kind, model and effort, a "
                        "role's fallbacks are further entries of its chain, [[roles.<role>.routes]], never an "
                        "alternative or a nested route")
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
    """The deprecated [roles.<role>.fallback]: one route table (never a list), read as the chain's entry 2."""
    if not isinstance(entry, dict):
        raise LaneError(f"{where} must be a table, [roles.<role>.fallback] (one route, never a list; a chain is "
                        "[[roles.<role>.routes]])")
    return checked_route(where, primary.role, entry, FIELDS, max_effort)


# The (path, role) pairs whose deprecated shape was already warned about in this process.
WARNED: set[tuple[str, str]] = set()


def deprecated(where: str, path: Path, role: str) -> None:
    """Warn once per process that [roles.<role>.fallback] is read as a chain of two for this release only."""
    if (str(path), role) in WARNED:
        return
    WARNED.add((str(path), role))
    print(f"warning: {where}: [roles.{role}.fallback] is deprecated and read as a chain of two routes for this "
          f"release only: move both routes to [[roles.{role}.routes]] (the primary first; {EXAMPLE})",
          file=sys.stderr, flush=True)


def checked_entry(where: str, role: str, entry: object, max_effort: str = DEFAULT_MAX_EFFORT) -> tuple[Route, ...]:
    """One role's chain: [[roles.<role>.routes]], 1..MAX_CHAIN routes, never two identical; else the single route
    of [roles.<role>] (sugar), with the deprecated [roles.<role>.fallback] as its entry 2 (read_table warns about
    it once the whole chain passed). Both shapes in one role are refused."""
    if not isinstance(entry, dict):
        raise LaneError(f"{where} must be a table")
    if ROUTES in entry:
        mixed = sorted(set(entry) - {ROUTES})
        if mixed:
            raise LaneError(f"{where}: mixes [[roles.{role}.routes]] with {', '.join(mixed)}: a role is either one "
                            f"route (kind, model, effort) or a chain, [[roles.{role}.routes]], never both")
        items = entry[ROUTES]
        if not isinstance(items, list) or not items or not all(isinstance(item, dict) for item in items):
            raise LaneError(f"{where}: routes must be a non-empty array of route tables, [[roles.{role}.routes]]")
        if len(items) > MAX_CHAIN:
            raise LaneError(f"{where}: {len(items)} routes: a chain has at most {MAX_CHAIN}")
        chain: list[Route] = []
        for number, item in enumerate(items, 1):
            route = checked_route(f"{where[:-1]}.routes] entry {number}", role, item, FIELDS, max_effort)
            for earlier, other in enumerate(chain, 1):
                if route.same(other):
                    raise LaneError(f"{where[:-1]}.routes] entry {number} is identical to entry {earlier}: each "
                                    "entry of a chain is another route")
            chain.append(route)
        return tuple(chain)
    route = checked_route(where, role, entry, (*FIELDS, FALLBACK), max_effort)
    if FALLBACK not in entry:
        return (route,)
    fallback = checked_fallback(f"{where[:-1]}.fallback]", route, entry[FALLBACK], max_effort)
    if fallback.same(route):
        raise LaneError(f"{where[:-1]}.fallback] is identical to the role's own route: a fallback is another route")
    return (route, fallback)


def checked_fallbacks(where: str, role: str, chain: tuple[Route, ...], billing: Billing,
                      legacy: bool = False) -> None:
    """A chain's fallback entries (2 and later), which a start may take by itself: a Pi one names
    <provider>/<model> (no space), so its billing can be checked; a metered one is in [[billing.listed]] for this
    role, whatever `metered` says (the listing is the user's consent; `metered = "deny"` still refuses it when a
    start reaches it). `where` is the role's section; a legacy chain's entry 2 is named [roles.<role>.fallback]."""
    for number, route in enumerate(chain[1:], 2):
        if route.kind != "pi":
            continue
        model = route.model or ""
        pi = pi_route(model)
        at = f"{where[:-1]}.fallback]" if legacy else f"{where[:-1]}.routes] entry {number}"
        if pi is None:
            raise LaneError(f"{at}: a pi fallback is <provider>/<model> (no space), so its billing "
                            f"can be checked: {model!r}")
        if metered(route.kind, pi) and Listed(role, pi.provider, pi.model) not in billing.listed:
            raise LaneError(f"{at}: metered route pi {pi.provider}/{pi.model} (provider "
                            f"{pi.provider} is no subscription: billed per use) is a fallback a start would take by "
                            f"itself, so it needs a [[billing.listed]] with role {role}, provider {pi.provider}, "
                            f"model {pi.model} (the listing is your consent; {billing.source()})")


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


def read_table(path: Path) -> tuple[dict[str, tuple[Route, ...]], Billing]:
    """Every role's chain in the table and its billing settings, each checked: a bad entry anywhere refuses the
    table, so a typo cannot hide. A retired role (RETIRED_ROLES) is refused like an unknown one, naming its
    retirement; an unlisted metered fallback entry refuses it too (checked_fallbacks)."""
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
    chains = {}
    for role, entry in roles.items():
        where = f"{path}: [roles.{role}]"
        if role in RETIRED_ROLES:
            raise LaneError(f"{where}: role {role} is retired ({RETIRED_ROLES[role]}): remove the section, and start "
                            f"such a lane with another role or explicit --kind/--model/--effort (known: "
                            f"{', '.join(ROLES)})")
        if role not in ROLES:
            raise LaneError(f"{where}: unknown role (known: {', '.join(ROLES)})")
        chains[role] = checked_entry(where, role, entry, billing.max_effort)
        legacy = isinstance(entry, dict) and ROUTES not in entry and FALLBACK in entry
        checked_fallbacks(where, role, chains[role], billing, legacy)
        if legacy:  # warned only about a table that loads: a refused one names its error alone
            deprecated(where, path, role)
    return chains, billing


def load_table(path: Path) -> dict[str, tuple[Route, ...]]:
    """Every role's chain in the table, each checked (read_table)."""
    return read_table(path)[0]


def load_billing(path: Path) -> Billing:
    """The billing settings of the table at path, the whole table checked; the defaults when there is no table."""
    return read_table(path)[1] if path.is_file() else Billing()


def text_flag(args: argparse.Namespace, name: str) -> str | None:
    value = getattr(args, name, None)
    return value if isinstance(value, str) else None


def plan(args: argparse.Namespace, path: Path | None = None) -> RoutePlan | None:
    """args.role's plan, explicit flags applied to entry 1; None without --role. Never changes args and prints
    nothing: `start` takes a route from it (take()). Refuses a missing table or entry, a --kind other than the
    role's, the retired --fallback, and --route or --no-fallback where they cannot apply."""
    role = getattr(args, "role", None)
    if getattr(args, "fallback", False) is True:
        raise LaneError("--fallback is retired (#221): `start --role` walks the role's route chain by itself, and "
                        "--route N starts its entry N as it is (--route 2: the former declared fallback)")
    number = getattr(args, "route", None)
    number = number if isinstance(number, int) and not isinstance(number, bool) else None
    forbidden = getattr(args, "no_fallback", False) is True
    resume = getattr(args, "resume", None)
    if role is None:
        if number is not None or forbidden:
            raise LaneError("--route and --no-fallback need --role (the chain is the role's, in its table)")
        return None
    if number is not None and forbidden:
        raise LaneError("--route and --no-fallback exclude each other")
    if resume is not None and (number is not None or forbidden):
        raise LaneError("--route and --no-fallback are refused with --resume: a resumed session keeps its own "
                        "harness (pass the --kind/--model it ran on)")
    path = path or table_path()
    # An EXPLICIT_ROLES role needs no table at all: without one it starts on the explicit flags (explicit_plan).
    chains = {} if role in EXPLICIT_ROLES and not path.is_file() else load_table(path)
    chain = chains.get(role)
    if chain is None and role in EXPLICIT_ROLES:
        return explicit_plan(args, role, path, number, forbidden, resume)
    if chain is None:
        raise LaneError(f"{path} has no [roles.{role}]: add it or pass --kind/--model/--effort (never another role's "
                        "route instead)")
    explicit = tuple(name for name in ("model", "effort") if getattr(args, name) is not None)
    if number is not None:
        if explicit or args.kind is not None:
            raise LaneError(f"--route {number} takes entry {number} of the chain as it is: drop --kind, --model and "
                            "--effort")
        if not 1 <= number <= len(chain):
            raise LaneError(f"--route {number}: role {role}'s chain in {path} has {len(chain)} route(s) (1.."
                            f"{len(chain)})")
        return RoutePlan(role, chain, (), path, "pinned", f"--route {number}", pinned=number - 1)
    first = chain[0]
    if args.kind is not None and args.kind != first.kind:
        raise LaneError(f"--kind {args.kind} differs from role {role}'s kind {first.kind} in {path}: its model and "
                        "effort belong to that kind; drop --role and pass --kind/--model/--effort instead")
    primary = Route(role, first.kind, args.model if args.model is not None else first.model,
                    args.effort if args.effort is not None else first.effort)
    off = ("none declared" if len(chain) == 1 else "--no-fallback" if forbidden
           else "--resume keeps its harness" if resume is not None
           else f"explicit --{', --'.join(explicit)} pin route 1" if explicit else None)
    walk_from = getattr(args, "walk_from", None)  # `lane reroute` (rerouting.py): the entry after the failed one
    if isinstance(walk_from, int) and not isinstance(walk_from, bool) and walk_from > 0:
        if off or walk_from >= len(chain):
            raise LaneError(f"role {role}'s chain in {path} has no route after route {walk_from}/{len(chain)}: "
                            "nothing to walk on to (--route N starts a given entry)")
        # Each entry before it: why the failed start skipped it (walk_earlier), then the failed one (walk_why).
        earlier = [str(why) for why in getattr(args, "walk_earlier", None) or []][:walk_from - 1]
        earlier += [f"not taken before route {walk_from}"] * (walk_from - 1 - len(earlier))
        failed = str(getattr(args, "walk_why", None) or f"lane reroute after route {walk_from}")
        return RoutePlan(role, (primary, *chain[1:]), explicit, path, "auto", None, first=walk_from,
                         first_whys=(*earlier, failed))
    return RoutePlan(role, (primary, *chain[1:]), explicit, path, "off" if off else "auto", off)


def explicit_plan(args: argparse.Namespace, role: str, path: Path, number: int | None, forbidden: bool,
                  resume: str | None) -> RoutePlan:
    """An EXPLICIT_ROLES role without [roles.<role>] in `path`: the role is a capability (its record's grant), the
    harness the caller's --kind, --model and --effort, all three; no chain. Refused without them, naming both
    ways: an empty or whitespace-only flag counts as missing, never a silent harness default."""
    missing = [f"--{name}" for name in FIELDS if not (text_flag(args, name) or "").strip()]
    lacks = f"{path} has no [roles.{role}]" if path.is_file() else f"{path} does not exist (no [roles.{role}])"
    if missing:
        raise LaneError(f"{lacks} and {', '.join(missing)} {'was' if len(missing) == 1 else 'were'} "
                        f"not passed (or blank): add [roles.{role}] to it, or pass --kind, --model and --effort with "
                        f"--role {role} (never another role's route instead)")
    if number is not None:
        raise LaneError(f"--route {number}: {lacks}, so no route chain is declared: drop --route")
    off = ("--no-fallback" if forbidden else "--resume keeps its harness" if resume is not None
           else f"no [roles.{role}]: explicit --kind, --model, --effort")
    primary = Route(role, args.kind, args.model, args.effort)
    return RoutePlan(role, (primary,), FIELDS, path, "off", off, routed=False)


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
    role under "listed" (an explicit --model/--effort, a resume or a start without --role never is). It runs where the
    lane runs: a start forwarded here (`--machine` there) is checked against this machine's settings, with the role
    label and route the coordinator resolved (args.billing_plan: its table path here, whether the role had a table
    route and which flags were explicit). Returns the line to print for an allowed metered route, else None."""
    plan = getattr(args, "route_plan", None) or getattr(args, "billing_plan", None)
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
    return f"billing: {what} allowed (metered = \"{billing.metered}\", {billing.source()})"


def verdict(role: str, route: Route, billing: Billing, path: Path) -> dict:
    """`lane route`'s billing verdict of one chain entry, as check_billing would give it at a start by that role
    from the table (no flags): {"metered", "verdict" ("subscription", "allowed" or "refused"), "detail"}."""
    args = argparse.Namespace(kind=route.kind, model=route.model, effort=route.effort, role=role, resume=None,
                              route_plan=argparse.Namespace(path=path, explicit=(), routed=True))
    pi = pi_route(route.model) if route.kind == "pi" else None
    try:
        line = check_billing(args, billing)
    except LaneError as error:
        return {"metered": metered(route.kind, pi), "verdict": "refused", "detail": str(error)}
    return {"metered": line is not None, "verdict": "allowed" if line else "subscription", "detail": line}


def survey(role: str, chain: tuple[Route, ...], billing: Billing, path: Path) -> dict:
    """One role's chain as `lane route` shows it: each entry's billing verdict, active quota marker and whether a
    start now could take it, and the entry `start --role` would take now (login not checked: that needs the
    harness) or why it would stop."""
    from . import quota
    rows, take_now, stops = [], None, None
    walk = len(chain) > 1
    for index, route in enumerate(chain):
        marker = quota.active(route.kind, route.model)
        bill = verdict(role, route, billing, path)
        if marker and walk:
            why = f"skipped: quota marker until {quota.until_text(marker['until'])}"
        elif bill["verdict"] == "refused":
            why = "stops the start: billing refused"
        elif marker:
            why = "marked, but the role's only route: a start takes it anyway, with a warning"
        else:
            why = "eligible"
        rows.append({"index": index + 1, **route.fields(), "billing": bill,
                     "marker": None if marker is None else {key: marker.get(key) for key in (
                         "key", "until", "source", "origin", "cls", "how") if key in marker},
                     "eligible": why == "eligible" or why.startswith("marked"), "why": why})
        if take_now is None and stops is None and not (marker and walk):
            if bill["verdict"] == "refused":
                stops = f"entry {index + 1} is refused by billing: {bill['detail']}"
            else:
                take_now = index + 1
    if take_now is None and stops is None:
        stops = "every entry is skipped by a quota marker"
    return {"role": role, "path": str(path), "metered": billing.metered, "routes": rows, "next": take_now,
            "stops": stops}


def route_main(args: argparse.Namespace) -> int:
    """`lane route [role] [--json]`: read-only; each role's chain in this machine's table (or the one named), each
    entry's billing verdict, active quota marker and eligibility, and the entry a start would take now."""
    import json
    path = table_path()
    if not path.is_file():  # read_table's own error is about --role
        raise LaneError(f"no routing table on this machine to show: {path} does not exist: copy "
                        f"{EXAMPLE} from the Loomatic repository there and set your routes (with none, every lane "
                        "starts on explicit --kind, --model and --effort)")
    chains, billing = read_table(path)
    roles = [args.role] if args.role else [role for role in ROLES if role in chains]
    if args.role and args.role not in chains:
        if args.role in EXPLICIT_ROLES:
            raise LaneError(f"{path} has no [roles.{args.role}]: role {args.role} starts on explicit --kind, --model "
                            "and --effort, with no chain")
        raise LaneError(f"{path} has no [roles.{args.role}]")
    views = [survey(role, chains[role], billing, path) for role in roles]
    if args.json:
        print(json.dumps(views, indent=2))
        return 0
    if not views:
        print(f"no roles in {path}")
    for view in views:
        print(f"role {view['role']} ({view['path']}; metered = \"{view['metered']}\"):")
        for row in view["routes"]:
            shown = " / ".join(str(row[key]) for key in FIELDS if row.get(key))
            bill = row["billing"]
            billed = ("subscription" if bill["verdict"] == "subscription"
                      else "metered, allowed" if bill["verdict"] == "allowed"
                      else f"{'metered, ' if bill['metered'] else ''}refused: {bill['detail']}")
            mark = " <- next" if row["index"] == view["next"] else ""
            print(f"  {row['index']}. {shown}  [{billed}]  {row['why']}{mark}")
        print(f"  a start --role {view['role']} now takes entry {view['next']} (its login checked then)"
              if view["next"] else f"  a start --role {view['role']} now stops: {view['stops']}")
    return 0
