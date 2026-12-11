#!/usr/bin/env python3
"""Run one explicitly named Playwright CLI session with finite idle expiry."""
import argparse
import re
import os
import tempfile
from pathlib import Path
import subprocess


def command(session, args, idle_timeout_ms=600000):
    if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_-]{2,95}", session):
        raise ValueError("Use a unique task-owned session name (3-96 safe characters)")
    if not args or args[0].startswith("-"):
        raise ValueError("A session command is required")
    allowed = {
        "open", "close", "goto", "type", "click", "dblclick", "fill", "drag", "hover", "select", "upload", "check", "uncheck",
        "snapshot", "find", "eval", "dialog-accept", "dialog-dismiss", "resize", "go-back", "go-forward", "reload",
        "set-reduced-motion", "clear-reduced-motion",
        "press", "keydown", "keyup", "mousemove", "mousedown", "mouseup", "mousewheel", "screenshot", "pdf",
        "tab-list", "tab-new", "tab-close", "tab-select", "state-load", "state-save", "console", "run-code",
        "requests", "request", "request-headers", "request-body", "response-headers", "response-body", "route", "route-list", "unroute",
        "tracing-start", "tracing-stop", "recording-start", "recording-stop", "video-start", "video-stop",
        "cookie-list", "cookie-get", "cookie-set", "cookie-delete", "cookie-clear",
        "localstorage-list", "localstorage-get", "localstorage-set", "localstorage-delete", "localstorage-clear",
        "sessionstorage-list", "sessionstorage-get", "sessionstorage-set", "sessionstorage-delete", "sessionstorage-clear",
    }
    if args[0] not in allowed:
        raise ValueError("Only supported owned-session commands are allowed; no global/dashboard/install/attachment commands")
    if any(a == "-s" or a == "--session" or a.startswith(("-s=", "--session=", "--idle-timeout", "--profile", "--persistent", "--cdp", "--endpoint", "--extension", "--config")) for a in args):
        raise ValueError("Session, expiry, profile and attachment overrides are forbidden")
    if not 1000 <= idle_timeout_ms <= 3600000:
        raise ValueError("Idle timeout must be finite, between 1000 and 3600000 ms")
    result = ["playwright-cli", f"-s={session}", *args]
    if args[0] == "open":
        if not any(a == "--browser" or a.startswith("--browser=") for a in args):
            result.append("--browser=chrome")
        result.append(f"--idle-timeout={idle_timeout_ms}")
        result.append("--config=" + str(Path(__file__).with_name("owned-browser.json")))
    return result


def owned_environment(global_root):
    # Pinned upstream resolver merges a global config even with explicit --config.
    # Its dedicated config-root override prevents inheriting user global settings.
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("PLAYWRIGHT_MCP_", "PWTEST_")) and key != "PLAYWRIGHT_CLI_SESSION"}
    env["PWTEST_CLI_GLOBAL_CONFIG"] = str(global_root)
    return env


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--session", required=True)
    parser.add_argument("--idle-timeout-ms", type=int, default=600000)
    parser.add_argument("args", nargs=argparse.REMAINDER)
    opts = parser.parse_args()
    try:
        argv = command(opts.session, opts.args, opts.idle_timeout_ms)
    except ValueError as error:
        parser.error(str(error))
    with tempfile.TemporaryDirectory(prefix="owned-browser-global-") as global_root:
        env = owned_environment(global_root)
        if opts.args[0] == "open":
            version = subprocess.run(["playwright-cli", "--version"], env=env, capture_output=True, text=True, check=False)
            if version.returncode or version.stdout.strip() != "0.1.25":
                parser.error("This isolated-config adapter requires playwright-cli 0.1.25; bootstrap/verify compatibility before opening")
        return subprocess.run(argv, env=env, check=False).returncode


if __name__ == "__main__":
    raise SystemExit(main())
