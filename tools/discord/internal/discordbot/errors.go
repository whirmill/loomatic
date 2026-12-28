package discordbot

import "errors"

// DiscordError is a Discord or network failure (exit 1); its text never holds the token (Main redacts it anyway).
// Status is the HTTP status of an HTTP error (429 for an exhausted rate limit; 0 below HTTP), Malformed a 2xx answer
// that is not JSON: watch tells them apart (its own exit codes), every other command exits 1.
type DiscordError struct {
	Message   string
	Status    int
	Malformed bool
}

func (e *DiscordError) Error() string { return e.Message }

// UsageError is bad input: ambiguous or unknown names, oversized messages, missing arguments (exit 2).
type UsageError struct{ Message string }

func (e *UsageError) Error() string { return e.Message }

// WaitTimeout is wait ending without a matching message (exit 3).
type WaitTimeout struct{ Message string }

func (e *WaitTimeout) Error() string { return e.Message }

// errConfirmationRequired is a destructive change without --yes (exit 4; the refusal is already printed).
var errConfirmationRequired = errors.New("confirmation required")

// Unexpected is what the Python would have raised as another exception (a malformed response, an unreadable value):
// Main prints "unexpected <Kind>: <Message>" and exits 1.
type Unexpected struct{ Kind, Message string }

func (e *Unexpected) Error() string { return e.Kind + ": " + e.Message }

func discordError(message string) error { return &DiscordError{Message: message} }

func usageError(message string) error { return &UsageError{message} }
