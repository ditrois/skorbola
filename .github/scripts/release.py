"""Send a tested binary using GitHub OIDC and a repository-scoped SSH key."""
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
from urllib.parse import parse_qsl, urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *_args, **_kwargs):
        raise ValueError("Unexpected identity endpoint redirect")


def identity(commit, digest, ci, attempt):
    endpoint = urlsplit(os.environ["ACTIONS_ID_TOKEN_REQUEST_URL"])
    if (endpoint.scheme != "https" or endpoint.username is not None or endpoint.port not in (None, 443)
            or endpoint.fragment or not re.fullmatch(r"[a-z0-9.-]+\.actions\.githubusercontent\.com", endpoint.hostname or "")):
        raise ValueError("Unexpected GitHub identity endpoint")
    query = parse_qsl(endpoint.query, keep_blank_values=True)
    if any(k == "audience" for k, _ in query):
        raise ValueError("Unexpected pre-existing audience")
    query.append(("audience", f"urn:ditrois:skorbola:deploy:{commit}:{digest}:{ci}:{attempt}"))
    request = Request(endpoint._replace(query=urlencode(query)).geturl(), headers={
        "Authorization": "Bearer " + os.environ["ACTIONS_ID_TOKEN_REQUEST_TOKEN"],
        "Accept": "application/json",
    })
    with build_opener(ProxyHandler({}), NoRedirect).open(request, timeout=15) as response:
        raw = response.read(16385)
    if len(raw) > 16384:
        raise ValueError("Oversized identity response")
    token = json.loads(raw)["value"]
    if not re.fullmatch(r"[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+", token) or len(token) >= 8192:
        raise ValueError("Invalid identity response")
    return token.encode("ascii") + b"\n"


def deploy():
    commit, ci = os.environ["CANDIDATE"], os.environ["CI_RUN"]
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())["workflow_run"]
    attempt = str(event["run_attempt"])
    if not re.fullmatch(r"[a-f0-9]{40}", commit) or not all(re.fullmatch(r"[1-9][0-9]{0,19}", x) for x in (ci, attempt)):
        raise ValueError("Invalid release identifiers")
    host = os.environ["DEPLOY_HOST"]
    if not re.fullmatch(r"skorbola-deploy@[a-zA-Z0-9.-]+", host):
        raise ValueError("Missing restricted SSH host")
    binary = Path(sys.argv[1])
    with binary.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    with tempfile.TemporaryDirectory() as temp, tempfile.TemporaryFile() as frame:
        root = Path(temp)
        key = root / "key"
        with key.open("x") as secret:
            os.chmod(key, 0o600)
            secret.write(os.environ["DEPLOY_KEY"].rstrip() + "\n")
        known = root / "known_hosts"
        known.write_text(os.environ["DEPLOY_KNOWN_HOSTS"].rstrip() + "\n")
        frame.write(identity(commit, digest, ci, attempt))
        with binary.open("rb") as stream:
            shutil.copyfileobj(stream, frame)
        frame.seek(0)
        subprocess.run([
            "ssh", "-T", "-F", "/dev/null", "-i", str(key), "-o", "IdentitiesOnly=yes",
            "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=10",
            "-o", "UserKnownHostsFile=" + str(known), "-o", "GlobalKnownHostsFile=/dev/null",
            host, f"deploy {commit} {digest} {ci} {attempt}",
        ], stdin=frame, timeout=300, check=True)


if __name__ == "__main__":
    try:
        deploy()
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError):
        raise SystemExit("Deployment did not return a verified receipt. Check the OVH release log.") from None
