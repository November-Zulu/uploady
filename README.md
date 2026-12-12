<p align="center">
  <img src="macapp/Brand/app-icon-1024.png" width="128" alt="Uploady">
</p>

# Uploady

**File Upload Inbox.** Drop files into a folder on your Mac and Uploady
uploads them to a folder on a server or another drive. A file is removed
from the Mac only after Uploady has checked that it arrived.

Uploady lives in the menu bar. A small background service does the work, so
uploads carry on when the app is closed, and pick up where they were after
a restart, a lost connection or a crash.

## What it does

- **Watches folders.** Each folder you add has a destination: a folder on
  this Mac or a mounted drive, or a folder on an SMB file server. Files and
  subfolders put into it are uploaded as soon as they have stopped
  changing.
- **Removes a file only once it is delivered.** After an upload Uploady
  looks the file up at the destination and checks it against the original.
  Only then, and only if the original has not changed in the meantime, is
  the original removed.
- **Never overwrites.** If a different file of the same name is already at
  the destination, the new one is delivered beside it as
  `name.conflict-<hash>.ext`, or held for you to decide. A file that is
  already there with the same content is not uploaded again.
- **Waits when the server is away.** Files stay in their folder while a
  destination cannot be reached and are delivered when it is back.
- **Tells you when it needs you.** Anything Uploady cannot or must not
  resolve by itself is listed under *Needs Attention*, with what can be done
  about it.

## Install

Requires macOS 14 or later.

1. Download `Uploady.dmg` from the
   [latest release](../../releases/latest), open it and drag **Uploady** to
   **Applications**.
2. Open Uploady and choose **Install and Start**. This sets up the
   background service, which starts at login from then on.

Uploady is not notarised by Apple. If macOS refuses to open it, allow it
under System Settings → Privacy & Security → **Open Anyway**.

To build the disk image yourself, see [Building](#building).

## Using it

**Add a folder** with **+** in the window, or drop a folder on it:

1. *Folder.* The folder to upload from.
2. *Destination.* A folder on this Mac or a drive, or a folder on a server.
   **Connect to a Server…** sets up the connection on the way: enter the
   server, user name and password, and Uploady tries them before saving.
   Then pick a share and a folder, or create one.
3. *Review.* Uploady shows how many files are in the folder now (they will
   be uploaded and then removed from the Mac) and whether the destination
   can be reached. Options: how uploads are checked, what happens when a
   different file of the same name is already there, how long a file has to
   be unchanged before it is uploaded, and whether to start paused.

**The menu bar icon** shows the state at a glance: blue while uploading,
orange when paused, red when something needs attention. Its menu opens the
window, pauses and resumes, and limits the upload speed. Quitting the app
does not stop uploads.

**The window** has the folders with their state and progress, the transfers
running now and those completed, and what needs attention.

**Settings**

| | |
|---|---|
| General | The background service: state, version, start, stop, restart, update. Notifications. Open at login. |
| Access | Whether the service has Full Disk Access and can use each of your folders, with the way to grant it. macOS protects Desktop, Documents, Downloads and external and network drives. |
| Uploads | How many files are uploaded at once, the speed limit, and the defaults for new folders. |
| Servers | The saved server connections: test, add, remove. |
| Log | The end of the service log. |

**Submitting files from other programs.** Uploady uploads a file once it has
been completely unchanged for a while (10 seconds unless you change it).
Programs you control can do better: write to `name.tmp`, which is ignored,
and rename it to `name` when it is complete.

## How uploads are checked

You choose per folder:

| Check | What is compared | |
|---|---|---|
| Checksum, or full comparison | The checksum of the file at the destination with that of the original. Where the destination has no checksums, the file is read back in full. | Default for folders on this Mac and on drives |
| Spot check | Size, timestamp, and the start, the end and a few random blocks of the file, read back from the destination. Small files are read back in full. | Default for servers |
| Always read back and compare | The whole file is read back from the destination and compared. Slowest, and certain. | |
| Size and timestamp only | Catches missing and cut-off files, not damaged content. | |

SMB servers have no checksums, so a full check there means reading every
file back over the network. The spot check is the default for servers
because it costs little; it would not notice damage confined to a part of a
large file that it did not read. Choose *Always read back and compare* for
a folder where that matters more than speed.

[docs/LIFECYCLE.md](docs/LIFECYCLE.md) describes every step between a file
appearing and its removal, and what happens if Uploady is interrupted at
each of them.

## Passwords

The connections to your servers, with their passwords, are stored encrypted
on your Mac (XSalsa20-Poly1305 with a 256-bit key). The key is kept in your
login keychain, not beside the file, so a copy of the file in a backup or
on another disk is of no use without your keychain.

This does not protect against software running under your account while you
are logged in. If the key is lost, Uploady says so and leaves the file
untouched; connect to your servers again to carry on. Passwords never
appear in the log or in anything the app displays.
[More detail](docs/OPERATIONS.md#encrypted-connections).

## Command line

Everything the app does goes through the service's local API, which the
`uploady` program also speaks. It is installed at
`~/Library/Application Support/uploady/bin/uploady`.

| Command | |
|---|---|
| `uploady status` | Queues, transfers, speed, errors, health. `--json` for programs. |
| `uploady history` | Recently completed uploads. |
| `uploady reconcile` | Scan the folders now. |
| `uploady retry` | Retry failed files now. |
| `uploady validate` | Check the configuration, the folders and the destinations. |
| `uploady dry-run` | Show for each file what would happen, without doing it. |
| `uploady api` | Call the API: `uploady api /v1/inboxes`, `uploady api -X PATCH /v1/settings '{"bwlimit": "2M"}'`. |
| `uploady run` | Run the service in the foreground. |

The configuration is `~/.config/uploady/config.toml`; the app edits it and
keeps your comments. [examples/config.toml](examples/config.toml) describes
every setting.

## Building

Requirements: Xcode, and Go 1.26 or later.

```sh
make app      # macapp/build/Uploady.app, with the service inside
make dmg      # macapp/build/Uploady.dmg
make build    # only the service and command line: bin/uploady
```

## More

- [The Mac app](docs/MACAPP.md)
- [Running the service, configuration, troubleshooting](docs/OPERATIONS.md)
- [The API](docs/API.md)
- [How a file gets from the folder to the destination](docs/LIFECYCLE.md)

## Credits and licences

Uploady is under the [Mozilla Public License 2.0](LICENSE): use it for
anything; if you pass it on, changed or not, its source has to be available
under the same licence.

Uploady watches folders with the filesystem watcher of
[Syncthing](https://syncthing.net) (MPL-2.0) and transfers with
[rclone](https://rclone.org) (MIT), which is built in; neither needs to be
installed. See [NOTICE](NOTICE) and [docs/LICENSING.md](docs/LICENSING.md).
