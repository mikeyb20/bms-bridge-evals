#!/usr/bin/env python3
"""Structural check of contracts/ (M-01).

Fails (exit 1) if any contract file does not parse, if a JSON Schema is not a
valid Draft 2020-12 schema, or if an OpenAPI file is missing its top-level
keys. It does not judge whether the contracts are *right*; that is Michael's
approval. It only proves they are machine-readable, so later evals can trust
them.
"""
import json
import pathlib
import sys

import yaml
from jsonschema import Draft202012Validator

root = pathlib.Path(sys.argv[1] if len(sys.argv) > 1 else "contracts")
errors = []
checked = 0

for path in sorted(root.iterdir()):
    if path.suffix == ".json":
        try:
            doc = json.loads(path.read_text())
        except json.JSONDecodeError as e:
            errors.append(f"{path}: invalid JSON: {e}")
            continue
        if path.name.endswith(".schema.json"):
            try:
                Draft202012Validator.check_schema(doc)
            except Exception as e:  # SchemaError
                errors.append(f"{path}: not a valid 2020-12 JSON Schema: {e.message}")
                continue
        checked += 1
    elif path.suffix in (".yaml", ".yml"):
        try:
            doc = yaml.safe_load(path.read_text())
        except yaml.YAMLError as e:
            errors.append(f"{path}: invalid YAML: {e}")
            continue
        if path.name.endswith(".openapi.yaml"):
            missing = [k for k in ("openapi", "info", "paths") if k not in (doc or {})]
            if missing:
                errors.append(f"{path}: OpenAPI document missing {missing}")
                continue
            if not str(doc["openapi"]).startswith("3."):
                errors.append(f"{path}: expected OpenAPI 3.x, got {doc['openapi']}")
                continue
        checked += 1

for e in errors:
    print("FAIL", e)
print(f"contracts: {checked} ok, {len(errors)} failed")
sys.exit(1 if errors or checked == 0 else 0)
