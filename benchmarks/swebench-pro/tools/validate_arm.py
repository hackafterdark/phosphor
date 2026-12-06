#!/usr/bin/env python3
"""Validate an arm config: parses JSON and prints provider/model wiring."""

import json
import sys


def main():
    for f in sys.argv[1:]:
        with open(f) as fh:
            d = json.load(fh)
        for pname, prov in d["providers"].items():
            for m in prov.get("models", []):
                wire = "xml-tools" if "tool_call_format" in prov else "native-tools"
                print(
                    f"{f}: provider={pname} base={prov.get('base_url')} "
                    f"model={m.get('id')} ctx={m.get('context_window')} {wire}"
                )
        for role, sel in d.get("models", {}).items():
            print(f"  {role} -> {sel['provider']}/{sel['model']}")


if __name__ == "__main__":
    main()
