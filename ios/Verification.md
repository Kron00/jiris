# iOS verification for agents

Use the committed Xcode project. If the target layout changes, regenerate it with XcodeGen 2.44.1 from `project.yml`. Live video, recording playback and strip previews use the recorder's direct streams. No third-party runtime package is required.

## Recorder fixture

Run from this directory with Python 3.10 or later and ffmpeg with libx264 and libx265.

```sh
python3 MockServer/server.py --tiles 16
```

The fixture listens only on localhost. It generates moving pictures and test tones, serves direct streams and strip previews, and supplies an MP4 export. It has no real cameras, notifications or account database. Its changes last until restart. Use the 16-tile configuration for scrolling measurements.

For Timeline, use `python3 MockServer/server.py --timeline` instead. This mode sets three cameras and two days of history. The most recent 24 hours contain 26 events per camera, a 20-minute recording gap ending one hour before startup and a quiet stretch over five hours long. Add `--delay 100 --rate 5` to simulate 100 ms per request and a shared 5 Mbit/s downlink. Reopen the app after signing out for a cold cache.

On an iPhone simulator Release build with `SWIFT_ACTIVE_COMPILATION_CONDITIONS=JIRIS_METRICS`, read the `JIris` subsystem. Compare `first scrub previews` with the first `review seek`. For each gesture the display link records frame intervals, those above 16.7 and 33 ms and the longest interval in microseconds. `lag` counts callbacks where the assigned picture has differed from the closest decoded sample for more than 100 ms. `held` counts callbacks where time is moving but the preview has stayed unchanged for over 100 ms. `distant` compares the sample’s source timestamp with the playhead, which also includes the recorder’s sampling interval. `empty` counts callbacks without a cached image. Pair `finger lifted` with the following `review frame` for total resume latency including deceleration, and `review seek` with that same frame for playback startup.

For interactive simulator use, create an ignored `Config/Local.xcconfig` with the following value. Remove the override before a distribution build.

```xcconfig
JIRIS_SERVER = http:/$()/localhost:8799
```

Sign in as `admin`, `operator` or `viewer` with the fixture password `demo`. For pairing, use `jiris://pair?host=localhost&code=DEMO` once per server run. Plain HTTP is limited to localhost in Debug or explicitly instrumented simulator builds. A normal simulator build uses Xcode's local ad hoc signature and exercises Keychain. An unsigned build checks compilation only.

## Checks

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

For Release measurements, use the Release build command above with `SWIFT_ACTIVE_COMPILATION_CONDITIONS=JIRIS_METRICS` in place of `CODE_SIGNING_ALLOWED=NO`. This explicitly enables simulator counters, localhost and isolated test sign-in. A normal Release build excludes them. Install only on the chosen simulator, sign in through the fixture and keep the same session between runs. Use the device tools for input and launch. Read only the JIris subsystem in the simulator log.

Use both `--tiles 4` and `--tiles 16` with the single-column wall so both scroll. Take the median of three process launches per configuration. Pan up and back 200 points over 1.15 seconds each way. Then fling 440 points up and back. Count the first pair and a warmed pair separately. Wait for deceleration before reading the counters.

- Warm the snapshot cache with one visit, then relaunch the app process with the device tools. The startup interval is process creation to the second display-link callback after the cached still is assigned. This is a display estimate. XCTest launches also include automation startup.
- The scrolling test uses XCTest's scrolling and deceleration signpost metric. The simulator can report duration alone. A display link separately counts gaps longer than the nearest 60 Hz interval while scrolling. This measures main-thread callback timing. It cannot count frames actually presented by a physical display.
- The open/close test waits for the main stream to decode a frame on each of 20 visits. Compare process physical footprint 800 ms after each close. Compare warmed iterations separately from initial decoder and UI allocation.
- For a stall check, suspend only the local mock process until the live picture stops advancing. The video must lose the live indicator and show the localized stale warning, then reconnect after the fixture resumes.

Run the root private check before pushing. Keep local configurations, screenshots, recordings, generated video, certificates, logs and build products out of version control.

### Historical reference run before the direct stream engine

iPhone 17 simulator, 60 Hz display link, one column, optimized Swift, fixture signed in via Keychain. The baseline was 395ce64 with the same timing probes and exact fixture tile counts. Time values below are medians of three new processes using a warm disk cache. The layout checkpoint is the first task on the launch view. Only the first camera's cached image is shown during launch, marked stale.

| Metric | Four before | Four after | Sixteen before | Sixteen after |
|---|---:|---:|---:|---:|
| First app code, ms from process creation | 233 | 234 | 234 | 237 |
| Keychain start, ms from process creation | 1145 | 236 | 1151 | 238 |
| Keychain read duration, ms | 4 | 8 | 4 | 8 |
| JPEG decode duration, ms | 36 | 35 | 38 | 36 |
| Decoded JPEG ready, ms from process creation | 1185 | 282 | 1193 | 287 |
| First layout checkpoint, ms from process creation | 1284 | 1275 | 1285 | 1281 |
| Cached display estimate, ms from process creation | 1952 | 1794 | 1954 | 1839 |
| Missed callbacks during slow gestures | 0 | 0 | 0 | 0 |
| Missed callbacks during rapid flings | 0 | 0 | 10 | 8 |

With sixteen cameras, the reverse gesture began 1.65 seconds after the first command returned, while the wall was still decelerating. Allowing 4.5 seconds between the flings gave zero misses over 343 measured intervals before and 345 after. Retest both cases on a phone. The one-second cached display target remains open. The launch delegate's first checkpoint was already 1.16 seconds after process creation on this simulator. No database is opened during launch.
