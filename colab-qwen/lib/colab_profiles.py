#!/usr/bin/env python3
"""Profile rendering, the shared model catalog and additive Pi provider merge; never opens auth.json.

Shared by colab-qwen and vast-llm (each kit installs a copy next to its own catalog.json)."""
from __future__ import annotations

import copy
import fcntl
import hashlib
import json
import os
import re
import shlex
import subprocess
import sys
import tempfile
from collections.abc import Iterator
from contextlib import contextmanager
from pathlib import Path
from typing import Any


def read_object(path: Path) -> dict[str, Any]:
    if not path.exists():
        return {}
    try:
        result = json.loads(path.read_text())
    except (ValueError, OSError):
        raise ValueError(f"Cannot read JSON object: {path} (contents suppressed)") from None
    if not isinstance(result, dict):
        raise ValueError(f"Expected JSON object: {path}")
    return result


CATALOG_NAME = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9._-]*")
CATALOG_REPO = re.compile(r"[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+")


def catalog_path() -> Path:
    """LLM_CATALOG, else the kit's installed copy, else the repository's llm-catalog/catalog.json."""
    if os.environ.get("LLM_CATALOG"):
        return Path(os.environ["LLM_CATALOG"])
    here = Path(__file__).resolve()
    installed = here.parents[1] / "catalog.json"
    return installed if installed.exists() else here.parents[2] / "llm-catalog/catalog.json"


def load_catalog(path: Path | None = None) -> dict[str, Any]:
    """Pinned checkpoints defined once for both kits: repo, revision, files (size + SHA-256), entry, Pi metadata."""
    models = read_object(path or catalog_path()).get("models")
    if not isinstance(models, dict) or not models:
        raise ValueError("LLM catalog: missing models")
    for name, model in models.items():
        files = model.get("files") if isinstance(model, dict) else None
        if not CATALOG_NAME.fullmatch(name) or not CATALOG_REPO.fullmatch(str(model.get("repo", ""))) \
                or not re.fullmatch(r"[0-9a-f]{40}", str(model.get("revision", ""))) or not isinstance(files, list) or not files:
            raise ValueError(f"LLM catalog model {name}: needs repo, pinned revision and files")
        for item in files:
            path = str(item.get("path", ""))
            if path.startswith("/") or ".." in path.split("/") or not re.fullmatch(r"[0-9a-f]{64}", str(item.get("sha256", ""))) \
                    or not isinstance(item.get("bytes"), int) or item["bytes"] <= 0:
                raise ValueError(f"LLM catalog model {name}: invalid file entry")
        if model.get("entry") not in {item["path"] for item in files} or not isinstance(model.get("pi"), dict) \
                or not isinstance(model["pi"].get("name"), str):
            raise ValueError(f"LLM catalog model {name}: entry must be one of its files; Pi metadata with a name required")
    return models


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


def seed_fields(current: dict[str, Any], defaults: dict[str, Any]) -> dict[str, Any]:
    result = copy.deepcopy(current)
    for key, value in defaults.items():
        if key not in result:
            result[key] = copy.deepcopy(value)
        elif isinstance(value, dict) and isinstance(result[key], dict):
            result[key] = seed_fields(result[key], value)
    return result


def merge_models(current: dict[str, Any], desired: dict[str, Any], name: str = "colab") -> dict[str, Any]:
    """Fill missing fields/models of provider NAME, never overwrite local fields or other providers.

    vast-llm reuses this merge for its own `vast` provider."""
    result = copy.deepcopy(current)
    providers = result.setdefault("providers", {})
    if not isinstance(providers, dict):
        raise ValueError("Pi providers must be an object")
    entry = providers.setdefault(name, {})
    if not isinstance(entry, dict):
        raise ValueError(f"Pi {name} provider must be an object")
    models = entry.get("models", [])
    if not isinstance(models, list) or any(not isinstance(m, dict) or not isinstance(m.get("id"), str) for m in models):
        raise ValueError(f"Pi {name} models must have string IDs")
    if len({m["id"] for m in models}) != len(models):
        raise ValueError(f"Duplicate Pi {name} model IDs")
    defaults = {m["id"]: m for m in desired["models"]}
    merged = [seed_fields(model, defaults.pop(model["id"], {})) for model in models]
    merged.extend(defaults.values())
    providers[name] = seed_fields(entry, {k: v for k, v in desired.items() if k != "models"})
    providers[name]["models"] = merged
    return result


def enable_package(settings: dict[str, Any], source: str) -> dict[str, Any]:
    """Return settings with Pi package SOURCE enabled, keeping its position.

    An entry for SOURCE (a resource-filtered object, such as the inactive baseline one) becomes the plain
    enabled source where it stands, duplicates are dropped, and an absent source is appended. Never moving an
    existing entry keeps the colab-qwen and vast-llm components idempotent when installed together."""
    packages = settings.get("packages", [])
    if not isinstance(packages, list):
        raise ValueError("Pi packages must be an array")
    result, seen = [], False
    for item in packages:
        if (item if isinstance(item, str) else item.get("source") if isinstance(item, dict) else None) == source:
            if not seen:
                result.append(source)
            seen = True
        else:
            result.append(item)
    return {**settings, "packages": result if seen else result + [source]}


def allow_models(settings: dict[str, Any], pattern: str) -> dict[str, Any]:
    """Return settings whose existing enabledModels scope also matches PATTERN (a Pi glob like `vast/*`).

    Without an enabledModels list Pi offers every model, so none is created; local entries and order stay."""
    scope = settings.get("enabledModels")
    if scope is None:
        return settings
    if not isinstance(scope, list):
        raise ValueError("Pi enabledModels must be an array")
    return settings if pattern in scope else {**settings, "enabledModels": [*scope, pattern]}


def safe_target(path: Path) -> None:
    """Fail closed on links, including dangling links and ancestor links."""
    if not path.is_absolute():
        raise ValueError("Colab/Pi paths must be absolute")
    for parent in (path, *path.parents):
        if parent.is_symlink():
            raise ValueError(f"Refusing symlinked Colab/Pi path: {parent}")
    if path.exists() and not path.is_file():
        raise ValueError(f"Expected regular file: {path}")


@contextmanager
def configuration_lock(roots: list[Path]) -> Iterator[None]:
    """Serialize our installers/pi-sync; external editors still require one-writer discipline."""
    descriptors = []
    try:
        for root in sorted(set(roots)):
            digest = hashlib.sha256(str(root).encode()).hexdigest()
            lock = Path(tempfile.gettempdir()) / f"colab-qwen-{os.getuid()}-{digest}.lock"
            fd = os.open(lock, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
            descriptors.append(fd)
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise ValueError("Another Colab configuration writer is active; retry later") from None
        yield
    finally:
        for fd in reversed(descriptors):
            os.close(fd)
        # Keep lock inodes: unlinking could split locks between waiting writers.


def fingerprint(path: Path) -> str | None:
    safe_target(path)
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.exists() else None


_UNCHECKED = object()


def write_private(path: Path, content: bytes, mode: int = 0o600, *, expected: str | None | object = _UNCHECKED) -> None:
    safe_target(path)
    if expected is not _UNCHECKED and fingerprint(path) != expected:
        raise ValueError(f"Colab target changed concurrently; retry with one writer: {path}")
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, temporary = tempfile.mkstemp(prefix=".colab-", dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as handle:
            handle.write(content)
            os.fchmod(handle.fileno(), mode)
        if expected is not _UNCHECKED and fingerprint(path) != expected:
            raise ValueError(f"Colab target changed concurrently; retry with one writer: {path}")
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def cancel_job(home: Path, session: str) -> None:
    """Shared shutdown path for both terminal and Pi; never blocks remote stop on failure.

    The Pi job (pi-gpu-common/gpu-job.ts) runs as a mux-job: its record names the run, the mux-job name and the
    backend it started on, so `mux-job stop` reaches it from any terminal of this machine."""
    if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_-]*", session):
        raise ValueError("Invalid Colab session")
    state = home / ".local/state/colab-qwen"
    record = state / f"job-{session}.json"
    safe_target(record)
    if not record.exists():
        return
    info = read_object(record)
    if "run" not in info and isinstance(info.get("session"), str):
        raise ValueError(f"{record} is a record of the former tmux job runner: if that job still runs, end it by hand "
                         "(tmux -L <its session> kill-server), then remove the record")
    task, job, backend = info.get("run", ""), info.get("job", ""), info.get("backend", "")
    if not isinstance(task, str) or not re.fullmatch(rf"colab-qwen-{re.escape(session)}-\d+-\d+", task) \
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
    config = home / ".config/colab-qwen"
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
