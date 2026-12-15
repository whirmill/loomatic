"""Total download size of a Hugging Face repo, optionally only the files matching include globs (public API).

usage: python3 -I lib/hfsize.py REPO [GLOB...]   -> bytes on stdout (0 when unknown)
"""
import fnmatch
import json
import sys
import urllib.request

repo, globs = sys.argv[1], sys.argv[2:]
try:
    with urllib.request.urlopen(f"https://huggingface.co/api/models/{repo}?blobs=true", timeout=20) as r:
        siblings = json.load(r).get("siblings", [])
    print(sum(s.get("size") or 0 for s in siblings
              if not globs or any(fnmatch.fnmatch(s["rfilename"], g) for g in globs)))
except Exception:
    print(0)
