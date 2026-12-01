"""Record the machine and tool versions a benchmark ran on (BR-8).

Usage:
    python bench/scripts/collect_env.py <output-dir>

Writes <output-dir>/env.json. Every published number needs this file next to
its raw data. Fields that cannot be read are recorded as null, never guessed.
"""

import json
import os
import platform
import shutil
import subprocess
import sys
from datetime import datetime, timezone


def run(cmd):
    try:
        out = subprocess.run(cmd, capture_output=True, text=True, timeout=20, check=False)
        return (out.stdout or out.stderr).strip() or None
    except (OSError, subprocess.SubprocessError):
        return None


def tool_version(name, args):
    return run([name] + args) if shutil.which(name) else None


def cpu_model():
    if platform.system() == "Windows":
        out = run(["powershell", "-NoProfile", "-Command", "(Get-CimInstance Win32_Processor).Name"])
        return out
    if os.path.exists("/proc/cpuinfo"):
        with open("/proc/cpuinfo", encoding="utf-8") as f:
            for line in f:
                if line.startswith("model name"):
                    return line.split(":", 1)[1].strip()
    return platform.processor() or None


def total_ram_bytes():
    if platform.system() == "Windows":
        out = run(["powershell", "-NoProfile", "-Command", "(Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory"])
        return int(out) if out and out.isdigit() else None
    if hasattr(os, "sysconf") and "SC_PHYS_PAGES" in os.sysconf_names:
        return os.sysconf("SC_PAGE_SIZE") * os.sysconf("SC_PHYS_PAGES")
    return None


def git_sha():
    return run(["git", "rev-parse", "--short", "HEAD"])


def main():
    out_dir = sys.argv[1]
    os.makedirs(out_dir, exist_ok=True)
    env = {
        "collected_at": datetime.now(timezone.utc).isoformat(),
        "git_sha": git_sha(),
        "os": platform.platform(),
        "cpu_model": cpu_model(),
        "cpu_logical_cores": os.cpu_count(),
        "ram_bytes": total_ram_bytes(),
        "go": tool_version("go", ["version"]),
        "k6": tool_version("k6", ["version"]),
        "docker": tool_version("docker", ["version", "--format", "{{.Server.Version}} (server)"]),
        "python": platform.python_version(),
        "note": "Client, gateway and mock share this machine unless stated otherwise in summary.md.",
    }
    with open(os.path.join(out_dir, "env.json"), "w", encoding="utf-8") as f:
        json.dump(env, f, indent=2)
        f.write("\n")


if __name__ == "__main__":
    main()
