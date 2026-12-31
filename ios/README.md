# The iOS app, for agents

- `COPY.md`: every text of the app and who may change it. `Verification.md`: how to build, test and measure.
- The app is native Swift. GPT-6.3 Astra builds the screens, Gemini Neon writes the words (`AGENTS.md`).

## TestFlight

`ios/send.sh` builds the app on a Mac, lets Apple sign it, checks what Apple signed (notifications, the
shared login, the address of the recorder) and sends it. `ios/send.sh --check` does all but the last step.
The top of the script says which keys it needs. They stay outside of this repo.

The binary of WebRTC refers to the microphone, so Apple rejects a build without
`NSMicrophoneUsageDescription`. The app itself never asks for it.

A build works for 90 days. `ios/renew.py` sends a new one when less than 60 are left. It builds the commit
of the newest release, and only when `release-key.pub` or `release-key-spare.pub` in `~/.config/jiris`
belongs to its signature (`docs/releases.md`). So a change of the app that is only on `main` waits for a
release, and it never goes back to an older release than the one it built last.

A timer runs it. **Run a copy that no checkout replaces:** a file in the clone that it builds from would be
code from GitHub that checks itself. Make the copy from a commit that you have read, and again when
`ios/renew.py` changes:

```sh
install -D -m 755 ios/renew.py ~/.local/lib/jiris/renew.py
```

```ini
# ~/.config/systemd/user/jiris-renew.service
[Unit]
Description=Sends the JIris app to TestFlight again before a build is too old
[Service]
Type=oneshot
ExecStart=%h/.local/lib/jiris/renew.py
TimeoutStartSec=3h

# ~/.config/systemd/user/jiris-renew.timer
[Unit]
Description=Every six hours: is it time for a new build of the JIris app
[Timer]
OnCalendar=*-*-* 01/6:10
Persistent=true
[Install]
WantedBy=timers.target
```
