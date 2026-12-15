#!/usr/bin/env python3
"""vast-llm profiles: validation, launcher environment, download manifest and additive Pi provider.

usage: vast_profiles.py list | env [PROFILE] | manifest PROFILE | pi-sync
       vast_profiles.py search-query PROFILE [MIN_INET_DOWN]   (the offer search, with the bandwidth floor)
       vast_profiles.py offer-table [PROFILE HOURS LIMIT [SAVE [cost|time]]]   (rows on stdin)
       vast_profiles.py pick-offer PROFILE OFFER_ID SAVED   (rows on stdin: the row to rent, as a JSON list)
       vast_profiles.py hf-files REPO REVISION [GLOB...]   (maintainers: file list with sizes and SHA-256)
Never reads Vast or Pi credentials (auth.json, the vastai API key).
"""
from __future__ import annotations

import fnmatch
import hashlib
import json
import os
import re
import shlex
import sys
import urllib.request
from pathlib import Path
from typing import Any

KIT = Path(__file__).resolve().parents[1]
# The same additive merge, lock and atomic write as colab-llm's pi-sync: the bootstrap installs a copy
# next to this file; in the checkout it is read from tools/gpu/providers/colab/lib.
sys.path[:0] = [str(KIT / "lib"), str(KIT.parent / "colab/lib")]
from colab_profiles import configuration_lock, fingerprint, load_catalog, merge_models, read_object, write_private  # noqa: E402

PROFILES = Path(os.environ.get("VAST_LLM_PROFILES") or KIT / "profiles.json")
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


def load(path: Path = PROFILES, catalog: Path | None = None) -> dict[str, Any]:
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


INET_DOWN = re.compile(r"inet_down\s*>=\s*([0-9]+(?:\.[0-9]+)?)")


def search_query(doc: dict[str, Any], name: str, floor: float | None = None) -> str:
    """The profile's offer query for `offers`, its inet_down raised to the bandwidth floor: FLOOR (Mb/s, 0 = none)
    or else the profile's optional `min_inet_down`. Only the listing is filtered: `up` searches with the plain
    query, so any offer it is given (one listed with --min-net 0 included) stays rentable."""
    query = doc["profiles"][name]["offer"]
    floor = doc["profiles"][name].get("min_inet_down", 0) if floor is None else floor
    if floor <= 0:
        return query
    current = INET_DOWN.search(query)
    if current and float(current.group(1)) >= floor:
        return query
    term = f"inet_down>={floor:g}"
    return INET_DOWN.sub(term, query, count=1) if current else f"{query} {term}"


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


def download_cost(doc: dict[str, Any], name: str, row: dict[str, Any]) -> float:
    """USD the host bills to download the profile's model once: Vast prices inbound traffic per GB
    (`inet_down_cost`, 0 to ~0.03 $/GB live). 55.6 GB of BF16 weights cost ~1.9 $ on a 10-minute rental (November 2026)."""
    gb = sum(item["bytes"] for item in doc["models"][doc["profiles"][name]["model"]]["files"]) / 1e9
    return gb * (row.get("inet_down_cost") or 0)


def container_ram_gb(row: dict[str, Any]) -> float:
    """The container's share of host RAM: Vast lists the host's `cpu_ram` (MB) and the rented share `gpu_frac`,
    the same share that makes `cpu_cores_effective` (a 1-GPU slice of a 4-GPU host gets about a quarter)."""
    return (row.get("cpu_ram") or 0) / 1024 * (row.get("gpu_frac") or 1)


def min_container_ram(doc: dict[str, Any] | None, name: str) -> int:
    """The profile's `min_container_ram_gb` (0 = none). The offer query's `cpu_ram>=` filters the host's RAM, not
    the container's share of it: a profile that keeps a large table in host RAM requires the share itself."""
    return (doc or {}).get("profiles", {}).get(name, {}).get("min_container_ram_gb") or 0


def ram_ok(row: dict[str, Any], minimum: float) -> bool:
    """The offer gives the container at least MINIMUM GB (no minimum: always). Unknown cpu_ram counts as 0."""
    return not minimum or container_ram_gb(row) >= minimum


def offer_table(rows: Any, doc: dict[str, Any] | None = None, name: str = "", hours: float = 0, limit: int = 0,
                by: str = "cost") -> str:
    """Format `vastai search offers --raw` rows. With a profile, READY is the estimated minutes from `up` until the
    model answers and the rows are ranked by the estimated cost of that setup + HOURS of use (BY cost) or by READY
    (BY time), each breaking the other's ties; profiles with experts in host RAM add PCIe bandwidth and RAM."""
    if not isinstance(rows, list):
        raise ValueError("Unexpected vastai search output")
    if by not in ("cost", "time"):
        raise ValueError("Rank offers by cost or time")
    estimated = doc is not None and name in doc.get("profiles", {})
    minimum = min_container_ram(doc, name) if estimated else 0
    ram_column = estimated and (host_ram_moe(doc, name) or minimum > 0)
    moe = estimated and host_ram_moe(doc, name)
    hidden = sum(not ram_ok(row, minimum) for row in rows)
    rows = [row for row in rows if ram_ok(row, minimum)]
    if estimated:
        for row in rows:
            row["_setup"] = setup_minutes(doc, name, row.get("inet_down") or 0, row.get("cpu_cores_effective") or 0)
            row["_download"] = download_cost(doc, name, row)
            row["_cost"] = (row.get("dph_total") or 0) * (row["_setup"] / 60 + hours) + row["_download"]
        rows = sorted(rows, key=(lambda r: (r["_setup"], r["_cost"])) if by == "time" else (lambda r: (r["_cost"], r["_setup"])))
    rows = rows[:limit] if limit else rows
    head = (f"{'OFFER':>10}" + (f" {'READY':>6} {f'$ +{hours:g}h':>8} {'$ DL':>5}" if estimated else "")
            + f" {'GPUS':>4} {'GPU':14} {'GB/GPU':>6} {'$/h':>7} {'NET Mb/s':>8} {'REL':>5} {'CUDA':>5} {'CPU':>4}"
            + (f" {'PCIe GB/s':>9}" if moe else "") + (f" {'RAM GB':>6}" if ram_column else ""))
    lines = [head + "  WHERE"]
    for row in rows:
        line = f"{row.get('id', '?'):>10}"
        if estimated:
            line += f" {row['_setup']:>4.0f}m {row['_cost']:>8.2f} {row['_download']:>5.2f}"
        line += (f" {row.get('num_gpus', '?'):>4} {str(row.get('gpu_name', '?'))[:14]:14} "
                 f"{(row.get('gpu_ram') or 0) / 1024:>6.0f} {row.get('dph_total') or 0:>7.3f} "
                 f"{row.get('inet_down') or 0:>8.0f} {row.get('reliability') or 0:>5.3f} {row.get('cuda_max_good') or 0:>5} "
                 f"{row.get('cpu_cores_effective') or 0:>4.0f}")
        if moe:
            line += f" {row.get('pcie_bw') or 0:>9.1f}"
        if ram_column:
            line += f" {container_ram_gb(row):>6.0f}"
        lines.append(f"{line}  {row.get('geolocation') or '?'}")
    if hidden:
        lines.append(f"({hidden} offers hidden: the container's RAM share, cpu_ram x gpu_frac, is under the "
                     f"profile's {minimum} GB)")
    return "\n".join(lines)


def remember_offers(rows: list[dict[str, Any]], name: str) -> dict[str, Any]:
    """What `up` needs to recognise an offer that Vast re-listed under another ID: machine and price, per profile."""
    return {"profile": name, "offers": {str(row["id"]): {"machine_id": row.get("machine_id"), "dph_total": row.get("dph_total")}
                                        for row in rows if row.get("id") is not None}}


def pick_offer(rows: Any, offer_id: int, name: str, saved: dict[str, Any] | None,
               min_ram_gb: float = 0) -> tuple[dict[str, Any] | None, str]:
    """The row to rent: OFFER_ID itself or, when it is no longer listed, the cheapest offer on the same machine at
    no more than the price `offers` showed. A machine with several GPUs has several offers and the search shows
    one or another of them (two offer IDs on one machine ID were seen alternating). Offers whose container RAM
    share is under MIN_RAM_GB are never picked. Returns (row or None, note)."""
    if not isinstance(rows, list):
        raise ValueError("Unexpected vastai search output")
    small = [row for row in rows if row.get("id") == offer_id and not ram_ok(row, min_ram_gb)]
    if small:
        return None, (f"offer {offer_id} gives the container about {container_ram_gb(small[0]):.0f} GB of RAM "
                      f"(cpu_ram x gpu_frac), under the {min_ram_gb:g} GB profile {name} needs")
    rows = [row for row in rows if ram_ok(row, min_ram_gb)]
    for row in rows:
        if row.get("id") == offer_id:
            return row, ""
    seen = (saved or {}).get("offers", {}).get(str(offer_id)) if (saved or {}).get("profile") == name else None
    if not seen or seen.get("machine_id") is None or seen.get("dph_total") is None:
        return None, ""
    same = [row for row in rows if row.get("machine_id") == seen["machine_id"]
            and row.get("dph_total") is not None and row["dph_total"] <= seen["dph_total"] + 1e-9]
    if not same:
        return None, ""
    row = min(same, key=lambda r: r["dph_total"])
    return row, (f"offer {offer_id} is now listed as offer {row['id']} on the same machine {seen['machine_id']}: "
                 f"${row['dph_total']:.3f}/h (was ${seen['dph_total']:.3f}/h)")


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


def pi_sync(doc: dict[str, Any]) -> None:
    home = Path.home()
    agent = Path(os.environ.get("PI_CODING_AGENT_DIR") or home / ".pi/agent").expanduser()
    target = agent / "models.json"
    with configuration_lock([agent]):
        before = fingerprint(target)
        current = read_object(target)
        merged = merge_models(current, provider(doc, os.environ.get("VAST_LLM_PORT", "18081")), name="vast")
        if current != merged:
            write_private(target, (json.dumps(merged, indent=2) + "\n").encode(), expected=before)
    print("Pi vast provider synchronized (existing values preserved)")


def main() -> None:
    command = sys.argv[1] if len(sys.argv) > 1 else ""
    if command == "hf-files":
        for item in hf_files(sys.argv[2], sys.argv[3], sys.argv[4:]):
            print(json.dumps(item))
        return
    if command == "offer-table":  # offer-table [PROFILE HOURS LIMIT [SAVE [cost|time]]]
        rows = json.load(sys.stdin)
        if len(sys.argv) > 2:
            by = sys.argv[6] if len(sys.argv) > 6 else "cost"
            print(offer_table(rows, load(), sys.argv[2], float(sys.argv[3]), int(sys.argv[4]), by))
            if len(sys.argv) > 5:
                Path(sys.argv[5]).write_text(json.dumps(remember_offers(rows, sys.argv[2])))
        else:
            print(offer_table(rows))
        return
    if command == "pick-offer":  # pick-offer PROFILE OFFER_ID SAVED
        try:
            saved = json.loads(Path(sys.argv[4]).read_text())
        except (OSError, ValueError):
            saved = None
        row, note = pick_offer(json.load(sys.stdin), int(sys.argv[3]), sys.argv[2], saved, min_container_ram(load(), sys.argv[2]))
        if note:
            print(f"[vast-llm] {note}", file=sys.stderr)
        print(json.dumps([row] if row else []))
        return
    doc = load()
    if command == "list":
        for name, p in doc["profiles"].items():
            mark = "*" if name == doc["default"] else " "
            print(f"{mark} {name:18} {p['slots']} x {p['ctx_per_slot']:>7}  {p['model']:20} {p.get('description', '')}")
    elif command == "env":
        name = sys.argv[2] if len(sys.argv) > 2 else doc["default"]
        for key, value in env(doc, name).items():
            print(f"{key}={shlex.quote(value)}")
    elif command == "search-query":  # search-query PROFILE [MIN_INET_DOWN]
        if sys.argv[2] not in doc["profiles"]:
            raise ValueError(f"Unknown vast-llm profile {sys.argv[2]}")
        print(search_query(doc, sys.argv[2], float(sys.argv[3]) if len(sys.argv) > 3 and sys.argv[3] else None))
    elif command == "manifest":
        print(json.dumps(manifest(doc, sys.argv[2]), indent=2))
    elif command == "setup-minutes":  # setup-minutes PROFILE INET_DOWN_MBPS [CPU_CORES]
        print(round(setup_minutes(doc, sys.argv[2], float(sys.argv[3]), float(sys.argv[4]) if len(sys.argv) > 4 else 0)))
    elif command == "pi-sync":
        pi_sync(doc)
    else:
        raise ValueError("Expected list, env, manifest, search-query, offer-table, pick-offer, pi-sync, hf-files or setup-minutes")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, KeyError) as error:
        sys.exit(str(error))
