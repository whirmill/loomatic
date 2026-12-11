"""Runs on the Vast instance: download the manifest's files at the pinned revision, then verify size and SHA-256.

usage: venv/bin/python -I fetch.py /workspace/vast-llm   (reads manifest.json, writes model/)
A public repo needs no token; HF_TOKEN in the environment is used if present and never printed.
"""
import hashlib
import json
import sys
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from huggingface_hub import snapshot_download

base = Path(sys.argv[1])
manifest = json.loads((base / "manifest.json").read_text())
files = manifest["files"]
model = base / "model"
snapshot_download(manifest["repository"], revision=manifest["revision"], local_dir=model,
                  allow_patterns=[item["path"] for item in files], max_workers=8)


def verify(item):
    path = model / item["path"]
    if path.stat().st_size != item["bytes"]:
        return f"size mismatch: {item['path']}"
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for block in iter(lambda: handle.read(32 * 1024 * 1024), b""):
            digest.update(block)
    return None if digest.hexdigest() == item["sha256"] else f"checksum mismatch: {item['path']}"


# hashlib releases the GIL: shards hash in parallel instead of one after another.
with ThreadPoolExecutor(max_workers=len(files)) as pool:
    errors = [error for error in pool.map(verify, files) if error]
for error in errors:
    print(error, flush=True)
if errors:
    sys.exit(1)
print(json.dumps({"verified": len(files), "revision": manifest["revision"]}), flush=True)
