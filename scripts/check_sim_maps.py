#!/usr/bin/env python3
"""Validate every sim register map (lab/sims/*/map*.yaml) and every eval site
file the bridge loads (harness/sites/eval/*.yaml) against
contracts/device-map.schema.json, and the eval bridge settings against
contracts/bridge-config.schema.json when that contract is present."""
import json
import pathlib
import sys

import yaml
from jsonschema import Draft202012Validator

root = pathlib.Path(__file__).resolve().parent.parent
schema = json.loads((root / "contracts/device-map.schema.json").read_text())
validator = Draft202012Validator(schema)
maps = sorted((root / "lab/sims").glob("*/map*.yaml")) + sorted((root / "harness/sites/eval").glob("*.yaml"))
failed = 0
for path in maps:
    doc = yaml.safe_load(path.read_text())
    errors = sorted(validator.iter_errors(doc), key=lambda e: list(e.path))
    for e in errors:
        print(f"FAIL {path.relative_to(root)}: {'/'.join(map(str, e.path))}: {e.message}")
    failed += bool(errors)
    if not errors:
        print(f"ok   {path.relative_to(root)}")
bc = root / "contracts/bridge-config.schema.json"
if bc.exists():
    v = Draft202012Validator(json.loads(bc.read_text()))
    for path in sorted((root / "harness/sites").glob("*bridge.yaml")):
        errors = list(v.iter_errors(yaml.safe_load(path.read_text())))
        for e in errors:
            print(f"FAIL {path.relative_to(root)}: {'/'.join(map(str, e.path))}: {e.message}")
        failed += bool(errors)
        if not errors:
            print(f"ok   {path.relative_to(root)}")
if not maps:
    print("FAIL no sim maps found")
sys.exit(1 if failed or not maps else 0)
