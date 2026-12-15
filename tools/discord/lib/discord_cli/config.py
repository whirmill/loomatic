"""Constants."""
from __future__ import annotations

import re

VERSION = "1.4.0"
API = "https://discord.com/api/v10"
# Discord's required bot User-Agent form; a generic URL, nothing personal.
USER_AGENT = f"DiscordBot (https://discord.com/developers/docs, {VERSION})"
TOKEN_ENV = "DISCORD_BOT_TOKEN"
MAX_RATE_LIMIT_RETRIES = 5
MAX_RATE_LIMIT_WAIT_S = 60.0
MAX_SERVER_RETRIES = 3
MESSAGE_LIMIT = 2000
EXIT_ERROR, EXIT_USAGE, EXIT_TIMEOUT, EXIT_CONFIRM = 1, 2, 3, 4
CHANNEL_TYPES = {0: "text", 2: "voice", 4: "category", 5: "announcement", 10: "announcement thread",
                 11: "public thread", 12: "private thread", 13: "stage", 15: "forum", 16: "media"}
THREAD_TYPES = {10, 11, 12}
ARCHIVE_MINUTES = (60, 1440, 4320, 10080)
CREATE_TYPES = {"text": 0, "voice": 2, "category": 4, "announcement": 5, "forum": 15, "stage": 13}
SYSTEM_MESSAGES = {6: "pinned a message", 7: "joined the server", 8: "boosted the server", 18: "started a thread",
                   21: "thread starter message", 46: "poll result"}
# Channels a name like #general can mean (messages live there).
MESSAGE_CHANNEL_TYPES = {0, 2, 5, 13}
# Channels a layout places: everything but threads; voice and stage sort after text-like siblings.
PLACEABLE_TYPES = {0, 2, 4, 5, 13, 15, 16}
VOICE_TYPES = {2, 13}
CATEGORY_LIMIT = 50  # channels per category (Discord)
SNOWFLAKE = re.compile(r"\d{15,21}")
# Attachments download only from Discord's CDN, never with the bot token.
CDN_HOSTS = frozenset({"cdn.discordapp.com", "media.discordapp.net"})
DEFAULT_MAX_BYTES = 25 * 1024 * 1024
# Uploads: Discord checks each file against the server's limit, which its boost tier raises (20 MiB
# without boosts, per the API reference and a live test; 50 and 100 MiB at tiers 2 and 3, per Discord's
# boost help). 10 files per message.
UPLOAD_LIMITS = {0: 20 * 1024 * 1024, 1: 20 * 1024 * 1024, 2: 50 * 1024 * 1024, 3: 100 * 1024 * 1024}
MAX_ATTACHMENTS = 10
# Typing: Discord shows the indicator for about 10 s (or until the bot posts); typing --for refreshes it.
TYPING_REFRESH_S = 8.0
TYPING_MAX_S = 15 * 60.0
DISCORD_EPOCH_MS = 1420070400000
DOWNLOAD_TIMEOUT_S = 30
DOWNLOAD_DEADLINE_S = 300.0
DOWNLOAD_CHUNK = 64 * 1024
MAX_FILENAME = 120
SECRETS_FILE = ".config/zsh/secrets.zsh"
# Only a literal assignment; anything with $, ` or \ (expansion, substitution) is ignored.
TOKEN_LINE = re.compile(r"""\s*export\s+DISCORD_BOT_TOKEN=(?:'([^'$`\\]*)'|"([^"$`\\]*)")\s*(?:#.*)?""")
