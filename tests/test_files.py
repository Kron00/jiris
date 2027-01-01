"""Syntax checks for the files that only a real install would load.
Run: python3 -m unittest discover tests"""

import ipaddress
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

STICK = Path(__file__).resolve().parents[1] / "stick"
ROOT = STICK / "root"

try:
    import yaml
except ImportError:
    yaml = None


class FileTests(unittest.TestCase):
    @unittest.skipUnless(yaml, "needs PyYAML")
    def test_yaml_parses_and_every_placeholder_is_filled_in(self):
        text = (STICK / "autoinstall.yaml").read_text()
        filled = set(re.findall(r'"(@[A-Z_]+@)"', (STICK / "build.sh").read_text()))
        filled |= set(re.findall(r"@[A-Z_]+@", (STICK / "early.sh").read_text()))
        self.assertLessEqual(set(re.findall(r"@[A-Z_]+@", text)), filled)
        config = yaml.safe_load(re.sub(r"@[A-Z_]+@", "x", text))
        self.assertEqual(config["version"], 1)
        yaml.safe_load((ROOT / "etc/cloud/cloud.cfg.d/99-jiris.cfg").read_text())

    @unittest.skipUnless(shutil.which("systemd-analyze"), "needs systemd")
    def test_systemd_accepts_the_units(self):
        for scope in ("system", "user"):
            with self.subTest(scope=scope), tempfile.TemporaryDirectory() as tmp:
                # /bin/true stands in for programs that only a box has.
                for unit in (ROOT / "etc/systemd" / scope).glob("*.*"):
                    if unit.is_file():
                        Path(tmp, unit.name).write_text(re.sub(
                            r"^(Exec\w+=-?)/(opt/jiris/current/bin|opt/jiris/current/detector/bin|usr/(local/s?bin|local/lib/jiris|s?bin))/\S+", r"\1/bin/true", unit.read_text(), flags=re.M))
                units = sorted(map(str, Path(tmp).iterdir()))
                result = subprocess.run(["systemd-analyze", f"--{scope}", "verify", "--man=no", *units],
                                        capture_output=True, text=True)
                ours = [line for line in result.stderr.splitlines() if tmp in line or
                        any(line.startswith(Path(u).name + ":") for u in units)]
                self.assertEqual(ours, [])

    def test_only_a_vm_turns_off_with_the_power_key(self):
        """A host stops a VM with this key (#96). On a PC, a short press must do nothing."""
        name, folder = "jiris-vm-power-key.service", "/run/systemd/logind.conf.d"
        unit = (ROOT / "etc/systemd/system" / name).read_text()
        self.assertRegex(unit, r"(?m)^ConditionVirtualization=vm$")
        self.assertRegex(unit, r"(?m)^Before=systemd-logind\.service$")
        self.assertRegex((STICK / "late.sh").read_text(), rf"systemctl enable (?:[^\n]*\\\n)*[^\n]*{re.escape(name)}")
        [script] = re.findall(r"^ExecStart=/bin/sh -c '(.*)'$", unit, flags=re.M)
        self.assertIn(folder, script)
        with tempfile.TemporaryDirectory() as tmp:
            subprocess.run(["sh", "-c", script.replace(folder, f"{tmp}/run")], check=True)
            [vm] = Path(tmp, "run").iterdir()
            self.assertEqual(vm.read_text(), "[Login]\nHandlePowerKey=poweroff\n")
        [base] = (ROOT / "etc/systemd/logind.conf.d").iterdir()
        [condition] = re.findall(r"^ExecCondition=/bin/sh -c '(.*)'$", unit, flags=re.M)
        for more, runs in (("", True), ("HandlePowerKey=reboot\n", False), (" HandlePowerKey\t= reboot\n", False),
                           ("#HandlePowerKey=reboot\n", True)):
            shell = condition.replace("systemd-analyze cat-config systemd/logind.conf", "cat")
            done = subprocess.run(["sh", "-c", shell], input=base.read_text() + more, text=True)
            self.assertEqual(done.returncode == 0, runs, more)  # a changed value stays
        self.assertLess(base.name, vm.name)  # logind sorts by name, in /etc and /run together. The last one wins.

    def test_the_login_screen_leaves_the_file_of_ubuntu_alone(self):
        """/etc/issue is a config file of base-files. When we change it, its next version stops apt with a question."""
        ours = [path for path in [STICK / "late.sh", *ROOT.rglob("*")] if path.is_file() and
                re.search(r"[>|] */etc/issue(?!\.d/)|sed -i.* /etc/issue(?!\.d/)", path.read_text(errors="ignore"))]
        self.assertEqual(ours, [])

    def test_programs_are_executable_in_git(self):
        """late.sh sets the modes at the install, but an update takes them from Git."""
        for folder in ("usr/local/sbin", "etc/networkd-dispatcher/routable.d", "etc/update-motd.d"):
            for path in (ROOT / folder).iterdir():
                self.assertTrue(path.stat().st_mode & 0o100, path)

    @unittest.skipUnless(shutil.which("systemd-tmpfiles"), "needs systemd")
    def test_ssh_from_ghostty_and_kitty_finds_the_terminal(self):
        with tempfile.TemporaryDirectory() as tmp:
            subprocess.run(["systemd-tmpfiles", f"--root={tmp}", "--create", ROOT / "etc/tmpfiles.d/jiris-terminals.conf"], check=True)
            links = {path.name: str(path.readlink()) for path in Path(tmp, "usr/share/terminfo/x").iterdir()}
        self.assertEqual(links, {"xterm-ghostty": "/usr/share/terminfo/g/ghostty", "xterm-kitty": "/usr/share/terminfo/k/kitty"})

    @unittest.skipUnless(shutil.which("apt-get"), "needs apt")
    def test_apt_get_waits_for_another_install(self):
        import fcntl
        import os
        import select
        import time

        with tempfile.TemporaryDirectory() as tmp:
            # A private package database with one installed package. Nothing to download or install.
            for folder in ("var/lib/dpkg/updates", "var/lib/apt/lists/partial", "var/cache/apt/archives/partial"):
                Path(tmp, folder).mkdir(parents=True)
            dpkg = Path(tmp, "var/lib/dpkg")
            (dpkg / "status").write_text("Package: jiris-test\nStatus: install ok installed\n"
                                         "Architecture: all\nVersion: 1\n\n")
            conf = Path(tmp, "apt.conf")
            conf.write_text(f'Dir "{tmp}";\nDir::Etc::parts "{ROOT}/etc/apt/apt.conf.d";\n'
                            f'Dir::State::status "{dpkg}/status";\nDir::Bin::dpkg "/bin/false";\n')
            with (dpkg / "lock-frontend").open("w") as lock:
                fcntl.lockf(lock, fcntl.LOCK_EX)
                proc = subprocess.Popen(
                    ["apt-get", "install", "-y", "jiris-test"], stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                    env={"PATH": "/usr/bin:/bin", "LC_ALL": "C", "APT_CONFIG": str(conf)})
                self.addCleanup(proc.communicate)
                self.addCleanup(proc.kill)
                # apt-get prints the lock path on stdout while waiting, without a newline.
                deadline = time.monotonic() + 5
                progress = b""
                while os.fsencode(lock.name) not in progress:
                    remaining = deadline - time.monotonic()
                    if remaining <= 0 or not select.select([proc.stdout], [], [], remaining)[0]:
                        self.fail("apt-get did not report waiting for the lock within 5 seconds")
                    chunk = proc.stdout.read1(4096)
                    self.assertTrue(chunk, "apt-get exited without reporting a lock wait")
                    progress += chunk
                self.assertIn(b"Waiting for cache lock:", progress)
            _, error = proc.communicate(timeout=10)
            self.assertEqual(proc.returncode, 0, error)
    @unittest.skipUnless(shutil.which("udevadm"), "needs udev")
    def test_udev_accepts_the_rules(self):
        done = subprocess.run(["udevadm", "verify", "--no-style", *(STICK.parent / "detector/udev").iterdir()], capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)

    def test_the_detector_may_use_a_coral(self):
        rules = (STICK.parent / "detector/udev/60-jiris-detect.rules").read_text()
        for device in ('ATTR{idVendor}=="1a6e", ATTR{idProduct}=="089a"', 'ATTR{idVendor}=="18d1", ATTR{idProduct}=="9302"', 'SUBSYSTEM=="apex"'):
            self.assertRegex(rules, rf'(?m)^[^#]*{re.escape(device)}, MODE="0660", GROUP="plugdev"$')
        unit = (ROOT / "etc/systemd/system/jiris-detect.service").read_text()
        self.assertRegex(unit, r"(?m)^SupplementaryGroups=.*\bplugdev\b")
        self.assertNotRegex(unit, r"(?m)^(PrivateDevices|PrivateUsers)=")

    @unittest.skipUnless(shutil.which("gpg"), "needs gpg")
    def test_cloudflared_has_only_the_key_that_we_checked(self):
        text = (ROOT / "usr/local/share/jiris/cloudflared.sources").read_text()
        key = re.sub(r"(?m)^ \.?", "", text.split("Signed-By:\n", 1)[1])
        with tempfile.TemporaryDirectory() as tmp:
            done = subprocess.run(["gpg", "--homedir", tmp, "--show-keys", "--with-colons"], input=key, text=True, capture_output=True)
        lines = [line.split(":") for line in done.stdout.splitlines()]
        self.assertEqual([line[0] for line in lines].count("pub"), 1, done.stderr)
        self.assertEqual(next(line[9] for line in lines if line[0] == "fpr"), "CC94B39C77AE7342A68B89628A682D308D4E5E73")
        self.assertIn("CC94 B39C 77AE 7342 A68B 8962 8A68 2D30 8D4E 5E73", text)

    def test_nothing_turns_the_tunnel_on_by_itself(self):
        """Nothing is reachable from the internet until the owner says yes. Only jiris-apply enables it."""
        for path in [STICK / "late.sh", *(ROOT / "usr/local/sbin").iterdir()]:
            if path.is_file() and path.name != "jiris-apply":
                # try-restart does nothing with a tunnel that is off.
                self.assertNotRegex(path.read_text(), r"systemctl[^\n]*(\\\n[^\n]*)*(?<!try-)\b(re)?(start|enable)\b[^\n]*(\\\n[^\n]*)*jiris-tunnel", path)

    def test_the_tunnel_reaches_only_the_recorder(self):
        """Its routes come from Cloudflare. An address of this PC opens everything that listens on all addresses,
        also 127.0.0.53, where the DNS of Ubuntu is."""
        unit = (ROOT / "etc/systemd/system/jiris-tunnel.service").read_text()
        self.assertNotIn("\nIPAddressAllow=", unit)
        for line in ("RestrictNetworkInterfaces=~lo", "TemporaryFileSystem=/run:ro", "BindReadOnlyPaths=/run/jiris"):
            self.assertIn(f"\n{line}\n", unit)
        self.assertNotRegex(unit, r"(?m)^RestrictAddressFamilies=.*AF_INET6")
        [denied] = re.findall(r"(?m)^IPAddressDeny=(.*)$", unit)
        for network in ("localhost", "link-local", "multicast", "10.0.0.0/8", "100.64.0.0/10", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"):
            self.assertIn(network, denied.split())
        [servers] = re.findall(r"(?m)^BindReadOnlyPaths=(\S+):", unit)
        for server in re.findall(r"(?m)^nameserver (.*)$", (ROOT / servers.lstrip("/")).read_text()):
            self.assertTrue(ipaddress.ip_address(server).is_global, server)
        # Its folder stays the same one when the recorder restarts.
        self.assertIn("\nRuntimeDirectoryPreserve=yes\n", (ROOT / "etc/systemd/system/jirisd.service").read_text())

    def test_the_display_socket_is_isolated_from_tunnel_and_detector(self):
        """display.sock lives in /run/jiris-display (group jiris-display), never inside /run/jiris,
        so cloudflared and jiris-detect cannot reach live video without logging in."""
        jirisd = (ROOT / "etc/systemd/system/jirisd.service").read_text()
        self.assertIn("\nEnvironment=JIRIS_DISPLAY_SOCKET=/run/jiris-display/display.sock\n", jirisd)
        self.assertIn("\nExecStartPre=-+/usr/bin/systemd-sysusers /etc/sysusers.d/jiris-display.conf\n", jirisd)
        self.assertIn("\nExecStartPre=-+/usr/bin/install -d -m 2750 -o jiris -g jiris-display /run/jiris-display\n", jirisd)
        self.assertRegex(jirisd, r"(?m)^ReadWritePaths=.*\s-/run/jiris-display(\s|$)")

        detect = (ROOT / "etc/systemd/system/jiris-detect.service").read_text()
        self.assertRegex(detect, r"(?m)^InaccessiblePaths=.*\s-/run/jiris-display(\s|$)")
        self.assertNotRegex(detect, r"(?m)^(Group|SupplementaryGroups)=.*\bjiris-display\b")

        tunnel = (ROOT / "etc/systemd/system/jiris-tunnel.service").read_text()
        self.assertIn("\nTemporaryFileSystem=/run:ro\n", tunnel)
        self.assertIn("\nBindReadOnlyPaths=/run/jiris\n", tunnel)
        self.assertNotRegex(tunnel, r"(?m)^Bind(ReadOnly)?Paths=.*jiris-display")
        self.assertNotRegex(tunnel, r"(?m)^(Group|SupplementaryGroups)=.*\bjiris-display\b")

        sysusers = ROOT / "etc/sysusers.d/jiris-display.conf"
        self.assertTrue(sysusers.is_file())
        if shutil.which("systemd-sysusers"):
            with tempfile.TemporaryDirectory() as tmp:
                subprocess.run(["systemd-sysusers", f"--root={tmp}", sysusers], check=True)
                subprocess.run(["systemd-sysusers", f"--root={tmp}", sysusers], check=True)
                groups = Path(tmp, "etc/group").read_text().splitlines()
                self.assertTrue(any(line.startswith("jiris-display:") for line in groups), groups)

    def test_the_display_service_and_bundle_and_console_hint(self):
        """jiris-display.service is sandboxed, low priority, returns to tty1 on stop/crash,
        is managed by jiris-update via units, and console adds the exact READY hint when enabled."""
        unit = (ROOT / "etc/systemd/system/jiris-display.service").read_text()
        for line in (
            "PartOf=jirisd.service",
            "After=jirisd.service",
            "Type=notify",
            "DynamicUser=yes",
            "User=jiris-wall",
            "SupplementaryGroups=video jiris-display",
            "StandardInput=tty",
            "TTYPath=/dev/tty8",
            "ExecStart=/opt/jiris/current/bin/jiris-display",
            "Environment=JIRIS_DISPLAY_SOCKET=/run/jiris-display/display.sock",
            "Restart=on-failure",
            "WatchdogSec=15",
            "Nice=10",
            "CPUWeight=20",
            "MemoryMax=1.5G",
            "OOMScoreAdjust=500",
            "TasksMax=512",
            "PrivateNetwork=yes",
            "RestrictAddressFamilies=AF_UNIX",
            "DevicePolicy=closed",
            "DeviceAllow=char-fb rw",
            "DeviceAllow=/dev/tty8 rw",
            "SystemCallFilter=@system-service @sandbox",
        ):
            self.assertIn(f"\n{line}\n", unit)
        self.assertRegex(unit, r"(?m)^WantedBy=.*\bjirisd\.service\b")
        self.assertRegex(unit, r"(?m)^ExecStopPost=\+.*tty8.*chvt 1 </dev/tty8")
        self.assertIn("jiris-display.service", (ROOT / "usr/local/lib/jiris/units").read_text().split())
        self.assertIn('"bin/jiris-display": "jirisd"', (STICK.parent / "bin/bundle").read_text())

        # Console script adds Gemini Neon's exact verbatim hint line on READY only when display.mode != off,
        # and stays non-blocking/clean when jirisd is absent.
        import http.server
        import socketserver
        import threading

        hint = "  Cameras return automatically after 5 minutes idle, or press Ctrl+Alt+F8."
        console = (ROOT / "usr/local/lib/jiris/console").read_text() \
            .replace("/etc/issue.d", "issue.d").replace("/usr/local/lib/jiris/release", "echo test")

        class UnixHTTPServer(socketserver.UnixStreamServer):
            allow_reuse_address = True

        mode_box = {"mode": "off"}

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                body = f'{{"mode":"{mode_box["mode"]}"}}'.encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            sock = os.path.join(tmp, "display.sock")
            # Missing socket (jirisd not up yet): must succeed fast and omit hint.
            subprocess.run(["bash", "-c", console, "console", "ready: ssh user@box"], cwd=tmp, check=True,
                           env={**os.environ, "JIRIS_DISPLAY_SOCKET": sock}, timeout=5)
            self.assertNotIn(hint, Path(tmp, "issue.d/jiris.issue").read_text())

            srv = UnixHTTPServer(sock, Handler)
            self.addCleanup(srv.server_close)
            self.addCleanup(srv.shutdown)
            threading.Thread(target=srv.serve_forever, daemon=True).start()

            for mode, status, want in (
                ("off", "ready: ssh user@box", False),
                ("wake", "ready: ssh user@box", True),
                ("always", "ready: ssh user@box", True),
                ("always", "ready: ssh user@box (Tailscale not joined: err)", False),
                ("always", "incomplete, app failed: ssh user@box", False),
            ):
                with self.subTest(mode=mode, status=status):
                    mode_box["mode"] = mode
                    subprocess.run(["bash", "-c", console, "console", status], cwd=tmp, check=True,
                                   env={**os.environ, "JIRIS_DISPLAY_SOCKET": sock}, timeout=5)
                    issue = Path(tmp, "issue.d/jiris.issue").read_text()
                    self.assertEqual(hint in issue, want, issue)
                    if want:
                        self.assertIn(
                            "  Open JIris on your iPhone to watch your cameras and change settings.\n" + hint + "\n",
                            issue,
                        )

    def script(self, name, **programs):
        """Runs a script with stand-ins for programs, and gives what it called."""
        with tempfile.TemporaryDirectory() as tmp:
            for program in ("systemctl", "sysctl", "modprobe", "sleep", "systemd-detect-virt", "find", "cmp"):
                path = Path(tmp, program)
                path.write_text(f'#!/bin/sh\necho "{program} $*" >>{tmp}/log\n{programs.get(program.replace("-", "_"), "")}\n')
                path.chmod(0o755)
            subprocess.run([ROOT / "usr/local/sbin" / name], check=True, stdout=subprocess.DEVNULL,
                           env={**os.environ, "JIRIS_ROOT": tmp, "PATH": f"{tmp}:/usr/bin:/bin"})
            return Path(tmp, "log").read_text().splitlines()

    def test_only_a_pc_restarts_when_its_kernel_hangs(self):
        vm = self.script("jiris-watchdog")
        self.assertIn("sysctl -q kernel.softlockup_panic=0 kernel.hardlockup_panic=0", vm)
        self.assertNotIn("modprobe", "".join(vm))
        pc = self.script("jiris-watchdog", systemd_detect_virt="exit 1")
        self.assertEqual(pc[-3:], ["sysctl -q -p /etc/sysctl.d/90-jiris.conf", "sleep 20", "modprobe softdog soft_panic=1"])
        pc = self.script("jiris-watchdog", systemd_detect_virt="exit 1", sleep='mkdir "$JIRIS_ROOT/dev" && touch "$JIRIS_ROOT/dev/watchdog0"')
        self.assertEqual(pc[-1], "sleep 20")  # the hardware has one

    def test_a_tunnel_from_before_the_update_starts_again(self):
        again = "systemctl try-restart --no-block jiris-tunnel.service"
        self.assertIn(again, self.script("jiris-packages", systemctl="echo @1798700000", find="echo newer"))
        self.assertNotIn(again, self.script("jiris-packages", systemctl="echo @1798700000"))
        self.assertNotIn(again, self.script("jiris-packages", find="echo newer"))  # it is off

    def test_every_script_and_unit_that_first_boot_enables_exists(self):
        units = {path.name for path in (ROOT / "etc/systemd/system").iterdir()}
        listed = (ROOT / "usr/local/lib/jiris/units").read_text().split()
        self.assertLessEqual(set(listed), units)
        self.assertIn("xargs systemctl enable </usr/local/lib/jiris/units", (ROOT / "usr/local/sbin/jiris-firstboot").read_text())
        for path in (STICK / "late.sh", ROOT / "usr/local/sbin/jiris-firstboot"):
            text = path.read_text().replace("\\\n", " ")
            for line in re.findall(r"systemctl enable (.*)", text):
                self.assertLessEqual({unit for unit in line.split() if re.match(r"jirisd?[.-]", unit)}, units, path)

    def test_the_workflows_cannot_give_anything_away(self):
        """The repo is public, and everybody can open a pull request."""
        files = list((STICK.parent / ".github/workflows").iterdir())
        self.assertTrue(files)
        for path in files:
            text = re.sub(r"(?m)(^|\s)#.*$", "", path.read_text())
            for word in ("pull_request_target", "workflow_run", "self-hosted", "secrets", "write", "upload-artifact"):
                self.assertNotIn(word, text, path)
            self.assertRegex(text, r"(?m)^permissions:\n  contents: read$")
            for action in re.findall(r"uses: *(\S+)", text):
                self.assertRegex(action, r"@[0-9a-f]{40}$", path)
            for runner in re.findall(r"runs-on: *(.*)", text):
                self.assertRegex(runner, r"^ubuntu-[0-9.]+$", path)

    def test_it_says_when_the_private_words_of_the_owner_are_missing(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo, home = Path(tmp, "repo"), Path(tmp, "home")
            home.mkdir()
            (repo / "tests").mkdir(parents=True)
            (repo / "bin").mkdir()
            shutil.copy(STICK.parent / "tests/private-check.sh", repo / "tests")
            shutil.copy(STICK.parent / "bin/check", repo / "bin")
            (repo / "file").write_text("Our house is in Atlantis.\n")
            subprocess.run("git init -q && git add -A", shell=True, cwd=repo, check=True)

            def check(**env):
                done = subprocess.run(["bin/check", "private"], cwd=repo, env={"PATH": os.environ["PATH"], "HOME": tmp, "JIRIS_HOME": str(home), **env},
                                      capture_output=True, text=True)
                return done.returncode, done.stdout + done.stderr
            code, text = check()
            self.assertEqual(code, 0, text)
            self.assertIn("WARNING: there is no", text)
            self.assertNotIn("WARNING", check(GITHUB_ACTIONS="true")[1])
            (home / "private-terms").write_text("atlantis\n")
            code, text = check()
            self.assertEqual(code, 1)
            self.assertIn("private term: file:1", text)
            self.assertNotIn("WARNING", text)
            self.assertNotIn("atlantis", text.lower())


if __name__ == "__main__":
    unittest.main()
