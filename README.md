<p align="center">
  <a href="assets/icon.svg">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
      <img src="assets/logo-light.svg" width="246" alt="JIris">
    </picture>
  </a>
</p>

<p align="center">
JIris is an operating system for a network camera recorder (NVR), built on Ubuntu 26.04 Server. You build a preconfigured USB stick, install it on a PC, and watch live video and events in the native iOS app.
</p>

<p align="center">
  <a href="#hardware-requirements">Hardware</a> ·
  <a href="#making-a-usb-stick-and-installing">USB stick</a> ·
  <a href="#connecting-the-iphone-app">iPhone app</a>
</p>

> **Version 0.1 is early software.** So far it has been tested in virtual machines and with CPU object detection. Real PC installs and hardware accelerators have not yet been tested on physical hardware.

## What it does today

<table>
  <tr>
    <td><strong>Continuous recording (<code>jirisd</code>)</strong><br>
      Records RTSP cameras (H.264, H.265, AAC, Opus, G.711) into one-minute fragmented MP4 files with one-second fragments. A power cut loses about the last three seconds, and phones play files without transcoding.</td>
  </tr>
  <tr>
    <td><strong>Live video and playback</strong><br>
      Live video and recordings start at once over one plain HTTPS request, with scrubbing previews, snapshots, clip exports, timelapses, and WebRTC or HLS for other players.</td>
  </tr>
  <tr>
    <td><strong>Motion and object detection<br>(<code>jiris-detect</code>)</strong><br>
      Runs motion detection, tracking, zones, and object detection (people, cars, dogs, cats, and other COCO labels) in a separate process so a driver crash cannot interrupt recording. Supports automatic failover between accelerators and falls back to the CPU.</td>
  </tr>
  <tr>
    <td><strong>Discovery</strong><br>
      Finds cameras on the local network with ONVIF and tests an address before adding it.</td>
  </tr>
  <tr>
    <td><strong>Alerts and modes</strong><br>
      Alert rules with push notifications, email, webhooks, and MQTT, plus scheduled modes.</td>
  </tr>
  <tr>
    <td><strong>Access and history</strong><br>
      Users, tokens, pairing codes, login attempt limits, and full change history with undo.</td>
  </tr>
  <tr>
    <td><strong>Automation</strong><br>
      The <code>jiris</code> command-line tool and an MCP server at <code>/mcp</code>, both built from the OpenAPI contract.</td>
  </tr>
  <tr>
    <td><strong>Unattended installer (<code>stick/</code>)</strong><br>
      Based on t3os 0.0.9. Sets up LVM storage with separate XFS volumes for settings and recordings, networking, Tailscale, firewall rules, and watchdogs. Can load initial cameras, modes, and alert rules from a JSON file on the stick.</td>
  </tr>
</table>

There is no web interface and no Android app. The recorder serves an API ([`api/openapi.yaml`](api/openapi.yaml)) used by the iOS app ([`ios/`](ios/)), the `jiris` CLI, and the MCP server at `/mcp`.

It checks GitHub for new releases and the Ubuntu, Tailscale, and Cloudflare package servers for updates. It needs no cloud account and sends no telemetry; video, pictures, and events leave the recorder only when you turn on remote access, notifications, or an archive.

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

- **CPU:** Works out of the box with OpenVINO (`dfine-n-640` / `dfine-n-416`), using up to half of the CPU cores (at most 4).
- **Google Coral (USB):** Supported via `libedgetpu` and `libusb-1.0-0` (`mobiledet-320` or `efficientdet-lite1-384`). Not yet tested on real hardware.
- **Google Coral (PCIe):** Requires out-of-tree `gasket` and `apex` kernel modules, which are not bundled. Not yet tested on real hardware.
- **Intel GPU / NPU:** OpenVINO is bundled; Intel graphics also uses `intel-opencl-icd`. Intel NPU requires Intel's user driver, which Ubuntu 26.04 does not include. Not yet tested on real hardware.
- **NVIDIA GPU:** GTX 16, RTX 20, or newer. JIris 0.1 does not install the NVIDIA driver; install Ubuntu 26.04's NVIDIA driver (595) yourself, then run the ~1.3 GB runtime download as root (`/opt/jiris/current/detector/bin/jiris-detect fetch-nvidia`). Not yet tested on real hardware.

</details>

## Making a USB stick and installing

> **Warning: installing JIris can erase the PC's internal disk.**

<details>
<summary><strong>1. Build the installer ISO</strong></summary>

Building runs on macOS or Linux and requires Git, Go (matching [`go.mod`](go.mod)), `zstd`, `xorriso`, `curl`, `ssh-keygen`, and Python 3.14.

Create a config file (for example `~/.config/jiris/build.env`) with `GITHUB_USER` or `SSH_KEYS_FILE` so you can sign in over SSH. Optional variables include `JIRIS_USER`, `JIRIS_NAME`, `JIRIS_HOSTNAME` or `JIRIS_HOSTNAME_PREFIX`, `JIRIS_TIMEZONE`, `JIRIS_PASSWORD_HASH`, `WIFI_SSID` and `WIFI_PASS_FILE`, `TS_AUTHKEY_FILE` and `TS_TAGS`, `JIRIS_ADDRESS` and `JIRIS_TUNNEL_TOKEN_FILE`, `JIRIS_SETUP`, `JIRIS_LAYER`, `JIRIS_APP`, and `BASE_ISO`. See the header of [`stick/build.sh`](stick/build.sh) for details.

```sh
JIRIS_CONFIG=~/.config/jiris/build.env stick/build.sh
```

This downloads the Ubuntu 26.04 Server ISO (about 3 GB, checked by SHA-256), builds the JIris bundle, and writes:

- `stick/.cache/jiris-<version>-<commit>.iso`
- `stick/.cache/jiris-<version>-<commit>.pairing-link`

Keep the ISO, the USB drive, and the `.pairing-link` file private. They contain the pairing link, SSH host key, and any Wi-Fi password, Tailscale key, tunnel token, camera passwords, or console password hash you configured.

</details>

<details>
<summary><strong>2. Write the ISO to a USB drive</strong></summary>

This erases the entire USB drive and verifies every byte.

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
2. The default boot option starts after 5 seconds and installs automatically **only if the PC's internal disks are empty**. If any internal disk has partitions or a filesystem, the installer stops without erasing anything.
3. To install on a PC that already has data, press the down arrow within 5 seconds at the boot menu and choose **ERASE ALL DATA on the internal disk and install JIris**. **This permanently erases everything on the internal disk.** It only runs when the PC has a single internal disk, so disconnect any disk you want to keep first.
4. The offline install takes about 5 minutes. Wait until the screen goes black, then remove the USB drive.
5. On first boot, the PC sets up storage volumes, installs remaining packages, joins Tailscale (if configured), installs `cloudflared` (left off until enabled), and starts the recorder. This usually takes 5 to 15 minutes, or longer on a slow network.

</details>

## Connecting the iPhone app

The iOS app is not in the App Store. The owner shares it through TestFlight or builds it from [`ios/`](ios/) on a Mac with Xcode.

- **First setup:** Open the one-time pairing link (valid for 1 year) on the owner's iPhone. [`stick/build.sh`](stick/build.sh) saves it in a file and prints where that file is. The first phone to open it becomes the owner.
- **Family access:** Family members do not need Tailscale, a VPN, or a server address. The owner sends them an invitation from the app.
- **At home:** The app connects directly to the recorder over HTTPS with a pinned certificate.
- **Away from home:** Nothing is reachable from the internet until you turn on remote access (in the app, or with `JIRIS_ADDRESS` and `JIRIS_TUNNEL_TOKEN_FILE` on the stick). When enabled, `cloudflared` creates an outbound Cloudflare Tunnel to a Unix socket on the recorder with no router ports opened. Only the API is exposed (never `/mcp`), agent access tokens are refused there, and live video goes through the same tunnel.

## Updates

Releases are built reproducibly with `bin/bundle`, signed on the owner's computer with `bin/publish` (never in GitHub Actions), and published to GitHub Releases. Only the spare key is meant to be kept offline.

Each recorder checks GitHub Releases every hour (`jiris-update`), verifies the signature against `/etc/jiris/release-signers`, and installs newer releases without touching recordings or local edits to system files. After switching versions and restarting `jirisd`, the updater runs a health check and rolls back automatically if it fails. If power is lost during an update, `jiris-update recover` finishes or undoes it at the next boot.

## What is not there yet

- Physical PC verification with a real Tailscale key and a Google Coral.
- Hardware testing for Google Coral (USB and PCIe), Intel GPU/NPU, and NVIDIA GPU object detection.
- Public download of the iOS app (TestFlight is private, with no public link).
- PTZ control, two-way audio, and license plate recognition.

## License

JIris's own code is under the MIT License ([`LICENSE`](LICENSE)) and comes without a warranty. You may use, change, and share it, including commercially, as long as you keep the copyright and license notice. Parts from other projects keep their own licenses, listed below.

Third-party notices are in [`LICENSES/`](LICENSES/):

- Installer code derived from t3os is under the MIT License ([`LICENSES/t3os-MIT.txt`](LICENSES/t3os-MIT.txt)).
- Bundled object-detection packages and models use Apache-2.0 and BSD-3-Clause licenses, and the bundled `numpy` package includes GCC runtime libraries under GPL-3.0 with the GCC Runtime Library Exception ([`LICENSES/detector.md`](LICENSES/detector.md), [`LICENSES/Apache-2.0.txt`](LICENSES/Apache-2.0.txt)). Optional NVIDIA runtime components are downloaded directly by the box when enabled and are not redistributed by JIris. Licenses for the recorder's Go libraries are in [`LICENSES/go.txt`](LICENSES/go.txt).

Created in [T3 Code](https://t3.codes).
