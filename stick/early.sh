#!/bin/sh
# Picks the disk for jiris and writes it into /autoinstall.yaml, which the installer
# reads again after this script. Until then that file names a disk that does not
# exist, so a failure here cannot erase anything.
# Only the explicit ERASE menu entry may overwrite a disk with data.
# Do not mount existing filesystems or activate their volume groups.
set -eu

draw() { sh /cdrom/jiris/screen.sh "$@" || true; }
stop() { # <code> <title> <what is wrong> [<what to do>]...
  echo "jiris: $1: $3 Nothing was erased." >&2
  draw stop "$@"
  shift 3
  [ $# -eq 0 ] || printf '%s\n' "$@" | sed 's/^/jiris: /' >&2
  exit 1
}
describe() { echo "/dev/$1 ($(lsblk -dno SIZE,MODEL "/dev/$1" | awk '{ $1 = $1; print }'))"; }

draw step 1
udevadm settle -t 30 || true
# The drive that the installer runs from. /cdrom can be a partition of it, or a device on
# top of it: with Ventoy it is /dev/mapper/ventoy, which lsblk does not find. So ask sysfs.
media=$(readlink -f "/sys/dev/block/$(findmnt -no MAJ:MIN /cdrom | tr -d ' ' | sort -u)") || media=unknown
while set -- "$media"/slaves/* && [ -e "$1" ]; do media=$(readlink -f "$1"); done
[ ! -e "$media/partition" ] || media=$(dirname "$media")
media=$(basename "$media")
# Without this drive, the list below could offer the drive that the installer runs from.
[ -e "/sys/block/$media" ] || stop BOOT-DRIVE-UNKNOWN "THE INSTALLER CANNOT FIND ITS OWN USB DRIVE" \
  "The installer cannot tell which drive it booted from, so it stopped to avoid overwriting the wrong disk." \
  "Write the installer to a whole USB drive with stick/flash.sh, then boot the PC from that drive."

# Internal disks: not the installer, no USB drives and no SD cards. Under 100 MB,
# it is a floppy drive, an empty card reader or a boot area of eMMC. The best one
# comes first: the largest SSD of 60 GB or more, because a smaller one can be a
# cache, and then the largest disk.
disks=$(lsblk -dbnro NAME,TYPE,SIZE,ROTA,TRAN | while read -r disk type size rota tran; do
  [ "$type" = disk ] && [ "$disk" != "$media" ] && [ "$tran" != usb ] && [ "$size" -ge 100000000 ] || continue
  [ "$(cat "/sys/block/$disk/device/type" 2>/dev/null)" != SD ] || continue
  [ "$rota" = 0 ] && [ "$size" -ge 60000000000 ] && rank=1 || rank=2
  echo "$rank $size $disk"
done | sort -k1,1n -k2,2nr)
[ -n "$disks" ] || stop NO-DISK "NO INTERNAL DISK FOUND" \
  "No usable internal disk was found in this PC. USB drives and SD cards cannot be used." \
  "Open the PC firmware settings and set storage mode to AHCI (not RAID or RST)." \
  "Restart the PC and try again."
size=$(echo "$disks" | head -n 1 | cut -d' ' -f2)
target=$(echo "$disks" | head -n 1 | cut -d' ' -f3)
[ "$size" -ge 30000000000 ] || stop DISK-TOO-SMALL "DISK IS TOO SMALL" \
  "$(describe "$target") is too small. JIris requires an internal disk of at least 30 GB." "Install a larger internal disk or use another PC."
# ERASE cannot ask which disk to take, so it works only when there is one.
names=$(echo "$disks" | cut -d' ' -f3)
several() { # <code> <title>
  stop "$1" "$2" "ERASE only runs when the PC has a single internal disk, so no other disk can be overwritten by mistake. Found:
$(for disk in $names; do describe "$disk"; done)" \
    "Turn the PC off and disconnect every internal disk you want to keep (or disable it in firmware settings)." \
    "Start the installer again. Press the down arrow within 5 seconds and pick ERASE ALL DATA."
}

if ! grep -Eq '(^| )jiris\.erase( |$)' /proc/cmdline; then
  # A whole-disk filesystem can have no partitions. Check both the device
  # tree and the signatures. A failed probe must stop the unattended install.
  for disk in $names; do
    children=$(lsblk -nro NAME "/dev/$disk")
    signatures=$(wipefs --no-act --noheadings --output TYPE "/dev/$disk") || signatures=unreadable
    [ "$children" != "$disk" ] || [ -n "$signatures" ] || continue
    [ "$names" = "$target" ] || several DISKS-NOT-EMPTY "MULTIPLE INTERNAL DISKS FOUND, AND ONE HAS DATA"
    stop DISK-NOT-EMPTY "EXISTING DATA FOUND ON INTERNAL DISK" "$(describe "$disk") is not empty. The automatic install will not overwrite existing data." \
      "If JIris just finished installing: remove the USB drive and press Ctrl+Alt+Del to start JIris." \
      "If you want to erase everything on $(describe "$disk") and install JIris: press Ctrl+Alt+Del, press the down arrow within 5 seconds at the boot menu, and pick ERASE ALL DATA."
  done
elif [ "$names" != "$target" ]; then
  several SEVERAL-DISKS "MORE THAN ONE INTERNAL DISK FOUND"
fi

# Without room in the firmware for a boot entry, GRUB stops the install, and by then the disk is
# erased. An entry needs less than 1 KB. With less than 4 KB, make the variables read-only: GRUB
# then only warns, and the PC starts from its copy in EFI/BOOT, which adds the entry later. Then
# the installer must not change other entries either. Firmware that does not say how much is free
# has a total of 0. Do not try it with a write: some firmware frees that space only at a restart.
nvram=true vars=/sys/firmware/efi/efivars
room=$(stat -f -c '%b %a' "$vars" 2>/dev/null) || room="0 0"
if mountpoint -q "$vars" && [ "${room% *}" -gt 0 ] && [ "${room#* }" -lt 4096 ]; then
  nvram=false
  echo "jiris: the firmware has only ${room#* } bytes for a boot entry. GRUB goes only into EFI/BOOT."
  mount -o remount,ro "$vars" || stop NO-BOOT-ENTRY "FIRMWARE HAS NO SPACE FOR A BOOT ENTRY" \
    "The PC firmware has no free space to save a new boot entry." "Open the PC firmware settings, reset to defaults, and try again."
fi

echo "jiris: installing on $(describe "$target"). Other disks stay as they are."
config=$(sed "s|@DISK@|/dev/$target|; s|update_nvram: true|update_nvram: $nvram|" /autoinstall.yaml)
printf '%s\n' "$config" >/autoinstall.yaml
describe "$target" >/run/jiris/disk || true
draw step 2
