"""The pinned Engram binary."""
from __future__ import annotations

import os
import platform
import tempfile
from pathlib import Path
from typing import Any

from .base import atomic_json, digest, plain, read_json
from .config import VERSION

ARCHIVES = {
    ("Darwin", "arm64"): ("darwin_arm64", "d0aa59c9a83d17ae3fc7f5dd31fdab6a26fd8c00fc5e692195753cd0719294f7"),
    ("Darwin", "x86_64"): ("darwin_amd64", "3c5bdc73d226af5629cf4f4a781e223142e37c1ebb443c4b596f2e284352e381"),
    ("Linux", "aarch64"): ("linux_arm64", "3309e9c0bbb539d183fd5aa9f9a13cd7aa0e81ec2512b5bedefb8b2bdd35b3e5"),
    ("Linux", "x86_64"): ("linux_amd64", "715fda625556e46d65ddb4526bb7f88a3fee5339ca3c44ce44cc652f17fa57f1"),
}


def __getattr__(name: str) -> Any:
    """`binary.urllib`, with urllib.request loaded, on first use only (PEP 562): the download's module
    stays reachable here (tests replace urllib.request.urlopen through it) without every command paying
    for urllib.request, ssl, http and email."""
    if name == "urllib":
        import urllib.request
        return urllib
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")


def archive_spec() -> tuple[str, str]:
    try:
        return ARCHIVES[(platform.system(), platform.machine())]
    except KeyError:
        raise ValueError("Only macOS/Linux arm64/x64 are supported; no platform fallback") from None


def runtime_dir(root: Path) -> Path:
    return root / "runtime" / VERSION / archive_spec()[0]


def verified_binary(root: Path) -> tuple[Path, dict[str, Any]]:
    directory = runtime_dir(root)
    binary, receipt = directory / "engram", directory / "receipt.json"
    plain(binary)
    if not binary.is_file() or not receipt.is_file():
        raise ValueError("Engram core not installed; run install explicitly")
    info = read_json(receipt)
    name, sha = archive_spec()
    if (not isinstance(info, dict) or info.get("version") != VERSION or info.get("platform") != name
            or info.get("archive_sha256") != sha or digest(binary.read_bytes()) != info.get("binary_sha256")):
        raise ValueError("Binary/receipt mismatch; refusing execution or automatic replacement")
    return binary, info


def install(root: Path) -> dict[str, Any]:
    target = runtime_dir(root)
    plain(target)
    if target.exists():
        return verified_binary(root)[1]
    # Only a download needs these (urllib.request brings ssl, http and email): not every command.
    import io
    import tarfile
    import urllib.request

    name, sha = archive_spec()
    url = f"https://github.com/Gentleman-Programming/engram/releases/download/v{VERSION}/engram_{VERSION}_{name}.tar.gz"
    with urllib.request.urlopen(url, timeout=60) as response:
        data = response.read(100_000_001)
    if len(data) > 100_000_000 or digest(data) != sha:
        raise ValueError("Release archive size/hash mismatch")
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
        matches = [member for member in archive.getmembers() if member.name == "engram"]
        if len(matches) != 1 or not matches[0].isfile() or matches[0].size > 150_000_000:
            raise ValueError("Archive must contain one regular engram executable")
        stream = archive.extractfile(matches[0])
        if stream is None:
            raise ValueError("Missing executable")
        executable = stream.read()
    target.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    with tempfile.TemporaryDirectory(dir=target.parent, prefix=".install-") as raw:
        staging = Path(raw)
        (staging / "engram").write_bytes(executable)
        (staging / "engram").chmod(0o700)
        info = {"version": VERSION, "platform": name, "archive_sha256": sha,
                "binary_sha256": digest(executable), "url": url}
        atomic_json(staging / "receipt.json", info)
        os.rename(staging, target)
        # TemporaryDirectory tolerates its moved-away staging directory.
    return verified_binary(root)[1]
