#!/usr/bin/env python3
"""The serving profiles (the generic layer, tools/gpu/lib): one model of the shared catalog served by llama.cpp or
vLLM on a rented GPU machine, as the shared instance scripts (tools/gpu/remote) run it. vast-llm's profiles.json is
written in this format, and azure-llm serves those same profiles on its own VM sizes; each provider adds only how it
finds its machine (Vast's offer search, Azure's VM sizes). Validation, the launcher environment, the download manifest,
the Pi models of a provider and the setup estimate; never reads a credential.
"""
from __future__ import annotations

import fnmatch
import hashlib
import json
import os
import re
import shlex
import urllib.request
from pathlib import Path
from typing import Any

from gpu_common import load_catalog, read_object

NAME = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9._-]*")
REPO = re.compile(r"[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+")
SHA = re.compile(r"[0-9a-f]{40}")
SHA256 = re.compile(r"[0-9a-f]{64}")
VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+")
# A vLLM nightly built from one commit of main (wheels.vllm.ai/<commit>), e.g. 0.35.0rc1.dev305+g68a112a42.
NIGHTLY = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+(?:rc[0-9]+)?\.dev[0-9]+\+g([0-9a-f]{7,40})")
# A Pi alias of a vLLM profile: an extra served name <served>-<suffix> with its own (smaller or equal) Pi window.
ALIAS_SUFFIX = re.compile(r"[a-z0-9]{1,16}")
# Plain words separated by single spaces, at most 32 characters (no leading, trailing or doubled spaces).
ALIAS_LABEL = re.compile(r"(?=.{1,32}\Z)[A-Za-z][A-Za-z0-9]*(?: [A-Za-z0-9]+)*")
ARCHS = re.compile(r"(?:[5-9][0-9]|1[0-2][0-9])(?:;(?:[5-9][0-9]|1[0-2][0-9]))*")
# The server args are passed to the server as is; the launcher owns these flags.
RESERVED = {
    "llama.cpp": {"-m", "--model", "--host", "--port", "--alias", "-c", "--ctx-size", "-np", "--parallel", "-ngl", "--n-gpu-layers"},
    "vllm": {"--model", "--host", "--port", "--served-model-name", "--max-model-len", "--max-num-seqs",
             "--tensor-parallel-size", "-tp"},
}


def load(path: Path, catalog: Path | None = None) -> dict[str, Any]:
    """Profiles plus the shared model catalog (tools/gpu/catalog/catalog.json), validated together."""
    doc = read_object(path)
    if "models" in doc:
        raise ValueError("vast-llm profiles: models live in the shared catalog (tools/gpu/catalog/catalog.json)")
    doc["models"] = load_catalog(catalog)
    for key in ("runtimes", "models", "profiles"):
        if not isinstance(doc.get(key), dict) or not doc[key]:
            raise ValueError(f"vast-llm profiles: missing {key}")
    if doc.get("default") not in doc["profiles"]:
        raise ValueError("vast-llm profiles: invalid default")
    if not re.fullmatch(r"[a-z0-9./_-]+:[a-zA-Z0-9._-]+", str(doc.get("image", ""))):
        raise ValueError("vast-llm profiles: invalid image")
    for name, runtime in doc["runtimes"].items():
        kind = runtime.get("kind")
        if not NAME.fullmatch(name) or kind not in RESERVED:
            raise ValueError(f"vast-llm runtime {name}: kind must be llama.cpp or vllm")
        if kind == "llama.cpp" and (not str(runtime.get("url", "")).startswith("https://github.com/")
                                    or not SHA.fullmatch(str(runtime.get("commit", "")))):
            raise ValueError(f"vast-llm runtime {name}: needs a GitHub url and a full commit")
        if kind == "vllm" and not VERSION.fullmatch(str(runtime.get("uv", ""))):
            raise ValueError(f"vast-llm runtime {name}: needs pinned vllm and uv versions")
        if kind != "vllm" and ("wheels" in runtime or "wheels_sha256" in runtime):
            raise ValueError(f"vast-llm runtime {name}: wheels and wheels_sha256 are for vLLM runtimes only")
        if kind == "vllm" and "wheels" not in runtime:
            if not VERSION.fullmatch(str(runtime.get("version", ""))) or "wheels_sha256" in runtime:
                raise ValueError(f"vast-llm runtime {name}: needs pinned vllm and uv versions")
        if kind == "vllm" and "wheels" in runtime:
            # A release not yet on PyPI: the nightly wheel of one full commit, whose local version names it and whose bytes are pinned.
            nightly = NIGHTLY.fullmatch(str(runtime.get("version", "")))
            wheels = runtime["wheels"]
            wheels_sha256 = runtime.get("wheels_sha256")
            if not (isinstance(wheels, str) and SHA.fullmatch(wheels) and nightly and wheels.startswith(nightly[1])
                    and isinstance(wheels_sha256, str) and SHA256.fullmatch(wheels_sha256)):
                raise ValueError(f"vast-llm runtime {name}: wheels needs a full commit, the nightly version built from it and a 64-hex wheels_sha256")
    for name, profile in doc["profiles"].items():
        if not NAME.fullmatch(name):
            raise ValueError(f"vast-llm profile {name}: invalid name")
        if profile.get("model") not in doc["models"] or profile.get("runtime") not in doc["runtimes"]:
            raise ValueError(f"vast-llm profile {name}: unknown model or runtime")
        kind = doc["runtimes"][profile["runtime"]]["kind"]
        if kind == "llama.cpp" and not ARCHS.fullmatch(str(profile.get("cuda_arch", ""))):
            raise ValueError(f"vast-llm profile {name}: cuda_arch must be one or more of 50..129, ';'-separated")
        for key in ("disk_gb", "ctx_per_slot", "slots"):
            if not isinstance(profile.get(key), int) or isinstance(profile[key], bool) or profile[key] <= 0:
                raise ValueError(f"vast-llm profile {name}: invalid {key}")
        if not isinstance(profile.get("offer"), str) or not profile["offer"].strip():
            raise ValueError(f"vast-llm profile {name}: invalid offer query")
        floor = profile.get("min_inet_down")
        if floor is not None and (not isinstance(floor, int) or isinstance(floor, bool) or floor <= 0):
            raise ValueError(f"vast-llm profile {name}: min_inet_down must be a positive whole Mb/s")
        ram = profile.get("min_container_ram_gb")
        if ram is not None and (not isinstance(ram, int) or isinstance(ram, bool) or ram <= 0):
            raise ValueError(f"vast-llm profile {name}: min_container_ram_gb must be a positive whole GB")
        args = profile.get("server_args", [])
        if not isinstance(args, list) or any(not isinstance(a, str) for a in args) or RESERVED[kind] & set(args):
            raise ValueError(f"vast-llm profile {name}: invalid server_args")
        model_gb = sum(item["bytes"] for item in doc["models"][profile["model"]]["files"]) / 1e9
        if profile["disk_gb"] < model_gb + 20:
            raise ValueError(f"vast-llm profile {name}: disk_gb leaves no room for the build")
        server_env = profile.get("server_env", {})
        if not isinstance(server_env, dict) or any(not re.fullmatch(r"[A-Z][A-Z0-9_]*", str(k))
                                                   or not re.fullmatch(r"[A-Za-z0-9._:-]+", str(v)) for k, v in server_env.items()):
            raise ValueError(f"vast-llm profile {name}: server_env must map UPPER_CASE names to plain values")
        served = profile.get("served", profile["model"])
        if not isinstance(served, str) or not NAME.fullmatch(served):
            raise ValueError(f"vast-llm profile {name}: invalid served name")
        aliases_valid(name, profile, kind)
    # A served name (the model id in Pi) belongs to one model only; an alias is never another profile's base name.
    # Profiles sharing a served name are one Pi model on other hardware: they declare identical pi_aliases (or
    # none), so every alias name has one label and window, and every server of that name answers to it.
    owners: dict[str, str] = {}
    aliases: dict[str, Any] = {}
    bases = {profile.get("served", profile["model"]) for profile in doc["profiles"].values()}
    for profile in doc["profiles"].values():
        for served in served_names(profile):
            if owners.setdefault(served, profile["model"]) != profile["model"]:
                raise ValueError(f"vast-llm served name {served} is used by two models")
        base = served_names(profile)[0]
        if aliases.setdefault(base, profile.get("pi_aliases")) != profile.get("pi_aliases"):
            raise ValueError(f"vast-llm profiles serving {base} must declare identical pi_aliases")
        for alias in served_names(profile)[1:]:
            if alias in bases:
                raise ValueError(f"vast-llm alias {alias} is also a profile's served name")
    return doc


def aliases_valid(name: str, profile: dict[str, Any], kind: str) -> None:
    """`pi_aliases`: extra names the same server answers to, each a Pi model with its own window (e.g. an
    orchestrator at 1M and lanes at 256k that Pi compacts earlier). vLLM only: it serves every
    `--served-model-name` and rejects other request model names; llama-server's `--alias` takes one name."""
    if "pi_aliases" not in profile:
        return
    aliases = profile["pi_aliases"]
    if kind != "vllm":
        raise ValueError(f"vast-llm profile {name}: pi_aliases need a vLLM runtime")
    if not isinstance(aliases, list) or not aliases:
        raise ValueError(f"vast-llm profile {name}: pi_aliases must be a non-empty list")
    for alias in aliases:
        if not isinstance(alias, dict) or set(alias) != {"suffix", "label", "context_window"}:
            raise ValueError(f"vast-llm profile {name}: each pi_alias needs exactly suffix, label and context_window")
        window = alias["context_window"]
        if (not isinstance(alias["suffix"], str) or not ALIAS_SUFFIX.fullmatch(alias["suffix"])
                or not isinstance(alias["label"], str) or not ALIAS_LABEL.fullmatch(alias["label"])):
            raise ValueError(f"vast-llm profile {name}: pi_alias suffix must be 1-16 of [a-z0-9], label 1-32 characters "
                             "of plain words separated by single spaces")
        if not isinstance(window, int) or isinstance(window, bool) or not 1024 <= window <= profile["ctx_per_slot"]:
            raise ValueError(f"vast-llm profile {name}: pi_alias context_window must be 1024..ctx_per_slot")
    if len({alias["suffix"] for alias in aliases}) != len(aliases):
        raise ValueError(f"vast-llm profile {name}: duplicate pi_alias suffix")


def served_names(profile: dict[str, Any]) -> list[str]:
    """The profile's served name, then one <served>-<suffix> per Pi alias."""
    served = profile.get("served", profile["model"])
    return [served] + [f"{served}-{alias['suffix']}" for alias in profile.get("pi_aliases") or []]


def runtime(doc: dict[str, Any], profile: dict[str, Any]) -> tuple[str, dict[str, str]]:
    name = os.environ.get("VAST_LLM_RUNTIME") or profile["runtime"]
    kind = doc["runtimes"][profile["runtime"]]["kind"]
    choices = [n for n, r in doc["runtimes"].items() if r["kind"] == kind]
    if name not in choices:  # a GGUF never switches to vLLM or back: only same-kind runtimes
        raise ValueError(f"Unknown VAST_LLM_RUNTIME {name} for this profile; choose: {', '.join(choices)}")
    return name, doc["runtimes"][name]


def env(doc: dict[str, Any], name: str) -> dict[str, str]:
    if name not in doc["profiles"]:
        raise ValueError(f"Unknown vast-llm profile {name}")
    p = doc["profiles"][name]
    model = doc["models"][p["model"]]
    runtime_name, rt = runtime(doc, p)
    return {"PROFILE": name, "SERVED": p.get("served", p["model"]), "SERVED_ALIASES": " ".join(served_names(p)[1:]), "IMAGE": doc["image"], "DISK_GB": str(p["disk_gb"]),
            "OFFER_QUERY": p["offer"], "CUDA_ARCH": p.get("cuda_arch", ""),
            "RUNTIME": runtime_name, "RUNTIME_KIND": rt["kind"], "RUNTIME_URL": rt.get("url", ""),
            "RUNTIME_COMMIT": rt.get("commit", ""), "VLLM_VERSION": rt.get("version", ""), "UV_VERSION": rt.get("uv", ""),
            "VLLM_WHEELS": rt.get("wheels", ""), "VLLM_WHEEL_SHA256": rt.get("wheels_sha256", ""),
            "MODEL_REPO": model["repo"], "MODEL_REVISION": model["revision"], "MODEL_ENTRY": model["entry"],
            "MODEL_BYTES": str(sum(item["bytes"] for item in model["files"])),
            "CTX": str(p["ctx_per_slot"] * p["slots"]), "CTX_PER_SLOT": str(p["ctx_per_slot"]), "SLOTS": str(p["slots"]),
            "SERVER_ARGS": " ".join(shlex.quote(a) for a in p["server_args"]),
            "SERVER_ENV": " ".join(f"{k}={v}" for k, v in p.get("server_env", {}).items())}


def manifest(doc: dict[str, Any], name: str) -> dict[str, Any]:
    model = doc["models"][doc["profiles"][name]["model"]]
    return {"repository": model["repo"], "revision": model["revision"], "files": model["files"]}


def provider(doc: dict[str, Any], port: str, host: str = "Vast") -> dict[str, Any]:
    if not port.isdigit() or not 1 <= int(port) <= 65535:
        raise ValueError("Invalid VAST_LLM_PORT")
    # One Pi model per served name: a long-context profile serves its own name (e.g. <model>-1m) so Pi
    # knows the larger window; each name gets the smallest per-slot window its profiles serve. A Pi alias
    # (<served>-<suffix>) is one more name of the same server, with its own window and label.
    windows: dict[str, int] = {}
    owners: dict[str, str] = {}
    labels: dict[str, str] = {}
    for p in doc["profiles"].values():
        names = served_names(p)
        for served, window, label in [(names[0], p["ctx_per_slot"], "")] + [
                (alias_name, a["context_window"], a["label"]) for alias_name, a in zip(names[1:], p.get("pi_aliases") or [])]:
            windows[served] = min(windows.get(served, window), window)
            owners[served] = p["model"]
            labels[served] = label
    models = []
    for served, window in windows.items():
        pi = doc["models"][owners[served]]["pi"]
        size = "" if served == owners[served] and not labels[served] else f" {window // 1_000_000}M" if window >= 1_000_000 else f" {window // 1024}k"
        name = f"{pi['name']} ({host}){' ' + labels[served] if labels[served] else ''}{size}"
        models.append({**pi, "name": name, "id": served, "contextWindow": window})
    # The key is not access control: the server binds loopback on the VM and is reached only via the tunnel.
    return {"baseUrl": f"http://127.0.0.1:{port}/v1", "api": "openai-completions", "apiKey": "local", "models": models}


def host_ram_moe(doc: dict[str, Any], name: str) -> bool:
    """MoE experts kept in host RAM (`--cpu-moe`/`--n-cpu-moe`): PCIe bandwidth and container RAM drive prefill and fit."""
    return bool({"--cpu-moe", "--n-cpu-moe"} & set(doc["profiles"][name]["server_args"]))


def setup_minutes(doc: dict[str, Any], name: str, inet_down_mbps: float, cpu_cores: float = 0) -> float:
    """Rough paid minutes from `up` until the model answers: instance boot, then download + checksums in parallel
    with the build or vLLM install, then loading. Calibrated on real runs (swift-nvfp4-1xa100 at 859 Mb/s: 11.4 min;
    GLM 200 GB at ~16 Gb/s: model ready ~6.5 min after the instance ran); a planning estimate, not a promise.
    llama.cpp is built for the rented GPU's arch only, ~110 CPU-minutes: CPU_CORES is the offer's effective cores
    (`cpu_cores_effective`, the container's share; unknown counts as 32). swift-q8-1x48gb on 4.6 cores built only
    51% of two archs in 22 min."""
    p = doc["profiles"][name]
    kind = doc["runtimes"][p["runtime"]]["kind"]
    gb = sum(item["bytes"] for item in doc["models"][p["model"]]["files"]) / 1e9
    boot = 2.5  # rent -> running -> ssh
    download = gb * 8000 / max(inet_down_mbps, 1) / 60 * 1.2 + gb / 180  # 20% protocol slack + parallel hashing
    prepare = 4.5 if kind == "vllm" else 110 / max(min(cpu_cores or 32, 32), 1)  # setup.sh caps make -j at 32
    load = gb / 120 + (4 if kind == "vllm" else 1)  # disk to GPUs, plus vLLM's compile, graph capture and JIT
    return boot + max(download, prepare) + load


def hf_files(repo: str, revision: str, globs: list[str]) -> list[dict[str, Any]]:
    """Files of REPO at REVISION (all but .gitattributes and *.md, or those matching GLOBs) with size and SHA-256.

    LFS files carry their SHA-256 in the Hub API; small non-LFS files are downloaded and hashed."""
    if not REPO.fullmatch(repo) or not SHA.fullmatch(revision):
        raise ValueError("hf-files needs ORG/REPO and a full 40-character revision")
    base = "https://huggingface.co"
    with urllib.request.urlopen(f"{base}/api/models/{repo}/tree/{revision}?recursive=true", timeout=60) as r:
        tree = [item for item in json.load(r) if item.get("type") == "file"]
    selected = [item for item in tree if (any(fnmatch.fnmatch(item["path"], g) for g in globs) if globs
                else item["path"] != ".gitattributes" and not item["path"].endswith(".md"))]
    files = []
    for item in sorted(selected, key=lambda i: i["path"]):
        lfs = item.get("lfs")
        if lfs:
            files.append({"path": item["path"], "bytes": lfs["size"], "sha256": lfs["oid"]})
            continue
        with urllib.request.urlopen(f"{base}/{repo}/resolve/{revision}/{item['path']}", timeout=60) as r:
            data = r.read()
        files.append({"path": item["path"], "bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()})
    return files
