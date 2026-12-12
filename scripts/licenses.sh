#!/bin/sh
# Copyright (C) 2026 the uploady authors.
#
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this file,
# You can obtain one at https://mozilla.org/MPL/2.0/.

# Collect the licence and notice files of everything that is linked into
# the uploady program, for shipping with a binary.

usage() {
	cat <<'USAGE'
Collect the licence and notice files of every Go module that is linked into
the uploady program, and of Go itself, into a directory:

  scripts/licenses.sh DIR [go build flags, such as -tags allbackends]

DIR gets one folder per module and an index, THIRD-PARTY.txt. The modules
are taken from the build itself (go list -deps), so the set is exactly what
the binary contains. It is an error if a module has no licence file.
USAGE
}

set -eu

case "${1:-}" in
"" | -h | --help) usage; [ -n "${1:-}" ] && exit 0 || exit 2 ;;
esac
OUT="$1"
shift

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
SELF="$(go list -m)"

rm -rf "$OUT"
mkdir -p "$OUT"
INDEX="$OUT/THIRD-PARTY.txt"
{
	echo "Third-party software in uploady"
	echo "==============================="
	echo
	echo "The uploady program contains the following Go modules. The licence and"
	echo "notice files of each are in the folder of its name, as its authors"
	echo "distribute them."
	echo
} >"$INDEX"

missing=0
go list -deps "$@" -f '{{with .Module}}{{.Path}} {{.Version}} {{.Dir}}{{end}}' ./cmd/uploady | sort -u |
	while read -r module version dir; do
		[ "$module" = "$SELF" ] && continue
		found=""
		for file in "$dir"/*; do
			[ -f "$file" ] || continue
			case "$(basename "$file" | tr '[:lower:]' '[:upper:]')" in
			LICENSE* | LICENCE* | COPYING* | NOTICE* | COPYRIGHT* | PATENTS* | UNLICENSE*)
				mkdir -p "$OUT/$module"
				cp "$file" "$OUT/$module/"
				chmod 644 "$OUT/$module/$(basename "$file")"
				found="$found $(basename "$file")"
				;;
			esac
		done
		if [ -z "$found" ]; then
			echo "licenses.sh: no licence file in $module $version ($dir)" >&2
			echo missing >>"$OUT/.missing"
		fi
		echo "$module $version:$found" >>"$INDEX"
	done
if [ -f "$OUT/.missing" ]; then
	rm -f "$OUT/.missing"
	exit 1
fi

# Go itself: the standard library and the runtime are in every binary. Not
# every installation of Go carries its licence, so a copy is kept here.
mkdir -p "$OUT/go"
cp "$ROOT/LICENSES/Go-BSD-3-Clause.txt" "$OUT/go/LICENSE"
echo "go $(go env GOVERSION): LICENSE (the Go standard library and runtime)" >>"$INDEX"

# The GNU LGPL is written as additions to the GNU GPL, so a module under
# the LGPL needs the text of the GPL beside it.
if grep -rqs "GNU LESSER GENERAL PUBLIC LICENSE" "$OUT"; then
	cp "$ROOT/LICENSES/GPL-3.0.txt" "$OUT/GPL-3.0.txt"
	{
		echo
		echo "Modules under the GNU Lesser General Public License: the LGPL adds"
		echo "permissions to the GNU General Public License, whose text is in"
		echo "GPL-3.0.txt. The source of uploady, from which the program can be"
		echo "built again with a changed version of such a module, is at"
		echo "https://github.com/November-Zulu/uploady"
	} >>"$INDEX"
fi

echo "Collected the licences of $(find "$OUT" -mindepth 1 -type d | while read -r d; do ls "$d" | grep -qi -E '^(licen|copying|unlicense)' && echo x; done | wc -l | tr -d ' ') components into $OUT"
