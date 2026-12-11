"""Errors and what they exit with."""
from __future__ import annotations



class DiscordError(Exception):
    """A Discord or network failure; its text never holds the token (main redacts it anyway)."""


class UsageError(Exception):
    """Bad input: ambiguous or unknown names, oversized messages, missing arguments."""


class ConfirmationRequired(Exception):
    """A destructive change without --yes."""


class WaitTimeout(Exception):
    """wait ended without a matching message."""
