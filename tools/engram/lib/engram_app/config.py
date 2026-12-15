"""Constants."""
from __future__ import annotations

import re

VERSION = "3.4.0"
TYPES = ("decision", "discovery", "pattern", "config", "preference", "bugfix")
# Checkpoints own this topic namespace; ordinary saves cannot write into it.
CHECKPOINT_PREFIX = "sessions/"
CHECKPOINT_TYPE = "session_summary"
CHECKPOINT_LIMIT = 8000
RECALL_BUDGET = 2000  # the checkpoint is a pointer, so notes and pointer fit in less
SYNC_INTERVAL = 60.0  # background syncs of one project (or the personal store) start at most this often
SYNC_LOCK_WAIT = 30.0  # seconds a sync waits for another one to finish before giving up
SYNC_TIMEOUT = 60  # one git network call
SYNC_STALE_HOURS = 24  # recall warns when this project's last good sync is older
PERSONAL_SYNC = "personal"  # the personal store's chunk folder in the memory repository and its sync-state name
CHUNK_LIMIT = 16_000_000  # bytes of one decompressed incoming personal chunk
SYNC_REMOTE = re.compile(r"(git@[\w.-]+:[\w./-]+|(ssh|https|file)://[\w.@:/-]+)")
