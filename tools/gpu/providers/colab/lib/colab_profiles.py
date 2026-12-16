#!/usr/bin/env python3
"""colab-llm's profiles: rendering, its Pi provider and the job cancellation; never opens auth.json.

The catalog, the Pi merge and the safe writes are the generic layer's (tools/gpu/lib/gpu_common.py, installed next to
this file); they are imported here under their former names, which the kit's callers use."""
from __future__ import annotations

import json
import os
import re
import shlex
import subprocess
import sys
from pathlib import Path
from typing import Any

# Installed, gpu_common.py sits next to this file; in the checkout it is the generic layer's (tools/gpu/lib).
_LIB = Path(__file__).resolve().parent
sys.path.insert(0, str(_LIB if (_LIB / "gpu_common.py").exists() else _LIB.parents[2] / "lib"))
from gpu_common import (  # noqa: E402,F401  (re-exported: the kit's pi-sync and the installer's lock use these names)
    allow_models, catalog_path, configuration_lock, fingerprint, load_catalog, merge_models, read_object, safe_target,
    seed_fields, write_private)


def load_profiles(path: Path, catalog: Path | None = None) -> dict[str, Any]:
    document = read_object(path)
    profiles = document.get("profiles")
    if not isinstance(profiles, dict) or not profiles or document.get("default") not in profiles:
        raise ValueError("Invalid Colab profiles/default")
    if any(isinstance(p, dict) and "model" in p for p in profiles.values()):
        models = load_catalog(catalog)
        for profile in profiles.values():
            if isinstance(profile, dict) and "model" in profile:
                # A catalog reference brings repo, revision and Pi metadata; the profile's own pi fields win.
                model = models.get(profile["model"])
                if model is None:
                    raise ValueError(f"Unknown catalog model {profile['model']}")
                profile.update(repo=model["repo"], revision=model["revision"],
                               pi={**model["pi"], **(profile.get("pi") or {})})
    for name, profile in profiles.items():
        if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._-]*", name) or not isinstance(profile, dict):
            raise ValueError("Invalid Colab profile name/object")
        if not re.fullmatch(r"[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+", str(profile.get("repo", ""))):
            raise ValueError("Invalid Colab model repo")
        template = profile.get("chat_template_repo", "")
        if template and not re.fullmatch(r"[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+", str(template)):
            raise ValueError("Invalid Colab chat template repo")
        if profile.get("gpu") not in {"T4", "A100", "G4"}:
            raise ValueError("Invalid Colab GPU")
        if not isinstance(profile.get("max_len"), int) or profile["max_len"] <= 0:
            raise ValueError("Invalid Colab context length")
        if not isinstance(profile.get("pi"), dict):
            raise ValueError("Invalid Colab Pi metadata")
        if profile.get("revision") is not None and not re.fullmatch(r"[0-9a-f]{40}", str(profile["revision"])):
            raise ValueError("Invalid Colab model revision")
        args = profile.get("vllm_args", [])
        if not isinstance(args, list) or any(not isinstance(arg, str) for arg in args):
            raise ValueError("Invalid Colab vLLM arguments")
    return document


def provider(document: dict[str, Any], port: str) -> dict[str, Any]:
    if not port.isdigit() or not 1 <= int(port) <= 65535:
        raise ValueError("Invalid COLAB_LLM_PORT")
    models = [{**p["pi"], "id": name, "contextWindow": p["max_len"]}
              for name, p in document["profiles"].items()]
    return {"baseUrl": f"http://127.0.0.1:{port}/v1", "api": "openai-completions",
            "apiKey": "colab", "models": models}


def pi_models(repo: Path, home: Path, port: str) -> dict[str, Any]:
    """The colab provider the installer merges into Pi (tools/gpu/install/kits.toml `models`): the user's profiles
    once seeded, else the shipped ones, with the repository's catalog."""
    config = home / ".config/colab-llm/profiles.json"
    source = config if config.exists() else repo / "tools/gpu/providers/colab/profiles.json"
    return provider(load_profiles(source, repo / "tools/gpu/catalog/catalog.json"), port)


def cancel_job(home: Path, session: str) -> None:
    """Shared shutdown path for both terminal and Pi; never blocks remote stop on failure.

    The Pi job (pi-gpu-common/gpu-job.ts) runs as a mux-job: its record names the run, the mux-job name and the
    backend it started on, so `mux-job stop` reaches it from any terminal of this machine."""
    if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_-]*", session):
        raise ValueError("Invalid Colab session")
    state = home / ".local/state/colab-llm"
    record = state / f"job-{session}.json"
    safe_target(record)
    if not record.exists():
        return
    info = read_object(record)
    if "run" not in info and isinstance(info.get("session"), str):
        raise ValueError(f"{record} is a record of the former tmux job runner: if that job still runs, end it by hand "
                         "(tmux -L <its session> kill-server), then remove the record")
    task, job, backend = info.get("run", ""), info.get("job", ""), info.get("backend", "")
    if not isinstance(task, str) or not re.fullmatch(rf"colab-llm-{re.escape(session)}-\d+-\d+", task) \
            or not isinstance(job, str) or not re.fullmatch(r"colab-[a-z0-9-]{1,22}", job) or backend not in ("rex", "herdr"):
        raise ValueError("Invalid recorded Colab task; inspect local state before retrying")
    write_private(state / f"cancel-{task}", b"cancel\n")
    # A job that never started leaves its environment snapshot: it goes with the record.
    (state / "env" / task).unlink(missing_ok=True)
    tool = home / ".local/bin/mux-job"
    try:
        result = subprocess.run([str(tool) if tool.exists() else "mux-job", "stop", job], capture_output=True,
                                text=True, timeout=60, check=False, env={**os.environ, "MUX_BACKEND": backend})
        # A job mux-job no longer knows (cleaned or pruned) is over too.
        cancelled = result.returncode == 0 or "no such job" in result.stdout
    except (OSError, subprocess.TimeoutExpired):
        cancelled = False
    if cancelled:
        record.unlink()
    else:
        print("Local deletion not confirmed: record and markers kept; retry stop and check every Colab session.")


def main() -> None:
    home = Path.home()
    command = sys.argv[1]
    if command == "cancel-job":
        cancel_job(home, sys.argv[2])
        return
    config = home / ".config/colab-llm"
    document = load_profiles(config / "profiles.json")
    if command == "pi-sync":
        agent = Path(os.environ.get("PI_CODING_AGENT_DIR") or home / ".pi/agent").expanduser()
        target = agent / "models.json"
        with configuration_lock([agent]):
            before = fingerprint(target)
            current = read_object(target)
            if fingerprint(target) != before:
                raise ValueError("Pi models changed concurrently; retry with one writer")
            merged = merge_models(current, provider(document, os.environ.get("COLAB_LLM_PORT", "18000")))
            if current != merged:
                write_private(target, (json.dumps(merged, indent=2) + "\n").encode(), expected=before)
        print("Pi colab provider synchronized (existing values preserved)")
        return
    if command == "list":
        for name, p in document["profiles"].items():
            mark = "*" if name == document["default"] else " "
            print(f"{mark} {name:32} {p['gpu']:5} ctx {p['max_len']:>7}  {p['repo']}")
        return
    if command != "env":
        raise ValueError("Expected list, env or pi-sync")
    name = sys.argv[2] if len(sys.argv) > 2 else document["default"]
    if name not in document["profiles"]:
        raise ValueError("Unknown Colab profile")
    p = document["profiles"][name]
    vals = {"PROFILE": name, "REPO": p["repo"], "GPU": p["gpu"], "SERVED": name,
            "MAX_LEN": str(p["max_len"]),
            "VLLM_ARGS": " ".join(shlex.quote(a) for a in p.get("vllm_args", [])),
            "HF_INCLUDE": " ".join(p.get("download_include", [])),
            "HF_REVISION": p.get("revision") or "",
            "CHAT_TEMPLATE_REPO": p.get("chat_template_repo", "")}
    for key, value in vals.items():
        print(f"{key}={shlex.quote(value)}")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError) as error:
        sys.exit(str(error))
