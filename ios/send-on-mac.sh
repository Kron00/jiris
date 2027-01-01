#!/bin/bash
# The part of send.sh that runs on the Mac. The key comes in on stdin.
set -euo pipefail
umask 077
key=$(mktemp -d)
trap 'rm -rf "$key"' EXIT
cat >"$key/AuthKey_$KEY_ID.p8"
say() { { grep -E '(error|warning):|\*\* .* \*\*|ERROR|UPLOAD SUCCEEDED' "$1" | grep -v appintentsmetadata | sort -u | cut -c1-400 | head -n 40; } || true; }
xcodebuild() { taskpolicy -b xcodebuild "$@"; } # Others may be testing on this Mac.
rm -rf JIris.xcarchive build/out

# Unsigned: Apple keeps the certificate itself and signs on the way out, so this Mac needs none.
xcodebuild archive -project JIris.xcodeproj -scheme JIris -configuration Release -destination generic/platform=iOS \
  -derivedDataPath build -archivePath JIris.xcarchive CURRENT_PROJECT_VERSION="$NUMBER" DEVELOPMENT_TEAM="$TEAM_ID" \
  AppIdentifierPrefix="$TEAM_ID." CODE_SIGNING_ALLOWED=NO >archive.log 2>&1 || { say archive.log; exit 1; }
app=$(echo JIris.xcarchive/Products/Applications/*.app)
id=$(plutil -extract CFBundleIdentifier raw "$app/Info.plist")
server=$(plutil -extract JIrisServer raw "$app/Info.plist")
[[ $server =~ ^https://[A-Za-z0-9.-]+$ ]] || { echo "JIRIS_SERVER is not an https address: '$server'" >&2; exit 1; }

# An app without a signature has no entitlements either, and then Apple's signature has none: no
# notifications, and no login that the extension can read. So write them in with an empty signature.
entitle() { # app or extension, its file, its id
  sed -e "s/\$(AppIdentifierPrefix)/$TEAM_ID./g" -e "s/\$(JIRIS_BUNDLE_ID)/$id/g" -e 's/$(JIRIS_APNS)/production/g' -e "s/\$(JIRIS_HOST)/${server#https://}/g" "$2" >"$key/entitlements"
  plutil -insert application-identifier -string "$TEAM_ID.$3" "$key/entitlements"
  plutil -insert 'com\.apple\.developer\.team-identifier' -string "$TEAM_ID" "$key/entitlements"
  codesign --force --sign - --entitlements "$key/entitlements" --generate-entitlement-der "$1"
}
for framework in "$app"/Frameworks/*.framework; do [[ -e $framework ]] || continue; codesign --force --sign - "$framework"; done
for extension in "$app"/PlugIns/*.appex; do entitle "$extension" Config/Picture.entitlements "$(plutil -extract CFBundleIdentifier raw "$extension/Info.plist")"; done
entitle "$app" Config/App.entitlements "$id"

cat >options.plist <<P
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>method</key><string>app-store-connect</string>
<key>destination</key><string>export</string>
<key>signingStyle</key><string>automatic</string>
<key>teamID</key><string>$TEAM_ID</string>
<key>manageAppVersionAndBuildNumber</key><false/>
</dict></plist>
P
xcodebuild -exportArchive -archivePath JIris.xcarchive -exportOptionsPlist options.plist -exportPath build/out -allowProvisioningUpdates \
  -authenticationKeyPath "$key/AuthKey_$KEY_ID.p8" -authenticationKeyID "$KEY_ID" -authenticationKeyIssuerID "$ISSUER_ID" >export.log 2>&1 || { say export.log; tail -5 export.log; exit 1; }

# What Apple signed is what counts.
unzip -q build/out/*.ipa -d "$key/out"
signed=$(echo "$key"/out/Payload/*.app)
rights=$(codesign -d --entitlements - --xml "$signed" 2>/dev/null | plutil -convert json -o - -)
extension=$(codesign -d --entitlements - --xml "$signed"/PlugIns/*.appex 2>/dev/null | plutil -convert json -o - -)
[[ $rights == *'"com.apple.developer.usernotifications.time-sensitive":true'* ]] || { echo "Missing com.apple.developer.usernotifications.time-sensitive: $rights" >&2; exit 1; }
[[ $rights == *'"aps-environment":"production"'* ]] || { echo "The app would get no notifications: $rights" >&2; exit 1; }
[[ $rights == *"$id.session"* && $extension == *"$id.session"* ]] || { echo "The extension could not read the login: $rights $extension" >&2; exit 1; }
[[ $rights == *"webcredentials:${server#https://}"* ]] || { echo "Password managers would not know the app: $rights" >&2; exit 1; }
echo "JIris $(plutil -extract CFBundleShortVersionString raw "$signed/Info.plist") ($NUMBER), signed, $(du -h build/out/*.ipa | cut -f1)"
[[ -z $CHECK ]] || exit 0
API_PRIVATE_KEYS_DIR=$key xcrun altool --upload-app -f build/out/*.ipa -t ios --apiKey "$KEY_ID" --apiIssuer "$ISSUER_ID" >upload.log 2>&1 || { say upload.log; tail -5 upload.log; exit 1; }
say upload.log
