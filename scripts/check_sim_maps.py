#!/usr/bin/env python3
"""Validate every sim register map (lab/sims/*/map.yaml) against
contracts/device-map.schema.json. These are the exact bytes the sims embed
and serve at GET /map (M-03 done-when)."""
import json
import pathlib
import sys

import yaml
from jsonschema import Draft202012Validator

root = pathlib.Path(__file__).resolve().parent.parent
schema = json.loads((root / "contracts/device-map.schema.json").read_text())
validator = Draft202012Validator(schema)
maps = sorted((root / "lab/sims").glob("*/map.yaml"))
failed = 0
for path in maps:
    doc = yaml.safe_load(path.read_text())
    errors = sorted(validator.iter_errors(doc), key=lambda e: list(e.path))
    for e in errors:
        print(f"FAIL {path.relative_to(root)}: {'/'.join(map(str, e.path))}: {e.message}")
    failed += bool(errors)
    if not errors:
        print(f"ok   {path.relative_to(root)}")
if not maps:
    print("FAIL no sim maps found")
sys.exit(1 if failed or not maps else 0)
