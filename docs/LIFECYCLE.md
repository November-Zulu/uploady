# Transfer lifecycle and recovery guarantees

This document defines what happens to a file from the moment it appears in
an inbox until its source is removed, what is persisted at which point, and
what happens when the process is interrupted at each of those points.

## Principle

Deleting the source is the commit of a transaction. It happens only after
three things were established, each independently of the step before it:

1. **Delivery** — an object with exactly the content of the source exists at
   the destination, as established by looking it up afresh and comparing a
   checksum (or the content itself).
2. **Stability** — the source is still the very file, in the very version,
   whose content was delivered.
3. **Recoverability** — what is about to be done is recorded durably, so
   that an interruption at any instruction leaves a state from which the
   truth can be re-established.

Every step is idempotent. Recovery is not a separate mechanism with its own
logic for each case; with one exception (a source caught in the quarantine,
see below) it consists of running the lifecycle again from the top and
letting it find out what is already done.

## Which files are candidates

A path in an inbox is a candidate if it is a **regular file**, is not
excluded, has a name that is valid UTF-8, and is reached without passing
through a symbolic link. Symbolic links, sockets, pipes and devices are
never transferred and never followed; they are counted (`skipped_special`).
Entries that cannot be read or named are counted and listed
(`scan_problems`) and make the service report as degraded. `.uploady/` and
names starting with `.uploady-commit-` belong to uploady and are never
candidates.

Empty directories are not transferred. Directories are created at the
destination as needed for the files in them.

## Life of a file in the inbox

In memory, every candidate is in one of four phases. This state is
disposable: it is rebuilt by a scan after any restart.

```
                 fingerprint changed (at any time before "active")
          ┌──────────────────────────────────────────────────────────┐
          ▼                                                          │
     ┌──────────┐  unchanged for   ┌────────┐  transfer slot  ┌────────┐
 ───▶│ settling │─────────────────▶│ queued │────────────────▶│ active │
     └──────────┘   stable_for     └────────┘  + destination  └────────┘
          ▲                             ▲         reachable        │
          │ source changed              │                          │
          │ during the transfer         │ retry time reached,      ├──▶ delivered: source removed, entry dropped
          ├─────────────────────────────┼────────────────────◀─────┤
          │                             │ or destination back      ├──▶ source gone: entry dropped
          │                        ┌─────────┐                     │
          └────────────────────────│ backoff │◀────────────────────┘ attempt failed
             (if it changed)       └─────────┘
```

- **settling** — seen; waiting until its *fingerprint* (device, inode, size,
  modification time, inode change time) has been the same for `stable_for`.
  Any change starts the wait again.
- **queued** — ready; waiting for one of the inbox's `transfers` slots, one
  of the service's `max_transfers` slots, and a reachable destination.
- **active** — a worker is running the lifecycle below.
- **backoff** — the last attempt failed. Either waiting for the retry time
  (exponential from `retry_min` to `retry_max`, ±20 % jitter; `retry_max`
  straight away for a *held* file), or waiting for the destination to
  become reachable again, which does not count as a failed attempt.

## The transfer lifecycle

For one version of one file, identified by its fingerprint *F*:

| # | Step | What can go wrong, and what then |
|---|------|----------------------------------|
| 1 | **Hash.** Open the file through the inbox root, refusing symbolic links. Require its fingerprint to be *F* before and after reading it. Compute SHA-256 and every checksum type the destination supports, in one pass. | Fingerprint differs → *changed*: back to settling. File gone → dropped. |
| 2 | **Lock the destination name** (case-folded, Unicode-normalised) for this process. For a local destination, require its directory to be the one that was probed (an unmounted volume is caught here). | Unavailable → the destination is probed and, if unreachable, the inbox pauses. |
| 3 | **Examine the name.** Free → upload there. Occupied by an object with *identical* content (compared by checksum, or by downloading it; never by size alone) → delivery is already satisfied, skip to 7. Occupied by anything else → never overwritten: with `on_conflict = "rename"` continue with the name `stem.conflict-<first 12 hex digits of SHA-256>.ext`, examined the same way; with `"hold"` the file is *held*. | A file where a directory is needed → *held*. Destination error → retry, after probing the destination. |
| 4 | **Record intent.** Journal record in state `transferring` (fingerprint, SHA-256, destination name), synced to disk. | Journal error → retry. |
| 5 | **Upload** with rclone's `operations.Copy` from a source object that can only yield version *F* and fails the transfer if the file changes while it is read. rclone uploads under a temporary name where the backend needs it, retries, and runs its own size and checksum check. | Source changed → *changed*, nothing is left at the destination. Other failure → retry with backoff. |
| 6 | **Verify delivery.** Look the object up afresh. `strict`: a checksum reported by the destination must equal the source's; if the destination reports none for this object, download it and compare SHA-256. `download`: always download and compare. `sample`: size, modification time, and the content of the start, the end and a few random blocks (all of a file up to 4 MiB). `size`: size and modification time only. | Mismatch → *integrity failure*: the object is removed if it carries the modification time of this upload (evidence that it is the object this transfer created), the source stays, retry. |
| 7 | **Make delivery durable.** For a local destination: sync the file and its directory to stable storage, and require the directory to still be the one probed. Release the name lock. | Failure → retry. |
| 8 | **Recheck the source in place.** Its fingerprint must still be *F*. | Differs → *changed*. The delivered version stays at the destination; the new version will be delivered as well (as a conflict copy). Gone → done: somebody else removed a delivered file. |
| 9 | **Record the commit.** Journal record in state `committing` with the quarantine path, synced to disk. This record is the durable statement that delivery of exactly this version was verified. | Journal error → retry; the source is untouched. |
| 10 | **Quarantine.** Look at the source one last time (fingerprint *F*, including the inode change time), then rename it to `.uploady/commit/<id>`. The rename atomically takes whatever the path names at that instant out of the reach of anything that addresses it by path. | Changed → *changed*, nothing was moved. Rename fails (permissions, read-only filesystem) → the record goes to state `verified`, retry: "delivered, deletion failed". |
| 11 | **Check what was quarantined.** It must be a regular file with the device, inode, size and modification time of *F*; with `source_recheck = "rehash"` it is read again and its SHA-256 must equal the recorded one. | Anything else (a new file, a directory, a link that appeared in the last instant) is **put back** without replacing what may have appeared at the path meanwhile; if the path is taken, it is kept in `.uploady/rescued/` and reported. |
| 12 | **Remove** the quarantined file. Move the journal record to the history (`done`). Remove directories this emptied, up to the inbox root. | Unlink fails → retried by recovery with the next scan. |

Steps 4 to 6 are skipped when step 3 found the content already delivered.

### Why the source is renamed before it is removed

Between any check of a path and an `unlink` of that path, the path can come
to name another file: a writer replaces `report.pdf` by renaming a new
version over it. Unlinking by path would then delete a file that was never
delivered. The rename in step 10 cannot be raced that way: whatever it took
is examined afterwards (step 11) through a name nobody else knows, and is
removed only if it is the delivered version.

## What is persisted

The journal (`<state_dir>/journal.db`, bbolt, synced on every write) holds
one record per file that has unfinished business:

| State | Written | Meaning for recovery |
|---|---|---|
| `transferring` | before the upload (step 4) | An upload may not have started, be partial, or be complete but unverified. |
| `committing` | before the source is touched (step 9) | Delivery of the recorded version **was verified**. The source may be in place or in the quarantine. |
| `verified` | when the commit could not proceed (step 10 failed) | Delivery was verified; the source could not be removed. |
| `failed` | after a failed attempt | Informational: error, class, attempt count. |
| `done` | step 12; moved to the history | — |

Completed transfers are kept in a bounded history (`history_limit`) and
counted in lifetime totals.

## Interruption at every point

The process can die at any instruction: crash, `SIGKILL`, power loss. The
table lists the named points at which the test suite terminates it
(`internal/failpoint`), the state that is left, and what the next start
does. In every row the invariant holds: **the content exists in the inbox,
or intact at the destination, or both.**

| Killed… | Left behind | Next start |
|---|---|---|
| after hashing (`after-hash`) | Nothing. | Scan finds the file; normal lifecycle. |
| after the intent record (`after-intent`) | Record `transferring`. Nothing at the destination. | Lifecycle from the top. |
| during the upload (`mid-upload`) | Record `transferring`. Possibly a partial object under rclone's temporary name; never under the final name. | Lifecycle from the top; rclone derives the same temporary name and overwrites it. |
| after the upload (`after-upload`) | Record `transferring`. Complete, unverified object at the destination. | Step 3 finds the content already there, verifies it, no second upload; commit. |
| after verification (`after-verify`) | As above. | As above. |
| after the commit record (`after-committing-record`, `before-quarantine`) | Record `committing`. Source in place. | Nothing is in the quarantine, so the source decides: lifecycle from the top, step 3 finds the content delivered. |
| after the rename (`after-quarantine`, `before-unlink`) | Record `committing`. Source in the quarantine. | **Recovery, before any scan:** the quarantined file is compared with the record (step 11). Delivered version → removed, record completed. Anything else → put back. |
| after the unlink (`after-unlink`) | Record `committing`. No source anywhere. | Neither the source nor a quarantined file exists and delivery was verified: the record is completed. |
| after completion (`after-complete`) | Nothing but possibly an empty directory. | — |

A file in `.uploady/commit/` for which the journal has no `committing` record
(the journal was deleted or replaced) is an *orphan*: it is never deleted
and never guessed at, it is reported (`quarantine_orphans`, health
degraded), and needs an operator.

Recovery of the quarantine runs at startup and again with every full scan,
so a commit that failed half way for another reason than a crash (an I/O
error, say) is finished the same way.

## Failure classes

| Class | Examples | Behaviour |
|---|---|---|
| `source` | cannot read the file (permissions, I/O error) | Retry with backoff. The file stays. |
| `destination` | upload failed, lookup failed, timeout | The destination is probed. Unreachable → the whole inbox pauses and resumes by itself; the file is not charged with a failed attempt. Reachable → this file retries with backoff. |
| `offline` | (the above, with the destination unreachable) | Waits for the destination. |
| `integrity` | the delivered object does not match | Logged as an error, counted (`integrity_failures`), the bad object removed, retry. |
| `conflict` | different file at the destination with `on_conflict = "hold"`; a file where a directory is needed | *Held*: retried every `retry_max`, reported, health degraded until resolved. |
| `commit` | the source cannot be renamed or removed | Retry; the journal shows `verified`. No re-upload when it later succeeds. |
| `journal` | the journal cannot be written | Retry. Nothing proceeds without its record. |

## Shutdown

On `SIGTERM` or `SIGINT` no new transfer starts; transfers in flight get
`shutdown_grace` to complete and are then aborted. An aborted transfer is in
one of the states of the table above. A second signal exits immediately,
which is equally safe.

## What is not guaranteed

These are the limits of the guarantees above. None of them is a way to lose
data silently in normal operation; each is a condition under which
something other than the ideal happens.

1. **Readiness is a heuristic.** A writer that pauses for longer than
   `stable_for` in the middle of a file looks finished. Its file is then
   delivered as it is, verified, and removed, while the writer still holds
   it open; what it writes afterwards is lost with the unlinked file. Use
   atomic submission (write to an excluded temporary name, then rename)
   wherever you control the writer, and a generous `stable_for` where you do
   not.
2. **Other writers to the destination.** "Never overwrite" is enforced by
   examining a name and then uploading to it. rclone offers no atomic
   create-if-absent, so something *else* that writes the same name at the
   destination in between can be overwritten, or can overwrite. Within
   uploady the name is locked, including across inboxes that share a
   destination.
3. **A local destination that is the mount point itself.** uploady refuses to
   deliver into a local destination directory that does not exist or was
   replaced, which covers a destination *inside* an unmounted volume. If the
   destination *is* the mount point, the empty directory underneath is
   indistinguishable from an empty volume. `uploady validate` warns about
   this.
4. **The weaker verification modes verify less.** `sample` and `size` exist
   for destinations without checksums, such as SMB servers, where `strict`
   means reading every file back in full. `sample` finds a missing,
   truncated, empty, shifted or garbled object, and any damage to a small
   file; it does not find damage confined to the unsampled part of a large
   file. `size` finds only a missing or truncated one. With either, a
   source can be deleted although its copy is not identical. The owner
   chose `sample` as the default for SMB pairs created in the Mac app.
5. **Trust in the destination's checksum.** In `strict` mode a checksum
   reported by the backend is believed. For some backends and upload paths
   that checksum is metadata supplied by the uploader rather than computed
   by the service (S3 multipart uploads, for example). `verify = "download"`
   compares the content itself, at the cost of downloading every file.
6. **Filesystems without atomic no-replace rename and without hard links**
   (FAT, exFAT): putting a quarantined file back falls back to
   check-then-rename, with a window of microseconds in which a file that
   appears at the path could be replaced.
7. **Durability depends on the storage honouring sync requests.** The
   journal, and deliveries to local destinations, are synced before the
   source is removed. Remote backends are trusted to have stored what they
   acknowledged.
8. **Leftovers.** After a crash during an upload, a `*.partial` object can
   remain at destinations that use temporary names if the source changed
   before the retry. A file that keeps changing after each delivery leaves
   one conflict copy per delivered version.
9. **Only content and modification time are transferred.** Permissions,
   ownership, extended attributes and empty directories are not.
