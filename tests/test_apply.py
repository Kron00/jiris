"""jiris-apply in a folder of its own, with a stand-in for systemctl."""
import json
import os
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

SCRIPT = Path(__file__).parent.parent / "stick/root/usr/local/sbin/jiris-apply"
TOKEN = "eyJ" + "a" * 60


class Apply(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        self.data = self.root / "srv/jiris/data"
        self.data.mkdir(parents=True)
        (self.root / "etc").mkdir()
        zones = self.root / "usr/share/zoneinfo/America"
        zones.mkdir(parents=True)
        (zones / "Chicago").write_text("x")
        self.log = self.root / "log"
        self.hook = self.root / "hook"
        self.hook.write_text(f'#!/bin/sh\necho "$@" >>{self.log}\n')
        self.hook.chmod(0o755)

    def apply(self, wanted):
        self.log.write_text("")
        if wanted is not None:
            (self.data / "system.json").write_text(json.dumps(wanted))
        subprocess.run([SCRIPT, "--once"], check=True, timeout=20, env={**os.environ, "JIRIS_ROOT": str(self.root), "JIRIS_RUN": str(self.hook)})
        return self.log.read_text().splitlines()

    def test_tunnel_on_change_and_off(self):
        token = self.root / "etc/jiris/tunnel-token"
        on = {"tunnel": {"enabled": True, "token": TOKEN}}
        self.assertEqual(self.apply(on), ["systemctl enable jiris-tunnel.service", "systemctl restart jiris-tunnel.service"])
        self.assertEqual((token.read_text(), token.stat().st_mode & 0o777), (TOKEN, 0o600))
        self.assertEqual(self.apply(on), [])
        self.assertEqual(self.apply({"tunnel": {"enabled": False, "token": TOKEN}}), ["systemctl disable --now jiris-tunnel.service"])
        self.assertFalse(token.exists())
        self.assertEqual(self.apply({"tunnel": {"enabled": False, "token": ""}}), [])

    def test_strange_input_does_nothing(self):
        for wanted in [{"tunnel": {"enabled": True, "token": "x\n--config=/etc/shadow" + "a" * 50}}, {"tunnel": {"enabled": "yes", "token": TOKEN}},
                       {"tunnel": 5, "timezone": 7}, {"timezone": "../../etc/passwd"}, {"timezone": "Mars/Base"}, []]:
            self.assertEqual(self.apply(wanted), [], wanted)

    def test_timezone(self):
        self.assertEqual(self.apply({"timezone": "America/Chicago"}), ["timedatectl set-timezone America/Chicago"])

    def test_a_link_to_another_file_is_not_read(self):
        secret = self.root / "secret"
        secret.write_text(json.dumps({"timezone": "America/Chicago"}))
        (self.data / "system.json").symlink_to(secret)
        self.assertEqual(self.apply(None), [])

    def test_update_request(self):
        request = self.data / "update-request"
        for text, starts in [("now", True), ("rollback\n", True), ("now; reboot", False)]:
            request.write_text(text)
            log = self.apply(None)
            self.assertEqual(len(log), int(starts), text)
            self.assertFalse(request.exists())

    def test_whatever_is_in_the_place_of_a_request_goes_away(self):
        request = self.data / "update-request"
        request.write_text("")
        self.assertEqual(self.apply(None), [])
        self.assertFalse(request.exists())
        request.symlink_to(self.root / "secret")
        self.assertEqual(self.apply(None), [])
        self.assertFalse(request.is_symlink())
        request.mkdir()  # only this one stays, and does nothing
        self.assertEqual(self.apply(None), [])

    def test_nothing_in_the_folder_can_stop_it(self):
        for name in ("system.json", "update-request"):
            os.mkfifo(self.data / name)
        self.assertEqual(self.apply(None), [])  # does not hang
        (self.data / "system.json").unlink()
        (self.data / "system.json").write_text("[" * 9000)
        self.assertEqual(self.apply(None), [])

    def test_it_sees_each_change(self):
        self.log.write_text("")
        env = {**os.environ, "JIRIS_ROOT": str(self.root), "JIRIS_RUN": str(self.hook)}
        token = self.root / "etc/jiris/tunnel-token"
        with subprocess.Popen([SCRIPT], env=env) as script:
            for enabled in (True, False, True):
                new = self.data / "system.json.new"
                new.write_text(json.dumps({"tunnel": {"enabled": enabled, "token": TOKEN}}))
                new.rename(self.data / "system.json")
                end = time.monotonic() + 5
                while token.exists() != enabled and time.monotonic() < end:
                    time.sleep(0.01)
                self.assertEqual(token.exists(), enabled)
            script.terminate()


if __name__ == "__main__":
    unittest.main()
