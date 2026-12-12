# ADR-0001: Architecture of the upload inbox

Status: accepted · Upstreams studied: Syncthing v2.2.0, rclone v1.76.1

This record explains the decisions that shape uploady. The component by
component assessment of what is reused is in [REUSE.md](REUSE.md); the
resulting lifecycle and its guarantees are in [LIFECYCLE.md](LIFECYCLE.md).

## Context

The service has one job with one hard requirement: move files from a local
directory to a remote and delete the local copy, without ever deleting
something that has not verifiably arrived. Two mature projects already solve
most of the hard parts:

- **Syncthing** knows how to watch a directory tree natively on every
  platform, how to turn a storm of raw events into a small number of paths
  worth looking at, and how to keep a watcher alive.
- **rclone** knows how to talk to some seventy storage systems, how to
  retry, how to upload large files, how to limit bandwidth, and how to
  compare checksums across backends that all do it differently.

Neither is designed to be the other half of this service. Syncthing is a
bidirectional synchroniser built around its own protocol and database;
rclone is a command that runs to completion. The decisions below are about
taking what is proven from each without taking the rest.

## Decision 1: link rclone as a Go library

**Chosen:** import `github.com/rclone/rclone` packages (`fs`,
`fs/operations`, `fs/accounting`, `fs/filter`, `fs/hash`, `fs/config` and
the storage backends in use) at the pinned release v1.76.1.

**Rejected:** invoking the `rclone` binary per file, or driving a long-lived
`rclone rcd` over its remote-control API.

| Criterion | Library | Binary |
|---|---|---|
| Control over what is read | Full: uploady supplies the source object, so rclone can only read the exact file version that was hashed (Decision 4) | None: rclone opens the path itself; a file swapped between uploady's check and rclone's open would be uploaded |
| Verification | Direct access to the destination object, its checksums and its content | Parsing `lsjson`/`check` output, one process per question |
| Never overwrite | Checked through the same `fs.Fs` handle that uploads | `--immutable`/`--ignore-existing` semantics do not distinguish "identical" from "different" |
| Failure classification | Go error values (`fserrors`), context cancellation | Exit codes and log text |
| Progress, bandwidth | `fs/accounting` in process | Polling the rc API |
| Deployment | One binary | Two artefacts whose versions must match what was tested |
| Upgrading rclone | Rebuild with a new pinned version | User can upgrade independently, including to versions never tested with uploady |
| Isolation | A crash in a backend takes the service down (and is recovered from, by design) | Process boundary |
| Footprint | 18 MB binary and about 34 MB resident with the local and SMB backends; 69 MB and about 60 MB with all backends | Small service plus the rclone binary |
| API stability | rclone's Go API carries no compatibility promise | The CLI is stable |

The deciding criteria are the first three: they are the data-integrity
ones. The cost is the binary size and a deliberate upgrade step. The API
risk is contained by pinning the version, by keeping all rclone calls in one
package (`internal/remote`, under 900 lines) and by tests that fail if an
option name the configuration accepts disappears in a new rclone version.

Consequences worth knowing:

- rclone keeps its configuration in process-wide state, so it is initialised
  once (`remote.Init`).
- rclone installs a signal handler that exits the process the first time a
  transfer starts. uploady disables it (`atexit.IgnoreSignals`) because it
  does its own graceful shutdown. This was found by testing, not by reading.
- **Which backends are linked is a build decision.** The first version
  linked all of rclone's backends so that any existing remote configuration
  would work, at 69 MB. The owner then narrowed the destinations to local
  directories and SMB servers, and the default build now links only those
  two (`internal/remote/backends.go`): 18 MB, 253 packages instead of 1,218,
  and about half the resident memory. `make build-all` (build tag
  `allbackends`) restores the full set; a single backend is added with one
  import line. A remote of a type that is not linked is reported as a
  configuration error by `uploady validate` and when its inbox starts.

## Decision 2: depend on Syncthing's `notify`, adapt its watcher and aggregator

**Chosen:** depend on `github.com/syncthing/notify` (the notification engine
Syncthing itself uses, MIT) at the exact revision Syncthing v2.2.0 pins, and
carry adapted copies of three small Syncthing files (MPL-2.0) in
`internal/stwatch`: the watch loop, the platform event masks and the event
aggregator, about 800 lines, together with their upstream tests.

**Rejected:** importing `github.com/syncthing/syncthing/lib/fs` and
`lib/watchaggregator` as packages.

The rejection is based on what was measured, not on preference:

1. **Syncthing v2 cannot be imported at a release version.** Its module path
   has no `/v2` suffix, so `go get github.com/syncthing/syncthing@v2.2.0`
   fails, and Go resolves the import to v1.30.0, the last v1 tag. Using
   current code would mean pinning untagged pseudo-versions of a module that
   is not maintained as a library.
2. **`lib/fs` pulls in the synchronisation protocol.** It imports
   `lib/protocol`, and with it protobuf, protovalidate, cel-go and ANTLR: 142
   third-party packages. A program that only calls `Watch` is 13.8 MB;
   the same program on `notify` alone is 2.8 MB.
3. **`lib/watchaggregator` cannot be called without Syncthing's
   configuration system.** `Aggregate` takes a `config.FolderConfiguration`,
   a `config.Wrapper` and an `events.Logger`; `lib/config` in turn imports
   the upgrade, TLS, dialer and signature packages. The aggregation
   algorithm itself needs two durations.

So "reuse the package" would inherit exactly the complexity the brief asks
to avoid, pinned to a stale or untagged version. Adapting the files keeps
the algorithm and its tests byte-for-byte where it matters, makes every
change visible in the file header, and leaves the heavy lifting (FSEvents,
inotify, kqueue, recursive watches) in the unmodified `notify` dependency.

This is not a fork to maintain: the adapted code is small, stable upstream
for years, and has no reason to track Syncthing's releases. Should upstream
fix a bug there, the diff applies almost directly.

What was taken as a *pattern* rather than as code: the watcher supervision
of `lib/model` (restart with backoff, rescan when watching resumes, jittered
periodic rescans), the "." event meaning "events were lost, scan
everything", and the scanner's rule that a file whose stat changes while it
is being hashed is not accepted.

## Decision 3: the inbox is the queue; the journal records intent

There is no persistent queue. The files that are in the inbox *are* the
work to do, and a scan finds them after any kind of restart. What is
persisted (in a bbolt database, a dependency rclone already has) is a
write-ahead journal with one record per transfer in progress:

- written and synced **before** an upload starts (state `transferring`),
- written and synced **before** the source is touched (state `committing`,
  which doubles as the durable statement that delivery was verified),
- moved to a bounded history when the transfer is complete.

Recovery therefore never has to trust in-memory state, and never trusts the
journal alone either: the journal says what *may* have happened, the source
file and the destination say what *did*. Every step of the lifecycle is
idempotent, so recovering from an interruption is simply running the
lifecycle again.

SQLite (which Syncthing v2 uses) was considered and rejected as a much
larger dependency for a store that holds a handful of small records.

## Decision 4: uploady, not rclone's local backend, reads the source

rclone's `operations.Copy` is used for the upload, but the source object it
copies from is uploady's own (`remote.Source`, under 300 lines) rather than
an object of rclone's local backend. This is the main piece of code that is
independently implemented where an upstream equivalent exists, and the
reason is the integrity requirement:

- Every open goes through an `os.Root` of the inbox and refuses symbolic
  links, so rclone cannot be made to read a file outside the inbox.
- Every open, and every read, is checked against the fingerprint (device,
  inode, size, modification time, inode change time) of the version that
  was hashed. rclone's local backend checks size and modification time
  only.
- The hashes rclone compares after the transfer are the ones uploady
  computed from that version, not hashes computed from a later read.

It still does what rclone expects of a source: ranged and seeked opens, so
multi-threaded uploads of large files work.

## Decision 5: verify independently of the upload

rclone already compares size and checksum after a transfer, and uploady
leaves that enabled. It is not sufficient as the basis for deleting a
source, for one specific reason: rclone treats a checksum that either side
cannot provide as a match. uploady's verification (`remote.Compare`)
looks the object up afresh instead of using the handle the upload returned,
requires a reported checksum to match, and downloads and compares the
object when there is none. `verify = "download"` forces the comparison of
content; `verify = "size"` exists for destinations where neither is
affordable and has to be chosen explicitly.

## Decision 6: delete by quarantine, not by path

Deleting a path after checking it has a window in which the path can come to
name a different file. uploady instead renames the source into a private
directory inside the inbox (`.uploady/commit`), which atomically takes
whatever the path names; then establishes that what it took is the delivered
version; and only then unlinks it. Anything else is moved back without
replacing what may have appeared in the meantime, or, if that is impossible,
kept aside in `.uploady/rescued`.

The quarantine is inside the inbox because a rename is only atomic within a
filesystem. A source on a nested mount is quarantined in its own directory
under a reserved name instead.

## Decision 7: one writer per destination name

Checking that a name is free and then uploading to it is not atomic, and
rclone has no create-if-absent primitive. Within the process this is closed
by locking the destination name (case-folded and normalised) from the moment
it is examined until what was written there has been verified. Against
*other* writers to the same destination it cannot be closed; see the
limitations in [REVIEW.md](REVIEW.md).

## Decision 8: readiness is stability, with atomic rename as the reliable path

There is no portable way to ask whether another process still has a file
open for writing. uploady treats a file as ready when its fingerprint has not
changed for `stable_for`. That is a heuristic and is documented as one; the
reliable protocol is atomic submission (write under an excluded temporary
name, rename when complete), which the default exclusions support.

## Decision 9: a local, unauthenticated status API

The status API is plain HTTP and JSON so that a dashboard can use it without
a client library. It listens on a unix socket with mode 0600 and, optionally,
on a loopback TCP address; any other address is rejected by configuration
validation. Requests that change something need a custom header, and the TCP
listener checks the `Host` header, which together defeat cross-site requests
and DNS rebinding from a browser.

## Decision 10: the configuration file stays the source of truth

Pairs and settings can be changed through the API while the service runs.
The service does not keep a second store for that: it edits the text of its
configuration file in place (`internal/tomledit`), so that comments and
hand-written parts survive, validates the edited text by parsing it with
the real parser before writing it, and applies the difference to the
running engine (`internal/manage`). A file that cannot be edited that way
is left alone and the request fails, rather than being rewritten.

## Decision 11: the Mac app is a client and nothing else

The app holds no state that matters and has no logic of its own about
transfers: every screen is a view of the API and every button a call to
it. It talks to the service over the unix socket (HTTP/1.0, so that a
response is simply the stream up to its end). The service runs as a
launchd agent outside the app bundle, so that it keeps running when the
app is closed and keeps its privacy permissions when the app moves.

## Consequences

- One lifecycle that can be reasoned about, in about 6,000 lines of uploady's
  own code around two large, proven dependencies.
- A large binary and a moderate resident size, both dominated by rclone's
  backends.
- rclone upgrades are a deliberate rebuild-and-test step.
- Windows is not supported: the confinement and atomic-rename code is
  written for POSIX systems.
