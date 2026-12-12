# Licensing

uploady reuses code from two upstream projects and links a number of
libraries. This document records what is under which licence and what that
requires.

## Code in this repository

| Files | Origin | Licence |
|---|---|---|
| `internal/stwatch/aggregator.go`, `aggregator_test.go` | Syncthing v2.2.0, `lib/watchaggregator/` | MPL-2.0 |
| `internal/stwatch/watch.go`, `watch_unsupported.go`, `watch_test.go` | Syncthing v2.2.0, `lib/fs/basicfs_watch*.go`, `basicfs_unix.go`, `basicfs.go` | MPL-2.0 |
| `internal/stwatch/eventtypes_darwin.go`, `eventtypes_kqueue.go` | Syncthing v2.2.0, `lib/fs/basicfs_watch_eventtypes_*.go` | MPL-2.0 |
| `internal/stwatch/types.go` | Syncthing v2.2.0, `lib/fs/filesystem.go`, `basicfs.go` | MPL-2.0 |
| everything else | written for uploady | MPL-2.0 ([LICENSE](../LICENSE)) |

The files adapted from Syncthing are Copyright (C) The Syncthing Authors.
Each keeps its original copyright and licence notice and states, directly
below it, which upstream file and version it comes from and what was
changed. The MPL-2.0 is a file-level copyleft: these files, including
modifications to them, stay under the MPL-2.0 and their source must be
available to whoever receives the program. It places no requirement on the
licence of the other files in the project. The full text is in
[LICENSES/Syncthing-MPL-2.0.txt](../LICENSES/Syncthing-MPL-2.0.txt).

No code was copied from rclone. Two things follow rclone's design and say so
in comments: the per-read check that a file being uploaded has not changed
(`internal/remote/source.go`, after rclone's local backend) and the removal
of an uploaded object that fails verification.

### The licence of uploady itself

The whole of this repository is under the Mozilla Public License, v. 2.0
([LICENSE](../LICENSE)): the files adapted from Syncthing, which have to
be, and everything written for uploady, the Mac app and the brand assets
included, which is put under it by this notice:

> This Source Code Form is subject to the terms of the Mozilla Public
> License, v. 2.0. If a copy of the MPL was not distributed with this
> file, You can obtain one at https://mozilla.org/MPL/2.0/.
>
> Copyright (C) 2026 the uploady authors.

Every source file (Go, Swift, shell, the Makefile) carries this notice at
its top. For the files that are not source code, such as the documents,
the example configuration and the images, it stands here and in `NOTICE`.

One licence for everything was chosen over the most permissive one for
uploady's own code. Of the licences of the parts, the MPL-2.0 is the most
demanding, and it is the one that fits them all: code under the MIT
licence, which is what the linked libraries are under, may be combined
with and distributed as part of an MPL-2.0 program as long as its notices
are kept. The reverse does not hold: the Syncthing files could not be put
under the MIT licence.

What the MPL-2.0 asks: whoever distributes the program, changed or not,
has to make the source of its files available under the same licence,
changes to them included, and say where. It is a file-level copyleft:
files of a larger work that are not from this repository can have any
licence. The linked libraries keep their own licences.

## Linked dependencies

| Dependency | Licence | Text |
|---|---|---|
| `github.com/rclone/rclone` | MIT | [LICENSES/rclone-MIT.txt](../LICENSES/rclone-MIT.txt) |
| `github.com/syncthing/notify` | MIT | [LICENSES/notify-MIT.txt](../LICENSES/notify-MIT.txt) |
| `go.etcd.io/bbolt` | MIT | [LICENSES/bbolt-MIT.txt](../LICENSES/bbolt-MIT.txt) |
| `github.com/BurntSushi/toml` | MIT | [LICENSES/toml-MIT.txt](../LICENSES/toml-MIT.txt) |
| Go standard library, `golang.org/x/*` | BSD-3-Clause | distributed with Go |

rclone links further modules: 55 in the default build (local and SMB
backends), about 1,200 when built with all backends. The exact set is fixed
by `go.sum`. In the default build they are under MIT, BSD, Apache-2.0 and
ISC licences, with two exceptions:

| Module | Licence | Comes in through |
|---|---|---|
| `github.com/cloudsoda/sddl` | LGPL-3.0 | rclone's SMB backend, by way of `github.com/cloudsoda/go-smb2` |
| `github.com/hashicorp/go-uuid` | MPL-2.0 | Kerberos support of the SMB client |

The LGPL allows its library to be linked into a program under another
licence, provided that whoever receives the program can replace the library
with a changed version of it. For a Go program, which is linked into one
file, that means being able to build the program again: the complete source
of uploady is available under the MPL-2.0, and `make build` builds it. The
LGPL is written as additions to the GPL, so the texts of both go with a
binary.

## Distributing a binary

Anyone who distributes a uploady binary to others has to:

1. include the copyright and licence notices of the linked dependencies,
   as their licences require (MIT and BSD licences require the notice to
   accompany copies; Apache-2.0 additionally any `NOTICE` file; the LGPL
   its own text and that of the GPL);
2. make the source of the program available under the MPL-2.0, which
   publishing this repository alongside the binary satisfies, and tell
   recipients where it is.

The first point is automated: `scripts/licenses.sh DIR` (`make licenses`)
takes the modules from the build itself and copies the licence, notice and
patent files of each, as its authors distribute them, into a folder per
module, with an index and the text of the GPL. It fails if a module has no
licence file. `macapp/build.sh` runs it, so the app carries the complete
set in `Contents/Resources/Licenses`, next to `LICENSE` and `NOTICE`. A
build with other tags (`-tags allbackends`) has to be given the same tags.
For use on your own machines no notice obligations arise.

This document is an engineering record, not legal advice.
