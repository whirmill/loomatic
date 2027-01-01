package lane

import (
	"errors"
	"fmt"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// errKind tells the LaneError subclasses of mux_lane/errors.py apart.
type errKind int

const (
	plainError      errKind = iota
	unreachableErr          // the lane's machine does not answer over SSH
	lockBusyErr             // the state lock stayed held past its timeout (never a lane result)
	loginFailedErr          // the harness's own login check reported no usable login
	startupErr              // the harness came up on an error before any prompt (Detail)
	startupQuotaErr         // a start rolled back on its harness's quota or credit error (Reason)
)

// LaneError is a step that needs the coordinator: its message and exit code (mux_lane.errors.LaneError and its
// subclasses, by Kind). MuxCode is the multiplexer's code when a provider call failed (mux_provider.code_of).
type LaneError struct {
	Message string
	Code    int
	Kind    errKind
	Detail  string // StartupError's
	Reason  string // StartupQuota's
	MuxCode string
	HasMux  bool
	Status  int // a RexError's rex exit status (backend_rex.go)
	// NotRun: a forwarded call proved its target never ran the command (no SSH session, no `lane` there, another
	// interface): a forwarded start then drops its pending pointer (#407).
	NotRun bool
	// Terminal: a forwarded start's validation refusal (#650): its trailer says `terminal: true` and never `created:
	// false`, so no caller moves the start to another machine on it.
	Terminal bool
}

// rexError is backend_rex.RexError(message, status, code): code defaults to agent_not_found for NOT_FOUND, else
// "exit <status>".
func rexError(message string, status int, code string) *LaneError {
	if code == "" {
		if status == 3 {
			code = "agent_not_found"
		} else {
			code = fmt.Sprintf("exit %d", status)
		}
	}
	return &LaneError{Message: message, Code: 1, MuxCode: code, HasMux: true, Status: status}
}

// rexStatus is a failure's rex status (1 for one that is no RexError, as the Python's default).
func rexStatus(err error) int {
	if lane := asLane(err); lane != nil && lane.Status != 0 {
		return lane.Status
	}
	return 1
}

func (e *LaneError) Error() string { return e.Message }

// Fail is LaneError(message) with exit 1.
func Fail(format string, args ...any) *LaneError {
	return &LaneError{Message: fmt.Sprintf(format, args...), Code: 1}
}

// FailCode is LaneError(message, code).
func FailCode(code int, format string, args ...any) *LaneError {
	return &LaneError{Message: fmt.Sprintf(format, args...), Code: code}
}

// Unreachable is errors.Unreachable(message).
func Unreachable(message string) *LaneError {
	return &LaneError{Message: message, Code: 1, Kind: unreachableErr}
}

// LockBusy is errors.StateLockBusy(message).
func LockBusy(message string) *LaneError {
	if message == "" {
		message = "state lock busy (not a lane result)"
	}
	return &LaneError{Message: message, Code: 1, Kind: lockBusyErr}
}

// LoginFailed is errors.LoginFailed(message).
func LoginFailed(message string) *LaneError {
	return &LaneError{Message: message, Code: 1, Kind: loginFailedErr}
}

// StartupError is errors.StartupError(name, detail).
func StartupError(name, detail string) *LaneError {
	return &LaneError{Message: fmt.Sprintf("%s: its harness shows an error at startup: %s", name, cut(detail, 300)),
		Code: 1, Kind: startupErr, Detail: detail}
}

// StartupQuota is errors.StartupQuota(message, reason).
func StartupQuota(message, reason string) *LaneError {
	return &LaneError{Message: message, Code: 1, Kind: startupQuotaErr, Reason: reason}
}

// asLane is err as a LaneError when it is one, or a provider failure (the lane engine's error factory makes every
// provider failure a LaneError, exit 1, with the multiplexer's code); nil for anything else.
func asLane(err error) *LaneError {
	if err == nil {
		return nil
	}
	var lane *LaneError
	if errors.As(err, &lane) {
		return lane
	}
	var failure *provider.Error
	if errors.As(err, &failure) {
		code, has := provider.CodeOf(failure)
		return &LaneError{Message: failure.Message, Code: 1, MuxCode: code, HasMux: has}
	}
	return nil
}

// isLane is `except LaneError`.
func isLane(err error) bool { return asLane(err) != nil }

// isKind is `except <subclass>`.
func isKind(err error, kind errKind) bool {
	lane := asLane(err)
	return lane != nil && lane.Kind == kind
}

// eventsUnavailable is `except EventsUnavailable`: a provider failure coded events_unavailable, or one of ours.
func eventsUnavailable(err error) bool {
	if err == nil {
		return false
	}
	var events *eventsError
	if errors.As(err, &events) {
		return true
	}
	code, ok := provider.CodeOf(err)
	return ok && code == provider.EventsUnavailable
}

// eventsError is the lane engine's EventsUnavailable raised by its own code (provider_error with that code).
type eventsError struct{ Message string }

func (e *eventsError) Error() string { return e.Message }

// muxCode is mux_provider.code_of(error): the multiplexer's code a failure carries.
func muxCode(err error) (string, bool) {
	if lane := asLane(err); lane != nil {
		return lane.MuxCode, lane.HasMux
	}
	return provider.CodeOf(err)
}

// cut is text[:n] by code points.
func cut(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[:n])
}

// tail is text[-n:] by code points.
func tail(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[len(runes)-n:])
}
