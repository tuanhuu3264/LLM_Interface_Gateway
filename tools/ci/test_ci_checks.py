"""Tests for check_pins.py and check_trivyignore.py (run: pytest tools/ci)."""

import sys
from datetime import date
from pathlib import Path

sys.path.insert(0, str(Path(__file__).parent))

import check_pins  # noqa: E402
import check_trivyignore  # noqa: E402

TODAY = date(2026, 11, 28)

SHA = "3d3c42e5aac5ba805825da76410c181273ba90b1"


def test_pins_accept_sha_and_local():
    text = f"steps:\n  - uses: actions/checkout@{SHA} # v7\n  - uses: ./local\n"
    assert check_pins.problems(text, "x.yml") == []


def test_pins_reject_tag_and_branch():
    text = "  - uses: actions/checkout@v4\n  - uses: a/b@main\n  - uses: a/c\n"
    assert len(check_pins.problems(text, "x.yml")) == 3


def test_pins_docker_needs_digest():
    assert check_pins.problems("  - uses: docker://alpine:3", "x.yml")
    assert not check_pins.problems("  - uses: docker://alpine@sha256:" + "a" * 64, "x.yml")


def test_repo_workflows_are_pinned():
    root = Path(__file__).resolve().parents[2] / ".github" / "workflows"
    assert check_pins.main(["x", str(root)]) == 0


def entry(expired, statement="'not reachable'"):
    lines = ["vulnerabilities:", "  - id: CVE-2026-0001"]
    if statement:
        lines.append(f"    statement: {statement}")
    if expired:
        lines.append(f"    expired_at: {expired}")
    return "\n".join(lines) + "\n"


def test_trivyignore_empty_is_fine():
    assert check_trivyignore.check("# nothing\nvulnerabilities: []\n", TODAY) == ([], [])


def test_trivyignore_valid_entry():
    errors, warnings = check_trivyignore.check(entry("2027-01-15"), TODAY)
    assert errors == [] and warnings == []


def test_trivyignore_expired_entry_fails():
    errors, _ = check_trivyignore.check(entry("2026-11-01"), TODAY)
    assert errors and "expired" in errors[0]


def test_trivyignore_too_far_fails():
    errors, _ = check_trivyignore.check(entry("2027-06-01"), TODAY)
    assert errors and "90 days" in errors[0]


def test_trivyignore_missing_fields_fail():
    assert check_trivyignore.check(entry(None), TODAY)[0]
    assert check_trivyignore.check(entry("2027-01-15", statement=None), TODAY)[0]


def test_trivyignore_soon_warns():
    errors, warnings = check_trivyignore.check(entry("2026-12-02"), TODAY)
    assert errors == [] and len(warnings) == 1


def test_repo_trivyignore_is_valid():
    path = Path(__file__).resolve().parents[2] / ".trivyignore.yaml"
    errors, _ = check_trivyignore.check(path.read_text(encoding="utf-8"), TODAY)
    assert errors == []
