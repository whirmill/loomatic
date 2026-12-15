"""Pin freshness: each pinned_version in the manifest against the latest upstream release.

A maintenance report, never part of the gate: it reads the manifest, makes at most one
unauthenticated request per upstream source (GitHub releases, the npm registry, PyPI, the
Go module proxy, the Azure CLI extension index, Rex's release index), and changes nothing. Moving a pin stays a repository change,
together with its URLs, digests and resolution cutoff (uv --exclude-newer, npm --before),
which the report shows as they are.
"""
from __future__ import annotations

import json
import re
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Callable
from dataclasses import asdict, dataclass
from typing import Any

TIMEOUT = 15
USER_AGENT = "loomatic-pin-freshness"
GITHUB_RELEASE = re.compile(r"^https://github\.com/([^/]+/[^/]+)/releases/download/")
AZ_EXTENSION_INDEX = "https://azcliextensionsync.blob.core.windows.net/index1/index.json"
# Pins whose upstream the default installer does not name (vendor download hosts).
UPSTREAM_OVERRIDES: dict[str, tuple[str, str]] = {
    "claude-code": ("npm", "@anthropic-ai/claude-code"),
    "kubectl": ("github", "kubernetes/kubernetes"),
    "helm": ("github", "helm/helm"),
    "lsp-terraform": ("github", "hashicorp/terraform-ls"),  # releases.hashicorp.com; GitHub tags the same versions
    "antigravity-cli": ("none", "no public release index for its storage.googleapis.com archives"),
    "rex": ("superlogical", "rex/stable"),  # its artifacts are addressed by commit; the index names the version
}
VERSION = re.compile(r"([0-9]+(?:\.[0-9]+)*)(?:[-.]?(a|alpha|b|beta|rc)\.?([0-9]+))?$")
PRE_ORDER = {"a": 0, "alpha": 0, "b": 1, "beta": 1, "rc": 2}

Opener = Callable[[str], bytes]


@dataclass(frozen=True)
class Source:
    kind: str  # github, npm, pypi, goproxy, az-extension, superlogical or none
    ident: str
    url: str | None


@dataclass(frozen=True)
class PinReport:
    name: str
    pinned: str
    latest: str | None
    status: str  # current, behind, ahead, differs or unknown
    source: Source
    cutoff: dict[str, str] | None
    error: str | None


def default_opener(url: str) -> bytes:
    request = urllib.request.Request(url, headers={"User-Agent": USER_AGENT, "Accept": "application/json"})
    with urllib.request.urlopen(request, timeout=TIMEOUT) as response:
        return response.read()


def default_installer(config: dict[str, Any]) -> dict[str, Any]:
    installers = config.get("installers", {})
    return installers.get("default") or next(iter(installers.values()), {})


def upstream_source(name: str, config: dict[str, Any]) -> Source:
    kind, ident = UPSTREAM_OVERRIDES.get(name, ("", ""))
    if not kind:
        installer = default_installer(config)
        method = installer.get("method")
        urls = [installer.get("url"), *installer.get("urls", {}).values()]
        github = next((match.group(1) for url in urls if isinstance(url, str)
                       for match in [GITHUB_RELEASE.match(url)] if match), None)
        if method == "npm-global":
            kind, ident = "npm", str(installer["package"]).rpartition("@")[0]
        elif method == "uv-tool":
            kind, ident = "pypi", re.split(r"[=<>!~\[ ]", str(installer["package"]), maxsplit=1)[0]
        elif method == "az-extension":
            kind, ident = "az-extension", str(installer["extension"])
        elif method == "go-install":
            kind, ident = "goproxy", str(installer["package"]).rpartition("@")[0]
        elif github:
            kind, ident = "github", github
        else:
            kind, ident = "none", "no upstream release source known for this installer"
    url = {
        "github": f"https://api.github.com/repos/{ident}/releases/latest",
        "npm": f"https://registry.npmjs.org/-/package/{urllib.parse.quote(ident, safe='@')}/dist-tags",
        "pypi": f"https://pypi.org/pypi/{ident}/json",
        # The proxy's case encoding: an upper-case letter is ! and its lower case.
        "goproxy": f"https://proxy.golang.org/{re.sub('[A-Z]', lambda m: '!' + m.group(0).lower(), ident)}/@latest",
        "az-extension": AZ_EXTENSION_INDEX,
        "superlogical": f"https://blob.superlogical.com/api/releases/{ident}",
    }.get(kind)
    return Source(kind=kind, ident=ident, url=url)


def resolution_cutoff(config: dict[str, Any]) -> dict[str, str] | None:
    installer = default_installer(config)
    if installer.get("exclude_newer"):
        return {"flag": "uv --exclude-newer", "value": str(installer["exclude_newer"])}
    if installer.get("before"):
        return {"flag": "npm --before", "value": str(installer["before"])}
    return None


def version_key(value: str) -> tuple[tuple[int, ...], tuple[int, int]] | None:
    """Release segments, then pre-release rank (a < b < rc < final); None when not a plain version."""
    match = VERSION.match(value.strip())
    if not match:
        return None
    release = tuple(int(part) for part in match.group(1).split("."))
    release += (0,) * (4 - len(release))
    pre = (PRE_ORDER[match.group(2)], int(match.group(3))) if match.group(2) else (3, 0)
    return release, pre


def normalize_tag(tag: str) -> str:
    """rust-v0.172.0, v4.3.2, 0.9.5 -> the version from the first digit on."""
    match = re.search(r"[0-9]", tag)
    return tag[match.start():] if match else tag


def latest_version(source: Source, payload: Any) -> str:
    if source.kind == "github":
        return normalize_tag(str(payload["tag_name"]))
    if source.kind == "npm":
        return str(payload["latest"])
    if source.kind == "pypi":
        return str(payload["info"]["version"])
    if source.kind == "superlogical":
        return str(payload["version"])
    if source.kind == "goproxy":
        return normalize_tag(str(payload["Version"]))
    if source.kind == "az-extension":
        versions = [str(entry["metadata"]["version"]) for entry in payload["extensions"][source.ident]]
        ranked = [version for version in versions if version_key(version)]
        if not ranked:
            raise ValueError(f"no parseable version among {versions}")
        return max(ranked, key=lambda version: version_key(version) or ((), (0, 0)))
    raise ValueError(f"no upstream lookup for source kind {source.kind}")


def compare(pinned: str, latest: str | None) -> str:
    if latest is None:
        return "unknown"
    if pinned == latest:
        return "current"
    pinned_key, latest_key = version_key(pinned), version_key(latest)
    if pinned_key is None or latest_key is None:
        return "differs"
    if pinned_key == latest_key:
        return "current"
    return "behind" if pinned_key < latest_key else "ahead"


def describe_error(error: Exception) -> str:
    if isinstance(error, urllib.error.HTTPError):
        limited = error.code == 429 or (error.code == 403 and error.headers.get("X-RateLimit-Remaining") == "0")
        return f"HTTP {error.code}{' (rate limited)' if limited else ''}"
    if isinstance(error, urllib.error.URLError):
        return f"network error: {error.reason}"
    if isinstance(error, (KeyError, IndexError, TypeError)):
        return f"unexpected response: missing {error}"
    return f"{type(error).__name__}: {error}"


def pinned_dependencies(manifest: dict[str, Any], names: list[str] | None = None) -> list[str]:
    pinned = [name for name, config in manifest.get("dependencies", {}).items() if config.get("pinned_version")]
    if names is None:
        return pinned
    unknown = [name for name in names if name not in pinned]
    if unknown:
        raise ValueError(f"not pinned dependencies: {', '.join(unknown)} (pinned: {', '.join(pinned)})")
    return [name for name in pinned if name in names]


def build_report(manifest: dict[str, Any], *, names: list[str] | None = None,
                 opener: Opener | None = None) -> list[PinReport]:
    """Read-only: one request per distinct upstream URL, every failure reported as unknown."""
    opener = opener or default_opener
    dependencies = manifest.get("dependencies", {})
    fetched: dict[str, Any] = {}
    reports: list[PinReport] = []
    for name in pinned_dependencies(manifest, names):
        config = dependencies[name]
        pinned = str(config["pinned_version"])
        source = upstream_source(name, config)
        latest: str | None = None
        error: str | None = None
        if source.url is None:
            error = source.ident
        else:
            try:
                if source.url not in fetched:
                    try:
                        fetched[source.url] = json.loads(opener(source.url))
                    except Exception as fetch_error:  # noqa: BLE001 - a report, never a crash
                        fetched[source.url] = fetch_error
                payload = fetched[source.url]
                if isinstance(payload, Exception):
                    raise payload
                latest = latest_version(source, payload)
            except Exception as lookup_error:  # noqa: BLE001
                error = describe_error(lookup_error)
        reports.append(PinReport(name=name, pinned=pinned, latest=latest, status=compare(pinned, latest),
                                 source=source, cutoff=resolution_cutoff(config), error=error))
    return reports


def render_json(reports: list[PinReport]) -> str:
    return json.dumps({"pins": [asdict(report) for report in reports]}, indent=2, sort_keys=True)


def render_text(reports: list[PinReport]) -> str:
    header = ("dependency", "pinned", "latest", "status", "source", "cutoff")
    rows = [header]
    for report in reports:
        source = f"{report.source.kind}:{report.source.ident}" if report.source.url else "none"
        cutoff = f"{report.cutoff['flag']} {report.cutoff['value']}" if report.cutoff else "-"
        rows.append((report.name, report.pinned, report.latest or "unknown", report.status, source, cutoff))
    widths = [max(len(row[column]) for row in rows) for column in range(len(header) - 1)]
    lines = ["  ".join([*(cell.ljust(width) for cell, width in zip(row[:-1], widths)), row[-1]]).rstrip()
             for row in rows]
    notes = [f"  {report.name}: {report.error}" for report in reports if report.error]
    if notes:
        lines += ["", "Unknown:", *notes]
    behind = [report.name for report in reports if report.status == "behind"]
    lines += ["", f"{len(behind)} of {len(reports)} pins behind upstream"
              + (f": {', '.join(behind)}" if behind else "")
              + ". Read-only report: moving a pin is a manifest change (version, URLs, SHA-256, cutoff)."]
    return "\n".join(lines)
