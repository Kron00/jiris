#!/usr/bin/env bash
# Writes the jiris ISO to a USB disk and checks every byte. Erases the whole
# disk. It refuses any disk that is not external USB, and it asks before it
# erases. A USB backup disk is also an external USB disk, so read the question.
#   stick/flash.sh disk14     macOS (a whole disk from `diskutil list external`)
#   stick/flash.sh sdb        Linux (a whole disk from `lsblk`)
#   stick/flash.sh sdb 'SanDisk Ultra 28.6G'
#                             no question, but the disk must still be that one.
#                             For an agent, after the user said yes to that disk.
# Raw disk writes need root, and macOS only allows them from a terminal app,
# so run it in Terminal (or similar), not from an agent's background shell.
# Writes progress ("writing: 34% of 4.1 GB", then "checking: ...") and the result
# ("wrote and verified ..." or "failed: ...") to stick/.cache/flash.status so an agent
# can follow it.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
isos=("$here"/.cache/jiris-*.iso) # build.sh keeps only the newest
iso=${ISO:-${isos[0]}}
status=$here/.cache/flash.status
disk=${1:?usage: stick/flash.sh diskN (macOS) or sdX (Linux)}
mkdir -p "$here/.cache"
echo "started $disk $(date +%T)" >"$status"
trap 'echo "failed: line $LINENO, exit $?" >"$status"' ERR
# The file comes first: a closed terminal cannot show the message.
fail() { echo "failed: $*" >"$status"; echo "$*" >&2; exit 1; }
stopped="stopped before anything was written. The USB drive is unchanged."
trap 'fail "$stopped"' INT TERM HUP
[[ -s $iso ]] || fail "no ISO found at $iso. Run stick/build.sh first."
# Disk names move when a drive is plugged in again, so compare what the disk is.
expected=${2:-}
confirm() { # <model and size>
  local words answer
  read -r -a words <<<"$1"
  echo "WARNING: ALL DATA ON $disk (${words[*]}) WILL BE PERMANENTLY ERASED."
  if [[ -n $expected ]]; then
    [[ ${words[*]} == "$expected" ]] || fail "$disk is '${words[*]}', not '$expected'. Nothing was written. Check the drive name and try again."
  elif [[ -t 0 ]]; then
    read -r -p "Type erase to erase $disk and write the JIris installer: " answer || answer= # a closed terminal is not a yes
    [[ $answer == erase ]] || fail "cancelled. Nothing was written to $disk."
  else
    fail "no interactive terminal to confirm erasing $disk (${words[*]}). Confirm the drive, then run: stick/flash.sh $disk '${words[*]}'"
  fi
}
fits() { # <bytes on the disk>
  [[ -z $1 ]] || (($1 >= size)) || fail "$disk is too small for the JIris installer. Nothing was written. Use a USB drive of 8 GB or more."
}
halfway="stopped while writing. This USB drive is not usable until you run stick/flash.sh again."
broken="writing or verifying failed. See the error above, then try another USB port or another USB drive."

# Turns dd progress into a percentage here and in the status file. Other lines,
# such as cmp errors, pass through to the terminal.
progress() { # <size of the ISO>
  local phase=writing chunk line text end=
  while IFS= read -r -d $'\r' chunk || [[ -n $chunk ]]; do
    while IFS= read -r line; do
      if [[ $line =~ ^[[:space:]]*([0-9]+)\ bytes ]]; then
        text="$phase: $((BASH_REMATCH[1] * 100 / $1))% of $(($1 / 1000000000)).$(($1 / 100000000 % 10)) GB"
        echo "$text" >"$status"
        printf '\r%s ' "$text" || return 1 # the terminal is closed. This stops dd too
        end=$'\n'
      elif [[ $line == "jiris: checking" ]]; then
        phase=checking
        printf '%s' "$end"
        end=
      elif [[ -n $line && $line != *" records "* ]]; then
        printf '%s%s\n' "$end" "$line"
        end=
      fi
    done <<<"$chunk"
  done
  printf '%s' "$end"
}

# What the disk is, to compare before the write. While somebody types a password, another
# drive can get the same name.
identity() {
  if [[ $(uname -s) == Darwin ]]; then
    diskutil info "$disk" | grep -E '(Media Name|Protocol|Device Location|Disk Size):'
  else
    lsblk -dno TRAN,TYPE,SERIAL,MODEL,SIZE "/dev/$disk"
    cat "/sys/block/$disk/diskseq" 2>/dev/null || true # a new number each time a drive is plugged in
  fi
}

if [[ $(uname -s) == Darwin ]]; then
  [[ $disk =~ ^disk[0-9]+$ ]] || fail "$disk is not a whole disk name. Run 'diskutil list external' and pass a name like disk14."
  info=$(diskutil info "$disk")
  grep -Eq 'Device Location: +External' <<<"$info" || fail "$disk is not an external drive. Nothing was written. Pick an external USB drive from 'diskutil list external'."
  grep -Eq 'Protocol: +USB' <<<"$info" || fail "$disk is not a USB drive. Nothing was written. Pick a USB drive from 'diskutil list external'."
  before=$(identity)
  diskutil list "$disk"
  size=$(stat -f %z "$iso")
  fits "$(sed -nE 's/^ *Disk Size:.*\(([0-9]+) Bytes\).*/\1/p' <<<"$info")"
  confirm "$(sed -nE 's/^ *(Device \/ Media Name|Disk Size): *([^(]*).*/\2/p' <<<"$info" | tr '\n' ' ')"
  sudo -v
  diskutil unmountDisk "/dev/$disk"
  [[ $(identity) == "$before" ]] || fail "$disk changed before writing started. Nothing was written. Check the drive and run stick/flash.sh again."
  stopped=$halfway
  # One sudo for write and check: a slow stick outlasts sudo's 5-minute cache.
  # cmp shows no progress, so a second dd feeds it.
  sudo bash -c 'set -eo pipefail
    export LC_ALL=C # `progress` reads English
    dd if="$1" of="/dev/r$2" bs=4m status=progress
    sync
    echo "jiris: checking"
    dd if="$1" bs=4m status=progress | cmp -n "$3" - "/dev/$2"' bash "$iso" "$disk" "$size" 2>&1 | progress "$size" || fail "$broken"
  diskutil eject "/dev/$disk" || true # the drive is already written and checked
else
  (LC_ALL=C; [[ $disk =~ ^[a-z]+$ ]]) && [[ -b /dev/$disk ]] || fail "$disk is not a whole disk device. Run 'lsblk' and pass a name like sdb."
  dev=/dev/$disk
  before=$(identity)
  read -r tran kind _ <<<"$before"
  [[ $tran == usb && $kind == disk ]] || fail "$dev is not a USB drive. Nothing was written. Pick a USB drive from 'lsblk'."
  lsblk -o NAME,SIZE,LABEL,MOUNTPOINTS "$dev"
  size=$(stat -c %s "$iso")
  fits "$(lsblk -bdno SIZE "$dev")"
  confirm "$(lsblk -dno MODEL,SIZE "$dev")"
  # sudo-rs, the sudo of Ubuntu 26.04, wants a terminal for -v even without a password.
  sudo -n true 2>/dev/null || sudo -v

  # Inspect the entire tree before unmounting anything. Refuse swap,
  # multiple mounts, and holders such as active LVM or encrypted volumes.
  mounts=()
  tree=$(lsblk -lnpo NAME,TYPE,MOUNTPOINTS "$dev")
  [[ -n $tree ]] || fail "cannot read partitions on $dev. Nothing was written. Unplug and reconnect the drive, then try again."
  while read -r part type mount; do
    [[ $type == disk || $type == part ]] || fail "$dev is in use ($part). Nothing was written. Close anything using it and try again."
    case "$mount" in
      "") ;;
      /media/*|/run/media/*|/mnt/*|/mnt) mounts+=("$part") ;;
      /*) fail "refusing to erase $dev because $part is mounted at $mount. Nothing was written. Check that you chose the right drive." ;;
      *) fail "$part is in use ($mount). Nothing was written. Unmount or disable it before trying again." ;;
    esac
  done <<<"$tree"
  for part in "${mounts[@]}"; do
    sudo umount "$part" || fail "cannot unmount $part. Nothing was written. Close any files or apps using it and try again."
  done
  # Check again after sudo and unmounts, including whole-disk filesystems.
  check=$(lsblk -lnpo NAME,TYPE,MOUNTPOINTS "$dev")
  [[ -n $check ]] || fail "cannot verify $dev is unmounted. Nothing was written. Try again."
  while read -r part type mount; do
    [[ ( $type == disk || $type == part ) && -z $mount ]] || fail "$dev is still mounted or in use. Nothing was written. Close anything using it and try again."
  done <<<"$check"
  [[ $(identity) == "$before" ]] || fail "$dev changed before writing started. Nothing was written. Check the drive and run stick/flash.sh again."
  stopped=$halfway
  # Hold the disk exclusively while writing. This also catches mounts in
  # other namespaces and keeps verification in the same sudo session.
  sudo python3 -I - "$iso" "$dev" "$size" <<'PYTHON' 2>&1 | progress "$size" || fail "$broken"
import os, subprocess, sys
iso, dev, size = sys.argv[1:]
fd = os.open(dev, os.O_WRONLY | os.O_EXCL)
os.environ["LC_ALL"] = "C"  # `progress` reads English
write = ["dd", f"if={iso}", "bs=4M", "status=progress", "oflag=direct", "conv=fsync"]
if subprocess.run(write, stdout=fd).returncode:
    sys.exit(1)
# The dd of Ubuntu 26.04 can ignore oflag=direct and leave a copy in memory. Drop that copy,
# or cmp reads it and not the drive.
subprocess.run(["blockdev", "--flushbufs", dev], check=True)
print("jiris: checking", flush=True)
# cmp shows no progress, so a second dd feeds it.
feed = subprocess.Popen(["dd", f"if={iso}", "bs=4M", "status=progress"], stdout=subprocess.PIPE)
same = subprocess.run(["cmp", "-n", size, "-", dev], stdin=feed.stdout).returncode == 0
feed.stdout.close()
sys.exit(0 if feed.wait() == 0 and same else 1)
PYTHON
  sudo eject "/dev/$disk" 2>/dev/null || true
fi
echo "wrote and verified $iso on $disk" | tee "$status"
