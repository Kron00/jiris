# The iOS app, for agents

- `COPY.md`: every text of the app and who may change it. `Verification.md`: how to build, test and measure.
- The app is native Swift. GPT-6.3 Astra builds the screens, Gemini Neon writes the words (`AGENTS.md`).

## TestFlight

`ios/send.sh` builds the app on a Mac, lets Apple sign it, checks what Apple signed (notifications, the
shared login, the address of the recorder) and sends it. `ios/send.sh --check` does all but the last step.
The top of the script says which keys it needs. They stay outside of this repo.

The binary of WebRTC refers to the microphone, so Apple rejects a build without
`NSMicrophoneUsageDescription`. The app itself never asks for it.

A build works for 90 days. `ios/renew.py` sends a new one of `main` when less than 60 are left. Run it
with a timer, with its own copy of the repo:

```ini
# ~/.config/systemd/user/jiris-renew.service
[Unit]
Description=Sends the JIris app to TestFlight again before a build is too old
[Service]
Type=oneshot
ExecStart=%h/.local/share/jiris-renew/ios/renew.py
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
