# Uploady for the Mac

A menu bar app in front of the uploady service. It adds and removes folders,
connects to servers, shows what is uploading and what needs attention, and
installs and updates the service. It keeps no state of its own: everything
it shows comes from the [API](API.md), and everything it does is a call to
it.

## Build and install

Requirements: macOS 14 or later, Xcode (for Swift), and Go to build the
service.

```sh
make app                       # macapp/build/Uploady.app, with the service inside
open macapp/build/Uploady.app  # or copy it to /Applications first
make dmg                       # macapp/build/Uploady.dmg, to install from
```

`make dmg` asks the Finder to lay out the window of the image (the app, an
arrow, the Applications folder, on the brand's background), so the image
appears on screen for a few seconds while it is built, and macOS may ask
once whether the terminal may control the Finder.

On first launch the app offers to **Install and Start** the background
service. That copies the service program to
`~/Library/Application Support/uploady/bin/uploady`, creates
`~/.config/uploady/config.toml` if there is none, and loads a launchd agent
(`io.github.november-zulu.uploady.agent`) that starts at login and is restarted if it exits.
When a newer app carries a newer service, Settings offers the update.

Without the interface:

```sh
Uploady.app/Contents/MacOS/Uploady --install-service
Uploady.app/Contents/MacOS/Uploady --uninstall-service   # keeps configuration, state and log
```

The app is signed ad hoc. That is enough on the Mac it was built on; to run
it on another Mac it has to be signed with a Developer ID and notarised.

## What is where

**Menu bar.** The Uploady mark: in the colour of the menu bar when idle,
blue while uploading, orange when paused, red when something needs
attention or the service is not running. The menu shows the state, opens
the window, pauses and resumes, limits the upload speed, and quits the app.
Quitting the app does not stop uploads; stopping the service is in Settings.

**Folders.** One card per folder: where its files go, its state, the upload
in progress, and what is waiting. Add a folder with **+**, or drop one on
the window.

**Adding a folder** takes three steps:

1. *Folder.* The folder to upload from.
2. *Destination.* A folder on this Mac or a mounted drive, or a folder on a
   server. **Connect to a Server…** saves a connection to an SMB server on
   the way (its settings are tested before they are saved); then browse its
   shares and folders, or create a folder.
3. *Review.* How many files are in the folder now (they will be uploaded
   and then removed from the Mac), whether the destination can be reached,
   and the options: how uploads are checked, what happens when a different
   file of the same name is already there, how long a file has to be
   unchanged, and whether to start paused.

For SMB servers, which have no checksums, the check defaults to the **spot
check** rather than reading every file back; see
[LIFECYCLE.md](LIFECYCLE.md).

**Transfers.** What is uploading now and what has been uploaded.

**Needs Attention.** What Uploady cannot or must not resolve by itself, each
with what can be done about it: retry, scan again, show in Finder, or move a
source file that was kept aside back into its folder.

**Settings.**

- *General:* the service (state, version, start, stop, restart, update),
  the upload-complete notification, opening at login.
- *Access:* whether the service has Full Disk Access, and whether it can use
  each folder. macOS protects Desktop, Documents, Downloads and external and
  network drives; the permission belongs to the service program, whose path
  is shown, not to the app. If the program is replaced by an update, macOS
  may want the permission granted again.
- *Uploads:* how many files at once, the speed limit, and the defaults for
  new folders.
- *Servers:* the saved connections; test, add, remove. Their passwords are
  stored encrypted, with the key in your login keychain; the pane says so,
  and says why if they cannot be unlocked.
- *Log:* the end of the service log.

## Development

The package is `macapp/`:

| Target | |
|---|---|
| `UploadyKit` | Models, the API client (HTTP over the unix socket), the service installer, the brand, the views |
| `UploadyApp` | The app |
| `UploadySnapshots` | Renders every screen with sample data into images: `make snapshots` |
| `UploadyBrand` | Generates the brand assets: `make brand` |

`make app-test` runs the tests: the models, the API client against a live
service, and the installer against launchd under a test label. With
`UPLOADY_SMB_TEST_ENV` naming a credentials file they also run the complete
workflow against an SMB server.

To run the app against a separate, throw-away installation, set
`UPLOADY_APP_ROOT` to a directory holding a `config.toml` that sets
`state_dir` (and `[rclone] config`) inside it. The service is then
installed there under the label `io.github.november-zulu.uploady.agent.dev`.
`UPLOADY_APP_OPEN` (`main`, `add`, `transfers`, `attention`, `settings`,
`settings:permissions`, …) opens a window at launch.

## Known gaps

- The menu itself, notifications and "open at login" were built but not
  exercised by a test or seen on screen; the windows were.
- The add-folder flow was checked as rendered screens and, call for call,
  through the API client tests, not by clicking through the running app.
- The key that encrypts the saved passwords is kept in the login keychain
  through the system's `security` tool, so access to it is not tied to
  Uploady's code signature: a program running as you could read it. Tying
  it to the app needs a Developer ID signature, which the app does not
  have.
