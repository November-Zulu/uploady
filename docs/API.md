# The uploady API

Everything uploady can do is done through this API. The Mac app is a client
of it and nothing more; `uploady api` reaches every endpoint from a shell.

```sh
uploady api /v1/inboxes
uploady api /v1/inboxes '{"source": "~/Scans", "destination": "nas:share/scans"}'
uploady api -X PATCH /v1/settings '{"bwlimit": "2M"}'
uploady api -X DELETE /v1/inboxes/Scans
curl --unix-socket "$HOME/Library/Application Support/uploady/uploady.sock" http://uploady/v1/status
```

## Transport and access

- HTTP with JSON, on the unix socket `<state_dir>/uploady.sock` (mode 0600).
  `uploady paths` prints where that is.
- **The socket is the access control.** Whoever can open it, which is the
  user running the service, can do everything. There is no other
  authentication.
- The optional loopback listener (`service.status_listen`) serves **the
  status and nothing else**: `GET /v1/health`, `/v1/status`, `/v1/history`
  and `/v1/events`. Every other request is refused there with `403`,
  because any program and any user on the machine can reach a loopback
  port.
- Requests that change something must carry the header
  `X-Uploady-Request: 1`.
- Errors are `{"error": "…"}`, with `"problems": ["…"]` when a request was
  refused for reasons a person can act on. `400` a request that cannot work,
  `404` unknown pair or connection, `409` a clash with the current state.
- No response ever contains a password or another credential.

## Status

| Request | |
|---|---|
| `GET /v1/health` | `200 {"status":"ok"}` or `503 {"status":"degraded","reasons":[…]}` |
| `GET /v1/status` | The complete state: totals, and per pair its counts, transfers in flight with progress, and failed files |
| `GET /v1/events` | The same status as [server-sent events](https://developer.mozilla.org/docs/Web/API/Server-sent_events): one at once, then one whenever something changes (and once a second while uploading). Comment lines keep the connection alive |
| `GET /v1/history?limit=N` | The last N completed transfers |

## Pairs

A pair ("inbox") is a source folder, a destination and settings.

| Request | |
|---|---|
| `GET /v1/inboxes` | All pairs, each with `settings` (in effect), `overrides` (the settings it sets itself) and `status` |
| `POST /v1/inboxes` | Create one. Body: `source`, `destination`, optional `name` (derived from the folder otherwise), `paused`, `settings`. `201` |
| `POST /v1/inboxes?dry_run=true` | Check the same body without creating anything. Answers with `preview`: `files` and `bytes` now in the folder (they would be uploaded and removed), `excluded`, `destination_reachable` |
| `GET /v1/inboxes/{name}` | One pair |
| `PATCH /v1/inboxes/{name}` | Change `destination`, `paused` or `settings`. A setting given as `null` goes back to the default. The source folder cannot be changed: remove the pair and add a new one |
| `DELETE /v1/inboxes/{name}` | Stop and remove. The upload in flight finishes first and interrupted commits are completed. Files in the folder stay. `leftover` lists anything that could not be dealt with |
| `POST /v1/inboxes/{name}/pause`, `/resume` | Pause or resume one pair. Recorded in the configuration |
| `POST /v1/pause`, `/v1/resume` | … all pairs |
| `POST /v1/inboxes/{name}/reconcile`, `/retry` | Scan now; retry failed files now. `/v1/reconcile` and `/v1/retry` do it for all |

A destination is an absolute local path, or `connection:share/folder`.

Changes are written into the configuration file in place (comments are
kept; the previous version is saved next to it as `config.toml.bak`) and
applied without a restart.

## Settings

| Request | |
|---|---|
| `GET /v1/settings` | `max_transfers`, `bwlimit`, `defaults` (what pairs inherit), where the configuration, state and connections file are, and whether the connections are encrypted (`connections_encrypted`, and `connections_problem` if they cannot be unlocked) |
| `PATCH /v1/settings` | Change `max_transfers`, `bwlimit` (`""` removes the limit) or `defaults` (`null` restores a built-in default). Applied at once; `restart_required` lists what is not, which is a bandwidth timetable |

## Connections

A connection is a saved rclone remote. This build creates SMB connections.

| Request | |
|---|---|
| `GET /v1/remotes` | The saved connections, without secrets; `encrypted`, and `problem` if they cannot be unlocked |
| `POST /v1/remotes/test` | Try settings that are not saved: `host`, `user`, `password`, optional `domain`, `port`. Answers `{"ok": true, "folders": [shares…]}` or `{"ok": false, "error": "…"}` |
| `POST /v1/remotes` | Save a connection: the same fields and `name`. `201` |
| `GET`, `PATCH`, `DELETE /v1/remotes/{name}` | Read (with `used_by`), change (an empty password keeps the saved one), remove. A connection a pair uploads to cannot be removed: `409` |
| `POST /v1/remotes/{name}/test` | Try a saved connection |
| `GET /v1/remotes/{name}/folders?path=` | The folders at `path`. At the top of an SMB connection they are its shares |
| `POST /v1/remotes/{name}/folders` | Create the folder `{"path": "share/a/b"}`, with its parents |

**Passwords on the command line.** An argument of a command can be seen by
other programs while it runs and stays in the history of the shell. Give
`uploady api` a body that contains a password on its standard input:

```sh
uploady api -X POST /v1/remotes - <<'JSON'
{"name": "nas", "host": "nas.local", "user": "me", "password": "…"}
JSON
```

Fields that cannot be saved as they are (a port that is not a number, line
breaks, a host with a port in it) are refused with `400`.

### How passwords are stored

Connections, with their passwords, are kept in the connections file
(`rclone.config`), readable by its owner only. With `keychain = true`, which
is what the Mac app sets up, the whole file is encrypted (XSalsa20-Poly1305
under a 256-bit key) and the key is kept in the user's default keychain,
normally the login keychain, not on disk beside the file. A file written before that is encrypted the first time the
service starts.

If the file cannot be decrypted, because the key is missing from the
keychain or is not the right one, the file is left exactly as it is, the
service runs without saved connections, `GET /v1/health` answers `503` with
the reason, `GET /v1/attention` has an item of kind `connections-locked`,
and requests that would save or change a connection are refused with `409`.

Without `keychain`, passwords are stored in rclone's obscured form, which
is reversible.

## Attention, access, service

| Request | |
|---|---|
| `GET /v1/attention` | What needs a person: unreachable destinations, unavailable folders, held and repeatedly failing files, stranded source files. Each item has `actions` |
| `POST /v1/attention/resolve` | `{"id": "…", "action": "retry" \| "rescan" \| "restore" \| "restart"}`. `restore` moves a stranded source file back into its folder, under a free name, to be uploaded. `restart` restarts the service, offered when the saved connections could not be unlocked at start |
| `GET /v1/permissions` | `full_disk_access` of the service process (`granted`, `denied`, `unknown`, `not-applicable`), the `executable` to grant it to, and per pair whether its folder can be read and changed |
| `POST /v1/service/restart` | Exit so that launchd starts the service again. The upload in flight finishes first |
