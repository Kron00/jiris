# shellcheck shell=bash disable=SC2034 # the scripts that load this use the lists
# The apt packages of JIris. First boot installs them. stick/layer.sh puts the same ones into
# the installer, so that first boot finds them there.

# kdump holds 512 MB of RAM for crash dumps that nobody reads.
unwanted_packages=(snapd kdump-tools)

# ffmpeg records and converts video. The va drivers let Intel and AMD graphics do that work.
# usbutils and pciutils find accelerators such as a Coral. The detector needs libusb for a Coral on
# USB, and intel-opencl-icd for Intel graphics. avahi gives <name>.local, and iw is
# for the Wi-Fi power-saving hook. smartmontools warns before a disk of recordings fails.
base_packages=(ca-certificates curl jq zstd sqlite3 file python3 python3-venv
  ffmpeg mesa-va-drivers intel-media-va-driver vainfo
  libusb-1.0-0 intel-opencl-icd usbutils pciutils smartmontools avahi-daemon iw dnsutils htop)

# The newest Canonical-signed kernel for 26.04 (Secure Boot keeps working).
# jiris-kernel.sources takes it from 26.10 (Linux 7.3), so the bundled kernel
# and drivers such as the MT7902 Wi-Fi get updates. Image only: the
# linux-generic metapackage wants 26.10 headers, which the pin keeps out.
kernel_package=linux-image-generic-hwe-26.04-edge
