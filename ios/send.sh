#!/bin/bash
# Builds the iOS app on a Mac and sends it to TestFlight.
#
#   ios/send.sh [--check]
#
# --check makes the signed app and looks at it, but does not send it.
#
# KEYS (~/.config/jiris/apple when missing) is a folder that only you can read, with
#   key.p8        an App Store Connect API key with the role Admin, so that Apple can sign for us
#   ids           KEY_ID=, ISSUER_ID= and TEAM_ID=, one on each line
#   app.xcconfig  JIRIS_BUNDLE_ID and JIRIS_SERVER, see Config/Local.example.xcconfig
#   mac           the ssh name of a Mac with Xcode, or set MAC. The key is there only while this runs
set -euo pipefail
cd "$(dirname "$0")"
DIR=${DIR:-Library/Caches/jiris-send} KEYS=${KEYS:-$HOME/.config/jiris/apple}
MAC=${MAC:-$(cat "$KEYS/mac")}
[[ $DIR =~ ^Library/Caches/jiris-[a-z]+$ ]] || { echo "DIR has to be Library/Caches/jiris-NAME" >&2; exit 2; }
check=
case ${1:-} in --check) check=1 ;; '') ;; *) sed -n 2,14p "$0"; exit 2 ;; esac
[[ -n $check || -z $(git status --porcelain .) ]] || { echo "Commit your changes first, so that it is clear what was sent." >&2; exit 1; }
[[ $(stat -L -c %a "$KEYS/key.p8") = 600 ]] || { echo "Only you should be able to read $KEYS/key.p8: chmod 600" >&2; exit 1; }
KEY_ID='' ISSUER_ID='' TEAM_ID=''
# shellcheck source=/dev/null
. "$KEYS/ids"
for v in "$KEY_ID" "$ISSUER_ID" "$TEAM_ID"; do [[ $v =~ ^[A-Za-z0-9-]+$ ]] || { echo "$KEYS/ids is not complete" >&2; exit 1; }; done
number=$(date -u +%Y%m%d.%H%M) # Each one has to be higher than the last.
ssh "$MAC" "mkdir -p '$DIR'"
rsync -a --delete --exclude build --exclude '*.log' --exclude '*.xcarchive' --exclude Local.xcconfig ./ "$MAC:$DIR/"
rsync -a "$KEYS/app.xcconfig" "$MAC:$DIR/Config/Local.xcconfig"
ssh "$MAC" "cd '$DIR' && CHECK='$check' NUMBER=$number KEY_ID='$KEY_ID' ISSUER_ID='$ISSUER_ID' TEAM_ID='$TEAM_ID' bash send-on-mac.sh" <"$KEYS/key.p8"
