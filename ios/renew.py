#!/usr/bin/python3
"""Sends the app to TestFlight again when less than 60 of the 90 days are left that Apple lets a build work.

  renew.py            send a new build of the newest signed release if it is time
  renew.py --check    only say how long the newest build still works

A timer of the owner runs a copy of this file every few hours, see ios/README.md. What fails is tried again
by a later run. It needs the folder with the keys that ios/send.sh describes, the public halves of the keys
that sign releases, and python3-cryptography.
"""
import base64
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.parse
import urllib.request
from datetime import datetime
from pathlib import Path

from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec, utils

DAY = 86400
RENEW = 60 * DAY
KEYS = Path(os.environ.get("KEYS", Path.home() / ".config/jiris/apple"))
# A copy of the repository of its own, so that nobody's unfinished work is sent.
REPO = Path.home() / ".local/share/jiris-renew"
SOURCE = "https://github.com/Kron00/jiris.git"
RELEASES = "https://github.com/Kron00/jiris/releases/latest/download"
SIGNERS = [Path(os.environ.get("JIRIS_HOME", Path.home() / ".config/jiris"), name) for name in ("release-key.pub", "release-key-spare.pub")]


def token():
    ids = dict(line.strip().split("=", 1) for line in (KEYS / "ids").read_text().splitlines() if "=" in line)
    key = serialization.load_pem_private_key((KEYS / "key.p8").read_bytes(), None)

    def b64(data):
        return base64.urlsafe_b64encode(data).rstrip(b"=")

    now = int(time.time())
    head = {"alg": "ES256", "kid": ids["KEY_ID"], "typ": "JWT"}
    body = {"iss": ids["ISSUER_ID"], "iat": now, "exp": now + 600, "aud": "appstoreconnect-v1"}
    text = b64(json.dumps(head).encode()) + b"." + b64(json.dumps(body).encode())
    r, s = utils.decode_dss_signature(key.sign(text, ec.ECDSA(hashes.SHA256())))
    return (text + b"." + b64(r.to_bytes(32, "big") + s.to_bytes(32, "big"))).decode()


def ask(path, method="GET", body=None, **query):
    """One request to App Store Connect."""
    url = f"https://api.appstoreconnect.apple.com/v1/{path}" + ("?" + urllib.parse.urlencode(query) if query else "")
    request = urllib.request.Request(url, method=method, data=json.dumps(body).encode() if body else None,
                                     headers={"Authorization": "Bearer " + token(), "Content-Type": "application/json"})
    with urllib.request.urlopen(request, timeout=60) as reply:
        data = reply.read()
    return json.loads(data) if data else None


def app():
    bundle = re.search(r"(?m)^JIRIS_BUNDLE_ID\s*=\s*(\S+)", (KEYS / "app.xcconfig").read_text()).group(1)
    return next(a["id"] for a in ask("apps", **{"filter[bundleId]": bundle})["data"] if a["attributes"]["bundleId"] == bundle)


def builds():
    """When the newest build that works ends, and when the last one was sent, working or not."""
    found = ask("builds", **{"filter[app]": app(), "sort": "-uploadedDate", "limit": 20,
                             "fields[builds]": "uploadedDate,expirationDate,expired,processingState"})["data"]
    every = [b["attributes"] for b in found]

    def at(build, key):
        return datetime.fromisoformat(build[key]).timestamp()

    good = [at(b, "expirationDate") for b in every if b["processingState"] == "VALID" and not b["expired"]]
    return max(good, default=0), max((at(b, "uploadedDate") for b in every), default=0)


def released():
    """Version and commit of the newest release, from its signed part. Whoever has only the GitHub login can
    change main and offer any release, but cannot sign one."""
    with tempfile.TemporaryDirectory() as tmp:
        bundle, signature, signers = Path(tmp, "app.tar.zst"), Path(tmp, "app.tar.zst.sig"), Path(tmp, "signers")
        for file in bundle, signature:
            with urllib.request.urlopen(f"{RELEASES}/{file.name}", timeout=60) as reply, open(file, "wb") as out:
                shutil.copyfileobj(reply, out)
        signers.write_text("".join(f'jiris-release namespaces="jiris-release" {key.read_text().strip()}\n' for key in SIGNERS if key.is_file()))
        with open(bundle, "rb") as file:
            subprocess.run(["ssh-keygen", "-Y", "verify", "-f", signers, "-I", "jiris-release", "-n", "jiris-release", "-s", signature],
                           stdin=file, check=True)
        with tarfile.open(bundle) as tar:
            manifest = json.load(tar.extractfile("manifest.json"))
    return manifest["version"], manifest["commit"]


def number(version):
    return tuple(map(int, version.split(".")))


def send():
    version, commit = released()
    if not REPO.exists():
        subprocess.run(["git", "clone", "-q", "--no-checkout", SOURCE, REPO], check=True, timeout=600)
    # The checkout is still what was built last. An old release has a good signature too.
    if (REPO / "VERSION").is_file():
        last = re.search(r"(?m)^version=(\S+)", (REPO / "VERSION").read_text()).group(1)
        if number(version) < number(last):
            sys.exit(f"the newest release is {version}, but {last} was built already. Nothing was sent")
    # By its hash, also when main does not have it any more: the signature counts, and not what main is now.
    for command in ["fetch", "-q", "origin", commit], ["checkout", "-q", "-f", "--detach", commit]:
        subprocess.run(["git", "-C", REPO, *command], check=True, timeout=600)
    subprocess.run([REPO / "ios/send.sh"], check=True, timeout=3600)


def main():
    until, sent = builds()
    left = until - time.time()
    print(f"the newest build works for {max(left, 0) / DAY:.0f} more days")
    # Apple still looks at what was sent just now.
    if "--check" not in sys.argv and left < RENEW and time.time() - sent > DAY:
        send()
        print("a new build is on its way")


if __name__ == "__main__":
    main()
