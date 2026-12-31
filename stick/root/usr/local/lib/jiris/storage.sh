#!/bin/bash
# Sourced by jiris-firstboot. Only allocate from the volume group that holds /.
# Leave other disks alone, even when the user chose ERASE. Another disk can have an
# ubuntu-vg of its own, from an older Ubuntu or jiris. The installer then calls the
# new group ubuntu-vg-1.
vg_gib() {
  vgs --noheadings --nosuffix --units b -o "$1" "$vg" | awk '{print int($1 / 1073741824)}'
}
root_gib() { df -B1 --output=size / | awk 'END {print int($1 / 1073741824)}'; }

make_swap() {
  local ram disk size
  ram=$(awk '/^MemTotal/ { print int($2 / 1048576 + 0.99) }' /proc/meminfo)
  disk=$(vg_gib vg_size)
  size=$((ram > 16 ? 16 : ram))
  # On a small disk, recordings need the space more.
  ((size <= disk / 8)) || size=$((disk / 8))
  # The installer gives half of a small disk to /, and up to 100 GiB of a larger one. jiris uses
  # less than 20. So swap goes there as a file if that leaves 40 GiB, and recordings get its space.
  if (($(root_gib) - size >= 40)) && ! lvs "$vg/swap" &>/dev/null; then
    swap=/swap.img
    [[ $(blkid -p -s TYPE -o value $swap) == swap ]] || {
      fallocate -l "${size}g" $swap
      chmod 600 $swap
      mkswap -L swap $swap
    }
    return
  fi
  swap=/dev/$vg/swap
  lvs "$vg/swap" &>/dev/null || lvcreate -y -n swap -L "${size}g" "$vg"
  [[ $(blkid -s TYPE -o value "$swap") == swap ]] || mkswap -L swap "$swap"
}

# On a retry the LV can already exist, even if the next mkfs or mount failed.
# The settings and the event database get a volume of their own, so full recordings can never
# stop them. Everything else on the disk is for recordings.
make_data_volumes() {
  local size free
  free=$(vg_gib vg_free)
  if ! lvs "$vg/data" &>/dev/null; then
    size=$((free / 16))
    ((size >= 4)) || size=4
    ((size <= 64)) || size=64
    lvcreate -y -n data -L "${size}g" "$vg"
  fi
  lvs "$vg/recordings" &>/dev/null || lvcreate -y -n recordings -l 100%FREE "$vg"
}

# nofail keeps SSH available for repairs when a disk is broken. An unmounted folder belongs to
# root, so a missing mount cannot silently fill the system disk with recordings.
mount_storage() {
  local source=$1 target=$2
  [[ -d $target ]] || mkdir -m 700 "$target"
  grep -Fq " $target " /etc/fstab ||
    echo "$source $target xfs noatime,nofail,x-systemd.before=jirisd.service 0 0" >>/etc/fstab
  mountpoint -q "$target" || mount "$target"
}

# The recorder answers strangers, so its user must not be somebody who can log in or use sudo.
make_user() {
  id jiris &>/dev/null || useradd --system --home-dir /srv/jiris --no-create-home --shell /usr/sbin/nologin jiris
  if (($(id -u jiris) >= 1000)) || [[ $(getent passwd jiris) != *:/usr/sbin/nologin ]]; then
    echo "the login user cannot be named jiris because the recorder uses that name. Rebuild the stick with another JIRIS_USER."
    return 1
  fi
}

storage() {
  local vg swap name
  vg=$(lvs --noheadings -o vg_name "$(findmnt -no SOURCE /)" | tr -d ' ')
  make_swap
  make_data_volumes
  grep -q "^$swap " /etc/fstab || echo "$swap none swap sw 0 0" >>/etc/fstab
  make_user
  install -d -m 755 /srv/jiris
  for name in data recordings; do
    [[ $(blkid -s TYPE -o value "/dev/$vg/$name") == xfs ]] || mkfs.xfs -L "$name" "/dev/$vg/$name" # a label has at most 12 letters
    mount_storage "/dev/$vg/$name" "/srv/jiris/$name"
    install -d -m 750 -o jiris -g jiris "/srv/jiris/$name"
  done
  systemctl daemon-reload
  swapon -a
}
