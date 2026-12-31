#!/usr/bin/env bash
# The full install test. Run it before you flash a stick.
#
#   tests/vm-install.sh            build a stick, install a PC with it, then check that PC
#   tests/vm-install.sh check      only check again, from a copy of the disk after the last install
#
# The install: builds an ISO from this checkout with umask 077 and made-up settings, and installs it in
# a VM from a virtual USB drive. The VM starts with a wrong hardware clock, and NTP and NTS are blocked,
# so chrony cannot fix it first. The VM has no Tailscale key.
#
# The checks: services, storage, secrets, the first settings, pairing, the command jiris, a camera
# that records and sees a person, the tunnel switch, a power cut, and updates from a server on this
# computer that plays GitHub: a good release, going back, one with a wrong signature, one without a
# working detector, one that does not start, and a power cut in the middle.
#
# The ISO never gets real credentials: build.sh runs with a clean environment.
#   VM_WORK          folder for about 30 GB. Default: ~/.cache/jiris-vm/run. It is deleted first
#   BASE_ISO         the Ubuntu ISO, when you have it already
#   RTC_OFFSET       hardware clock error (default "+400 days", so TLS
#                    certificates look expired. Try "+7 hours" too)
#   VM_MEMORY        default 6G
#   JIRIS_LAYER      a package layer to test (stick/layer.sh)
# Needs KVM, passwordless sudo, qemu-system-x86, qemu-utils, ovmf, xorriso and the tools of bin/bundle.
# The time block is a firewall rule for this user, removed at exit.
set -euo pipefail
umask 077
root=$(cd "$(dirname "$0")/.." && pwd)
work=${VM_WORK:-$HOME/.cache/jiris-vm/run}
ssh_port=${VM_SSH_PORT:-2222}
api_port=${VM_API_PORT:-2280}
web_port=${VM_WEB_PORT:-2281}
camera_port=${VM_CAMERA_PORT:-2282}
camera_login='tester:p@ss:w/rd' # internal/testcam
camera_password=${camera_login#*:}
# A person, from the COCO pictures (CC BY). It is not in this repo.
picture=http://images.cocodataset.org/val2017/000000374369.jpg
picture_sha256=96c613c64bc275eabd73b24f2ffccc4b022c85df8c9384054d54d3af4e7f11a5
# The certificate is the recorder's own. A phone knows its fingerprint, and check_pc compares it.
api=https://127.0.0.1:$api_port/api/v1
version=$(sed -n 's/^version=//p' "$root/VERSION")
next() { echo "${version%.*}.$((${version##*.} + $1))"; } # the version after this one, and so on
say() { printf '%3d:%02d  %s\n' $((SECONDS / 60)) $((SECONDS % 60)) "$*"; }
fail() { echo "vm-install: FAIL: $*" >&2; exit 1; }
[[ -w /dev/kvm ]] || fail "no access to /dev/kvm"

vm='' web='' camera=''
block_time() { # -I to block, -D to unblock
  local fw
  for fw in iptables ip6tables; do
    sudo -n "$fw" -w "$1" OUTPUT -m owner --uid-owner "$(id -u)" -p udp --dport 123 -j REJECT
    sudo -n "$fw" -w "$1" OUTPUT -m owner --uid-owner "$(id -u)" -p tcp --dport 4460 -j REJECT
  done
}
trap '[[ -z $vm ]] || kill $vm 2>/dev/null || true; [[ -z $web ]] || kill $web 2>/dev/null || true
  [[ -z $camera ]] || kill $camera 2>/dev/null || true
  block_time -D 2>/dev/null || true' EXIT

box() { ssh -F "$work/ssh_config" jiris-vm "$@"; }

start_vm() { # <disk> [<qemu option>...]
  local disk=$1
  shift
  qemu-system-x86_64 -enable-kvm -machine q35 -cpu host -smp 6 -m "${VM_MEMORY:-6G}" -display none \
    -drive if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.fd \
    -drive if=pflash,format=raw,file="$work/vars.fd" \
    -drive if=none,id=disk,format=qcow2,discard=unmap,file="$disk" \
    -device nvme,drive=disk,serial=jiristest,bootindex=1 \
    -netdev user,id=lan,hostfwd=tcp:127.0.0.1:"$ssh_port"-:22,hostfwd=tcp:127.0.0.1:"$api_port"-:8481 \
    -device virtio-net-pci,netdev=lan \
    -serial file:"$work/serial.log" -monitor unix:"$work/monitor",server=on,wait=off "$@" &
  vm=$!
}
power_button() {
  python3 - "$work/monitor" <<'PY' || fail "cannot press the power button"
import socket, sys
monitor = socket.socket(socket.AF_UNIX)
monitor.settimeout(30)
monitor.connect(sys.argv[1])
# Wait for the prompt after the command too. QEMU 8.2 can lose a command when the client leaves early.
for command in (b"", b"system_powerdown\n"):
    monitor.sendall(command)
    text = b""
    while not text.endswith(b"(qemu) "):
        data = monitor.recv(4096)
        assert data, "QEMU closed the monitor"
        text += data
PY
  local deadline=$((SECONDS + 180)) # as long as Proxmox waits
  while kill -0 $vm 2>/dev/null; do
    ((SECONDS < deadline)) || fail "the power button does not turn the VM off"
    sleep 1
  done
  wait $vm || fail "the VM did not turn off cleanly"
  vm=
}
power_cut() {
  kill -9 $vm
  wait $vm 2>/dev/null || true
  vm=
}
health() { curl -kfsS -m 5 "$api/health" 2>/dev/null; }
wait_healthy() { # <version> <seconds>
  local deadline=$((SECONDS + $2)) now=''
  until now=$(health) && [[ $(jq -r '"\(.ok) \(.version)"' <<<"$now") == "true $1" ]]; do
    kill -0 $vm 2>/dev/null || fail "the VM stopped"
    ((SECONDS < deadline)) || fail "the recorder is not healthy with version $1. It says: ${now:-nothing}"
    sleep 1
  done
  say "health: $now"
}

# The VM reaches this computer at the second address of QEMU's network, which is always the same.
host_address() { printf '10.0.2.%d' 2; }
# Someone walks in from the right, stands there for 4 seconds, and is away for 10.
start_camera() {
  curl -fsS -o "$work/person.jpg" "$picture"
  echo "$picture_sha256  $work/person.jpg" | sha256sum -c --quiet
  (cd "$root" && go build -o "$work/camera" ./tests/camera)
  "$work/camera" "127.0.0.1:$camera_port" -re -f lavfi -i color=c=0x506050:s=640x480:r=10 -loop 1 -i "$work/person.jpg" -filter_complex \
    "[0:v]noise=alls=6:allf=t[b];[1:v]crop=230:400:190:10,scale=276:480,fps=10[p];[b][p]overlay=x='if(lt(mod(t,20),10),max(180,640-80*mod(t,20)),700)':y=0" \
    >"$work/camera.log" 2>&1 &
  camera=$!
}
recorded() { # <seconds since 1970> [<until>]: what the box has from then until now
  ask "$api/timeline?camera=door&from=$(date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ)&to=$(date -u -d "@${2:-$(date +%s)}" +%Y-%m-%dT%H:%M:%SZ)" | python3 -c '
import json, sys
from datetime import datetime
start, end = (datetime.fromtimestamp(int(a)).astimezone() for a in sys.argv[1:])
parts = sorted((max(start, datetime.fromisoformat(r["from"])), min(end, datetime.fromisoformat(r["to"]))) for t in json.load(sys.stdin) for r in t["recorded"])
gaps = [(b[0] - a[1]).total_seconds() for a, b in zip(parts, parts[1:])]
total = sum((b - a).total_seconds() for a, b in parts)
print(f"{total:.0f} s recorded, " + (f"the longest gap has {max(gaps):.1f} s" if gaps else "no gap of 2 s or more"))' "$1" "${2:-$(date +%s)}"
}

export_video() { # <times as fast> [<from> <to>]: a part of the recordings as a file. Default: the last 20 seconds
  local from=${2:-$(($(date +%s) - 25))} to=${3:-$(($(date +%s) - 5))} id file=$work/export-$1.mp4 deadline=$((SECONDS + 60)) state=working
  id=$(jq -n --argjson fast "$1" --argjson from "$from" --argjson to "$to" '{camera_id: "door", timelapse: $fast, from: ($from | todate), to: ($to | todate)}' |
    ask -d @- "$api/exports" | jq -r .id)
  while [[ $state == working ]] && ((SECONDS < deadline)); do
    sleep 1
    state=$(ask "$api/exports/$id" | jq -r .state)
  done
  [[ $state == ready ]] || fail "the export with $1x is $state: $(ask "$api/exports/$id" | jq -c .)"
  ask -o "$file" "$api/exports/$id/file"
  say "export with $1x: $(ffprobe -v error -show_entries stream=codec_name,width,height:format=duration -of csv=p=0 "$file" | paste -sd' ')"
  [[ -z $(ffmpeg -v error -i "$file" -f null - 2>&1 | tee "$work/ffmpeg.log") ]] || fail "the export with $1x does not play: $(head -n 3 "$work/ffmpeg.log")"
}

# Makes another release from one: new number, one new system file, and with "broken" a recorder, with
# "blind" a detector that ends at once.
remake() { # <bundle> <version> <out> [broken|blind]
  local tmp
  tmp=$(mktemp -d -p "$work")
  tar --zstd -xpf "$1" -C "$tmp" # with the modes of the release, not those of our umask
  jq --arg v "$2" '.version = $v' "$tmp/manifest.json" >"$tmp/m" && mv "$tmp/m" "$tmp/manifest.json"
  echo "from $2" >"$tmp/system/etc/jiris/vm-test"
  if [[ ${4:-} == broken ]]; then
    printf '#!/bin/sh\necho "this release is broken" >&2\nexit 1\n' >"$tmp/bin/jirisd"
  fi
  if [[ ${4:-} == blind ]]; then
    printf '#!/bin/sh\nexit 1\n' >"$tmp/detector/bin/jiris-detect"
  fi
  tar --zstd -cf "$3" -C "$tmp" .
  rm -rf "$tmp"
}
answers() { # one number for each answer of the recorder: the milliseconds since the one before
  local last now
  last=$(date +%s%3N)
  while sleep 0.1; do
    if health >/dev/null; then now=$(date +%s%3N); echo $((now - last)); last=$now; fi
  done
}
settled() { # the updater checks the health for some seconds after the switch
  box 'timeout 60 sh -c "sleep 1; while systemctl is-active -q jiris-update-now jiris-update-rollback || sudo jiris-update status | grep -q pending; do sleep 1; done"' ||
    fail "the updater does not end"
}
release() { # <bundle> <version>: what bin/publish uploads, with a key that exists only for this test
  mkdir -p "$work/web"
  rm -f "$work"/web/*
  cp "$1" "$work/web/app.tar.zst"
  ssh-keygen -q -Y sign -f "$work/release-key" -n jiris-release "$work/web/app.tar.zst"
  jq -n --arg v "$2" --arg h "$(sha256sum <"$work/web/app.tar.zst" | cut -d' ' -f1)" '{version: $v, sha256: $h, notes: "test"}' \
    >"$work/web/release.json"
}

install_pc() {
  rm -rf "$work"
  mkdir -p "$work"
  ssh-keygen -q -t ed25519 -N "" -C test -f "$work/id"
  ssh-keygen -q -t ed25519 -N "" -C test -f "$work/release-key"
  git -C "$root" rev-parse HEAD >"$work/commit" # somebody may commit while this runs
  # Not in the clean environment below, where Go would download everything again.
  "$root/bin/bundle" "$version" "$work/app.tar.zst"
  "$root/bin/bundle" "$(next 1)" "$work/next.tar.zst" &
  "$root/bin/bundle" "$(next 2)" "$work/after.tar.zst"
  wait $!
  jq -n --arg u "${camera_login%%:*}" --arg p "$camera_password" --arg a "$(host_address):$camera_port" \
    '{cameras: [{id: "door", name: "Door", username: $u, password: $p, main: {url: "rtsp://\($a)/live"}}]}' >"$work/setup.json"
  head -c 60 /dev/zero | tr '\0' e >"$work/tunnel-token"
  env -i HOME="$work" PATH="$PATH" JIRIS_HOME="$work/keys" SSH_KEYS_FILE="$work/id.pub" BASE_ISO="${BASE_ISO:-}" \
    JIRIS_USER=tester JIRIS_HOSTNAME=jiris-vm JIRIS_NAME="Test Box" JIRIS_TIMEZONE=America/Los_Angeles \
    JIRIS_SETUP="$work/setup.json" GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" \
    JIRIS_APP="$work/app.tar.zst" OUT_ISO="$work/jiris.iso" JIRIS_LAYER="${JIRIS_LAYER:-}" \
    EXTRA_CMDLINE="console=tty0 console=ttyS0" "$root/stick/build.sh" >"$work/build.log" 2>&1 ||
    { tail -n 20 "$work/build.log"; fail "build.sh failed"; }
  tail -n 12 "$work/build.log"
  [[ $(stat -c %a "$work/jiris.pairing-link") == 600 ]] || fail "others can read the pairing link"

  echo "jiris-vm $(cut -d' ' -f1,2 "$work/keys/ssh_host_ed25519_key.pub")" >"$work/known_hosts"
  cat >"$work/ssh_config" <<CONFIG
Host jiris-vm
  HostName 127.0.0.1
  Port $ssh_port
  User tester
  HostKeyAlias jiris-vm
  IdentityFile "$work/id"
  IdentitiesOnly yes
  UserKnownHostsFile "$work/known_hosts"
  BatchMode yes
  ConnectTimeout 10
  ServerAliveInterval 10
  LogLevel ERROR
CONFIG
  block_time -I
  qemu-img create -q -f qcow2 "$work/disk.qcow2" 256G
  cp /usr/share/OVMF/OVMF_VARS_4M.fd "$work/vars.fd"
  say "the VM starts from the stick"
  start_vm "$work/disk.qcow2" -drive if=none,id=usb,format=raw,readonly=on,file="$work/jiris.iso" \
    -device qemu-xhci -device usb-storage,drive=usb,removable=on,bootindex=2 \
    -rtc base="$(date -u -d "${RTC_OFFSET:-+400 days}" +%Y-%m-%dT%H:%M:%S)"

  # First boot reboots at the end. Its unit is then skipped (ConditionResult=no).
  local deadline=$((SECONDS + 5400)) last='' now source error
  until [[ $(box 'systemctl show -p ConditionResult --value jiris-firstboot; test -e /var/lib/jiris/done && echo done' 2>/dev/null) == $'no\ndone' ]]; do
    kill -0 $vm 2>/dev/null || fail "the VM stopped"
    now=$(box "sed -n 's/^  jiris: //p' /etc/issue.d/jiris.issue" 2>/dev/null || true)
    [[ -z $now || $now == "$last" ]] || say "$now"
    last=${now:-$last}
    ((SECONDS < deadline)) || fail "not ready after 90 minutes. Last status: $last"
    sleep 5
  done
  say "first boot is done, and the PC restarted"

  echo "== clocks"
  # Time servers are still blocked, so only first boot can have set these clocks.
  for source in 'date +%s' 'cat /sys/class/rtc/rtc0/since_epoch'; do
    error=$(($(box "$source") - $(date +%s)))
    echo "$source: $error s"
    ((error >= -5 && error <= 5)) || fail "the clock is $error s wrong"
  done
  # Now chrony may work. If not, this boot waits 3 minutes for it.
  block_time -D
  box 'sudo systemctl restart chrony; timeout 300 systemctl is-system-running --wait' || true
  box 'journalctl -b all -o short-iso --no-pager' >"$work/journal.log" || true
  box "journalctl -b all -u jiris-firstboot -o cat | grep 'jiris: clock was'" || fail "first boot did not correct the clock"
  # With no time server, first boot must not wait for chrony. The boots after it do.
  box '! journalctl -b -1 -u chrony-wait -o cat | grep Starting && journalctl -b -u chrony-wait -o cat | grep Starting' ||
    fail "chrony-wait ran in first boot, or not after it"
  box 'chronyc waitsync 30 >/dev/null; chronyc -N sources
    chronyc -c -N sources | awk -F, "\$3 == \"time.cloudflare.com\" && \$6 > 0 { ok = 1 } END { exit !ok }"' ||
    fail "chrony got no time from Cloudflare"

  echo "== version"
  box cat /etc/issue.d/jiris.issue | tee "$work/issue"
  grep -q 'jiris: ready: ' "$work/issue" || fail "first boot did not end with ready"
  box cat /var/lib/jiris/history.jsonl | tee "$work/history.jsonl"
  # One line, with this commit and build. The VM started with a wrong clock, so the
  # time is right only if first boot corrected it.
  python3 - "$work/history.jsonl" "$(<"$work/commit")" "$(box cat /etc/jiris/build-id)" <<'PY' || fail "the first line of the history is wrong"
import json, sys
from datetime import datetime, timezone
(text,), commit, build = open(sys.argv[1]).read().splitlines(), *sys.argv[2:]
line = json.loads(text)
age = (datetime.now(timezone.utc) - datetime.fromisoformat(line["time"].replace("Z", "+00:00"))).total_seconds()
print(f"written {age / 60:.0f} minutes ago")
assert (line["kind"], line["commit"], line["build"]) == ("install", commit, build)
assert 0 < age < 5400
PY
  local release_name
  release_name=$("$root/stick/root/usr/local/lib/jiris/release" "$work/history.jsonl")
  grep -qxF "jiris $release_name" "$work/issue" || fail "the console does not show $release_name"
  echo exit | box -tt >"$work/login" 2>&1 || true
  grep -F "jiris $release_name" "$work/login" || fail "the SSH login does not show $release_name"

  echo "== power button" # This is how Proxmox and Incus stop a VM.
  power_button
  cp "$work/vars.fd" "$work/vars-installed.fd"
  say "installed. The disk: $(du -h "$work/disk.qcow2" | cut -f1)"
}

check_pc() {
  [[ -s $work/disk.qcow2 && -s $work/vars-installed.fd ]] || fail "there is no install in $work"
  rm -f "$work/check.qcow2"
  qemu-img create -q -f qcow2 -b "$work/disk.qcow2" -F qcow2 "$work/check.qcow2"
  cp "$work/vars-installed.fd" "$work/vars.fd"
  start_camera
  start_vm "$work/check.qcow2"
  wait_healthy "$version" 180
  box 'curl -fsS http://127.0.0.1:8480/api/v1/health; echo'

  echo "== services"
  box 'timeout 120 systemctl is-system-running --wait >/dev/null || true
    systemctl is-active jirisd jiris-detect jiris-apply jiris-update.timer jiris-firewall net-watchdog.timer
    systemctl is-enabled jirisd jiris-detect jiris-apply.service jiris-update-recover.service' || fail "a service does not run"
  # There is no release on GitHub before the first one, so only this one may fail.
  local bad
  bad=$(box 'systemctl --failed --no-legend --plain' | awk '{ print $1 }' | grep -vx jiris-update.service || true)
  [[ -z $bad ]] || fail "failed: $bad"
  box 'ps -o user:12,args -C jirisd; sudo ss -Hltnp | awk "{ print \$4, \$6 }"'
  [[ $(box 'ps -o user= -C jirisd') == jiris ]] || fail "the recorder has the wrong user"
  box 'journalctl -b -u jirisd -o cat --no-pager | tail -n 5; systemd-analyze security jirisd jiris-tunnel --no-pager 2>/dev/null | tail -n 1' || true

  echo "== file modes"
  # Every file from root/ must be readable by the login user, and the updater's copy by the recorder.
  (cd "$root" && git ls-files stick/root | sed 's|^stick/root||') >"$work/files"
  bad=$(box 'while read -r f; do [ -r "$f" ] || echo "$f"; done' <"$work/files")
  [[ -z $bad ]] || fail "not readable by the login user: $bad"
  box 'stat -c "%a %U %n" /var/lib/jiris/history.jsonl; ! sudo sh -c ": >/var/lib/jiris/history.jsonl" 2>/dev/null' || fail "the history can be overwritten"
  bad=$(box 'sudo find /etc/jiris \( -name pairing-code -o -name initial-settings.json -o -name tailscale-authkey \)')
  [[ -z $bad ]] || fail "a secret of the stick is still there: $bad"
  box 'sudo stat -c "%a %U %n" /srv/jiris/data/pairing-code; sudo ls /srv/jiris/data; ! sudo ls /srv/jiris/data | grep initial-settings' ||
    fail "the recorder did not take the first settings"
  ! grep -qF "$camera_password" "$work/build.log" "$work/journal.log" || fail "the password of a camera is in a log"
  [[ -z $(box "sudo journalctl -b all -o cat --no-pager | grep -F $camera_password | grep -v 'COMMAND='") ]] || fail "the password of a camera is in the journal"
  [[ -z $(box 'sudo find /srv/jiris/data -perm /o+rwx ! -type l') ]] || fail "others can read the data of the recorder"

  echo "== kernel and packages"
  # The box runs the kernel that apt tracks, so kernel updates reach it.
  box 'uname -r; dpkg-query -W -f "\${Depends}" linux-image-generic-hwe-26.04-edge | grep -q "linux-image-$(uname -r)"' ||
    fail "the running kernel is not the one apt updates"
  box 'v=$(ls /boot/vmlinuz-7.0.* | sort -V | tail -n 1 | sed "s|.*/vmlinuz-||") && echo "$v" && test -s "/boot/initrd.img-$v" &&
    sudo grep -q "menuentry .Ubuntu, with Linux $v. " /boot/grub/grub.cfg' || fail "there is no Linux 7.0 to go back to"
  box 'test -z "$(dpkg --audit)" && sudo apt-get check -qq && test ! -e /usr/sbin/policy-rc.d &&
    ! dpkg-query -W -f "\${Package} \${db:Status-Status}\n" snapd kdump-tools 2>/dev/null | grep " installed"' || fail "the packages are not right"
  box 'cloudflared --version; apt-cache policy cloudflared | sed -n 1,6p
    apt-cache policy cloudflared | grep -A 1 -E "^ \*\*\* .* 500$" | grep -q " -10 https://pkg.cloudflare.com/cloudflared any/main"' || fail "cloudflared is not from Cloudflare"
  box 'sudo unattended-upgrade --dry-run --debug 2>&1 | grep -m 1 "Allowed origins are" | tr "," "\n" | grep cloudflared' ||
    fail "unattended-upgrades does not update cloudflared"

  echo "== storage"
  box 'findmnt -o TARGET,SOURCE,FSTYPE,OPTIONS -R / -t ext4,xfs; df -h / /srv/jiris/data /srv/jiris/recordings; swapon --show; stat -c "%a %U:%G %n" /srv/jiris/data /srv/jiris/recordings'
  box 'set -e
    test "$(findmnt -no FSTYPE /srv/jiris/recordings)" = xfs
    test "$(stat -c %d /srv/jiris/recordings)" != "$(stat -c %d /srv/jiris/data)"
    test "$(stat -c %d /srv/jiris/recordings)" != "$(stat -c %d /)"
    sudo -u jiris touch /srv/jiris/recordings/probe && sudo rm /srv/jiris/recordings/probe' || fail "wrong storage layout"

  echo "== groups for a Coral"
  # There is no Coral here. So look only at the rule and the group.
  box 'groups=$(grep ^Groups: /proc/$(systemctl show -p MainPID --value jiris-detect)/status); echo "$groups"
    grep -qw "$(getent group plugdev | cut -d: -f3)" <<<"$groups"
    udevadm verify --no-style /etc/udev/rules.d/60-jiris-detect.rules && dpkg-query -W libusb-1.0-0 intel-opencl-icd' ||
    fail "the detector may not use a Coral"

  echo "== pairing"
  local code token
  code=$(sed 's/.*code=//' "$work/jiris.pairing-link")
  [[ $(curl -ksS -o /dev/null -w '%{http_code}' -d '{"code":"AAAA-AAAA-AAAA-AAAA","device_name":"x"}' "$api/pair") == 401 ]] || fail "a wrong code works"
  token=$(curl -kfsS -d "{\"code\":\"$code\",\"device_name\":\"test phone\"}" "$api/pair" | tee "$work/pair.json" | jq -r .token)
  jq -c '.token = "..."' "$work/pair.json"
  [[ $token == jiris_* ]] || fail "the code of the stick does not work"
  used_code() { [[ $(curl -ksS -o /dev/null -w '%{http_code}' -d "{\"code\":\"$1\",\"device_name\":\"x\"}" "$api/pair") == 401 ]]; }
  used_code "$code" || fail "the code works twice"
  ask() { curl -kfsS -H "Authorization: Bearer $token" "$@"; }
  [[ $(ask "$api/local" | jq -r .fingerprint) == "$(openssl s_client -connect "127.0.0.1:$api_port" </dev/null 2>/dev/null | openssl x509 -outform DER | sha256sum | cut -d' ' -f1)" ]] ||
    fail "the recorder says another fingerprint than its certificate has"
  [[ $(box 'curl -sS "http://$(hostname -I | cut -d" " -f1):8480/api/v1/health"' | jq -r .code) == use_https ]] || fail "somebody on the network can read along"
  ask "$api/settings" | jq -c '{name, timezone, remote}' | tee "$work/settings.json"
  [[ $(jq -r '.name + " " + .timezone' "$work/settings.json") == "Test Box America/Los_Angeles" ]] || fail "the first settings are wrong"
  [[ $(box 'timedatectl show -p Timezone --value') == America/Los_Angeles ]] || fail "the PC has another time zone"
  ask "$api/cameras" >"$work/cameras.json"
  jq -c '.[] | {id, name, username, main, status}' "$work/cameras.json"
  [[ $(jq -r '.[].id' "$work/cameras.json") == door ]] || fail "the camera of the setup file is not there"
  ! grep -qF "$camera_password" "$work/cameras.json" || fail "the API gives away the password of a camera"

  echo "== the command jiris"
  box 'readlink -f /usr/local/bin/jiris; sudo jiris getHealth && sudo jiris getSystem' || fail "sudo jiris does not work"
  ! box 'jiris getSystem' >"$work/no-sudo" 2>&1 || fail "everybody can use the API without a token"
  grep "use sudo" "$work/no-sudo" || fail "jiris without sudo says: $(<"$work/no-sudo")"
  box 'sudo -u jiris cat /var/lib/jiris/update.json >/dev/null && sudo jiris getUpdate; for p in ffmpeg nice tailscale; do sudo -u jiris sh -c "command -v $p"; done
    ls /usr/lib/x86_64-linux-gnu/dri/iHD_drv_video.so /usr/lib/x86_64-linux-gnu/dri/radeonsi_drv_video.so' || fail "the recorder misses something"

  echo "== a camera, a person"
  box 'sudo jiris listDetectors' | jq -c '.[]' | tee "$work/detectors"
  [[ $(jq -r 'select(.kind == "cpu") | .state' "$work/detectors") == @(active|ready) ]] || fail "the CPU cannot detect"
  local deadline=$((SECONDS + 120))
  until [[ $(box 'sudo jiris listEvents label=person' | jq '.events | length') -gt 0 ]]; do
    ((SECONDS < deadline)) || fail "it did not see the person. $(ask "$api/cameras" | jq -c '.[].status')"
    sleep 3
  done
  box 'sudo jiris listEvents label=person' | jq -c '.events[] | {label, score, box, started_at, has_recording}' | head -n 1
  local first=$(($(date +%s) - 60))
  say "$(recorded $first)"

  echo "== pictures and exports, with the limits of jirisd.service"
  ask -o "$work/live.jpg" "$api/cameras/door/snapshot"
  ask -o "$work/past.jpg" "$api/cameras/door/snapshot?at=$(date -u -d '15 seconds ago' +%Y-%m-%dT%H:%M:%SZ)"
  file "$work/live.jpg" "$work/past.jpg" | sed 's|.*/||'
  [[ $(file -b --mime-type "$work/live.jpg" "$work/past.jpg" | sort -u) == image/jpeg ]] || fail "there is no picture"
  export_video 1
  export_video 10
  # What a unit may not do shows here, also when ffmpeg goes on without it.
  box 'sudo journalctl -b -u jirisd -o cat --no-pager | grep -i "not permitted\|permission denied\|not supported" | sort | uniq -c' || true
  box 'sudo systemctl show -p MemoryCurrent,CPUUsageNSec jirisd jiris-detect | paste -sd" "; uptime'

  echo "== the tunnel is off until the owner turns it on"
  tunnel() { box 'systemctl is-enabled jiris-tunnel; systemctl is-active jiris-tunnel; sudo stat -c "%a %U" /etc/jiris/tunnel-token' 2>/dev/null | paste -sd' ' || true; }
  tunnel
  [[ $(tunnel) == "disabled inactive" ]] || fail "the tunnel is on"
  box 'sudo sysctl -q net.ipv4.tcp_congestion_control=cubic' # as on a PC that has not restarted since the update
  # The token is made up, so cloudflared starts and Cloudflare refuses it.
  jq -n --rawfile t "$work/tunnel-token" '{remote: {enabled: true, address: "cams.example.com", tunnel_token: $t}}' |
    ask -X PATCH -d @- "$api/settings" | jq -c .remote
  sleep 5
  tunnel
  [[ $(tunnel) == "enabled "*" 600 root" ]] || fail "the owner cannot turn the tunnel on"
  [[ $(box 'sysctl -n net.ipv4.tcp_congestion_control') == bbr ]] || fail "the tunnel sends the slow way"
  box 'sudo journalctl -u jiris-tunnel -o cat --no-pager | tail -n 4'
  # The same sandbox, with curl in place of cloudflared: can it reach the recorder, and nothing else?
  box 'sudo sh -c "systemctl stop jiris-tunnel; mkdir -p /run/systemd/system/jiris-tunnel.service.d
    printf \"[Service]\nType=oneshot\nRestart=no\nExecStart=\nExecStart=/usr/bin/curl -fsS --unix-socket /run/jiris/tunnel.sock http://x/api/v1/health\nExecStart=/bin/sh -c \\\"! (ls /srv/jiris/data || ls /srv/jiris/recordings || ls /etc/jiris || ls /run/dbus)\\\"\nExecStart=/bin/sh -c \\\"! curl -sS -m 3 http://127.0.0.53:8480/api/v1/health\\\"\n\" >/run/systemd/system/jiris-tunnel.service.d/test.conf
    systemctl daemon-reload; systemctl start jiris-tunnel; code=\$?; journalctl -u jiris-tunnel -o cat -n 8 --no-pager
    rm -r /run/systemd/system/jiris-tunnel.service.d; systemctl daemon-reload; exit \$code"' || fail "the tunnel cannot reach the recorder, or it sees too much"
  ask -X PATCH -d '{"remote": {"enabled": false}}' "$api/settings" >/dev/null
  sleep 5
  [[ $(tunnel) == "disabled "* && $(tunnel) != *root ]] || fail "the owner cannot turn the tunnel off: $(tunnel)"
  tunnel

  echo "== power cut"
  # What the recorder said yes to has to be there afterwards.
  ask -X PATCH -d '{"name": "Changed Box"}' "$api/settings" >/dev/null
  local cut
  cut=$(date +%s)
  power_cut
  say "the power is off"
  start_vm "$work/check.qcow2"
  wait_healthy "$version" 180
  box 'findmnt -no TARGET,SOURCE /srv/jiris/recordings; journalctl -b -k -o cat --no-pager | grep -i "XFS.*recovery" || true
    timeout 120 systemctl is-system-running --wait || true'
  ask "$api/me" >/dev/null || fail "the phone has to pair again after a power cut"
  [[ $(ask "$api/settings" | jq -r .name) == "Changed Box" ]] || fail "the change from right before the power cut is lost"
  used_code "$code" || fail "the code works again after a power cut"
  say "the change from right before the power cut is there"
  local kept
  kept=$(recorded $((cut - 40)) "$cut")
  say "of the 40 s before the power cut: $kept"
  ((${kept%% *} >= 33)) || fail "the power cut lost too much of the recording"
  export_video 1 $((cut - 40)) "$cut" # it plays, too
  sleep 15
  say "with the power cut: $(recorded $first)"
  bad=$(box 'systemctl --failed --no-legend --plain' | awk '{ print $1 }' | grep -vx jiris-update.service || true)
  [[ -z $bad ]] || fail "failed after a power cut: $bad"

  echo "== updates"
  local gateway good broken
  good=$(next 1) broken=$(next 3)
  remake "$work/next.tar.zst" "$good" "$work/good.tar.zst"
  remake "$work/next.tar.zst" "$broken" "$work/broken.tar.zst" broken
  python3 -m http.server -b 127.0.0.1 -d "$work/web" "$web_port" >"$work/web.log" 2>&1 &
  web=$!
  gateway=$(box "ip route show default | awk '{ print \$3; exit }'") # QEMU sends this address to 127.0.0.1 here
  updater() { box "sudo env JIRIS_RELEASES_URL=http://$gateway:$web_port jiris-update $1"; }
  status() { box 'sudo jiris-update status' | jq -c '{version, previous, bad, pending, problem}'; }
  box 'sudo systemctl stop jiris-update.timer' # not in the middle of this

  release "$work/good.tar.zst" "$good"
  updater now && fail "a release with an unknown key was installed"
  wait_healthy "$version" 5
  box "sudo tee -a /etc/jiris/release-signers >/dev/null" <<<"jiris-release namespaces=\"jiris-release\" $(cut -d' ' -f1,2 "$work/release-key.pub")"
  say "the VM now trusts the key of this test"

  # As the app does it: the recorder asks jiris-apply, and that starts the updater.
  box "sudo systemctl set-environment JIRIS_RELEASES_URL=http://$gateway:$web_port"
  local before=$(($(date +%s) - 20))
  answers >"$work/answers" &
  local watcher=$!
  box 'sudo jiris startUpdate action=install' || fail "the API cannot start an update"
  wait_healthy "$good" 120
  settled
  kill $watcher
  say "the longest time without an answer during the update: $(sort -n "$work/answers" | tail -n 1) ms"
  sleep 15
  say "with the update: $(recorded $before)"
  status
  [[ $(status | jq -r '"\(.version) \(.previous)"') == "$good $version" ]] || fail "the update did not end"
  [[ $(box cat /etc/jiris/vm-test) == "from $good" ]] || fail "the update did not bring its system file"
  ask "$api/me" >/dev/null || fail "the phone has to pair again after an update"
  box 'sudo jiris getUpdate; sudo systemctl show -p ActiveState --value jiris-apply'

  box 'sudo jiris startUpdate action=rollback' || fail "the API cannot go back"
  wait_healthy "$version" 120
  settled
  status
  box '! test -e /etc/jiris/vm-test && sudo jiris getHealth' || fail "going back left a file of the newer release"
  ask "$api/me" >/dev/null || fail "the phone has to pair again after going back"

  # Recording comes first, so a detector that does not work is no reason to go back.
  good=$(next 2)
  remake "$work/after.tar.zst" "$good" "$work/good.tar.zst" blind
  release "$work/good.tar.zst" "$good"
  updater now || fail "a release with a broken detector does not install"
  wait_healthy "$good" 5
  before=$(date +%s)
  sleep 15
  say "without a detector: $(recorded $before). $(box 'systemctl show -p ActiveState,NRestarts jiris-detect' | paste -sd' ')"
  status

  release "$work/broken.tar.zst" "$broken"
  local start=$SECONDS
  updater now && fail "a broken release stayed"
  say "went back after $((SECONDS - start)) s"
  wait_healthy "$good" 30
  status
  [[ $(box cat /etc/jiris/vm-test) == "from $good" ]] || fail "the system file of the broken release stayed"
  updater now >"$work/again.log" 2>&1 || true # it says no, so it fails
  grep "did not work here before" "$work/again.log" || fail "it tries a broken release again"

  echo "== power cut in the middle of a broken update"
  broken=$(next 4)
  remake "$work/next.tar.zst" "$broken" "$work/broken.tar.zst" broken
  release "$work/broken.tar.zst" "$broken"
  updater now >"$work/cut.log" 2>&1 &
  until [[ $(box readlink /opt/jiris/current) == *"$broken" ]]; do sleep 0.5; done
  power_cut
  say "the power is off, with $broken half installed"
  start_vm "$work/check.qcow2"
  wait_healthy "$good" 300
  box 'timeout 60 sh -c "until sudo jiris-update status | grep -q bad && ! sudo jiris-update status | grep -q pending; do sleep 1; done"' || true
  status
  [[ $(status | jq -r '"\(.version) \(.pending) \(.bad | has("'"$broken"'"))"') == "$good null true" ]] || fail "the update was not undone"
  [[ $(box cat /etc/jiris/vm-test) == "from $good" ]] || fail "the system file of the broken release stayed"
  box 'sudo cat /var/lib/jiris/history.jsonl; systemctl is-active jirisd jiris-update.timer' || fail "a service does not run"
  box 'journalctl -b all -o short-iso --no-pager' >"$work/journal-check.log" || true
  power_button
  rm -f "$work/check.qcow2"
}

case ${1:-all} in
  all) install_pc; check_pc ;;
  check) check_pc ;;
  *) echo "usage: tests/vm-install.sh [check]" >&2; exit 2 ;;
esac
say "vm-install: PASS"
