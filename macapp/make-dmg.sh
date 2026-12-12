#!/bin/sh
# Copyright (C) 2026 the uploady authors.
#
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this file,
# You can obtain one at https://mozilla.org/MPL/2.0/.

# Package Uploady.app as a disk image to install from: the app next to a
# link to the Applications folder, to drag one onto the other, in a window
# laid out after the brand sheet.
#
#   macapp/make-dmg.sh         writes macapp/build/Uploady.dmg
#
# The window is arranged by asking the Finder to do it, on a writable copy
# of the image that is then compressed. That needs a logged-in session in
# which this script may control the Finder (macOS asks once), and the image
# appears on screen for a few seconds. Without that the image is still
# built, with the same contents in a plain window; UPLOADY_DMG_PLAIN=1
# builds it that way on purpose.
#
# The image is not signed or notarised. On another Mac, Gatekeeper will
# refuse the app until it is signed with a Developer ID and notarised; on
# the Mac it was built on it opens as it is.

set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
APP="$HERE/build/Uploady.app"
DMG="$HERE/build/Uploady.dmg"
VOLUME="Uploady"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/uploady-dmg.XXXXXX")"
STAGE="$WORK/stage"
DEVICE=""

cleanup() {
	[ -n "$DEVICE" ] && hdiutil detach -quiet -force "$DEVICE" >/dev/null 2>&1
	rm -rf "$WORK"
}
trap cleanup EXIT

[ -d "$APP" ] || "$HERE/build.sh"

# The layout, in points from the top left of the window's content. The
# background (Brand/dmg-background.png, drawn by "make brand") has its
# arrow between these two places.
WIDTH=640
HEIGHT=400
ICON=128
APP_X=170
LINK_X=470
ICON_Y=185
TITLE_BAR=28

mkdir "$STAGE"
cp -R "$APP" "$STAGE/Uploady.app"
ln -s /Applications "$STAGE/Applications"
mkdir "$STAGE/.background"
cp "$HERE/Brand/dmg-background.png" "$STAGE/.background/background.png"

rm -f "$DMG"

if [ "${UPLOADY_DMG_PLAIN:-}" = "1" ]; then
	hdiutil create -quiet -volname "$VOLUME" -srcfolder "$STAGE" -fs HFS+ -format UDZO -ov "$DMG"
	echo "Built $DMG (window not arranged)"
	exit 0
fi

# A writable image with room for what the Finder writes.
SIZE_MB=$(( $(du -sm "$STAGE" | cut -f1) + 16 ))
hdiutil create -quiet -volname "$VOLUME" -srcfolder "$STAGE" -fs HFS+ -format UDRW -size "${SIZE_MB}m" -ov "$WORK/rw.dmg"
# (hdiutil says on newer systems that "attach" is deprecated; it works.)
ATTACHED="$(hdiutil attach -readwrite -noverify -noautoopen "$WORK/rw.dmg" 2>"$WORK/attach.log")" || { cat "$WORK/attach.log" >&2; exit 1; }
DEVICE="$(printf '%s\n' "$ATTACHED" | awk '/^\/dev\// { print $1; exit }')"
MOUNT="$(printf '%s\n' "$ATTACHED" | sed -n 's|^/dev/[^[:space:]]*[[:space:]]*Apple_HFS[[:space:]]*||p' | head -1)"
[ -d "$MOUNT" ] || { echo "the image did not mount" >&2; exit 1; }
# Another volume of the same name may be mounted: the Finder then knows
# this one as "Uploady 1".
DISK="$(basename "$MOUNT")"

ARRANGED=yes
osascript >/dev/null 2>"$WORK/finder.log" <<EOF || ARRANGED=no
with timeout of 60 seconds
	tell application "Finder"
		tell disk "$DISK"
			open
			tell container window
				set current view to icon view
				set toolbar visible to false
				set statusbar visible to false
				set pathbar visible to false
				set bounds to {200, 140, 200 + $WIDTH, 140 + $HEIGHT + $TITLE_BAR}
			end tell
			set options to the icon view options of container window
			tell options
				set arrangement to not arranged
				set icon size to $ICON
				set text size to 13
				set label position to bottom
				set shows item info to false
				set shows icon preview to false
			end tell
			set background picture of options to file ".background:background.png"
			set position of item "Uploady.app" of container window to {$APP_X, $ICON_Y}
			set position of item "Applications" of container window to {$LINK_X, $ICON_Y}
			-- Closing and opening again makes the Finder write the layout down.
			close
			open
			update without registering applications
			delay 2
			close
		end tell
	end tell
end timeout
EOF
if [ "$ARRANGED" = no ]; then
	echo "warning: the Finder did not arrange the window: $(tr '\n' ' ' <"$WORK/finder.log")" >&2
fi

# The icon of the mounted volume: the app's. This comes after the Finder
# has done its part, because the Finder removes an icon file it finds on a
# volume that was not marked as having one when it was mounted.
SETFILE="$(xcrun -f SetFile 2>/dev/null || true)"
if [ -n "$SETFILE" ]; then
	cp "$HERE/Resources/AppIcon.icns" "$MOUNT/.VolumeIcon.icns"
	"$SETFILE" -c icnC "$MOUNT/.VolumeIcon.icns"
	"$SETFILE" -a C "$MOUNT"
fi

# What macOS adds to a writable volume and an installer does not need.
rm -rf "$MOUNT/.fseventsd" "$MOUNT/.Trashes" 2>/dev/null || true
sync

# The Finder may still hold the volume for a moment.
tries=0
until hdiutil detach -quiet "$DEVICE" 2>/dev/null; do
	tries=$((tries + 1))
	[ "$tries" -ge 10 ] && { hdiutil detach -quiet -force "$DEVICE"; break; }
	sleep 1
done
DEVICE=""

hdiutil convert -quiet "$WORK/rw.dmg" -format UDZO -imagekey zlib-level=9 -ov -o "$DMG"
if [ "$ARRANGED" = yes ]; then
	echo "Built $DMG"
else
	echo "Built $DMG (window not arranged)"
fi
