#!/bin/bash
# Builds the macOS USB receiver with the development profile, runs its self-test and saves a
# report (docs/macos-usb-importer.md, "Test it"). Run it in the mobd repository, on a Mac listed
# in the profile, with the profile's Apple Development certificate in the keychain:
#
#   tools/usb-selftest.sh PATH/TO/Mob_USB_Development.provisionprofile [seconds]
#
# The self-test plugs in mobd's emulated test device (Mob USB/IP loopback, 1209:0001) for the given
# seconds (default 30), then removes it. Nothing is installed and mobd is not touched.
set -uo pipefail
profile=${1:-}
seconds=${2:-30}
entitlement=com.apple.developer.usb.host-controller-interface
report=usb-selftest-$(date +%Y%m%d-%H%M%S).txt
exec > >(tee "$report") 2>&1

fail() { echo "✗ $*"; echo; echo "Report: $report"; exit 1; }
ok() { echo "✓ $*"; }

echo "== Mob USB receiver self-test, $(date)"
[ "$(uname -s)" = Darwin ] || fail "run this on a Mac"
[ "$(uname -m)" = arm64 ] || fail "Apple Silicon only (this Mac is $(uname -m))"
ok "macOS $(sw_vers -productVersion), $(uname -m)"
[ -f Makefile ] && [ -f cmd/mobd-usb/main.go ] ||
	fail "run it in the mobd repository on branch feat/macos-usb-receiver (git checkout feat/macos-usb-receiver)"
ok "mobd repository, branch $(git branch --show-current 2>/dev/null), commit $(git log --oneline -1 2>/dev/null)"
command -v go >/dev/null || fail "Go is not installed (brew install go, or https://go.dev/dl)"
ok "$(go version)"
xcrun --show-sdk-path >/dev/null 2>&1 || fail "the Xcode command line tools are missing: xcode-select --install"
ok "macOS SDK $(xcrun --show-sdk-version)"

[ -n "$profile" ] && [ -f "$profile" ] || fail "usage: $0 PATH/TO/Mob_USB_Development.provisionprofile [seconds]"
decoded=$(mktemp)
trap 'rm -f "$decoded"' EXIT
security cms -D -i "$profile" >"$decoded" 2>/dev/null || fail "$profile is not a provisioning profile"
plutil -extract "Entitlements.${entitlement//./\\.}" raw "$decoded" >/dev/null 2>&1 ||
	fail "the profile does not grant $entitlement"
ok "profile grants $entitlement, expires $(plutil -extract ExpirationDate raw "$decoded")"

udid=$(system_profiler SPHardwareDataType 2>/dev/null | sed -n 's/.*Provisioning UDID: //p')
plutil -p "$decoded" | grep -q "\"$udid\"" ||
	fail "this Mac ($udid) is not in the profile: add it under Devices and regenerate the profile"
ok "this Mac ($udid) is in the profile"

identity=
n=$(plutil -extract DeveloperCertificates raw "$decoded")
for i in $(seq 0 $((n - 1))); do
	sha=$(plutil -extract "DeveloperCertificates.$i" raw "$decoded" | base64 -D | shasum -a 1 | cut -d' ' -f1 | tr a-f A-F)
	if security find-identity -v -p codesigning | grep -q "$sha"; then
		identity=$sha
		name=$(security find-identity -v -p codesigning | grep "$sha" | head -1 | sed 's/.*"\(.*\)"/\1/')
	fi
done
[ -n "$identity" ] || fail "none of the profile's certificates is in this Mac's keychain with its private key"
ok "signing with $name"

echo
echo "== build"
rm -rf bin/MobUSB.app
make usb-receiver USB_SIGN_IDENTITY="$identity" USB_PROFILE="$profile" 2>&1 | grep -v "duplicate libraries" ||
	true
[ -x bin/MobUSB.app/Contents/MacOS/mobd-usb ] || fail "build failed"
codesign -d --entitlements - --xml bin/MobUSB.app 2>/dev/null | grep -q "$entitlement" ||
	fail "the built receiver lacks the entitlement"
ok "bin/MobUSB.app built and signed with the entitlement"

echo
echo "== self-test (${seconds}s): System Information → USB shows \"Mob USB/IP loopback\" meanwhile"
echo "   If macOS asks to allow anything, allow it and note what it asked."
bin/MobUSB.app/Contents/MacOS/mobd-usb selftest "$seconds"
status=$?
echo
echo "== system log (last 2 minutes, IOUSBHost and the receiver)"
log show --last 2m --style compact \
	--predicate 'subsystem == "com.apple.iokit.usb.framework.IOUSBHost" OR process == "mobd-usb" OR (process == "kernel" AND eventMessage CONTAINS[c] "IOUSBHostControllerInterface")' \
	2>/dev/null | tail -40
echo
if [ $status -eq 0 ]; then
	echo "✓ self-test finished"
else
	echo "✗ self-test failed (exit $status)"
fi
echo "Report: $report  (send it back)"
exit $status
