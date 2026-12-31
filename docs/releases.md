# Releases

For agents. How a new version reaches the PCs, and what to do when a key is lost or stolen.

## How it works

`bin/publish` builds the bundle on the owner's computer, signs it there, and uploads three files to
GitHub Releases. Each PC looks there every hour. It installs a bundle only when a key in its own
`/etc/jiris/release-signers` signed it, and only a higher version than its own.

| File | What it is | Signed |
|---|---|---|
| `app.tar.zst` | the recorder, the detector and the system files, from `bin/bundle` | yes |
| `app.tar.zst.sig` | the signature | |
| `release.json` | version, SHA-256 and notes | no |

So the GitHub account alone cannot make a release that a PC takes. But it can change `main`, and the next
release has what is on `main`. Whoever makes a release has to look at what goes out. A thief of the
account can also stop new releases, or change the notes that the app shows. Never put a key into GitHub
Actions.

The same commit gives the same `app.tar.zst`. To check a release, check out its tag, run
`bin/bundle VERSION out.tar.zst`, and compare the SHA-256.

### What `bin/publish` protects from

The checks, the build and the updater that it tries are code from `main`. They run in a box (bubblewrap)
with a fresh clone. There they see the system and the caches of Go and the detector, but no key, no login
and nothing else of the owner's home folder. What they write into a cache is gone afterwards. Outside of
the box, `ssh-keygen` reads the key, and `git fetch` and `gh` use the GitHub login.

- **It protects from** a test, a build script or a module that looks for keys.
- **It does not protect from `bin/publish` itself.** That is code from `main` too, with all rights of
  its user. So read what changed in `bin` before you start it.
- **It does not judge the code.** Bad code on `main` gets a good signature. The list of commits is there
  so that somebody sees it. The name in a commit proves nothing: everybody can write any name.
- **The box has the network,** because the tests and the downloads need it. Code in it reaches what this
  computer and its network offer without a password.
- **Not in a box:** `bin/check` and `tests/vm-install.sh` when you start them yourself.

The tests that need such a box, or a network of their own, are skipped inside of it. `bin/check` runs them.

## Make a release

1. Set the new number in `VERSION`. Put the notes into `docs/notes/VERSION.md`. The writer that
   `AGENTS.md` names writes them. Merge both.
2. Run `tests/vm-install.sh`. A good unit test does not prove that a PC survives the update.
3. On `main`: read `git diff vLAST -- bin`, with the number of the last release. Then
   `bin/publish VERSION --dry-run`. It prints the commits since that release and does everything except
   the upload. Stop when there is a commit that you cannot explain.
4. When all of that passed: `bin/publish VERSION`. It downloads the release again at the end, as a
   PC does.

A PC goes back by itself when the new recorder is not healthy. To take back a release that is healthy
but wrong, publish a higher number. Until that is out, `gh release edit vVERSION --prerelease` keeps
PCs that do not have it yet on the release before. Releases of this repo are immutable: nobody can change
the files of one, and a number that was used cannot be used again.

## What a release can change on a PC

- **System files:** everything under `stick/root`, and `detector/udev`. A file that somebody edited on
  the PC stays as it is.
- **Units:** a new name in `stick/root/usr/local/lib/jiris/units` is enabled and started, and one that
  is gone is stopped and disabled. A unit that the owner disabled stays off.
- **Packages:** `jiris-packages.service` installs what is new in `base_packages`
  (`stick/root/usr/local/lib/jiris/packages.sh`) after the update, and tries again each hour until it
  works. Nothing removes packages. So a release must record without its new packages too.
- **Not** disks, users, the kernel choice, and what only first boot does.

The health check asks only the recorder. A detector that does not start does not undo an update.
A recorder that was not healthy before the update, such as with a broken disk, only has to answer after it.

The recorder's user owns `/srv/jiris/data`, and somebody who breaks into it can put anything there. So
**nothing that runs as root may write below it or trust a path in it.** `jiris-update` makes its copy of
the database as the user `jiris`, and reads the owner's choice only from a plain file.

## The keys

`bin/release-key` makes both, once. They are files with mode 600, outside this repo.

| Key | Where | For |
|---|---|---|
| `release-key` | `~/.config/jiris/` on the owner's computer | signs each release |
| `release-key-spare` | on another computer, or on a USB drive in a drawer | the day that the first one is lost or stolen |

**Move the spare key away from the computer.** While both are there, one break-in gets both. Copy
`release-key-spare` to another computer (over an encrypted connection, mode 600) or to a USB drive,
compare the copy, delete the file here, and leave `release-key-spare.pub`. `ssh-keygen -p -f ~/.config/jiris/release-key` adds a passphrase. Then
`bin/publish` asks for it.

A PC that was off for months goes from its old release directly to the newest one. So **sign only with
a key that the oldest PC in use knows.** `bin/publish` warns when that is not so.

### The release key is lost or stolen

All PCs know the spare key already.

1. Stolen: change the GitHub password and delete its tokens first. With the key, the account is all that
   the thief still needs to send code to each PC. The account alone can change `main`, so look for commits
   that you do not know.
2. Copy the spare key from where it is to `~/.config/jiris/release-key`, with its `.pub` file. Move the
   old files away first.
3. Move the old `release-key-spare.pub` away and run `bin/release-key`. It makes a new spare key.
4. Put the two lines that it prints into `stick/root/etc/jiris/release-signers`, in place of the old
   ones. The lost key is not there any more.
5. Raise `VERSION` and make a release as above. From this release on, no PC takes the lost key.
6. Stolen: do not wait for the night. Run `sudo jiris-update now` on each PC, and compare
   `/etc/jiris/release-signers` with the repo.
7. Move the new spare key away from here, as above. Make new sticks: an old stick installs the old keys.

### The spare key is lost

Do steps 3 to 5 and 7, and sign with the release key as always. Do not sign with the new spare key
until each PC has this release.

### Both are lost

No PC can update. On each PC, replace `/etc/jiris/release-signers` over SSH with the lines of new keys.
The next release then installs.

A PC keeps a system file that somebody edited there. When that file is `release-signers`, new keys do
not reach the PC. `jiris-update` says `kept your change in /etc/jiris/release-signers`.
