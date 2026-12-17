#!/usr/bin/env python3
"""Opt-in smoke of the agent toolbelt every harness uses; fixtures only, no project-wide scans."""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

# The agent-shell component's package lists (installer/manifest.toml): installer/mise.toml pins these tools at exactly
# their floor on macOS and Linux alike (#249; test_pi_bootstrap's test_shell_tools_check_accepts_the_floor_or_newer
# holds the two together); each is accepted at its floor or newer, in its own output format, so a newer copy of the
# user's own that comes first on PATH passes too. Semgrep (the opt-in
# semgrep component) is probed when present: its floor is its installer/uv-tools.toml pin.
TOOLS = {
    "uv": {"version_command": ["uv", "--version"], "version_regex": r"^uv ([0-9]+\.[0-9]+\.[0-9]+)(?:\s|$)",
           "minimum_version": "0.13.9"},
    "yq": {"version_command": ["yq", "-V"],
           "version_regex": r"yq \(https://github\.com/mikefarah/yq/\) version v([0-9]+\.[0-9]+\.[0-9]+)\s*$",
           "minimum_version": "4.54.3"},
    "shellcheck": {"version_command": ["shellcheck", "--version"], "version_regex": r"version: ([0-9]+\.[0-9]+\.[0-9]+)\s",
                   "minimum_version": "0.11.0"},
    "shfmt": {"version_command": ["shfmt", "--version"], "version_regex": r"^v?([0-9]+\.[0-9]+\.[0-9]+)\s*$",
              "minimum_version": "3.14.1"},
    "actionlint": {"version_command": ["actionlint", "-version"], "version_regex": r"^([0-9]+\.[0-9]+\.[0-9]+)\s",
                   "minimum_version": "1.7.12"},
    "ast-grep": {"version_command": ["ast-grep", "--version"], "version_regex": r"^ast-grep ([0-9]+\.[0-9]+\.[0-9]+)\s*$",
                 "minimum_version": "0.51.3"},
    "glab": {"version_command": ["glab", "version"], "version_regex": r"^glab ([0-9]+\.[0-9]+\.[0-9]+)(?:\s|$)",
             "minimum_version": "1.131.0"},
    # No update check (it prints a notice after the version and needs the network) and no metrics.
    "semgrep": {"version_command": ["env", "SEMGREP_ENABLE_VERSION_CHECK=0", "SEMGREP_SEND_METRICS=off", "semgrep",
                                    "--version"], "version_regex": r"(?m)^\s*([0-9]+\.[0-9]+\.[0-9]+)\s*$",
                "minimum_version": "1.186.0"},
}
# The search tools carry no floor: present is enough (fd is fdfind on Debian), their behavior is smoked below.
SEARCH = {"ripgrep": ("rg",), "fd": ("fd", "fdfind"), "jq": ("jq",), "fzf": ("fzf",), "gh": ("gh",)}
OPTIONAL = ("semgrep",)


def accepted_version(name: str, config: dict, output: str) -> str | None:
    found = re.search(config["version_regex"], output)
    if not found:
        return None
    minimum = tuple(int(part) for part in config["minimum_version"].split("."))
    return found.group(1) if tuple(int(part) for part in found.group(1).split(".")) >= minimum else None


def write_json(directory: Path) -> Path:
    path = directory / "fixture.json"
    path.write_text(json.dumps({"items": ["one", "two"]}))
    return path


def main() -> int:
    results = []
    with tempfile.TemporaryDirectory(prefix="agent-shell-smoke-") as raw:
        directory = Path(raw)
        environment = os.environ.copy()
        # Do not consume provider/GitLab/Semgrep credentials in an offline smoke.
        for key in tuple(environment):
            if any(word in key for word in ("TOKEN", "API_KEY", "SECRET")):
                environment.pop(key)
        environment.update({"UV_OFFLINE": "1", "UV_PYTHON_DOWNLOADS": "never",
                            "UV_CACHE_DIR": str(directory / "uv-cache"), "DO_NOT_TRACK": "1",
                            "SEMGREP_SEND_METRICS": "off", "SEMGREP_ENABLE_VERSION_CHECK": "0",
                            "SEMGREP_SETTINGS_FILE": str(directory / "semgrep-settings.yml"),
                            "GLAB_CONFIG_DIR": str(directory / "glab-config"), "GLAB_CHECK_UPDATE": "false"})

        def run(command: list[str], *, expected: int = 0) -> str:
            completed = subprocess.run(command, cwd=directory, env=environment, text=True,
                                       capture_output=True, timeout=90, check=False)
            if completed.returncode != expected:
                raise RuntimeError(f"{command[0]} smoke exit {completed.returncode}, expected {expected}: {completed.stderr[-1500:]}")
            return completed.stdout

        for name, commands in SEARCH.items():
            command = next(filter(None, map(shutil.which, commands)), None)
            if not command:
                raise RuntimeError(f"Required command missing from PATH: {name}")
            results.append({"tool": name, "path": command, "status": "PRESENT"})
        for name, config in TOOLS.items():
            command = shutil.which(name)
            if not command:
                if name in OPTIONAL:
                    results.append({"tool": name, "status": "optional-absent"})
                    continue
                raise RuntimeError(f"Required command missing from PATH: {name}")
            # An `env NAME=value` prefix stays; the probed command is the one found on PATH.
            probe = list(config["version_command"])
            index = 0
            if probe[0] == "env":
                index = 1
                while "=" in probe[index]:
                    index += 1
            version = run([*probe[:index], command, *probe[index + 1:]]).strip()
            accepted = accepted_version(name, config, version)
            if not accepted:
                raise RuntimeError(f"Wrong version or implementation for {name}: {version}")
            results.append({"tool": name, "path": command, "version": accepted, "status": "PASS"})

        tree = directory / "tree"
        (tree / "src/handlers").mkdir(parents=True)
        (tree / "src/handlers/user_controller.py").write_text("def handle(user):\n    return user\n")
        (tree / "README.md").write_text("fixture\n")
        rg = run(["rg", "-l", "def handle", str(tree)]).split()
        assert rg == [str(tree / "src/handlers/user_controller.py")], rg
        fd = shutil.which("fd") or "fdfind"
        listing = run([fd, "-t", "f", ".", str(tree)])
        ranked = subprocess.run(["fzf", "--filter", "usrctl", "--scheme=path"], input=listing, text=True,
                                capture_output=True, timeout=30, check=False)
        assert ranked.returncode == 0 and ranked.stdout.splitlines()[0].endswith("user_controller.py"), ranked
        assert json.loads(run(["jq", "-c", "{n: .items | length}", str(write_json(directory))])) == {"n": 2}
        run(["gh", "--version"])
        run(["uv", "venv", "--offline", "--no-project", "--python", sys.executable, str(directory / "venv")])
        assert (directory / "venv/bin/python").exists()
        fixture = directory / "config.yml"
        fixture.write_text('enabled: true\nname: "false"\nitems: [one, two]\n')
        assert json.loads(run(["yq", "-o=json", ".", str(fixture)])) == {"enabled": True, "name": "false", "items": ["one", "two"]}
        script = directory / "example.sh"
        script.write_text('#!/bin/sh\nvalue="hello"\nprintf "%s\\n" "$value"\n')
        assert json.loads(run(["shellcheck", "--format=json1", str(script)]))["comments"] == []
        script.write_text('#!/bin/sh\nvalue=$1\necho $value\n')
        assert any(item["code"] == 2086 for item in json.loads(run(["shellcheck", "--format=json1", str(script)], expected=1))["comments"])
        script.write_text('if true;then\necho ok\nfi\n')
        assert "+if true; then" in run(["shfmt", "-d", str(script)], expected=1)
        script.write_text('if true; then\n\techo ok\nfi\n')
        assert run(["shfmt", "-d", str(script)]) == ""
        source = directory / "structural.py"
        source.write_text('def fixture(value):\n    return eval(value)\n')
        pattern = ["ast-grep", "run", "--pattern", "eval($X)", "--lang", "python", "--json=compact", str(source)]
        assert [match["metaVariables"]["single"]["X"]["text"] for match in json.loads(run(pattern))] == ["value"]
        source.write_text('def fixture(value):\n    return str(value)\n')
        assert json.loads(run(pattern, expected=1)) == []
        workflow = directory / "workflow.yml"
        workflow.write_text('name: fixture\non: push\njobs:\n  check:\n    runs-on: ubuntu-latest\n    steps:\n      - run: printf "ok\\n"\n')
        assert not json.loads(run(["actionlint", "-no-color", "-format", "{{json .}}", str(workflow)]))
        workflow.write_text(workflow.read_text().replace('printf "ok\\n"', 'echo "${{ invalid_context.value }}"'))
        assert json.loads(run(["actionlint", "-no-color", "-format", "{{json .}}", str(workflow)], expected=1))
        completion = run(["glab", "completion", "-s", "bash"])
        completion_file = directory / "glab-completion.sh"
        completion_file.write_text(completion)
        run(["bash", "-n", str(completion_file)])
        if shutil.which("semgrep"):
            rules = directory / "rules.yml"
            rules.write_text('rules:\n  - id: fixture-eval\n    languages: [python]\n    message: fixture marker\n    severity: WARNING\n    pattern: eval(...)\n')
            target = directory / "fixture.py"
            target.write_text('def fixture(value):\n    return eval(value)\n')
            report = json.loads(run(["semgrep", "scan", "--config", str(rules), "--json", "--metrics", "off",
                                     "--disable-version-check", "--no-git-ignore", str(target)]))
            assert len(report["results"]) == 1 and not report["errors"]
            target.write_text('def fixture(value):\n    return str(value)\n')
            report = json.loads(run(["semgrep", "scan", "--config", str(rules), "--json", "--metrics", "off",
                                     "--disable-version-check", "--no-git-ignore", str(target)]))
            assert not report["results"] and not report["errors"]
    print(json.dumps({"scope": "local temporary fixtures; no model calls or authentication", "tools": results}, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
