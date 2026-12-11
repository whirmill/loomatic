from __future__ import annotations

import hashlib
import io
import tarfile
import urllib.request
import zipfile
from pathlib import Path, PurePosixPath

DEFAULT_TIMEOUT = 30

def fetch(url: str, *, sha256: str, timeout: int = DEFAULT_TIMEOUT) -> bytes:
    if not sha256 or len(sha256) != 64:
        raise ValueError(f"A real SHA-256 digest is required for {url}")
    with urllib.request.urlopen(url, timeout=timeout) as response:
        data = response.read()
    digest = hashlib.sha256(data).hexdigest()
    if digest.lower() != sha256.lower():
        raise ValueError(f"SHA-256 mismatch for {url}: expected {sha256}, got {digest}")
    return data

def fetch_metadata(url: str, *, timeout: int = DEFAULT_TIMEOUT, limit: int = 1 << 20) -> bytes:
    """A vendor's release manifest, which names each artifact with its SHA-256: it has no digest of its own, so
    only the artifacts it names are verified (fetch). Refused when larger than limit bytes."""
    if not url.startswith("https://"):
        raise ValueError(f"A release manifest is read over https only: {url}")
    with urllib.request.urlopen(url, timeout=timeout) as response:
        data = response.read(limit + 1)
    if len(data) > limit:
        raise ValueError(f"The release manifest at {url} is larger than {limit} bytes")
    return data

def safe_member(name: str) -> None:
    path = PurePosixPath(name)
    if path.is_absolute() or ".." in path.parts or "\\" in name:
        raise ValueError(f"Archive contains unsafe member path: {name}")

def extract_archive(data: bytes, destination: Path, *, suffix: str) -> None:
    destination.mkdir(parents=True, exist_ok=True)
    if suffix.endswith(".zip"):
        with zipfile.ZipFile(io.BytesIO(data)) as archive:
            for member in archive.infolist():
                safe_member(member.filename)
                mode = (member.external_attr >> 16) & 0o170000
                if mode in (0o120000, 0o060000, 0o020000):
                    raise ValueError(f"Archive contains unsupported link/device: {member.filename}")
            archive.extractall(destination)
        return
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:*") as archive:
        for member in archive.getmembers():
            safe_member(member.name)
            if member.issym() or member.islnk() or not (member.isfile() or member.isdir()):
                raise ValueError(f"Archive contains unsupported member: {member.name}")
        archive.extractall(destination)
