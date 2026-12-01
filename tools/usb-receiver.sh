#!/bin/bash
# Builds MobUSB.app, mobd's USB receiver on macOS (docs/macos-usb-importer.md), into bin/.
#
#   tools/usb-receiver.sh                         unsigned for the entitlement (ad hoc): builds and
#                                                 tests the pipeline; macOS refuses the controller
#   tools/usb-receiver.sh IDENTITY PROFILE        signed with IDENTITY (an "Apple Development: …"
#                                                 certificate) and the development PROFILE
#                                                 (docs/apple-usb-entitlement.md, steps 3–6)
#
# The release workflow passes its Developer ID identity and profile, with RELEASE_VERSION (the
# bundle's version) and APP=dist/MobUSB.app; it adds a secure timestamp for notarization.
set -euo pipefail
identity=${1:-} profile=${2:-}
app=${APP:-bin/MobUSB.app}
entitlement=com.apple.developer.usb.host-controller-interface
version=${RELEASE_VERSION:-$(sed -n 's/^var version = "\(.*\)"/\1/p' cmd/mobd/main.go)}
timestamp=--timestamp=none
[ -z "${RELEASE_VERSION:-}" ] || timestamp=--timestamp

rm -rf "$app"
mkdir -p "$app/Contents/MacOS"
CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o "$app/Contents/MacOS/mobd-usb" ./cmd/mobd-usb
cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>CFBundleIdentifier</key><string>com.xrdavies.mobd.usb</string>
	<key>CFBundleExecutable</key><string>mobd-usb</string>
	<key>CFBundleName</key><string>MobUSB</string>
	<key>CFBundlePackageType</key><string>APPL</string>
	<key>CFBundleShortVersionString</key><string>$version</string>
	<key>CFBundleVersion</key><string>$version</string>
	<key>LSMinimumSystemVersion</key><string>13.0</string>
	<key>LSUIElement</key><true/>
</dict></plist>
PLIST

if [ -z "$identity" ]; then
	codesign --force --sign - --identifier com.xrdavies.mobd.usb "$app"
	echo "Built $app, ad hoc: without the entitlement macOS refuses the USB controller."
	echo "For a working receiver: make usb-receiver USB_SIGN_IDENTITY=\"Apple Development: …\" USB_PROFILE=…"
	exit 0
fi
[ -f "$profile" ] || { echo "USB_PROFILE: no profile at '$profile'" >&2; exit 1; }
decoded=$(mktemp)
trap 'rm -f "$decoded" "${entitlements:-}"' EXIT
security cms -D -i "$profile" > "$decoded"
# The key has dots, which plutil -extract reads as a path: escape them.
plutil -extract "Entitlements.${entitlement//./\\.}" raw "$decoded" >/dev/null 2>&1 ||
	{ echo "$profile does not grant $entitlement: regenerate it after enabling the capability (docs/apple-usb-entitlement.md, step 5)" >&2; exit 1; }
team=$(plutil -extract TeamIdentifier.0 raw "$decoded")
expires=$(plutil -extract ExpirationDate raw "$decoded")
cp "$profile" "$app/Contents/embedded.provisionprofile"
entitlements=$(mktemp)
cat > "$entitlements" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>$entitlement</key><true/>
	<key>com.apple.application-identifier</key><string>$team.com.xrdavies.mobd.usb</string>
	<key>com.apple.developer.team-identifier</key><string>$team</string>
</dict></plist>
PLIST
codesign --force "$timestamp" --options runtime --entitlements "$entitlements" --sign "$identity" "$app"
codesign --verify --strict --verbose=1 "$app"
echo "Built $app for team $team (profile expires $expires)."
echo "Check:   codesign -d --entitlements - $app"
echo "Try:     $app/Contents/MacOS/mobd-usb selftest"
echo "Install: make install-usb-receiver   (next to ~/.local/bin/mobd)"
