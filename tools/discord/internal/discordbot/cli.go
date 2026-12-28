// Package discordbot is the loomcord CLI (formerly discord-bot, #334): one Discord bot driven through the REST API v10
// (no gateway, no daemon), the port of the former Python discord_cli (removed by #305) with the same commands, flags, output, exit codes and messages.
//
// Auth comes from DISCORD_BOT_TOKEN, or else from a literal export line of ~/.config/zsh/secrets.zsh (read, never
// run); the token is never printed. Exit codes: 0 ok, 1 Discord or network error, 2 usage or missing token, 3 wait
// timed out, 4 confirmation (--yes) required; watch's own 5 to 10 (config.go: ExitAuth ... ExitCursor).
package discordbot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
)

// Args are the parsed command line (the Python's argparse namespace; one field per destination, a command's own
// default where two commands share a name).
type Args struct {
	Command                 string
	JSON, DryRun, Yes       bool
	Guild, Reason           string
	Channel, Name, File     string
	Text, Messages          []string
	Message, Emoji, Target  string
	Archived, ShowURL       bool
	ReadLimit, MembersLimit int
	After, Before, FromUser string
	Timeout                 string
	Out                     string
	AttachmentsMaxBytes     int64
	Types, Attach           []string
	SendMaxBytes            int64
	ReplyTo                 string
	AutoArchive             int
	Private                 bool
	Duration                string // typing --for
	CreateType              string
	Category, Topic         string
	Top, First, Last        bool
	SyncPerms               bool
	Show, Clear             bool
	Allow, Deny, Inherit    string
	Permissions, Color      string
	HoistFlag, MentionFlag  bool // role-create
	Hoist, Mentionable      bool // role-edit --[no-]hoist, --[no-]mentionable
	Grant, Revoke           string
	Position                int
	Above, Below            string
	Role, Member, User      string
	TimeoutDuration         string
	DeleteMessages          string
	Webhook                 string
	MaxAge                  string
	MaxUses                 int
	Temporary               bool
	CursorFile              string                 // watch
	MentionsBot             bool                   // watch
	RepliesToBot            bool                   // watch
	WatchFrom, Owners       []string               // watch --from, --owner (ids)
	Interval, MaxInterval   string                 // watch
	Heartbeat               string                 // watch
	Once                    bool                   // watch
	Ack                     string                 // watch --ack EMOJI
	Done                    bool                   // ack --done
	AckEmoji, DoneEmoji     string                 // ack --emoji, --done-emoji
	given                   map[string]*cli.Option // options whose Python default is None, by destination
}

// Given reports whether an option whose Python default is None was given (read --after/--before, send --max-bytes,
// role-edit's --name, --color, --permissions, --grant, --revoke, --[no-]hoist, --[no-]mentionable and --position).
func (a *Args) Given(dest string) bool {
	option, ok := a.given[dest]
	return ok && option.Given()
}

// buildParser declares the commands as the Python's build_parser does, in the same order (the help, the usage and
// argparse's "required" list follow it).
func buildParser(a *Args, prog string) *cli.Parser {
	a.given = map[string]*cli.Option{}
	p := cli.New(prog, "Drive the Discord bot through the REST API v10 (token: $DISCORD_BOT_TOKEN).")
	p.Epilog = "Destructive commands need --yes; --dry-run sends no change. " +
		"Exit codes: 1 error, 2 usage/token, 3 wait timeout, 4 needs --yes; watch: 5 HTTP 401, 6 HTTP 403, " +
		"7 malformed payload, 8 transient failures exhausted, 9 --ack failed (the match is printed), 10 cursor file " +
		"refused."
	p.CommandMetavar = "COMMAND"
	// Global flags work before or after the subcommand; a subcommand never resets them (one target each).
	common := func(parser *cli.Parser) {
		parser.Flag(&a.JSON, "JSON output (for agents)", "--json")
		parser.Flag(&a.DryRun, "print the change and send nothing", "--dry-run")
		parser.Flag(&a.Yes, "confirm a destructive change", "--yes")
		parser.String(&a.Guild, "server to resolve names in (required when a name is ambiguous)", "--guild").
			Metavar("NAME|ID")
		parser.String(&a.Reason, "audit-log reason (X-Audit-Log-Reason)", "--reason")
	}
	common(p)
	p.Version(prog + " " + Version)
	add := func(name, help string) *cli.Parser {
		sub := p.Command(name, help)
		sub.Description = help
		common(sub)
		return sub
	}
	textArgs := func(sub *cli.Parser) {
		sub.Args(&a.Text, "text", cli.Any, "message text")
		sub.String(&a.File, "read the message text (not an attachment) from a file (- for stdin)", "--file")
	}
	limits := make([]string, 100)
	for index := range limits {
		limits[index] = strconv.Itoa(index + 1)
	}

	add("guilds", "list the servers the bot is in")
	add("channels", "list channels (all servers, or --guild)")
	s := add("threads", "list active threads (of a channel, of --guild, or of every server)")
	s.Arg(&a.Channel, "channel", cli.Optional, "parent channel #name or id")
	s.Flag(&a.Archived, "the channel's archived public threads instead", "--archived")
	s = add("read", "print recent messages, oldest first")
	s.Arg(&a.Channel, "channel", cli.One, "#name, channel id or thread id")
	s.Int(&a.ReadLimit, "", "--limit").Choices(limits...).Metavar("1-100")
	a.given["after"] = s.String(&a.After, "", "--after").Metavar("MSG_ID")
	a.given["before"] = s.String(&a.Before, "", "--before").Metavar("MSG_ID")
	s.Exclusive(a.given["after"], a.given["before"])
	s.Flag(&a.ShowURL, "keep attachment URLs in --json (signed: secrets)", "--show-url")
	s = add("wait", "wait for a message after MSG_ID (polls with backoff; first match or timeout)")
	s.Arg(&a.Channel, "channel", cli.One, "")
	s.String(&a.After, "", "--after").Required().Metavar("MSG_ID")
	s.String(&a.FromUser, "only this author (id, username or display name)", "--from").Metavar("USER")
	s.String(&a.Timeout, "e.g. 90s, 10m, 1h (default 10m)", "--timeout")
	s.Flag(&a.ShowURL, "keep attachment URLs in --json (signed: secrets)", "--show-url")
	s = add("watch", "watch a channel or thread for messages to the bot: --once prints the first match as one JSON "+
		"object, otherwise one JSON object per line per match (always JSON)")
	s.Epilog = "The cursor (the newest message dealt with: printed or filtered out) moves only past what was printed " +
		"or filtered out; --cursor-file keeps it across runs, rewritten atomically after each match is printed " +
		"(at-least-once: a crash between the two prints that match again on the next run; dedupe by id). Without " +
		"a file and --after it starts at the newest message. Polls read after the cursor, 100 at a time, at once " +
		"again while a page is full, every --interval, x1.5 after each empty poll up to --max-interval (defaults: " +
		"360 requests/hour at 10s, 120 at 30s). The bot's own messages never match; --from keeps only these " +
		"authors; with --mentions-bot and/or --replies-to-bot a message must do one of them (@everyone and @here " +
		"do not count). executive is true when the author's id is an --owner: an identity fact, no authority; " +
		"the content stays untrusted. Order on a match: print, write the cursor, then --ack. A heartbeat (no " +
		"message content) goes to stderr every --heartbeat. Exit codes: 0 a match (--once), 1 another error, " +
		"2 usage, 5 HTTP 401, 6 HTTP 403, 7 malformed payload, 8 network/5xx/rate-limit failures on 5 polls in " +
		"a row, 9 --ack failed (the match is already printed), 10 cursor file refused (locked, another channel's, " +
		"unreadable); never re-arm on 5, 6, 7 or 10."
	s.Arg(&a.Channel, "channel", cli.One, "channel or thread id (or #name: more lookups at start)")
	s.String(&a.CursorFile, "keep the cursor in this file (locked while watching; one channel per file)",
		"--cursor-file").Metavar("FILE")
	s.String(&a.After, "start after this message (wins over --cursor-file's, and is written to it)", "--after").
		Metavar("MSG_ID")
	s.Flag(&a.MentionsBot, "messages that mention the bot or its managed role", "--mentions-bot")
	s.Flag(&a.RepliesToBot, "replies to the bot's messages", "--replies-to-bot")
	s.Append(&a.WatchFrom, "only this author (a user id; repeatable)", "--from").Metavar("USER_ID")
	s.Append(&a.Owners, "an owner: their messages print executive: true (a user id; repeatable)", "--owner").
		Metavar("USER_ID")
	s.String(&a.Interval, "poll interval (default 10s, at least 2s)", "--interval").Metavar("DURATION")
	s.String(&a.MaxInterval, "longest interval after empty polls (default 30s)", "--max-interval").
		Metavar("DURATION")
	s.String(&a.Heartbeat, "stderr heartbeat interval (default 5m)", "--heartbeat").Metavar("DURATION")
	s.Flag(&a.Once, "exit 0 after printing the first match", "--once")
	s.String(&a.Ack, "react with this emoji on each match, after printing it (a write: only on request)",
		"--ack").Metavar("EMOJI")
	s = add("ack", "mark a message with the bot's reaction (default 👀); --done swaps it for ✅")
	s.Arg(&a.Channel, "channel", cli.One, "")
	s.Arg(&a.Message, "message", cli.One, "").Metavar("MSG_ID")
	s.Flag(&a.Done, "add --done-emoji, then remove the bot's --emoji", "--done")
	s.String(&a.AckEmoji, "the working reaction (default 👀)", "--emoji").Metavar("EMOJI")
	s.String(&a.DoneEmoji, "the finished reaction (default ✅)", "--done-emoji").Metavar("EMOJI")
	s = add("members", "list server members (needs the Server Members intent)")
	s.Int(&a.MembersLimit, "", "--limit")
	add("roles", "list server roles")
	s = add("webhooks", "list webhooks of a channel, or of the --guild (URLs hidden)")
	s.Arg(&a.Channel, "channel", cli.Optional, "#name or id (default: every webhook of --guild)")
	s.Flag(&a.ShowURL, "print the webhook URLs (secrets: only when asked)", "--show-url")
	s = add("attachments", "download messages' attachments from Discord's CDN into a new or empty --out directory")
	s.Arg(&a.Channel, "channel", cli.One, "#name, channel id or thread id")
	s.Args(&a.Messages, "messages", cli.Some, "").Metavar("MSG_ID")
	s.String(&a.Out, "created with mode 700 when missing; must be empty", "--out").Required().Metavar("DIR")
	cli.Func(s, &a.AttachmentsMaxBytes, parseSize, "largest file to save, e.g. 500k, 8m (default 25m)", "--max-bytes").
		Metavar("N")
	s.Append(&a.Types, "only these content types, e.g. image/* (repeatable)", "--type").Metavar("PATTERN")
	s.Flag(&a.ShowURL, "also print the signed CDN URLs (secrets)", "--show-url")

	s = add("send", "send a message, optionally with files (only on the user's explicit request)")
	s.Arg(&a.Channel, "channel", cli.One, "")
	textArgs(s)
	s.String(&a.ReplyTo, "", "--reply-to").Metavar("MSG_ID")
	s.Append(&a.Attach, fmt.Sprintf("attach this file (repeatable, at most %d; the text is then optional). "+
		"Not --file, which reads the message text", maxAttachments), "--attach").Metavar("FILE")
	a.given["send_max_bytes"] = cli.Func(s, &a.SendMaxBytes, parseSize, "largest --attach file, e.g. 8m, 50m "+
		"(default: the server's limit by boost tier, 20 MiB without boosts, 50 MiB at tier 2, 100 MiB at tier 3)",
		"--max-bytes").Metavar("N")
	s.Flag(&a.ShowURL, "keep attachment URLs in --json (signed: secrets)", "--show-url")
	s = add("thread-create", "start a thread on a message (--message) or a public thread in a channel")
	s.Arg(&a.Channel, "channel", cli.One, "parent channel #name or id")
	s.Arg(&a.Name, "name", cli.One, "")
	s.String(&a.Message, "start the thread on this message", "--message").Metavar("MSG_ID")
	s.Int(&a.AutoArchive, "archive after this many idle minutes: 60, 1440, 4320 or 10080", "--auto-archive").
		Choices(archiveMinutes...).Metavar("MINUTES")
	s.Flag(&a.Private, "a private thread (without --message only)", "--private")
	s = add("edit", "edit one of the bot's messages")
	s.Arg(&a.Channel, "channel", cli.One, "")
	s.Arg(&a.Message, "message", cli.One, "").Metavar("MSG_ID")
	textArgs(s)
	for _, command := range [][2]string{{"react", "add the bot's reaction (unicode emoji or name:id)"},
		{"unreact", "remove the bot's own reaction (unicode emoji or name:id)"}} {
		s = add(command[0], command[1])
		s.Arg(&a.Channel, "channel", cli.One, "")
		s.Arg(&a.Message, "message", cli.One, "").Metavar("MSG_ID")
		s.Arg(&a.Emoji, "emoji", cli.One, "")
	}
	s = add("typing", "show the bot as typing in a channel or thread (Discord shows it about 10 s; "+
		"--for keeps it up until the bot posts there)")
	s.Arg(&a.Channel, "channel", cli.One, "")
	s.String(&a.Duration, "keep typing up to this long, e.g. 90s, 5m (at most 15m); ends when the bot posts in the "+
		"channel (run it in the background, then send)", "--for").Metavar("DURATION")
	for _, name := range []string{"pin", "unpin"} {
		s = add(name, name+" a message")
		s.Arg(&a.Channel, "channel", cli.One, "")
		s.Arg(&a.Message, "message", cli.One, "").Metavar("MSG_ID")
	}

	s = add("channel-create", "create a channel")
	s.Arg(&a.Name, "name", cli.One, "")
	s.String(&a.CreateType, "", "--type").Choices(createTypeNames...)
	s.String(&a.Category, "", "--category").Metavar("NAME|ID")
	s.String(&a.Topic, "", "--topic")
	s = add("channel-rename", "rename a channel")
	s.Arg(&a.Channel, "channel", cli.One, "")
	s.Arg(&a.Name, "name", cli.One, "")
	s = add("channel-move", "move a channel into a category or reorder it, or reorder a category "+
		"(needs --yes with --sync-perms)")
	s.Arg(&a.Channel, "channel", cli.One, "#name or id of a channel or category (not a thread)")
	s.Exclusive(s.String(&a.Category, "move it into this category", "--category").Metavar("NAME|ID"),
		s.Flag(&a.Top, "move it out of its category, to the top", "--top"))
	s.Exclusive(
		s.String(&a.Before, "put it right before this sibling (its category by default)", "--before").
			Metavar("CHANNEL"),
		s.String(&a.After, "put it right after this sibling (its category by default)", "--after").Metavar("CHANNEL"),
		s.Flag(&a.First, "first in its new place", "--first"),
		s.Flag(&a.Last, "last in its new place (the default when it changes category)", "--last"))
	s.Flag(&a.SyncPerms, "replace its permission overwrites with its category's (needs --yes)", "--sync-perms")
	add("layout", "print the --guild's layout as JSON: categories in order with their channels (layout-apply's input)")
	s = add("layout-apply", "rearrange categories and channels as a layout file says (needs --yes)")
	s.Arg(&a.File, "file", cli.One, "JSON from 'loomcord layout' with the order changed (- for stdin)")
	s = add("channel-delete", "delete a channel (needs --yes)")
	s.Arg(&a.Channel, "channel", cli.One, "")
	s = add("channel-perms", "show a channel's permission overwrites (--show), or set a role's or member's "+
		"(needs --yes)")
	s.Arg(&a.Channel, "channel", cli.One, "#name or id (with --show also a category or forum)")
	s.Arg(&a.Target, "target", cli.Optional, "role, member or @everyone (not with --show)")
	s.Flag(&a.Show, "print every overwrite and whether the channel is synced", "--show")
	s.String(&a.Allow, "permissions to allow, e.g. view_channel,send_messages", "--allow")
	s.String(&a.Deny, "permissions to deny", "--deny")
	s.String(&a.Inherit, "permissions to reset to inherited", "--inherit")
	s.Flag(&a.Clear, "remove the whole overwrite", "--clear")
	s = add("role-create", "create a role (needs --yes when it grants permissions)")
	s.Arg(&a.Name, "name", cli.One, "")
	s.String(&a.Permissions, "e.g. manage_messages,kick_members", "--permissions")
	s.String(&a.Color, "hex, e.g. #5865f2", "--color")
	s.Flag(&a.HoistFlag, "", "--hoist")
	s.Flag(&a.MentionFlag, "", "--mentionable")
	s = add("role-edit", "change a role's name, color, permissions, flags or place "+
		"(needs --yes for permissions or a move)")
	s.Arg(&a.Role, "role", cli.One, "")
	a.given["name"] = s.String(&a.Name, "", "--name")
	a.given["color"] = s.String(&a.Color, "hex, e.g. #5865f2", "--color")
	a.given["permissions"] = s.String(&a.Permissions, "replace the whole permission set (empty string for none)",
		"--permissions")
	a.given["grant"] = s.String(&a.Grant, "permissions to add, e.g. manage_messages", "--grant")
	a.given["revoke"] = s.String(&a.Revoke, "permissions to remove", "--revoke")
	a.given["hoist"] = s.BooleanOptional(&a.Hoist, "show separately in the member list", "--hoist")
	a.given["mentionable"] = s.BooleanOptional(&a.Mentionable, "", "--mentionable")
	a.given["position"] = s.Int(&a.Position, "move the role to this position (1 = just above @everyone)", "--position")
	s.Exclusive(a.given["position"],
		s.String(&a.Above, "move the role right above this one", "--above").Metavar("ROLE"),
		s.String(&a.Below, "move the role right below this one", "--below").Metavar("ROLE"))
	s = add("role-delete", "delete a role (needs --yes)")
	s.Arg(&a.Role, "role", cli.One, "")
	for _, command := range [][2]string{{"role-add", "give a member a role"}, {"role-remove", "take a role from a member"}} {
		s = add(command[0], command[1]+" (needs --yes)")
		s.Arg(&a.Member, "member", cli.One, "")
		s.Arg(&a.Role, "role", cli.One, "")
	}
	s = add("timeout", "time a member out (needs --yes)")
	s.Arg(&a.Member, "member", cli.One, "")
	s.String(&a.TimeoutDuration, "up to 28d (default 10m)", "--duration")
	s.Flag(&a.Clear, "end the timeout", "--clear")
	s = add("kick", "kick a member (needs --yes)")
	s.Arg(&a.Member, "member", cli.One, "")
	s = add("ban", "ban a member (needs --yes)")
	s.Arg(&a.Member, "member", cli.One, "")
	s.String(&a.DeleteMessages, "also delete their messages of the last DURATION (max 7d)", "--delete-messages").
		Metavar("DURATION")
	s = add("unban", "lift a ban")
	s.Arg(&a.User, "user", cli.One, "").Metavar("USER_ID")
	s = add("message-delete", "delete one message, or 2-100 in bulk (needs --yes)")
	s.Arg(&a.Channel, "channel", cli.One, "")
	s.Args(&a.Messages, "messages", cli.Some, "").Metavar("MSG_ID")
	s = add("webhook-create", "create an incoming webhook in a channel (URL hidden unless --show-url)")
	s.Arg(&a.Channel, "channel", cli.One, "")
	s.Arg(&a.Name, "name", cli.One, "")
	s.Flag(&a.ShowURL, "print the new webhook's URL (a secret)", "--show-url")
	s = add("webhook-delete", "delete a webhook by id or exact name (needs --yes)")
	s.Arg(&a.Webhook, "webhook", cli.One, "id, or name within --guild").Metavar("WEBHOOK")
	s = add("invite", "create an invite to a channel")
	s.Arg(&a.Channel, "channel", cli.One, "")
	s.String(&a.MaxAge, "expiry, 0 for never (default 1d)", "--max-age")
	s.Int(&a.MaxUses, "", "--max-uses")
	s.Flag(&a.Temporary, "", "--temporary")
	return p
}

// newArgs are the defaults of every destination.
func newArgs() *Args {
	return &Args{ReadLimit: 20, MembersLimit: 100, Timeout: "10m", AttachmentsMaxBytes: DefaultMaxBytes,
		CreateType: "text", TimeoutDuration: "10m", MaxAge: "1d", Interval: "10s", MaxInterval: "30s",
		Heartbeat: "5m", AckEmoji: "👀", DoneEmoji: "✅"}
}

var commands = map[string]func(*App) error{
	"guilds": (*App).cmdGuilds, "channels": (*App).cmdChannels, "read": (*App).cmdRead, "wait": (*App).cmdWait,
	"members": (*App).cmdMembers, "roles": (*App).cmdRoles, "send": (*App).cmdSend, "edit": (*App).cmdEdit,
	"react": (*App).cmdReact, "unreact": (*App).cmdReact, "typing": (*App).cmdTyping, "pin": (*App).cmdPin,
	"unpin": (*App).cmdPin, "channel-create": (*App).cmdChannelCreate, "channel-rename": (*App).cmdChannelRename,
	"channel-delete": (*App).cmdChannelDelete, "channel-perms": (*App).cmdChannelPerms,
	"channel-move": (*App).cmdChannelMove, "layout": (*App).cmdLayout, "layout-apply": (*App).cmdLayoutApply,
	"role-create": (*App).cmdRoleCreate, "role-edit": (*App).cmdRoleEdit, "role-delete": (*App).cmdRoleDelete,
	"role-add": (*App).cmdRoleAssign, "role-remove": (*App).cmdRoleAssign, "timeout": (*App).cmdTimeout,
	"kick": (*App).cmdKick, "ban": (*App).cmdBan, "unban": (*App).cmdUnban,
	"message-delete": (*App).cmdMessageDelete, "invite": (*App).cmdInvite, "webhooks": (*App).cmdWebhooks,
	"threads": (*App).cmdThreads, "thread-create": (*App).cmdThreadCreate, "attachments": (*App).cmdAttachments,
	"webhook-create": (*App).cmdWebhookCreate, "webhook-delete": (*App).cmdWebhookDelete,
	"watch": (*App).cmdWatch, "ack": (*App).cmdAck,
}

// Deps are what a run touches outside itself; Main fills what is left zero with the real ones.
type Deps struct {
	Prog      string // the name its usage, version line and messages show (the name it ran as); empty: Name
	Context   context.Context
	Environ   func(string) (string, bool) // os.LookupEnv
	API       string                      // the API base URL (API)
	Transport Transport
	Fetch     Fetch
	Sleep     func(seconds float64) error // returns the context's error when it ends first
	Clock     func() float64              // a monotonic clock, in seconds
	Now       func() time.Time            // the wall clock
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
}

func (d *Deps) fill() {
	if d.Prog == "" {
		d.Prog = Name
	}
	if d.Context == nil {
		d.Context = context.Background()
	}
	if d.Environ == nil {
		d.Environ = os.LookupEnv
	}
	if d.API == "" {
		d.API = API
	}
	if d.Transport == nil {
		d.Transport = HTTPTransport(nil)
	}
	if d.Fetch == nil {
		d.Fetch = HTTPFetch(nil)
	}
	if d.Clock == nil {
		start := time.Now()
		d.Clock = func() float64 { return time.Since(start).Seconds() }
	}
	if d.Sleep == nil {
		ctx := d.Context
		d.Sleep = func(seconds float64) error {
			if seconds <= 0 {
				return ctx.Err()
			}
			timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
			defer timer.Stop()
			select {
			case <-timer.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Stdin == nil {
		d.Stdin = os.Stdin
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
}

// Main runs loomcord (deps.Prog: the name it ran as) with argv (without the program name) and returns its exit code.
func Main(argv []string, deps Deps) (code int) {
	deps.fill()
	out, errOut, prog := deps.Stdout, deps.Stderr, deps.Prog
	token, _ := deps.Environ(TokenEnv)
	token = strip(token)
	redact := func(text string) string {
		if token == "" {
			return text
		}
		return strings.ReplaceAll(text, token, "***")
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			unexpected, ok := recovered.(*Unexpected)
			if !ok {
				panic(recovered)
			}
			fmt.Fprintf(errOut, "%s: unexpected %s: %s\n", prog, unexpected.Kind, redact(unexpected.Message))
			code = ExitError
		}
	}()
	args := newArgs()
	parser := buildParser(args, deps.Prog)
	parser.Stdout, parser.Stderr = out, errOut
	if status, ok := parser.Run(argv); !ok {
		return status
	}
	args.Command = parser.Chosen().Name()
	if token == "" { // a shell started before the token was added: read the file (never run it)
		home, _ := deps.Environ("HOME")
		token = TokenFromSecrets(home)
	}
	if token == "" {
		fmt.Fprintf(errOut, "%s: %s\n", prog, redact(fmt.Sprintf("%s is not set and ~/%s has no literal export "+
			"%s='...' line; add one there. If it is already there, this shell predates it (an inherited "+
			"ZSH_SECRETS_CONFIG_LOADED makes secrets.zsh return early): open a new shell (docs/discord.md)",
			TokenEnv, SecretsFile, TokenEnv)))
		return ExitUsage
	}
	client := newClient(deps.Context, token, deps.API, deps.Transport, deps.Sleep, deps.Clock)
	client.onNote = func(text string) { fmt.Fprintf(errOut, "%s: %s\n", prog, redact(text)) }
	app := &App{ctx: deps.Context, args: args, client: client, out: out, stdin: deps.Stdin, fetch: deps.Fetch,
		now: deps.Now}
	err := commands[args.Command](app)
	var usage *UsageError
	var timeout *WaitTimeout
	var discord *DiscordError
	var unexpected *Unexpected
	var watch *WatchError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &watch):
		fmt.Fprintf(errOut, "%s: error: %s\n", prog, redact(watch.Message))
		return watch.Code
	case errors.As(err, &usage):
		fmt.Fprintf(errOut, "%s: %s\n", prog, redact(usage.Message))
		return ExitUsage
	case errors.Is(err, errConfirmationRequired):
		return ExitConfirm
	case errors.As(err, &timeout):
		fmt.Fprintf(errOut, "%s: %s\n", prog, redact(timeout.Message))
		return ExitTimeout
	case errors.As(err, &discord):
		fmt.Fprintf(errOut, "%s: error: %s\n", prog, redact(discord.Message))
		return ExitError
	case errors.Is(err, context.Canceled):
		return 130 // Ctrl-C, as the Python's KeyboardInterrupt
	case errors.As(err, &unexpected):
		fmt.Fprintf(errOut, "%s: unexpected %s: %s\n", prog, unexpected.Kind, redact(unexpected.Message))
		return ExitError
	}
	// No stack trace: it could carry request state.
	fmt.Fprintf(errOut, "%s: unexpected error: %s\n", prog, redact(err.Error()))
	return ExitError
}
