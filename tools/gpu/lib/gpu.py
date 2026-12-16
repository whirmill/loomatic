#!/usr/bin/env python3
"""The GPU provider interface (the generic layer, tools/gpu/lib): Colab, Vast and Azure behind one Pi command.

usage: gpu.py describe                          JSON: the installed providers, each with its Pi job spec and commands
       gpu.py plan PROVIDER [--cwd DIR] [SUB [ARG...]]
                                                JSON: the one action `/gpu PROVIDER SUB ARG...` runs; exit 2 with the
                                                usage (stderr) when the arguments are refused
       gpu.py complete PREFIX                   the completions of `/gpu PREFIX`, one per line

Every provider has the same lifecycle, each step its launcher's (colab-llm, vast-llm, azure-llm): provision (Colab
start/up, Vast and Azure up), wait until ready within a deadline (prepare, the launcher's polls), the endpoint (a
localhost tunnel), the models in Pi (pi-sync, the installer's merge), and release (Colab stop, Vast down destroys the
instance, Azure down deletes the resource group). The billing guards are the generic layer's and hold for every
provider: a paid step (provision, extension) runs only after an explicit confirmation, a deadline is required and
capped by the provider (Vast 72 h, Azure 23 h), and an automatic stop ends what nobody stops (the deadline and idle
guards on the instance, Colab's idle watch). Pi's /gpu (pi-packages/pi-gpu/index.ts) only runs what plan returns:
no provider logic in TypeScript. Never calls a provider, reads a credential or starts anything.
"""
from __future__ import annotations

import hashlib
import json
import os
import re
import sys
from collections.abc import Callable
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

# A kit's ownership receipt (the installer's loomatic_paths.RECEIPT_NAME): only an installed kit is offered.
RECEIPT = ".loomatic-managed.json"


class Refused(ValueError):
    """A refused command: its message is the usage the user sees."""


@dataclass(frozen=True)
class Context:
    home: Path
    cwd: Path
    env: dict[str, str]


Action = dict[str, Any]


@dataclass(frozen=True)
class Provider:
    """One GPU provider behind the interface: its kit (launcher, code and state directories), its subcommands, which
    of them bill (paid: each asks for confirmation), the deadline cap, what its release does, and its planner."""
    name: str  # the Pi model provider and /gpu's argument
    kit: str  # its component, launcher (~/.local/bin/<kit>), code (~/.local/share/<kit>) and state (~/.local/state/<kit>)
    title: str
    subs: tuple[str, ...]
    usage: str
    paid: frozenset[str]
    release: str
    max_hours: float | None
    planner: Callable[[Provider, Context, str, list[str]], Action]
    completer: Callable[[Provider, Context, str], list[str]]
    job: Callable[[Provider, Context], dict[str, Any]]
    aliases: dict[str, str] = field(default_factory=dict)

    def cli(self, ctx: Context) -> str:
        return str(ctx.home / ".local/bin" / self.kit)

    def code(self, ctx: Context) -> Path:
        return ctx.home / ".local/share" / self.kit

    def state(self, ctx: Context) -> Path:
        return ctx.home / ".local/state" / self.kit


# The billing guards, written once for every provider.

def hours(value: str | None, limit: float | None) -> bool:
    """A deadline in hours: a plain positive decimal, at most the provider's cap."""
    return (value is not None and re.fullmatch(r"\d+(\.\d+)?", value) is not None and float(value) > 0
            and (limit is None or float(value) <= limit))


def minutes(value: str | None) -> bool:
    """An idle limit: whole minutes, 0 = off (lowering or disabling spending needs no confirmation)."""
    return value is not None and re.fullmatch(r"\d+", value) is not None


def confirm(title: str, body: str) -> dict[str, str]:
    return {"title": title, "body": body}


def job(args: list[str], served: str | None = None, **extra: Any) -> Action:
    """Run the launcher as the provider's mux-job (Pi follows it, and reattaches it after a restart)."""
    return {"action": "job", "args": args, "served": served, **extra}


def run(args: list[str], timeout: int = 180_000, **extra: Any) -> Action:
    """Run the launcher directly and show its output (its last lines when it fails)."""
    return {"action": "run", "args": args, "timeout": timeout, **extra}


def plan(provider: Provider, ctx: Context, sub: str, args: list[str]) -> Action:
    """The action for `/gpu PROVIDER SUB ARGS`, the generic guards checked: a paid subcommand never runs unconfirmed."""
    sub = provider.aliases.get(sub, sub)
    action = provider.planner(provider, ctx, sub, args)
    if sub in provider.paid and not action.get("confirm"):
        raise AssertionError(f"{provider.name} {sub} bills and must ask for confirmation")  # fail closed
    return {"confirm": None, "stop": None, **action}


def read_profiles(path: Path) -> dict[str, Any]:
    try:
        profiles = json.loads(path.read_text()).get("profiles")
    except (OSError, ValueError, AttributeError):
        return {}
    return profiles if isinstance(profiles, dict) else {}


def resolve_files(ctx: Context, names: list[str]) -> list[str]:
    return [os.path.abspath(os.path.join(ctx.cwd, name)) for name in names]


def bench(provider: Provider, ctx: Context, args: list[str]) -> Action:
    """Read-only on the running instance; minutes with long prompts, so it runs as a job like up."""
    files = resolve_files(ctx, args)
    if missing := next((name for name in files if not os.path.exists(name)), None):
        raise Refused(f"Usage: /gpu {provider.name} bench [file...]  (prefill files; not found: {missing})")
    return job(["bench", *(["--prefill", *files] if files else [])])


def completions(provider: Provider, ctx: Context, prefix: str) -> list[str]:
    """`/gpu PROVIDER PREFIX` completions: the subcommands, then the provider's own arguments."""
    items = provider.completer(provider, ctx, prefix) if " " in prefix else list(provider.subs)
    return [item for item in items if item.startswith(prefix)]


def job_spec(provider: Provider, ctx: Context, *, log: str = "job.log", record: str = "job.json", mux: str = "",
             prefix: str = "", run_pattern: str = "", env_names: list[str] | None = None, busy_stop: str = "down",
             notice: dict[str, Any], model: dict[str, Any], env_extra: dict[str, Any] | None = None) -> dict[str, Any]:
    """The mux-job runner's spec (pi-gpu/gpu-job.ts JobSpec) for PROVIDER: one fixed job name, its log and record in the
    kit's state directory, the environment it may pass (an allowlist, never a credential beyond its explicit opt-in)."""
    state = provider.state(ctx)
    return {"name": provider.name, "cli": provider.cli(ctx), "marker": provider.kit, "state": str(state),
            "log": str(state / log), "job": str(state / record), "muxName": mux or provider.kit,
            "prefix": prefix or provider.kit, "run": run_pattern or rf"^{re.escape(provider.kit)}-\d+-\d+$",
            "busy": f"Job running: /gpu {provider.name} log or /gpu {provider.name} {busy_stop}",
            "envNames": env_names or [], "envPrefixes": [provider.kit.upper().replace("-", "_") + "_"],
            "envExtra": env_extra or {}, "notice": notice, "model": model}


# Vast.ai: rent an offer, serve, destroy (the guard destroys it at the deadline).

def vast_profile_map(ctx: Context) -> dict[str, Any]:
    return read_profiles(Path(ctx.env.get("VAST_LLM_PROFILES") or ctx.home / ".local/share/vast-llm/profiles.json"))


def vast_plan(provider: Provider, ctx: Context, sub: str, args: list[str]) -> Action:
    p, limit = provider.name, provider.max_hours
    fallback = {"fallback": f"vast-llm failed: an instance may still be billing (/gpu {p} status)"}
    if sub not in provider.subs:
        raise Refused(provider.usage)
    if sub == "up":
        profiles = vast_profile_map(ctx)
        profile, offer, h, *rest = [*args, None, None, None][:max(3, len(args))]
        if rest or not profile or profile not in profiles or not re.fullmatch(r"\d+", offer or "") or not hours(h, limit):
            raise Refused(f"Usage: /gpu {p} up <profile> <offer> <hours>  (profiles: /gpu {p} profiles, offers: "
                          f"/gpu {p} offers <profile>, hours 0-{limit:g})")
        return job(["up", profile, offer, "--hours", h, "--yes"], profiles[profile].get("served") or profiles[profile].get("model"),
                   confirm=confirm("Paid Vast rental", f"Rents offer {offer} for {profile} with a {h}-hour deadline. "
                                   f"It bills from start until /gpu {p} down or the deadline (the guard destroys the "
                                   "instance). Closing pi does not stop it. Continue?"))
    if sub == "prepare":
        if args:
            raise Refused(f"Usage: /gpu {p} prepare")
        return job(["prepare"])
    if sub == "extend":
        if len(args) != 1 or not hours(args[0], limit):
            raise Refused(f"Usage: /gpu {p} extend <hours>")
        return run(["extend", args[0], "--yes"], **fallback, confirm=confirm(
            "Paid Vast extension", f"Moves the deadline by {args[0]} hours: the instance keeps billing longer. Continue?"))
    if sub == "down":
        if args:
            raise Refused(f"Usage: /gpu {p} down")
        return run(["down", "--yes"], **fallback, stop="job", confirm=confirm(
            "Destroy the Vast instance", "Stops any start in progress and destroys the recorded instance, weights and "
            "disk included. Continue?"))
    if sub == "idle":
        if len(args) != 1 or not minutes(args[0]):
            raise Refused(f"Usage: /gpu {p} idle <minutes>  (0 = no idle shutdown)")
        return run(["idle", args[0]], **fallback)
    if sub == "log":
        return {"action": "log", "empty": "No local job"}
    if sub == "server":
        return run(["logs", "40"], 60_000, **fallback)
    if sub == "offers":
        # --fast ranks by time to ready (READY) instead of the cost of setup + use.
        rest = [arg for arg in args if arg != "--fast"]
        if len(rest) > 1 or (rest and rest[0] not in vast_profile_map(ctx)):
            raise Refused(f"Usage: /gpu {p} offers [profile] [--fast]")
        return run(["offers", *rest, *(["--by", "time"] if "--fast" in args else [])], 120_000, **fallback)
    if sub == "bench":
        return bench(provider, ctx, args)
    if args:
        raise Refused(provider.usage)
    return run([sub], 120_000, **fallback)


def vast_complete(provider: Provider, ctx: Context, prefix: str) -> list[str]:
    sub = prefix.split(" ")[0]
    return [f"{sub} {name}" for name in vast_profile_map(ctx)] if re.fullmatch(r"(up|offers) [^ ]*", prefix) else []


def vast_job(provider: Provider, ctx: Context) -> dict[str, Any]:
    # The launcher's knobs; the Vast key stays in ~/.config/vastai/vast_api_key, never in the job's environment.
    return job_spec(provider, ctx, notice={
        "ok": "vast {command}: ready",
        "fail": "Job failed: /gpu vast log. The instance may still be billing: /gpu vast status, /gpu vast down",
        # The bench rents nothing: its summary (or its error) is the notice; the JSON report is saved.
        "summary": ["bench"], "summaryFallback": "Bench finished: /gpu vast log"}, model={"from": "served"})


# Azure: one resource group per session, deleted at down (the guard deletes it at the deadline, idle or eviction).

def azure_profile_map(ctx: Context) -> dict[str, Any]:
    return read_profiles(Path(ctx.env.get("AZURE_LLM_PROFILES") or ctx.home / ".local/share/azure-llm/profiles.json"))


def azure_served(ctx: Context, profile: str) -> str | None:
    base = azure_profile_map(ctx).get(profile, {}).get("vast_profile")
    serving = read_profiles(Path(ctx.env.get("AZURE_LLM_VAST_PROFILES")
                                 or ctx.home / ".local/share/azure-llm/vast-profiles.json")).get(base or "")
    return (serving.get("served") or serving.get("model")) if isinstance(serving, dict) else None


def azure_plan(provider: Provider, ctx: Context, sub: str, args: list[str]) -> Action:
    p, limit = provider.name, provider.max_hours
    fallback = {"fallback": f"azure-llm failed: Azure resources may still be billing (/gpu {p} status)"}
    if sub not in provider.subs:
        raise Refused(provider.usage)
    if sub == "up":
        profiles = azure_profile_map(ctx)
        profile, h, rest = (args[0] if args else None), (args[1] if len(args) > 1 else None), args[2:]
        on_demand = "--on-demand" in rest
        size = rest[rest.index("--size") + 1] if "--size" in rest and rest.index("--size") + 1 < len(rest) else None
        known = all(arg in ("--on-demand", "--size") or (i > 0 and rest[i - 1] == "--size") for i, arg in enumerate(rest))
        if (not profile or profile not in profiles or not hours(h, limit) or not known
                or ("--size" in rest and size not in (profiles[profile].get("vm_sizes") or []))):
            raise Refused(f"Usage: /gpu {p} up <profile> <hours> [--on-demand] [--size <size>]  (profiles: /gpu {p} "
                          f"profiles, prices: /gpu {p} offers <profile>, hours 0-{limit:g})")
        kind = "on-demand" if on_demand else "spot (Azure can evict it at any time)"
        return job(["up", profile, "--hours", h, *(["--on-demand"] if on_demand else []), *(["--size", size] if size else []),
                    "--yes"], azure_served(ctx, profile), confirm=confirm(
            "Paid Azure rental", f"Creates a {kind} VM for {profile}{f' ({size})' if size else ''} with a {h}-hour "
            f"deadline. It bills from start until /gpu {p} down or the deadline (the guard deletes the resource "
            "group). Closing pi does not stop it. Continue?"))
    if sub == "prepare":
        if args:
            raise Refused(f"Usage: /gpu {p} prepare")
        return job(["prepare"])
    if sub == "extend":
        if len(args) != 1 or not hours(args[0], limit):
            raise Refused(f"Usage: /gpu {p} extend <hours>  (deadline within {limit:g} hours from now)")
        return run(["extend", args[0], "--yes"], **fallback, confirm=confirm(
            "Paid Azure extension", f"Moves the deadline by {args[0]} hours: the VM keeps billing longer. Continue?"))
    if sub == "down":
        if args:
            raise Refused(f"Usage: /gpu {p} down")
        # Azure takes minutes to delete a resource group (the launcher waits up to 15): a tracked job, not a timed-out
        # call, so the wait finishes even if Pi closes. When the running job could not be stopped, mux-job refuses a
        # new run under its name: run down directly.
        return job(["down", "--yes"], stop="job", confirm=confirm(
            "Delete the Azure session", "Stops any start in progress and deletes the session's resource group: VM, "
            "disk, network and weights. Continue?"), stopFailed={
            "warning": "The running job could not be stopped (its record is kept): running azure-llm down directly",
            "args": ["down", "--yes"], "timeout": 20 * 60_000, **fallback})
    if sub == "idle":
        if len(args) != 1 or not minutes(args[0]):
            raise Refused(f"Usage: /gpu {p} idle <minutes>  (0 = no idle shutdown)")
        return run(["idle", args[0]], **fallback)
    if sub == "log":
        return {"action": "log", "empty": "No local job"}
    if sub == "server":
        return run(["logs", "40"], 60_000, **fallback)
    if sub in ("offers", "quota"):
        # Read-only: offers needs no login (public list prices); quota reads the pinned subscription.
        if len(args) > 1 or (args and args[0] not in azure_profile_map(ctx)):
            raise Refused(f"Usage: /gpu {p} {sub} [profile]")
        return run([sub, *args], 120_000, **fallback)
    if sub == "bench":
        return bench(provider, ctx, args)
    if args:
        raise Refused(provider.usage)
    return run([sub], 120_000, **fallback)


def azure_complete(provider: Provider, ctx: Context, prefix: str) -> list[str]:
    sub = prefix.split(" ")[0]
    return [f"{sub} {name}" for name in azure_profile_map(ctx)] if re.fullmatch(r"(up|offers|quota) [^ ]*", prefix) else []


def azure_job(provider: Provider, ctx: Context) -> dict[str, Any]:
    # The launcher's knobs and az's own config directory (its login store): no credential in the environment.
    return job_spec(provider, ctx, env_names=["AZURE_CONFIG_DIR"], notice={
        "ok": "azure {command}: ready",
        "fail": "Job failed: /gpu azure log. The VM may still be billing: /gpu azure status, /gpu azure down",
        # The bench rents nothing: its summary (or its error) is the notice. down's last lines say whether the group
        # is gone and nothing is left, or what may still bill.
        "summary": ["bench", "down"], "summaryFallback": "azure {command} finished: /gpu azure log"},
        model={"from": "served"})


# Colab: allocate a VM, load a profile, stop (the idle watch stops it when nobody does).

SESSION = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9_-]*")
COLAB_GPUS = ("T4", "A100", "G4")


def colab_session(ctx: Context) -> str:
    return ctx.env.get("COLAB_LLM_SESSION") or "llm"


def colab_mux_name(session: str) -> str:
    """The session's mux-job name: colab-<session> when that is a valid name, else colab-<hash of the session>."""
    if re.fullmatch(r"[a-z0-9]+(-[a-z0-9]+)*", session) and len(session) <= 22:
        return f"colab-{session}"
    return f"colab-{hashlib.sha256(session.encode()).hexdigest()[:12]}"


def colab_profile_map(ctx: Context) -> dict[str, Any]:
    return read_profiles(ctx.home / ".config/colab-llm/profiles.json")


def colab_plan(provider: Provider, ctx: Context, sub: str, args: list[str]) -> Action:
    p = provider.name
    arg, extra = (args[0] if args else None), args[1:]
    # The launcher's output may hold authentication URLs: a failure shows only this.
    hidden = {"hidden": True, "fallback": "Command failed. Check the private log; the VM may still be billing."}
    if extra or sub not in provider.subs:
        raise Refused(provider.usage)
    if sub in ("start", "up", "load"):
        if sub in ("up", "load") and (not arg or arg not in colab_profile_map(ctx)):
            raise Refused(f"Choose a profile: /gpu {p} profiles")
        if sub == "start" and arg and arg not in COLAB_GPUS:
            raise Refused(f"GPU: {', '.join(COLAB_GPUS)}")
        if not SESSION.fullmatch(colab_session(ctx)):
            raise Refused("COLAB_LLM_SESSION is invalid")
        return job([sub, arg] if arg else [sub], confirm=confirm(
            "Paid Colab operation", f"{sub} {arg or ''}: uses compute units and may allocate a GPU. Closing pi does not "
            "stop it. Continue?"))
    if sub == "stop":
        # The launcher owns cancellation (the job's record and markers): stopping from a terminal is equally safe.
        return run(["stop"], 120_000, stop="clear", **hidden)
    if sub == "log":
        return {"action": "log", "empty": "No local log"}
    if sub == "status":
        return run(["status"], 120_000, **hidden, confirm=confirm(
            "Colab status", "Queries Colab: the CLI may ask for a Google login. Continue?"))
    return run([sub], 120_000, **hidden)


def colab_complete(provider: Provider, ctx: Context, prefix: str) -> list[str]:
    if re.match(r"(up|load) ", prefix):
        return [f"{prefix.split(' ')[0]} {name}" for name in colab_profile_map(ctx)]
    return [f"start {gpu}" for gpu in COLAB_GPUS] if prefix.startswith("start ") else []


def colab_job(provider: Provider, ctx: Context) -> dict[str, Any]:
    session = colab_session(ctx)
    state = provider.state(ctx)
    return job_spec(
        provider, ctx, log=f"job-{session}.log", record=f"job-{session}.json", mux=colab_mux_name(session),
        prefix=f"colab-llm-{session}", run_pattern=r"^colab-llm-[a-zA-Z0-9_-]+-\d+-\d+$", busy_stop="stop",
        # The launcher's knobs and the Colab CLI's path; HF_TOKEN only on the launcher's explicit opt-in (gated repos).
        env_names=["COLAB_BIN", "GPU_UTIL", "VLLM_VERSION", "LLM_CATALOG"],
        env_extra={"cancelFile": {"name": "COLAB_LLM_CANCEL_FILE", "dir": str(state), "prefix": "cancel-"},
                   "optIn": {"flag": "COLAB_LLM_USE_HF_TOKEN", "names": ["HF_TOKEN"]}},
        notice={"ok": "colab {command}: done",
                "fail": "Job failed or interrupted: /gpu colab log. The GPU may still be billing: /gpu colab stop",
                "summary": []},
        # A job reattached after restart may no longer describe the live VM: only a start in this session switches.
        model={"from": "arg", "index": 1, "commands": ["up", "load"]})


PROVIDERS: dict[str, Provider] = {provider.name: provider for provider in (
    Provider("colab", "colab-llm", "Colab GPU", ("status", "start", "load", "up", "stop", "log", "tunnel", "profiles"),
             "Usage: /gpu colab [status | start [GPU] | load/up <profile> | stop | log | tunnel | profiles]",
             frozenset({"start", "load", "up"}), "stops the VM", None, colab_plan, colab_complete, colab_job,
             aliases={"down": "stop"}),
    Provider("vast", "vast-llm", "Vast.ai GPU",
             ("status", "offers", "up", "prepare", "down", "extend", "idle", "bench", "log", "server", "tunnel", "profiles"),
             "Usage: /gpu vast [status | offers [profile] [--fast] | up <profile> <offer> <hours> | prepare | down | "
             "extend <hours> | idle <minutes> | bench [file...] | log | server | tunnel | profiles]",
             frozenset({"up", "extend"}), "destroys the instance, disk included", 72, vast_plan, vast_complete, vast_job),
    Provider("azure", "azure-llm", "Azure GPU (spot)",
             ("status", "offers", "quota", "up", "prepare", "down", "extend", "idle", "bench", "log", "server", "tunnel",
              "allow-ip", "profiles"),
             "Usage: /gpu azure [status | offers [profile] | quota [profile] | up <profile> <hours> [--on-demand] "
             "[--size <size>] | prepare | down | extend <hours> | idle <minutes> | bench [file...] | log | server | "
             "tunnel | allow-ip | profiles]",
             # The cap: Azure's daily auto-shutdown backstop (10 min after the deadline) would wrap past 23 h.
             frozenset({"up", "extend"}), "deletes the resource group (VM, disk, network)", 23, azure_plan,
             azure_complete, azure_job),
)}


def installed(ctx: Context) -> list[Provider]:
    """The providers whose kits are installed here (their lib/gpu.py next to the installer's receipt, the rule of Pi's
    index.ts): a one-kit home offers exactly its own."""
    return [provider for provider in PROVIDERS.values()
            if (provider.code(ctx) / "lib/gpu.py").is_file() and (provider.code(ctx) / RECEIPT).is_file()]


def describe(ctx: Context) -> dict[str, Any]:
    result = []
    for provider in installed(ctx):
        prompt = None
        if provider.name == "colab":
            # The Colab models' local prompt (/candor): appended to the system prompt while a colab model is active.
            config = ctx.home / ".config/colab-llm"
            prompt = {"file": str(config / "system-append.md"), "section": "candor", "command": "candor",
                      "description": "Local Colab prompt: /candor [show | edit | on | off]",
                      "editor": "Prompt for the Colab models"}
        result.append({"name": provider.name, "kit": provider.kit, "python": str(provider.code(ctx) / "lib/gpu.py"),
                       "description": f"{provider.title}: {provider.usage.split('[', 1)[1].rstrip(']')}",
                       "subs": list(provider.subs), "usage": provider.usage, "job": provider.job(provider, ctx),
                       "prompt": prompt})
    return {"providers": result}


def main(argv: list[str]) -> int:
    ctx = Context(Path(os.environ.get("HOME") or Path.home()), Path.cwd(), dict(os.environ))
    command = argv[0] if argv else ""
    if command == "describe":
        print(json.dumps(describe(ctx)))
        return 0
    if command == "complete":
        prefix = " ".join(argv[1:]) if len(argv) > 1 else ""
        names = [provider.name for provider in installed(ctx)]
        if " " not in prefix:
            items = names
        else:
            name, rest = prefix.split(" ", 1)
            provider = PROVIDERS.get(name)
            items = [f"{name} {item}" for item in completions(provider, ctx, rest)] if name in names and provider else []
        print("\n".join(item for item in items if item.startswith(prefix)))
        return 0
    if command == "plan" and len(argv) > 1:
        name, rest = argv[1], argv[2:]
        if rest[:1] == ["--cwd"] and len(rest) > 1:
            ctx = Context(ctx.home, Path(rest[1]), ctx.env)
            rest = rest[2:]
        if name not in PROVIDERS:
            print(f"Unknown GPU provider {name}: {', '.join(p.name for p in installed(ctx)) or 'no GPU kit installed'}",
                  file=sys.stderr)
            return 2
        try:
            print(json.dumps(plan(PROVIDERS[name], ctx, rest[0] if rest else "status", rest[1:])))
        except Refused as refused:
            print(str(refused), file=sys.stderr)
            return 2
        return 0
    print("usage: gpu.py describe | plan PROVIDER [--cwd DIR] [SUB [ARG...]] | complete PREFIX", file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
