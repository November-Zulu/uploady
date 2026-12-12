#!/bin/sh
# Copyright (C) 2026 the uploady authors.
#
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this file,
# You can obtain one at https://mozilla.org/MPL/2.0/.

# Install uploady for the current user without the Mac app: the binary, an
# example configuration (only if there is none yet) and the launchd agent.

usage() {
	cat <<'USAGE'
Install uploady for the current user: the binary, an example configuration
(only if there is none yet) and the launchd agent.

Nothing is installed system-wide and nothing needs root. The service is
not started unless --enable is given, because the configuration has to be
edited first.

  scripts/install.sh [--prefix DIR] [--binary FILE] [--enable]

  --prefix DIR   install the binary to DIR/bin   (default: ~/.local)
  --binary FILE  install this binary instead of building one
  --enable       also load and start the service
USAGE
}

set -eu

PREFIX="${HOME}/.local"
BINARY=""
ENABLE=0

while [ $# -gt 0 ]; do
	case "$1" in
	--prefix) PREFIX="$2"; shift 2 ;;
	--binary) BINARY="$2"; shift 2 ;;
	--enable) ENABLE=1; shift ;;
	-h | --help) usage; exit 0 ;;
	*) echo "install.sh: unknown option: $1" >&2; exit 2 ;;
	esac
done

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OS="$(uname -s)"
CONFIG_DIR="${HOME}/.config/uploady"
CONFIG="${CONFIG_DIR}/config.toml"
BIN="${PREFIX}/bin/uploady"

[ "$OS" = "Darwin" ] || { echo "install.sh: unsupported system: $OS (uploady runs on macOS)" >&2; exit 1; }

# --- binary -----------------------------------------------------------------
if [ -z "$BINARY" ]; then
	command -v go >/dev/null 2>&1 || {
		echo "install.sh: Go is required to build uploady (https://go.dev/dl/), or pass --binary" >&2
		exit 1
	}
	echo "Building uploady ..."
	(cd "$ROOT" && make build)
	BINARY="${ROOT}/bin/uploady"
fi
[ -f "$BINARY" ] || { echo "install.sh: no such file: $BINARY" >&2; exit 1; }

mkdir -p "${PREFIX}/bin"
# Install by rename so that a running service is not handed a half-written
# binary.
cp "$BINARY" "${BIN}.new"
chmod 755 "${BIN}.new"
mv -f "${BIN}.new" "$BIN"
echo "Installed binary:        $BIN"

# --- configuration ------------------------------------------------------------
mkdir -p "$CONFIG_DIR"
chmod 700 "$CONFIG_DIR"
if [ -e "$CONFIG" ]; then
	echo "Kept configuration:      $CONFIG"
else
	(umask 077 && cp "${ROOT}/examples/config.toml" "$CONFIG")
	chmod 600 "$CONFIG"
	echo "Installed example config: $CONFIG   <- edit this"
fi

# --- service ------------------------------------------------------------------
escape() { printf '%s' "$1" | sed 's/[&|\\]/\\&/g'; }

AGENTS="${HOME}/Library/LaunchAgents"
LOG_DIR="${HOME}/Library/Logs/uploady"
PLIST="${AGENTS}/io.github.november-zulu.uploady.agent.plist"
mkdir -p "$AGENTS" "$LOG_DIR"
# The log names your files and folders: keep it to yourself. launchd would
# create it readable by everyone.
chmod 700 "$LOG_DIR"
touch "${LOG_DIR}/uploady.log"
chmod 600 "${LOG_DIR}/uploady.log"
sed -e "s|__BIN__|$(escape "$BIN")|g" \
	-e "s|__CONFIG__|$(escape "$CONFIG")|g" \
	-e "s|__LOG_DIR__|$(escape "$LOG_DIR")|g" \
	"${ROOT}/deploy/launchd/io.github.november-zulu.uploady.agent.plist" >"$PLIST"
chmod 644 "$PLIST"
echo "Installed launchd agent: $PLIST"
echo "Log file:                ${LOG_DIR}/uploady.log"
if [ "$ENABLE" -eq 1 ]; then
	launchctl bootout "gui/$(id -u)/io.github.november-zulu.uploady.agent" 2>/dev/null || true
	launchctl bootstrap "gui/$(id -u)" "$PLIST"
	echo "Service started."
else
	START="launchctl bootstrap gui/\$(id -u) \"$PLIST\""
fi

if [ "$ENABLE" -eq 0 ]; then
	cat <<NEXT

Next steps:
  1. Edit $CONFIG
  2. Check it:        $BIN validate --probe
  3. Preview:         $BIN dry-run
  4. Start:           $START
  5. Watch it:        $BIN status
NEXT
fi

case ":${PATH}:" in
*":${PREFIX}/bin:"*) ;;
*) echo; echo "Note: ${PREFIX}/bin is not in your PATH." ;;
esac
