#!/bin/sh
# Copyright (C) 2026 the uploady authors.
#
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this file,
# You can obtain one at https://mozilla.org/MPL/2.0/.

# Remove what scripts/install.sh installed.

usage() {
	cat <<'USAGE'
Remove what scripts/install.sh installed: the launchd agent and the binary.
The configuration and the state directory (transfer journal) are left
alone; their locations are printed.

  scripts/uninstall.sh [--prefix DIR]
USAGE
}

set -eu

PREFIX="${HOME}/.local"
while [ $# -gt 0 ]; do
	case "$1" in
	--prefix) PREFIX="$2"; shift 2 ;;
	-h | --help) usage; exit 0 ;;
	*) echo "uninstall.sh: unknown option: $1" >&2; exit 2 ;;
	esac
done

BIN="${PREFIX}/bin/uploady"

[ "$(uname -s)" = "Darwin" ] || { echo "uninstall.sh: unsupported system" >&2; exit 1; }

PLIST="${HOME}/Library/LaunchAgents/io.github.november-zulu.uploady.agent.plist"
launchctl bootout "gui/$(id -u)/io.github.november-zulu.uploady.agent" 2>/dev/null || true
if [ -f "$PLIST" ]; then
	rm -f "$PLIST"
	echo "Removed $PLIST"
fi
STATE="${HOME}/Library/Application Support/uploady"

if [ -f "$BIN" ]; then
	rm -f "$BIN"
	echo "Removed $BIN"
fi

cat <<NOTE

Left in place:
  configuration:  ${HOME}/.config/uploady
  state/journal:  ${STATE}
  inside every inbox: the directory .uploady (remove it once it is empty;
  a file in .uploady/commit or .uploady/rescued is a source file that still
  needs your attention)
NOTE
