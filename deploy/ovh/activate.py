#!/usr/bin/python3 -I
"""Receive and run SkorBola releases as the application user on alternating slots."""
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import sqlite3
import subprocess
import sys
import tempfile
import time

ROOT = Path("/srv/skorbola-production")
RELEASES = ROOT / "releases"
SHARED = ROOT / "shared"
DATABASE = SHARED / "data/skorbola.sqlite"
CURRENT = ROOT / "current"
GATEWAY_SERVICE = "property-preview.service"
GATEWAY_CONFIG = "/srv/property-preview/nginx.conf"
HOST = "skorbola.ditrois.com"
PORTS = (18090, 18091)
SERVICE_USER = "skorbola"
PROBES = (("/up", b""), ("/", b"SkorBola"), ("/assets/skorbola.css", b":root"))


def run(*args, **kwargs):
    return subprocess.run(args, check=True, timeout=60, **kwargs)


def link(path, destination):
    temporary = path.with_name("." + path.name + ".next")
    temporary.unlink(missing_ok=True)
    temporary.symlink_to(destination)
    temporary.replace(path)


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def receive(release, expected):
    with tempfile.TemporaryDirectory(prefix=".incoming-", dir=RELEASES) as temporary:
        candidate = Path(temporary) / "skorbola"
        limit = 64 * 1024 * 1024
        size = 0
        signal.alarm(60)
        try:
            with candidate.open("xb") as output:
                while chunk := sys.stdin.buffer.read(1024 * 1024):
                    size += len(chunk)
                    if size > limit:
                        raise ValueError("Release exceeds its size limit")
                    output.write(chunk)
        finally:
            signal.alarm(0)
        if not size or digest(candidate) != expected:
            raise ValueError("Release binary checksum mismatch")
        release.mkdir(exist_ok=True)
        release.chmod(0o755)
        binary = release / "skorbola"
        if binary.exists():
            if digest(binary) != expected:
                raise ValueError("Release commit already has a different binary")
        else:
            candidate.chmod(0o755)
            candidate.replace(binary)


def snapshot(path):
    with sqlite3.connect(f"file:{DATABASE}?mode=ro", uri=True) as source, sqlite3.connect(path) as copy:
        source.backup(copy)
        if copy.execute("PRAGMA integrity_check").fetchone() != ("ok",):
            raise ValueError("SQLite backup failed its integrity check")
    path.chmod(0o600)


def migrate(release):
    if DATABASE.exists():
        backups = ROOT / "backups"
        with tempfile.NamedTemporaryFile(prefix=".pending-", dir=backups, delete=False) as pending:
            backup = Path(pending.name)
        try:
            snapshot(backup)
            backup.rename(backups / f"{time.time_ns()}-{release.name}.sqlite")
        finally:
            backup.unlink(missing_ok=True)
    run("runuser", "-u", SERVICE_USER, "--", str(release / "skorbola"), "migrate", "--force", cwd=SHARED)


def probe(base, revision=None):
    for route, expected in PROBES:
        args = [
            "curl", "-fsS", "--max-time", "4", "--noproxy", "*",
            "-H", f"Host: {HOST}", "-H", "X-Forwarded-Proto: https",
        ]
        if revision:
            args += ["--insecure", "--resolve", f"{HOST}:443:127.0.0.1", "-i"]
        response = run(*args, base + route, capture_output=True).stdout
        if revision:
            headers, response = response.split(b"\r\n\r\n", 1)
            if b"x-skorbola-revision: " + revision.encode() not in headers.lower().split(b"\r\n"):
                raise ValueError("OVH gateway returned the wrong release")
        if expected not in response:
            raise ValueError(f"Unexpected response from {route}")


def ready(base, revision=None):
    failure = None
    for _ in range(14):
        try:
            probe(base, revision)
            return
        except (subprocess.SubprocessError, ValueError) as error:
            failure = error
            time.sleep(1)
    raise ValueError(f"Release health checks failed: {failure}")


def reload_gateway():
    run("/usr/sbin/nginx", "-t", "-c", GATEWAY_CONFIG)
    run("systemctl", "kill", "--kill-whom=main", "--signal=HUP", GATEWAY_SERVICE)


def service(port):
    return f"skorbola@{port}.service"


def cleanup(release):
    previous = sorted(
        (path for path in RELEASES.iterdir() if path != release and re.fullmatch(r"[a-f0-9]{40}", path.name)
         and not path.is_symlink() and (path / "activated").is_file()),
        key=lambda path: (path / "activated").stat().st_mtime_ns,
        reverse=True,
    )
    # The inactive slot can still serve a draining connection, so keep its target too.
    slot_targets = {(ROOT / f"slot-{port}").resolve() for port in PORTS}
    for old in previous[2:]:
        if old not in slot_targets:
            shutil.rmtree(old)


def activate(release, rollback):
    previous = CURRENT.resolve(strict=True)
    if previous == release:
        probe(f"https://{HOST}", release.name)
        (release / "activated").touch()
        print(json.dumps({"commit": release.name, "status": "already_live"}))
        return
    old_port = int((previous / "port").read_text()) if (previous / "port").is_file() else None
    if old_port not in (*PORTS, None):
        raise ValueError("Unknown active slot")
    port = PORTS[1] if old_port == PORTS[0] else PORTS[0]
    if not rollback:
        migrate(release)
    (release / "port").write_text(f"{port}\n")
    upstream = release / "upstream.conf"
    upstream.write_text(
        f"proxy_pass http://127.0.0.1:{port};\n"
        f"add_header X-SkorBola-Revision {release.name} always;\n"
        'add_header Cache-Control "no-cache, must-revalidate" always;\n'
    )
    upstream.chmod(0o644)
    unit = service(port)
    run("systemctl", "stop", unit)
    link(ROOT / f"slot-{port}", release)
    try:
        run("systemctl", "start", unit)
        ready(f"http://127.0.0.1:{port}")
        run("systemctl", "enable", unit)
        link(CURRENT, release)
        reload_gateway()
        ready(f"https://{HOST}", release.name)
    except (OSError, ValueError, subprocess.SubprocessError):
        if CURRENT.resolve() == release:
            link(CURRENT, previous)
            reload_gateway()
        run("systemctl", "disable", "--now", unit)
        raise
    (release / "activated").touch()
    if old_port:
        run("systemctl", "disable", service(old_port))
        # Keep the previous process through the upstream read timeout and drain.
        time.sleep(16)
        run("systemctl", "stop", service(old_port))
    cleanup(release)
    print(json.dumps({"commit": release.name, "status": "activated", "port": port}))


def main(args):
    rollback = len(args) == 2 and args[0] == "--rollback"
    if rollback and os.environ.get("SUDO_USER") == "skorbola-deploy":
        raise ValueError("Rollback requires an OVH operator")
    commit = ""
    if len(args) == 2:
        commit = args[1] if rollback else args[0]
    if not re.fullmatch(r"[a-f0-9]{40}", commit):
        raise ValueError("Invalid release revision")
    release = RELEASES / commit
    with (ROOT / "deploy.lock").open("a") as lock, (ROOT / "scheduler.lock").open("r+") as scheduler_lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        fcntl.flock(scheduler_lock, fcntl.LOCK_EX)
        if rollback:
            if not (release / "activated").is_file():
                raise ValueError("Rollback target has no successful activation")
        else:
            if not re.fullmatch(r"[a-f0-9]{64}", args[1]):
                raise ValueError("Invalid release checksum")
            receive(release, args[1])
        activate(release, rollback)


if __name__ == "__main__":
    os.umask(0o027)
    try:
        main(sys.argv[1:])
    except (OSError, ValueError, sqlite3.Error, subprocess.SubprocessError) as error:
        raise SystemExit(f"SkorBola activation failed: {error}") from None
