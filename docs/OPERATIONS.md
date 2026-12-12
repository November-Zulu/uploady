# Operating uploady

## Installation

Requirements

- macOS on Apple Silicon or Intel.
- Go 1.26 or newer to build. On macOS also a C compiler (the Xcode command
  line tools): the native FSEvents watcher needs cgo. A macOS binary built
  without cgo works, but only finds files by periodic scans.
- Destinations are local directories and SMB servers. A connection to an SMB
  server is an rclone remote, configured with `rclone config`. Other storage
  types need a build with their backend (`make build-all` for all of them).
  The rclone program is not
  needed at run time.

```sh
make build                  # ./bin/uploady
./scripts/install.sh        # per-user install, nothing needs root
```

`install.sh` copies the binary to `~/.local/bin`, puts the example
configuration at `~/.config/uploady/config.toml` if there is none, and
installs the launchd agent. It does not start the service unless called with
`--enable`, because the configuration has to be edited first.
`scripts/uninstall.sh` removes the service and the binary and leaves
configuration and state alone.

## First run

```sh
$EDITOR ~/.config/uploady/config.toml
uploady validate --probe     # config, directories, remotes; --probe contacts them
uploady dry-run              # per file: upload, already present, or conflict copy
uploady run --once           # deliver what is there now, then exit
```

`dry-run` hashes the files and looks at the destinations but uploads,
deletes and records nothing. `run --once` exits with status 3 if files
remain that could not be delivered.

## Configuration

The file is TOML; [examples/config.toml](../examples/config.toml) describes
every key with its default. Unknown keys are errors, and all problems of a
file are reported at once.

Where it is looked for: `--config`, then `$UPLOADY_CONFIG`, then
`~/.config/uploady/config.toml`, then `/etc/uploady/config.toml`.

| Section | Purpose |
|---|---|
| `[service]` | state directory, logging, `max_transfers`, status API, `shutdown_grace` |
| `[rclone]` | rclone configuration file, `bwlimit`, selected rclone options |
| `[defaults]` | settings inherited by every inbox |
| `[[inbox]]` | `name`, `source`, `destination`, and overrides of the defaults |

Things worth deciding deliberately:

- **`stable_for`** — how long a file must be unchanged before it is taken.
  Make it longer than the longest pause your slowest writer makes. With
  atomic submission (write to `x.tmp`, rename to `x`) it can be `"1s"`.
- **`verify`** — `strict` (default) trusts checksums reported by the
  destination and downloads to compare when there are none, which for SMB
  servers means every file. `download` always compares content. `sample`
  compares size, modification time and a spot check of the content; `size`
  only size and modification time. See the limits in
  [LIFECYCLE.md](LIFECYCLE.md).
- **`source_recheck`** — `rehash` (default) reads the source once more
  before removing it; `fingerprint` relies on device, inode, size,
  modification time and inode change time and saves that read.
- **`on_conflict`** — `rename` (default) or `hold`. There is no overwrite.
- **Local destinations** — use a directory *inside* the mounted volume, not
  the mount point. The destination directory must exist; uploady does not
  create it, so that an unmounted volume counts as offline.
- **Two inboxes with the same destination** are allowed; files of the same
  name are kept apart by the collision handling.

Paths must be absolute or start with `~/`.

### Credentials

uploady's configuration contains no credentials: destinations refer to
rclone remotes by name, and the secrets stay in rclone's configuration file.
Keep that file private (`chmod 600`); `uploady validate` warns if it is not.

- With **`keychain = true`** under `[rclone]` (macOS; the Mac app sets it
  for new installations) the connections file named by `config` is
  encrypted and uploady keeps its key in your default keychain (the login
  keychain, unless you made another one the default), as the generic
  password "Uploady" whose account is the path of the file. See
  [Encrypted connections](#encrypted-connections) below. Use a file of its
  own for this, not the one your `rclone` command uses: rclone would then
  ask for a password it does not have.
- Any other **encrypted rclone configuration** is unlocked from the environment
  variable `RCLONE_CONFIG_PASS`, or by a command set as
  `password_command` under `[rclone.options]` (for example
  `security find-generic-password -s rclone-config -w` on macOS, or
  `pass show rclone/config`). uploady never prompts.
- rclone must be able to **write** its configuration file: backends with
  OAuth refresh their tokens in place.
- Remotes can also be defined by rclone's environment variables
  (`RCLONE_CONFIG_<NAME>_TYPE` and so on).
- Avoid connection strings with inline credentials as destinations
  (`:s3,access_key_id=…:bucket`). They work, and their parameters are never
  logged or served, but they put secrets into uploady's configuration.

Logs, the status API and error messages pass through a scrubber that masks
anything looking like a credential (key=value pairs with secret-like names,
URL user-info, bearer tokens). With `log_level = "debug"` rclone logs much
more; treat debug logs as sensitive regardless.

### Encrypted connections

With `keychain = true` the connections file is encrypted with rclone's
configuration encryption: NaCl secretbox, which is XSalsa20-Poly1305,
under a 256-bit key derived from a random 256-bit secret. uploady creates
that secret the first time it is needed and stores it in the login
keychain; it is never written to disk beside the file, to the
configuration, or to a log. A connections file from before is encrypted
the first time the service starts.

What this protects, and what it does not:

- A copy of the file, in a backup, a synchronised folder, a disk image or
  on a disk that is read in another computer, is useless without the
  keychain, which is itself encrypted with your login password.
- Other accounts on the Mac cannot read the passwords.
- It does **not** protect against a program running as you while you are
  logged in. The key is stored and read with the system's `security` tool,
  and macOS lets that tool read the items it created without asking. A
  program with your privileges can do what uploady does.
- The password of a connection saved before encryption was switched on was
  on disk in rclone's obscured, reversible form. Encrypting the file does
  not erase what the disk held before; if that matters, change the
  password on the server.
- The cipher is symmetric with a 256-bit key, so it is not weakened in
  practice by a quantum computer: the best known quantum attack halves the
  effective key length, to 128 bits. This says nothing about the SMB
  sign-in itself, which is whatever the server negotiates.

If the keychain cannot be used when the service starts, for example
because it is locked, uploady waits 15 seconds for it and then starts
without the server connections: folders that deliver to a disk work, the
others wait, and the problem is reported with a restart to try again.

If the file is changed behind the running service into something the key
does not open, uploady keeps working with the connections it had read,
refuses to save, change or remove connections, never writes over the file,
and carries on normally once the file can be read again.

If the key is lost (a new Mac without the keychain, a keychain that was
reset), the file cannot be decrypted by anyone. uploady then leaves the
file untouched, keeps running, and reports the problem in `uploady status`,
in `uploady validate` and in the app. Either restore the keychain item, or
move the file away and connect to your servers again; pairs keep their
destinations and resume as soon as a connection of the same name exists.

To back up the key: Keychain Access, login keychain, the item "Uploady
connections key". The file is in rclone's encrypted configuration format
with the key as its password, so the `rclone` command should be able to
open it given that password (`rclone config encryption remove` to decrypt
it); this has not been tried with the rclone command itself.

## Running as a service

### macOS (launchd)

```sh
./scripts/install.sh --enable
launchctl print gui/$(id -u)/io.github.november-zulu.uploady.agent | head      # state
launchctl kickstart -k gui/$(id -u)/io.github.november-zulu.uploady.agent      # restart
launchctl bootout gui/$(id -u)/io.github.november-zulu.uploady.agent           # stop
tail -f ~/Library/Logs/uploady/uploady.log
```

The agent starts at login and is restarted whenever it exits. To watch
protected folders (Desktop, Documents, Downloads, external and network
volumes) the binary needs permission under *System Settings → Privacy &
Security → Full Disk Access* (or *Files and Folders*). Without it the inbox
reports its source as unavailable with a permission error.

### Stopping and restarting

`SIGTERM` or `SIGINT`: no new transfers start, running ones get
`shutdown_grace` (default 30 s) to finish, then they are aborted. A second
signal exits at once. Every one of these, and `kill -9`, is safe; see
[LIFECYCLE.md](LIFECYCLE.md). Keep the service manager's stop timeout above
`shutdown_grace` (the shipped units use 90 s).

Only one instance can use a state directory; a second one exits with an
error.

## Watching it work

Example output (illustrative):

```
$ uploady status
uploady v1.0.0 - healthy - up 3h12m0s
queue: 2 (settling 1, queued 0, active 1, retrying 0, held 0, waiting for destination 0)
throughput: 2.4 MiB/s   delivered since start: 41 file(s), 1.9 GiB   lifetime: 1203 file(s), 88.1 GiB
failed attempts: 0   integrity failures: 0

inbox camera: /Users/me/Inbox/camera -> nas:media/camera
  destination: online
  watcher: watching   scans: 39   last scan: 2m11s ago (4 ms)
  ...
  transfers:
    2026/DSC_0412.NEF  48.2 MiB  uploading  37%  2.4 MiB/s
```

`uploady status` exits 0 when healthy, 3 when degraded and 1 when the service
is not running, which makes it usable as a health check. `--json` prints the
full snapshot.

The service is **degraded** when an inbox cannot read its source directory,
cannot reach its destination, has held files, has entries it cannot read,
has unknown files in its commit quarantine, or its watcher failed.

Log messages to know:

| Message | Meaning |
|---|---|
| `delivered` | A file was verified at the destination and its source removed. Fields: `dest_name`, `size`, `verified_by` (`hash:md5`, `download`, …), `already_present`, `conflict`. |
| `transfer failed, will retry` | With `class`, `attempt`, `retry_in`, `error`. |
| `destination is unreachable, transfers are paused` / `destination is reachable` | Outage begins / ends; `released` counts the files resumed. |
| `integrity check of delivered object failed` | The upload reported success but the object did not match. The source was kept. Worth investigating if it recurs. |
| `source changed …` | A file was modified during or after transfer; it starts over. |
| `recovered interrupted commit` | Cleanup after a crash or kill. |
| `… needs manual attention` | An orphan in `.uploady/commit` or a file in `.uploady/rescued`; see below. |

## API

The service is managed through its API: pairs, settings, connections and
everything the Mac app does. The full reference is [API.md](API.md); what
follows are the status endpoints.

Served on the unix socket `<state_dir>/uploady.sock` (mode 0600). If
`service.status_listen` is set, `GET /v1/health`, `/v1/status`,
`/v1/history` and `/v1/events` are also served on that loopback address,
for monitoring, and nothing else is: any program and any user on the
machine can reach a loopback port. The listener is unauthenticated by
design and cannot be bound to a non-loopback address. The unix socket,
private to its owner, is the access control for everything else:
everything that changes something, and everything that describes or uses
your folders and servers.

```sh
curl --unix-socket ~/Library/Application\ Support/uploady/uploady.sock http://uploady/v1/status
```

| Request | Response |
|---|---|
| `GET /v1/health` | `200 {"status":"ok"}` or `503 {"status":"degraded","reasons":[…]}` |
| `GET /v1/status` | Full snapshot: `healthy`, `reasons`, `totals` (`queue_depth`, `settling`, `queued`, `active`, `retrying`, `held`, `waiting_for_destination`, `speed_bytes_per_second`, delivered counters, `failed_attempts`, `integrity_failures`, lifetime counters) and per inbox the same plus `destination_online`, `destination_error`, `offline_since`, `watcher`, scan times, `transfers` (file, size, stage, bytes, percent, speed) and `errors` (file, class, error, attempts, held, next retry). |
| `GET /v1/history?limit=N` | The last N completed transfers from the journal. |
| `POST /v1/reconcile[?inbox=NAME]` | Schedule a full scan. `202`. |
| `POST /v1/retry[?inbox=NAME]` | Make failed files eligible now. `202`. |

`POST` requests must carry the header `X-Uploady-Request: 1`. Responses never
contain credentials.

## Troubleshooting

**A file is not picked up.** Check, in this order: is it excluded
(`uploady dry-run` lists what would be transferred and counts exclusions)? Is
it a symbolic link or below one (never followed)? Is it still changing
(`settling` in the status)? Is its name valid UTF-8 (`scan_problems`)?

**A file was delivered as `name.conflict-<hash>.ext`.** A different file
called `name.ext` was already at the destination. Nothing was overwritten.
The same content always maps to the same conflict name, so retries do not
multiply copies.

**A file is "held".** Either `on_conflict = "hold"` and a different file
exists at the destination, or a *file* exists at the destination where the
file's *directory* would have to be. Resolve it at the destination; uploady
retries held files every `retry_max`, or immediately with `uploady retry`.

**"destination unreachable" for a local path.** The destination directory
does not exist or is not the directory uploady found earlier: the volume is
probably not mounted. Delivery resumes when it is back.

**Files stay after "delivered, deletion failed" (`class=commit`).** uploady
could not rename the source inside the inbox: check ownership and
permissions of the inbox and that it is not read-only. Nothing is uploaded
again once it works.

**Something is in `<inbox>/.uploady/rescued/`.** A source file changed in the
instant it was being removed and could not be put back because a new file
had taken its name. It is intact. Move it back into the inbox under a free
name to have it delivered.

**`quarantine_orphans` is not zero.** There is a file in
`<inbox>/.uploady/commit/` that the journal does not know, typically because
the state directory was deleted or replaced while a transfer was being
committed. uploady does not touch it. It is a source file: check whether it
is at the destination; if in doubt, move it back into the inbox.

**Starting over.** Stop the service and delete the state directory. No file
is lost by this: the journal holds bookkeeping, not data. History and
counters are reset, and files that were mid-commit turn into orphans as
described above.

## Performance notes

Measured on an Apple M-series laptop with a local destination:

- **Idle:** no CPU time accumulated over a 30 s idle window; about 34 MiB
  resident (about 60 MiB when built with all backends). The service sleeps on filesystem events and on the timers of
  files that are waiting.
- **Many small files:** 1,500 files of 0.2–2 KiB in about 19 s with 8
  concurrent transfers. For small files the cost is dominated by the
  journal's disk syncs (three per file, shared between concurrent transfers)
  and, with `source_recheck = "rehash"`, three reads of each file.
- **Large files:** read three times with the defaults (hash, upload,
  recheck) or twice with `source_recheck = "fingerprint"`. Uploads of files
  above rclone's multi-thread cutoff use several streams on backends that
  support it.
- **Memory** grows with the number of files waiting in an inbox (a small
  record each) and with rclone's buffers per active transfer.
- **Binary size** is about 18 MB with the local and SMB backends, 69 MB with
  all of rclone's backends.
