package discordbot

import (
	"errors"
	"io/fs"
	"strings"
	"syscall"
)

// osErrorText is an OSError's strerror as Python prints it ("No such file or directory"): the C library's text,
// which Go keeps lower-case.
func osErrorText(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		text := errno.Error()
		return strings.ToUpper(text[:1]) + text[1:]
	}
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		return pathError.Err.Error()
	}
	return err.Error()
}
