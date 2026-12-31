"""bin/bundle, bin/release-key and bin/publish, in a clone of their own with a fake GitHub."""
import json
import os
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path

from fake_build import ROOT, BuildTest

VERSION = dict(line.split("=", 1) for line in (ROOT / "VERSION").read_text().splitlines())["version"]
NEXT = VERSION.rpartition(".")[0] + "." + str(int(VERSION.rpartition(".")[2]) + 1)


DETECTOR = """#!/usr/bin/env python3
import os, sys
out = sys.argv[sys.argv.index("--out") + 1]
for name, mode in (("bin/jiris-detect", 0o755), ("site/lib.py", 0o644)):
    os.makedirs(os.path.dirname(f"{out}/{name}"), exist_ok=True)
    open(f"{out}/{name}", "w").write(name)
    os.chmod(f"{out}/{name}", mode)
"""


class KeyTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.home = Path(folder.name, "keys")

    def run_it(self):
        return subprocess.run([ROOT / "bin/release-key"], env={"PATH": os.environ["PATH"], "HOME": str(self.home), "JIRIS_HOME": str(self.home)},
                              capture_output=True, text=True, check=True)

    def test_it_makes_two_private_keys_once_and_prints_only_the_public_halves(self):
        first = self.run_it()
        keys = [self.home / "release-key", self.home / "release-key-spare"]
        texts = [key.read_text() for key in keys]
        for key in keys:
            self.assertEqual(key.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.home.stat().st_mode & 0o777, 0o700)
        lines = first.stdout.splitlines()
        self.assertEqual(len(lines), 2)
        for key, line in zip(keys, lines):
            public = key.with_name(key.name + ".pub").read_text().split()[1]
            self.assertEqual(line, f'jiris-release namespaces="jiris-release" ssh-ed25519 {public} {key.name}')
        self.assertNotIn("PRIVATE", first.stdout + first.stderr)
        # The owner moved the spare key into a drawer. A new one must not take its place.
        keys[1].unlink()
        self.assertEqual(self.run_it().stdout, first.stdout)
        self.assertEqual(keys[0].read_text(), texts[0])
        self.assertFalse(keys[1].exists())

    def test_the_boxes_trust_two_different_keys(self):
        lines = [line.split() for line in (ROOT / "stick/root/etc/jiris/release-signers").read_text().splitlines() if not line.startswith("#")]
        self.assertEqual({(who, scope, kind) for who, scope, kind, *_ in lines}, {("jiris-release", 'namespaces="jiris-release"', "ssh-ed25519")})
        self.assertGreaterEqual(len({line[3] for line in lines}), 2)


class ReleaseTest(BuildTest):
    def setUp(self):
        super().setUp()
        self.keys = self.tmp / "keys"
        env = {"PATH": os.environ["PATH"], "HOME": str(self.tmp), "JIRIS_HOME": str(self.keys)}
        signers = subprocess.run([ROOT / "bin/release-key"], env=env, check=True, capture_output=True, text=True).stdout
        (self.stick / "root/etc/jiris/release-signers").write_text(signers)
        check = self.clone / "bin/check"  # this test is one of the checks
        check.write_text('#!/bin/sh\necho "checks run"\n[ ! -e "$CHECK_FAILS" ]\n')
        # The real one downloads 100 MB. This one makes a program and a library.
        (self.clone / "detector/build").write_text(DETECTOR)
        (self.clone / "docs/notes").mkdir(exist_ok=True)
        (self.clone / f"docs/notes/{VERSION}.md").write_text("<!-- from the writer -->\nNew: \"it\" works.\n")
        self.commit_all("two")
        subprocess.run(["git", "clone", "-q", "--bare", self.clone, self.tmp / "origin"], check=True)
        self.git("remote", "add", "origin", str(self.tmp / "origin"))
        self.out = self.clone / ".cache/release" / VERSION
        (self.tmp / "path/gh").write_text('#!/bin/sh\nprintf "%s\\n" "$@" >"$FAKE/gh"\n')
        (self.tmp / "path/gh").chmod(0o755)

    def run_it(self, name, *args, **env):
        # The home folder of this user, because Go keeps its packages there.
        return subprocess.run([self.clone / "bin" / name, *args], capture_output=True, text=True, env={
            **os.environ, "PATH": f"{self.tmp}/path:{os.environ['PATH']}", "FAKE": str(self.tmp), "CHECK_FAILS": "", "JIRIS_GITHUB_SECONDS": "0", **env})

    def publish(self, *args, version=VERSION, key="release-key", **env):
        done = self.run_it("publish", version, "--key", self.keys / key, *args, **env)
        return done.returncode, done.stdout + done.stderr

    def unpack(self, bundle):
        plain = subprocess.run(["zstd", "-dcq", bundle], stdout=subprocess.PIPE, check=True).stdout
        (self.tmp / "plain.tar").write_bytes(plain)
        return tarfile.open(self.tmp / "plain.tar")

    def test_a_bundle_has_only_what_git_knows_and_always_the_same_bytes(self):
        root = self.stick / "root"
        clean = self.tmp / "clean.tar.zst"
        self.assertEqual(self.run_it("bundle", "1.2.3", clean).returncode, 0)
        with self.unpack(clean) as tar:
            manifest = json.load(tar.extractfile("manifest.json"))
            self.assertEqual(manifest, {"version": "1.2.3", "commit": self.git("rev-parse", "HEAD").strip(), "stage": "alpha"})
            names = {entry.name for entry in tar if entry.isfile()}
            tracked = {f"system/{name}" for name in self.git("ls-files", "stick/root").replace("stick/root/", "").split()}
            tracked.add("system/etc/udev/rules.d/60-jiris-detect.rules")
            self.assertEqual({name for name in names if name.startswith("system/")}, tracked)
            self.assertLessEqual({"bin/jirisd", "system/etc/jiris/release-signers"}, names)
            self.assertEqual({name for name in names if name.startswith("detector/")}, {"detector/bin/jiris-detect", "detector/site/lib.py"})
            self.assertEqual({(entry.uid, entry.gid, entry.uname, entry.gname) for entry in tar}, {(0, 0, "", "")})
            self.assertEqual({entry.name: entry.mode for entry in tar if entry.name in ("bin/jirisd", "detector/bin/jiris-detect", "system/usr/local/sbin/jiris-update",
                                                                                        "system/etc/jiris/firewall.nft")},
                             {"bin/jirisd": 0o755, "detector/bin/jiris-detect": 0o755, "system/usr/local/sbin/jiris-update": 0o755, "system/etc/jiris/firewall.nft": 0o644})
            binary = tar.extractfile("bin/jirisd").read()
            self.assertEqual(tar.getmember("bin/jiris").linkname, "jirisd")
        self.assertIn(b"1.2.3", binary)
        for private in (str(Path.home()), str(self.tmp)):
            self.assertNotIn(private.encode(), binary)
        # Another folder, umask and time, and a secret that lies around.
        other = self.tmp / "other"
        subprocess.run(["git", "clone", "-q", self.clone, other], check=True)
        before = os.umask(0o077)
        self.addCleanup(os.umask, before)
        subprocess.run([other / "bin/bundle", "1.2.3", self.tmp / "again.tar.zst"], check=True, capture_output=True)
        self.assertEqual((self.tmp / "again.tar.zst").read_bytes(), clean.read_bytes())
        (root / "etc/jiris/wifi.yaml").write_text("password")
        self.assertIn("changed", self.run_it("bundle", "1.2.3", self.tmp / "dirty.tar.zst").stdout)
        with self.unpack(self.tmp / "dirty.tar.zst") as tar:
            self.assertEqual({entry.name for entry in tar if entry.isfile()}, names)
            self.assertTrue(json.load(tar.extractfile("manifest.json"))["modified"])

    def test_a_bundle_is_never_built_with_an_older_go(self):
        go = self.tmp / "path/go"
        go.write_text(f'#!/bin/sh\n[ "$1" = version ] && echo "jirisd: go1.20.1" || exec {shutil.which("go")} "$@"\n')
        go.chmod(0o755)
        done = self.run_it("bundle", "1.2.3", self.tmp / "old.tar.zst")
        self.assertIn("this is go1.20.1", done.stderr)
        self.assertFalse((self.tmp / "old.tar.zst").exists())

    def test_a_dry_run_does_all_but_the_upload(self):
        code, text = self.publish("--dry-run")
        self.assertEqual(code, 0, text)
        self.assertIn("checks run", text)
        self.assertIn("the updater of the PCs takes this release", text)
        self.assertFalse((self.tmp / "gh").exists())
        self.assertEqual({path.name for path in self.out.iterdir()}, {"release.json", "app.tar.zst", "app.tar.zst.sig"})
        release = json.loads((self.out / "release.json").read_text())
        self.assertEqual((release["version"], release["notes"]), (VERSION, 'New: "it" works.'))

    def test_the_spare_key_works_too_and_another_key_does_not(self):
        self.assertEqual(self.publish("--dry-run", key="release-key-spare")[0], 0)
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", self.keys / "stranger"], check=True)
        code, text = self.publish(key="stranger")
        self.assertNotEqual(code, 0)
        self.assertIn("a PC would refuse this release", text)
        self.assertFalse((self.tmp / "gh").exists())

    def test_the_upload_names_the_commit_and_is_checked(self):
        code, text = self.publish()
        args = (self.tmp / "gh").read_text().splitlines()
        self.assertEqual(args[:3], ["release", "create", f"v{VERSION}"])
        self.assertEqual([Path(name).name for name in args[3:6]], ["release.json", "app.tar.zst", "app.tar.zst.sig"])
        self.assertEqual(args[args.index("--target") + 1], self.git("rev-parse", "HEAD").strip())
        # Nothing is on GitHub, because `gh` is a fake here. So the last check has to fail.
        self.assertNotEqual(code, 0)
        self.assertIn("a PC cannot install it from GitHub", text)

    def test_it_refuses_what_is_not_ready(self):
        def refuse(reason, *args, **env):
            code, text = self.publish("--dry-run", *args, **env)
            self.assertNotEqual(code, 0, reason)
            self.assertIn(reason, text)
            self.assertFalse(self.out.exists())
        refuse("VERSION has another number", version=NEXT)
        refuse("there is no key", key="nothing")
        refuse("a check failed", CHECK_FAILS="/")
        (self.clone / "new").touch()
        refuse("not committed")
        self.commit_all("not pushed")
        refuse("not on origin/main")
        self.git("push", "-q", "origin", "main")
        self.git("tag", f"v{NEXT}")
        refuse(f"{NEXT} is out already")
        self.git("tag", "-d", f"v{NEXT}")
        (self.clone / f"docs/notes/{VERSION}.md").write_text("<!-- copy: placeholder -->\nx\n")
        self.commit_all("notes")
        self.git("push", "-q", "origin", "main")
        self.assertIn("a real release stops here", self.publish("--dry-run")[1].lower())
        code, text = self.publish()
        self.assertNotEqual(code, 0)
        self.assertIn("is a placeholder", text)
        self.assertFalse((self.tmp / "gh").exists())

    def test_it_warns_when_old_pcs_do_not_know_the_key(self):
        signers = self.stick / "root/etc/jiris/release-signers"
        both = signers.read_text()
        old = "0.0.0"
        signers.write_text(both.splitlines()[0] + "\n")
        self.commit_all("the first release knew one key")
        self.git("tag", f"v{old}")
        signers.write_text(both)
        self.commit_all("and now two")
        self.git("push", "-q", "origin", "main")
        self.assertNotIn("WARNING", self.publish("--dry-run")[1])
        self.assertIn(f"WARNING: a PC that still has {old} does not know this key", self.publish("--dry-run", key="release-key-spare")[1])


if __name__ == "__main__":
    unittest.main()
