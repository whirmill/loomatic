#!/usr/bin/env python3
# installer/sync.py: a forwarding stub for one release (#311). Loomatic's installer is the Go command installer/sync
# builds and runs; this file only runs installer/sync with the same arguments (its exit status, its output), so a
# post-merge configuration of an earlier release and `python3 installer/sync.py ...` keep working. It imports nothing
# of the installer and runs on any python3. docs/cleanup.md lists its removal.
import os
import sys

wrapper = os.path.join(os.path.dirname(os.path.abspath(__file__)), "sync")
if not os.environ.get("LOOMATIC_SYNC_PROG"):
    os.environ["LOOMATIC_SYNC_PROG"] = "sync.py"
try:
    os.execv("/bin/sh", ["/bin/sh", wrapper] + sys.argv[1:])
except OSError as error:
    sys.stderr.write("sync.py: cannot run %s: %s\n" % (wrapper, error))
    sys.exit(70)
