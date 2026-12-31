#!/usr/bin/python3
"""Sends the app to TestFlight again when less than 60 of the 90 days are left that Apple lets a build work.

  ios/renew.py            send a new build of origin/main if it is time
  ios/renew.py --check    only say how long the newest build still works

A timer of the owner runs this every few hours, see ios/README.md. What fails is tried again by a later
run. It needs the folder with the keys that ios/send.sh describes, and python3-cryptography.
"""
import base64
import json
import os
import re
import subprocess
import sys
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


def send():
    if not REPO.exists():
        subprocess.run(["git", "clone", "-q", SOURCE, REPO], check=True, timeout=600)
    for command in ["fetch", "-q", "origin", "main"], ["checkout", "-q", "--detach", "origin/main"]:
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
