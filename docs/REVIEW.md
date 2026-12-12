# Review: reliability, security, performance, licensing

A record of what was reviewed before delivery, what was found and changed,
and what remains as a known limitation.

## Reliability

### Independent review of the data-integrity core

After the implementation and its tests were complete, the code that decides
whether a source may be deleted (`internal/engine/transfer.go`, `inbox.go`,
`internal/remote`, `internal/safefs`, `internal/journal`) was reviewed by a
second reviewer who was given the code and the invariants, not the author's
reasoning. Three findings were reproduced with tests, three traced end to
end, five judged plausible. All were addressed; each has a regression test
in `internal/engine/review_test.go` unless noted.

| # | Finding | Resolution |
|---|---|---|
| 1 | **Check-then-upload race on the destination name.** Two transfers mapping to the same name (two inboxes sharing a destination; names differing only in case or normalisation) could both find it free. One upload overwrote the other, and the loser's "corrupt object" cleanup deleted the winner's object. Both sources ended up deleted with one content lost. | Destination names are locked, case-folded and normalised, from examination until verification (`Engine.names`). The cleanup after a failed verification only removes an object that carries the modification time of this upload (`Dest.RemoveIfOurs`). `TestSameDestinationNameFromTwoInboxes`. |
| 2 | **`verify = "size"` accepted any same-size object as "already delivered"**, so the source was removed without an upload. | Whether an existing object is the same file is always decided by checksum or content, in every mode. An object of unknown size is never accepted on size. `TestSizeModeDoesNotTrustAnExistingObject`. |
| 3 | **Deliveries to local paths were not synced** before the source was removed; a power failure could lose both. | The delivered file and its directory are synced for local destinations (`Dest.Durable`). |
| 4 | **A local destination unmounted while running was silently recreated** on the disk underneath. | The identity of the destination directory is recorded when it is probed and checked before every upload and before every commit (`Dest.CheckAvailable`). `TestLocalDestinationUnmounted`. The mount-point-as-destination case remains a limitation and gets a warning from `uploady validate`. |
| 5 | **The fallback for sources on a nested mount unlinked by path** after checking. | Removed. Such a source is quarantined in its own directory instead, so the same rename-then-check protocol applies. Putting a file back uses an atomic no-replace rename (`renameat2` / `renamex_np`), then a hard link, and only then check-and-rename. |
| 6 | **A directory or link appearing at the path in the last instant was quarantined and never put back.** | Anything quarantined that is not a regular file is put back, directories included. `TestDirectorySwappedInAtCommit`. |
| 7 | **Recovery trusted a failed directory listing**, and could have declared transfers complete whose files were still quarantined. | Whether a quarantined file exists is decided per record and only on a definite "does not exist". |
| 8 | **A second rescue for the same path was treated as done** although nothing had been moved. | Rescued files get unique names; a name clash is never success. `TestRescueTwiceKeepsBoth`. |
| 9 | **A transfer could overwrite the journal record of an interrupted commit** if recovery was busy with it at that moment. | The transfer waits and retries instead (`errRecoveryBusy`). |
| 10 | **Lost wake-up** when the destination came back between probing and bookkeeping; a file could wait while online. | The decision is made under the lock. |
| — | Fingerprint mode did not look at the inode change time immediately before the rename. | It does now. `TestChangedJustBeforeQuarantine`. |
| — | Unreadable directories and non-UTF-8 names were skipped with a debug message only. | Counted, listed in the status and reflected in health. `TestUnreadableEntriesAreReported`. |
| — | A symbolic link at a local destination was replaced by the upload. | Treated as a collision. `TestSymlinkAtLocalDestinationIsNotReplaced`. |
| — | A failure could be recorded after recovery had completed the same record, double-counting it. | Records are only annotated if still current (`Journal.PutIfExists`). |

The review found no deadlock, goroutine leak, shutdown hang, escape from the
inbox root, or misuse of the journal.

### Found by testing

- rclone installs a signal handler that exits the process on the first
  transfer; graceful shutdown never ran. Disabled at initialisation.
- Relative paths in the configuration were resolved against the working
  directory. They are rejected now.
- One rclone option name accepted by the configuration did not exist and one
  could not be set from a string; the options are now tested one by one
  against the rclone version in use.
- Journal syncs dominated the cost of small files; concurrent writers now
  share a sync (2.5× faster on the 1,500-file test).

### Remaining risks

The limits of the guarantees are listed at the end of
[LIFECYCLE.md](LIFECYCLE.md). In order of practical importance:

1. **Readiness is a heuristic** unless files are submitted by atomic rename.
2. **Not exercised against real cloud backends**; see
   [TESTING.md](TESTING.md). uploady is built and tested for macOS only.
3. **Other systems writing the same names at the destination** are outside
   what uploady can make atomic.
4. **A backend's reported checksum is believed** in `strict` mode.
5. rclone's Go API has no stability promise; upgrades need the test suite.

## Since the first review

The service grew a management API, a Mac app and SMB-specific verification
after the review above. What that changed about its risks:

- **The API can now change things**: add a pair (which makes the service
  upload and then delete the files of a folder), save connections with
  passwords, change settings. All of that is accepted on the unix socket
  only, which belongs to the user; the loopback listener refuses every
  request but `GET`. Anybody who can open the socket can do everything.
- **Verification for SMB is weaker by decision.** SMB has no checksums, so
  `strict` reads every upload back. The owner chose not to; pairs to SMB
  servers created in the app use `sample`. Its limits are stated in
  LIFECYCLE.md and tested (`TestSampleVerification`).
- **Passwords of connections** are encrypted at rest when `keychain = true`
  (the Mac app's default): the connections file with XSalsa20-Poly1305
  under a 256-bit key kept in the login keychain. This protects copies of
  the file and other accounts, not against a program running as the user,
  because the key is stored through the `security` tool and not bound to a
  code signature. A lost key is reported and never replaced silently; the
  file is left as it is. Tested with the real service process, including a
  missing and a wrong key, and from the app with the real keychain under
  launchd. Without `keychain` the passwords are in rclone's obscured,
  reversible form.
- **The configuration file is edited by the service.** Edits are made to
  its text in place, validated by parsing before they are written, written
  atomically, and the previous version is kept as `config.toml.bak`.
- **This later code has not had an independent review**, unlike the
  transfer core.

## Security

| Area | Position |
|---|---|
| Credentials | None in uploady's configuration; rclone's configuration file is used as is. `validate` warns if it is readable by others. Never prompts; encrypted configurations via environment or `password_command`. |
| Secrets in logs and API | Destinations are displayed with inline parameters removed. All log attributes, rclone's log lines and error texts in the API pass a scrubber for credential-like key=value pairs, URL user-info and bearer tokens. Debug logging of rclone is more verbose and should be treated as sensitive. |
| Status API | Unix socket, mode 0600, in a 0700 state directory. Optional TCP listener accepts loopback addresses only (enforced by configuration validation). No authentication; state-changing requests require a custom header and the TCP listener validates `Host`, which blocks cross-site requests and DNS rebinding from browsers. The TCP listener serves the status only (`health`, `status`, `history`, `events`); everything that changes, describes or uses the folders and servers is on the unix socket alone. |
| Path traversal | All inbox access goes through an `os.Root`. Symbolic links are never followed, for files or directories, also where the operating system would allow it within the root. Relative paths are validated. The file opened is verified to be the file that was inspected. |
| What can leave the machine | Only regular files reached without symbolic links below a configured source. A symbolic link dropped into an inbox uploads nothing. |
| Destination safety | Nothing is overwritten; the only deletion at a destination is of an object this transfer has just created and that failed verification. |
| rclone options | An allow-list. Options that disable checks, change what is transferred or make rclone interactive cannot be set. |
| Privileges | Runs as an ordinary user, as a launchd agent in the user's session. The configuration, the connections file, the state directory and the log are readable by the user only. |
| Trust boundary | Whoever can write to an inbox can have files uploaded to its destination and can interfere with `.uploady/` inside it. Inboxes should be writable only by those entitled to submit. |

Not done: no authentication on the status API (local only by design), no
supply-chain review of the packages rclone brings in (about 250 in the
default build, about 1,200 with all backends).

## Performance

Measurements are in [OPERATIONS.md](OPERATIONS.md#performance-notes).
Summary: no CPU use when idle (the service blocks on filesystem events and
timers; there is no polling loop), about 34 MiB resident and an 18 MB binary
in the default build with the local and SMB backends.
The default settings favour integrity over speed: each file is read three
times and three journal syncs are paid per file (shared between concurrent
transfers). `source_recheck = "fingerprint"` removes one read; nothing
removes the syncs.

## Licensing

See [LICENSING.md](LICENSING.md). In short: the files adapted from Syncthing
remain under the MPL-2.0 with their notices and a description of the changes
in every file; rclone, notify, bbolt and the TOML library are MIT and their
licence texts are included; uploady's own code is under the MPL-2.0 as
well. The app carries the licence and notice files of every linked module,
collected from the build by `scripts/licenses.sh`; one of them,
`github.com/cloudsoda/sddl`, is under the LGPL-3.0.
