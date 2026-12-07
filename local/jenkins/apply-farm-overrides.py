#!/usr/bin/env python3
"""Merges the local stack's values into farm/config/farm.yaml, in place.

Usage: apply-farm-overrides.py FARM_YAML OVERRIDES_YAML

Every key in OVERRIDES_YAML must already be in FARM_YAML, so a key farm.yaml
renames fails here instead of leaving the pipelines on the production value.
${VAR} in an override is replaced by the environment variable VAR, which must
be set.
"""
import os
import re
import sys

import yaml


def merge(base, overrides, path=""):
    for key, value in overrides.items():
        where = f"{path}.{key}" if path else key
        if key not in base:
            sys.exit(f"local farm: farm/config/farm.yaml has no '{where}'. "
                     "Its configuration changed; update local/jenkins/farm.local.yaml.")
        if isinstance(value, dict):
            if not isinstance(base[key], dict):
                sys.exit(f"local farm: '{where}' is not a mapping in farm/config/farm.yaml.")
            merge(base[key], value, where)
            continue
        expanded = os.path.expandvars(str(value))
        unset = re.findall(r"\$\{?(\w+)", expanded)
        if unset:
            sys.exit(f"local farm: '{where}' needs {', '.join(unset)}, which is not set.")
        base[key] = expanded


def main():
    farm_path, overrides_path = sys.argv[1:3]
    with open(farm_path) as f:
        farm = yaml.safe_load(f)
    with open(overrides_path) as f:
        overrides = yaml.safe_load(f)
    merge(farm, overrides)
    with open(farm_path, "w") as f:
        f.write("# farm/config/farm.yaml with the local stack's values merged in\n")
        f.write("# (local/jenkins/farm.local.yaml).\n")
        yaml.safe_dump(farm, f, sort_keys=False, default_flow_style=False)


if __name__ == "__main__":
    main()
