#!/usr/bin/env python3
"""The live smoke of each loomux provider (Rex, Herdr) against the real multiplexer (#211).

  check_provider_smoke.py --provider herdr|rex [--write]

It never starts, stops or restarts a server, and without --write it changes nothing. It contacts the running
server, so only `installer/sync.py verify --live` runs it (with --write, for each backend this home has, stage 15);
bare verify runs check_herdr_runtime.py, its offline part (herdr_offline: CLI help, config, installed helpers). The
provider contract suite (tools/loomux/internal/provider, contract_*_test.go) holds what each primitive does against
the fakes. The provider calls run in the loomux binary of this checkout (`loomux --as=provider-smoke`), built with
the real user's pinned Go and module cache, read-only (checkout_loomux.py): never the home's installed one.

--provider herdr. After every Herdr bump: the helpers call only the CLI commands, flags and JSON fields listed here
(git-ff-default reads pane list's cwds too), and lane the event subscriptions below (herdr_events; pane.updated and pane.output_matched are the client's documented events, which
herdr-service waited on before its generic runner, #211). It reads `--help`, then makes read-only calls and opens one
event subscription on the Herdr server: inside Herdr its own (the current pane), outside Herdr (a Rex pane, a plain
terminal) the one `herdr status server --json` finds running (HERDR_SOCKET_PATH, else ~/.config/herdr/herdr.sock; its
first pane), and the Herdr provider's read-only primitives there (list_hosts, list_panes, describe and capture of that
pane: capture reads loomux-service's ready lines, as each --ready poll does). With no server running
outside Herdr, the expected state on a Rex-only machine, it checks the CLI help only and says so in its line.
Offline, in this home ($HOME), as check_rex_runtime.py does for Rex: `herdr config check` passes on the managed
~/.config/herdr/config.toml (a copy that differs from the repository's is a warning: bootstrap.py install syncs it);
the loomux binary (~/.local/bin/loomux, the mux component's) is installed and herdr-service and herdr-job link to it
(the herdr component's names of it, #310). Those installed-helper checks are skipped where the home's install record
lists no mux component (a profile without lanes or mux tools, #239).

--provider rex. The Rex provider's read-only primitives against the server `rex whoami` reaches (never autostarted):
list_hosts, and in a Rex terminal own_workspace, list_panes, describe and capture of its own block; with no server reachable
it says so and passes (check_rex_runtime.py is Rex's offline check).

--write (either provider, by hand or through `verify --live`; bare verify never runs this program). With this
checkout's loomux binary, on that provider (LOOMUX_BACKEND),
in a scratch state directory: `loomux-job run`, `wait --foreground`, `status --json` and `clean` of a job that echoes a
marker, then `loomux-service start` (--ready on its marker), `list` and `stop` of a service, both in the caller's own
session or workspace (it must run in a Rex terminal or a Herdr pane). Everything it opens it closes, on a failure too:
it stops and cleans its own job and service (the scratch state holds only them). The service's ready pattern is its
own output, never in its command line (Herdr's recent output holds the typed command too).
"""
from __future__ import annotations

import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import tomllib
from collections.abc import Mapping
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.dont_write_bytecode = True  # it imports checkout_loomux beside it: no __pycache__ in the tree


def mise_pin(key: str, repo: Path = ROOT) -> str:
    """key's version in repo's installer/mise.toml: a plain "x.y.z" entry, or a table's version (a key with options,
    such as http: or github: ones), as the installer reads it (package_lists)."""
    entry = tomllib.loads((repo / "installer/mise.toml").read_text())["tools"][key]
    return str(entry["version"] if isinstance(entry, dict) else entry)


# The herdr pin: the herdr component installs installer/mise.toml's github:herdrdev/herdr.
PINNED = mise_pin("github:herdrdev/herdr")

# command -> flags the helpers pass
CLI = {
    ("agent", "prompt"): ("--wait", "--until", "--timeout"),
    ("agent", "wait"): ("--until", "--timeout"),
    ("agent", "start"): ("--kind", "--pane", "--timeout"),
    ("agent", "get"): (),
    ("agent", "read"): ("--source",),
    ("agent", "rename"): (),
    ("agent", "send-keys"): (),
    ("workspace", "create"): ("--label", "--cwd", "--env", "--no-focus"),
    ("workspace", "list"): (),
    ("tab", "create"): ("--workspace", "--label", "--cwd", "--env", "--no-focus"),
    ("tab", "list"): ("--workspace",),
    ("tab", "rename"): (),
    ("tab", "focus"): (),
    ("pane", "list"): ("--workspace",),
    ("pane", "rename"): (),
    ("pane", "close"): (),
    ("pane", "current"): ("--current",),
    ("pane", "get"): (),
    ("pane", "run"): (),
    ("pane", "wait-output"): ("--regex", "--source", "--timeout"),
    ("pane", "process-info"): ("--pane",),
    ("pane", "send-keys"): (),
    ("pane", "send-text"): (),
    ("pane", "read"): ("--source", "--lines"),
    ("plugin", "link"): (),
    ("plugin", "unlink"): (),
    ("plugin", "list"): ("--json",),
    ("notification", "show"): ("--body", "--sound"),
    ("machine", "list"): ("--json",),
    ("machine", "status"): ("--json",),
    ("status", "server"): ("--json",),
    ("session", "list"): ("--json",),
    ("config", "check"): (),
    ("pane", "report-metadata"): ("--source", "--title", "--state-label", "--clear-title", "--clear-state-labels"),
}
# command -> its usage line as the Herdr provider passes its arguments (positional, in this order), pinned to the
# --help of the pinned herdr: HerdrProvider.send_text, send_keys and capture (`pane read <PANE_ID> --source recent
# --lines N`; herdr 0.9.5 documents no upper bound for --lines, so loomux-service's --ready poll asks for its ready lines and
# the live part below reads that many).
USAGE = {("pane", "send-text"): "Usage: herdr pane send-text <PANE_ID> <TEXT>",
         ("pane", "send-keys"): "Usage: herdr pane send-keys <PANE_ID> <KEY>...",
         ("pane", "read"): "Usage: herdr pane read [OPTIONS] <PANE_ID>"}
VALUES = {("pane", "read", "--source"): ("recent",),
          ("agent", "wait", "--until"): ("idle", "working", "blocked", "done", "unknown"),
          ("agent", "read", "--source"): ("recent-unwrapped",),
          ("agent", "start", "--kind"): ("claude", "codex", "pi", "agy")}
# events.subscribe subscriptions herdr_events documents (pane-scoped ones take the current pane).
SUBSCRIPTIONS = ("pane.agent_status_changed", "pane.exited", "pane.closed", "pane.moved", "pane.updated",
                 "pane.output_matched")
PLUGINS = ("loomatic.autoname", "loomatic.laneguard")
# JSON fields a row carries only when set (an agent's session, a name): outside Herdr no row may have one.
OPTIONAL = ("label", "agent_session")
SYNC = "python3 installer/sync.py install --yes --skip-dependency-install"
CONFIG = ".config/herdr/config.toml"
CONFIG_SOURCE = ROOT / "dotfiles/herdr/.config/herdr/config.toml"
# The loomux binary (the mux component's) and the herdr component's names of it, links to it (#310).
LOOMUX = ".local/bin/loomux"
HERDR_LINKS = (".local/bin/herdr-service", ".local/bin/herdr-job")

def fail(message: str) -> None:
    print(f"[check_provider_smoke] {message}", file=sys.stderr)
    raise SystemExit(1)


def own_workspace_terminal(name: str, environ: Mapping[str, str]) -> str | None:
    """The environment ID NAME's own_workspace requires, if this process has one (loomux's providers read the same):
    HERDR_PANE_ID for Herdr, REX_BLOCK for Rex. A Herdr pane also takes precedence over an inherited Rex block."""
    return environ.get({"herdr": "HERDR_PANE_ID", "rex": "REX_BLOCK"}[name]) or None


def provider_write_terminal_reason(name: str, environ: Mapping[str, str] | None = None) -> str | None:
    """Why NAME's --write smoke cannot use this terminal (None when it can).

    A Herdr pane nested in a Rex terminal inherits REX_BLOCK, so its Herdr identity wins. The verifier imports this
    predicate before dispatching --write, and this direct check applies the same boundary before it opens its scratch
    job and service.
    """
    env = os.environ if environ is None else environ
    herdr = own_workspace_terminal("herdr", env)
    if name == "herdr":
        return None if herdr else "not in a Herdr pane (HERDR_PANE_ID is unset)"
    if herdr:
        return "not in a Rex terminal (the current Herdr pane owns it)"
    return None if own_workspace_terminal("rex", env) else "not in a Rex terminal (REX_BLOCK is unset)"


def run(*args: str) -> str:
    result = subprocess.run(["herdr", *args], capture_output=True, text=True, timeout=30)
    if result.returncode != 0:
        fail(f"herdr {' '.join(args)} exited {result.returncode}: {(result.stderr or result.stdout)[:200]}")
    return result.stdout


def rpc(path: str, method: str, **params: object) -> dict:
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(10)
        client.connect(path)
        client.sendall((json.dumps({"id": "check", "method": method, "params": params}) + "\n").encode())
        buffer = b""
        while not buffer.endswith(b"\n"):
            chunk = client.recv(65536)
            if not chunk:
                break
            buffer += chunk
    response = json.loads(buffer or b"{}")
    if "result" not in response:
        fail(f"socket method {method} failed: {response.get('error')}")
    return response["result"]


def subscribe(path: str, pane: str) -> None:
    """Open (and close) one subscription with every event the helpers use: the server accepts or names the bad one."""
    pane_scoped = {"pane.agent_status_changed": {"pane_id": pane},
                   "pane.output_matched": {"pane_id": pane, "source": "recent",
                                           "match": {"type": "regex", "value": "check_provider_smoke-never-printed"}}}
    subscriptions = [{"type": name, **pane_scoped.get(name, {})} for name in SUBSCRIPTIONS]
    answer = rpc(path, "events.subscribe", subscriptions=subscriptions)
    if answer.get("type") != "subscription_started":
        fail(f"events.subscribe answered {answer}")


INSTALL_RECORD = ".local/state/loomatic/installed.json"  # loomatic_paths.INSTALL_RECORD (this probe runs standalone)


def mux_component_absent(home: Path) -> bool:
    """Whether the home's install record exists and lists no mux component (a profile without lanes or mux tools, such
    as access-only, #239): the installed-helper checks do not apply. No readable record: they do, as before."""
    try:
        record = json.loads((home / INSTALL_RECORD).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return False
    return isinstance(record, dict) and record.get("format") == 1 and "mux" not in (record.get("components") or [])


def check_installed(home: Path, warnings: list[str]) -> str:
    """The Herdr helpers installed: the loomux binary and the herdr component's links to it (else fail); skipped
    where the install record lists no mux component."""
    if mux_component_absent(home):
        return f"installed helpers skipped: the install record ({INSTALL_RECORD}) lists no mux component"
    binary = home / LOOMUX
    if not (binary.is_file() and not binary.is_symlink() and os.access(binary, os.X_OK)):
        fail(f"{binary} is missing or not an executable file: install the mux component ({SYNC})")
    for link in HERDR_LINKS:
        path = home / link
        if not path.is_symlink() or os.readlink(path) != binary.name:
            fail(f"{path} is not a link to {binary.name}: install the herdr component ({SYNC})")
    return f"installed helpers: {binary} and its links {', '.join(Path(link).name for link in HERDR_LINKS)}"


def check_config(home: Path, warnings: list[str]) -> str:
    """`herdr config check` on the managed config.toml (offline); a copy that differs from the repository warns."""
    config = home / CONFIG
    if not config.is_file():
        return "config.toml not managed here"
    if config.read_bytes() != CONFIG_SOURCE.read_bytes():
        warnings.append(f"{config} differs from dotfiles/herdr/.config/herdr/config.toml; sync it ({SYNC})")
    result = subprocess.run(["herdr", "config", "check"], capture_output=True, text=True, timeout=30,
                            stdin=subprocess.DEVNULL)
    if result.returncode != 0:
        output = re.sub(r"\s+", " ", (result.stdout + result.stderr).strip())
        fail(f"herdr config check {config} failed (exit {result.returncode}): {output[:300]}")
    return "herdr config check"


def herdr_cli() -> str:
    """The installed herdr is the pinned one and its --help keeps every command, flag, usage and value the helpers
    pass (offline: no server is contacted); returns the pin."""
    if not shutil.which("herdr"):
        fail("herdr is not on PATH; install the herdr component first (python3 installer/sync.py install --yes --components herdr)")
    pinned = PINNED
    version = run("--version").strip()
    if version != f"herdr {pinned}":
        fail(f"installed {version!r} differs from the pinned herdr {pinned}; update the pin and this check together")
    for command, flags in CLI.items():
        text = run(*command, "--help")
        missing = [flag for flag in flags if flag not in text]
        if missing:
            fail(f"herdr {' '.join(command)} lost {', '.join(missing)}")
        if command in USAGE and USAGE[command] not in text:
            fail(f"herdr {' '.join(command)} no longer takes its arguments as the Herdr provider passes them "
                 f"({USAGE[command]!r} is not in its --help)")
    for (group, verb, flag), values in VALUES.items():
        text = run(group, verb, "--help")
        section = text[text.index(flag):]
        missing = [value for value in values if value not in section[:section.find("\n\n", section.find("possible values"))]]
        if missing:
            fail(f"herdr {group} {verb} {flag} no longer accepts {', '.join(missing)}")
    return pinned


def herdr_offline() -> tuple[list[str], list[str]]:
    """The offline Herdr checks (check_herdr_runtime.py, bare verify's herdr probe): the CLI help, the managed config
    and the installed helpers; (what was checked, the warnings)."""
    pinned = herdr_cli()
    home = Path(os.environ.get("HOME") or Path.home())
    warnings: list[str] = []
    checked = ["CLI help", check_config(home, warnings), check_installed(home, warnings)]
    return [f"herdr {pinned}: {checked[0]}", *checked[1:]], warnings


def herdr_smoke() -> tuple[list[str], list[str]]:
    """The Herdr checks: the offline ones and the running server's; (what was checked, the warnings)."""
    pinned = herdr_cli()
    checked = ["CLI help"]
    inside = os.environ.get("HERDR_ENV") == "1"
    socket_path = os.environ.get("HERDR_SOCKET_PATH")
    server = inside
    if not inside:
        try:
            status = json.loads(run("status", "server", "--json") or "{}")
        except ValueError:
            fail("herdr status server --json printed no JSON")
        if not status.get("running"):
            checked.append(f"outside Herdr, no Herdr server running at {status.get('socket') or 'its socket'}: JSON "
                           "and socket skipped (the expected state on a Rex-only machine; start Herdr to check them)")
        elif status.get("compatible") is False or status.get("endpoint_compatible") is False:
            fail(f"the running Herdr server ({status.get('version')}) is not compatible with herdr {pinned}: restart "
                 "it when none of its panes is needed (herdr server stop), then run this check again")
        else:
            socket_path, server = socket_path or status.get("socket"), True
            checked.append(f"outside Herdr, through the running server ({status.get('version')})")
    if server:
        panes = json.loads(run("pane", "list"))["result"]["panes"]
        tabs = json.loads(run("tab", "list"))["result"]["tabs"]
        if inside:
            current = json.loads(run("pane", "current", "--current"))["result"]["pane"]
        elif panes:
            current = panes[0]  # outside Herdr no pane is this process's: any pane serves the read-only calls
        else:
            fail("herdr pane list is empty on the running server: no pane for the read-only calls")
        pane_fields = ("pane_id", "tab_id", "workspace_id", "label", "agent_session", "cwd", "foreground_cwd")
        unset: list[str] = []
        for name, rows, fields in (("pane list", panes, pane_fields),
                                   ("tab list", tabs, ("tab_id", "label"))):
            # A pane without an agent has no agent_session, one never named no label: each field must appear in
            # some row. Inside Herdr this root's own pane has both; a server seen from outside may have neither.
            lost = [field for field in fields if all(field not in row for row in rows)]
            if not inside:
                unset += [f"{name} {field}" for field in lost if field in OPTIONAL]
                lost = [field for field in lost if field not in OPTIONAL]
            if not rows or lost:
                fail(f"herdr {name} JSON lost one of {', '.join(fields)}")
        if unset:
            checked.append(f"{', '.join(unset)} not checked (no row has one)")
        if socket_path:
            subscribe(socket_path, current["pane_id"])
            checked.append("events.subscribe " + ", ".join(SUBSCRIPTIONS))
        checked.append("read-only JSON")
        # A linked plugin reports events this Herdr no longer knows as warnings.
        plugins = json.loads(run("plugin", "list", "--json") or "[]")
        plugins = plugins.get("result", {}).get("plugins", plugins) if isinstance(plugins, dict) else plugins
        for plugin_id in PLUGINS:
            name = plugin_id.removeprefix("loomatic.")
            found = next((p for p in plugins if isinstance(p, dict) and p.get("plugin_id") == plugin_id), None)
            if found is None:
                checked.append(f"{name} plugin not linked")
            elif found.get("warnings") or not found.get("enabled", True):
                fail(f"{name} plugin: {found.get('warnings') or 'disabled'}")
            else:
                checked.append(f"{name} plugin linked without warnings")
        checked.append(provider_primitives("herdr", current.get("workspace_id"), current.get("pane_id")))
    home = Path(os.environ.get("HOME") or Path.home())
    warnings: list[str] = []
    checked += [check_config(home, warnings), check_installed(home, warnings)]
    return [f"herdr {pinned}: {checked[0]}", *checked[1:]], warnings


# The loomux binaries this run built (removed at its end), each in a scratch directory of its own.
_BUILT: list[Path] = []
# A prebuilt loomux binary to use instead of building one (its directory gets the command-name links): the tests' fake.
GIVEN = "LOOMATIC_CHECK_LOOMUX"


def checkout_loomux() -> Path:
    """This checkout's loomux binary, built once per run in a scratch directory (checkout_loomux.build_loomux)."""
    if given := os.environ.get(GIVEN):
        return Path(given)
    if not _BUILT:
        sys.path.insert(0, str(Path(__file__).resolve().parent))
        from checkout_loomux import LoomuxBuildError, build_loomux

        directory = Path(tempfile.mkdtemp(prefix="provider-smoke-bin-"))
        try:
            _BUILT.append(build_loomux(directory))
        except LoomuxBuildError as error:
            shutil.rmtree(directory, ignore_errors=True)
            fail(str(error))
    return _BUILT[0]


def provider_primitives(name: str, workspace: object, own: str | None = None) -> str:
    """The provider's read-only primitives on the live server, in this checkout's loomux (`--as=provider-smoke`):
    list_hosts, list_panes of `workspace`, describe and capture of `own` (this process's pane; capture of the ready
    lines a --ready poll reads)."""
    argv = [str(checkout_loomux()), "--as=provider-smoke", name]
    if workspace:
        argv += [str(workspace), *([own] if own else [])]
    try:
        done = subprocess.run(argv, capture_output=True, text=True, timeout=180, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.SubprocessError) as error:
        fail(f"loomux --as=provider-smoke {name}: {error}")
    if done.returncode != 0:
        fail((done.stderr or done.stdout).strip()[:400] or f"loomux --as=provider-smoke exited {done.returncode}")
    return done.stdout.strip()


def rex_smoke() -> tuple[list[str], list[str]]:
    """The Rex provider against the server `rex whoami` reaches; none reachable is said and passes."""
    binary = shutil.which("rex")
    if not binary:
        fail("rex is not on PATH; install the rex component first")
    try:
        whoami = subprocess.run([binary, "--autostart=false", "--timeout=5s", "whoami", "--json"], capture_output=True,
                                text=True, timeout=15, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.SubprocessError) as error:
        fail(f"rex whoami: {error}")
    if whoami.returncode != 0:
        return [f"rex: no Rex server reachable ({(whoami.stderr.strip().splitlines() or ['no answer'])[0][:120]}): "
                "primitives skipped (it never starts one)"], []
    try:
        session = json.loads(whoami.stdout or "{}").get("session_id")
    except ValueError:
        fail("rex whoami --json printed no JSON")
    block = os.environ.get("REX_BLOCK")
    return [f"rex: {provider_primitives('rex', session if block else None, block)}"], []


def write_smoke(name: str) -> str:
    """loomux-job and loomux-service of this checkout's loomux on provider `name`, in a scratch state directory; on any
    failure its own job and service are stopped and cleaned before it fails."""
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    from checkout_loomux import link_names

    workspace = own_workspace_terminal(name, os.environ)
    if name == "herdr" and workspace:
        try:
            workspace = json.loads(run("pane", "current", "--current"))["result"]["pane"]["workspace_id"]
        except (KeyError, TypeError, ValueError):
            fail("--write runs in a Herdr pane: herdr pane current named no workspace")
    elif name == "rex" and workspace:
        whoami = subprocess.run(["rex", "--autostart=false", "--timeout=5s", "whoami", "--json"], capture_output=True,
                                text=True, timeout=15, stdin=subprocess.DEVNULL)
        try:
            workspace = json.loads(whoami.stdout or "{}").get("session_id")
        except ValueError:
            workspace = None
    if not workspace:
        fail(f"--write runs in a {name.title()} terminal: {provider_write_terminal_reason(name) or 'no workspace'}")
    tools = link_names(checkout_loomux(), "loomux-job", "loomux-service", "herdr-job", "herdr-service")
    with tempfile.TemporaryDirectory(prefix="provider-smoke-") as raw:
        env = {**os.environ, "LOOMUX_BACKEND": name, "XDG_STATE_HOME": raw, "LOOMUX_JOB_AUTO_PRUNE": "0"}
        tag = f"smoke-{os.getpid()}"
        opened: list[str] = []  # what to close on the way out: "job", "service" (only this run's, in its scratch state)

        def call(*args: str, timeout: float = 120) -> subprocess.CompletedProcess[str]:
            return subprocess.run([str(tools / args[0]), *args[1:]], capture_output=True, text=True, env=env,
                                  timeout=timeout, stdin=subprocess.DEVNULL, cwd=raw)

        def tool(*args: str, timeout: float = 120) -> subprocess.CompletedProcess[str]:
            try:
                done = call(*args, timeout=timeout)
            except subprocess.TimeoutExpired:
                fail(f"{' '.join(args)} timed out after {timeout:g} s")
            if done.returncode != 0:
                fail(f"{' '.join(args)} exited {done.returncode}: {(done.stderr or done.stdout).strip()[:300]}")
            return done

        try:
            opened.append("job")
            tool("loomux-job", "run", tag, "--workspace", str(workspace), "--", "sh", "-c", f"echo {tag}-job")
            waited = tool("loomux-job", "wait", tag, "--foreground", "--timeout-min", "2", timeout=180).stdout
            if "RESULT: done" not in waited or f"{tag}-job" not in waited:
                fail(f"loomux-job wait {tag}: {waited.strip()[-300:]}")
            state = json.loads(tool("loomux-job", "status", tag, "--json").stdout)["jobs"][0]["state"]
            if state != "done":
                fail(f"loomux-job status {tag}: {state}")
            tool("loomux-job", "clean", tag)
            opened.remove("job")
            # The marker is printed from two words: the typed command line (in Herdr's recent output too) never
            # holds it, so the ready pattern matches the program's output only.
            opened.append("service")
            tool("loomux-service", "start", tag, "--cwd", raw, "--ready", f"{tag}-up", "--timeout-s", "60",
                 "--workspace", str(workspace), "--", "sh", "-c", f"printf '%s-up\\n' {tag}; exec sleep 600",
                 timeout=120)
            listed = tool("loomux-service", "list").stdout
            if tag not in listed:
                fail(f"loomux-service list does not show {tag}: {listed.strip()[:300]}")
            tool("loomux-service", "stop", tag, timeout=120)
            opened.remove("service")
        finally:
            for kind in reversed(opened):  # best effort: the failure being reported is the one that matters
                steps = (("loomux-job", "stop", tag), ("loomux-job", "clean", tag)) if kind == "job" else (
                    ("loomux-service", "stop", tag),)
                for step in steps:
                    try:
                        call(*step, timeout=120)
                    except (OSError, subprocess.SubprocessError):
                        pass
    return (f"{name}: loomux-job run, wait, status, clean and loomux-service start, list, stop in a scratch state "
            "directory")


def main(argv: list[str] | None = None) -> int:
    import argparse

    parser = argparse.ArgumentParser(prog="check_provider_smoke.py", description=__doc__.split("\n\n")[0])
    parser.add_argument("--provider", choices=("herdr", "rex"), required=True)
    parser.add_argument("--write", action="store_true",
                        help="also run loomux-job and loomux-service (opens and closes them)")
    args = parser.parse_args(argv)
    try:
        return run_checks(args.provider, args.write)
    finally:
        for binary in _BUILT:
            shutil.rmtree(binary.parent, ignore_errors=True)


def run_checks(provider: str, write: bool) -> int:
    checked, warnings = herdr_smoke() if provider == "herdr" else rex_smoke()
    if write:
        if reason := provider_write_terminal_reason(provider):
            fail(f"--write runs in a {provider.title()} terminal: {reason}")
        checked.append(write_smoke(provider))
    for warning in warnings:
        print(f"[check_provider_smoke] warning: {warning}", file=sys.stderr)
    print(f"[check_provider_smoke] {'; '.join(checked)} passed"
          + (f" with {len(warnings)} warning{'s' if len(warnings) != 1 else ''}" if warnings else ""))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
