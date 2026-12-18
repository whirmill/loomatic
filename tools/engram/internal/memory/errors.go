package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// ValueError is the Python's ValueError raised by the CLI's own validation: its message is safe to show and Main
// prints it as {"error": message}.
type ValueError struct{ Message string }

func (e *ValueError) Error() string { return e.Message }

func valueError(format string, args ...any) error {
	if len(args) == 0 {
		return &ValueError{Message: format}
	}
	return &ValueError{Message: fmt.Sprintf(format, args...)}
}

// PyError is another exception the Python would raise, by its class name (FileNotFoundError, OperationalError,
// JSONDecodeError, TimeoutExpired, KeyError, ...): its details are never shown, only, where the Python names it, the
// class ("<Kind>; details suppressed").
type PyError struct {
	Kind string
	Err  error
}

func (e *PyError) Error() string { return e.Err.Error() }
func (e *PyError) Unwrap() error { return e.Err }

// catch runs fn as a Python try block whose `except Exception` handles what fn raises: a *PyError panic (an
// exception the Python would raise there) comes back as fn's error; any other panic goes on.
func catch(fn func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			py, ok := recovered.(*PyError)
			if !ok {
				panic(recovered)
			}
			err = py
		}
	}()
	return fn()
}

func pyError(kind string, err error) error { return &PyError{Kind: kind, Err: err} }

func pyErrorf(kind, format string, args ...any) error {
	return &PyError{Kind: kind, Err: fmt.Errorf(format, args...)}
}

// isValueError is `type(error) is ValueError`: the CLI's own messages, not a subclass's (JSONDecodeError).
func isValueError(err error) bool {
	var value *ValueError
	return errors.As(err, &value)
}

// kindOf is type(error).__name__ of the exception the Python would have raised for err.
func kindOf(err error) string {
	var value *ValueError
	var py *PyError
	switch {
	case errors.As(err, &value):
		return "ValueError"
	case errors.As(err, &py):
		return py.Kind
	}
	var syntax *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &syntax) || errors.As(err, &typeErr) {
		return "JSONDecodeError"
	}
	var execErr *exec.Error
	if errors.As(err, &execErr) {
		return "FileNotFoundError"
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.ENOENT:
			return "FileNotFoundError"
		case syscall.EEXIST:
			return "FileExistsError"
		case syscall.EACCES, syscall.EPERM:
			return "PermissionError"
		case syscall.ENOTDIR:
			return "NotADirectoryError"
		case syscall.EISDIR:
			return "IsADirectoryError"
		case syscall.EAGAIN:
			return "BlockingIOError"
		case syscall.EINTR:
			return "InterruptedError"
		}
		return "OSError"
	}
	var pathErr *os.PathError
	var linkErr *os.LinkError
	if errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.Is(err, os.ErrNotExist) {
		return "OSError"
	}
	return "OSError"
}

// suppressedKinds are the exceptions main() reports as "details suppressed" (ValueError's subclasses, OSError's,
// sqlite3.Error's, SubprocessError's and TarError's); any other one is a crash, as in the Python.
var suppressedKinds = map[string]bool{
	"ValueError": true, "JSONDecodeError": true, "UnicodeDecodeError": true, "UnicodeEncodeError": true,
	"OSError": true, "FileNotFoundError": true, "FileExistsError": true, "PermissionError": true,
	"NotADirectoryError": true, "IsADirectoryError": true, "BlockingIOError": true, "InterruptedError": true,
	"TimeoutError": true, "ConnectionError": true, "URLError": true, "HTTPError": true,
	"Error": true, "DatabaseError": true, "OperationalError": true, "IntegrityError": true, "ProgrammingError": true,
	"InterfaceError": true, "NotSupportedError": true, "DataError": true, "InternalError": true,
	"SubprocessError": true, "TimeoutExpired": true, "CalledProcessError": true,
	"TarError": true, "ReadError": true, "CompressionError": true, "HeaderError": true, "ExtractError": true,
}

// suppressed reports an error main() turns into the suppressed message (true for every Go I/O error).
func suppressed(err error) bool { return suppressedKinds[kindOf(err)] }

// SuppressedMessage is what main() prints for an error whose details may carry payloads or secrets.
const SuppressedMessage = "Operation failed; details suppressed. Check status before retrying writes."

// clipError is str(error)[:300] for a ValueError, else "<Kind>; details suppressed" (sync and rekey records).
func clipError(err error) string {
	if isValueError(err) {
		return clipRunes(err.Error(), 300)
	}
	return kindOf(err) + "; details suppressed"
}

// clipRunes is text[:n] on characters.
func clipRunes(text string, n int) string {
	count := 0
	for index := range text {
		if count == n {
			return text[:index]
		}
		count++
	}
	return text
}
