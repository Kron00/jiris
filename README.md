<p align="center">
  <a href="assets/icon.svg">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
      <img src="assets/logo-light.svg" width="246" alt="JIris">
    </picture>
  </a>
</p>

<p align="center">
  JIris is an operating system for a network camera recorder (NVR), built on Ubuntu 26.04 Server. Install from a preconfigured USB stick, watch live video and events in the native iPhone app, and control every setting through its API.
</p>

<p align="center">
  <a href="#hardware-requirements">Hardware</a> ·
  <a href="#making-a-usb-stick-and-installing">USB stick</a> ·
  <a href="#connecting-the-iphone-app">iPhone app</a> ·
  <a href="#updates">Updates</a>
</p>

> **Version 0.1 (alpha) runs continuously on physical x86-64 hardware.** Verified in real operation: unattended USB installs, 4K H.265 multi-camera recording, Tailscale, Cloudflare Tunnel remote access, automatic signed updates with rollback, the iPhone app over private TestFlight (local LAN, remote tunnel, push alerts, and family invitations), and object detection on Google Coral USB, Intel integrated GPU, and CPU. Google Coral PCIe, Intel NPU, and NVIDIA GPU remain untested on physical hardware.

## What it does

<table>
  <tr>
    <td><strong>Continuous recording (<code>jirisd</code>)</strong><br>
      Records RTSP cameras (H.264, H.265, AAC, Opus, G.711), including continuous 4K H.265 multi-camera setups, into one-minute fragmented MP4 files with one-second fragments. Open files flush every two seconds so a power cut loses roughly the last three seconds, and phones play files without transcoding. Optional SMB archiving moves older recordings to a NAS and plays them back without kernel mounts. Video decoding via <code>ffmpeg</code> runs in a Landlock and seccomp sandbox, and recording stays isolated from detection, streaming, and updates.</td>
  </tr>
  <tr>
    <td><strong>Live video, Timeline, and playback</strong><br>
      Live video and recordings start immediately over a single HTTPS request on the local network or through a Cloudflare Tunnel (tuned with BBR), with WebRTC (WHEP) and HLS available for other players. Scrubbing frames are captured every two seconds while recording; on slow mobile links, the recorder serves capped, cached downscaled previews on demand alongside iOS caching for fast Events browsing and Timeline scrubbing. Supports snapshots, MP4 clip exports, and timelapses.</td>
  </tr>
  <tr>
    <td><strong>Motion and object detection (<code>jiris-detect</code>)</strong><br>
      Runs motion detection, tracking, zones, and COCO object detection (people, vehicles, and animals) in a separate process so a driver crash cannot interrupt recording. Uses motion-guided ROI cropping for distant people and animals, keeping vehicles full-frame to avoid parked-car false alerts, with fast confirmation and automatic failover across accelerators down to the CPU.</td>
  </tr>
  <tr>
    <td><strong>Fast push alerts and modes</strong><br>
      Alert rules support Apple push notifications, email, webhooks, and MQTT, plus scheduled modes and system health alerts. Keeps a warm HTTP/2 connection to APNs, fans out push notifications to family iPhones in parallel, and retries through brief internet drops. On home Wi-Fi, the iOS notification extension fetches alert thumbnails directly over a certificate-pinned local LAN connection.</td>
  </tr>
  <tr>
    <td><strong>Discovery</strong><br>
      Finds cameras on the local network with ONVIF and probes streams and credentials before adding them.</td>
  </tr>
  <tr>
    <td><strong>Access, security, and history</strong><br>
      Role-based users, per-device tokens, one-time pairing codes and family invitations, login attempt limits, password-manager autofill, remote sign-out for lost phones, and full configuration history with undo.</td>
  </tr>
  <tr>
    <td><strong>API, CLI, and MCP automation</strong><br>
      Every setting and action uses one OpenAPI contract (<a href="api/openapi.yaml"><code>api/openapi.yaml</code></a>), shared by the iPhone app, the <code>jiris</code> CLI, and an MCP server at <code>/mcp</code>. Agent tokens work only on the local network or Tailscale and are refused from the internet.</td>
  </tr>
  <tr>
    <td><strong>Unattended installer (<code>stick/</code>)</strong><br>
      Derived from t3os 0.0.9 on Ubuntu 26.04 Server. Sets up LVM with separate XFS volumes for settings and recordings, networking, Tailscale, an <code>nftables</code> firewall, and hardware/software watchdogs. Can preload initial cameras, modes, and alert rules from a JSON setup file on the stick.</td>
  </tr>
</table>

There is one client: a native, dark-only iPhone app ([`ios/`](ios/)). There is no web interface, no iPad layout, and no Android app; the box serves only the API.

JIris requires no cloud account and sends no telemetry. The box checks GitHub for signed releases and the Ubuntu, Tailscale, and Cloudflare repositories for package updates. Video, snapshots, and events leave the recorder only when you enable remote access, notifications, or NAS archiving.

## Hardware requirements

<table>
  <tr>
    <td><strong>PC</strong></td>
    <td>An x86-64 (<code>amd64</code>) PC with an internal disk of at least 30 GB (storage mode set to AHCI, not RAID or RST). USB drives and SD cards are not used for the OS install.</td>
  </tr>
  <tr>
    <td><strong>USB&nbsp;stick</strong></td>
    <td>An 8 GB or larger USB drive for the installer.</td>
  </tr>
  <tr>
    <td><strong>Network</strong></td>
    <td>Ethernet or Wi-Fi. A USB Ethernet adapter also works during first boot.</td>
  </tr>
</table>

<details>
<summary><strong>Object detection hardware (optional)</strong></summary>

Verified on physical hardware:

- **Google Coral (USB):** Uses bundled `libedgetpu` (standard speed) and Ubuntu's `libusb-1.0-0`, running `mobiledet-320` by default (optional `efficientdet-lite1-384`).
- **Intel integrated GPU:** Uses bundled OpenVINO and `intel-opencl-icd`, running `dfine-s-640` or `dfine-n-640` (with `dfine-n-416` fallback).
- **CPU:** Works out of the box with bundled OpenVINO (`dfine-n-640`, with `dfine-n-416` fallback), using up to half of the CPU cores (at most 4) at low priority.

Not yet tested on physical hardware:

- **Google Coral (PCIe):** Requires out-of-tree `gasket` and `apex` kernel modules, which are not bundled.
- **Intel NPU:** Requires Intel's user-space NPU driver, which Ubuntu 26.04 does not include.
- **NVIDIA GPU:** GTX 16, RTX 20, or newer. JIris 0.1 does not install the NVIDIA driver; install Ubuntu 26.04's NVIDIA driver (595) yourself, then run `/opt/jiris/current/detector/bin/jiris-detect fetch-nvidia` as root (downloads ~1.3 GB).

</details>

## Making a USB stick and installing

> **Warning:** Installing JIris can erase the PC's internal disk.

<details>
<summary><strong>1. Build the installer ISO</strong></summary>

Building runs on macOS or Linux and requires Git, Go (matching [`go.mod`](go.mod)), `zstd`, `xorriso`, `curl`, `ssh-keygen`, and Python 3.14.

Create a config file (for example `~/.config/jiris/build.env`) with `GITHUB_USER` or `SSH_KEYS_FILE` so you can sign in over SSH. Optional variables include `JIRIS_USER`, `JIRIS_NAME`, `JIRIS_HOSTNAME` or `JIRIS_HOSTNAME_PREFIX`, `JIRIS_TIMEZONE`, `JIRIS_PASSWORD_HASH`, `WIFI_SSID` and `WIFI_PASS_FILE`, `TS_AUTHKEY_FILE` and `TS_TAGS`, `JIRIS_ADDRESS` and `JIRIS_TUNNEL_TOKEN_FILE`, `JIRIS_SETUP`, `JIRIS_LAYER`, `JIRIS_APP`, `JIRIS_HOME`, and `BASE_ISO`. See [`stick/build.sh`](stick/build.sh) for details.

```sh
JIRIS_CONFIG=~/.config/jiris/build.env stick/build.sh
```

This downloads the Ubuntu 26.04 Server ISO (about 3 GB, verified by SHA-256), builds the JIris bundle, and writes:

- `stick/.cache/jiris-<version>[-<stage>]-<commit>.iso`
- `stick/.cache/jiris-<version>[-<stage>]-<commit>.pairing-link`

Keep the ISO, the USB drive, and the `.pairing-link` file private. They contain the pairing link, SSH host key, and any Wi-Fi password, Tailscale key, tunnel token, camera credentials, or console password hash you configured.

</details>

<details>
<summary><strong>2. Write the ISO to a USB drive</strong></summary>

`stick/flash.sh` refuses internal drives, asks for confirmation, erases the entire USB drive, and verifies every byte.

```sh
# macOS (whole external USB disk from `diskutil list external`)
stick/flash.sh disk14

# Linux (whole USB disk from `lsblk`)
stick/flash.sh sdb
```

</details>

<details>
<summary><strong>3. Install on the PC</strong></summary>

1. Plug the USB drive into the target PC and boot from it.
2. The default boot entry starts after 5 seconds and installs automatically **only if all internal disks are empty**. Any existing partition or filesystem signature stops the install without erasing anything.
3. To install over an existing disk, press the down arrow within 5 seconds at the boot menu and choose **ERASE ALL DATA on the internal disk and install JIris**. **This permanently erases everything on the internal disk.** It runs only when the PC has a single internal disk, so disconnect any disk you want to keep first.
4. The offline install takes about 5 minutes. Wait until the screen goes black, then remove the USB drive.
5. On first boot, the PC sets up storage volumes, installs remaining packages, joins Tailscale (if configured), installs `cloudflared` (left off until enabled), installs the recorder, and restarts once into normal operation. This usually takes 5 to 15 minutes, or longer on a slow network (or less with a prebuilt package layer from [`stick/layer.sh`](stick/layer.sh)).

</details>

## Connecting the iPhone app

The iOS app is dark-only, built for iPhone, and not in the App Store. The owner shares it through private TestFlight or builds it from [`ios/`](ios/) on a Mac with Xcode.

- **First setup:** Open the one-time pairing link (valid for 1 year) on the owner's iPhone. [`stick/build.sh`](stick/build.sh) saves it to the `.pairing-link` file and prints where it is. The first phone to open it becomes the owner.
- **Family access:** Family members do not need Tailscale, a VPN, or a server address. The owner sends them an invitation from the app.
- **At home:** The app connects directly to the recorder over HTTPS with a pinned certificate, including alert thumbnail fetches in the notification extension.
- **Away from home:** Nothing is reachable from the internet until you turn on remote access (in the app, or with `JIRIS_ADDRESS` and `JIRIS_TUNNEL_TOKEN_FILE` on the stick). When enabled, `cloudflared` opens an outbound Cloudflare Tunnel to a Unix socket on the recorder with no router ports opened, isolated so it can reach only the recorder and the internet. Only the API is exposed (never `/mcp`), agent tokens are refused there, and live video and playback stream through the same tunnel.

## Updates

Releases are built reproducibly with `bin/bundle` inside an isolated sandbox, signed locally on the owner's computer with `bin/publish` (never in GitHub Actions), and published to GitHub Releases. A spare key is kept offline for recovery.

Each recorder checks GitHub Releases every hour (`jiris-update`), verifies the signature against `/etc/jiris/release-signers`, and installs newer versions without touching recordings or local edits to system files. After switching versions and restarting `jirisd`, the updater runs a health check and rolls back automatically if it fails. If power is lost during an update, `jiris-update recover` finishes or undoes it at the next boot. Optional scheduled restarts (off by default) can apply pending Ubuntu kernel updates during a maintenance window.

## What is not there yet

- Physical hardware testing for Google Coral (PCIe), Intel NPU, and NVIDIA GPU object detection, and bundled drivers for PCIe Coral and NVIDIA.
- Public distribution of the iPhone app (TestFlight is private, with no public link).
- Lower-bitrate secondary recordings for playback on slow mobile links (live video already uses the sub-stream).
- PTZ control, two-way audio, and license plate recognition.

## License

JIris's own code is under the MIT License ([`LICENSE`](LICENSE)) and comes without a warranty. You may use, change, and share it, including commercially, as long as you keep the copyright and license notice. Parts from other projects keep their own licenses, listed below.

Third-party notices are in [`LICENSES/`](LICENSES/):

- Installer code derived from t3os is under the MIT License ([`LICENSES/t3os-MIT.txt`](LICENSES/t3os-MIT.txt)).
- Bundled object-detection packages and models use Apache-2.0 and BSD-3-Clause licenses, and the bundled `numpy` package includes GCC runtime libraries under GPL-3.0 with the GCC Runtime Library Exception ([`LICENSES/detector.md`](LICENSES/detector.md), [`LICENSES/Apache-2.0.txt`](LICENSES/Apache-2.0.txt)). Optional NVIDIA runtime components are downloaded directly by the box when enabled and are not redistributed by JIris.
- Licenses for the recorder's Go libraries are in [`LICENSES/go.txt`](LICENSES/go.txt).

Created in [T3 Code](https://t3.codes).
