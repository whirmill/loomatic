// Command loomcord (formerly discord-bot, #334) drives one Discord bot through the REST API v10 (no gateway, no daemon).
//
// Managed by loomatic (discord component); local edits are overwritten on sync. Installed as ~/.local/bin/loomcord; a
// first argument --as=<name> names it whatever the binary's name. Its former name discord-bot (a link to it until
// v0.3.0) is refused as any unknown name (docs/cleanup.md, "Former command names").
// Auth comes from DISCORD_BOT_TOKEN, or else from a literal export line of ~/.config/zsh/secrets.zsh (read, never run);
// the token is never printed.
// Reads: guilds, channels (a tree: categories in order), layout (the same as JSON), threads, read, wait, watch (a
// long-running poller of one channel, #615: JSON out, a persistent cursor, loud exits), members, roles, webhooks,
// attachments (downloads from the CDN into an empty directory, without the token). Writes: send, edit, react, ack
// (👀, or --done: ✅ for 👀), watch --ack, pin, unpin, thread-create. A thread is a channel: every message command takes a thread id (or its
// #name when it is active). Admin: channel-* (channel-move moves and orders channels and categories), layout-apply
// (a whole layout, one confirmation), role-create/edit/delete/add/remove, timeout, kick, ban, unban, message-delete,
// invite, webhook-create, webhook-delete. Destructive commands need --yes; --dry-run sends no change. Webhook URLs
// (they embed a token) are hidden unless --show-url, and so are signed attachment URLs. #general also finds a single
// #💬general (leading emoji and symbols ignored) and says so on stderr.
//
// Exit codes: 0 ok, 1 Discord or network error, 2 usage, missing token or an unknown command name, 3 wait timed out,
// 4 confirmation (--yes) required, 130 interrupted; watch only: 5 HTTP 401, 6 HTTP 403, 7 malformed payload,
// 8 transient failures on 5 polls in a row, 9 --ack failed after the match was printed, 10 cursor file refused.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/tools/discord/internal/discordbot"
)

func main() {
	// Ctrl-C ends the run like the Python's KeyboardInterrupt: requests and sleeps stop, a partial download is
	// removed, exit 130.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code := run(ctx, os.Args)
	stop()
	os.Exit(code)
}

// run picks the command name from args[0] (or a first --as=<name>): loomcord, else a usage error.
func run(ctx context.Context, args []string) int {
	name, argv := filepath.Base(args[0]), args[1:]
	if len(argv) > 0 && strings.HasPrefix(argv[0], "--as=") {
		name, argv = strings.TrimPrefix(argv[0], "--as="), argv[1:]
	}
	if name == discordbot.Name {
		return discordbot.Main(argv, discordbot.Deps{Prog: name, Context: ctx})
	}
	fmt.Fprintf(os.Stderr, "%s: unknown command name %q (expected %s)\n", discordbot.Name, name, discordbot.Name)
	return discordbot.ExitUsage
}
