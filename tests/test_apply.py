"""jiris-apply in a folder of its own, with a stand-in for systemctl."""
import fcntl
import json
import os
import subprocess
import tempfile
import time
import unittest
from datetime import datetime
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

    def test_display_mode_updates_ready_issue_hint(self):
        issue = self.root / "etc/issue.d/jiris.issue"
        issue.parent.mkdir(parents=True)
        base = (
            "  You can unplug the monitor and keyboard.\n"
            "  Open JIris on your iPhone to watch your cameras and change settings.\n\n"
            "  jiris: ready: ssh user@box\n"
        )
        hint = "  Cameras return automatically after 5 minutes idle, or press Ctrl+Alt+F8.\n"
        issue.write_text(base)
        self.assertEqual(self.apply({"display": {"mode": "off"}}), [])
        self.assertEqual(issue.read_text(), base)
        self.assertEqual(self.apply({"display": {"mode": "wake"}}), ["agetty --reload"])
        self.assertIn(hint, issue.read_text())
        self.assertEqual(self.apply({"display": {"mode": "always"}}), [])
        self.assertEqual(self.apply({"display": {"mode": "off"}}), ["agetty --reload"])
        self.assertEqual(issue.read_text(), base)
        self.assertEqual(self.apply({"display": {"mode": "bogus"}}), [])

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

    def restarts(self, **changes):
        policy = {"mode": "off", "restart": "automatic", "from_hour": 0, "to_hour": 0, **changes}  # all day
        (self.data / "update-policy.json").write_text(json.dumps(policy))
        return self.apply(None)

    def test_a_restart_for_a_new_kernel(self):
        for folder in ("run", "var/lib/jiris", "var/lib/dpkg"):
            (self.root / folder).mkdir(parents=True)
        self.assertEqual(self.restarts(), [])  # nobody needs one
        (self.root / "run/reboot-required").touch()
        hour = datetime.now().hour
        for change in ({"restart": "off"}, {"restart": None}, {"restart": ["automatic"]}, {"to_hour": "5"}, {"from_hour": None},
                       {"from_hour": (hour + 2) % 24, "to_hour": (hour + 3) % 24}):
            self.assertEqual(self.restarts(**change), [], change)
        (self.data / "update-policy.json").write_text("[]")
        self.assertEqual(self.apply(None), [])
        for name in ("run/jiris-update.lock", "var/lib/dpkg/lock-frontend", "var/lib/dpkg/lock"):
            with self.subTest(lock=name), open(self.root / name, "w") as lock:
                (fcntl.flock if "jiris" in name else fcntl.lockf)(lock, fcntl.LOCK_EX)
                self.assertEqual(self.restarts(), [])  # an update runs
        self.assertEqual(self.restarts(from_hour=hour, to_hour=(hour + 2) % 24), ["systemctl reboot"])
        self.assertEqual(self.restarts(), [])  # still needed, but not again
        last = self.root / "var/lib/jiris/restarted"
        for days, log in ((6.9, []), (-6.9, []), (7.1, ["systemctl reboot"])):
            os.utime(last, (time.time() - days * 86400,) * 2)
            self.assertEqual(self.restarts(), log, days)

    def test_no_update_can_start_after_a_restart_began(self):
        for folder in ("run", "var/lib/jiris", "var/lib/dpkg"):
            (self.root / folder).mkdir(parents=True)
        (self.root / "run/reboot-required").touch()
        (self.data / "update-policy.json").write_text(json.dumps({"restart": "automatic", "from_hour": 0, "to_hour": 0}))
        self.log.write_text("")
        with subprocess.Popen([SCRIPT], env={**os.environ, "JIRIS_ROOT": str(self.root), "JIRIS_RUN": str(self.hook)}, stdout=subprocess.DEVNULL) as script:
            end = time.monotonic() + 5
            while not self.log.read_text() and time.monotonic() < end:
                time.sleep(0.01)
            time.sleep(0.2)
            free = subprocess.run(["flock", "-n", self.root / "run/jiris-update.lock", "true"], check=False).returncode == 0
            script.terminate()
        self.assertFalse(free)
        self.assertEqual(self.log.read_text(), "systemctl reboot\n")

    def test_nothing_in_the_folder_can_stop_it(self):
        (self.root / "run").mkdir()
        (self.root / "run/reboot-required").touch()
        for name in ("system.json", "update-request", "update-policy.json"):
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
