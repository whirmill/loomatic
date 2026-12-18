package discordbot

// HTTP, the CDN allowlist and the token file (the Python's transport module).

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	osuser "os/user"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/discord/internal/pyjson"
)

// Transport sends one API request; HTTP errors are responses too. Header names come back lower-case. A network
// failure is a *DiscordError.
type Transport func(ctx context.Context, method, url string, headers map[string]string, body []byte) (int,
	map[string]string, []byte, error)

// Fetch is one streamed CDN GET: status, lower-case headers and the body (closed by the caller; nil for an HTTP
// error).
type Fetch func(ctx context.Context, url string, headers map[string]string) (int, map[string]string, io.ReadCloser,
	error)

// Upload is a file to attach to a message: its basename, content type and bytes (read once, before any request).
type Upload struct {
	Filename    string
	ContentType string
	Data        []byte
}

func newUpload(filename string, data []byte) Upload {
	contentType := guessType(filename)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return Upload{filename, contentType, data}
}

func (u Upload) describe() object {
	return newObject("filename", u.Filename, "size", len(u.Data), "content_type", u.ContentType)
}

// guessType is mimetypes.MimeTypes().guess_type(name)[0] on Python's built-in table ("" when unknown).
func guessType(name string) string {
	if scheme, rest, ok := urlScheme(name); ok {
		if scheme == "data" {
			comma := strings.IndexByte(rest, ',')
			if comma < 0 {
				return ""
			}
			kind := rest[:comma]
			if semi := strings.IndexByte(kind, ';'); semi >= 0 {
				kind = kind[:semi]
			}
			if strings.Contains(kind, "=") || !strings.Contains(kind, "/") {
				kind = "text/plain"
			}
			return kind
		}
		name = rest
	}
	base, ext := splitExt(name)
	for {
		suffix, ok := mimeSuffixes[strings.ToLower(ext)]
		if !ok {
			break
		}
		base, ext = splitExt(base + suffix)
	}
	if _, ok := mimeEncodings[ext]; ok {
		_, ext = splitExt(base)
	}
	return mimeTypes[strings.ToLower(ext)]
}

// urlScheme is urllib.parse.urlparse's scheme (longer than one character) and path, as guess_type reads a name.
func urlScheme(name string) (string, string, bool) {
	colon := strings.IndexByte(name, ':')
	if colon < 2 || !isASCIILetter(rune(name[0])) {
		return "", "", false
	}
	for _, r := range name[:colon] {
		if !isASCIILetter(r) && !(r >= '0' && r <= '9') && !strings.ContainsRune("+-.", r) {
			return "", "", false
		}
	}
	rest := name[colon+1:]
	if end := strings.IndexAny(rest, "?#"); end >= 0 {
		rest = rest[:end]
	}
	if semi := strings.LastIndexByte(rest, ';'); semi >= 0 && !strings.Contains(rest[semi:], "/") {
		rest = rest[:semi]
	}
	return strings.ToLower(name[:colon]), rest, true
}

func isASCIILetter(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') }

// splitExt is posixpath.splitext: leading dots of the basename are not an extension.
func splitExt(name string) (string, string) {
	slash := strings.LastIndexByte(name, '/')
	dot := strings.LastIndexByte(name, '.')
	if dot > slash {
		start := slash + 1
		for start < dot && name[start] == '.' {
			start++
		}
		if start < dot {
			return name[:dot], name[dot:]
		}
	}
	return name, ""
}

// quotedParameter is a Content-Disposition parameter value: quotes and line breaks percent-encoded, as browsers do.
func quotedParameter(value string) string {
	return strings.NewReplacer("\r", "%0D", "\n", "%0A", `"`, "%22").Replace(value)
}

// multipartBody is a message with attachments (multipart/form-data): payload_json, then files[0..n]. payload_json
// gets an `attachments` list naming each file by its index; it returns the content type and the body.
func multipartBody(payload object, uploads []Upload) (string, []byte, error) {
	payload = payload.Copy()
	attachments := make([]any, len(uploads))
	for index, upload := range uploads {
		attachments[index] = newObject("id", index, "filename", upload.Filename)
	}
	payload.Set("attachments", attachments)
	boundary := ""
	for boundary == "" || containsBoundary(uploads, boundary) { // 128 random bits: practically never repeats
		random := make([]byte, 16)
		if _, err := rand.Read(random); err != nil {
			return "", nil, err
		}
		boundary = "discord-cli-" + hex.EncodeToString(random)
	}
	payloadJSON, err := pyjson.Dumps(payload, jsonout.Options{UTF8: true})
	if err != nil {
		return "", nil, err
	}
	parts := [][]byte{append([]byte("Content-Disposition: form-data; name=\"payload_json\"\r\n"+
		"Content-Type: application/json\r\n\r\n"), payloadJSON...)}
	for index, upload := range uploads {
		head := fmt.Sprintf("Content-Disposition: form-data; name=\"files[%d]\"; filename=\"%s\"\r\nContent-Type: %s\r\n\r\n",
			index, quotedParameter(upload.Filename), upload.ContentType)
		parts = append(parts, append([]byte(head), upload.Data...))
	}
	dash := []byte("--" + boundary)
	var body bytes.Buffer
	for _, part := range parts {
		body.Write(dash)
		body.WriteString("\r\n")
		body.Write(part)
		body.WriteString("\r\n")
	}
	body.Write(dash)
	body.WriteString("--\r\n")
	return "multipart/form-data; boundary=" + boundary, body.Bytes(), nil
}

func containsBoundary(uploads []Upload, boundary string) bool {
	for _, upload := range uploads {
		if bytes.Contains(upload.Data, []byte(boundary)) {
			return true
		}
	}
	return false
}

func lowerHeaders(header http.Header) map[string]string {
	out := map[string]string{}
	for key, values := range header {
		out[strings.ToLower(key)] = strings.Join(values, ", ")
	}
	return out
}

func isRedirect(status int) bool {
	switch status {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

// networkError is a failure below HTTP as a *DiscordError; a cancelled run (Ctrl-C) stays context.Canceled.
func networkError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var urlError *url.Error
	if errors.As(err, &urlError) {
		err = urlError.Err
	}
	var netError net.Error
	if errors.As(err, &netError) && netError.Timeout() {
		return discordError("network error: timed out")
	}
	return discordError("network error: " + err.Error())
}

// apiIdleTimeout is the longest an API request may make no progress (the Python's 30 s socket timeout): each of the
// dial, the TLS handshake, the wait for the response headers and every wait to send or receive more of a body.
var apiIdleTimeout = apiTimeout * time.Second

// defaultAPIClient bounds the dial, the TLS handshake and the response headers by apiIdleTimeout, with no total
// timeout: a large upload that keeps progressing completes (HTTPTransport's watchdog fails a stalled one).
func defaultAPIClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true // as urllib: no transparent gzip
	transport.DialContext = (&net.Dialer{Timeout: apiIdleTimeout, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = apiIdleTimeout
	transport.ResponseHeaderTimeout = apiIdleTimeout
	return &http.Client{Transport: transport}
}

// HTTPTransport is one HTTPS request that fails with "timed out" once it makes no progress for apiIdleTimeout
// (connecting, sending its body, awaiting or reading the response), with no limit on a request that keeps
// progressing; a redirect is never followed (it would carry the Authorization header to the new URL): it is an
// error naming the host.
func HTTPTransport(client *http.Client) Transport {
	if client == nil {
		client = defaultAPIClient()
	}
	noRedirects := *client
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return func(ctx context.Context, method, target string, headers map[string]string, body []byte) (int,
		map[string]string, []byte, error) {
		requestContext, watch := newWatchdog(ctx, apiIdleTimeout)
		defer watch.stop()
		request, err := http.NewRequestWithContext(watch.traced(requestContext), method, target, nil)
		if err != nil {
			return 0, nil, nil, discordError("network error: " + err.Error())
		}
		if body != nil { // every read of the body by the connection is progress
			request.Body = &progressReader{reader: bytes.NewReader(body), watch: watch}
			request.GetBody = func() (io.ReadCloser, error) {
				return &progressReader{reader: bytes.NewReader(body), watch: watch}, nil
			}
			request.ContentLength = int64(len(body))
			if len(body) == 0 {
				request.Body, request.GetBody = http.NoBody, nil
			}
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		response, err := noRedirects.Do(request)
		if err != nil {
			return 0, nil, nil, watch.networkError(ctx, err)
		}
		watch.touch()
		defer response.Body.Close()
		if location := response.Header.Get("Location"); isRedirect(response.StatusCode) && location != "" {
			next, _ := response.Request.URL.Parse(location)
			host := ""
			if next != nil {
				host = next.Hostname()
			}
			return 0, nil, nil, discordError(fmt.Sprintf("Discord API redirected to %s; not followed", hostText(host)))
		}
		data, err := io.ReadAll(&idleBody{body: response.Body, watch: watch})
		if err != nil {
			return 0, nil, nil, watch.networkError(ctx, err)
		}
		return response.StatusCode, lowerHeaders(response.Header), data, nil
	}
}

// hostText is a hostname as Python prints urlsplit(...).hostname (None when there is none).
func hostText(host string) string {
	if host == "" {
		return "None"
	}
	return strings.ToLower(host)
}

// cdnURLAllowed: https on cdn.discordapp.com or media.discordapp.net, the default port, no credentials.
func cdnURLAllowed(raw string) bool {
	if raw == "" {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	return strings.EqualFold(parsed.Scheme, "https") && (host == cdnHosts[0] || host == cdnHosts[1]) &&
		(port == "" || port == "443") && parsed.User == nil
}

// fetchIdleTimeout is the longest a CDN download may wait for its connection, its response or its next bytes (the
// Python's socket timeout): then it fails with "timed out".
var fetchIdleTimeout = downloadTimeout * time.Second

// errTimedOut is a transfer that waited its idle timeout for progress.
var errTimedOut = errors.New("timed out")

// watchdog cancels a request that makes no progress for idle (the Python's per-operation socket timeout): it is armed
// when made and every touch (progress) restarts it; pause stops it until the next touch; stop ends it for good. Its
// state is guarded by mu: progress comes from several goroutines (the transport writing the body, the trace, the
// reader), and a touch after stop, or racing an expiry, must neither re-arm it nor count as progress once it fired.
// Each arming has its own generation: an expiry of an earlier one (a timer that fired while a touch replaced it)
// does nothing.
type watchdog struct {
	idle   time.Duration
	cancel context.CancelFunc

	mu         sync.Mutex
	timer      *time.Timer
	generation uint64
	stopped    bool
	fired      bool
}

func newWatchdog(ctx context.Context, idle time.Duration) (context.Context, *watchdog) {
	ctx, cancel := context.WithCancel(ctx)
	w := &watchdog{idle: idle, cancel: cancel}
	w.mu.Lock()
	w.arm()
	w.mu.Unlock()
	return ctx, w
}

// arm (mu held) replaces the timer with one of a new generation.
func (w *watchdog) arm() {
	w.disarm()
	generation := w.generation
	w.timer = time.AfterFunc(w.idle, func() { w.expire(generation) })
}

// disarm (mu held) stops the timer and voids its generation: an expiry already on its way does nothing.
func (w *watchdog) disarm() {
	w.generation++
	if w.timer != nil {
		w.timer.Stop()
	}
}

func (w *watchdog) expire(generation uint64) {
	w.mu.Lock()
	if w.stopped || w.fired || generation != w.generation {
		w.mu.Unlock()
		return
	}
	w.fired = true
	w.mu.Unlock()
	w.cancel()
}

// touch is progress: the idle timeout starts again, unless the watchdog fired or was stopped.
func (w *watchdog) touch() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.stopped && !w.fired {
		w.arm()
	}
}

// pause stops the idle timeout until the next touch.
func (w *watchdog) pause() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.disarm()
}

// hasFired is whether the idle timeout ended the request.
func (w *watchdog) hasFired() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fired
}

// stop ends the request: the timer and the context.
func (w *watchdog) stop() {
	w.mu.Lock()
	w.stopped = true
	w.disarm()
	w.mu.Unlock()
	w.cancel()
}

// traced makes each step of the connection (DNS, dial, TLS handshake, the request written, the first response byte)
// progress: each may take up to idle.
func (w *watchdog) traced(ctx context.Context) context.Context {
	touch := func() { w.touch() }
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSDone:              func(httptrace.DNSDoneInfo) { touch() },
		ConnectDone:          func(string, string, error) { touch() },
		TLSHandshakeDone:     func(tls.ConnectionState, error) { touch() },
		GotConn:              func(httptrace.GotConnInfo) { touch() },
		WroteHeaders:         touch,
		WroteRequest:         func(httptrace.WroteRequestInfo) { touch() },
		GotFirstResponseByte: touch,
	})
}

// networkError is networkError, "timed out" when the watchdog ended the request.
func (w *watchdog) networkError(ctx context.Context, err error) error {
	if w.hasFired() && ctx.Err() == nil {
		return discordError("network error: timed out")
	}
	return networkError(ctx, err)
}

// progressReader is a request body whose every read (the connection taking more of it) is progress.
type progressReader struct {
	reader io.Reader
	watch  *watchdog
}

func (r *progressReader) Read(p []byte) (int, error) {
	count, err := r.reader.Read(p)
	r.watch.touch()
	return count, err
}

func (r *progressReader) Close() error { return nil }

// idleBody is a response body whose reads must each come within the watchdog's idle timeout (the end of the body,
// or any read error, pauses it).
type idleBody struct {
	body  io.ReadCloser
	watch *watchdog
}

func (b *idleBody) Read(p []byte) (int, error) {
	count, err := b.body.Read(p)
	if b.watch.hasFired() {
		return count, errTimedOut
	}
	if err != nil { // the end of the body, or a failed read: nothing more comes, so nothing to wait for
		b.watch.pause()
	} else {
		b.watch.touch()
	}
	return count, err
}

func (b *idleBody) Close() error {
	b.watch.pause()
	err := b.body.Close()
	b.watch.stop()
	return err
}

// HTTPFetch is one streamed CDN GET, each wait (connecting, for the response, for more bytes) bounded by
// fetchIdleTimeout; a redirect is followed only to another allowed CDN URL. Bodies come as served (no transparent
// decompression, as urllib's).
func HTTPFetch(client *http.Client) Fetch {
	if client == nil {
		client = &http.Client{Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: downloadTimeout * time.Second}).DialContext,
			TLSHandshakeTimeout: downloadTimeout * time.Second,
			DisableCompression:  true,
		}}
	}
	cdn := *client
	cdn.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if !cdnURLAllowed(request.URL.String()) {
			return discordError(fmt.Sprintf("the CDN redirected to a host that is not allowed (%s)",
				hostText(request.URL.Hostname())))
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return func(ctx context.Context, target string, headers map[string]string) (int, map[string]string,
		io.ReadCloser, error) {
		requestContext, watch := newWatchdog(ctx, fetchIdleTimeout)
		request, err := http.NewRequestWithContext(watch.traced(requestContext), http.MethodGet, target, nil)
		if err != nil {
			watch.stop()
			return 0, nil, nil, discordError("network error: " + err.Error())
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		response, err := cdn.Do(request)
		if err != nil {
			watch.stop()
			var refused *DiscordError
			if errors.As(err, &refused) {
				return 0, nil, nil, refused
			}
			return 0, nil, nil, watch.networkError(ctx, err)
		}
		if response.StatusCode >= 400 {
			response.Body.Close()
			watch.stop()
			return response.StatusCode, lowerHeaders(response.Header), nil, nil
		}
		watch.touch() // the headers came: the first body read gets the whole idle timeout
		return response.StatusCode, lowerHeaders(response.Header), &idleBody{body: response.Body, watch: watch}, nil
	}
}

// accountHome is the account's home directory (Path.home() without HOME).
var accountHome = func() (string, error) {
	account, err := osuser.Current()
	if err != nil {
		return "", err
	}
	return account.HomeDir, nil
}

// TokenFromSecrets is DISCORD_BOT_TOKEN from a literal export line of ~/.config/zsh/secrets.zsh; the file is never
// run. The last export line wins, as in the shell; a non-literal last value gives no token. Without HOME and an
// account home there is no token (never a secrets file relative to the working directory).
func TokenFromSecrets(home string) string {
	if home == "" { // Path.home(): the account's home directory
		home, _ = accountHome()
		if home == "" {
			return ""
		}
	}
	file, err := os.Open(filepath.Join(home, filepath.FromSlash(SecretsFile)))
	if err != nil {
		return ""
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 4*1024*1024))
	if err != nil {
		return ""
	}
	text := []rune(strings.ToValidUTF8(string(raw), "\uFFFD"))
	if len(text) > 1024*1024 { // the Python reads at most a million characters
		text = text[:1024*1024]
	}
	token := ""
	for _, line := range splitLines(string(text)) {
		if tokenExport.MatchString(line) {
			token = ""
			if match := tokenLine.FindStringSubmatch(line); match != nil {
				token = match[1] + match[2]
			}
		}
	}
	return strings.TrimSpace(token)
}

// splitLines is str.splitlines(): every Unicode line boundary Python knows.
func splitLines(text string) []string {
	var lines []string
	start := 0
	runes := []rune(text)
	for index := 0; index < len(runes); index++ {
		switch runes[index] {
		case '\n', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
			lines = append(lines, string(runes[start:index]))
			start = index + 1
		case '\r':
			lines = append(lines, string(runes[start:index]))
			if index+1 < len(runes) && runes[index+1] == '\n' {
				index++
			}
			start = index + 1
		}
	}
	if start < len(runes) {
		lines = append(lines, string(runes[start:]))
	}
	return lines
}

// baseName is the name Discord shows for an --attach path (pathlib's .name).
func baseName(name string) string { return path.Base(filepath.ToSlash(name)) }
