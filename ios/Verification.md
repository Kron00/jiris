# iOS verification for agents

Use the committed Xcode project. If the target layout changes, regenerate it with XcodeGen 2.44.1 from `project.yml`. The app uses only system frameworks and has no external Swift packages.

## Recorder fixture

Run from this directory with Python 3.10 or later and ffmpeg with `libx264` and `libx265`.

```sh
python3 MockServer/server.py --tiles 16
```

The fixture listens only on localhost (default port `8799`, override with `--port`). It generates synthetic H.264 sub streams, H.265 main streams, 24-hour looping on-demand recordings, strip JPEG packs (`docs/stream.md`), legacy fMP4 HLS for `Review.swift`, thumbnails and an MP4 export in a temporary directory (`--media <dir>` reuses generated files across runs). Add `--delay 60 --rate 8` to simulate a phone network (`60 ms` one-way delay and `8 Mbit/s` shared cap). It has no real cameras, notifications or account database. Its changes last until restart. Use the 16-tile configuration for scrolling measurements.

For Timeline, use `python3 MockServer/server.py --timeline` instead. This mode sets three cameras and two days of history. The most recent 24 hours contain 26 events per camera, a 20-minute recording gap ending one hour before startup and a quiet stretch over five hours long. Add `--delay 100 --rate 5` to simulate 100 ms per request and a shared 5 Mbit/s downlink. Reopen the app after signing out for a cold cache.

On an iPhone simulator Release build with `SWIFT_ACTIVE_COMPILATION_CONDITIONS=JIRIS_METRICS`, read the `JIris` subsystem. Compare `first scrub previews` with the first `review seek`. For each gesture the display link records frame intervals, those above 16.7 and 33 ms and the longest interval in microseconds. `lag` counts callbacks where the assigned picture has differed from the closest decoded sample for more than 100 ms. `held` counts callbacks where time is moving but the preview has stayed unchanged for over 100 ms. `distant` compares the sample’s source timestamp with the playhead, which also includes the recorder’s sampling interval. `empty` counts callbacks without a cached image. Pair `finger lifted` with the following `review frame` for total resume latency including deceleration, and `review seek` with that same frame for playback startup.

For interactive simulator use, create an ignored `Config/Local.xcconfig` with the following value. Remove the override before a distribution build.

```xcconfig
JIRIS_SERVER = http:/$()/localhost:8799
```

Sign in as `admin`, `operator` or `viewer` with the fixture password `demo`. For pairing, use `jiris://pair?host=localhost&code=DEMO` once per server run. Plain HTTP is limited to localhost in Debug or explicitly instrumented simulator builds. A normal simulator build uses Xcode's local ad hoc signature and exercises Keychain. An unsigned build checks compilation only.

## Checks

`testRecorderKeyboardCoversTabsAndDismissalRestoresThem` needs the keyboard on the screen. When the simulator thinks that it has a hardware keyboard, the test fails. Then run `xcrun simctl spawn "$DEVICE_ID" defaults write com.apple.keyboard.preferences AutomaticMinimizationEnabled -bool false`, and the same with `HardwareKeyboardLastSeen`.

Measure start times only when the load of the Mac is low. Right after a simulator boots, the launch screen stays 3 to 5 s instead of 1 s.

Set `DEVICE_ID` to the single iPhone 17 simulator selected with the device tools. Set `DERIVED` to a dedicated folder outside the checkout. Keep the fixture running for UI tests.

```sh
python3 check_copy.py
python3 MockServer/check_pin.py
xcodebuild -project JIris.xcodeproj -scheme JIris \
  -destination "platform=iOS Simulator,id=$DEVICE_ID" -derivedDataPath "$DERIVED" \
  -parallel-testing-enabled NO -jobs 2 test
xcodebuild -project JIris.xcodeproj -scheme JIris -configuration Release \
  -destination "platform=iOS Simulator,id=$DEVICE_ID" -derivedDataPath "$DERIVED" \
  -jobs 2 ONLY_ACTIVE_ARCH=YES CODE_SIGNING_ALLOWED=NO build
```

The pin check uses a temporary self-signed certificate and a local TLS server. It verifies that an incorrect fingerprint transmits no HTTP request and that the health probe contains no bearer token. The next request must be authenticated.

UI tests use the Debug simulator argument `-mock` for an isolated session. This keeps the test users out of the real Keychain. To run just the benchmark, append `-only-testing:JIrisUITests/WallPerformance` to the test command. For the functional tests alone use `-skip-testing:JIrisUITests/WallPerformance`.

## Performance measurements

The Debug simulator argument `-measure-wall` logs measurements to the `JIris` subsystem in category `Simulator`. Combined with `-mock` it restores a fixture admin session. Without `-mock` it uses the ordinary sign-in and Keychain path.

For Release measurements, use the Release build command above with `SWIFT_ACTIVE_COMPILATION_CONDITIONS=JIRIS_METRICS` in place of `CODE_SIGNING_ALLOWED=NO`. This explicitly enables simulator counters and localhost HTTP. A normal Release build excludes them. Install only on the chosen simulator, sign in through the fixture and keep the same session between runs. Use the device tools for input and launch. Read only the JIris subsystem in the simulator log.

Use `--tiles 4` for home and phone-network startup/tap/playback latency and `--tiles 16` with the single-column `Large` wall for scrolling and memory measurements. Take the median of three process launches per configuration. Pan up and back 200 points over 1.15 seconds each way. Then fling 440 points up and back. Count the first pair and a warmed pair separately. Wait for deceleration before reading the counters.

- Warm the snapshot and camera-list cache with one visit, then relaunch the app process with the device tools. The startup cached-picture interval is process creation to the second display-link callback after the first cached still is assigned. The first live picture interval (`tile stream`) is process creation to the first decoded live frame enqueued on a wall tile. XCTest launches also include automation startup.
- The scrolling test uses XCTest's scrolling and deceleration signpost metric. The simulator can report duration alone. A display link separately counts gaps longer than the nearest 60 Hz interval while scrolling. This measures main-thread callback timing. It cannot count frames actually presented by a physical display.
- The open/close test waits for the main H.265 stream to decode a frame (`camera.main.ready`) on each of 20 visits. Compare process physical footprint 800 ms after each close. Compare warmed iterations separately from initial decoder and UI allocation.
- For a stall check, suspend only the local mock process (`SIGSTOP`) for 5 seconds. Live tiles must lose the live indicator and show the localized stale warning (`Not live`) after 3 seconds without a frame, then reconnect automatically after `SIGCONT`.

Run the root private check before pushing. Keep local configurations, screenshots, recordings, generated video, certificates, logs and build products out of version control.

### Release reference run (Direct HTTP Stream vs WebRTC/HLS)

iPhone 17 simulator (iOS 27.3), 60 Hz display link, optimized Release Swift (`JIRIS_METRICS`), fixture signed in via Keychain, warm disk cache. Baseline (`Before`) was `origin/live-instant` (WebRTC + HLS fallback; the fixture returned HTTP 406 immediately to WHEP, whereas a real box away from home also waited 3000 ms for STUN before falling back to HLS). `After` is `app-stream` (direct HTTP streaming per `docs/stream.md`). Latency values are medians of three cold process launches (`--tiles 4`); scrolling and 20-open memory used `--tiles 16` in single-column `Large` layout.

| Metric | Home before | Home after | Phone before (`60 ms`, `8 Mbit/s`) | Phone after (`60 ms`, `8 Mbit/s`) |
|---|---:|---:|---:|---:|
| First app code (`entry`), ms | 272 | 245 | 265 | 247 |
| App initialized, ms | — | 304 | — | 311 |
| `didFinishLaunching`, ms | 1290 | 1294 | 1330 | 1533 |
| Process start to first cached picture, ms | 1913 | 2689 | 1797 | 3034 |
| Process start to first LIVE picture (`tile stream`), ms | 3378 | 1127 | 3874 | 1364 |
| Tap camera to first large picture (`main`), ms | 544 | 30.6 | 608 | 111.1 |
| `play` to first picture, ms | 517 | 4.0 | 877 | 72.8 |
| Missed 60 Hz callbacks, 16-tile slow pans (first / warmed) | 2 / 0 | 3 / 0 | — | — |
| Missed 60 Hz callbacks, 16-tile rapid flings (first / warmed) | 0 / 0 | 0 / 0 | — | — |
| Physical memory after 20 opens (`phys_footprint`), MB | 93.3 | 86.4 | — | — |
| Release simulator app bundle size (`JIris.app`), MB | 34.4 | 6.5 | — | — |

Notes from the reference run:
- Prewarmed wall live streams decoded and enqueued their first H.264 frame at `1127 ms` (home) and `1364 ms` (phone) from `p_starttime` — **167–170 ms before `didFinishLaunching` completed** on this simulator (`1294 ms` / `1533 ms`). The `< 400 ms` / `< 900 ms` absolute process-start targets remain bounded on the iOS Simulator by SpringBoard/dyld/UIKit launch time (and high concurrent host load of `38–189` during the shared-Mac run); retest cold process launch on a physical iPhone.
- `Process start to first cached picture` before rendered only a single dimmed still on a minimal splash view (`StartingWall`) and waited until `3378 ms` for live video; after renders the full wall (`Home` + all cached stills at 100% + live `VideoSurface` layers already decoded) on frame 1 (`still assigned` at `1695 ms` home / `2074 ms` phone).
- All 611 display-link callbacks across the four 16-tile rapid flings (first and warmed pairs) had `0` misses (longest interval `16.67 ms`), and `WallPerformance.testScrolling` measured `2.483 s` average (`0.553%` RSD).
- Physical memory after 20 opens plateaued from visit 10 (`86.3 MB`) through visit 20 (`86.4 MB`), with no leak.
- Stall check passed: `SIGSTOP` for `5.2 s` switched visible tiles from `Live` to `Not live`, and `SIGCONT` restored `Live` within `3.5 s`.
