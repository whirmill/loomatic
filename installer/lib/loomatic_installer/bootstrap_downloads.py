from __future__ import annotations

import hashlib
import urllib.request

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
