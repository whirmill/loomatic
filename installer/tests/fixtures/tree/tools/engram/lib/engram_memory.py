#!/usr/bin/env python3
"""A fixture memory CLI (installer/tests/fixture_tree.py): `status` says memory is off and writes nothing."""
import json
import sys

if __name__ == "__main__":
    if sys.argv[1:] == ["status"]:
        print(json.dumps({"enabled": False}))
