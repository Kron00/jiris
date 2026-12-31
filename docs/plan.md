# Plan

For agents. Update it when you finish a part.

## Done

- Installer from t3os 0.0.9, without its agent desktop: disk layout for recordings, first boot,
  Tailscale, firewall, watchdogs (`stick/`). The stick brings the first pairing code and the first
  settings. `tests/vm-install.sh` installs it in a VM, cuts the power, and updates it.
- Releases: `bin/bundle` builds the same bytes from the same commit, `bin/publish` signs on the
  owner's computer, and GitHub Actions only runs `bin/check` (`docs/releases.md`).
- Updater with signed releases, health check, rollback and repair after a power cut
  (`jiris-update`, `tests/test_update.py`).
- API contract (`api/openapi.yaml`). A test checks that every operation in it exists.
- The recorder `jirisd`:
  - reads RTSP cameras (H.264, H.265, AAC, Opus, G.711) and records them without gaps
    (`internal/media`, `internal/record`, `internal/cameras`);
  - live video over WebRTC and HLS, playback, snapshots, exports and timelapses (`internal/export`);
  - motion, tracking, zones and events (`internal/watch`), objects from the detector process
    (`internal/detect`);
  - alert rules with push, email, webhook and MQTT (`internal/alert`), modes with a schedule;
  - users, tokens, pairing codes, limits for wrong logins (`internal/access`);
  - moves recordings to a NAS after some hours, and plays them from there (`internal/archive`). It
    speaks SMB itself: a mount needs root, and a NAS that hangs would block whoever looks at it;
  - history of all changes with undo (`internal/store`);
  - finds cameras with ONVIF and tries an address before it is added (`internal/onvif`).
- Finds people, cars and animals with `jiris-detect` (`detector/`, `docs/detection.md`), measured on a CPU.
- For agents: an MCP server at `/mcp` and the command `jiris`, both made from the contract
  (`internal/agent`).

- Tried with real cameras (4K, H.265, 12 pictures a second) over a slow line: no picture lost in four
  minutes, and live video started within three seconds.
- Release 0.1.0 is out, and the owner's app is on TestFlight. A timer on the owner's computer keeps it
  there (`ios/README.md`).

## Next

1. Install on a real PC, with a real Tailscale key.
2. Days with the real cameras of the owner, next to Blue Iris, and then tune zones and limits.
3. A Coral and a graphics chip in a real PC. So far only tests with the CPU.
4. PTZ, two-way audio, reading number plates. The owner wants a simple app first, so these come
   only when somebody needs them.
5. Drivers for a PCIe Coral and for NVIDIA are not in 0.1 (`docs/detection.md`).

## Choices

- **`jiris-apply` looks at its files each second.** A `systemd.path` unit missed changes: a file that is
  renamed right after it was made, and a change that comes when the service ends.
- **Releases are signed on the owner's computer, not in GitHub Actions.** Whoever gets into the
  GitHub account can then not send code to the cameras. The PCs know a second key that is offline.
- **cloudflared comes from Cloudflare's apt repository** with its key in this repo, and a pin allows
  only this one package. `unattended-upgrades` updates it. It runs only when the owner turned access
  from outside on.
- **Recordings are one-minute fragmented MP4 files** with a part each second, and phones play them
  without converting. An open file goes to the disk every two seconds, so a power cut loses about
  three. A file comes into the index only when it is on the disk (`internal/record`). Other files
  that have to survive go through `internal/safefile`.
- **Accelerators run in a process of their own.** The Coral driver is old and can crash. Recording
  must not notice. A USB Coral needs only a user library. A PCIe Coral also needs the `gasket`
  kernel module, which Google no longer maintains, so it needs a community version for Linux 7.
- **Phones that are away reach the box through a Cloudflare Tunnel.** The owner chose it. cloudflared
  connects from the box to the outside, so no port is open on the router, and the app needs no VPN.
  It ends at a Unix socket of the recorder, and only what comes from there counts as public: it gets the API,
  but not `/mcp`. At home the app talks to the box directly over HTTPS with a pinned certificate
  (`GET /local`). Cloudflare's terms restrict much video on normal plans, so live video
  goes directly between phone and box with WebRTC when the networks allow it.
- **The first goal is the setup that the owner has in Blue Iris,** and then to tune it. The file
  `initial-settings.json` of the stick can bring all cameras, modes and alerts (`internal/api/first.go`).
