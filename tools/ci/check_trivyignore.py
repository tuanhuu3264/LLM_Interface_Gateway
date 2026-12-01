"""Check .trivyignore.yaml: every exception needs a reason and a short expiry.

Usage:
    python tools/ci/check_trivyignore.py [path] [--today YYYY-MM-DD]

Fails (exit 1) when an entry has no `statement`, no `expired_at`, an
`expired_at` in the past, or one more than 90 days away. Warns (exit 0) when an
entry expires within 7 days.

It reads only the small shape Trivy uses (sections holding lists of entries
with simple `key: value` lines) so CI needs no YAML library.
"""

import re
import sys
from datetime import date, timedelta

MAX_DAYS = 90
WARN_DAYS = 7
SECTIONS = {"vulnerabilities", "misconfigurations", "secrets", "licenses"}


def parse_entries(text):
    """Return a list of (section, entry_dict, line_number)."""
    entries = []
    section = None
    current = None
    for number, raw in enumerate(text.splitlines(), start=1):
        line = raw.split(" #", 1)[0].rstrip() if not raw.lstrip().startswith("#") else ""
        if not line.strip():
            continue
        top = re.match(r"^([A-Za-z_]+):\s*(.*)$", line)
        if top and not line.startswith(" "):
            section = top.group(1) if top.group(1) in SECTIONS else None
            current = None
            continue
        if section is None:
            continue
        item = re.match(r"^\s*-\s+([A-Za-z_]+):\s*(.*)$", line)
        if item:
            current = {item.group(1): clean(item.group(2))}
            entries.append((section, current, number))
            continue
        field = re.match(r"^\s+([A-Za-z_]+):\s*(.*)$", line)
        if field and current is not None:
            current[field.group(1)] = clean(field.group(2))
    return entries


def clean(value):
    value = value.strip()
    if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
        value = value[1:-1]
    return value


def check(text, today):
    errors, warnings = [], []
    for section, entry, number in parse_entries(text):
        name = f"{section}[{entry.get('id', '?')}] (line {number})"
        if not entry.get("statement"):
            errors.append(f"{name}: missing `statement` (why is it safe to ignore?)")
        expired = entry.get("expired_at")
        if not expired:
            errors.append(f"{name}: missing `expired_at`")
            continue
        try:
            when = date.fromisoformat(expired)
        except ValueError:
            errors.append(f"{name}: expired_at {expired!r} is not YYYY-MM-DD")
            continue
        if when < today:
            errors.append(f"{name}: expired on {when}")
        elif when > today + timedelta(days=MAX_DAYS):
            errors.append(f"{name}: expires {when}, more than {MAX_DAYS} days from {today}")
        elif when <= today + timedelta(days=WARN_DAYS):
            warnings.append(f"{name}: expires on {when}, within {WARN_DAYS} days")
    return errors, warnings


def main(argv):
    path = ".trivyignore.yaml"
    today = date.today()
    args = argv[1:]
    while args:
        a = args.pop(0)
        if a == "--today":
            today = date.fromisoformat(args.pop(0))
        else:
            path = a
    with open(path, encoding="utf-8") as f:
        errors, warnings = check(f.read(), today)
    for w in warnings:
        print(f"warning: {w}")
    for e in errors:
        print(f"error: {e}")
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
