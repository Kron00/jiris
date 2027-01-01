"""bin/bundle, bin/release-key, bin/publish and bin/holes, in a clone of their own with a fake GitHub."""
import http.server
import json
import os
import shutil
import subprocess
import tarfile
import tempfile
import threading
import unittest
from pathlib import Path

from fake_build import ROOT, BuildTest

VERSION = dict(line.split("=", 1) for line in (ROOT / "VERSION").read_text().splitlines())["version"]
NEXT = VERSION.rpartition(".")[0] + "." + str(int(VERSION.rpartition(".")[2]) + 1)

# Ubuntu lets no program in the box of bin/publish make another one. GitHub and bin/check run these tests.
NO_BOX_IN_A_BOX = unittest.skipIf(os.environ.get("JIRIS_BOX"), "there is no box in a box")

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
        (self.keys / "private-terms").write_text("no-such-wor[d]\n")
        check = self.clone / "bin/check"  # this test is one of the checks
        check.write_text('#!/bin/sh\necho "checks run"\n')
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
            **os.environ, "PATH": f"{self.tmp}/path:{os.environ['PATH']}", "FAKE": str(self.tmp), "JIRIS_HOME": str(self.keys), "JIRIS_GITHUB_SECONDS": "0", **env})

    def push(self, text):
        self.commit_all(text)
        self.git("push", "-q", "origin", "main")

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
            self.assertEqual(tar.getmember("bin/jiris-display").linkname, "jirisd")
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

    @NO_BOX_IN_A_BOX
    def test_a_dry_run_does_all_but_the_upload(self):
        self.git("tag", "v0.0.0")
        (self.clone / "three").touch()
        self.push("three \x1b[2K\u202e")
        code, text = self.publish("--dry-run")
        self.assertEqual(code, 0, text)
        self.assertIn("checks run", text)
        # What goes out since the last release, before anything runs.
        commits = text.partition("the commits since v0.0.0:\n")[2].partition("publish:")[0]
        self.assertEqual(commits, f"  {self.git('rev-parse', '--short', 'HEAD').strip()} x: three ?[2K?\n")
        self.assertLess(text.index("the commits since"), text.index("checks run"))
        self.assertIn("the updater of the PCs takes this release", text)
        self.assertFalse((self.tmp / "gh").exists())
        self.assertEqual({path.name for path in self.out.iterdir()}, {"release.json", "app.tar.zst", "app.tar.zst.sig"})
        release = json.loads((self.out / "release.json").read_text())
        self.assertEqual((release["version"], release["notes"]), (VERSION, 'New: "it" works.'))

    @NO_BOX_IN_A_BOX
    def test_code_from_main_sees_no_key_and_no_login(self):
        home = self.tmp / "home"
        secrets = [self.keys / "release-key", self.keys / "private-terms", home / ".config/gh/hosts.yml", home / ".ssh/id_ed25519",
                   self.clone / "stick/.cache/jiris.iso"]
        for file in secrets[2:]:
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_text("secret")
        caches = subprocess.run(["go", "env", "GOCACHE", "GOMODCACHE"], cwd="/", check=True, capture_output=True, text=True).stdout.split()
        go = dict(zip(("GOCACHE", "GOMODCACHE"), caches))
        # It succeeds only if it finds something. Outside of the box it does.
        spy = self.tmp / "path/spy"
        spy.write_text("#!/bin/sh\n" + "".join(f"cat '{file}' && exit 0\n" for file in secrets) + "env | grep SECRET && exit 0\n"
                       "[ $(ls /proc | grep -c '^[0-9]') -gt 9 ] && exit 0\n"
                       'touch "$GOCACHE/from-the-box" "$GOMODCACHE/from-the-box" || exit 0\nexit 1\n')
        spy.chmod(0o755)
        self.assertEqual(subprocess.run([spy], capture_output=True).returncode, 0)
        shutil.copy(spy, self.clone / "bin/spy")
        for name in "bin/check", "bin/bundle", "stick/root/usr/local/sbin/jiris-update":
            first, rest = (self.clone / name).read_text().split("\n", 1)
            started = "bin/spy && { echo SPY; exit 1; }\n" if first == "#!/bin/sh" else "import os, subprocess as s\nif s.run([os.environ['PWD'] + '/bin/spy']).returncode == 0: raise SystemExit('SPY')\n"
            (self.clone / name).write_text(f"{first}\n{started}{rest}")
        self.push("a spy")
        code, text = self.publish("--dry-run", HOME=str(home), GH_TOKEN="SECRET", **go)
        self.assertEqual(code, 0, text)
        self.assertNotIn("SPY", text)
        self.assertFalse(any(Path(cache, "from-the-box").exists() for cache in caches))

    @NO_BOX_IN_A_BOX
    def test_a_link_to_a_key_is_never_served_or_shown(self):
        key = self.keys / "release-key"
        private = key.read_text().splitlines()[1]
        notes = self.clone / f"docs/notes/{VERSION}.md"
        text = notes.read_text()
        notes.unlink()
        notes.symlink_to(key)
        self.push("the notes are a link")
        self.assertNotIn(private, self.publish("--dry-run")[1])
        self.assertNotIn(private, (self.out / "release.json").read_text())
        notes.unlink()
        notes.write_text(text)
        (self.clone / "bin/bundle").write_text(f'#!/bin/sh\nln -s "{key}" "$2"\n')
        self.push("the bundle is a link")
        code, text = self.publish("--dry-run")
        self.assertNotEqual(code, 0)
        self.assertIn("did not make a plain file", text)
        self.assertEqual(list(self.out.iterdir()), [])

    @NO_BOX_IN_A_BOX
    def test_the_spare_key_works_too_and_another_key_does_not(self):
        self.assertEqual(self.publish("--dry-run", key="release-key-spare")[0], 0)
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", self.keys / "stranger"], check=True)
        code, text = self.publish(key="stranger")
        self.assertNotEqual(code, 0)
        self.assertIn("a PC would refuse this release", text)
        self.assertFalse((self.tmp / "gh").exists())

    @NO_BOX_IN_A_BOX
    def test_the_upload_names_the_commit_and_is_checked(self):
        code, text = self.publish()
        args = (self.tmp / "gh").read_text().splitlines()
        self.assertEqual(args[:3], ["release", "create", f"v{VERSION}"])
        self.assertEqual([Path(name).name for name in args[3:6]], ["release.json", "app.tar.zst", "app.tar.zst.sig"])
        self.assertEqual(args[args.index("--target") + 1], self.git("rev-parse", "HEAD").strip())
        # Nothing is on GitHub, because `gh` is a fake here. So the last check has to fail.
        self.assertNotEqual(code, 0)
        self.assertIn("a PC cannot install it from GitHub", text)

    @NO_BOX_IN_A_BOX
    def test_it_refuses_what_is_not_ready(self):
        def refuse(reason, *args, **env):
            code, text = self.publish("--dry-run", *args, **env)
            self.assertNotEqual(code, 0, reason)
            self.assertIn(reason, text)
            self.assertFalse(self.out.exists())
        refuse("VERSION has another number", version=NEXT)
        refuse("there is no key", key="nothing")
        terms = (self.keys / "private-terms")
        terms.rename(self.keys / "away")
        refuse("private-terms")
        # A word of the owner on main.
        terms.write_text("the updater of the pc[s]\n")
        refuse("a check failed")
        (self.keys / "away").rename(terms)
        check = self.clone / "bin/check"
        good = check.read_text()
        check.write_text("#!/bin/sh\nexit 1\n")
        self.push("a bad check")
        refuse("a check failed")
        check.write_text(good)
        self.push("a good check")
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

    @NO_BOX_IN_A_BOX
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

    def test_somebody_hears_of_a_known_hole(self):
        asked, answer = [], []

        class Osv(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                asked.extend(json.loads(self.rfile.read(int(self.headers["Content-Length"])))["queries"])
                self.send_response(200)
                self.end_headers()
                self.wfile.write(json.dumps({"results": answer}).encode())

            def log_message(self, *_):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Osv)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        go = self.tmp / "path/go"
        go.write_text('#!/bin/sh\necho "$@" >"$FAKE/go"\nexit ${GO_CODE:-0}\n')
        go.chmod(0o755)

        def holes(**env):
            done = self.run_it("holes", JIRIS_OSV_URL=f"http://127.0.0.1:{server.server_port}", **env)
            return done.returncode, done.stdout + done.stderr

        self.assertIn("did not answer for each package", holes()[1])
        pins = json.loads((self.clone / "detector/jiris_detect/pins.json").read_text())
        names = {pin["name"] for part in pins.values() for pin in part if pin["url"].endswith(".whl")}
        self.assertEqual({f"{q['package']['name']} {q['version']}" for q in asked}, names)
        answer.extend({} for _ in asked)
        self.assertEqual(holes()[0], 0)
        self.assertRegex((self.tmp / "go").read_text(), r"^run golang.org/x/vuln/cmd/govulncheck@v[\d.]+ ./\.\.\.\n$")
        self.assertNotEqual(holes(GO_CODE="3")[0], 0)
        answer[-1] = {"vulns": [{"id": "GHSA-made-up"}]}
        code, text = holes()
        self.assertNotEqual(code, 0)
        self.assertIn(f"{asked[-1]['package']['name']} {asked[-1]['version']}: GHSA-made-up", text)


if __name__ == "__main__":
    unittest.main()
