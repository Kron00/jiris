# Plan

For agents. Update it when you finish a part.

## Done

- Installer from t3os 0.0.9, without its agent desktop: disk layout for recordings, first boot,
  Tailscale, firewall, watchdogs (`stick/`). The stick brings the first pairing code and the first
  settings. `tests/vm-install.sh` installs it in a VM, cuts the power, and updates it.
- Releases: `bin/bundle` builds the same bytes from the same commit, `bin/publish` signs on the
  owner's computer, and GitHub Actions only runs `bin/check` (`docs/releases.md`). Each week it also
  asks for known holes in Go, its modules and the packages of the detector (`bin/holes`).
- Updater with signed releases, health check, rollback and repair after a power cut
  (`jiris-update`, `tests/test_update.py`).
- API contract (`api/openapi.yaml`). A test checks that every operation in it exists.
- The recorder `jirisd`:
  - reads RTSP cameras (H.264, H.265, AAC, Opus, G.711) and records them without gaps
    (`internal/media`, `internal/record`, `internal/cameras`);
  - live video and recordings in one request that starts at once (`docs/stream.md`), small pictures for
    scrubbing (`internal/strip`), WebRTC and HLS for other players, snapshots, exports and timelapses
    (`internal/export`);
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
- The single-camera viewer keeps the same display layer through rotation, with pinch and pan,
  camera switching, recent events and a link to that camera on the timeline (`ios/App/Viewer.swift`).
  Event clips use the same player and open at the marked still before muted playback. The viewer
  can scrub, replay, move between events or open the timeline at the event (`ios/App/EventView.swift`).
- The app opens on the wall with the last pictures, and live video comes over them. With the real recorder through
  the tunnel, in a simulator: 0.5 to 1.4 s after the tap, before about 2 s. In the Timeline the picture follows the
  finger, is sharp 0.6 to 0.9 s after letting go (before 1.5 to 2.5 s), and the previous event plays after 0.8 s.
- The app draws its own tab bar (`HomeBar` in `ios/App/JIris.swift`) and has no `TabView`. The bar of iOS 26 is
  glass, and it flashed up at each start before it could be hidden.
- A picture may only uncover the player when a frame of its own request is decoded (`VideoStream.hasPicture`).
  Before, a switch in the Timeline showed the old camera again for up to 0.3 s.
- The iOS app asks before pairing with an unfamiliar recorder or a pinned local address. It queues
  offline sign-outs in Keychain. Admins can revoke a user's access and see which tokens belong to agents.

- It runs on the owner's PC with real 4K cameras and a USB Coral (12 ms a picture) since 2026-12-31, in
  place of Blue Iris. An update there cost less than a second of recording.
- The direct stream with the three real 4K cameras, on the PC itself: the first picture is there after less
  than 1 ms, before it was 3,056 ms with WebRTC and 2,684 ms with HLS. 36 viewers of 4K at the same time: 0 to
  11 ms, and 15 % of one core. A recording starts after 1 ms.
- The same through the Cloudflare Tunnel, with seven streams at once: the first live picture after 0.1 to
  0.7 s, small pictures after 0.1 s, a recording after 0.7 s. Cloudflare passes the stream on without
  keeping it back.
- With `bbr` instead of `cubic` as the way of sending, through the tunnel, median and worst of 15 jumps into 4K
  recordings: 0.56 and 0.85 s until the sharp picture, before 0.80 and 1.61 s. Its key frame has 660 kB. The PC
  itself needs 3 ms for it, so the rest is the line.
- The picture of an event carries the box of the object in the same file, so both always fit
  (`internal/watch/box.go`). Phones draw it.
- On iPhone, detection alerts show the camera name first and the event type beneath it. The small
  picture frames the subject. A long press shows the full still with only the detection box.
- On slow lines, the recorder scales event thumbnails and strip frames down on demand (`?width=`) behind
  a bounded resize queue and LRU cache, while the iOS app caches events and thumbnails in memory and on
  disk and streams compact scrub previews while dragging.
- After a security audit: ffmpeg runs in a jail, the tunnel reaches only the recorder, a PC whose kernel
  hangs restarts, and the owner can let the PC restart for a new kernel (`updates.restart`, off until the
  owner says yes).
- Password managers fill in the login of the app: the app and the address name each other
  (`getAppSite` in `internal/api/settings.go`, `webcredentials:` in `ios/Config/App.entitlements`).
- Motion-guided ROI cropping and fast event start (`internal/watch`, `internal/detect`, `detector/`):
  `watch` decodes native-aspect full-range BT.601 YUV420p (up to 1280 × 720, zero ffmpeg restarts on detector
  failover), runs zero-allocation Y-plane motion with connected-component multi-ROI extraction, bursts
  at 15 FPS on new motion with a latest-frame slot and 2-hit fast confirmation (>= 120 ms) for clear sightings, and
  publishes YCbCr thumbnails atomically before syncing durability in the background. On 16:9 distant-person
  scenes (`detector/evaluate.py --distant`), `mobiledet-320` person AP50 jumped from 0.16 to 0.39 day
  (0.12 to 0.30 night) and `dfine-n-640` from 0.33 to 0.55 day (0.25 to 0.38 night); first-person
  frame-to-event latency dropped from 614 ms to 150 ms.
- Presence, quiet notifications, per-camera mutes, and burst backoff on the box and API
  (`api/openapi.yaml`, `internal/store/presence.go`, `internal/api/presence.go`, `internal/alert/decide.go`):
  adds admin-only `settings.home`, per-user `/me/notifications`, `/me/presence` (with single-phone
  ownership, monotonic timestamps, and strict local-subnet LAN validation), `/me/mutes/{id}`,
  rollback-safe SQLite migration 5 (`presence`, `mutes`), per-`(user, event)` push decisions with
  30 s LAN-proof challenges, 12 h home trust expiry, and 0/5/15/30/+15 min burst backoff, plus
  exact APNs headers/payloads for loud (`time-sensitive` + optional `quiet_if_home`), system
  (`active`), and quiet (`passive`) deliveries.
- iPhone notifications and presence (`ios/App/Notifications.swift`, `ios/App/Presence.swift`,
  `ios/Notification/`). Account → Notifications controls push delivery, quiet hours at home,
  loud nights and camera mutes. Lock Screen actions mute one camera for 30 minutes or two hours.
  The app queues geofence changes and sends them to the saved recorder address first, even
  when a suspended phone still has a cached Wi-Fi route. The extension silences eligible
  Time Sensitive alerts only after a successful pinned LAN check within one second.
  Older recorders keep the phone notification toggle. Physical iPhone verification of
  background fence transitions, cellular timing and Lock Screen delivery remains open.
- Local screen camera wall (`internal/display/`, `jiris-display.service`, `bin/bundle`,
  `stick/root/usr/local/lib/jiris/console`, `stick/root/usr/local/sbin/jiris-apply`):
  runs as a `DynamicUser` (`jiris-display` symlink to `jirisd`) over the restricted read-only
  `/run/jiris-display/display.sock`, drawing directly to `/dev/fb0` on text-mode `tty8` (never
  `KD_GRAPHICS`, `VT_PROCESS`, KMS master, or raw keyboard mode) so `Ctrl+Alt+F1` always returns
  a working login prompt even if frozen, with `ExecStopPost=+` returning to `tty1` on stop/crash.
  Decodes via jailed software `ffmpeg` (`internal/jail`, no VAAPI/graphics access) with aspect-fill
  grid layouts, 2 s single-camera main-stream upgrade with CPU fallback, 10-minute `wake` sleep
  and `FBIOBLANK` powerdown, 5-minute idle auto-return from `tty1`, connector/lid/kernel-error
  gating, and `tty1` `READY` screen hint when `display.mode != off`.

## Next

1. Days with the real cameras of the owner, and then tune zones and limits.
2. Events from a graphics chip in a real PC. So far the Coral and the CPU.
3. A small recording next to the 4K one, for slow lines. Recordings are only 4K with 4 to 6 Mbit/s, so a phone with
   5 Mbit/s waits 1 to 2 s after a jump. Live video has the small stream already.
4. PTZ, two-way audio, reading number plates. The owner wants a simple app first, so these come
   only when somebody needs them.
5. Drivers for a PCIe Coral and for NVIDIA are not in 0.1 (`docs/detection.md`).

## Choices

- **`jiris-apply` looks at its files each second.** A `systemd.path` unit missed changes: a file that is
  renamed right after it was made, and a change that comes when the service ends.
- **Releases are signed on the owner's computer, not in GitHub Actions.** The GitHub
  account alone can then not make a release. It can change `main`, and so what the next release has:
  `bin/publish` prints the commits, and runs their code where no key is visible. The PCs know a second
  key that is offline.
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
  for phones only: tokens of agents and `/mcp` get 403 there, because such a token never ends and is in files. At home the app talks to the box directly over HTTPS with a pinned certificate
  (`GET /local`).
- **Live video is a plain HTTP answer, also through the tunnel** (`docs/stream.md`). WebRTC needed three
  seconds to agree on a way, and between a phone network and a home it often found none. Then the app fell
  back to HLS and tried again and again, until the limit for open views was reached. Cloudflare's terms
  restrict much video on normal plans. So the app takes the small stream away from home until somebody
  opens one camera, and it hangs up when nobody looks.
- **The PC sends with `bbr`** (`sysctl.d/91-jiris-network.conf`). One connection of the tunnel got 11 Mbit/s of a line
  that carries 42, because `cubic` slows down at each lost packet and starts slowly again after each pause. QUIC
  between cloudflared and Cloudflare was slower than HTTP/2: 24 instead of 38 Mbit/s for six requests at once.
- **A phone that is slow gets fewer pictures, not later ones.** Each viewer has a short queue, and the kernel
  may hold only 128 KB for it. When that is full, the phone gets the next key frame and goes on from there.
- **Small pictures for scrubbing are made while recording,** one every two seconds, from the small stream. A
  day of one camera is under 1 GB. Making them when somebody scrubs would take seconds each time.
- **The first goal is the setup that the owner has in Blue Iris,** and then to tune it. The file
  `initial-settings.json` of the stick can bring all cameras, modes and alerts (`internal/api/first.go`).
- **ffmpeg runs in a jail** (`internal/jail`). It decodes what cameras send, and Ubuntu is slow with fixes.
  Landlock and seccomp need no rights and no other program, and one start takes 0.1 ms longer. ffmpeg gets
  its video over a pipe, no network, and only the files of the one export. H.265 does not go through VAAPI
  until Ubuntu has the fix for CVE-2026-125202.
- **The tunnel has its own DNS servers and no access to `lo`.** Its routes come from Cloudflare, so somebody
  who gets into that account can choose them. The DNS of Ubuntu is at 127.0.0.53, and SSH and the API
  answer there too, because they listen on all addresses. What stays open is the internet, and with it the
  public address of the router.
- **The software watchdog is the last one that is tried,** and never in a VM. PID 1 has two minutes. In a
  test with a slow, busy disk it did not answer for 16 s.
