# JIris

JIris is an operating system for a camera recorder (NVR). You plug a preconfigured USB stick
into a PC. It installs itself, joins the owner's tailnet, finds the cameras, records them, and
detects people, cars and animals on a Google Coral or whatever accelerator the PC has. The owner
watches live video and events in the iOS app. An agent can change every setting.
Blue Iris is the feature benchmark: what it can do, JIris should do.

It is built on t3os (Ubuntu 26.04 with an unattended installer). This file is for agents that
change this repo.

## Who does what

- **There is one app: a native iOS app. Do not build a web app,** a web page for settings or an
  Android app. The box itself serves only the API.
- **Front-end work goes to GPT-6.3 Astra.** That means anything a person looks at: the iOS app, its
  layouts, styles and components. In T3 Code, use `delegate_task` with
  `providerInstanceId: "codex"` and `model: "gpt-6.3-astra"`. Give it the API contract and the
  screens to build. If Astra is not available, say so and stop. Do not use another model instead.
- **Performance work can go to Gemini Neon** with `options: {thought_level: "xhigh"}`, also in the iOS app.
  The owner says that it is really good at it. Ask for numbers from before and after.
- **All words that a person will see are written by Gemini Neon.** That means text in the iOS
  app, notifications, emails, error messages, the installer's screens, the README, and release
  notes. Use `delegate_task` with `providerInstanceId: "antigravity"` and
  `model: "gemini-4-neon"`. Give it the place, the facts and the space that the text has. Astra builds
  the screens, and Neon writes the words on them. Do not write such text yourself, and do not reword
  what Neon wrote. If a fact in it is wrong, send it back. If Neon is not available, say so, and mark
  the text as a placeholder in the PR. Code comments, commit messages, logs and docs for agents are not
  part of this.
- **Anything that needs a credential or a signed-in browser goes to an agent on the owner's
  credentials computer,** which has their password manager and browser sessions. Which computer that is
  and how to reach it is in `~/.config/jiris/agents.md` on the development machine, not here, because
  this repo is public. Use `delegate_task` with that environment, `providerInstanceId: "claudeAgent"`
  and `options: {effort: "medium"}`. Say exactly which item or page it may use and what it must not
  touch. Secrets travel as files (`tailscale file cp`), never in a message, a log or this repo.
- **If you are blocked, first let an agent on the right machine look for a way.** Ask the owner only
  when that fails. Everything under "Never", and new access from outside, still needs their yes.
- Everything else (installer, recorder, detection, API, updates) can be done by any agent.

## Never

- **Never run `bin/publish` without `--dry-run` before all tests pass:** `bin/check` here and on GitHub,
  `tests/vm-install.sh` with an update from the last release, and the dry run. With that, you may publish
  on your own; the owner said yes to it for good on 2026-12-31. Every PC installs that release by itself.
  When a release would delete recordings, open something to the internet or cannot be undone, ask first.
  Never copy a release key anywhere, and never sign anything else with it.
- **This repo is public.** Never commit camera addresses or passwords, tailnet names, IP addresses,
  Tailscale keys, Wi-Fi passwords, footage, or details about the owner's homes and PCs. Use
  `192.0.2.x`, `example.com` and made-up names in tests and docs. `tests/private-check.sh` finds
  some of it.
- **Never run a script from `stick/` on the computer that you work on.** `flash.sh` erases a drive,
  and the others change the PC that they run on. Use the tests or a VM.
- **Never write a built ISO anywhere public.** It holds the Tailscale key, the Wi-Fi password and
  the SSH host key of its owner.
- **Never change a live camera system** (such as an existing Blue Iris PC) without a yes from the
  user. Reading its settings is fine when the user gave access.

## Rules for the product

- **Everything goes through the API.** The iOS app, the `jiris` command and the MCP server for
  agents all use the same API. A setting that only a screen can change is a bug.
- **Simple and fast.** The app has a live wall, one camera, playback, events, exports and settings. Do not
  add a screen or an option that nobody asked for. Measure how long a picture takes to appear.
- **The app is dark only.** The owner decided it on 2026-12-31. No light colors, and no setting for it.
- **The app is only for iPhones, for now.** The owner decided it on 2026-12-31. No iPad layouts and no tests for them.
- **Clean and minimalist.** The owner wants that for the whole app. When in doubt, take something away. One main thing
  per screen, space instead of boxes and lines, and rarely used things behind one menu. Every setting stays reachable.
- **The look of the app:** the video is the star, with black, white and greys around it. Orange is only for what
  needs the eye: the box around a person, an event that nobody has seen, the playhead, a camera that is offline.
  The live dot is green. The logo is only on the sign-in screen, and nothing lies on a picture except the box and
  the controls in full screen. No half-transparent pills or panels, and no black bars in full screen: the picture
  fills it. The owner finds both cheap.
- **Recording comes first.** Detection, the app and updates may fail or restart. Recording must
  go on. Never put work in the recording path that can block it.
- **Updates are automatic and can be undone.** A box takes signed releases from this repo's GitHub
  Releases, checks its own health after the switch, and goes back to the old version if that
  fails. An update never touches recordings, and a database change must work with the version
  before it. Every change must reach boxes that are already installed, not only new installs.
- **Family members have no Tailscale.** They install the iOS app from TestFlight, sign in, and it
  works, at home and away. The box and its owner's agents use Tailscale. Never ask an app user for an
  address, a VPN or a key. How phones reach the box from outside is in `docs/plan.md`.
- **Nothing is reachable from the internet until the owner says yes.** After that, only the API is,
  over HTTPS, and it must hold up to strangers: limits on wrong passwords, no secrets in answers, and
  no camera data without a token.
- **Detection hardware is optional.** Use a Coral (USB or PCIe), an Intel or NVIDIA GPU, or the CPU,
  in the order that the owner sets. A missing or unplugged device must not stop anything else.
- **Nothing leaves the box** unless the owner sets it up: no telemetry, no cloud account.

## Layout

| Folder | What it is |
|---|---|
| `stick/` | Builds the installer. `stick/root/` is copied to `/` on the PC |
| `bin/` | Checks and releases. `docs/releases.md` says how to make a release, and what to do when a key is lost |
| `api/` | `openapi.yaml`, the contract that everything uses. Change it first, then the code |
| `cmd/`, `internal/` | The recorder, `jirisd`, in Go |
| `detector/` | `jiris-detect`, which finds objects in pictures on a Coral, a graphics chip or the CPU, in Python |
| `ios/` | The iOS app, in Swift. It is built on a Mac |
| `tests/` | Tests of the installer and the system files |
| `LICENSES/` | Licenses of code that we took over. Keep the t3os notice |

`docs/plan.md` says what exists, what is next, and why the main choices were made. Update it when
you finish a part. Add new top-level folders to the table above.

## Check your change

```sh
bin/check            # all. GitHub runs the same
bin/check python     # one of: python, vet, go, shell, private, leaks
```

`tests/vm-install.sh` installs the whole system in a VM. Run it when you change the installer or
first boot. It needs about 30 GB of disk and 6 GB of RAM, so check
`free -h` first. A passing unit test does not prove that a stick works.

## Pull requests

Work on a branch and open a PR. Merge it when the checks pass; the owner said yes to that for good on
2026-12-31. Write in the PR what you ran,
what you saw, and what you could not check.
