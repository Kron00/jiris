"""The version and commit on a stick, on a box and in a release.
Run: python3 -m unittest discover tests"""

import json
import re
import runpy
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

from fake_build import ROOT, BuildTest

VERSION = dict(line.split("=", 1) for line in (ROOT / "VERSION").read_text().splitlines())
release = runpy.run_path(str(ROOT / "stick/root/usr/local/lib/jiris/release"))


class StampTests(BuildTest):
    def stamp(self, **env):
        for old in self.cache.glob("*.iso"):
            old.unlink()
        result = self.build(BASE_ISO="unused", **env)
        line = json.loads(self.stage("jiris/history.jsonl").read_text())
        self.assertEqual((line["kind"], line["version"], line["commit"]), ("install", VERSION["version"], self.commit))
        (iso,) = self.cache.glob("*.iso")
        return line, iso.name, result.stdout

    def test_a_clone_names_its_commit(self):
        old = self.cache / "jiris-0.0.0-1234567.pairing-link"
        old.touch()
        (self.cache / "jiris-0.0.0-1234567.iso.part").touch()
        line, iso, out = self.stamp()
        self.assertFalse(old.exists())
        self.assertFalse(line["modified"])
        self.assertEqual(iso, f"jiris-{VERSION['version']}-{VERSION['stage']}-{self.commit[:7]}.iso")
        name = f"{VERSION['stage'].capitalize()} Release {VERSION['version']}"
        self.assertIn(f"{name} ({self.commit[:7]})", out)
        self.assertEqual(line["build"], self.stage("jiris/build-id").read_text().strip())
        menu = re.findall('^menuentry "(.*)"', self.stage("grub.cfg").read_text(), re.M)
        self.assertEqual(menu[0], f"Install JIris on an empty disk ({name}, {self.commit[:7]})")
        self.assertTrue(all(len(entry) < 78 for entry in menu), menu)

    def test_uncommitted_changes_keep_the_commit_and_say_so(self):
        (self.clone / "docs/new.md").write_text("not on the stick")
        self.assertFalse(self.stamp()[0]["modified"])
        (self.clone / "stick/root/etc/new").touch()
        line, iso, out = self.stamp()
        self.assertTrue(line["modified"])
        self.assertTrue(iso.endswith("-modified.iso"), iso)
        self.assertIn("stick/root/etc/new", out)

    def test_no_commit_stops_the_build(self):
        shutil.rmtree(self.clone / ".git")
        for parent in (None, "a repo around it, such as dotfiles"):
            with self.subTest(parent=parent):
                if parent:
                    subprocess.run(["git", "init", "-q", self.tmp], check=True)
                result = self.run_build(BASE_ISO="unused")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("cannot find the Git commit", result.stderr)

class TextTests(unittest.TestCase):
    def test_the_last_whole_line_counts(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp, "history.jsonl")
            line = {"version": "0.0.1", "stage": "alpha", "commit": "a" * 40, "modified": False}
            for add, text in (
                (json.dumps(line), "Alpha Release 0.0.1 (aaaaaaa)"),
                (json.dumps({**line, "modified": True}), "Alpha Release 0.0.1 (aaaaaaa + local changes)"),
                (json.dumps({**line, "version": None, "commit": None}), "unknown version, from before 0.0.1"),
                (json.dumps({**line, "target": {"version": "0.0.2"}}), "Alpha Release 0.0.1 (aaaaaaa)"),
                (json.dumps({**line, "version": "0.1.0", "stage": "", "commit": "b" * 40}), "Release 0.1.0 (bbbbbbb)"),
                ('{"time":"2026-', "Release 0.1.0 (bbbbbbb)"),
            ):
                with path.open("a") as file:
                    file.write(add + "\n")
                self.assertEqual(release["text"](release["last_line"](path)), text)


if __name__ == "__main__":
    unittest.main()
