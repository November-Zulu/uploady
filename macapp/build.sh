#!/bin/sh
# Copyright (C) 2026 the uploady authors.
#
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this file,
# You can obtain one at https://mozilla.org/MPL/2.0/.

# Build Uploady.app into macapp/build.
#
#   macapp/build.sh            release build
#   macapp/build.sh debug      debug build
#
# The app bundles the uploady service program (built by "make build" in the
# repository root) and installs it as a launchd agent on first run. The
# bundle is signed ad hoc: fine for your own Mac, not for distribution.

set -eu

CONFIGURATION="${1:-release}"
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
APP="$HERE/build/Uploady.app"
VERSION="$(cd "$ROOT" && git describe --tags --always --dirty 2>/dev/null || echo dev)"

echo "Building the service ..."
(cd "$ROOT" && make build >/dev/null)

echo "Building the app ($CONFIGURATION) ..."
(cd "$HERE" && swift build -c "$CONFIGURATION" --product UploadyApp >/dev/null)
BINARY="$(cd "$HERE" && swift build -c "$CONFIGURATION" --show-bin-path)/UploadyApp"

rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
cp "$BINARY" "$APP/Contents/MacOS/Uploady"
# Without its debugging symbols: they are of no use in the bundle, and they
# name the folders the app was built in.
strip -S -x "$APP/Contents/MacOS/Uploady"
cp "$ROOT/bin/uploady" "$APP/Contents/Resources/uploady"
[ -f "$HERE/Resources/AppIcon.icns" ] && cp "$HERE/Resources/AppIcon.icns" "$APP/Contents/Resources/AppIcon.icns"

cat >"$APP/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>Uploady</string>
	<key>CFBundleDisplayName</key>
	<string>Uploady</string>
	<key>CFBundleIdentifier</key>
	<string>io.github.november-zulu.uploady</string>
	<key>CFBundleExecutable</key>
	<string>Uploady</string>
	<key>CFBundleIconFile</key>
	<string>AppIcon</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleShortVersionString</key>
	<string>${VERSION#v}</string>
	<key>CFBundleVersion</key>
	<string>${VERSION#v}</string>
	<key>LSMinimumSystemVersion</key>
	<string>14.0</string>
	<!-- A menu bar app: no Dock icon unless one of its windows is open. -->
	<key>LSUIElement</key>
	<true/>
	<key>NSHighResolutionCapable</key>
	<true/>
</dict>
</plist>
PLIST

# The licences of Uploady and of everything that is linked into the
# service program: whoever gets the app gets them with it.
mkdir -p "$APP/Contents/Resources/Licenses"
cp "$ROOT/LICENSE" "$ROOT/NOTICE" "$APP/Contents/Resources/Licenses/"
mkdir -p "$APP/Contents/Resources/Licenses/LICENSES"
cp "$ROOT"/LICENSES/* "$APP/Contents/Resources/Licenses/LICENSES/"
"$ROOT/scripts/licenses.sh" "$APP/Contents/Resources/Licenses/third-party" >/dev/null

# Nothing in the bundle may say where it was built or by whom.
if grep -rqaF -e "$HOME" -e "/Users/$(id -un)" "$APP"; then
	echo "error: the app bundle contains the path of your home folder:" >&2
	grep -rlaF -e "$HOME" -e "/Users/$(id -un)" "$APP" >&2
	exit 1
fi

# Sign the service program first, then the bundle around it.
codesign --force --sign - "$APP/Contents/Resources/uploady"
codesign --force --sign - "$APP"

echo "Built $APP"
