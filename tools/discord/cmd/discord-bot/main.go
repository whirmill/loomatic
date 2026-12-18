// Command discord-bot drives one Discord bot through the REST API v10 (no gateway, no daemon).
//
// Managed by loomatic (discord component); local edits are overwritten on sync. Auth comes from DISCORD_BOT_TOKEN,
// or else from a literal export line of ~/.config/zsh/secrets.zsh (read, never run); the token is never printed.
// Reads: guilds, channels (a tree: categories in order), layout (the same as JSON), threads, read, wait, members,
// roles, webhooks, attachments (downloads from the CDN into an empty directory, without the token). Writes: send,
// edit, react, pin, unpin, thread-create. A thread is a channel: every message command takes a thread id (or its
// #name when it is active). Admin: channel-* (channel-move moves and orders channels and categories), layout-apply
// (a whole layout, one confirmation), role-create/edit/delete/add/remove, timeout, kick, ban, unban, message-delete,
// invite, webhook-create, webhook-delete. Destructive commands need --yes; --dry-run sends no change. Webhook URLs
// (they embed a token) are hidden unless --show-url, and so are signed attachment URLs. #general also finds a single
// #💬general (leading emoji and symbols ignored) and says so on stderr.
//
// Exit codes: 0 ok, 1 Discord or network error, 2 usage or missing token, 3 wait timed out, 4 confirmation (--yes)
// required, 130 interrupted.
package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/whirmill/loomatic/tools/discord/internal/discordbot"
)

func main() {
	// Ctrl-C ends the run like the Python's KeyboardInterrupt: requests and sleeps stop, a partial download is
	// removed, exit 130.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code := discordbot.Main(os.Args[1:], discordbot.Deps{Context: ctx})
	stop()
	os.Exit(code)
}
