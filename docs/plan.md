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
- API contract (`api/openapi.yaml`).
- Reading RTSP cameras (H.264, H.265, AAC, Opus) and recording them without gaps
  (`internal/media`, `internal/record`).

## Next

1. `jirisd`: database, users and tokens, cameras, health, index of recordings, deleting old ones.
2. Live video (WebRTC and HLS), playback, export. G.711 sound, which many cameras send.
3. ONVIF: find cameras, PTZ, talk. Motion, then detection on Coral, OpenVINO, NVIDIA and CPU.
4. Events, alert rules, profiles, push through APNs, email, webhooks, MQTT.
5. The `jiris` command and the MCP server for agents. History of changes with undo.
6. Install on a real PC, with a real Tailscale key and a Coral. Then the first release
   (`docs/releases.md`).
7. An update can bring new unit files and package names, but nothing enables or installs them on a PC
   that is installed already. The updater needs a step for that before a release needs it.

The iOS app (`ios/`) is built at the same time against the contract.

## Choices

- **Releases are signed on the owner's computer, not in GitHub Actions.** Whoever gets into the
  GitHub account can then not send code to the cameras. The PCs know a second key that is offline.
- **cloudflared comes from Cloudflare's apt repository** with its key in this repo, and a pin allows
  only this one package. `unattended-upgrades` updates it. It runs only when the owner turned access
  from outside on.
- **Recordings are one-minute fragmented MP4 files** with a part each second. A power cut loses one
  part, and phones play them without converting.
- **Accelerators run in a process of their own.** The Coral driver is old and can crash. Recording
  must not notice. A USB Coral needs only a user library. A PCIe Coral also needs the `gasket`
  kernel module, which Google no longer maintains, so it needs a community version for Linux 7.
- **How phones reach the box without Tailscale: not decided, the owner decides.** Proposal:
  Tailscale Funnel on the box gives the API a public HTTPS address with no open port on the router and
  no app on the phone. Its bandwidth is limited, so live video goes directly between phone and box
  with WebRTC when the networks allow it. Cloudflare Tunnel is not a good base, because its terms
  restrict video on normal plans. The other way is a small relay on the owner's own server.
