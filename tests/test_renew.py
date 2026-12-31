"""ios/renew.py, with a fake GitHub that somebody else controls, and a fake ios/send.sh."""
import contextlib
import importlib.util
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from fake_build import ROOT, bundle


class RenewTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.tmp = Path(folder.name)
        self.main, self.keys, self.github = (self.tmp / name for name in ("main", "keys", "github"))
        self.github.mkdir()
        subprocess.run([ROOT / "bin/release-key"], env={"PATH": os.environ["PATH"], "HOME": str(self.tmp), "JIRIS_HOME": str(self.keys)},
                       check=True, capture_output=True)
        subprocess.run(["git", "init", "-q", "-b", "main", self.main], check=True)
        # Only the public halves stay where the timer runs.
        self.home = self.tmp / "home"
        public = self.home / ".config/jiris"
        public.mkdir(parents=True)
        for name in "release-key.pub", "release-key-spare.pub":
            (public / name).write_text((self.keys / name).read_text())
        spec = importlib.util.spec_from_file_location("renew", ROOT / "ios/renew.py")
        self.renew = importlib.util.module_from_spec(spec)
        # GitHub's computers have no python3-cryptography. It is only for the questions to Apple.
        names = ["cryptography", "cryptography.hazmat", "cryptography.hazmat.primitives", "cryptography.hazmat.primitives.asymmetric"]
        with mock.patch.dict(sys.modules, {name: mock.MagicMock() for name in names}), mock.patch.dict(os.environ, {"HOME": str(self.home)}):
            os.environ.pop("JIRIS_HOME", None)
            spec.loader.exec_module(self.renew)
        self.renew.SOURCE, self.renew.RELEASES = str(self.main), self.github.as_uri()

    def git(self, *args):
        return subprocess.run(["git", "-C", self.main, "-c", "user.name=x", "-c", "user.email=x@example.com", *args],
                              check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, version, text):
        """A commit on main whose send.sh says that it ran."""
        (self.main / "ios").mkdir(exist_ok=True)
        (self.main / "VERSION").write_text(f"version={version}\nstage=alpha\n")
        script = self.main / "ios/send.sh"
        script.write_text(f"#!/bin/sh\necho {text} >>'{self.tmp}/sent'\n")
        script.chmod(0o755)
        self.git("add", "-A")
        self.git("commit", "-qm", text)
        return self.git("rev-parse", "HEAD")

    def release(self, version, commit, key="release-key"):
        file = bundle(self.github / "app.tar.zst", files={"manifest.json": json.dumps({"version": version, "commit": commit})})
        (self.github / "app.tar.zst.sig").unlink(missing_ok=True)
        subprocess.run(["ssh-keygen", "-q", "-Y", "sign", "-f", self.keys / key, "-n", "jiris-release", file], check=True, capture_output=True)

    def send(self):
        """What was built until now, and why nothing was if so."""
        why = ""
        with contextlib.redirect_stdout(io.StringIO()):
            try:
                self.renew.send()
            except (SystemExit, subprocess.CalledProcessError) as reason:
                why = str(reason)
        sent = self.tmp / "sent"
        return sent.read_text().split() if sent.exists() else [], why

    def test_it_builds_the_signed_release_and_not_main(self):
        self.release("0.1.0", self.commit("0.1.0", "one"))
        self.commit("9.0.0", "from-a-thief")
        self.assertEqual(self.send(), (["one"], ""))
        self.assertEqual(self.send(), (["one", "one"], ""))  # no new release for two months
        self.release("0.2.0", self.commit("0.2.0", "two"), key="release-key-spare")
        self.assertEqual(self.send(), (["one", "one", "two"], ""))

    def test_a_release_with_another_key_or_no_key_builds_nothing(self):
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", self.keys / "stranger"], check=True)
        commit = self.commit("0.1.0", "from-a-thief")
        self.release("0.1.0", commit, key="stranger")
        sent, why = self.send()
        self.assertEqual(sent, [])
        self.assertIn("ssh-keygen", why)
        # A good signature of another file.
        self.release("0.1.0", commit)
        bundle(self.github / "app.tar.zst", files={"manifest.json": json.dumps({"version": "0.2.0", "commit": commit})})
        self.assertEqual(self.send()[0], [])
        self.assertFalse(self.renew.REPO.exists())
        self.release("0.1.0", commit)
        for key in self.renew.SIGNERS:
            key.unlink()
        self.assertEqual(self.send()[0], [])

    def test_an_older_release_does_not_come_back(self):
        one, two = self.commit("0.9.0", "one"), self.commit("0.10.0", "two")
        self.release("0.10.0", two)
        self.assertEqual(self.send(), (["two"], ""))
        self.release("0.9.0", one)
        self.assertEqual(self.send(), (["two"], "the newest release is 0.9.0, but 0.10.0 was built already. Nothing was sent"))

    def test_the_commit_counts_and_not_where_main_is(self):
        first = self.commit("0.1.0", "one")
        two = self.commit("0.2.0", "two")
        self.git("tag", "v0.2.0")
        self.git("reset", "-q", "--hard", first)
        self.commit("0.2.0", "from-a-thief")
        self.release("0.2.0", two)
        self.assertEqual(self.send(), (["two"], ""))
        self.assertEqual(subprocess.run(["git", "-C", self.renew.REPO, "rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip(), two)


if __name__ == "__main__":
    unittest.main()
