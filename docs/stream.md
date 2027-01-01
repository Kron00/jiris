# The direct stream

How the app shows live video and recordings. One request, and the picture starts at once: the recorder has
the newest key frame of each camera in memory, so nothing has to be made, looked up or agreed on first. It
works the same at home and through the tunnel. WebRTC and HLS stay for other players.

| Request | What comes |
|---|---|
| `GET /cameras/{id}/live/stream?stream=sub` | Live, from the last key frame on, until somebody hangs up |
| `GET /cameras/{id}/recording/stream?from=…` | The recording, from the key frame at or before `from` on |
| `GET /cameras/{id}/recording/stream?from=…&still=true` | Only that key frame |
| `GET /cameras/{id}/recording/strip?from=…&to=…&every=60` | Small pictures for scrubbing, one for every 60 seconds (`width` optionally downscales up to 480 px) |

The login is the normal `Authorization` header. The body has the type `application/x-jiris-stream`. It is a
row of records without anything in between:

| Bytes | What |
|---|---|
| 0 | Kind, see below |
| 1 | Flags. 1: a picture that a decoder can start with. 2: time jumped before this one, because nothing was recorded in between |
| 2–3 | 0 |
| 4–7 | How many bytes follow after the head of 16 bytes. Big endian, like all numbers here |
| 8–15 | When it was, in microseconds since 1970 (signed). For video and sound this is the time to show it |

| Kind | What follows |
|---|---|
| 1 | Settings of the video: `avc1` or `hvc1`, then each parameter set after its length in 2 bytes. H.264: SPS, PPS. H.265: VPS, SPS, PPS. It comes before the first picture, and again when the camera changes |
| 2 | One picture: its NAL units, each after its length in 4 bytes. This is what `CMSampleBuffer` wants. Pictures come in the order of decoding |
| 3 | Settings of the sound: `aac ` and the AudioSpecificConfig. Only with `audio=true` |
| 4 | One frame of the sound |
| 5 | The end of the recordings. Nothing follows. Live has no such record |
| 6 | One JPEG, about 480 pixels wide |

A reader skips kinds that it does not know.

- **Live** starts with all pictures since the last key frame, at once. Decode them as fast as possible and show
  the newest. When a phone is too slow, the recorder leaves out pictures up to the next key frame. The body
  ends when the camera stops sending: ask again, the recorder waits up to 8 seconds for the camera.
- **A recording** comes 3 seconds ahead of the time that it plays, and then as fast as it plays (`speed`, 1 to
  16, only key frames above 4). The pictures between the key frame and `from` come first and have earlier
  times. To pause, hang up and keep the picture. To seek, make a new request. Where nothing was recorded, it
  goes on with the next recording and sets flag 2.
- **The small pictures** are made while the camera records, every 2 seconds, and stay on the disk of the PC as
  long as their recordings, also when those are on the NAS. For each step of `every` seconds, counted from
  1970, comes the first picture in it. At most 2000 in one answer. A step without a picture is left out.
  An answer about a time that is over can be kept as long as one likes: it never changes.

## Local display socket

The local camera wall (`jiris-display`) connects to `jirisd` over a dedicated Unix socket at
`/run/jiris-display/display.sock` (`2750` `jiris:jiris-display` directory, `0660` socket). It is kept outside
`/run/jiris` so `cloudflared` (`jiris-tunnel.service`) and `jiris-detect.service` cannot reach it, and it never
grants access to `/run/jiris/local.sock` or admin/user data.

The display socket is strictly read-only (`GET` only) and exposes only three routes:

| Request | What comes |
|---|---|
| `GET /api/v1/display/state` | View-only JSON: `mode` (`off`, `wake`, `always`), `setup_ready`, ordered `cameras` (`id`, `name`, `online`, `sub_width`, `sub_height`, `main_width`, `main_height`), and `last_wake_at` (RFC 3339 or `null`, non-motion detected objects only) |
| `GET /api/v1/display/events` | Minimal SSE stream emitting only `event: state`, `event: wake` (non-motion detected object starts), and periodic keepalive comments |
| `GET /api/v1/cameras/{id}/live/stream` | Direct live video (`?stream=sub` or `?stream=main`), without a bearer token on this local-only socket |

Every other path and every non-`GET` method on `display.sock` is refused (`403`). `/api/v1/display/state` and
`/api/v1/display/events` are not reachable over HTTP, HTTPS, the tunnel, or `/run/jiris/local.sock`.

To avoid missing state transitions, clients **must** open `GET /api/v1/display/events` (waiting for its initial
`: hello` handshake) **before** requesting `GET /api/v1/display/state`, and reload `/api/v1/display/state` after
every reconnect. Clients must not assume that a `wake` event's `camera_id` or `last_wake_at` belongs to the
current enabled camera list.
