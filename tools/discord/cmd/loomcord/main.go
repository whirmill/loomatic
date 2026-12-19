// Command loomcord (formerly discord-bot, #334) drives one Discord bot through the REST API v10 (no gateway, no daemon).
//
// Managed by loomatic (discord component); local edits are overwritten on sync. Installed as ~/.local/bin/loomcord and
// linked under its former name discord-bot for one release, it runs the same CLI under either name, showing the name it
// ran as in its usage, version line and messages; a first argument --as=<name> names it whatever the binary's name.
// Auth comes from DISCORD_BOT_TOKEN, or else from a literal export line of ~/.config/zsh/secrets.zsh (read, never run);
// the token is never printed.
// Reads: guilds, channels (a tree: categories in order), layout (the same as JSON), threads, read, wait, members,
// roles, webhooks, attachments (downloads from the CDN into an empty directory, without the token). Writes: send,
// edit, react, pin, unpin, thread-create. A thread is a channel: every message command takes a thread id (or its
// #name when it is active). Admin: channel-* (channel-move moves and orders channels and categories), layout-apply
// (a whole layout, one confirmation), role-create/edit/delete/add/remove, timeout, kick, ban, unban, message-delete,
// invite, webhook-create, webhook-delete. Destructive commands need --yes; --dry-run sends no change. Webhook URLs
// (they embed a token) are hidden unless --show-url, and so are signed attachment URLs. #general also finds a single
// #💬general (leading emoji and symbols ignored) and says so on stderr.
//
// Exit codes: 0 ok, 1 Discord or network error, 2 usage, missing token or an unknown command name, 3 wait timed out,
// 4 confirmation (--yes) required, 130 interrupted.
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

// run picks the command name from args[0] (or a first --as=<name>): loomcord or its former name discord-bot.
func run(ctx context.Context, args []string) int {
	name, argv := filepath.Base(args[0]), args[1:]
	if len(argv) > 0 && strings.HasPrefix(argv[0], "--as=") {
		name, argv = strings.TrimPrefix(argv[0], "--as="), argv[1:]
	}
	switch name {
	case discordbot.Name, discordbot.FormerName:
		return discordbot.Main(argv, discordbot.Deps{Prog: name, Context: ctx})
	}
	fmt.Fprintf(os.Stderr, "%s: unknown command name %q (expected %s, or its former name %s)\n", discordbot.Name,
		name, discordbot.Name, discordbot.FormerName)
	return discordbot.ExitUsage
}
