#!/usr/bin/env python3
"""Build dist/smokeng-checkmk-<version>.mkp from integrations/checkmk/ (stdlib only).

An MKP is a gzipped tar of `info`, `info.json` and one tar per part; see
https://docs.checkmk.com/latest/en/devel_mkps.html. Reproducible: sorted entries,
fixed mtime, root owner.

    python3 -I scripts/mkp.py [--version v0.38.0] [--out dist]
"""

import argparse
import gzip
import io
import json
import pprint
import re
import subprocess
import sys
import tarfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SRC = ROOT / "integrations" / "checkmk"
PLUGIN_FAMILY = "smokeng"
PART = "cmk_addons_plugins"  # installs to local/lib/python3/cmk_addons/plugins/
NOTIFY_PART = "notifications"  # installs to local/share/check_mk/notifications/
MTIME = 1_700_000_000
GITHUB = "https://github.com/Timdebruijn/smokeng"


def mkp_version(describe: str) -> str:
    """git describe output to a semver string. A plain tag stays itself; a build between tags
    becomes build metadata (0.37.0+3.gabc1234.dirty), which sorts at or after the tag."""
    v = describe.strip().removeprefix("v")
    if re.fullmatch(r"\d+\.\d+\.\d+", v):
        return v
    m = re.fullmatch(r"(\d+\.\d+\.\d+)-(\d+)-g([0-9a-f]+)(-dirty)?", v)
    if m:
        return f"{m[1]}+{m[2]}.g{m[3]}" + (".dirty" if m[4] else "")
    return "0.0.0+" + (re.sub(r"[^0-9A-Za-z]+", ".", v).strip(".") or "dev")


def git_version() -> str:
    try:
        return subprocess.run(["git", "describe", "--tags", "--always", "--dirty"], cwd=ROOT,
                              capture_output=True, text=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError):
        return "dev"


def _tar(entries: list[tuple[str, bytes, int]]) -> bytes:
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.GNU_FORMAT) as tar:
        for name, data, mode in sorted(entries):
            ti = tarfile.TarInfo(name)
            ti.size, ti.mode, ti.mtime = len(data), mode, MTIME
            ti.uid = ti.gid = 0
            ti.uname = ti.gname = "root"
            tar.addfile(ti, io.BytesIO(data))
    return buf.getvalue()


def _files(base: Path, prefix: str, executable) -> list[tuple[str, bytes, int]]:
    out = []
    for p in sorted(base.rglob("*")):
        rel = p.relative_to(base).parts
        # Only what the package needs: no caches, .DS_Store, editor swap or backup files.
        if p.is_file() and not any(x.startswith(".") or x == "__pycache__" for x in rel) \
                and not p.name.endswith(("~", ".pyc", ".swp", ".orig", ".bak")):
            mode = 0o755 if executable(rel) else 0o644
            out.append((prefix + p.relative_to(base).as_posix(), p.read_bytes(), mode))
    if not out:
        sys.exit(f"mkp.py: no files under {base}")
    return out


def plugin_files() -> list[tuple[str, bytes, int]]:
    return _files(SRC / PLUGIN_FAMILY, f"{PLUGIN_FAMILY}/", lambda rel: rel[0] == "libexec")


def notification_files() -> list[tuple[str, bytes, int]]:
    """Notification scripts: Checkmk runs them, so every one is executable."""
    return _files(SRC / NOTIFY_PART, "", lambda rel: True)


def build(version: str, packaged: str = "2.5.0") -> bytes:
    files = plugin_files()
    notify = notification_files()
    info = {
        "author": "smokeng",
        "description": "One Checkmk service per smokeng series, with state from smokeng's alerts "
                       "and round trip and loss as metrics. A notification method passes "
                       "acknowledgements made in Checkmk on to smokeng.",
        "download_url": GITHUB,
        "files": {PART: [n for n, _, _ in files], NOTIFY_PART: [n for n, _, _ in notify]},
        "name": "smokeng",
        "title": "smokeng latency monitor",
        "version": version,
        "version.min_required": "2.5.0",
        "version.packaged": packaged,
        "version.usable_until": None,
    }
    members = [
        ("info", (pprint.pformat(info) + "\n").encode(), 0o644),
        ("info.json", json.dumps(info).encode(), 0o644),
        (f"{PART}.tar", _tar(files), 0o644),
        (f"{NOTIFY_PART}.tar", _tar(notify), 0o644),
    ]
    raw = _tar(members)
    # gzip with a fixed mtime and no file name, so the bytes depend on the content alone
    return gzip.compress(raw, mtime=0)


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--version", help="git describe style, default: git describe")
    ap.add_argument("--out", default=str(ROOT / "dist"))
    args = ap.parse_args()
    version = mkp_version(args.version or git_version())
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    path = out / f"smokeng-checkmk-{version}.mkp"
    path.write_bytes(build(version))
    print(path)


if __name__ == "__main__":
    main()
