# Testing

```sh
make test-short     # everything but the slow tests, about a minute
make test           # including large-file, high-volume and random-kill tests
make test-race      # with the race detector
```

The suite has about 100 test functions. Three properties of how it is built
matter more than the number:

- **The production path is tested, not a model of it.** Engine tests run the
  real engine against temporary directories, with rclone's local backend as
  the destination and rclone's real upload code in between. Faults are
  injected by wrapping that backend (`internal/testutil.FaultFs`), not by
  replacing it.
- **Crashes are real.** `internal/app/crash_test.go` starts the service as a
  separate process and terminates it, at named points in the lifecycle and
  at random moments with `SIGKILL`, then checks the files on disk.
- **Upstream tests run against adapted code.** The Syncthing test scenarios
  for the aggregator and the watcher are ported with the code they test.

## Later additions

| Area | Tests |
|---|---|
| Verification without reading everything back | `TestSampleVerification`, `TestHashSourceSamples`, `TestSampleModeEndToEnd` |
| Pairs added, changed, paused, removed while running | `TestAddAndRemoveInboxWhileRunning`, `TestRemoveInboxWaitsForTransferInFlight`, `TestRemoveInboxCompletesInterruptedCommit`, `TestPauseAndResume`, `TestInboxStartsPaused`, `TestUpdateInbox`, `TestSetMaxTransfers` |
| Configuration edited in place, comments kept | `internal/tomledit` tests, `TestPairLifecycleThroughAPI`, `TestSettingsThroughAPI` |
| The API | `TestPairLifecycleThroughAPI`, `TestAddPairProblems`, `TestSettingsThroughAPI`, `TestEventStream`, `TestAttentionThroughAPI`, `TestRestoreStrandedThroughAPI`, `TestPermissionsThroughAPI`, `TestConnectionsThroughAPI`, `TestLoopbackListenerIsReadOnly`, `TestRestartThroughAPI` |
| SMB, against a real server (opt-in) | `TestSMBUploadVerifyBrowse`, `TestSMBConnections`, `TestSMBWorkflowThroughAPI` |
| Saved passwords encrypted at rest | `TestConnectionsAreEncryptedAtRest` (the real service process: an old file is encrypted on first start, a new connection is never on disk in the clear, restart, a missing key, a wrong key, the key restored), `TestInspectingDoesNotEncrypt`, `TestTidyInterruptedSave`, `internal/keystore` tests (the real Keychain with `UPLOADY_KEYCHAIN_TEST=1`), and from the app `testNewInstallEncryptsSavedPasswords` (the real Keychain, the service under launchd) |
| The connections file is never rewritten unencrypted | `TestUndecryptableFileIsNeverRewrittenInTheClear` (the file is damaged behind the running service; saving, changing and removing a connection are refused, the file is not touched, and work resumes when it is readable again), `TestServiceStartsWithoutAUsableKeyStore`, `TestKeychainCallsEnd`, `TestKeychainErrorsDoNotContainTheKey` |
| The first connection on a new installation | `TestFirstConnectionOnANewInstallation` (the real service process with no pairs and no connections file: the first request saves a connection; the file is created private, and encrypted when a key store is in use) |
| The loopback listener serves the status only | `TestLoopbackListenerIsReadOnly`, `TestLoopbackListenerRejectsForgedRequests` |
| Redaction | `TestString`, `TestRemote` (escaped quotes, passwords containing `@`, parameters without their closing colon, ordinary words left alone) |
| Connection fields that cannot be saved are refused | `TestSMBParamsThatCannotBeSaved` |
| The Mac app (`make app-test`) | models and formatting, the API client against a live service, the event stream, the SMB workflow, and installing, restarting, stopping and removing the service through launchd under a test label |

The SMB tests run when `UPLOADY_SMB_TEST_ENV` names a file with
`SMBTEST_USER`, `SMBTEST_PASSWORD` and `SMBTEST_SHARE=//server/share`. They
create folders called `uploady-test-…` in the share and remove them.

The screens of the Mac app are rendered with sample data by
`make snapshots`; the menu bar menu, notifications and the login item are
not covered by any test.

## Requirement to test

| Requirement | Tests |
|---|---|
| Large files | `TestLargeFile` (96 MiB), `TestMultiThreadUpload`, `TestSourceRanges` |
| Incomplete writes, readiness | `TestIncompleteWriteIsNotTransferred`, `TestAtomicRenameSubmission` |
| Network interruptions | `TestInterruptedUploadsAreRetried`, `TestRetryNow` |
| Unavailable destinations, offline queueing and resumption | `TestOfflineQueueAndResume`, `TestDestinationGoesOfflineMidTransfer`, `TestOfflineBetweenUploadAndVerification`, `TestLocalDestinationUnmounted`, `TestProbeLocalRequiresExistingDirectory` |
| Destination collisions | `TestCollisionIsNeverOverwritten`, `TestCollisionHold`, `TestCollisionWithDirectory`, `TestSymlinkAtLocalDestinationIsNotReplaced`, `TestSameDestinationNameFromTwoInboxes`, `TestSizeModeDoesNotTrustAnExistingObject` |
| Duplicate submissions | `TestDuplicateSubmission` |
| Files modified or replaced during transfer | `TestModifiedDuringUpload`, `TestReplacedDuringUpload`, `TestDeletedDuringUpload`, `TestModifiedAfterVerification`, `TestChangedJustBeforeQuarantine`, `TestReplacedAtCommit`, `TestDirectorySwappedInAtCommit`, `TestRescueWhenRestoreIsBlocked`, `TestRescueTwiceKeepsBoth`, `TestSourceChangedDuringUpload`, `TestHashFileDetectsChange` |
| Concurrent transfers | `TestConcurrencyLimits`, `TestConcurrentWriters` (journal) |
| High-volume filesystem events | `TestHighVolume` (1,500 files), `TestAggregate`, `TestWatchOverflow` |
| Missed events | `TestPeriodicReconciliationWithoutWatcher`, `TestManualReconcile`, `TestWatchOverflow` |
| Watcher failures and recovery | `TestSourceDirectoryReplaced`, `TestWatchStopsWithContext`; the fallback to scans when a watcher cannot start is covered by the polling tests |
| Process termination during every stage | `TestCrashAtEveryStage` (11 lifecycle points × first and later file × both recheck modes), `TestCrashTwice`, `TestRandomKills` (400 files, repeated `SIGKILL`) |
| Integrity verification failures | `TestIntegrityFailureIsDetected`, `TestVerifyDetectsCorruption`, `TestSizeOnlyVerificationMissesCorruption` |
| Delivery succeeded, local deletion failed | `TestDeletionFailureAfterDelivery`, `TestCommitInterruptedInQuarantine`, `TestQuarantineOrphanIsLeftAlone` |
| Symlink traversal, unsafe paths | `TestSymlinksAreNotFollowed`, `TestSourceRefusesSymlink`, `TestOpenRegularRefusesEverythingButPlainFiles`, `TestWalkDoesNotFollowSymlinks`, `TestRenameRefusesSymlinkedParents`, `TestValidRel` |
| Exclusions | `TestExclusions` |
| Graceful shutdown and restart | `TestGracefulShutdownFinishesTransfer`, `TestShutdownAbortsAfterGracePeriod`, `TestSignalsAndStatusAPI` (real `SIGTERM` during a bandwidth-limited upload) |
| Status API, secrets | `TestStatusOverUnixSocket`, `TestMutatingRequests`, `TestLoopbackListenerRejectsForgedRequests`, `TestString`/`TestRemote` (redaction) |
| Configuration, CLI | `internal/config` tests, `TestExampleConfigIsValid`, `cmd/uploady` tests (`validate`, `dry-run` changes nothing) |
| rclone compatibility | `TestAllowedRcloneOptionsExist`, `TestAllowedRcloneOptionsCanBeSet`, `TestInitKeepsChecksEnabled` |

## The crash tests in detail

`TestCrashAtEveryStage` writes four files, starts the service with a
failpoint that calls `os.Exit` when the lifecycle passes it (no deferred
function runs, the journal is not closed), and then asserts:

1. *Nothing lost:* every file is intact in the inbox (at its path or in the
   quarantine) or intact at the destination; and no object under a final
   name at the destination is corrupt.
2. After a restart without failpoint, *everything is delivered exactly
   once:* the destination holds exactly the submitted files (no duplicates,
   no conflict copies, no partial uploads), the inbox is empty, the journal
   has no unfinished record and counts each file once.

`TestRandomKills` does the same with 400 files and four parallel transfers,
killing the process after a random 150–1050 ms, over and over, until a run
gets to finish.

A process that is killed loses what it had in memory. It does not lose what
the kernel had already accepted, so these tests do not cover power loss as
such; that rests on the journal and local deliveries being synced before
the source is removed, which is by construction rather than by test.

## What is not tested

- **SMB is covered by one opt-in test.** `TestSMBUploadVerifyBrowse` lists
  shares, uploads, verifies and reads back against a real server. It runs
  only when `UPLOADY_SMB_TEST_ENV` names a credentials file, and passed
  against the server it was developed with. The engine-level tests (crashes,
  collisions, offline handling) have not been run against SMB.
- **Other storage backends.** All other tests use rclone's local backend. Behaviour
  that differs by backend (checksum availability, eventual consistency,
  rate limiting, multipart uploads) is handled by design and by rclone, not
  demonstrated here. A test run against the backends you use, with
  `verify = "download"` at first, is worthwhile.
- **Filesystems without hard links or atomic no-replace rename**, nested
  mounts inside an inbox, and network filesystems as inbox.
