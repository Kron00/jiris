#!/usr/bin/env bash
# Builds the JIris installer ISO from the Ubuntu 26.04 server ISO.
#
#   JIRIS_CONFIG=~/.config/jiris/build.env stick/build.sh     build the ISO
#   stick/build.sh fetch                                    only download the Ubuntu ISO
#
# The settings are environment variables. JIRIS_CONFIG names a file of them
# (KEY=value lines, quotes and comments allowed). No shell expansion.
# Environment variables already set win over the file.
#   GITHUB_USER or SSH_KEYS_FILE  who may SSH in: the keys on github.com/<user>,
#                                 or an authorized_keys file. One is required.
#   JIRIS_USER                    login name on the box (default: this user)
#   JIRIS_HOSTNAME                one fixed name, or
#   JIRIS_HOSTNAME_PREFIX         <prefix>-<last 4 of the MAC> (default: jiris)
#   JIRIS_PASSWORD_HASH           console password, as crypt(3) SHA-512. With
#                                 none, the console login is locked; SSH and
#                                 passwordless sudo still work.
#   JIRIS_APP                     the recorder to put on the stick, from bin/bundle. Without it,
#                                 build.sh makes one from this checkout
#   WIFI_SSID, WIFI_PASS_FILE     Wi-Fi. WIFI_PASS also works, but keep
#                                 secrets out of command lines.
#   TS_AUTHKEY_FILE, TS_TAGS      Tailscale: an auth key (tskey-auth-...) or an
#                                 OAuth client secret (tskey-client-..., needs
#                                 TS_TAGS, default tag:box). TS_AUTHKEY works too.
#   JIRIS_HOME                    where the box SSH host key lives (default
#                                 ~/.config/jiris). Every box from this machine
#                                 gets that one key, so `find.sh` can tell a
#                                 jiris box from other hosts and a reinstall
#                                 never changes it. Export it: the other scripts
#                                 use it too, and do not read JIRIS_CONFIG.
#   JIRIS_LAYER                   a package layer from layer.sh: the packages of JIris, already
#                                 installed, so first boot downloads much less
#   BASE_ISO                      an Ubuntu ISO that you have. build.sh does not check it
# The recorder reads these once, at its first start. The app can change them later:
#   JIRIS_NAME                    the name of the recorder in the app
#   JIRIS_TIMEZONE                default: this machine's
#   JIRIS_ADDRESS                 the public name for phones that are not at home, such as
#                                 jiris.example.com, and the token of its Cloudflare tunnel.
#   JIRIS_TUNNEL_TOKEN_FILE       With both, access from outside is on from the start.
#   JIRIS_SETUP                   a JSON file with more: the settings of the API (updateSettings), and
#                                 cameras, profiles, alert_rules and detection, each as the API takes
#                                 them. It has passwords, so only you may be able to read it. The
#                                 settings above win over it. internal/api/first.go reads it on the PC
#
# Output: stick/.cache/jiris-<version>-<commit>.iso, and next to it a file with the pairing link,
# which makes the first phone the owner. The ISO holds that code, the Wi-Fi password, the Tailscale
# key, the tunnel token, the passwords of the cameras, the console password hash, and the SSH host key, so keep the stick
# private. .cache/ stays out of git.
# EXTRA_CMDLINE adds kernel flags, for example console=ttyS0 for a VM test.
# Needs Git, Go, zstd, xorriso, curl, ssh-keygen, and python3. Works on macOS and Linux.
set -euo pipefail
# The installer reads UTF-8, so Python does too, whatever the settings of this computer say.
export PYTHONUTF8=1
unset PYTHONIOENCODING
here=$(cd "$(dirname "$0")" && pwd)
cache=$here/.cache
iso_name=ubuntu-26.04-live-server-amd64.iso
iso_sha256=dec49008a71f6098d0bcfc822021f4d042d5f2db279e4d75bdd981304f1ca5d9
base=$cache/$iso_name
stage=$cache/stage
fail() { echo "build: $*" >&2; exit 1; }

# Which JIris this is. A box without a commit could never say where it came from.
root=$(cd "$here/.." && pwd)
field_of() { sed -n "s/^$1=//p" "$root/VERSION" 2>/dev/null || true; }
version=$(field_of version) release_stage=$(field_of stage)
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && $release_stage =~ ^[a-z]*$ ]] || fail "no version in $root/VERSION"
prefix=$(git -C "$root" rev-parse --show-prefix 2>/dev/null) && [[ -z $prefix ]] && commit=$(git -C "$root" rev-parse HEAD) ||
  fail "cannot find the Git commit for $root. Clone https://github.com/Kron00/jiris and run build.sh from that folder."
changes=$(git -C "$root" status --porcelain -- VERSION api bin cmd detector go.mod go.sum internal stick)
modified=$([[ -z $changes ]] && echo false || echo true)
name=jiris-$version${release_stage:+-$release_stage}-${commit:0:7}
[[ $modified == false ]] || name+=-modified
out=${OUT_ISO:-$cache/$name.iso}

# check_sha 256|512 reads "<hash>  <file>". The coreutils tools are about 4 times faster than
# shasum, and Fedora has no shasum. The sha256sum of macOS does not know --quiet.
check_sha() {
  if [[ $("sha$1sum" --version 2>/dev/null) == *coreutils* ]]; then "sha$1sum" -c --quiet; else shasum -a "$1" -c --quiet; fi
}

# download <url> <file> <sha256>: goes on where it stopped, also after a dropped or stuck
# connection. curl's own --retry does not do that. A wrong file stops the build. Fails
# after 10 tries, or at once when the file is not there.
download() {
  local url=$1 file=$2 hash=$3 try code status
  local part=$file.${hash:0:8}.part # never continue the file of another version
  for try in 1 2 3 4 5 6 7 8 9 10; do
    [[ $try == 1 ]] || { echo "build: the download stopped, try $try of 10" >&2; sleep 5; }
    status=0
    code=$(curl -fL -C - --connect-timeout 30 --speed-limit 1000 --speed-time 60 -w '%{http_code}' -o "$part" "$url") || status=$?
    # 416: the server has nothing after the end of our file, so it is complete.
    if [[ $status == 0 || $code == 416 ]]; then
      echo "$hash  $part" | check_sha 256 || { rm -f "$part"; fail "$(basename "$file") has the wrong checksum; run again"; }
      mv "$part" "$file" || return 1
      rm -f "$file".*part
      return 0
    fi
    [[ $status != 33 ]] || rm -f "$part" # this server can only send it from the start
    [[ $code != 404 && $status != 23 ]] || return 1 # not there, or the disk is full
  done
  return 1
}

# The Ubuntu ISO, resumable, checked against the hash above, from Ubuntu's signed
# SHA256SUMS. Ubuntu moves each point release to old-releases after the next ones.
fetch_iso() {
  [[ -n ${BASE_ISO:-} ]] && return
  # Name every missing tool now, not after a 3 GB download.
  local tool missing=
  for tool in curl go python3 ssh-keygen xorriso zstd; do
    command -v "$tool" >/dev/null || missing+=" $tool"
  done
  [[ -z $missing ]] || fail "install these first:$missing
  macOS: brew install go xorriso zstd        Ubuntu: sudo apt install curl golang-go xorriso zstd"
  mkdir -p "$cache"
  if [[ -s $base ]] && echo "$iso_sha256  $base" | check_sha 256 2>/dev/null; then return; fi
  local url=https://releases.ubuntu.com/26.04
  curl -fsSI -o /dev/null "$url/$iso_name" 2>/dev/null || url=https://old-releases.ubuntu.com/releases/26.04
  echo "build: downloading $iso_name (about 3 GB)"
  download "$url/$iso_name" "$base" "$iso_sha256" || fail "could not download $iso_name; run again to continue"
}

# Sets $layer to the package layer, or to nothing. A layer fits only the Ubuntu ISO that it was made with.
layer=
find_layer() {
  [[ -n ${JIRIS_LAYER:-} ]] || return 0
  [[ -f $JIRIS_LAYER && -s $JIRIS_LAYER ]] || fail "JIRIS_LAYER: there is no file $JIRIS_LAYER"
  layer=$(python3 -c 'import os, sys; print(os.path.realpath(sys.argv[1]))' "$JIRIS_LAYER")
}
if [[ -n ${JIRIS_CONFIG:-} ]]; then
  # Parse quotes without running shell commands or expanding $ in SSIDs and hashes.
  config=$(python3 - "$JIRIS_CONFIG" <<'PY'
import os, shlex, sys
allowed = {
    "GITHUB_USER", "SSH_KEYS_FILE", "JIRIS_USER", "JIRIS_NAME", "JIRIS_HOSTNAME",
    "JIRIS_HOSTNAME_PREFIX", "JIRIS_TIMEZONE", "JIRIS_PASSWORD_HASH", "JIRIS_APP",
    "WIFI_SSID", "WIFI_PASS_FILE", "WIFI_PASS", "TS_AUTHKEY_FILE", "TS_AUTHKEY",
    "TS_TAGS", "JIRIS_HOME", "EXTRA_CMDLINE", "JIRIS_LAYER", "JIRIS_ADDRESS",
    "JIRIS_TUNNEL_TOKEN_FILE", "JIRIS_SETUP", "BASE_ISO",
}
# Two ways to give the same setting: one in the environment also wins over the other in the file.
pairs = [("SSH_KEYS_FILE", "GITHUB_USER"), ("JIRIS_HOSTNAME", "JIRIS_HOSTNAME_PREFIX"),
         ("WIFI_PASS_FILE", "WIFI_PASS"), ("TS_AUTHKEY_FILE", "TS_AUTHKEY")]
other = {a: b for pair in pairs for a, b in (pair, pair[::-1])}
with open(sys.argv[1]) as f:
    for line_no, line in enumerate(f, 1):
        try:
            parts = shlex.split(line, comments=True)
        except ValueError:
            sys.exit(f"build: invalid quoting on config line {line_no}")
        if not parts:
            continue
        key, sep, value = parts[0].partition("=")
        if len(parts) != 1 or not sep or key not in allowed or "\0" in value or "\n" in value:
            sys.exit(f"build: expected a supported KEY=value on config line {line_no}")
        if key in os.environ or os.environ.get(other.get(key, "")):
            continue
        if value and (key.endswith("_FILE") or key in ("JIRIS_HOME", "JIRIS_APP", "JIRIS_LAYER", "JIRIS_SETUP", "BASE_ISO")):
            if value.startswith(("~/", "$HOME/", "${HOME}/")):
                value = os.environ["HOME"] + "/" + value.split("/", 1)[1]
            if not os.path.isabs(value):
                sys.exit(f"build: use an absolute path for {key} on config line {line_no}")
        print(f"{key}={value}")
PY
  )
  while IFS= read -r setting; do
    [[ -z $setting ]] || declare "$setting"
  done <<<"$config"
fi
base=${BASE_ISO:-$base} # after the settings, because it can be one of them
if [[ ${1:-} == fetch ]]; then
  fetch_iso
  echo "build: $base is ready"
  exit 0
fi

# Old settings sometimes escaped dollar signs for Bash. Never install a
# broken console login silently.
hash_pattern='^\$6\$(rounds=[0-9]+\$)?[./A-Za-z0-9]{1,16}\$[./A-Za-z0-9]{86}$'
# The checks with a-z run in the C locale, because a-z has no i in Turkish.
(LC_ALL=C; [[ -z ${JIRIS_PASSWORD_HASH:-} || $JIRIS_PASSWORD_HASH =~ $hash_pattern ]]) ||
  fail 'use a SHA-512 crypt hash for JIRIS_PASSWORD_HASH with literal $ signs'
user=${JIRIS_USER:-$(id -un)}
(LC_ALL=C; [[ $user =~ ^[a-z_][a-z0-9_-]{0,31}$ ]]) || fail "JIRIS_USER '$user' is not a valid Linux user name: use a-z, 0-9, _ and -"
# The recorder runs as jiris, and the login user can use sudo.
[[ $user != jiris ]] || fail "the user name jiris is reserved for the recorder. Set JIRIS_USER to another name."
# The installer stops on these names (its reserved-usernames file).
case $user in root | admin | backup | games | news | mail | man | list | staff | users | operator | sync | sys | bin | daemon | \
  audio | video | voice | input | proxy | ftp | ssh | sudo | adm | kvm | maas | render | scanner | fuse | bind | nobody)
  fail "Ubuntu reserves the user name '$user'; set JIRIS_USER to another name" ;;
esac
# The recorder refuses other names, and then it would start with none of the settings.
name_length=$(printf %s "${JIRIS_NAME:-x}" | python3 -c 'import sys; print(len(sys.stdin.read().strip()))')
if ((name_length < 1 || name_length > 60)) || (LC_ALL=C; [[ ${JIRIS_NAME:-} == *[[:cntrl:]]* ]]); then
  fail "JIRIS_NAME must be 1 to 60 characters with no tabs or line breaks. Set another JIRIS_NAME."
fi
prefix=${JIRIS_HOSTNAME_PREFIX:-jiris}
for n in "$prefix" "${JIRIS_HOSTNAME:-ok}"; do
  (LC_ALL=C; [[ $n =~ ^[a-z0-9]([a-z0-9-]{0,40}[a-z0-9])?$ ]]) || fail "'$n' is not a valid host name: use a-z, 0-9 and -"
done
# The file with more settings for the recorder. The time zone in it is for the PC too.
setup_zone=
if [[ -n ${JIRIS_SETUP:-} ]]; then
  setup_zone=$(python3 - "$JIRIS_SETUP" <<'PY'
import json, os, sys
try:
    with open(sys.argv[1], encoding="utf-8") as file:
        if os.fstat(file.fileno()).st_mode & 0o077:
            sys.exit(f"build: {sys.argv[1]} is readable by other users. Run: chmod 600 {sys.argv[1]}")
        setup = json.load(file)
except (OSError, ValueError) as reason:
    sys.exit(f"build: JIRIS_SETUP: {reason}")
if not isinstance(setup, dict) or not isinstance(setup.get("remote", {}), dict):
    sys.exit("build: JIRIS_SETUP must be a JSON object matching the API format. Fix the file and run build.sh again.")
print(setup.get("timezone", ""))
PY
  )
fi
zone=${JIRIS_TIMEZONE:-$setup_zone}
zone=${zone:-$(readlink /etc/localtime 2>/dev/null | sed -n 's|.*zoneinfo/||p' || true)}
zone=${zone:-UTC}
(LC_ALL=C; [[ $zone =~ ^[A-Za-z0-9_+/-]+$ ]]) || fail "JIRIS_TIMEZONE '$zone' is not a time zone name"
# Ubuntu's installer stops at a zone that it does not know. That includes old names, and a Mac
# still uses some, such as Asia/Calcutta. So use today's name for the zone.
tz=/usr/share/zoneinfo
if [[ -r $tz/zone.tab && -r $tz/tzdata.zi ]]; then
  known=$(awk -v z="$zone" 'FILENAME ~ /zone.tab$/ { if ($3 == z) { print z; exit } next }
    $1 == "Z" && $2 == z { print z; exit }
    $1 == "L" && $3 == z { print $2; exit }' $tz/zone.tab $tz/tzdata.zi)
  [[ -n $known ]] || fail "there is no time zone '$zone'. Set JIRIS_TIMEZONE to a name such as America/New_York"
  zone=$known
fi
[[ -z ${WIFI_PASS_FILE:-} ]] || WIFI_PASS=$(cat "$WIFI_PASS_FILE")
# The rule of netplan. With any other password, it refuses all network settings on the PC,
# also those for Ethernet.
if [[ -n ${WIFI_SSID:-} && -n ${WIFI_PASS:-} && ! $WIFI_PASS =~ ^[0-9A-Fa-f]{64}$ ]]; then
  bytes=$(printf %s "$WIFI_PASS" | wc -c)
  ((bytes >= 8 && bytes <= 63)) || fail "the Wi-Fi password must have 8 to 63 characters"
fi
[[ -z ${TS_AUTHKEY_FILE:-} ]] || TS_AUTHKEY=$(tr -d '[:space:]' <"$TS_AUTHKEY_FILE")
# The rules of the recorder for these two (internal/model/settings.go).
[[ -z ${JIRIS_TUNNEL_TOKEN:-} ]] || fail "JIRIS_TUNNEL_TOKEN is not accepted directly. Save the token to a file and set JIRIS_TUNNEL_TOKEN_FILE to its path."
tunnel_token=
[[ -z ${JIRIS_TUNNEL_TOKEN_FILE:-} ]] || tunnel_token=$(tr -d '[:space:]' <"$JIRIS_TUNNEL_TOKEN_FILE")
if [[ -n ${JIRIS_ADDRESS:-}${JIRIS_TUNNEL_TOKEN_FILE:-} ]]; then
  (LC_ALL=C; [[ ${JIRIS_ADDRESS:-} =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$ ]]) ||
    fail "JIRIS_ADDRESS must be a domain name such as jiris.example.com, without https://."
  (LC_ALL=C; [[ ${#tunnel_token} -le 1000 && $tunnel_token =~ ^[A-Za-z0-9+/=_-]{40,}$ ]]) ||
    fail "JIRIS_ADDRESS requires JIRIS_TUNNEL_TOKEN_FILE, pointing to a file that contains only the Cloudflare Tunnel token."
fi

fetch_iso
find_layer
# The staging area contains the same credentials as the finished stick.
mkdir -p "$cache"
chmod 700 "$cache"
rm -rf "$stage"
mkdir -p "$stage/jiris/root/usr/local/share/jiris"
cp -R "$here/root/." "$stage/jiris/root/"
find "$stage/jiris/root" \( -name .DS_Store -o -name __pycache__ \) -prune -exec rm -rf {} +
cp "$here/early.sh" "$here/late.sh" "$here/screen.sh" "$stage/jiris/"
# The recorder. First boot installs it from here, so a new PC records also without GitHub.
app=${JIRIS_APP:-}
if [[ -z $app ]]; then
  app=$cache/app.tar.zst
  "$root/bin/bundle" "$version" "$app"
fi
[[ -s $app ]] || fail "there is no recorder at $app. Make it with bin/bundle"
# First boot refuses a file that is not a bundle, and that is too late.
[[ $(zstd -dcq "$app" | tar -xO -f - manifest.json) == *'"version"'* ]] || fail "$app is not a valid JIris bundle. Build one with bin/bundle or unset JIRIS_APP."
cp "$app" "$stage/jiris/root/usr/local/share/jiris/app.tar.zst"
# These are public system files. cp obeys the umask, and a private mode here
# hides user units and tools from the login user on the installed box.
chmod -R u=rwX,go=rX "$stage/jiris/root"

# The setup machine checks this ID over SSH before it sends credentials.
build_id=$(date -u +%Y%m%d-%H%M%S)
echo "$build_id" >"$stage/jiris/build-id"
# The first line of the box's history. First boot corrects the time.
printf '{"time":"%s","kind":"install","version":"%s","stage":"%s","commit":"%s","modified":%s,"build":"%s","by":"installer"}\n' \
  "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$version" "$release_stage" "$commit" "$modified" "$build_id" >"$stage/jiris/history.jsonl"
release=$(python3 "$here/root/usr/local/lib/jiris/release" "$stage/jiris/history.jsonl")
echo "build: JIris $release"
[[ -z $changes ]] || sed 's/^/build: changed: /' <<<"$changes"

# Who may log in over SSH.
if [[ -n ${SSH_KEYS_FILE:-} ]]; then
  grep -E '^(ssh-|ecdsa-|sk-)' "$SSH_KEYS_FILE" >"$stage/jiris/authorized_keys" || true
  skipped=$(grep -cvE '^(ssh-|ecdsa-|sk-|[[:space:]]*(#|$))' "$SSH_KEYS_FILE" || true)
  [[ ${skipped:-0} == 0 ]] || echo "build: WARNING: skipped $skipped lines of $SSH_KEYS_FILE. Each line must start with the type of the key, without options such as from=" >&2
elif [[ -n ${GITHUB_USER:-} ]]; then
  curl -fsS "https://github.com/$GITHUB_USER.keys" | awk 'NF { print $1, $2 }' >"$stage/jiris/authorized_keys" || true
else
  fail "set GITHUB_USER or SSH_KEYS_FILE, or no one can log in"
fi
grep -q . "$stage/jiris/authorized_keys" ||
  fail "no SSH public keys in ${SSH_KEYS_FILE:-github.com/$GITHUB_USER.keys}. To make a key: ssh-keygen -t ed25519"

# The SSH host key every box from this machine uses (see JIRIS_HOME above).
keys=${JIRIS_HOME:-$HOME/.config/jiris}
if [[ ! -s $keys/ssh_host_ed25519_key ]]; then
  mkdir -p "$keys" && chmod 700 "$keys"
  ssh-keygen -q -t ed25519 -N "" -C "jiris box" -f "$keys/ssh_host_ed25519_key"
fi
cp "$keys/ssh_host_ed25519_key" "$keys/ssh_host_ed25519_key.pub" "$stage/jiris/"

# Settings the installed box reads from /etc/jiris/settings.
{
  echo "JIRIS_USER=$user"
  echo "JIRIS_HOSTNAME=${JIRIS_HOSTNAME:-}"
  echo "JIRIS_HOSTNAME_PREFIX=$prefix"
  echo "JIRIS_LOCK_PASSWORD=$([[ -n ${JIRIS_PASSWORD_HASH:-} ]] && echo 0 || echo 1)"
} >"$stage/jiris/settings"
# Any valid hash when there is none: late.sh locks the password then.
hash=${JIRIS_PASSWORD_HASH:-'$6$jirislocked$U93gyTsCzTbERqNO60rU5PnMWUpYILx2cUWJBeZ0wnRII1qW6Hu/beGK8UmDz0ox0xBFgf8hijKHsNDRkk5y9/'}
python3 - "$here/autoinstall.yaml" "$user" "$zone" "$hash" \
  >"$stage/autoinstall.yaml" <<'PY'
import json, sys
path, user, zone, hash = sys.argv[1:]
text = open(path).read()
for k, v in {"@USER@": json.dumps(user), "@TIMEZONE@": zone, "@PASSWORD_HASH@": json.dumps(hash)}.items():
    text = text.replace(k, v)
print(text, end="")
PY

# For the recorder, which reads both once. The code makes the first phone the owner, so it is new
# for each build. It has 80 random bits. Everything secret goes through pipes: other users of this
# computer can see the arguments of a program.
(
  umask 077
  python3 -c 'import base64, secrets
code = base64.b32encode(secrets.token_bytes(10)).decode()
print("-".join(code[i:i + 4] for i in range(0, 16, 4)))' >"$stage/jiris/pairing-code"
  python3 -c 'import json, sys
name, zone, address, token = sys.stdin.read().split("\n")
settings = json.load(open(sys.argv[1], encoding="utf-8")) if sys.argv[1] else {}
settings["timezone"] = zone
if name: settings["name"] = name.strip()
if address: settings["remote"] = {**settings.get("remote", {}), "enabled": True, "address": address, "tunnel_token": token}
print(json.dumps(settings, ensure_ascii=False))' "${JIRIS_SETUP:-}" \
    < <(printf '%s\n%s\n%s\n%s' "${JIRIS_NAME:-}" "$zone" "${JIRIS_ADDRESS:-}" "$tunnel_token") >"$stage/jiris/initial-settings.json"
)
# The recorder itself checks the file, now and not on the PC.
[[ -z ${JIRIS_SETUP:-} ]] || (cd "$root" && go run ./stick/checksetup "$stage/jiris/initial-settings.json") ||
  fail "JIRIS_SETUP was rejected. Fix the error above and run build.sh again."

if [[ -n ${WIFI_SSID:-} ]]; then
  # Apple devices type ’ for ', and routers keep it, so list both spellings.
  python3 - "$WIFI_SSID" 3<<<"${WIFI_PASS:?WIFI_PASS_FILE is required with WIFI_SSID}" \
    >"$stage/jiris/wifi.yaml" <<'PY'
import json, sys
ssid, password = sys.argv[1], open(3).read().rstrip("\n")
names = dict.fromkeys([ssid, ssid.replace("'", "’"), ssid.replace("’", "'")])
# A name has at most 32 bytes, and ’ takes three. One name that is too long would
# make the PC refuse all of its Wi-Fi settings.
names = [name for name in names if len(name.encode()) <= 32] or sys.exit("build: WIFI_SSID is longer than 32 bytes")

# Netplan rejects JSON surrogate pairs. Keep UTF-8 except where YAML rejects a
# character or reads it as a space.
escapes = {n: f"\\u{n:04x}" for n in (*range(0x7f, 0xa0), 0xfffe, 0xffff)}

def quote(value):
    return json.dumps(value, ensure_ascii=False).translate(escapes)

print("      access-points:")
for name in names:
    print(f"        {quote(name)}:")
    print(f"          password: {quote(password)}")
PY
fi
# An OAuth secret needs tags and the flags that make its node permanent and
# preapproved. A plain auth key joins as the key's owner, with tags only if set.
if [[ -n ${TS_AUTHKEY:-} ]]; then
  key=$TS_AUTHKEY
  tags=${TS_TAGS:-}
  if [[ $key == tskey-client-* ]]; then
    key="$key?ephemeral=false&preauthorized=true"
    tags=${tags:-tag:box}
  fi
  printf '%s\n' "$key" >"$stage/jiris/tailscale-authkey"
  printf '%s\n' "$tags" >"$stage/jiris/tailscale-tags"
fi

# The newest kernel from Ubuntu 26.10 (Linux 7.3), for new drivers such as the
# MT7902 Wi-Fi. Canonical signs it, so Secure Boot works. late.sh installs it,
# so a box whose only network is such a card still gets online at first boot.
# A package layer has this kernel too, so then the stick needs no copy.
# Keep this until 26.04's HWE-edge kernel reaches 7.3.
archive=https://archive.ubuntu.com/ubuntu
# Package index for one suite and component, cached as $cache/<suite>-<component>-Packages.
packages() {
  index=$cache/$1-$2-Packages
  curl -fsS "$archive/dists/$1/$2/binary-amd64/Packages.gz" | gzip -dc >"$index"
}
field() { awk -v RS= -v p="$1" '$0 ~ "(^|\n)Package: " p "\n"' "$index" | sed -n "s/^$2: //p" | head -n 1; }
# Downloads a package from the current index into the stick's debs/, checked against the index.
fetch() {
  local path file
  path=$(field "$1" Filename)
  file=$cache/debs/$(basename "$path")
  [[ -s $file ]] || { curl -fsS -o "$file.part" "$archive/$path" && mv "$file.part" "$file"; }
  echo "$(field "$1" SHA512)  $file" | check_sha 512
  cp "$file" "$stage/jiris/debs/"
}
if [[ -z $layer ]]; then
  mkdir -p "$cache/debs" "$stage/jiris/debs"
  # From -updates: the release-day 7.3.0-9 panics when an MT7925 Wi-Fi card resets.
  packages stonking-updates main
  # The image, its modules, and every linux-main-modules-* package (zfs,
  # v4l2loopback, ...), which the modules package depends on.
  kernel=$(field linux-image-generic Depends | tr ',' '\n' |
    LC_ALL=C grep -oE 'linux-(image|modules|main-modules-[a-z0-9]+)-[0-9][^ ]*')
  for pkg in $kernel; do fetch "$pkg"; done
  [[ $kernel == *linux-image-* && $kernel == *linux-modules-* ]] ||
    fail "no kernel image or modules in linux-image-generic"
fi

# The menu starts the install by itself only when the internal disks are empty.
title=${release/ (/, }
python3 - "$here/grub.cfg" "${EXTRA_CMDLINE:-}" "${title%)}" >"$stage/grub.cfg" <<'PY'
import sys
print(open(sys.argv[1]).read().replace("@EXTRA_CMDLINE@", sys.argv[2]).replace("@RELEASE@", sys.argv[3]), end="")
PY

maps=(-map "$stage/autoinstall.yaml" /autoinstall.yaml
  -map "$stage/jiris" /jiris
  -map "$stage/grub.cfg" /boot/grub/grub.cfg)
# Ubuntu's installer copies the layers in the name of this file, one on top of the other:
# ubuntu-server-minimal, ubuntu-server, and then ours.
if [[ -n $layer ]]; then
  echo "build: package layer: $layer"
  xorriso -osirrox on -indev "$base" -extract /casper/install-sources.yaml "$stage/ubuntu-sources.yaml"
  python3 - "$stage/ubuntu-sources.yaml" >"$stage/install-sources.yaml" <<'PY'
import sys
text = open(sys.argv[1]).read()
old, new = "path: ubuntu-server-minimal.ubuntu-server.squashfs\n", "path: ubuntu-server-minimal.ubuntu-server.jiris.squashfs\n"
if text.count(old) != 1:
    sys.exit("build: this Ubuntu ISO does not have the layers that the package layer needs")
print(text.replace(old, new), end="")
PY
  maps+=(-map "$layer" /casper/ubuntu-server-minimal.ubuntu-server.jiris.squashfs
    -map "$stage/install-sources.yaml" /casper/install-sources.yaml)
else
  echo "build: no package layer: the PC downloads all packages at its first start"
fi

# Keep one ISO, so flash.sh cannot write an old one. Each is 3 to 4 GB and has secrets.
pairing=${out%.iso}.pairing-link
[[ -n ${OUT_ISO:-} ]] || rm -f "$cache"/jiris*.iso "$cache"/jiris*.iso.part "$cache"/jiris*.pairing-link
rm -f "$out" "$out.part" "$pairing"
umask 077
# It gets its name when it is complete, so flash.sh never writes half an ISO.
xorriso -indev "$base" -outdev "$out.part" \
  "${maps[@]}" \
  -boot_image any replay || { rm -f "$out.part"; fail "could not write the ISO. See the error above"; }
mv "$out.part" "$out"
# Without a public address, the app has to find the box on the network at home.
address=$(python3 -c 'import json, sys
remote = json.load(open(sys.argv[1], encoding="utf-8")).get("remote", {})
print(remote.get("address", "") if remote.get("enabled") else "")' "$stage/jiris/initial-settings.json")
link="jiris://pair?${address:+host=$address&}code=$(<"$stage/jiris/pairing-code")"
printf '%s\n' "$link" >"$pairing"

# What leaves this computer.
row() { case $2 in "$HOME"/*) set -- "$1" "~${2#"$HOME"}" ;; esac; printf '  %-16s %s\n' "$1" "$2"; }
echo
echo "Included in this installer image (copied to the PC during setup):"
row ITEM SOURCE
row "Login name" "$user"
row "SSH public keys" "${SSH_KEYS_FILE:-https://github.com/${GITHUB_USER:-}.keys}"
echo "  Authorized SSH keys: $(grep -c . "$stage/jiris/authorized_keys")"
row "SSH host key" "$keys/ssh_host_ed25519_key"
if [[ -n ${WIFI_SSID:-} ]]; then row "Wi-Fi password" "${WIFI_PASS_FILE:-WIFI_PASS}"; fi
if [[ -n ${TS_AUTHKEY:-} ]]; then row "Tailscale key" "${TS_AUTHKEY_FILE:-TS_AUTHKEY}"; fi
if [[ -n ${JIRIS_PASSWORD_HASH:-} ]]; then row "Password hash" JIRIS_PASSWORD_HASH; fi
if [[ -n ${JIRIS_SETUP:-} ]]; then row "Setup file" "$JIRIS_SETUP"; fi
if [[ -n $tunnel_token ]]; then row "Tunnel token" "$JIRIS_TUNNEL_TOKEN_FILE"; fi
echo
echo "Pairing link (keep private; works once within 1 year, first phone becomes the owner):"
echo "  $link"
row "Saved to" "$pairing"
echo
echo "Built $out: JIris $release (build $build_id)"
