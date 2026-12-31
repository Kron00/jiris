# iOS verification for agents

Use the committed Xcode project. If the target layout changes, regenerate it with XcodeGen 2.44.1 from `project.yml`. The only runtime package is WebRTC, pinned in the project and SwiftPM lockfile.

## Recorder fixture

Run from this directory with Python 3.10 or later and ffmpeg with libx264.

```sh
python3 MockServer/server.py --tiles 16
```

The fixture listens only on localhost. It generates synthetic fMP4 HLS, thumbnails and an MP4 export in a temporary directory and returns HTTP 406 to WHEP offers. It has no real cameras, audio, notifications or account database. Its changes last until restart. Use the 16-tile configuration for scrolling measurements.

For interactive simulator use, create an ignored `Config/Local.xcconfig` with the following value. Remove the override before a distribution build.

```xcconfig
JIRIS_SERVER = http:/$()/localhost:8799
```

Sign in as `admin`, `operator` or `viewer` with the fixture password `demo`. For pairing, use `jiris://pair?host=localhost&code=DEMO` once per server run. Plain HTTP is limited to localhost in Debug simulator builds. A normal simulator build uses Xcode's local ad hoc signature and exercises Keychain. An unsigned build checks compilation only.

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

The simulator-only argument `-measure-wall` logs measurements to the `JIris` subsystem in category `Simulator`. Combined with `-mock` it restores a fixture admin session. Without `-mock` it uses the ordinary sign-in and Keychain path.

- Warm the snapshot cache with one visit, then relaunch the app process with the device tools. The startup interval is process creation to the second display-link callback after the cached still is assigned. This is a display estimate. XCTest launches also include automation startup.
- The scrolling test uses XCTest's scrolling and deceleration signpost metric. The simulator can report duration alone. A display link separately counts gaps longer than the nearest 60 Hz interval while scrolling. This measures main-thread callback timing. It cannot count frames actually presented by a physical display.
- The open/close test waits for the main stream to decode a frame on each of 20 visits. Compare process physical footprint 800 ms after each close. Compare warmed iterations separately from initial decoder and UI allocation.
- For a stall check, suspend only the local mock process long enough to drain the HLS buffer. The video must lose the live indicator and show the localized stale warning, then reconnect after the fixture resumes.

Run the root private check before pushing. Keep local configurations, screenshots, recordings, generated video, certificates, logs and build products out of version control.
