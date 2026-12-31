"""Exercise installer disk checks and allocation with simulated devices."""

import os
import re
import shutil
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

STICK = Path(__file__).resolve().parents[1] / "stick"
GUARD = (STICK / "early.sh").read_text().replace("/proc/cmdline", "/dev/stdin") \
    .replace("/autoinstall.yaml", '"$answers"').replace("/sys/block", "$sys").replace("/sys/dev/block", "$sys/dev/block") \
    .replace("sh /cdrom/jiris/screen.sh", ":").replace("/run/jiris/disk", "$sys/disk")
# $full is the disk with data, and $layout says what is on it.
PROBES = r"""
udevadm() { :; }
findmnt() { [ "$2 $3" = "MAJ:MIN /cdrom" ] && echo "  $boot"; }
lsblk() {
    case "$1 $2" in
        "-dno SIZE,MODEL") echo "  1T Disk" ;;
        "-dbnro NAME,TYPE,SIZE,ROTA,TRAN") echo "$disks" ;;
        "-nro NAME") echo "${3#/dev/}"; if [ "$3 $layout" = "/dev/$full partitions" ]; then echo "${full}1"; fi ;;
        *) exit 2 ;;
    esac
}
stat() { echo "${room:-1000 1000000}"; }  # total and free bytes of the firmware
mountpoint() { [ -n "$room" ]; }
mount() { [ "$*" = "-o remount,ro /sys/firmware/efi/efivars" ] && [ "$room" != "262044 1" ] && : >"$sys/read-only"; }
wipefs() {
    case "$5 $layout" in
        "/dev/$full unreadable") return 1 ;;
        "/dev/$full filesystem") echo xfs ;;
    esac
}
"""
STICK_DISK = "sda disk 8000000000 1 usb"
NVME = "nvme0n1 disk 512000000000 0 nvme"
SSD = "sdb disk 1000000000000 0 sata"
HARD_DISK = "sdc disk 4000000000000 1 sata"
USB_SSD = "sdd disk 2000000000000 0 usb"


class DiskGuardTests(unittest.TestCase):
    def install(self, *disks, flag="jiris.auto", full="", layout="partitions", boot="8:1", stick=STICK_DISK, room=""):
        """The disk that early.sh gives to the installer, or its message when it stops."""
        with tempfile.TemporaryDirectory() as tmp:
            config = Path(tmp, "autoinstall.yaml")
            shutil.copy(STICK / "autoinstall.yaml", config)
            card = Path(tmp, "mmcblk1/device")
            card.mkdir(parents=True)
            (card / "type").write_text("SD\n")
            # sysfs: 8:1 is sda1, 8:0 is sda, and 252:0 is what Ventoy puts on top of sda1.
            sda, ventoy = Path(tmp, "devices/sda"), Path(tmp, "devices/dm-0")
            for folder in (sda / "sda1", ventoy / "slaves", Path(tmp, "dev/block")):
                folder.mkdir(parents=True)
            (sda / "sda1/partition").write_text("1\n")
            (ventoy / "slaves/sda1").symlink_to(sda / "sda1")
            for number, device in (("8:0", sda), ("8:1", sda / "sda1"), ("252:0", ventoy)):
                Path(tmp, "dev/block", number).symlink_to(device)
            Path(tmp, "sda").symlink_to(sda)
            result = subprocess.run(
                ["sh", "-c", PROBES + GUARD], input=f"autoinstall {flag} ---\n", text=True, capture_output=True,
                env={"disks": "\n".join((stick, *disks)), "full": full, "layout": layout, "boot": boot,
                     "answers": str(config), "sys": tmp, "room": room, "PATH": os.environ["PATH"]})
            before, after = (path.read_text() for path in (STICK / "autoinstall.yaml", config))
            if result.returncode:
                self.assertEqual(after, before, "stopped, but the installer has a disk")
                return result.stderr
            disk = result.stdout.split("installing on /dev/")[1].split()[0]
            self.assertEqual(after.replace("nvram: false", "nvram: true"), before.replace("@DISK@", f"/dev/{disk}"))
            self.assertEqual("update_nvram: false" in after, Path(tmp, "read-only").exists())
            return disk + " without a boot entry" * ("update_nvram: true" not in after)

    def test_a_full_firmware_does_not_stop_the_install_after_the_erase(self):
        for room in ("262044 196328", "262044 4096", "0 0"):  # the last one does not say what is free
            self.assertEqual(self.install(NVME, room=room), "nvme0n1")
        for room in ("262044 4095", "131072 0"):
            self.assertEqual(self.install(NVME, room=room), "nvme0n1 without a boot entry")
        self.assertIn("NO-BOOT-ENTRY", self.install(NVME, room="262044 1"))  # cannot be read-only

    def test_unattended_install_requires_blank_disks(self):
        self.assertEqual(self.install(NVME), "nvme0n1")
        for layout in ("partitions", "filesystem", "unreadable"):
            for full in ("nvme0n1", "sdc"):  # also a disk that the install would not use
                with self.subTest(layout=layout, full=full):
                    self.assertNotIn(self.install(NVME, HARD_DISK, full=full, layout=layout), ("nvme0n1", "sdc"))

    def test_never_takes_the_drive_that_it_runs_from(self):
        # Not every stick says that it is USB. Here it is also the largest SSD.
        stick = "sda disk 2000000000000 0 sata"
        for boot in ("8:0", "8:1", "252:0", "8:1\n  8:1"):  # a whole disk, a partition, Ventoy, and mounted twice
            for flag in ("jiris.auto", "jiris.erase"):
                with self.subTest(boot=boot, flag=flag):
                    self.assertEqual(self.install(NVME, flag=flag, boot=boot, stick=stick), "nvme0n1")
        for boot in ("", "0:35", "8:1\n252:9"):  # no mount, a copy in memory, two different mounts
            for flag in ("jiris.auto", "jiris.erase"):
                with self.subTest(boot=boot, flag=flag):
                    self.assertIn("BOOT-DRIVE-UNKNOWN: ", self.install(flag=flag, boot=boot, stick=stick))

    def test_only_erase_entry_bypasses_the_guard(self):
        commands = [line for line in (STICK / "grub.cfg").read_text().splitlines()
                    if line.strip().startswith("linux ")]
        self.assertEqual([self.install(NVME, full="nvme0n1", flag=cmd) == "nvme0n1" for cmd in commands], [False, True])
        self.assertNotEqual(self.install(NVME, full="nvme0n1", flag=""), "nvme0n1")

    def test_a_stop_says_what_to_do(self):
        message = self.install(NVME, full="nvme0n1")
        self.assertIn("DISK-NOT-EMPTY: /dev/nvme0n1 (1T Disk) is not empty. The automatic install will not overwrite existing data. Nothing was erased.", message)
        self.assertIn("remove the USB drive", message)
        self.assertIn("pick ERASE", message)

    def test_erase_stops_and_names_the_disks_when_there_is_more_than_one(self):
        for flag in ("jiris.auto", "jiris.erase"):
            message = self.install(NVME, HARD_DISK, USB_SSD, full="sdc", flag=flag)
            self.assertIn({"jiris.auto": "DISKS-NOT-EMPTY: ", "jiris.erase": "SEVERAL-DISKS: "}[flag], message)
            self.assertIn("/dev/nvme0n1 (1T Disk)\n/dev/sdc (1T Disk)", message)
            self.assertIn("disconnect every internal disk you want to keep", message)
            self.assertNotIn("sdd", message)  # a USB drive is not in the way
        self.assertEqual(self.install(NVME, USB_SSD, full="nvme0n1", flag="jiris.erase"), "nvme0n1")

    def test_takes_the_largest_internal_ssd_or_else_the_largest_disk(self):
        card, emmc = "mmcblk1 disk 256000000000 0 mmc", "mmcblk0 disk 62000000000 0 mmc"
        tiny = ("fd0 disk 4096 1", "sde disk 0 1", "mmcblk0boot0 disk 4194304 0 mmc")
        cache, small = "sdf disk 32000000000 0 sata", "sdg disk 16000000000 0 sata"
        for disks, pick in (((NVME, SSD, HARD_DISK, USB_SSD), "sdb"), ((HARD_DISK, USB_SSD, card), "sdc"),
                            ((emmc, card, *tiny), "mmcblk0"), ((cache, HARD_DISK), "sdc"), ((small, cache), "sdf")):
            with self.subTest(pick=pick):
                self.assertEqual(self.install(*disks), pick)
        for flag in ("jiris.auto", "jiris.erase"):
            self.assertIn("NO-DISK: ", self.install(USB_SSD, card, *tiny, flag=flag))
            self.assertIn("/dev/sdg (1T Disk) is too small.", self.install(USB_SSD, small, flag=flag))

    def test_data_on_a_usb_drive_does_not_stop_the_install(self):
        self.assertEqual(self.install(NVME, USB_SSD, full="sdd"), "nvme0n1")


class ScreenTests(unittest.TestCase):
    """What screen.sh shows. It draws on a file here."""

    def draw(self, *calls, log="", disk="/dev/nvme0n1 (1T Disk)", **more):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / "log").write_text(log)
            (tmp / "disk").write_text(disk + "\n")
            env = {"PATH": os.environ["PATH"], "TERMINAL": str(tmp / "tty"), "STATE": str(tmp), "LOG": str(tmp / "log"), **more}
            for call in calls:
                subprocess.run(["sh", str(STICK / "screen.sh"), *call], env=env, check=True)
            return re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", (tmp / "tty").read_text())

    def test_a_stop_says_what_happened_what_is_safe_and_what_to_do(self):
        text = self.draw(("step", "1"), ("stop", "NO-DISK", "NO DISK", "It sees no disk.", "Do this.", "Then that.", "If not: stop."))
        order = ["NO DISK", "It sees no disk.", "Nothing was erased.", "What to do", "1. Do this.", "2. Then that.",
                 "-  If not: stop.", "photo", "Code NO-DISK."]
        self.assertEqual(sorted(order, key=text.index), order)

    def test_a_failure_shows_the_error_and_not_the_noise_around_it(self):
        log = """+ cp /cdrom/pool/a.deb /target
cp: cannot stat '/cdrom/pool/a.deb': No such file or directory
curtin.util.ProcessExecutionError: Unexpected error while running command.
Exit code: 1
Stderr: ''
finish: subiquity/Late/run: Command returned non-zero exit status 1.
  running sh /cdrom/jiris/screen.sh failed
"""
        early, ubuntu, jiris = (self.draw(("step", at), ("failed",), log=log) for at in "123")
        for text, code in ((early, "CHECK-FAILED"), (ubuntu, "UBUNTU-FAILED"), (jiris, "JIRIS-FAILED")):
            self.assertIn(f"Code {code}.", text)
            self.assertIn("last error was:\n\n  cp: cannot stat '/cdrom/pool/a.deb': No such file", re.sub(r" +\n", "\n", text))
        self.assertIn("Nothing was erased.", early)
        for text in (ubuntu, jiris):  # never promise this after the install began
            self.assertNotIn("Nothing was erased", text)
            self.assertIn("Treat its old data as gone.", " ".join(text.split()))

    def test_a_failure_shows_an_error_that_is_only_in_the_events(self):
        events = """subiquity/Install/install:
 subiquity/Install/install/curtin_install: installing missing packages
{}
subiquity/Error/run:
 subiquity/Error/run/command_0: sh /cdrom/jiris/screen.sh failed
"""
        with tempfile.TemporaryDirectory() as tmp:
            journalctl = Path(tmp, "journalctl")  # -F lists the tags, and -t picks one
            journalctl.write_text("""#!/bin/sh
case "$*" in
*-F*) printf '%s\\n' subiquity_echo.7 subiquity_event.7 kernel ;;
*) for tag; do [ ! -e "$JOURNAL/$tag" ] || cat "$JOURNAL/$tag"; done ;;
esac
""")
            journalctl.chmod(0o755)
            env = {"LOG": "", "JOURNAL": tmp, "PATH": f"{tmp}:{os.environ['PATH']}"}
            Path(tmp, "subiquity_echo.7").write_text("policy-rc.d returned 101, not running 'restart ssh.socket'\n"
                                                   "install: No such file or directory\n  running sh /cdrom/jiris/screen.sh failed\n")
            for event, shown in (
                ("subiquity/Install/install: Failed to use fsimage: 'a.squashfs'", "Failed to use fsimage: 'a.squashfs'"),
                # Our script says more than the event about it.
                ("subiquity/Install/install: Command execution failure: ['late.sh']", "install: No such file or directory"),
                # A command of the installer. The last line of mount does not say what is wrong.
                ("subiquity/Install/install: Unexpected error while running command.\nCommand: ['mount', 'a.squashfs']\n"
                 "Exit code: 32\nStderr: mount: /tmp/a: bad superblock on /dev/loop7, or other error.\n"
                 "       dmesg(1) may have more information after failed mount system call.\n        ",
                 "mount: /tmp/a: bad superblock on /dev/loop7, or other error."),
            ):
                with self.subTest(event=event):
                    Path(tmp, "subiquity_event.7").write_text(events.format(event))
                    text = self.draw(("step", "2"), ("failed",), **env)
                    self.assertIn(f"last error was:\n\n  {shown}\n", re.sub(r" +\n", "\n", text))

    def test_a_failure_keeps_the_screen_of_a_stop(self):
        self.assertIn("NO DISK", self.draw(("step", "1"), ("stop", "NO-DISK", "NO DISK", "None."), ("failed",)))

    def test_the_ubuntu_step_says_what_it_does(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            for name, size in (("", 1200), (".ubuntu-server", 160), (".ubuntu-server.installer", 900)):
                with open(tmp / f"ubuntu-server-minimal{name}.squashfs", "wb") as file:
                    file.truncate(size * 10**6)
            env = {"PATH": f"{tmp}:{os.environ['PATH']}", "STATE": str(tmp), "CASPER": str(tmp), "MOUNTS": str(tmp / "mounts")}

            def detail(mounts, rsync, used=0):
                (tmp / "mounts").write_text(mounts)
                for name, script in (("pgrep", f"exit {0 if rsync else 1}"), ("df", f"echo; echo /dev/x 9 {used * 10**6 // 1024} 9 1% /target")):
                    (tmp / name).write_text(f"#!/bin/sh\n{script}\n")
                    (tmp / name).chmod(0o755)
                return subprocess.run(["sh", str(STICK / "screen.sh"), "detail"], env=env, check=True, capture_output=True, text=True).stdout
            target = "/dev/mapper/a /target ext4 rw 0 0\n"
            before = detail("", False)
            self.assertEqual(detail(target, False), before)
            self.assertIn("1.7 of about 2.7 GB", detail(target, True, 1700))  # not the files of the installer itself
            self.assertIn("5.0 of about 5.0 GB", detail(target, True, 5000))
            self.assertNotEqual(detail(target, False), before)

    def test_every_line_fits_on_a_screen_of_80_columns(self):
        long = "word " * 60
        for calls in ([("step", str(n))] for n in range(1, 5)), ([("step", "1"), ("stop", "A", "T", long, long, "If " + long)],):
            for call in calls:
                self.assertLessEqual(max(map(len, self.draw(*call).splitlines())), 80)
        # The cut must not leave half of a letter, wherever it falls.
        for model in ("Example NVMe SSD 1TB with Heat Sink", "é" * 60, "x" + "é" * 60):
            for step in "234":
                text = self.draw(("step", step), disk=f"/dev/nvme0n1 (931.5G {model})")
                self.assertLessEqual(max(map(len, text.splitlines())), 80)
                self.assertIn("Install Ubuntu on /dev/nvme0n1 (931.5G ", text)
        self.assertIn("1TB with He...\n", self.draw(("step", "2"), disk="/dev/nvme0n1 (931.5G Example NVMe SSD 1TB with Heat Sink)"))


class StorageTests(unittest.TestCase):
    """Exercise first-boot allocation with a simulated volume group after swap."""

    def allocate(self, free, existing=""):
        script = r"""
set -euo pipefail
. "$1"
PATH=/nonexistent  # Never run a real disk tool, even if the installer changes.
vg=ubuntu-vg-1  # storage() looks it up
vg_gib() { echo "$remaining"; }
lvs() { [[ " $existing " == *" ${1#"$vg/"} "* ]]; }
lvcreate() {
    echo "$@"
    if [[ $3 == data ]]; then remaining=$((remaining - ${5%g})); fi
}
make_data_volumes
"""
        result = subprocess.run(
            ["bash", "-c", script, "storage", STICK / "root/usr/local/lib/jiris/storage.sh"],
            env={"remaining": str(free), "existing": existing}, text=True, capture_output=True,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout.splitlines()

    RECORDINGS = "-y -n recordings -l 100%FREE ubuntu-vg-1"

    def test_the_settings_get_a_small_volume_and_recordings_the_rest(self):
        for free, size in ((20, 4), (64, 4), (400, 25), (4000, 64)):
            self.assertEqual(self.allocate(free), [f"-y -n data -L {size}g ubuntu-vg-1", self.RECORDINGS])

    def test_a_retry_adds_only_what_is_missing(self):
        self.assertEqual(self.allocate(192, existing="data"), [self.RECORDINGS])
        self.assertEqual(self.allocate(0, existing="data recordings"), [])

    def test_the_names_of_the_volumes_fit_into_an_xfs_label(self):
        text = (STICK / "root/usr/local/lib/jiris/storage.sh").read_text()
        names = re.search(r"for name in ([a-z ]+); do", text)[1].split()
        self.assertIn('mkfs.xfs -L "$name" ', text)
        self.assertLessEqual(max(map(len, names)), 12)

    def test_the_recorder_never_gets_the_rights_of_a_login_user(self):
        script = r"""
set -euo pipefail
. "$1"
PATH=/nonexistent
id() { [[ -n $entry ]] || return 1; [[ $1 != -u ]] || echo "$uid"; }
getent() { echo "$entry"; }
useradd() { entry=jiris:x:999:999::/srv/jiris:/usr/sbin/nologin uid=999; echo "$@"; }
make_user
"""
        for uid, shell, good in (("", "", True), ("999", "/usr/sbin/nologin", True), ("1000", "/bin/bash", False),
                                 ("999", "/bin/bash", False), ("1001", "/usr/sbin/nologin", False)):
            entry = uid and f"jiris:x:{uid}:{uid}::/x:{shell}"
            done = subprocess.run(["bash", "-c", script, "storage", STICK / "root/usr/local/lib/jiris/storage.sh"],
                                  env={"entry": entry, "uid": uid}, text=True, capture_output=True)
            self.assertEqual(done.returncode == 0, good, (uid, shell, done.stderr))
            self.assertEqual("--system" in done.stdout, not uid)

    def test_swap_is_at_most_an_eighth_of_the_disk_and_a_file_where_the_system_has_room(self):
        script = r"""
. "$1"
PATH=/nonexistent
vg=ubuntu-vg-1
vg_gib() { echo "$group_gib"; }
root_gib() { echo "$((group_gib < 200 ? group_gib / 2 : 100))"; }
awk() { echo "$ram_gib"; }
lvs() { return 1; }
lvcreate() { echo "$@"; }
blkid() { [[ $* == *swap.img ]] || echo swap; }
fallocate() { echo "$@"; }
chmod() { :; }
mkswap() { :; }
make_swap
echo "$swap"
"""
        for disk, ram, size, file in ((30, 8, 3, False), (61, 8, 7, False), (126, 8, 8, True), (235, 64, 16, True), (1800, 4, 4, True)):
            with self.subTest(disk=disk, ram=ram):
                result = subprocess.run(
                    ["bash", "-c", script, "storage", STICK / "root/usr/local/lib/jiris/storage.sh"],
                    env={"group_gib": str(disk), "ram_gib": str(ram)}, text=True, capture_output=True)
                self.assertEqual(result.stdout, f"-l {size}g /swap.img\n/swap.img\n" if file else
                                 f"-y -n swap -L {size}g ubuntu-vg-1\n/dev/ubuntu-vg-1/swap\n", result.stderr)


class FirstBootTests(unittest.TestCase):
    def test_every_pc_gets_a_name(self):
        text = (STICK / "root/usr/local/sbin/jiris-firstboot").read_text()
        name = "name() {" + text.split("\nname() {", 1)[1].split("\n}\n", 1)[0] + "\n}\n"
        script = "set -euo pipefail\nhostnamectl() { echo $2; }\nsed() { :; }\nsystemctl() { :; }\n" + name.replace("/sys/class/net", "$PWD/net") \
            .replace("/etc/machine-id", "machine-id").replace("/etc/hosts", "hosts") + "name"
        for cards, host in ((("enp1s0", "wlp2s0", "enx00aa"), "jiris-0001"), (("wlp2s0", "enx00aa"), "jiris-0002"),
                            (("eth0", "enx00aa"), "jiris-0003"), (("enx00aa", "lo"), "jiris-0004"), (("lo",), "jiris-cdef")):
            with self.subTest(cards=cards), tempfile.TemporaryDirectory() as tmp:
                Path(tmp, "machine-id").write_text("0123456789abcdef\n")
                Path(tmp, "net").mkdir()
                for number, card in enumerate(("enp1s0", "wlp2s0", "eth0", "enx00aa", "lo"), 1):
                    if card in cards:
                        Path(tmp, "net", card).mkdir()
                        Path(tmp, "net", card, "address").write_text(f"02:00:00:00:00:{number:02}\n")
                result = subprocess.run(["bash", "-c", script], cwd=tmp, text=True, capture_output=True, env={
                    "JIRIS_HOSTNAME": "", "JIRIS_HOSTNAME_PREFIX": "jiris", "JIRIS_LOCK_PASSWORD": "0", "PATH": os.environ["PATH"]})
                self.assertEqual(result.stdout.strip(), host, result.stderr)

    def test_a_blocked_website_stops_only_its_own_step(self):
        text = (STICK / "root/usr/local/sbin/jiris-firstboot").read_text()
        steps = text.split("\nfinished=()", 1)[1].split("\n# JIRIS_HOSTNAME, else", 1)[0]
        script = "set -Eeuo pipefail\nstate=$PWD\nagetty() { :; }\nfinished=()" + \
            steps.replace("/usr/local/lib/jiris/console", ":") + r"""
good() { echo fine; }
blocked() { echo "curl: (6) Could not resolve host: example.com" >&2; false; echo "after the error"; }
sync() { [[ -e good.done ]] || touch good.synced; }  # before the stamp, for a power cut
finished=(start)  # the Bash of macOS cannot expand an empty array
try_step blocked "installing a (slow)"
try_step good "installing b (slow)"
echo "finished: ${finished[*]}"
echo "failed: ${failed[*]}: $(last_line "${failed[0]}")"
step blocked "installing a"
echo "after the error"
"""
        with tempfile.TemporaryDirectory() as tmp:
            result = subprocess.run(["bash", "-c", script], cwd=tmp, text=True, capture_output=True)
            self.assertTrue(Path(tmp, "good.done").exists())
            self.assertTrue(Path(tmp, "good.synced").exists())
            self.assertFalse(Path(tmp, "blocked.done").exists())
        reason = "curl: (6) Could not resolve host: example.com"
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("after the error", result.stdout)
        self.assertIn(f"finished: start installing b\nfailed: blocked: {reason}\n", result.stdout, result.stderr)
        self.assertTrue(result.stdout.endswith(f"jiris: blocked failed, retrying in 20 s: {reason}\n"), result.stdout)

    def test_failed_steps_are_tried_again_for_10_minutes(self):
        text = (STICK / "root/usr/local/sbin/jiris-firstboot").read_text()
        start = "\n[[ -e $state/retry ]]"
        block = start + text.split(start, 1)[1].split("\nfinished=()", 1)[0]
        script = "set -euo pipefail\nstate=$PWD\nstatus() { echo $1; }\nlast_line() { :; }\nfailed=($names)\n" + block
        for names, minutes, done in (("app", 0, False), ("app", 9, False), ("app", 11, True), ("", 0, True)):
            with self.subTest(names=names, minutes=minutes), tempfile.TemporaryDirectory() as tmp:
                if minutes:
                    Path(tmp, "retry").touch()
                    os.utime(Path(tmp, "retry"), (time.time() - minutes * 60,) * 2)
                result = subprocess.run(["bash", "-c", script], cwd=tmp, text=True, capture_output=True,
                                        env={"names": names, "PATH": os.environ["PATH"]})
                self.assertEqual((result.returncode, Path(tmp, "done").exists(), Path(tmp, "retry").exists()),
                                 (0, True, False) if done else (1, False, True), result.stderr)

    def test_a_name_with_the_word_incomplete_does_not_make_the_ready_screen_yellow(self):
        console = (STICK / "root/usr/local/lib/jiris/console").read_text() \
            .replace("/etc/issue.d", "issue.d").replace("/usr/local/lib/jiris/release", "echo test")
        rest = "ssh sam@incomplete-box (no Tailscale key on the stick: local network only)"
        for status, title in (
                (f"ready: {rest}", "42m  READY "),
                ("ready: ssh sam@box (Tailscale not joined: invalid key)", "43m  READY, BUT SOMETHING IS MISSING "),
                (f"incomplete, app failed (see /var/lib/jiris/app.log): {rest}", "43m  READY, BUT SOMETHING IS MISSING ")):
            with self.subTest(status=status), tempfile.TemporaryDirectory() as tmp:
                subprocess.run(["bash", "-c", console, "console", status], cwd=tmp, check=True)
                self.assertIn(title, Path(tmp, "issue.d/jiris.issue").read_text())

    def test_the_login_screen_counts_all_steps(self):
        text = (STICK / "root/usr/local/sbin/jiris-firstboot").read_text()
        console = (STICK / "root/usr/local/lib/jiris/console").read_text()
        steps = re.findall(r'^(?:try_)?step \w+ "', text, re.M)
        self.assertEqual(int(re.search(r"^steps=(\d+)", console, re.M)[1]), len(steps))

    def test_an_installed_pc_gets_the_new_packages_once(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp, "path")
            path.mkdir()
            for name, text in {"dpkg-query": '[ "$4" = new ] && ! [ -e new ] || echo installed',
                               "apt-get": 'echo "$@" >>log; [ -z "$FAIL" ] || exit 1; case "$*" in *install*) touch new ;; esac',
                               "systemctl": '[ "$1" = show ] || echo systemctl "$@" >>log'}.items():  # show: of the tunnel
                (path / name).write_text(f"#!/bin/sh\n{text}\n")
                (path / name).chmod(0o755)
            Path(tmp, "list").write_text("base_packages=(old new)\n")
            script = (STICK / "root/usr/local/sbin/jiris-packages").read_text()
            script = script.replace("/usr/local/lib/jiris/packages.sh", f"{tmp}/list").replace("/var/lib/jiris/packages.installed", f"{tmp}/stamp")

            def run(**env):
                Path(tmp, "log").write_text("")
                done = subprocess.run(["bash", "-c", script], cwd=tmp, env={"PATH": f"{path}:{os.environ['PATH']}", "FAIL": "", **env}, capture_output=True)
                return done.returncode, Path(tmp, "log").read_text().splitlines()
            self.assertEqual(run(FAIL="1"), (1, ["update"]))  # no internet: again in an hour
            self.assertEqual(run(), (0, ["update", "-y --no-remove install new", "systemctl try-restart --no-block jiris-detect.service"]))
            Path(tmp, "new").unlink()  # the owner removed it
            self.assertEqual(run(), (0, []))

    def test_the_recorder_gets_the_secrets_of_the_stick_and_nobody_else(self):
        text = (STICK / "root/usr/local/sbin/jiris-firstboot").read_text()
        hand_over = "hand_over() {" + text.split("\nhand_over() {", 1)[1].split("\n}\n", 1)[0] + "\n}\n"
        script = """set -Eeuo pipefail
mountpoint() { [[ -e mounted ]]; }
sync() { :; }
install() { [[ "$1 $2 $3 $4" == "-o jiris -g jiris" ]] && command install "${@:5}"; }
""" + hand_over.replace("/etc/jiris", "$PWD/etc").replace("/srv/jiris/data", "$PWD/data") + "hand_over\necho done\n"
        with tempfile.TemporaryDirectory() as tmp:
            for folder in ("etc", "data"):
                Path(tmp, folder).mkdir()
            for name in ("pairing-code", "initial-settings.json"):
                Path(tmp, "etc", name).write_text(name)

            def run():
                return subprocess.run(["bash", "-c", script], cwd=tmp, text=True, capture_output=True).stdout
            self.assertEqual(run(), "")  # the disk is not there yet, so nothing moves
            self.assertEqual(len(list(Path(tmp, "etc").iterdir())), 2)
            Path(tmp, "mounted").touch()
            for _ in range(2):  # and again after a power cut
                self.assertEqual(run(), "done\n")
                self.assertEqual(list(Path(tmp, "etc").iterdir()), [])
                for name in ("pairing-code", "initial-settings.json"):
                    self.assertEqual(Path(tmp, "data", name).read_text(), name)
                    self.assertEqual(Path(tmp, "data", name).stat().st_mode & 0o777, 0o600)


if __name__ == "__main__":
    unittest.main()
