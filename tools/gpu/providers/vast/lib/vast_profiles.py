#!/usr/bin/env python3
"""vast-llm profiles: the serving profiles (tools/gpu/lib/serving.py) plus Vast's offer search, ranking and pick.

usage: vast_profiles.py list | env [PROFILE] | manifest PROFILE | pi-sync
       vast_profiles.py search-query PROFILE [MIN_INET_DOWN]   (the offer search, with the bandwidth floor)
       vast_profiles.py offer-table [PROFILE HOURS LIMIT [SAVE [cost|time]]]   (rows on stdin)
       vast_profiles.py pick-offer PROFILE OFFER_ID SAVED   (rows on stdin: the row to rent, as a JSON list)
       vast_profiles.py hf-files REPO REVISION [GLOB...]   (maintainers: file list with sizes and SHA-256)
Never reads Vast or Pi credentials (auth.json, the vastai API key).
"""
from __future__ import annotations

import json
import os
import re
import shlex
import sys
from pathlib import Path
from typing import Any

KIT = Path(__file__).resolve().parents[1]
# The generic layer (tools/gpu/lib): the serving profiles and the additive Pi merge, lock and atomic write every kit's
# pi-sync uses. The bootstrap installs them next to this file; in the checkout they are read from tools/gpu/lib.
sys.path.insert(0, str(KIT / "lib" if (KIT / "lib/serving.py").exists() else KIT.parents[1] / "lib"))
from gpu_common import configuration_lock, fingerprint, merge_models, read_object, write_private  # noqa: E402
import serving  # noqa: E402
from serving import (  # noqa: E402,F401  (vast-llm's profiles are serving profiles: their names stay this module's)
    ALIAS_LABEL, ALIAS_SUFFIX, ARCHS, NAME, NIGHTLY, REPO, RESERVED, SHA, SHA256, VERSION, aliases_valid, env, hf_files,
    host_ram_moe, manifest, provider, runtime, served_names, setup_minutes)

PROFILES = Path(os.environ.get("VAST_LLM_PROFILES") or KIT / "profiles.json")


def load(path: Path = PROFILES, catalog: Path | None = None) -> dict[str, Any]:
    """vast-llm's profiles (VAST_LLM_PROFILES, else the kit's profiles.json) with the shared catalog, validated."""
    return serving.load(path, catalog)




def pi_models(repo: Path, home: Path, port: str) -> dict[str, Any]:
    """The vast provider the installer merges into Pi (tools/gpu/install/kits.toml `models`): the repository's profiles,
    validated (never install profiles the launcher would reject)."""
    return provider(load(repo / "tools/gpu/providers/vast/profiles.json", repo / "tools/gpu/catalog/catalog.json"), port)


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
