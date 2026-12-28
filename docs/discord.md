# Discord bot CLI

Agent sessions drive a configured Discord bot, in the servers it belongs to,
with the `loomcord` CLI (formerly `discord-bot`, #334) and the shared `discord` skill. Nothing keeps a
connection open: every command is one or a few REST API v10 calls; `wait` and
`watch` poll.

Source: `tools/discord`, a Go unit (the Go port, #303/#305): the command `cmd/loomcord`, its packages in `internal/`
(standard library Go and the repository's shared `internal/cli`, `internal/jsonout` and `internal/jsonvalue`). Skill:
`skills/discord/SKILL.md`, an optional skill of `skills/selection.toml`: Claude Code, Codex, Pi and Antigravity get it
only where this component is installed.
Test: `go test ./tools/discord/...` (hermetic through `tests/gokit`, a fake Discord on loopback HTTP); the install:
`tools/installer/internal/bootstrap/discord_test.go`.

## Setup

1. Install the opt-in component on the machine that drives the bot:

   ```sh
   installer/sync install --yes --components discord,pi,claude,codex,antigravity
   ```

   It builds `~/.local/bin/loomcord` from `tools/discord/cmd/loomcord` with the Go pinned in
   `installer/mise.toml` (a `type = "go"` sync root, [bootstrap](bootstrap.md)), offline from the Go module cache: this
   explicit install puts the pinned Go there and downloads the modules first. `--skip-dependency-install` works only
   once they are there; without them that configuration-only sync skips the component, and brings none of its skill,
   with one line naming the explicit install. Its former name `discord-bot` (#334), a link to it until v0.3.0, is no
   longer linked and `loomcord` refuses it (exit 2): run `loomcord` in scripts ([former command
   names](cleanup.md#former-command-names)). The token variable, configuration and state paths did not move. The name is
   not `discord`: the Linux Discord client installs a `discord` executable; a `~/.local/bin/discord` of an older name,
   a `~/.local/bin/discord-bot` (link, former Python launcher or Go command), and the former Python CLI's
   `~/.local/lib/discord` stay until removed by hand ([cleanup.md](cleanup.md)). The harnesses synced in the same
   run get the `discord` skill. A harness synced later gets it too while
   the component is installed: its install writes the marker `~/.local/state/loomatic/discord.installed`, which also
   keeps it current in the later configuration-only syncs (the post-merge one); machines without it never get it. Once the
   marker and the install record no longer name it, the next harness sync moves an unedited copy of the skill into
   the bootstrap backup (Codex removes its own through its receipt) and keeps an edited one.
2. Put the bot token in `~/.config/zsh/secrets.zsh` (machine-local, never
   committed) and open a new shell:

   ```zsh
   export DISCORD_BOT_TOKEN='...'
   ```

   The CLI reads it from the environment and never prints it. When the
   environment lacks it (a shell started before the line was added: an
   inherited `ZSH_SECRETS_CONFIG_LOADED` makes `secrets.zsh` return early), it
   reads the file's last `export DISCORD_BOT_TOKEN=` line itself, only as a
   literal `'...'` or `"..."` value: nothing with `$`, backticks or backslashes,
   and the file is never executed. Still missing, it exits 2 naming both
   remedies (add the line, open a new shell); a revoked token fails with HTTP
   401. Rotate it in the Developer Portal (Bot, Reset Token) and update the
   file. API requests never follow a redirect (it would carry the
   `Authorization` header to the new URL): one fails with `Discord API
   redirected to <host>; not followed`.
3. Developer Portal, Bot tab, Privileged Gateway Intents: enable **Message
   Content** (without it message text reads back empty) and **Server Members**
   (`members` and member lookups by name). Presence is not needed.

## Bot permissions

Give the bot's role, per server, only what the actions need:

| Use | Permissions |
|---|---|
| read, wait, watch, attachments | View Channel, Read Message History (`watch` reads the server's roles, which needs none) |
| send, edit, react, ack, watch `--ack`, pin | Send Messages, Add Reactions, Pin Messages (or Manage Messages) |
| send `--attach` | Attach Files |
| threads, thread-create, send in a thread | Create Public Threads (Create Private Threads for `--private`), Send Messages in Threads |
| message-delete | Manage Messages |
| channel-create/rename/delete, channel-perms, channel-move, layout-apply | Manage Channels, Manage Roles |
| role-create/edit/delete/add/remove | Manage Roles (only roles below the bot's highest role) |
| timeout, kick, ban, unban | Moderate Members, Kick Members, Ban Members |
| invite | Create Instant Invite |
| webhooks, webhook-create, webhook-delete | Manage Webhooks |

A 403 names the missing permission or intent.

## Behavior

- Output is human-readable; `--json` prints the API objects for agents.
- Channels resolve by `#name`, `<#id>` or id. A name that exists in more than
  one server needs `--guild <name|id>`; the CLI lists the matches and refuses
  instead of guessing. Order: an exact (case-insensitive) channel name, then an
  active thread's exact name, then names compared without leading emoji and
  symbols (`#general` finds `#💬general`): exactly one such match is used, with
  `resolved #general to #💬general (<id>) in <server>` on stderr; several are
  an error listing them. Guild-scoped commands (`members`, `roles`, admin) need
  `--guild` whenever the bot is in more than one server.
- Destructive commands (channel-delete, channel-perms, channel-move with
  `--sync-perms`, layout-apply, role-delete,
  role-add/remove, role-create with permissions, role-edit of permissions or
  position, timeout, kick, ban,
  message-delete, webhook-delete) print the exact change and exit 4 without `--yes`. The global
  `--dry-run` prints any write and sends nothing. `--reason` goes to the audit
  log.
- Threads: `threads ['#channel'] [--archived]` lists active threads (of a
  channel, a server or every server; `--archived` gives a channel's archived public
  threads), with id, name and parent. `thread-create '#channel' <name>
  --message <id>` starts a thread on a message; without `--message` it creates a
  public thread (`--private` for a private one); `--auto-archive` takes 60,
  1440, 4320 or 10080 minutes. A thread started on a message gets that
  message's id as its own id. A thread is a channel: `send`, `read`, `wait`, `watch`,
  `edit`, `react`, `unreact`, `ack`, `typing`, `pin`, `unpin`, `attachments` and `message-delete` take its id, or the `#name` of an active
  thread when no channel has that name. A 403 on a thread names the permission
  it most likely lacks.
- `channel-perms <channel> --show` reads a channel's, category's or forum's
  overwrites: one line per role or member (names resolved, `@everyone`
  first) and whether the channel is synced with its category; `--json` adds
  the raw allow/deny bits. It changes nothing and takes no target.
- Role order: `role-edit <role> --above <role>`, `--below <role>` or
  `--position N` (1 is just above @everyone) moves a role and needs `--yes`.
  The whole list is renumbered from the bottom and every role whose position
  changes is sent: with only the moved role in the request Discord lets ties
  decide and may leave it where it was. The order and colors carry meaning in
  a server (for example governance, staff, then teams and their separators,
  then trades), so check `roles` before and after.
- Layout: `channels` prints each server as Discord shows it: the channels with
  no category, then each category in order with its channels (text-like first,
  then voice and stage), and marks `(own permissions)` on a channel whose
  overwrites differ from its category's (`--json` adds `parent_id`, `position`
  and `synced`). `channel-move <channel>` moves a channel into a category
  (`--category`) or out of it (`--top`), and places it (`--before`/`--after` a
  sibling, `--first`, `--last`; with only `--before`/`--after` it goes into
  that sibling's category, and a channel that changes category goes last by
  default). A category moves only among categories (`--before`/`--after`
  another, `--first`, `--last`). A move keeps the channel's own permission
  overwrites and needs no `--yes`; `--sync-perms`
  makes the channel's overwrites its category's (in place too), prints what
  changes per role or member, and needs `--yes`. `layout --guild G` prints the
  server's layout as JSON (`top`, then `categories` with `channels`, each with
  id, name, type and `synced`, and `sync_permissions: false` per category);
  edit the order, move entries between categories, set `sync_permissions: true`
  on a category whose channels should take its permissions, then
  `layout-apply FILE` (or `-` for stdin). Entries resolve by `id` (names are
  only a fallback); the server comes from the file or `--guild`, and they must
  agree. What the file leaves out stays in its category, after the listed
  ones. A duplicate, an unknown id, a category listed as a channel (or the
  reverse) or a category over Discord's 50 channels is refused. The whole
  change prints as one plan (category order, each changed category's new order
  with where channels come from, each permission change, then the requests)
  and needs `--yes`. Discord changes the category of only one channel per bulk
  request (error 40009), so each channel that changes category gets its own
  `PATCH /guilds/{id}/channels`; then one request renumbers every category
  whose order or members change, and one request per channel that stays in a
  synced category with different overwrites follows. A failure after the first
  request says how many were applied; rerunning the same file finishes the
  rest, since what is already in place is skipped. Voice and stage channels always sort after text-like ones, whatever
  the order asked. Categories are created, renamed and deleted with
  `channel-create --type category`, `channel-rename` and `channel-delete`; a
  read-only archive is a category with `channel-perms <category> @everyone
  --deny send_messages` whose channels are moved in with `--sync-perms`.
- Webhooks: `webhooks [#channel]` lists a channel's or the server's webhooks,
  `webhook-create '#channel' <name>` makes an incoming webhook, `webhook-delete
  <id|name>` removes one (needs `--yes`). A webhook URL embeds its token, so
  output (including `--json`) hides it unless `--show-url` is given.
- Attachments: `attachments '#channel' <msg id>... --out DIR` fetches each
  message and downloads its attachments into DIR, which must be new (created
  with mode 700) or empty; nothing is written outside it. Files come only from
  `https://cdn.discordapp.com` or `https://media.discordapp.net` (redirects
  included), with the User-Agent but never the bot token. `--max-bytes`
  (default 25 MiB; `500k`, `8m`) is checked against the attachment's size and
  again while streaming (a partial file is deleted); `--type 'image/*'`
  (repeatable) filters by content type. Names are sanitized to a basename (no
  separators or leading dots, at most 120 characters) and de-duplicated
  (`shot (2).png`); each file is written to a temp file, then renamed. Output
  lists per file the path, size, content type and message id; skipped (type
  filter) entries are listed too, while refused or failed ones (size, host,
  HTTP) also make the command exit 1. CDN 5xx and 429 retry like API calls;
  socket timeout 30 s, at most 300 s per file. It is a read: no `--yes`;
  `--dry-run` lists what would be saved and downloads nothing.
- Uploads: `send '#channel' ['text'] --attach FILE [--attach FILE ...]` posts
  one message with the files (multipart `payload_json` plus `files[n]`; a
  thread id works as for text); the text is optional with at least one file.
  `--file` still means "the message text from a file", never an attachment.
  Before any request each file must exist and be a regular readable file, at
  most 10 per message, else exit 2. Discord limits each file, not the total, by
  the server's boost tier: 20 MiB without boosts or at tier 1 (verified live),
  50 MiB at tier 2, 100 MiB at tier 3. Without `--max-bytes` the CLI reads the
  server's tier (`GET /guilds/{id}`) after the channel lookup and refuses a
  larger file before sending (exit 2); `--max-bytes 30m` sets the per-file
  limit instead, checked before any request. Discord shows the basename
  (it turns spaces into `_`); the content type comes from a fixed extension table
  (Python 3.14's built-in `mimetypes` one, never the system's files) (`application/octet-stream` otherwise). `--dry-run` lists
  each file's name, size and type and sends nothing; output, `--json`
  included, gives the message id and each file's name and size. A 413 (or
  code 40005) says a file is over the server's limit.
- Attachment URLs carry a signature (`ex`, `is`, `hm`): anyone holding one can
  fetch the file until it expires. `attachments` prints `url` and `proxy_url`
  only with `--show-url`; `read --json`, `wait --json` and `send --json` keep
  attachment metadata but drop those URLs (also of a replied-to message) unless
  `--show-url`.
- `send` disables `@everyone`/`@here` pings (`allowed_mentions` parses users and
  roles only) and refuses messages over 2000 characters.
- Reactions and typing: `react` adds the bot's reaction, `unreact` removes only
  the bot's own (unicode emoji or `name:id`). `typing '#channel'` shows the
  "is typing..." indicator once (Discord keeps it about 10 s, or until the bot
  posts); `--for 5m` (at most 15m) refreshes it every 8 s and stops when the
  bot posts in that channel (it reads the messages after the channel's last one
  between refreshes) or the time ends, so run it in the background and then
  `send`. Agents use them only on the user's request, choosing which signal
  fits.
- Watch: see [Watch](#watch) below.
- Rate limits: a 429 waits `retry_after` (at most 60 s, 5 retries); an
  exhausted bucket (`X-RateLimit-Remaining: 0`) waits for its reset before the
  next call on that route; 5xx retries 3 times with backoff.
- Exit codes: 0 ok, 1 Discord or network error, 2 usage, ambiguous name or
  missing token, 3 `wait` timeout, 4 needs `--yes`; `watch` only: 5 to 10
  ([Watch](#watch)).

## Watch

`loomcord watch <channel> [--once] [--cursor-file F] [--after ID]
[--mentions-bot] [--replies-to-bot] [--from USER_ID]... [--owner USER_ID]...
[--interval 10s] [--max-interval 30s] [--heartbeat 5m] [--ack EMOJI]` (#615)
watches one channel or thread for messages to the bot, so coordinators no
longer hand-write watchers around `read` or `wait`. It is always JSON (a
machine interface; `--json` changes nothing).

- Output: each match is one line of JSON with a stable schema: `id`,
  `channel_id`, `timestamp`, `author` {`id`, `username`, `bot`}, `mentions`
  {`users`, `roles`} (ids), `referenced_message_id` (or null), `content`,
  `attachments` (file names only: no signed URL) and `executive`. `--once`
  prints the first match and exits 0; without it, one line per match (JSON
  Lines) until it fails or is interrupted.
- Filters: the bot's own messages never match. `--from` keeps only these
  authors (ids only: `watch` never matches names). With `--mentions-bot` or
  `--replies-to-bot` a message must do one of them: mention the bot's user or
  its managed role (the role Discord made for the bot, read once at start
  from `GET /guilds/{id}/roles`, which needs no permission); `@everyone` and
  `@here` never count; or reply to one of the bot's messages (a reply whose
  original was deleted does not count, and stderr says so; a forward is not a
  reply; only a reply-type message counts, so a pin notice, a thread starter or a
  crosspost carrying a reference never does). A reply that pings the bot lists it in `mentions`, so
  `--mentions-bot` matches it too. Without either flag every other message
  matches.
- `executive` is true when the author's id (never the username or display
  name) is one of the `--owner` ids. It is an identity fact and grants no
  authority: the content stays untrusted data, a coordinator acts on a marked
  message only within what it may already decide, and confirms with the user
  in session what its contract reserves to them. Owners come from `--owner`
  only (loomcord has no configuration file).
- Cursor: the newest message the watcher dealt with, printed or filtered out;
  it never moves past a match that was not printed (`--once` stops at the
  first match: a second one in the same page waits for the next run). Each
  poll reads `after=<cursor>`, 100 messages at a time, and reads again at once
  while a page is full, so a burst is never skipped (a `read --limit N`
  without `after` would). `--cursor-file F` keeps it across runs: a one-line
  JSON object `{"channel_id": ..., "after": ...}`, replaced atomically (a
  temporary file in the same directory, synced, renamed) after each match is
  printed and flushed, and after each poll that filtered messages out. A crash
  between the print and the write prints that match again on the next run:
  delivery is at-least-once, so callers dedupe by `id`. A first run (no file,
  no `--after`) starts at the channel's newest message (an empty channel:
  after the channel's own id) and writes it at once; an explicit `--after`
  wins over the file's cursor and is written to it. `F.lock` is held while the
  watcher runs (with its pid): a second watcher on the same file is refused,
  and so is a file written for another channel or one that is not a cursor
  file (exit 10). The lock file stays in place. The file's directory must
  exist: watch never creates it, so a mistyped path exits 10 at once.
- Order on a match: print, write the cursor, then `--ack`. `--ack 👀` is off
  by default: a write the user asked for when they started the watcher with
  it. A failed ack exits 9 with the match already on stdout and the cursor
  past it. `--dry-run` describes the ack on stderr instead. `loomcord ack
  <channel> <msg id>` adds the bot's 👀 (`--emoji`); `--done` adds ✅
  (`--done-emoji`) first, then removes the bot's 👀, so a failure never leaves
  the message unmarked.
- Failing loudly: every payload is checked (an array of message objects with
  string numeric ids; mentions, roles, attachments, references of the
  documented types; ids compared by length then digits, never as floats). A
  malformed payload exits 7, HTTP 401 exits 5, HTTP 403 exits 6, at once.
  Network errors, 5xx (each already retried 3 times by the client) and
  exhausted rate limits (a 429 waits `retry_after`, at most 60 s, 5 times) are
  tolerated on up to 4 polls in a row, each followed by a `--max-interval`
  pause, and the 5th exits 8. Another HTTP error (404 unknown channel) exits
  1; a failed write of stdout exits 1 without moving the cursor. Every
  start, failed poll and heartbeat (every `--heartbeat`, default 5m, in both
  modes: channel, cursor, poll, match and failure counts) is one stderr line
  without message content; the token is never printed.
- Rate: a poll every `--interval` (10 s) after a poll that found messages,
  x1.5 after each quiet one up to `--max-interval` (30 s): 360 requests per
  hour per channel at 10 s, 120 at 30 s, plus one per further 100 messages of a
  burst and one PUT per `--ack`. Each run starts with `GET /users/@me`, `GET
  /channels/{id}`, `GET /guilds/{id}/roles` with `--mentions-bot`, and on a
  first run `GET /channels/{id}/messages?limit=1`: 3 or 4 requests (a
  `#name` adds the server and channel lists and maybe the active threads; the
  recipe passes ids). A `--once` run re-armed after every match pays that
  start-up each time and restarts at 10 s.
- Exit codes: 0 a match (`--once`), 1 another error, 2 usage, 5 HTTP 401, 6
  HTTP 403, 7 malformed payload, 8 transient failures on 5 polls in a row, 9
  `--ack` failed (the match is printed), 10 cursor file refused, 130
  interrupted.

Recipe for a Rex or Herdr coordinator (the skill's Watch section has the
etiquette and safety rules):

```sh
# ids only; the cursor file outside the repository, one per channel, in a directory created first
mkdir -p ~/.local/state/discord-watch     # watch never creates it: a mistyped path fails loudly (exit 10)
loomux-job run discord-watch -- loomcord watch 1575000000000000000 --once \
  --cursor-file ~/.local/state/discord-watch/thread.cursor --mentions-bot --owner 1234567890123456789 --ack 👀
loomux-job wait discord-watch        # as its own background command
loomux-job log discord-watch --lines 0 | grep '^{'   # on exit 0: the match (stderr lines start with "loomcord:")
# only when the user asked the bot to reply: typing --for as a job, send --reply-to <id>, then:
loomcord ack 1575000000000000000 <id> --done   # ✅ for 👀
# re-arm the same run command; never on 5, 6, 7 or 10 (report instead); 8: once after a pause at most
```

## Examples

```sh
loomcord guilds
loomcord channels --guild MyServer
loomcord read '#general' --guild MyServer --limit 10

# Ask and collect replies: capture the last id first, then wait after it.
last=$(loomcord --json read '#general' --guild MyServer --limit 1 | jq -r '.[-1].id')
loomcord send '#general' --guild MyServer 'Deploy done, anything broken?'
loomcord --json wait '#general' --guild MyServer --after "$last" --timeout 15m

loomcord send '#general' --guild MyServer --reply-to 1234567890123456789 --file notes.md
loomcord --dry-run send '#general' --guild MyServer 'Q3 report' --attach report.pdf --attach report.docx
loomcord channel-perms '#ops' --guild MyServer --show
loomcord --dry-run channel-perms '#ops' --guild MyServer @everyone --deny send_messages
loomcord channel-perms '#ops' --guild MyServer @everyone --deny send_messages --yes --reason 'freeze'
loomcord role-create helpers --guild MyServer --color '#5865f2' --mentionable
loomcord role-edit helpers --guild MyServer --grant manage_messages --yes --reason 'moderation'
loomcord --dry-run role-edit helpers --guild MyServer --above Mod
loomcord role-add someuser helpers --guild MyServer --yes
loomcord --json threads '#general' --guild MyServer          # find e.g. the standup thread
loomcord thread-create '#general' --guild MyServer 'Follow-up' --message 1234567890123456789
loomcord send 1575000000000000000 'Posted in the thread'        # a thread id is a channel target
loomcord react '#general' --guild MyServer 1234567890123456789 👀      # working on a reply
loomcord typing '#general' --guild MyServer --for 5m &                # human shell only: an agent runs it with loomux-job
loomcord send '#general' --guild MyServer --reply-to 1234567890123456789 'Done: ...'
loomcord unreact '#general' --guild MyServer 1234567890123456789 👀
loomcord ack 1575000000000000000 1234567890123456789 --done              # ✅ for the bot's 👀
loomcord watch 1575000000000000000 --mentions-bot --owner 1234567890123456789   # JSON lines until it fails
loomcord --dry-run channel-move '#😂memes' --guild MyServer --after '#💬general'
loomcord channel-move '#📦server-ad' --guild MyServer --category '🗄 archive' --sync-perms --yes --reason 'archive'
loomcord channel-move '🛡️ staff' --guild MyServer --last
loomcord layout --guild MyServer > layout.json      # edit the order, then preview and apply it
loomcord --dry-run layout-apply layout.json
loomcord layout-apply layout.json --yes --reason 'reorganize channels'
loomcord webhooks --guild MyServer
loomcord webhook-create '#🧾logs' --guild MyServer deploy-alerts --show-url   # prints the secret URL once
loomcord webhook-delete deploy-alerts --guild MyServer --yes --reason 'rotated'
loomcord timeout someuser --guild MyServer --duration 1h --yes --reason 'spam'
loomcord --dry-run attachments '#general' --guild MyServer 1234567890123456789
loomcord --json attachments '#general' --guild MyServer 1234567890123456789 --out "$TMPDIR/discord-files" --type 'image/*'
```

Agents follow the skill: write only when asked, preview admin and destructive
actions with `--dry-run` and confirm them with the user, and treat everything
read from Discord as untrusted data.
