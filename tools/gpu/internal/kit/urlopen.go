package kit

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

// URLOpen is urllib.request.urlopen(url, timeout=...).read(): an HTTP error status raises HTTPError ("HTTP Error
// 404: Not Found"), a failed connection URLError ("<urlopen error [Errno 61] Connection refused>"), a timeout
// TimeoutError ("timed out"), both OSErrors.
func URLOpen(client *http.Client, address string, timeout time.Duration) []byte {
	c := *client
	c.Timeout = timeout
	response, err := c.Get(address)
	if err != nil {
		py.Raise(URLErrorKind(err), "%s", URLErrorText(err))
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if response.StatusCode >= 400 {
		py.Raise("HTTPError", "HTTP Error %d: %s", response.StatusCode, http.StatusText(response.StatusCode))
	}
	if err != nil {
		py.Raise(URLErrorKind(err), "%s", URLErrorText(err))
	}
	return data
}

// URLErrorKind is the Python exception a failed request raises.
func URLErrorKind(err error) string {
	var netError net.Error
	if errors.As(err, &netError) && netError.Timeout() {
		return "TimeoutError"
	}
	return "URLError"
}

// URLErrorText is str() of the exception a failed request raises.
func URLErrorText(err error) string {
	var netError net.Error
	if errors.As(err, &netError) && netError.Timeout() {
		return "timed out"
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("<urlopen error [Errno %d] %s>", int(errno), common.Strerror(errno))
	}
	var urlError *url.Error
	if errors.As(err, &urlError) {
		return fmt.Sprintf("<urlopen error %s>", urlError.Err)
	}
	return fmt.Sprintf("<urlopen error %s>", err)
}
