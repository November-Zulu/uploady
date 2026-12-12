# Component reuse assessment

What uploady takes from Syncthing (v2.2.0) and rclone (v1.76.1), in which
form, and why. *Reused* means used unmodified as a dependency; *adapted*
means a modified copy lives in this repository with its origin and changes
recorded in the file header; *pattern* means the design was followed but the
code is uploady's own; *independent* means uploady implements it itself.

The reasoning behind the two central choices (rclone as a library; Syncthing
through `notify` plus adapted files rather than through `lib/fs`) is in
[ADR-0001](ADR-0001-architecture.md).

## Syncthing

| Upstream component | Form | Where | Why |
|---|---|---|---|
| `github.com/syncthing/notify` (FSEvents, inotify, kqueue backends, recursive watching, filtered watches) | **Reused**, pinned to the revision Syncthing v2.2.0 uses | dependency | This is the native watching engine. It is the part with the platform-specific risk and it is used untouched. |
| `lib/fs/basicfs_watch.go` — watch loop, overflow detection ("." event), mapping events to root-relative paths, rejecting events outside the root | **Adapted** | `internal/stwatch/watch.go` | 130 lines, but only reachable through `BasicFilesystem`, whose package imports the BEP protocol stack. Changes: a free function instead of a method, a plain function as ignore matcher, Windows paths dropped. The loop is unchanged. |
| `lib/fs/basicfs_watch_eventtypes_*.go` — per-platform event masks (the Linux ones were dropped with Linux support) | **Adapted** (package name only) | `internal/stwatch/eventtypes_*.go` | Constants that belong to the watch loop. |
| `lib/watchaggregator/aggregator.go` — event aggregation and debouncing: per-directory and total limits that collapse event storms into directory or full scans, delay, timeout for paths that keep changing, removals last | **Adapted** | `internal/stwatch/aggregator.go` | The algorithm is exactly what is needed, but its API needs Syncthing's `config.FolderConfiguration`, `config.Wrapper` and `events.Logger`. Changes: those three replaced by two durations; the filter for paths Syncthing itself is writing removed (uploady never writes into the watched tree). The algorithm is unchanged. |
| `lib/watchaggregator/aggregator_test.go`, `lib/fs/basicfs_watch_test.go` | **Adapted** | `internal/stwatch/*_test.go` | The upstream scenarios (aggregation limits, delay, removal ordering, ignore, rename, overflow, symlinked root, outside-root) run against the adapted code, so that the adaptation is known not to have changed behaviour. |
| `lib/model/folder.go` — watcher lifecycle: restart with growing backoff that resets after a healthy period, scan when watching (re)starts, periodic rescan with 3/4–5/4 jitter | **Pattern** | `internal/engine/inbox.go` (`watchLoop`, `rescanDelay`) | The code is welded to Syncthing's folder model, database and event bus. The behaviour is what matters and is reproduced. |
| `lib/scanner` — walk, and "a file that changes while being hashed is not accepted" | **Pattern** | `internal/engine/inbox.go` (`scanFull`), `internal/remote/source.go` (`HashFile`) | The scanner produces block lists for Syncthing's protocol and writes to its database. uploady needs a list of regular files and one hash per file. |
| `lib/fs` filesystem abstraction, `lib/osutil.TraversesSymlink` | **Not used**; replaced by the standard library's `os.Root` | `internal/safefs` | `os.Root` (Go 1.24+) confines access to a directory in the kernel-facing API itself, which is stronger than checking paths. Symlink refusal is added on top. |
| `lib/ignore` (`.stignore` patterns) | **Not used** | — | Exclusions use rclone's filter syntax instead, which the users of rclone remotes already know. One pattern language is enough. |
| Block-level integrity (`lib/protocol`, `lib/scanner/blocks.go`), temporary files and interrupted-pull recovery (`lib/model/sharedpullerstate.go`), database (`internal/db`) | **Not used** | — | These serve Syncthing's block-exchange protocol between peers. Uploads to rclone backends are whole-object; integrity is established with rclone's checksum machinery and recovery with uploady's journal. Syncthing's convention of temporary names is honoured by excluding `.syncthing.*`. |

## rclone

| Upstream component | Form | Where | Why |
|---|---|---|---|
| `fs/operations.Copy` — the upload: low-level retries with reopen, upload under a `.partial` name with rename for backends that need it, multi-thread uploads, removal of failed copies, rclone's own post-transfer size and checksum comparison | **Reused** | `internal/remote/remote.go` (`Upload`) | "Probably the most important operation in rclone" (its own comment). Nothing here is reimplemented. |
| `backend/local`, `backend/smb` — the storage backends | **Reused** | linked in (`internal/remote/backends.go`) | The destinations in use. Every other rclone backend is available unmodified with the build tag `allbackends` (`backend/all`) or one import line. |
| `fs/config`, `fs/config/configfile` — the rclone configuration file, including encrypted configurations and token refresh | **Reused** | `remote.Init` | Remotes are defined once, with `rclone config`. Credentials never enter uploady's configuration. |
| `fs/accounting` — bandwidth limiting (token bucket, timetables), transfer statistics | **Reused** | `remote.Init`, `remote.Stats` | `bwlimit` in the configuration is rclone's `--bwlimit`; throughput and per-file progress in the status API come from rclone's statistics. |
| `fs/filter` — include/exclude rules | **Reused** | `internal/engine/inbox.go` (`newFilter`) | Exclusion patterns are rclone filter patterns, matched by rclone's code, for files and for directories (so excluded directories are neither scanned nor watched). |
| `fs/hash` — multi-hasher over all checksum types rclone knows | **Reused** | `remote.HashFile` | The source is hashed once with every type the destination supports, plus SHA-256. |
| `fs/operations.Open` (reopen on transient errors), `fs/fserrors` | **Reused** | `remote/verify.go`, `remote/source.go` | Verification downloads survive transient errors; source errors are marked so that rclone does not retry what cannot succeed. |
| `fs/operations` post-copy verification | **Reused, and not relied upon** | — | Left enabled, but it treats a missing checksum as a match, so it cannot be the basis for deleting a source. |
| `backend/local` as the *source* of uploads | **Not used**; replaced by `remote.Source` | `internal/remote/source.go` | Independent implementation of `fs.Object`, so that rclone can only read the exact, hashed version of a file from inside the inbox (ADR-0001, Decision 4). The per-read "file changed" check follows the local backend's own, with the full fingerprint instead of size and modification time. |
| `fs/sync`, `fs/march` — directory synchronisation and transfer orchestration | **Not used** | — | They compare two trees and decide what to copy and delete. The inbox has no tree to compare with: every file is to be moved, one at a time, with a commit protocol that sync does not have (`rclone move` deletes the source after rclone's own check). Per-file orchestration is the engine's job. |
| `fs/operations.Move`/`DeleteFile` for removing the source | **Not used** | — | Removing the source is the commit of the transaction and is done by the quarantine protocol. |
| rclone's signal handling (`lib/atexit`) | **Disabled** | `remote.Init` | It exits the process on SIGTERM; the service shuts down gracefully itself. |

## Independently implemented

| Component | Where | Why there was nothing to reuse |
|---|---|---|
| Transfer lifecycle, commit by quarantine, crash recovery | `internal/engine/transfer.go` | This is the product. Neither upstream has "delete the source only after independent verification, recoverably". |
| Readiness detection, retry backoff, offline detection and resumption, concurrency limits | `internal/engine/inbox.go` | Specific to an inbox. |
| Independent delivery verification | `internal/remote/verify.go` | Stricter than rclone's by requirement. |
| Collision handling (never overwrite, deterministic conflict names, destination-name locks) | `internal/engine/transfer.go`, `names.go` | rclone's policies are about which side wins. |
| Transfer journal | `internal/journal` | On bbolt, which rclone already depends on. |
| File identity | `internal/fsid` | Device, inode and inode change time; neither upstream exposes this. |
| Configuration, status API, CLI, service definitions | `internal/config`, `internal/api`, `cmd/uploady`, `deploy/` | Product surface. |

## Pinned versions

| Dependency | Version | Note |
|---|---|---|
| `github.com/rclone/rclone` | v1.76.1 | latest stable release when written |
| `github.com/syncthing/notify` | v0.0.0-20250528144937-c7027d4f7465 | the revision Syncthing v2.2.0 pins; upstream tags no releases |
| Syncthing sources adapted from | v2.2.0 (commit 4c7658921531) | recorded in every adapted file |
| `go.etcd.io/bbolt` | v1.5.0 | the version rclone v1.76.1 uses |
| `github.com/BurntSushi/toml` | v1.6.0 | |

`go.mod` and `go.sum` pin the complete dependency graph. To move to a new
rclone release: `go get github.com/rclone/rclone@vX.Y.Z && go mod tidy`,
then `make check`. The tests `TestAllowedRcloneOptionsExist` and
`TestAllowedRcloneOptionsCanBeSet` fail if an option the configuration
accepts was renamed or removed.
