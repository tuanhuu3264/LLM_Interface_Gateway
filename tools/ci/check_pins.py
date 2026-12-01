"""Fail when a workflow `uses:` an action that is not pinned to a full commit SHA.

Usage:
    python tools/ci/check_pins.py [workflow-dir]

A tag such as `@v4` can be moved by the action's owner; a 40-character commit
SHA cannot. Local actions (`./...`) and docker:// references are checked too:
local ones are allowed, docker:// must carry an @sha256 digest.
"""

import re
import sys
from pathlib import Path

USES = re.compile(r"^\s*-?\s*uses:\s*(\S+)")
SHA40 = re.compile(r"^[0-9a-f]{40}$")


def problems(text, name):
    out = []
    for number, line in enumerate(text.splitlines(), start=1):
        m = USES.match(line)
        if not m:
            continue
        ref = m.group(1).strip("\"'")
        if ref.startswith("./"):
            continue
        if ref.startswith("docker://"):
            if "@sha256:" not in ref:
                out.append(f"{name}:{number}: {ref} is not pinned to a digest")
            continue
        _, _, version = ref.partition("@")
        if not SHA40.match(version):
            out.append(f"{name}:{number}: {ref} is not pinned to a 40-character commit SHA")
    return out


def main(argv):
    root = Path(argv[1]) if len(argv) > 1 else Path(".github/workflows")
    files = sorted(list(root.glob("*.yml")) + list(root.glob("*.yaml")))
    if not files:
        print(f"error: no workflow files in {root}")
        return 1
    found = []
    for f in files:
        found += problems(f.read_text(encoding="utf-8"), f.as_posix())
    for p in found:
        print(f"error: {p}")
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
