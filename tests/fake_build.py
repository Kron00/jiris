"""Runs stick/build.sh in a clone of its own, with a fake Ubuntu ISO, xorriso and network."""
import gzip
import hashlib
import io
import os
import re
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
STICK = ROOT / "stick"
ISO = b"ubuntu"
SOURCES = """sources:
- id: ubuntu-server-minimal
  path: ubuntu-server-minimal.squashfs
- id: ubuntu-server
  path: ubuntu-server-minimal.ubuntu-server.squashfs
  type: fsimage-layered
"""
# Two packages in the form of Ubuntu's index.
DEB = b"deb"
INDEX = "\n".join(f"Package: linux-{kind}-7.3.0-15-generic\nFilename: pool/{kind}.deb\n"
                  f"SHA512: {hashlib.sha512(DEB).hexdigest()}\n" for kind in ("image", "modules")) + \
    "\nPackage: linux-image-generic\nDepends: linux-image-7.3.0-15-generic, linux-modules-7.3.0-15-generic\n"
# $OFFLINE: the download fails. $BROKEN: it gives another file.
CURL = """#!/bin/sh
while [ $# -gt 1 ]; do [ "$1" = -o ] && out=$2; shift; done
echo "$1" >>"$HOME/urls"
[ -z "$OFFLINE" ] || exit 22
case $1 in
*Packages.gz) cat "$HOME/index.gz" ;;
*.iso) [ "$out" = /dev/null ] || printf "${BROKEN:-ubuntu}" >"$out" ;;
*) printf deb >"$out" ;;
esac
"""
XORRISO = """#!/bin/sh
echo "$*" >>"$HOME/xorriso"
while [ $# -gt 1 ]; do
  case $1 in -extract) cp "$HOME/sources" "$3" ;; -outdev) echo iso >"$2"; [ -z "$FULL" ] || exit 1 ;; esac
  shift
done
"""


def bundle(path, version="0.0.1", files=()):
    """A small release, so that a test does not wait for the compiler."""
    plain = io.BytesIO()
    with tarfile.open(fileobj=plain, mode="w") as tar:
        for name, text in {"manifest.json": f'{{"version": "{version}"}}', "bin/jirisd": "recorder", **dict(files)}.items():
            entry = tarfile.TarInfo(name)
            entry.size = len(text)
            tar.addfile(entry, io.BytesIO(text.encode()))
    subprocess.run(["zstd", "-q", "-f", "-o", path], input=plain.getvalue(), check=True)
    return path


class BuildTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name).resolve()
        (self.tmp / "path").mkdir()
        for name, text in {"curl": CURL, "xorriso": XORRISO, "sleep": "#!/bin/sh\n"}.items():
            (self.tmp / "path" / name).write_text(text)
            (self.tmp / "path" / name).chmod(0o755)
        (self.tmp / "index.gz").write_bytes(gzip.compress(INDEX.encode()))
        (self.tmp / "sources").write_text(SOURCES)
        (self.tmp / "id.pub").write_text("ssh-ed25519 AAAA test\n")
        self.app = bundle(self.tmp / "app.tar.zst")
        # A clone with one commit and no older history.
        self.clone = self.tmp / "clone"
        shutil.copytree(ROOT, self.clone, ignore=shutil.ignore_patterns(".git", ".cache", "__pycache__", "out", "ios", "node_modules"))
        self.stick, self.cache = self.clone / "stick", self.clone / "stick/.cache"
        build = self.stick / "build.sh"
        build.write_text(re.sub("(?m)^iso_sha256=.*", f"iso_sha256={hashlib.sha256(ISO).hexdigest()}", build.read_text()))
        self.git("init", "-q", "-b", "main")
        self.commit_all("one")
        self.cache.mkdir()
        (self.cache / "ubuntu-26.04-live-server-amd64.iso").write_bytes(ISO)
        self.commit = self.git("rev-parse", "HEAD").strip()

    def git(self, *args):
        return subprocess.run(["git", "-C", self.clone, *args], check=True, capture_output=True, text=True,
                              env={**os.environ, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull}).stdout

    def commit_all(self, text):
        self.git("add", "-A")
        self.git("-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-qm", text)

    def run_build(self, *args, **env):
        return subprocess.run([self.stick / "build.sh", *args], capture_output=True, text=True, env={
            "PATH": f"{self.tmp}/path:{os.environ['PATH']}", "HOME": str(self.tmp), "JIRIS_USER": "tester",
            "JIRIS_TIMEZONE": "UTC", "SSH_KEYS_FILE": str(self.tmp / "id.pub"), "JIRIS_APP": str(self.app),
            "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, **env})

    def build(self, *args, **env):
        result = self.run_build(*args, **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result

    def stage(self, name):
        return self.cache / "stage" / name

    def urls(self):
        log = self.tmp / "urls"
        return log.read_text().split() if log.exists() else []
