# Texts of the installer that still need their writer

For the writer that `AGENTS.md` names. Each line in the code has the comment `copy: placeholder`.
Remove the comment with the final text. A text in the code can move, so search for the comment when a
line number is wrong.

## New or changed

| File and line | Where a person sees it | Text now | Space |
|---|---|---|---|
| `docs/notes/0.0.1.md:2` | Release notes: on GitHub, and in the app next to the update | The first release of JIris. | a few short lines |
| `stick/build.sh:69` | Terminal of the person or agent who makes a stick | cannot tell which commit $root is. Use a clone of https://github.com/Kron00/jiris | one line |
| `stick/build.sh:187` | Terminal of the person or agent who makes a stick | the recorder uses the name jiris. Set JIRIS_USER to another name | one line |
| `stick/build.sh:196` | Terminal of the person or agent who makes a stick | JIRIS_NAME must have 1 to 60 characters, and no tab or line break | one line |
| `stick/build.sh:210` | Terminal of the person or agent who makes a stick | build: others can read {sys.argv[1]}. Run: chmod 600 {sys.argv[1]} | one line |
| `stick/build.sh:215` | Terminal of the person or agent who makes a stick | build: JIRIS_SETUP must be a JSON object, as the API takes it | one line |
| `stick/build.sh:243` | Terminal of the person or agent who makes a stick | put the token into a file, and set JIRIS_TUNNEL_TOKEN_FILE to its name | one line |
| `stick/build.sh:248` | Terminal of the person or agent who makes a stick | JIRIS_ADDRESS must be a name such as jiris.example.com, without https:// | one line |
| `stick/build.sh:250` | Terminal of the person or agent who makes a stick | JIRIS_ADDRESS needs JIRIS_TUNNEL_TOKEN_FILE: a file with the token of a Cloudflare tunnel, and nothing else | one line |
| `stick/build.sh:271` | Terminal of the person or agent who makes a stick | $app is not from bin/bundle | one line |
| `stick/build.sh:346` | Terminal of the person or agent who makes a stick | JIRIS_SETUP is not right | one line |
| `stick/build.sh:477` | Terminal of the person or agent who makes a stick | Cameras | one line |
| `stick/build.sh:478` | Terminal of the person or agent who makes a stick | Tunnel token | one line |
| `stick/build.sh:481` | Terminal of the person or agent who makes a stick | Pairing link. The first phone that opens it becomes the owner. It works once: | one line |
| `stick/build.sh:483` | Terminal of the person or agent who makes a stick | Saved in | one line |
| `stick/checksetup/main.go:46` | Terminal of the person or agent who makes a stick, after the reason | the recorder would not take the settings. See the reason above | one line |
| `stick/root/usr/local/lib/jiris/storage.sh:63` | Login screen during first boot, as the reason why the step for the disk failed | the login user has the name jiris, and the recorder needs it | 160 characters |
| `stick/root/usr/local/sbin/jiris-firstboot:191` | Login screen during first boot, one line for each step | installing cloudflared | 60 characters |
| `stick/root/usr/local/sbin/jiris-kernel-check:36` | Login screen and SSH login, under the error that the running kernel is broken on this PC |   To use another kernel: restart, press Esc, and pick it under Advanced options. | 76 characters |
| `stick/screen.sh:101` | Installer screen, last step, just before the restart | Remove the USB drive when this screen goes black, not before. Then the PC sets itself up. This usually takes 5 to 15 minutes, longer on a slow network. The screen shows each step. | 72 columns, wraps by itself, 5 lines at most |

## Facts for these texts

- cloudflared is the program for access from outside. It is installed on each PC and stays off until
  the owner turns it on in the app.
- The pairing link works once, for a year. The first phone that opens it becomes the owner. So whoever
  has the link before the owner does gets the cameras.
- The PC has two kernels. When the newer one does not work, a person can start the older one: restart,
  press Esc, and pick it under "Advanced options".

## From t3os, not changed

These have no comment. They write the name as `jiris` and send people to "your agent", which a buyer
may not have.

| File and line | What |
|---|---|
| `stick/grub.cfg:22` | Boot menu and the text after it |
| `stick/early.sh:28` to the end | Why the installer stopped, and what to do |
| `stick/screen.sh:33` to 80 | Parts that each of those screens has |
| `stick/screen.sh:84` | The steps of the install |
| `stick/screen.sh:145` | The install failed |
| `stick/root/usr/local/lib/jiris/console:22` | Login screen: no network, a step failed, ready |
| `stick/root/usr/local/sbin/jiris-firstboot:183` | The names of the steps |
| `stick/flash.sh:33` | Questions and errors before a USB drive is erased |
| `stick/build.sh:468` | What the stick holds |
