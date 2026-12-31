"""The updater, with a fake GitHub, a fake recorder and a real signature."""
import hashlib
import http.server
import json
import os
import re
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from datetime import datetime
from importlib.machinery import SourceFileLoader
from importlib.util import module_from_spec, spec_from_loader
from pathlib import Path
from unittest import mock

SCRIPT = Path(__file__).parent.parent / "stick/root/usr/local/sbin/jiris-update"
UNIT = "etc/systemd/system/jirisd.service"


class Box:
    """A PC in a temporary folder. `works` says which versions of the recorder are healthy."""

    def __init__(self, folder):
        self.root, self.web = Path(folder, "pc"), Path(folder, "web")
        self.root.mkdir()
        self.web.mkdir()
        self.works = {"0.1.0", "0.2.0", "0.3.0"}
        self.silent = set()  # versions that do not answer
        box = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                if self.path == "/health":
                    version = box.version()
                    if version in box.silent:
                        return self.send_error(502)
                    body = json.dumps({"version": version, "ok": version in box.works, "problem": "no cameras"}).encode()
                else:
                    file = box.web / self.path.strip("/")
                    if not file.is_file():
                        return self.send_error(404)
                    body = file.read_bytes()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.key = Path(folder, "key")
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", self.key], check=True)
        signers = self.root / "etc/jiris/release-signers"
        signers.parent.mkdir(parents=True)
        signers.write_text("jiris-release " + self.key.with_suffix(".pub").read_text())
        self.url = f"http://127.0.0.1:{self.server.server_port}"

    def close(self):
        self.server.shutdown()
        self.server.server_close()

    def version(self):
        link = self.root / "opt/jiris/current"
        return os.readlink(link).split("/")[-1] if link.is_symlink() else None

    def bundle(self, version, files=None, folder=None):
        top = Path(tempfile.mkdtemp(dir=self.web.parent))
        (top / "bin").mkdir()
        (top / "bin/jirisd").write_text(version)
        (top / "manifest.json").write_text(json.dumps({"version": version, "commit": "c" * 40, "stage": "alpha"}))
        for name, text in (files or {}).items():
            path = top / "system" / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)
        out = Path(folder or top.parent, "app.tar.zst")
        subprocess.run(["tar", "--zstd", "-cf", out, "-C", top, "."], check=True)
        return out

    def release(self, version, files=None, key=None):
        out = self.bundle(version, files, self.web)
        out.with_suffix(".zst.sig").unlink(missing_ok=True)
        subprocess.run(["ssh-keygen", "-q", "-Y", "sign", "-f", key or self.key, "-n", "jiris-release", out],
                       check=True, capture_output=True)
        digest = hashlib.sha256(out.read_bytes()).hexdigest()
        (self.web / "release.json").write_text(json.dumps({"version": version, "sha256": digest, "notes": "n"}))

    def start(self, *args):
        env = {**os.environ, "JIRIS_ROOT": str(self.root), "JIRIS_RELEASES_URL": self.url,
               "JIRIS_HEALTH_URL": self.url + "/health", "JIRIS_HEALTH_SECONDS": "2"}
        return subprocess.Popen(["python3", str(SCRIPT), *args], env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)

    def run(self, *args):
        process = self.start(*args)
        out, errors = process.communicate()
        return subprocess.CompletedProcess(args, process.returncode, out, errors)

    def state(self):
        return json.loads(self.run("status").stdout)

    def file(self, name):
        path = self.root / name
        return path.read_text() if path.exists() else None

    def history(self):
        return [json.loads(line) for line in self.file("var/lib/jiris/history.jsonl").splitlines()]


class UpdateTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.box = Box(folder.name)
        self.addCleanup(self.box.close)
        first = self.box.run("install", str(self.box.bundle("0.1.0", {UNIT: "one\n", "etc/old": "old\n"})))
        self.assertEqual(first.returncode, 0, first.stderr)

    def test_the_stick_installs_the_first_release(self):
        self.assertEqual(self.box.version(), "0.1.0")
        self.assertEqual(self.box.file(UNIT), "one\n")
        self.assertEqual(os.readlink(self.box.root / "usr/local/bin/jiris"), "/opt/jiris/current/bin/jiris")
        self.assertEqual((self.box.root / "var/lib/jiris/update.json").stat().st_mode & 0o777, 0o644)  # the recorder reads it

    def test_first_boot_can_try_again_after_a_power_cut(self):
        bundle = str(self.box.bundle("0.1.0", {UNIT: "one\n", "etc/old": "old\n"}))
        done = self.box.run("install", bundle)
        self.assertEqual((done.returncode, self.box.version()), (0, "0.1.0"), done.stderr)
        # The power went off just after the switch. There is no older release to go back to.
        pending = {"from": None, "to": "0.1.0", "write": [UNIT], "delete": [], "since": 0}
        (self.box.root / "var/lib/jiris/update.json").write_text(json.dumps({"pending": pending}))
        done = self.box.run("install", bundle)
        self.assertEqual((done.returncode, self.box.version(), self.box.file(UNIT)), (0, "0.1.0", "one\n"), done.stderr)
        self.assertEqual(self.box.state().get("bad"), None)

    def test_the_recorder_can_read_a_release_that_root_installed_with_a_private_umask(self):
        self.box.release("0.2.0", {UNIT: "two\n"})
        before = os.umask(0o077)
        self.addCleanup(os.umask, before)
        self.assertEqual(self.box.run("now").returncode, 0)
        for path in (self.box.root / "opt/jiris/releases/0.2.0").rglob("*"):
            self.assertTrue(path.stat().st_mode & 0o004, path)

    def test_an_update_after_a_power_cut_first_cleans_up(self):
        self.box.works.discard("0.2.0")
        self.box.release("0.2.0", {UNIT: "two\n"})
        self.box.run("now")
        (self.box.root / UNIT).write_text("two\n")  # half of the update is here
        saved = self.box.root / "opt/jiris/releases/0.2.0/.before" / UNIT
        self.assertEqual(saved.read_text(), "one\n")
        pending = {"from": "0.1.0", "to": "0.2.0", "write": [UNIT], "delete": [], "since": 0}
        (self.box.root / "var/lib/jiris/update.json").write_text(json.dumps({"pending": pending}))
        self.box.release("0.3.0", {UNIT: "three\n"})
        done = self.box.run("now")
        self.assertEqual((done.returncode, self.box.version(), self.box.file(UNIT)), (0, "0.3.0", "three\n"), done.stderr)
        self.assertNotIn("kept your change", done.stdout)

    def test_an_update_replaces_the_system_files_and_keeps_one_old_release(self):
        for version in ("0.2.0", "0.3.0"):
            self.box.release(version, {UNIT: version, "etc/new": "new\n"})
            done = self.box.run("now")
            self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.box.version(), "0.3.0")
        self.assertEqual((self.box.file(UNIT), self.box.file("etc/new"), self.box.file("etc/old")), ("0.3.0", "new\n", None))
        self.assertEqual(sorted(p.name for p in (self.box.root / "opt/jiris/releases").iterdir()), ["0.2.0", "0.3.0"])
        self.assertEqual([(l["kind"], l["version"], l["from"]) for l in self.box.history()],
                         [("updated", "0.2.0", "0.1.0"), ("updated", "0.3.0", "0.2.0")])

    def test_a_release_that_is_not_healthy_is_undone_and_never_tried_again(self):
        self.box.works.discard("0.2.0")
        self.box.release("0.2.0", {UNIT: "two\n", "etc/new": "new\n"})
        self.assertNotEqual(self.box.run("now").returncode, 0)
        self.assertEqual(self.box.version(), "0.1.0")
        self.assertEqual((self.box.file(UNIT), self.box.file("etc/new"), self.box.file("etc/old")), ("one\n", None, "old\n"))
        self.assertEqual(self.box.state()["bad"], {"0.2.0": "no cameras"})
        self.assertIn("did not work here before", self.box.run("now").stdout)
        self.box.release("0.3.0", {UNIT: "three\n"})
        self.assertEqual(self.box.run("now").returncode, 0)
        self.assertEqual(self.box.version(), "0.3.0")

    def test_a_pc_that_had_a_problem_before_gets_updates_too(self):
        self.box.works.clear()  # the disk of the recordings is broken, for each version
        self.box.release("0.2.0", {UNIT: "two\n"})
        done = self.box.run("now")
        self.assertEqual((done.returncode, self.box.version(), self.box.file(UNIT)), (0, "0.2.0", "two\n"), done.stderr)
        self.assertEqual(self.box.state().get("bad"), None)
        # The next one does not even answer.
        self.box.silent.add("0.3.0")
        self.box.release("0.3.0", {UNIT: "three\n"})
        self.assertNotEqual(self.box.run("now").returncode, 0)
        self.assertEqual((self.box.version(), self.box.file(UNIT)), ("0.2.0", "two\n"))
        self.assertIn("0.3.0", self.box.state()["bad"])

    def test_after_no_answer_at_all_a_new_release_has_to_be_healthy(self):
        self.box.silent.add("0.1.0")
        self.box.works.discard("0.2.0")
        self.box.release("0.2.0", {UNIT: "two\n"})
        self.assertNotEqual(self.box.run("now").returncode, 0)
        self.assertEqual(self.box.version(), "0.1.0")
        self.assertIn("0.2.0", self.box.state()["bad"])

    def test_an_old_bundle_with_a_new_number_does_not_replace_the_release_for_going_back(self):
        self.box.release("0.2.0", {UNIT: "two\n"})
        self.assertEqual(self.box.run("now").returncode, 0)
        kept = self.box.root / "opt/jiris/releases/0.1.0"
        (kept / "kept").write_text("")
        self.box.release("0.1.0", {UNIT: "false\n"})  # signed, but old
        claim = json.loads((self.box.web / "release.json").read_text())
        (self.box.web / "release.json").write_text(json.dumps({**claim, "version": "0.9.0"}))
        done = self.box.run("now")
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("another version", done.stderr)
        self.assertTrue((kept / "kept").exists())
        self.assertEqual(sorted(path.name for path in kept.parent.iterdir()), ["0.1.0", "0.2.0"])
        self.assertEqual(self.box.run("rollback").returncode, 0)
        self.assertEqual((self.box.version(), self.box.file(UNIT)), ("0.1.0", "one\n"))

    def test_the_login_screen_names_the_release_that_runs(self):
        lib = self.box.root / "usr/local/lib/jiris/release"
        lib.parent.mkdir(parents=True)
        lib.write_bytes((SCRIPT.parents[1] / "lib/jiris/release").read_bytes())
        lib.chmod(0o755)
        issue = self.box.root / "etc/issue.d/jiris.issue"
        issue.parent.mkdir(parents=True)
        issue.write_text("  JIris\njiris old\n  jiris: ready: x\n")
        self.box.release("0.2.0")
        self.box.run("now")
        self.assertEqual(issue.read_text(), "  JIris\njiris Alpha Release 0.2.0 (ccccccc)\n  jiris: ready: x\n")
        self.box.works.discard("0.3.0")
        self.box.release("0.3.0")
        self.box.run("now")
        self.assertIn("\njiris Alpha Release 0.2.0 (ccccccc)\n", issue.read_text())

    def test_a_wrong_signature_installs_nothing(self):
        other = self.box.key.with_name("other")
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", other], check=True)
        self.box.release("0.2.0", {UNIT: "bad\n"}, key=other)
        done = self.box.run("now")
        self.assertIn("signature", done.stderr)
        self.assertEqual((self.box.version(), self.box.file(UNIT)), ("0.1.0", "one\n"))
        self.assertIn("signature", self.box.state()["problem"])

    def test_a_changed_download_installs_nothing(self):
        self.box.release("0.2.0")
        with open(self.box.web / "app.tar.zst", "ab") as file:
            file.write(b"x")
        self.assertNotEqual(self.box.run("now").returncode, 0)
        self.assertEqual(self.box.version(), "0.1.0")

    def test_an_older_release_is_not_an_update(self):
        self.box.release("0.0.9")
        self.assertIn("0.1.0 is the newest", self.box.run("now").stdout)
        self.assertEqual(self.box.version(), "0.1.0")

    def test_a_file_that_somebody_edited_stays(self):
        (self.box.root / UNIT).write_text("mine\n")
        self.box.release("0.2.0", {UNIT: "two\n"})
        self.assertIn("kept your change", self.box.run("now").stdout)
        self.assertEqual((self.box.version(), self.box.file(UNIT)), ("0.2.0", "mine\n"))

    def test_the_owner_can_go_back(self):
        self.box.release("0.2.0", {UNIT: "two\n"})
        self.box.run("now")
        self.assertEqual(self.box.run("rollback").returncode, 0)
        self.assertEqual((self.box.version(), self.box.file(UNIT)), ("0.1.0", "one\n"))
        self.assertIn("did not work here before", self.box.run("now").stdout)

    def power_cut(self, switched, works, **more):
        """An update that stopped after the system files, before or after the switch."""
        self.box.release("0.2.0", {UNIT: "two\n"})
        self.box.run("now")
        pending = {"from": "0.1.0", "to": "0.2.0", "write": [UNIT], "delete": ["etc/old"], "since": 0, **more}
        (self.box.root / "var/lib/jiris/update.json").write_text(json.dumps({"pending": pending}))
        if not switched:
            link = self.box.root / "opt/jiris/current"
            link.unlink()
            link.symlink_to("releases/0.1.0")
        if not works:
            self.box.works.discard("0.2.0")
        done = self.box.run("recover")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertNotIn("pending", self.box.state())
        return self.box.version(), self.box.file(UNIT), self.box.file("etc/old")

    def test_a_power_cut_before_the_switch_goes_back(self):
        self.assertEqual(self.power_cut(False, True), ("0.1.0", "one\n", "old\n"))

    def test_a_power_cut_after_the_switch_finishes_the_update(self):
        self.assertEqual(self.power_cut(True, True), ("0.2.0", "two\n", None))

    def test_a_power_cut_after_the_switch_to_a_broken_release_goes_back(self):
        self.assertEqual(self.power_cut(True, False), ("0.1.0", "one\n", "old\n"))

    def test_after_a_power_cut_a_problem_from_before_the_update_counts_too(self):
        self.assertEqual(self.power_cut(True, False, was_sick=True), ("0.2.0", "two\n", None))

    def test_a_power_cut_while_a_sick_pc_waits_for_the_new_release(self):
        self.box.works.clear()
        self.box.silent.add("0.2.0")  # it starts slowly
        self.box.release("0.2.0", {UNIT: "two\n"})
        update = self.box.start("now")
        self.addCleanup(update.kill)
        while self.box.version() != "0.2.0":
            self.assertIsNone(update.poll())
            time.sleep(0.01)
        update.kill()
        update.communicate()
        self.assertIs(self.box.state()["pending"]["was_sick"], True)
        self.box.silent.clear()
        self.assertEqual(self.box.run("recover").returncode, 0)
        self.assertEqual((self.box.version(), self.box.file(UNIT)), ("0.2.0", "two\n"))

    def test_when_a_pc_counts_as_sick(self):
        updater = self.module()
        for answers, sick in (([{"ok": False}, {"ok": True}], False), ([OSError()] * 3, False), ([OSError(), {"ok": False}, OSError()], True)):
            with mock.patch.object(updater, "ask_health", side_effect=answers), mock.patch.object(updater, "pause"):
                self.assertEqual(updater.is_sick(), sick, answers)

    def test_the_settings_are_copied_first(self):
        data = self.box.root / "srv/jiris/data"
        data.mkdir(parents=True)
        subprocess.run(["sqlite3", data / "jiris.db", "create table t (x); insert into t values (7)"], check=True)
        self.box.release("0.2.0")
        self.box.run("now")
        copy = subprocess.run(["sqlite3", data / "backup/before-0.2.0.db", "select x from t"], text=True, capture_output=True)
        self.assertEqual(copy.stdout, "7\n")

    def test_without_a_copy_of_the_settings_there_is_no_update(self):
        data = self.box.root / "srv/jiris/data"
        data.mkdir(parents=True)
        subprocess.run(["sqlite3", data / "jiris.db", "create table t (x)"], check=True)
        (data / "backup").write_text("not a folder")
        self.box.release("0.2.0", {UNIT: "two\n"})
        done = self.box.run("now")
        self.assertIn("nothing was changed", done.stderr)
        self.assertEqual((self.box.version(), self.box.file(UNIT)), ("0.1.0", "one\n"))
        self.assertNotIn("pending", self.box.state())
        (data / "backup").unlink()
        self.assertEqual(self.box.run("now").returncode, 0)

    def test_root_does_not_write_in_the_folder_of_the_recorder(self):
        """copy_database gives its work to the user jiris, and nothing else has to do with DATA."""
        text = SCRIPT.read_text()
        self.assertIn('["setpriv", "--reuid", "jiris", "--regid", "jiris", "--init-groups", "--no-new-privs", *command]', text)
        users = [body.split("(")[0] for body in re.split(r"(?m)^def ", text)[1:] if re.search(r"\bDATA\b", body)]
        self.assertEqual(users, ["read_data", "copy_database_here"])

    def test_a_strange_policy_means_the_usual_one(self):
        module = self.module()
        data = self.box.root / "srv/jiris/data"
        data.mkdir(parents=True)
        module.DATA, file = data, data / "update-policy.json"
        for text, wanted in (('{"mode": "off", "from_hour": 1, "to_hour": 2}', {"mode": "off", "from_hour": 1, "to_hour": 2}),
                             ('{"mode": 5, "from_hour": "3", "to_hour": 99}', {}), ('{"mode": ["off"], "from_hour": true, "to_hour": 2.5}', {}),
                             ("[]", {}), ("x", {}), ("", {}), ("[" * 9000, {}), ('{"mode": "off"}' + " " * 20000 + "x", {"mode": "off"})):
            file.write_text(text)
            self.assertEqual(module.policy(), wanted, text[:50])
        file.unlink()
        self.assertEqual(module.policy(), {})
        secret = data / "secret"
        secret.write_text('{"mode": "off"}')
        file.symlink_to(secret)
        self.assertEqual(module.policy(), {})
        file.unlink()
        os.mkfifo(file)
        self.assertEqual(module.policy(), {})  # does not hang

    def test_new_units_are_enabled_and_an_undo_disables_them(self):
        lists = "usr/local/lib/jiris/units"
        log = self.box.root / "systemctl"
        hook = self.box.root / "hook"
        hook.write_text(f'#!/bin/sh\necho "$@" >>{log}\n')
        hook.chmod(0o755)
        mock.patch.dict(os.environ, {"JIRIS_SYSTEMCTL": str(hook)}).start()
        self.addCleanup(mock.patch.stopall)

        def calls(command="now"):
            log.write_text("")
            self.box.run(command)
            return [line for line in log.read_text().splitlines() if "able" in line or "detect" in line]
        self.box.release("0.2.0", {lists: "jirisd.service\nold.service\n"})
        self.assertEqual(calls(), ["enable --now --no-block jirisd.service old.service"])
        self.box.works.discard("0.3.0")
        self.box.release("0.3.0", {lists: "jirisd.service\njiris-detect.service\n"})
        self.assertEqual(calls(), ["disable --now old.service", "enable --now --no-block jiris-detect.service",
                                   "try-restart --no-block jiris-detect.service", "disable --now jiris-detect.service",
                                   "enable --now --no-block old.service"])
        self.box.works |= {"0.4.0", "0.5.0"}
        self.box.release("0.4.0", {lists: "jirisd.service\njiris-detect.service\n"})
        calls()
        self.box.release("0.5.0", {lists: "jirisd.service\njiris-detect.service\n"})
        self.assertEqual(calls(), ["try-restart --no-block jiris-detect.service"])  # not enabled again
        self.assertIn("restart jirisd.service\ntry-restart --no-block jiris-tunnel.service\n", log.read_text())
        self.assertIn("start --no-block jiris-packages.service", log.read_text())
        self.assertEqual(calls("rollback"), ["try-restart --no-block jiris-detect.service"])

    def module(self):
        self.addCleanup(setattr, sys, "dont_write_bytecode", sys.dont_write_bytecode)
        sys.dont_write_bytecode = True  # a stick gets all files of this folder
        loader = SourceFileLoader("jiris_update", str(SCRIPT))
        module = module_from_spec(spec_from_loader("jiris_update", loader))
        loader.exec_module(module)
        return module

    def test_the_owner_picks_when_updates_install(self):
        module = self.module()
        at = lambda hour, **policy: module.allowed_now(policy, datetime(2027, 1, 1, hour))
        self.assertEqual([at(2), at(3), at(4), at(5)], [False, True, True, False])
        self.assertEqual([at(23, from_hour=22, to_hour=2), at(1, from_hour=22, to_hour=2), at(12, from_hour=22, to_hour=2)],
                         [True, True, False])
        self.assertEqual([at(3, mode="notify"), at(3, mode="off")], [False, False])


if __name__ == "__main__":
    unittest.main()
