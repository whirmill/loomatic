#!/usr/bin/env python3
"""azure-llm profiles, the pinned subscription, Retail prices, cloud-init and the additive Pi provider.

An Azure profile names a validated vast-llm profile (model, runtime, server flags, context and slots come from it,
unchanged) and the Azure VM sizes that run it. Nothing here calls Azure with credentials: prices come from the public
Retail Prices API, and the az outputs the launcher fetches arrive on stdin.

usage: azure_profiles.py list | env PROFILE [SIZE] | manifest PROFILE | pi-sync | rg-name PROFILE
       azure_profiles.py config                       the pinned subscription (and region) as shell assignments
       azure_profiles.py check-account                `az account show -o json` on stdin: the pinned one, never production
       azure_profiles.py offers [PROFILE] [HOURS]     live Retail prices of the profile's sizes, spot and on-demand
       azure_profiles.py price PROFILE SIZE spot|regular   the hourly VM + disk price (empty when unknown)
       azure_profiles.py cloud-init PROFILE           the VM's custom data
       azure_profiles.py sku-check SIZE REGION        `az vm list-skus --size SIZE --all -o json` on stdin: the zone to use
       azure_profiles.py quota-check SIZE spot|regular   `az vm list-usage -o json` on stdin
       azure_profiles.py leftovers GROUP              `az resource list -o json` on stdin: what still belongs to GROUP
                                                      (exit 3 when something does, 1 when the list is unreadable)
       azure_profiles.py vm-state                     `az vm get-instance-view -o json` on stdin: one word
       azure_profiles.py guard-time EPOCH             the UTC hhmm of the auto-shutdown backstop (EPOCH + 10 min);
                                                      refused for a deadline more than MAX_HOURS from now
Never reads Azure or Pi credentials.
"""
from __future__ import annotations

import json
import os
import re
import shlex
import sys
import time
import tomllib
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any

KIT = Path(__file__).resolve().parents[1]
# The generic layer (tools/gpu/lib): the serving profiles (model, runtime, server flags, context and slots; the format
# of vast-llm's profiles, which an Azure profile names) and the Pi merge, lock and atomic write. The bootstrap installs
# them next to this file; in the checkout they are read from tools/gpu/lib.
sys.path.insert(0, str(KIT / "lib" if (KIT / "lib/serving.py").exists() else KIT.parents[1] / "lib"))
import serving  # noqa: E402
from gpu_common import configuration_lock, fingerprint, merge_models, read_object, write_private  # noqa: E402

PROFILES = Path(os.environ.get("AZURE_LLM_PROFILES") or KIT / "profiles.json")
VAST_PROFILES = KIT / "vast-profiles.json" if (KIT / "vast-profiles.json").exists() else KIT.parent / "vast/profiles.json"
PRICES_URL = os.environ.get("AZURE_LLM_PRICES_URL") or "https://prices.azure.com/api/retail/prices"
NAME = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9._-]*")
SIZE = re.compile(r"Standard_[A-Za-z0-9_]+")
REGION = re.compile(r"[a-z][a-z0-9]+")
# A pinned image: publisher:offer:sku:version, never "latest" (the drivers and CUDA under the build would drift).
IMAGE = re.compile(r"[a-z0-9-]+:[a-z0-9._-]+:[a-z0-9._-]+:[0-9][0-9.]*")
USER = re.compile(r"[a-z_][a-z0-9_-]{0,31}")
GUID = re.compile(r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}")
# Defence in depth: never a production subscription, whatever the config says ("Production", "prod", "Prod-EU").
PRODUCTION = re.compile(r"production|(?<![a-z0-9])prod(?![a-z0-9])", re.IGNORECASE)
# The auto-shutdown backstop is a daily UTC time 10 min after the deadline: with the deadline at most this far from
# now its first firing never comes before the deadline (at 24 h it would wrap to today, minutes after the start).
MAX_HOURS = 23
BACKSTOP_DELAY_S = 600
# Premium SSD tiers (GiB, name): the OS disk bills at the smallest tier that holds it.
DISK_TIERS = ((4, "P1"), (8, "P2"), (16, "P3"), (32, "P4"), (64, "P6"), (128, "P10"), (256, "P15"), (512, "P20"),
              (1024, "P30"), (2048, "P40"))
HOURS_PER_MONTH = 730
# VM provisioning and cloud-init (packages, local NVMe) before the shared setup starts: Vast's estimate counts 2.5 min.
AZURE_BOOT_EXTRA_MIN = 5.0


def load(path: Path = PROFILES, vast_path: Path = VAST_PROFILES, catalog: Path | None = None) -> dict[str, Any]:
    """The Azure profiles, each validated against the vast-llm profile it runs and the VM sizes it may rent."""
    doc = read_object(path)
    vast = serving.load(vast_path, catalog)
    if not isinstance(doc.get("region"), str) or not REGION.fullmatch(doc["region"]):
        raise ValueError("azure-llm profiles: invalid region")
    if not isinstance(doc.get("image"), str) or not IMAGE.fullmatch(doc["image"]):
        raise ValueError("azure-llm profiles: image must be a pinned publisher:offer:sku:version URN")
    if not isinstance(doc.get("admin_user"), str) or not USER.fullmatch(doc["admin_user"]) or doc["admin_user"] == "root":
        raise ValueError("azure-llm profiles: invalid admin_user")
    mbps = doc.get("download_mbps")
    if not isinstance(mbps, int) or isinstance(mbps, bool) or mbps <= 0:
        raise ValueError("azure-llm profiles: download_mbps must be a positive whole Mb/s")
    sizes = doc.get("vm_sizes")
    if not isinstance(sizes, dict) or not sizes:
        raise ValueError("azure-llm profiles: missing vm_sizes")
    for name, size in sizes.items():
        if not SIZE.fullmatch(name) or not isinstance(size, dict):
            raise ValueError(f"azure-llm vm size {name}: invalid name")
        for key in ("gpus", "vcpus", "memory_gb"):
            if not isinstance(size.get(key), int) or isinstance(size[key], bool) or size[key] <= 0:
                raise ValueError(f"azure-llm vm size {name}: invalid {key}")
        if not serving.ARCHS.fullmatch(str(size.get("cuda_arch", ""))) or ";" in str(size.get("cuda_arch")):
            raise ValueError(f"azure-llm vm size {name}: cuda_arch must be the GPU's one arch")
        if "zones" in size:  # logical zones differ per subscription: up picks one from az vm list-skus
            raise ValueError(f"azure-llm vm size {name}: zones are read from az vm list-skus, not pinned")
        if not isinstance(size.get("gpu"), str) or not isinstance(size.get("quota_family"), str) \
                or not NAME.fullmatch(size["quota_family"]):
            raise ValueError(f"azure-llm vm size {name}: needs gpu and quota_family")
    profiles = doc.get("profiles")
    if not isinstance(profiles, dict) or not profiles or doc.get("default") not in profiles:
        raise ValueError("azure-llm profiles: missing profiles or invalid default")
    for name, profile in profiles.items():
        if not NAME.fullmatch(name) or not isinstance(profile, dict):
            raise ValueError(f"azure-llm profile {name}: invalid name")
        base = vast["profiles"].get(profile.get("vast_profile"))
        if base is None:
            raise ValueError(f"azure-llm profile {name}: unknown vast_profile")
        kind = vast["runtimes"][base["runtime"]]["kind"]
        wanted = profile.get("vm_sizes")
        if not isinstance(wanted, list) or not wanted or len(set(wanted)) != len(wanted) or any(s not in sizes for s in wanted):
            raise ValueError(f"azure-llm profile {name}: vm_sizes must list known sizes once")
        gpus = re.search(r"num_gpus\s*=\s*([0-9]+)", base["offer"])
        for size_name in wanted:
            size = sizes[size_name]
            if gpus and size["gpus"] != int(gpus.group(1)):
                raise ValueError(f"azure-llm profile {name}: {size_name} has {size['gpus']} GPUs, the profile needs {gpus.group(1)}")
            if kind == "llama.cpp" and size["cuda_arch"] not in base["cuda_arch"].split(";"):
                raise ValueError(f"azure-llm profile {name}: {size_name} (sm_{size['cuda_arch']}) is not among the profile's cuda_arch")
            if size["memory_gb"] < (base.get("min_container_ram_gb") or 0):
                raise ValueError(f"azure-llm profile {name}: {size_name} has {size['memory_gb']} GB RAM, under the profile's "
                                 f"min_container_ram_gb {base['min_container_ram_gb']}")
        if not isinstance(profile.get("description", ""), str):
            raise ValueError(f"azure-llm profile {name}: invalid description")
    doc["vast"] = vast
    return doc


def derived(doc: dict[str, Any]) -> dict[str, Any]:
    """A vast-llm document whose profiles are the Azure ones (each its vast profile's content): serving's env,
    manifest, setup estimate and Pi provider then work on Azure names unchanged."""
    vast = doc["vast"]
    return {**vast, "default": doc["default"],
            "profiles": {name: vast["profiles"][p["vast_profile"]] for name, p in doc["profiles"].items()}}


def pick_size(doc: dict[str, Any], name: str, size: str | None = None) -> str:
    if name not in doc["profiles"]:
        raise ValueError(f"Unknown azure-llm profile {name}")
    sizes = doc["profiles"][name]["vm_sizes"]
    if size and size not in sizes:
        raise ValueError(f"azure-llm profile {name} runs on {', '.join(sizes)}, not {size}")
    return size or sizes[0]


def env(doc: dict[str, Any], name: str, size: str | None = None) -> dict[str, str]:
    size = pick_size(doc, name, size)
    spec = doc["vm_sizes"][size]
    # AZURE_LLM_RUNTIME picks another runtime of the same kind, as VAST_LLM_RUNTIME does for vast-llm; a stray
    # VAST_LLM_RUNTIME never changes an Azure session.
    previous = os.environ.pop("VAST_LLM_RUNTIME", None)
    if os.environ.get("AZURE_LLM_RUNTIME"):
        os.environ["VAST_LLM_RUNTIME"] = os.environ["AZURE_LLM_RUNTIME"]
    try:
        values = serving.env(derived(doc), name)
    except ValueError as error:
        raise ValueError(str(error).replace("VAST_LLM_RUNTIME", "AZURE_LLM_RUNTIME")) from None
    finally:
        os.environ.pop("VAST_LLM_RUNTIME", None)
        if previous is not None:
            os.environ["VAST_LLM_RUNTIME"] = previous
    if values["RUNTIME_KIND"] == "llama.cpp":
        values["CUDA_ARCH"] = spec["cuda_arch"]  # build only the size's GPU arch
    values.update({"IMAGE": doc["image"], "VM_SIZE": size, "VM_SIZES": " ".join(doc["profiles"][name]["vm_sizes"]),
                   "REGION": doc["region"], "ADMIN_USER": doc["admin_user"],
                   "VCPUS": str(spec["vcpus"]), "MEMORY_GB": str(spec["memory_gb"]), "GPU": spec["gpu"],
                   "QUOTA_FAMILY": spec["quota_family"], "VAST_PROFILE": doc["profiles"][name]["vast_profile"]})
    return values


def provider(doc: dict[str, Any], port: str) -> dict[str, Any]:
    try:
        return serving.provider(derived(doc), port, host="Azure")
    except ValueError as error:
        raise ValueError(str(error).replace("VAST_LLM_PORT", "AZURE_LLM_PORT")) from None


# --- the pinned subscription ------------------------------------------------------------------------------------


def pi_models(repo: Path, home: Path, port: str) -> dict[str, Any]:
    """The azure provider the installer merges into Pi (tools/gpu/install/kits.toml `models`): the repository's profiles
    and the serving profiles they name, validated (never install profiles the launcher would reject)."""
    gpu = repo / "tools/gpu"
    return provider(load(gpu / "providers/azure/profiles.json", gpu / "providers/vast/profiles.json",
                         gpu / "catalog/catalog.json"), port)


def config_path() -> Path:
    return Path(os.environ.get("AZURE_LLM_CONFIG") or Path.home() / ".config/azure-llm/config.toml")


def config(path: Path | None = None) -> dict[str, str]:
    """The machine-local pin: exactly one subscription (ID and display name) the kit may create resources in."""
    path = path or config_path()
    if not path.is_file():
        raise ValueError(f"azure-llm: no subscription pinned: create {path} (docs/azure-llm.md); nothing was created")
    try:
        data = tomllib.loads(path.read_text())
    except tomllib.TOMLDecodeError as error:
        raise ValueError(f"azure-llm: {path} is not valid TOML ({error}); nothing was created") from None
    sub = str(data.get("subscription", "")).strip()
    sub_name = str(data.get("subscription_name", "")).strip()
    if not sub or not sub_name:
        raise ValueError(f"azure-llm: set subscription and subscription_name in {path}; nothing was created")
    if not GUID.fullmatch(sub):
        raise ValueError(f"azure-llm: subscription in {path} must be the subscription ID (a GUID); nothing was created")
    if PRODUCTION.search(sub_name):
        raise ValueError(f"azure-llm: refusing a production subscription ({sub_name}); nothing was created")
    region = str(data.get("region", "")).strip()
    if region and not REGION.fullmatch(region):
        raise ValueError(f"azure-llm: invalid region in {path}")
    return {"SUBSCRIPTION": sub, "SUBSCRIPTION_NAME": sub_name, "REGION_OVERRIDE": region}


def check_account(account: Any, pinned: dict[str, str]) -> None:
    """`az account show --subscription <pinned id>`: the same ID and name as the pin, and never production."""
    if not isinstance(account, dict):
        raise ValueError("azure-llm: unexpected az account show output; nothing was created")
    name = str(account.get("name", ""))
    if PRODUCTION.search(name):
        raise ValueError(f"azure-llm: refusing a production subscription ({name}); nothing was created")
    if str(account.get("id", "")).lower() != pinned["SUBSCRIPTION"].lower():
        raise ValueError("azure-llm: az resolved another subscription than the pinned one; nothing was created")
    if name != pinned["SUBSCRIPTION_NAME"]:
        raise ValueError(f"azure-llm: the pinned subscription is now named {name!r}, not "
                         f"{pinned['SUBSCRIPTION_NAME']!r}: update the config if that is right; nothing was created")
    if str(account.get("state", "Enabled")) != "Enabled":
        raise ValueError(f"azure-llm: subscription {name} is {account.get('state')}; nothing was created")


# --- Retail prices (public, no login) -----------------------------------------------------------------------------


def fetch_items(query: str, pages: int = 20) -> list[dict[str, Any]]:
    url: str | None = PRICES_URL + "?" + urllib.parse.urlencode({"$filter": query})
    origin = urllib.parse.urlsplit(PRICES_URL)[:2]
    items: list[dict[str, Any]] = []
    while url and pages > 0:
        # Only pages of the same API: a NextPageLink to another scheme or host (file://, elsewhere) is refused.
        if urllib.parse.urlsplit(url)[:2] != origin:
            raise ValueError("azure-llm: the Retail Prices API pointed to another host for its next page")
        with urllib.request.urlopen(url, timeout=30) as response:
            page = json.load(response)
        items.extend(item for item in page.get("Items", []) if isinstance(item, dict))
        next_url = page.get("NextPageLink")
        url, pages = next_url if isinstance(next_url, str) else None, pages - 1
    return items


def vm_prices(items: list[dict[str, Any]]) -> dict[str, dict[str, float]]:
    """Linux pay-as-you-go prices per size: {"spot": $/h, "regular": $/h}; the newest meter wins."""
    found: dict[tuple[str, str], tuple[str, float]] = {}
    for item in items:
        if item.get("type") != "Consumption" or item.get("unitOfMeasure") != "1 Hour" \
                or "Windows" in str(item.get("productName", "")) or "Low Priority" in str(item.get("skuName", "")):
            continue
        priority = "spot" if str(item.get("skuName", "")).endswith(" Spot") else "regular"
        key = (str(item.get("armSkuName")), priority)
        start = str(item.get("effectiveStartDate", ""))
        if key not in found or start >= found[key][0]:
            found[key] = (start, float(item.get("retailPrice") or 0))
    prices: dict[str, dict[str, float]] = {}
    for (size, priority), (_, price) in found.items():
        prices.setdefault(size, {})[priority] = price
    return prices


def disk_tier(gb: int) -> str:
    return next((tier for limit, tier in DISK_TIERS if gb <= limit), DISK_TIERS[-1][1])


def disk_price(items: list[dict[str, Any]], tier: str) -> float | None:
    """The Premium SSD tier's monthly price, per hour."""
    for item in items:
        if item.get("productName") == "Premium SSD Managed Disks" and item.get("meterName") == f"{tier} LRS Disk" \
                and item.get("unitOfMeasure") == "1/Month":
            return float(item["retailPrice"]) / HOURS_PER_MONTH
    return None


def live_prices(region: str, sizes: list[str], disk_gb: int) -> tuple[dict[str, dict[str, float]], float | None]:
    names = " or ".join(f"armSkuName eq '{size}'" for size in sizes)
    vms = vm_prices(fetch_items(f"serviceName eq 'Virtual Machines' and armRegionName eq '{region}' "
                                f"and priceType eq 'Consumption' and ({names})"))
    tier = disk_tier(disk_gb)
    disk = disk_price(fetch_items(f"serviceName eq 'Storage' and armRegionName eq '{region}' "
                                  f"and priceType eq 'Consumption' and skuName eq '{tier} LRS'"), tier)
    return vms, disk


def setup_minutes(doc: dict[str, Any], name: str, size: str) -> float:
    """vast-llm's setup estimate at the kit's download_mbps and the size's vCPUs, plus Azure's VM boot."""
    return serving.setup_minutes(derived(doc), name, doc["download_mbps"], doc["vm_sizes"][size]["vcpus"]) \
        + AZURE_BOOT_EXTRA_MIN


def offer_table(doc: dict[str, Any], name: str, hours: float, region: str,
                prices: dict[str, dict[str, float]], disk: float | None) -> str:
    base = doc["vast"]["profiles"][doc["profiles"][name]["vast_profile"]]
    lines = [f"[azure-llm] {name} in {region}: Linux pay-as-you-go, public Retail Prices API (USD, list prices; "
             f"your agreement may differ); disk: {disk_tier(base['disk_gb'])} Premium SSD for {base['disk_gb']} GB"
             + (f" at ${disk:.3f}/h" if disk is not None else " (price not found)"),
             f"[azure-llm] READY: estimated minutes until the model answers (VM boot, setup at ~{doc['download_mbps']} Mb/s, load); "
             f"$ +{hours:g}h: setup + {hours:g} h of use, VM + disk",
             f"{'SIZE':38} {'GPU':22} {'vCPU':>4} {'RAM GB':>6} {'READY':>6} {'SPOT $/h':>8} {f'SPOT +{hours:g}h':>9} "
             f"{'ON-DEM $/h':>10} {f'ON-DEM +{hours:g}h':>11}"]
    for size in doc["profiles"][name]["vm_sizes"]:
        spec = doc["vm_sizes"][size]
        ready = setup_minutes(doc, name, size)
        row = prices.get(size, {})

        def cell(priority: str) -> tuple[str, str]:
            if priority not in row:
                return "?", "?"
            hourly = row[priority] + (disk or 0)
            return f"{row[priority]:.3f}", f"{hourly * (ready / 60 + hours):.2f}"
        spot, spot_total = cell("spot")
        regular, regular_total = cell("regular")
        lines.append(f"{size:38} {spec['gpu'][:22]:22} {spec['vcpus']:>4} {spec['memory_gb']:>6} {ready:>4.0f}m "
                     f"{spot:>8} {spot_total:>9} {regular:>10} {regular_total:>11}")
    lines.append("[azure-llm] spot (default) can be evicted at any time; azure-llm up --on-demand rents the regular price")
    return "\n".join(lines)


def hourly(doc: dict[str, Any], name: str, size: str, priority: str, region: str) -> str:
    base = doc["vast"]["profiles"][doc["profiles"][name]["vast_profile"]]
    prices, disk = live_prices(region, [size], base["disk_gb"])
    vm = prices.get(size, {}).get(priority)
    return "" if vm is None else f"{vm + (disk or 0):.4f}"


# --- az outputs ---------------------------------------------------------------------------------------------------


def sku_check(skus: Any, size: str, region: str) -> str:
    """`az vm list-skus --all`: the size is offered here and not restricted for the subscription. Returns the zone to
    create the VM in: the lowest offered zone without a Zone restriction, or "" when the region has no zones."""
    rows = [row for row in skus if isinstance(row, dict) and row.get("name") == size] if isinstance(skus, list) else []
    if not rows:
        raise ValueError(f"azure-llm: {size} is not offered in this region to the pinned subscription; nothing was created")
    restrictions = [r for row in rows for r in row.get("restrictions") or [] if isinstance(r, dict)]
    reasons = sorted({str(r.get("reasonCode")) for r in restrictions if r.get("type") == "Location"})
    if reasons:
        raise ValueError(f"azure-llm: {size} is restricted for the pinned subscription here ({', '.join(reasons)}): "
                         "ask for access to the size, or pick another; nothing was created")
    offered = {str(zone) for row in rows for info in row.get("locationInfo") or []
               if isinstance(info, dict) and str(info.get("location", "")).lower() == region.lower()
               for zone in info.get("zones") or []}
    if not offered:
        return ""
    restricted = {str(zone) for r in restrictions if r.get("type") == "Zone"
                  for zone in (r.get("restrictionInfo") or {}).get("zones") or []}
    free = sorted(offered - restricted, key=lambda zone: (len(zone), zone))
    if not free:
        reasons = sorted({str(r.get("reasonCode")) for r in restrictions if r.get("type") == "Zone"})
        raise ValueError(f"azure-llm: {size} is restricted in every zone it is offered in here ({', '.join(sorted(offered))}: "
                         f"{', '.join(reasons)}): ask for access to the size, or pick another; nothing was created")
    return free[0]


def quota_check(usage: Any, family: str, vcpus: int, priority: str) -> str:
    """Enough free vCPUs: spot draws on the regional low-priority quota; regular on the family and regional ones."""
    if not isinstance(usage, list):
        raise ValueError("azure-llm: unexpected az vm list-usage output")
    by_name = {str((row.get("name") or {}).get("value")): row for row in usage if isinstance(row, dict)}
    wanted = ["lowPriorityCores"] if priority == "spot" else [family, "cores"]
    lines = []
    for quota in wanted:
        row = by_name.get(quota)
        if row is None:
            raise ValueError(f"azure-llm: quota {quota} not found in this region; nothing was created")
        free = int(row.get("limit") or 0) - int(row.get("currentValue") or 0)
        if free < vcpus:
            raise ValueError(f"azure-llm: quota {quota} has {free} free vCPUs, the size needs {vcpus}: request a quota "
                             f"increase (docs/azure-llm.md); nothing was created")
        lines.append(f"{quota} {free} free")
    return ", ".join(lines)


def leftovers(resources: Any, group: str) -> list[str]:
    """Resources still in GROUP or tagged with its session: disks, NICs, public IPs or anything else."""
    if not isinstance(resources, list):
        raise ValueError("azure-llm: unexpected az resource list output")
    found = []
    for row in resources:
        if not isinstance(row, dict):
            continue
        tags = row.get("tags") or {}
        if str(row.get("resourceGroup", "")).lower() == group.lower() or tags.get("azure-llm-session") == group:
            found.append(f"{row.get('type', '?')} {row.get('name', '?')}")
    return found


def vm_state(view: Any) -> str:
    """running, deallocated, stopped, starting, deleting... from `az vm get-instance-view` (PowerState/*)."""
    statuses = ((view or {}).get("instanceView") or {}).get("statuses") or [] if isinstance(view, dict) else []
    codes = [str(s.get("code", "")) for s in statuses if isinstance(s, dict)]
    if "ProvisioningState/deleting" in codes:
        return "deleting"
    power = [code.split("/", 1)[1] for code in codes if code.startswith("PowerState/")]
    return power[0] if power else "unknown"


# --- the VM -------------------------------------------------------------------------------------------------------

WORKSPACE = r"""#!/bin/bash
# azure-llm: /workspace on the VM's local NVMe disk when it has an empty one (fast, not billed, gone with the VM),
# else on the OS disk; then the kit's user owns it. CUDA joins the PATH of SSH sessions (pam_env reads /etc/environment).
set -eu
user=$1
mkdir -p /workspace
if ! mountpoint -q /workspace; then
  disk=''
  for dev in $(lsblk -dnpo NAME,TYPE | awk '$2 == "disk" && $1 ~ /nvme/ {print $1}'); do
    case "$(lsblk -dno MODEL "$dev")" in *Direct*Disk*) ;; *) continue ;; esac  # remote disks are "NVMe Accelerator"
    [ "$(lsblk -no NAME "$dev" | wc -l)" = 1 ] || continue                     # partitioned: the OS disk or in use
    if blkid -p "$dev" >/dev/null 2>&1; then continue; fi                         # already holds a filesystem
    disk=$dev; break
  done
  if [ -n "$disk" ]; then mkfs.ext4 -q -F -L azure-llm "$disk" && mount -o noatime "$disk" /workspace; fi
fi
chown "$user:$user" /workspace
if [ -d /usr/local/cuda/bin ] && ! grep -q /usr/local/cuda/bin /etc/environment; then
  sed -i 's|^PATH="|PATH="/usr/local/cuda/bin:|' /etc/environment
fi
"""


def cloud_init(doc: dict[str, Any]) -> str:
    """Custom data: what the shared instance scripts need beyond the image (supervisor, venv, build tools)."""
    script = "\n".join("      " + line if line else "" for line in WORKSPACE.splitlines())
    return f"""#cloud-config
# azure-llm: the shared vast-llm instance scripts run as {doc['admin_user']} under /workspace/vast-llm.
package_update: true
packages: [supervisor, python3-venv, python3-pip, cmake, build-essential, curl, lsof]
write_files:
  - path: /usr/local/sbin/azure-llm-workspace
    permissions: '0755'
    content: |
{script}
runcmd:
  - [/usr/local/sbin/azure-llm-workspace, {doc['admin_user']}]
  - [touch, /var/lib/azure-llm-ready]
"""


def rg_name(name: str, now: float | None = None) -> str:
    return f"azure-llm-{name}-{time.strftime('%Y%m%d-%H%M%S', time.gmtime(now))}"[:90]


def guard_time(epoch: int, now: float | None = None) -> str:
    """The daily auto-shutdown (UTC hhmm) of the backstop: ten minutes after the deadline. A deadline at most
    MAX_HOURS from now keeps the first firing after it; a later one would wrap to a time that comes sooner."""
    now = time.time() if now is None else now
    if epoch - now > MAX_HOURS * 3600:
        raise ValueError(f"azure-llm: the deadline must stay within {MAX_HOURS} h from now (the auto-shutdown backstop is daily)")
    return time.strftime("%H%M", time.gmtime(epoch + BACKSTOP_DELAY_S))


def pi_sync(doc: dict[str, Any]) -> None:
    agent = Path(os.environ.get("PI_CODING_AGENT_DIR") or Path.home() / ".pi/agent").expanduser()
    target = agent / "models.json"
    with configuration_lock([agent]):
        before = fingerprint(target)
        current = read_object(target)
        merged = merge_models(current, provider(doc, os.environ.get("AZURE_LLM_PORT", "18082")), name="azure")
        if current != merged:
            write_private(target, (json.dumps(merged, indent=2) + "\n").encode(), expected=before)
    print("Pi azure provider synchronized (existing values preserved)")


def shell(values: dict[str, str]) -> str:
    return "\n".join(f"{key}={shlex.quote(value)}" for key, value in values.items())


def main() -> None:
    args = sys.argv[1:]
    command = args[0] if args else ""
    if command == "config":
        print(shell(config()))
        return
    if command == "check-account":
        check_account(json.load(sys.stdin), config())
        return
    if command == "sku-check":
        print(sku_check(json.load(sys.stdin), args[1], args[2]))
        return
    if command == "leftovers":
        found = leftovers(json.load(sys.stdin), args[1])
        print("\n".join(found))
        sys.exit(3 if found else 0)
    if command == "vm-state":
        print(vm_state(json.load(sys.stdin)))
        return
    if command == "guard-time":
        print(guard_time(int(args[1])))
        return
    if command == "rg-name":
        print(rg_name(args[1]))
        return
    doc = load()
    if command == "list":
        for name, p in doc["profiles"].items():
            mark = "*" if name == doc["default"] else " "
            print(f"{mark} {name:30} {', '.join(p['vm_sizes'])}\n    {p.get('description', '')}")
    elif command == "env":
        print(shell(env(doc, args[1] if len(args) > 1 else doc["default"], args[2] if len(args) > 2 and args[2] else None)))
    elif command == "manifest":
        print(json.dumps(serving.manifest(derived(doc), args[1]), indent=2))
    elif command == "offers":
        name = args[1] if len(args) > 1 and args[1] else doc["default"]
        hours = float(args[2]) if len(args) > 2 else 2.0
        pick_size(doc, name)
        region = args[3] if len(args) > 3 and args[3] else doc["region"]
        base = doc["vast"]["profiles"][doc["profiles"][name]["vast_profile"]]
        prices, disk = live_prices(region, doc["profiles"][name]["vm_sizes"], base["disk_gb"])
        print(offer_table(doc, name, hours, region, prices, disk))
    elif command == "price":
        print(hourly(doc, args[1], pick_size(doc, args[1], args[2]), args[3], args[4] if len(args) > 4 else doc["region"]))
    elif command == "setup-minutes":
        print(round(setup_minutes(doc, args[1], pick_size(doc, args[1], args[2] if len(args) > 2 else None))))
    elif command == "quota-check":
        print(quota_check(json.load(sys.stdin), doc["vm_sizes"][args[1]]["quota_family"], doc["vm_sizes"][args[1]]["vcpus"], args[2]))
    elif command == "cloud-init":
        print(cloud_init(doc), end="")
    elif command == "pi-sync":
        pi_sync(doc)
    else:
        raise ValueError("Expected list, env, manifest, offers, price, setup-minutes, config, check-account, sku-check, "
                         "quota-check, leftovers, vm-state, guard-time, rg-name, cloud-init or pi-sync")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, KeyError, IndexError) as error:
        sys.exit(str(error))
