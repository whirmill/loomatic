package discordbot

import "regexp"

// Constants of the Python CLI's config module (discord_cli/config.py, removed by #305).
const (
	// Name is the command (#334; discord-bot until v0.3.0, a name loomcord refuses since v0.4.0: docs/cleanup.md).
	Name      = "loomcord"
	Version   = "1.5.0"
	API       = "https://discord.com/api/v10"
	UserAgent = "DiscordBot (https://discord.com/developers/docs, " + Version + ")" // Discord's bot form, nothing personal
	TokenEnv  = "DISCORD_BOT_TOKEN"

	maxRateLimitRetries = 5
	maxRateLimitWait    = 60.0
	maxServerRetries    = 3
	messageLimit        = 2000

	ExitError   = 1
	ExitUsage   = 2
	ExitTimeout = 3
	ExitConfirm = 4
	// watch's own exit codes (#615): a recipe re-arms on none of 5, 6, 7 and 10.
	ExitAuth       = 5  // HTTP 401: the token is invalid or revoked
	ExitPermission = 6  // HTTP 403: a missing permission or intent
	ExitMalformed  = 7  // a payload that is not what Discord documents (shape, element or id type, not JSON)
	ExitTransient  = 8  // network errors, 5xx or rate limits on watchMaxFailures polls in a row
	ExitAck        = 9  // --ack failed after the match was printed and the cursor written
	ExitCursor     = 10 // the cursor file is locked by another watcher, of another channel, unreadable or unwritable

	categoryLimit = 50 // channels per category (Discord)
	// DefaultMaxBytes is attachments' default --max-bytes.
	DefaultMaxBytes = 25 * 1024 * 1024
	maxAttachments  = 10
	// Typing: Discord shows the indicator about 10 s (or until the bot posts); typing --for refreshes it.
	typingRefresh    = 8.0
	typingMax        = 15 * 60.0
	discordEpochMS   = 1420070400000
	apiTimeout       = 30 // seconds, per socket operation (an API request's)
	downloadTimeout  = 30 // seconds, per socket operation
	downloadDeadline = 300.0
	downloadChunk    = 64 * 1024
	maxFilename      = 120
	// SecretsFile is the token's fallback, relative to HOME; read, never run.
	SecretsFile = ".config/zsh/secrets.zsh"
)

var channelTypes = map[int64]string{0: "text", 2: "voice", 4: "category", 5: "announcement",
	10: "announcement thread", 11: "public thread", 12: "private thread", 13: "stage", 15: "forum", 16: "media"}

var threadTypes = typeSet(10, 11, 12)

var archiveMinutes = []string{"60", "1440", "4320", "10080"}

// createTypes are channel-create's --type choices (sorted, as the Python sorts them for argparse).
var createTypes = map[string]int{"text": 0, "voice": 2, "category": 4, "announcement": 5, "forum": 15, "stage": 13}

var createTypeNames = []string{"announcement", "category", "forum", "stage", "text", "voice"}

var systemMessages = map[int64]string{6: "pinned a message", 7: "joined the server", 8: "boosted the server",
	18: "started a thread", 21: "thread starter message", 46: "poll result"}

// messageChannelTypes are the channels a name like #general can mean (messages live there).
var messageChannelTypes = typeSet(0, 2, 5, 13)

// placeableTypes are the channels a layout places: everything but threads; voice and stage sort after text.
var placeableTypes = typeSet(0, 2, 4, 5, 13, 15, 16)

var voiceTypes = typeSet(2, 13)

var categoryTypes = typeSet(4)

// snowflake is config.SNOWFLAKE (\d is any Unicode decimal digit in Python).
var snowflake = regexp.MustCompile(`^\p{Nd}{15,21}$`)

// cdnHosts: attachments download only from Discord's CDN, never with the bot token.
var cdnHosts = []string{"cdn.discordapp.com", "media.discordapp.net"}

// uploadLimits: Discord checks each file against the server's limit, which its boost tier raises (20 MiB without
// boosts, 50 and 100 MiB at tiers 2 and 3). 10 files per message.
var uploadLimits = map[int64]int64{0: 20 << 20, 1: 20 << 20, 2: 50 << 20, 3: 100 << 20}

// tokenLine: only a literal assignment; anything with $, ` or \ (expansion, substitution) is ignored.
var tokenLine = regexp.MustCompile(`^\s*export\s+DISCORD_BOT_TOKEN=(?:'([^'$` + "`" + `\\]*)'|"([^"$` + "`" +
	`\\]*)")\s*(?:#.*)?$`)

var tokenExport = regexp.MustCompile(`^\s*export\s+DISCORD_BOT_TOKEN=`)

// types is a set of channel types.
type types map[int64]bool

func typeSet(values ...int64) types {
	set := types{}
	for _, value := range values {
		set[value] = true
	}
	return set
}

func (t types) has(value any) bool {
	number, ok := asInt(value)
	return ok && t[number]
}

func (t types) equal(other types) bool {
	if len(t) != len(other) {
		return false
	}
	for key := range t {
		if !other[key] {
			return false
		}
	}
	return true
}

func (t types) without(value int64) types {
	set := types{}
	for key := range t {
		if key != value {
			set[key] = true
		}
	}
	return set
}
