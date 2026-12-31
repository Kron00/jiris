"""What build.sh downloads, takes from its settings and puts on the ISO, without a real ISO or network."""
import hashlib
import json
import os
import re
import shutil
import subprocess
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from unittest import mock

from fake_build import ISO, SOURCES, STICK, BuildTest

LAYER = b"packages"


class DownloadTests(BuildTest):
    """How build.sh gets the Ubuntu ISO, which has 3 GB."""

    def setUp(self):
        super().setUp()
        self.file = self.cache / "ubuntu-26.04-live-server-amd64.iso"
        self.file.unlink()

    def test_downloads_the_iso_once(self):
        for _ in range(2):
            self.assertIn(f"{self.file} is ready", self.build("fetch").stdout)
        self.assertEqual(self.file.read_bytes(), ISO)
        url = "https://releases.ubuntu.com/26.04/ubuntu-26.04-live-server-amd64.iso"
        self.assertEqual(self.urls(), [url, url])  # is it there, and the file

    def test_a_wrong_file_stops_the_build(self):
        result = self.run_build("fetch", BROKEN="other")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("wrong checksum", result.stderr)
        self.assertEqual(list(self.cache.iterdir()), [])

    def serve(self, cuts, ranges=True):
        """A server that drops the first `cuts` connections in the middle. The real curl gets the ISO from it."""
        starts, body = [], ISO * 5000

        class Server(BaseHTTPRequestHandler):
            def do_GET(self):
                start = int(re.sub(r"\D", "", self.headers.get("Range", "0"))) if ranges else 0
                starts.append(start)
                if start >= len(body):
                    return self.send_error(416)
                self.send_response(206 if start else 200)
                self.send_header("Content-Length", str(len(body) - start))
                if start:
                    self.send_header("Content-Range", f"bytes {start}-{len(body) - 1}/{len(body)}")
                self.end_headers()
                self.wfile.write(body[start:start + 10000] if len(starts) <= cuts else body[start:])

            def do_HEAD(self):
                self.send_response(200)
                self.end_headers()

            def log_message(self, *_):
                pass

        with mock.patch("socket.getfqdn"):  # the name of 127.0.0.1 can take a Mac 35 s
            server = HTTPServer(("127.0.0.1", 0), Server)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        (self.tmp / "path/curl").write_text(
            f'#!/bin/bash\nexec {shutil.which("curl")} -q --noproxy "*" "${{@:1:$#-1}}" http://127.0.0.1:{server.server_port}/\n')
        digest = hashlib.sha256(body).hexdigest()
        build = self.stick / "build.sh"
        build.write_text(re.sub("(?m)^iso_sha256=.*", f"iso_sha256={digest}", build.read_text()))
        return starts, body, self.cache / f"{self.file.name}.{digest[:8]}.part"

    def test_a_dropped_connection_goes_on_where_it_stopped(self):
        starts, body, _ = self.serve(cuts=2)
        self.build("fetch")
        self.assertEqual(self.file.read_bytes(), body)
        self.assertEqual(starts, [0, 10000, 20000])
        self.assertEqual(list(self.cache.glob("*.part")), [])

    def test_a_server_that_cannot_go_on_starts_again(self):
        starts, body, _ = self.serve(cuts=1, ranges=False)
        self.build("fetch")
        self.assertEqual(self.file.read_bytes(), body)
        self.assertEqual(len(starts), 3)  # cut, refused by curl, from the start

    def test_a_complete_file_that_was_not_checked_yet(self):
        starts, body, part = self.serve(cuts=0)
        for content, good in ((body, True), (b"x" * len(body), False)):
            with self.subTest(good=good):
                self.file.unlink(missing_ok=True)
                part.write_bytes(content)
                result = self.run_build("fetch")
                self.assertEqual((result.returncode == 0, self.file.exists(), part.exists()), (good, good, False), result.stderr)
        self.assertEqual(starts, [len(body)] * 2)



class StageTests(BuildTest):
    """The files that go on the stick."""

    def test_a_symlinked_layer_is_resolved_before_the_iso_gets_it(self):
        layer = self.tmp / "real layer"
        layer.write_bytes(LAYER)
        link = self.tmp / "link layer"
        link.symlink_to(layer)
        self.build(JIRIS_LAYER=str(link))
        self.assertIn(f"-map {layer} /casper/ubuntu-server-minimal.ubuntu-server.jiris.squashfs ",
                      (self.tmp / "xorriso").read_text())

    def test_the_iso_gets_the_layer_and_no_kernel(self):
        layer = self.tmp / "my layer"
        layer.write_bytes(LAYER)
        config = self.tmp / "build.env"
        config.write_text('JIRIS_LAYER="~/my layer"\n')
        for env in ({"JIRIS_LAYER": str(layer)}, {"JIRIS_CONFIG": str(config)}):
            with self.subTest(env=env):
                (self.tmp / "xorriso").unlink(missing_ok=True)
                self.build(**env)
                self.assertFalse((self.cache / "stage/jiris/debs").exists())  # late.sh looks for this folder
                self.assertIn(f"-map {layer} /casper/ubuntu-server-minimal.ubuntu-server.jiris.squashfs ", (self.tmp / "xorriso").read_text())
                self.assertEqual((self.cache / "stage/install-sources.yaml").read_text(),
                                 SOURCES.replace("ubuntu-server.squashfs", "ubuntu-server.jiris.squashfs"))
        self.assertEqual(self.urls(), [])

    def test_bad_input_stops_the_build(self):
        for path in ("/missing", str(self.tmp)):
            self.assertIn(f"there is no file {path}", self.run_build(JIRIS_LAYER=path).stderr)
        (self.tmp / "sources").write_text("sources: []\n")
        result = self.run_build(JIRIS_LAYER=str(self.tmp / "id.pub"))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("does not have the layers", result.stderr)
        (self.tmp / "not a bundle").write_text("x")
        self.assertIn("is not a valid JIris bundle", self.run_build(JIRIS_APP=str(self.tmp / "not a bundle")).stderr)

    def test_wifi_password_uses_yaml_compatible_unicode(self):
        password = self.tmp / "password"
        # Netplan rejects surrogate pairs and folds a literal U+0085 into a space.
        for value, quoted in (("example🦊home", "example🦊home"), ("line\u0085break", r"line\u0085break")):
            with self.subTest(value=value):
                password.write_text(value + "\n")
                self.build(JIRIS_LAYER=str(self.tmp / "id.pub"), WIFI_SSID="Home", WIFI_PASS_FILE=str(password))
                wifi = (self.cache / "stage/jiris/wifi.yaml").read_text()
                self.assertIn(f'password: "{quoted}"', wifi)

    def test_a_turkish_computer_can_build(self):
        # In this locale of glibc, [a-z] does not match an i. macOS does not have the files to make it.
        env = {"LC_ALL": "tr_TR.UTF-8", "LOCPATH": str(self.tmp)}
        try:
            subprocess.run(["localedef", "-i", "tr_TR", "-f", "UTF-8", str(self.tmp / "tr_TR.UTF-8")], capture_output=True)
        except FileNotFoundError:
            pass
        if subprocess.run(["bash", "-c", "[[ i =~ ^[a-z]$ ]]"], env={**os.environ, **env}, capture_output=True).returncode == 0:
            self.skipTest("no Turkish locale")
        self.build(**env, JIRIS_LAYER=str(self.tmp / "id.pub"), JIRIS_USER="ali",
                   JIRIS_HOSTNAME="izmir", JIRIS_TIMEZONE="Europe/Istanbul", JIRIS_NAME="İpek")
        self.assertIn("Europe/Istanbul", (self.cache / "stage/autoinstall.yaml").read_text(encoding="utf-8"))
        result = subprocess.run(["bash", str(STICK / "secret.sh"), "wifi"], input="example\n", text=True, capture_output=True,
                                env={**os.environ, **env, "JIRIS_HOME": str(self.tmp / "keys")})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.tmp / "keys/secrets/wifi").read_text(), "example")

    def test_settings_that_the_pc_would_refuse_stop_the_build(self):
        layer = {"JIRIS_LAYER": str(self.tmp / "id.pub")}
        for password, good in (("1234567", False), ("12345678", True), ("éééé", True), ("a" * 63, True),
                               ("a" * 64, True), ("z" * 64, False), ("a" * 65, False)):
            with self.subTest(password=password):
                result = self.run_build(**layer, WIFI_SSID="Home", WIFI_PASS=password)
                self.assertEqual(result.returncode == 0, good, result.stderr)
                self.assertEqual("Wi-Fi password must have" in result.stderr, not good)
        # Ubuntu's installer has no old names. macOS still uses some.
        for zone, name in (("Asia/Calcutta", "Asia/Kolkata"), ("Europe/Amsterdam", "Europe/Amsterdam"), ("UTC", "Etc/UTC")):
            with self.subTest(zone=zone):
                self.build(**layer, JIRIS_TIMEZONE=zone)
                self.assertIn(f"\ntimezone: {name}\n", (self.cache / "stage/autoinstall.yaml").read_text())
        for zone in ("Mars/Base", "europe/berlin", "Asia"):
            with self.subTest(zone=zone):
                self.assertIn("there is no time zone", self.run_build(**layer, JIRIS_TIMEZONE=zone).stderr)

    def test_a_login_name_that_yaml_reads_as_another_type_stays_a_string(self):
        for user in ("tester", "null", "true", "no", "y"):
            with self.subTest(user=user):
                self.build(JIRIS_LAYER=str(self.tmp / "id.pub"), JIRIS_USER=user)
                text = (self.cache / "stage/autoinstall.yaml").read_text()
                self.assertIn(f'\n  username: "{user}"\n', text)
        # The recorder has this name. As the login user, it could use sudo.
        self.assertIn("another name", self.run_build(JIRIS_USER="jiris").stderr)

    def test_names_survive_a_computer_without_utf8(self):
        config = self.tmp / "build.env"
        config.write_text('JIRIS_NAME="Zoë 🎉"\nWIFI_SSID="Zoë\'s iPhone"\nWIFI_PASS="correct horse"\n', encoding="utf-8")
        # The second one stands in for a computer with a Latin-1 locale.
        for env in ({"PYTHONIOENCODING": "latin-1"}, {"LC_ALL": "C", "PYTHONCOERCECLOCALE": "0", "PYTHONUTF8": "0"}):
            with self.subTest(env=env):
                self.build(JIRIS_LAYER=str(self.tmp / "id.pub"), JIRIS_CONFIG=str(config), **env)
                for file, text in (("jiris/initial-settings.json", '"name": "Zoë 🎉"'), ("jiris/wifi.yaml", '"Zoë’s iPhone":')):
                    self.assertIn(text, (self.cache / "stage" / file).read_text(encoding="utf-8"))

    def test_private_umask_keeps_system_files_public_and_credentials_private(self):
        token = self.tmp / "token"
        token.write_text("e" * 60 + "\n")
        subprocess.run(["chmod", "-R", "go=", self.stick / "root"], check=True)
        before = os.umask(0o077)
        self.addCleanup(os.umask, before)
        self.build(BASE_ISO="unused", JIRIS_ADDRESS="cams.example.com", JIRIS_TUNNEL_TOKEN_FILE=str(token))
        mode = lambda path: path.stat().st_mode & 0o777
        stage = self.stage("jiris")
        for path in [stage / "root", *(stage / "root").rglob("*")]:
            source = self.stick / "root" / path.relative_to(stage / "root")
            if not source.exists():  # build.sh adds this one
                self.assertEqual(path.name, "app.tar.zst")
                source = self.app
            self.assertEqual(mode(path), 0o755 if path.is_dir() or mode(source) & 0o100 else 0o644, path)
        for name in ("ssh_host_ed25519_key", "pairing-code", "initial-settings.json"):
            self.assertEqual(mode(stage / name), 0o600, name)
        self.assertEqual(mode(self.cache), 0o700)
        for path in self.cache.glob("jiris-*"):
            self.assertEqual(mode(path), 0o600, path)

    def test_each_build_has_a_new_pairing_code_that_the_recorder_takes(self):
        codes = set()
        for address, start in ((None, "jiris://pair?code="), ("cams.example.com", "jiris://pair?host=cams.example.com&code=")):
            token = self.tmp / "token"
            token.write_text("e" * 60)
            env = {"JIRIS_ADDRESS": address, "JIRIS_TUNNEL_TOKEN_FILE": str(token)} if address else {}
            result = self.build(JIRIS_LAYER=str(self.tmp / "id.pub"), **env)
            code = self.stage("jiris/pairing-code").read_text().strip()
            self.assertRegex(code, r"^[A-Z2-7]{4}(-[A-Z2-7]{4}){3}$")  # the form of internal/access
            codes.add(code)
            (saved,) = self.cache.glob("*.pairing-link")
            self.assertEqual(saved.read_text(), start + code + "\n")
            # The output of a build ends in logs. It says only where the link is.
            self.assertNotIn(code, result.stdout + result.stderr)
            self.assertIn(saved.name, result.stdout)
            self.assertNotIn(code, (self.tmp / "xorriso").read_text())
        self.assertEqual(len(codes), 2)

    def test_the_recorder_gets_its_first_settings(self):
        token = self.tmp / "token"
        token.write_text("e" * 60 + "\n")
        layer = {"JIRIS_LAYER": str(self.tmp / "id.pub")}

        def settings(**env):
            self.build(**layer, **env)
            return json.loads(self.stage("jiris/initial-settings.json").read_text())
        self.assertEqual(settings(), {"timezone": "Etc/UTC"})
        self.assertEqual(settings(JIRIS_NAME="Zoë's \"box\": 1", JIRIS_TIMEZONE="America/Chicago", JIRIS_ADDRESS="cams.example.com",
                                  JIRIS_TUNNEL_TOKEN_FILE=str(token)),
                         {"name": "Zoë's \"box\": 1", "timezone": "America/Chicago",
                          "remote": {"enabled": True, "address": "cams.example.com", "tunnel_token": "e" * 60}})
        # The recorder refuses these, and then it would start without all of them.
        bad = [{"JIRIS_NAME": name} for name in ("x" * 61, "a\tb", "a\nb", " ")]
        bad += [{"JIRIS_ADDRESS": "cams.example.com"}, {"JIRIS_TUNNEL_TOKEN_FILE": str(token)}, {"JIRIS_TUNNEL_TOKEN": "e" * 60}]
        bad += [{"JIRIS_ADDRESS": name, "JIRIS_TUNNEL_TOKEN_FILE": str(token)} for name in ("https://cams.example.com", "cams", "a b.com")]
        bad += [{"JIRIS_ADDRESS": "cams.example.com", "JIRIS_TUNNEL_TOKEN_FILE": str(self.tmp / "id.pub")}]
        for env in bad:
            with self.subTest(env=env):
                result = self.run_build(**layer, **env)
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("e" * 60, result.stdout + result.stderr)

    def test_the_owner_can_bring_cameras_and_the_recorder_checks_them(self):
        password = "camera-secret-1"
        setup = {"name": "From the file", "timezone": "America/Chicago", "remote": {"stun": ""},
                 "cameras": [{"id": "door", "name": "Door", "username": "u", "password": password,
                              "main": {"url": "rtsp://192.0.2.10/main"}}]}
        file = self.tmp / "setup.json"
        # Go keeps its packages in the home folder of this user, and the build has another one here.
        caches = subprocess.run(["go", "env", "GOCACHE", "GOMODCACHE"], capture_output=True, text=True, check=True).stdout.splitlines()
        env = {"JIRIS_LAYER": str(self.tmp / "id.pub"), "JIRIS_SETUP": str(file), "JIRIS_TIMEZONE": "",
               "GOCACHE": caches[0], "GOMODCACHE": caches[1]}

        def build(change=(), mode=0o600, **more):
            file.write_text(json.dumps({**setup, **dict(change)}))
            file.chmod(mode)
            result = self.run_build(**env, **more)
            self.assertNotIn(password, result.stdout + result.stderr)
            self.assertNotIn(password, (self.tmp / "xorriso").read_text() if (self.tmp / "xorriso").exists() else "")
            return result
        self.assertEqual(build().returncode, 0)
        path = self.stage("jiris/initial-settings.json")
        self.assertEqual(json.loads(path.read_text()), setup)
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertIn("timezone: America/Chicago", self.stage("autoinstall.yaml").read_text())
        # The settings of the build win, and the rest of the file stays.
        (self.tmp / "token").write_text("e" * 60)
        self.assertEqual(build(JIRIS_NAME="Farm", JIRIS_ADDRESS="cams.example.com", JIRIS_TUNNEL_TOKEN_FILE=str(self.tmp / "token")).returncode, 0)
        self.assertEqual(json.loads(path.read_text()), {**setup, "name": "Farm", "remote": {
            "stun": "", "enabled": True, "address": "cams.example.com", "tunnel_token": "e" * 60}})
        for change, mode, reason in (({}, 0o644, "chmod 600"), ({"remote": 5}, 0o600, "JSON object"), ({"camreas": []}, 0o600, "camreas"),
                                     ({"cameras": [{"name": "Door", "password": password}]}, 0o600, "RTSP")):
            result = build(change, mode)
            self.assertNotEqual(result.returncode, 0, reason)
            self.assertIn(reason, result.stderr)

    def test_no_secret_is_an_argument_of_a_program(self):
        """Other users of this computer can see those."""
        secrets = {"WIFI_PASS_FILE": "wifi-secret-1", "TS_AUTHKEY_FILE": "tskey-auth-" + "2" * 6, "JIRIS_TUNNEL_TOKEN_FILE": "t" * 60}
        env = {"WIFI_SSID": "Home", "JIRIS_ADDRESS": "cams.example.com"}
        for name, text in secrets.items():
            (self.tmp / name).write_text(text)
            env[name] = str(self.tmp / name)
        python = self.tmp / "path/python3"
        python.write_text(f'#!/bin/sh\necho "$*" >>"$HOME/arguments"\nexec {shutil.which("python3")} "$@"\n')
        python.chmod(0o755)
        self.build(BASE_ISO="unused", **env)
        seen = (self.tmp / "arguments").read_text() + (self.tmp / "xorriso").read_text()
        self.assertIn("autoinstall.yaml", seen)
        for text in (*secrets.values(), self.stage("jiris/pairing-code").read_text().strip()):
            self.assertNotIn(text, seen)

    def test_says_which_ssh_keys_it_skips(self):
        keys = self.tmp / "keys"
        keys.write_text('# mine\n\nssh-ed25519 AAAA test\nfrom="10.0.0.0/8" ssh-ed25519 BBBB\n')
        for file, warns in ((keys, True), (self.tmp / "id.pub", False)):
            result = self.build(JIRIS_LAYER=str(self.tmp / "id.pub"), SSH_KEYS_FILE=str(file))
            self.assertEqual("skipped 1 lines" in result.stderr, warns)

    def test_a_failed_build_leaves_no_iso(self):
        layer = {"JIRIS_LAYER": str(self.tmp / "id.pub")}
        result = self.run_build(**layer, FULL="1")
        self.assertIn("could not write the ISO", result.stderr)
        self.assertEqual(list(self.cache.glob("jiris-*.iso*")), [])
        self.build(**layer)
        self.assertEqual(len(list(self.cache.glob("jiris-*.iso"))), 1)

    def test_the_layer_and_first_boot_install_the_same_packages(self):
        lists = re.findall(r"^(\w+)=", (STICK / "root/usr/local/lib/jiris/packages.sh").read_text(), re.M)
        layer = (STICK / "layer.sh").read_text()
        box = "".join((STICK / "root/usr/local/sbin" / name).read_text() for name in ("jiris-firstboot",))
        self.assertGreater(len(lists), 2)
        for name in lists:
            self.assertRegex(layer, rf"\$\{{?{name}\b")
            self.assertRegex(box, rf"\$\{{?{name}\b")

if __name__ == "__main__":
    unittest.main()
