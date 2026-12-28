package discordbot

// The real HTTP transports against loopback servers; no external network (the former Python suite test_discord_cli.py's
// RealTransportTests).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"
	"time"
)

// loopback is a 127.0.0.1 server: /redirect answers 302 to /landed on the same server, anything else 200; requests
// are recorded with their Authorization header.
type loopback struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests [][2]string
}

func newLoopback(t *testing.T) *loopback {
	l := &loopback{}
	l.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.requests = append(l.requests, [2]string{r.URL.Path, r.Header.Get("Authorization")})
		l.mu.Unlock()
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, l.server.URL+"/landed", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok": true}`))
	}))
	t.Cleanup(l.server.Close)
	return l
}

// direct is a client that no proxy may see.
func direct() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 30 * time.Second}
}

func TestAPIRequestDoesNotFollowARedirect(t *testing.T) {
	l := newLoopback(t)
	transport := HTTPTransport(direct())
	headers := map[string]string{"Authorization": "Bot " + token}
	_, _, _, err := transport(context.Background(), "GET", l.server.URL+"/redirect", headers, nil)
	equal(t, err, error(&DiscordError{Message: "Discord API redirected to 127.0.0.1; not followed"}))
	equal(t, l.requests, [][2]string{{"/redirect", "Bot " + token}}, "no second request, so no token")
	status, responseHeaders, body, err := transport(context.Background(), "GET", l.server.URL+"/plain", headers, nil)
	if err != nil {
		t.Fatal(err)
	}
	var payload any
	json.Unmarshal(body, &payload)
	equal(t, []any{status, responseHeaders["content-type"], payload}, []any{200, "application/json", map[string]any{"ok": true}})
}

func TestCDNFetchKeepsItsAllowlistedRedirects(t *testing.T) {
	l := newLoopback(t)
	_, _, _, err := HTTPFetch(direct())(context.Background(), l.server.URL+"/redirect", map[string]string{})
	if err == nil || !regexp.MustCompile(`^the CDN redirected to a host that is not allowed \(127\.0\.0\.1\)$`).MatchString(err.Error()) {
		t.Errorf("error %v", err)
	}
	equal(t, l.requests, [][2]string{{"/redirect", ""}})
	// A redirect to another allowed CDN URL is followed (the fake CDN answers for both hosts).
	f := newFake(t, nil)
	f.cdn("https://cdn.discordapp.com/a/1/x.png",
		response{status: 302, headers: map[string]string{"Location": "https://media.discordapp.net/a/1/x.png"}})
	f.cdn("https://media.discordapp.net/a/1/x.png", response{status: 200, chunks: [][]byte{[]byte("png")}})
	status, _, body, err := HTTPFetch(f.client)(context.Background(), "https://cdn.discordapp.com/a/1/x.png", map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(body)
	body.Close()
	equal(t, []any{status, string(data), len(f.cdnCalls)}, []any{200, "png", 2})
	equal(t, f.cdnCalls[1].URL, "https://media.discordapp.net/a/1/x.png")
}

// The CDN's idle timeout restarts when the response headers come: slow headers leave the first body read its whole
// timeout (the Python's per-operation socket timeout), so a download whose every wait is shorter completes.
func TestCDNFetchGivesTheFirstReadItsWholeIdleTimeout(t *testing.T) {
	previous := fetchIdleTimeout
	fetchIdleTimeout = time.Second
	t.Cleanup(func() { fetchIdleTimeout = previous })
	f := newFake(t, nil)
	// Each wait 300 ms or more under the timeout, the headers and the first chunk together 300 ms over it.
	f.cdn("https://cdn.discordapp.com/a/1/x.png", response{status: 200, wait: 700 * time.Millisecond,
		gap: 600 * time.Millisecond, chunks: [][]byte{[]byte("p"), []byte("ng")}})
	status, _, body, err := HTTPFetch(f.client)(context.Background(), "https://cdn.discordapp.com/a/1/x.png", map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(body)
	body.Close()
	equal(t, []any{status, string(data), err}, []any{200, "png", error(nil)})
}

// uplink is a connection whose writes go out 16 KiB at a time, each after delay (a slow uplink); past stallAfter
// bytes (when set) a write waits until the connection is closed (an uplink that stalls).
type uplink struct {
	net.Conn
	delay      time.Duration
	stallAfter int
	written    int
	closed     chan struct{}
	once       sync.Once
}

func (u *uplink) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		piece := p[:min(len(p), 16*1024)]
		if u.stallAfter > 0 && u.written+len(piece) > u.stallAfter {
			<-u.closed
			return total, net.ErrClosed
		}
		select {
		case <-time.After(u.delay):
		case <-u.closed:
			return total, net.ErrClosed
		}
		count, err := u.Conn.Write(piece)
		total, u.written, p = total+count, u.written+count, p[count:]
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (u *uplink) Close() error {
	u.once.Do(func() { close(u.closed) })
	return u.Conn.Close()
}

// apiTestClient is the API's default client (no total timeout; dial, TLS and headers bounded), without a proxy,
// through an uplink.
func apiTestClient(delay time.Duration, stallAfter int) *http.Client {
	client := defaultAPIClient()
	transport := client.Transport.(*http.Transport)
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &uplink{Conn: conn, delay: delay, stallAfter: stallAfter, closed: make(chan struct{})}, nil
	}
	return client
}

// An API request has no total timeout: an upload (or a response) that keeps progressing completes however long it
// takes, while one that stalls for the idle timeout (sending, awaiting the headers, reading) fails with "timed out"
// (the Python's 30 s per socket operation; Python 3.14 bounds a whole body write by it, Go only each wait).
func TestAPIRequestsTimeOutOnlyWhenTheyStopProgressing(t *testing.T) {
	previous := apiIdleTimeout
	apiIdleTimeout = 250 * time.Millisecond
	t.Cleanup(func() { apiIdleTimeout = previous })
	upload := bytes.Repeat([]byte("u"), 1024*1024)
	received := func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, `{"received": %d}`, len(data))
	}
	timedOut := &DiscordError{Message: "network error: timed out"}
	cases := []struct {
		name       string
		delay      time.Duration // the uplink's, per 16 KiB
		stallAfter int
		handler    http.HandlerFunc
		err        error
		least      time.Duration // the request takes at least this long (several idle timeouts when it succeeds)
	}{
		{"a slow upload that keeps progressing", 10 * time.Millisecond, 0, received, nil, 500 * time.Millisecond},
		{"a stalled upload", 0, 256 * 1024, received, timedOut, apiIdleTimeout},
		{"headers that never come", 0, 0, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			pause(r, 3*time.Second)
		}, timedOut, apiIdleTimeout},
		{"a slow response that keeps progressing", 0, 0, func(w http.ResponseWriter, r *http.Request) {
			data, _ := io.ReadAll(r.Body)
			w.Write([]byte(`{"received": `))
			for range 12 { // 600 ms in all, each pause 200 ms under the idle timeout
				w.(http.Flusher).Flush()
				time.Sleep(50 * time.Millisecond)
				w.Write([]byte(" "))
			}
			fmt.Fprintf(w, `%d}`, len(data))
		}, nil, 500 * time.Millisecond},
		{"a response that stalls", 0, 0, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Write([]byte(`{"received": `))
			w.(http.Flusher).Flush()
			pause(r, 3*time.Second)
		}, timedOut, apiIdleTimeout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(c.handler)
			t.Cleanup(server.Close)
			started := time.Now()
			status, _, body, err := HTTPTransport(apiTestClient(c.delay, c.stallAfter))(context.Background(), "POST",
				server.URL+"/x", map[string]string{"Content-Type": "application/octet-stream"}, upload)
			elapsed := time.Since(started)
			equal(t, err, c.err)
			if c.err == nil {
				var payload map[string]any
				json.Unmarshal(body, &payload)
				equal(t, []any{status, payload["received"]}, []any{200, float64(len(upload))})
			}
			if elapsed < c.least {
				t.Errorf("took %v, under %v: the test did not outlast the idle timeout", elapsed, c.least)
			}
			if elapsed > 2*time.Second {
				t.Errorf("took %v: a stall held the request", elapsed)
			}
		})
	}
}

// The API's default client bounds the dial, the TLS handshake and the headers, and sets no total timeout.
func TestAPIClientHasNoTotalTimeout(t *testing.T) {
	client := defaultAPIClient()
	transport := client.Transport.(*http.Transport)
	equal(t, []any{client.Timeout, transport.TLSHandshakeTimeout, transport.ResponseHeaderTimeout,
		transport.DisableCompression}, []any{time.Duration(0), 30 * time.Second, 30 * time.Second, true})
}

// A touch after stop (the transport's goroutine still writing the body) never re-arms the watchdog: a request that
// ended is not reported as timed out (#305's review: touch, stop and the expiry are serialized).
func TestTheWatchdogStaysStoppedAfterAProgressThatComesLate(t *testing.T) {
	_, watch := newWatchdog(context.Background(), 20*time.Millisecond)
	watch.stop()
	watch.touch()
	time.Sleep(150 * time.Millisecond)
	failure := errors.New("connection reset")
	equal(t, watch.networkError(context.Background(), failure), networkError(context.Background(), failure))
}

// brokenThenData fails its first read (not with io.EOF), then gives data.
type brokenThenData struct{ reads int }

func (b *brokenThenData) Read(p []byte) (int, error) {
	b.reads++
	if b.reads == 1 {
		return 0, errors.New("connection reset by peer")
	}
	return copy(p, "data"), nil
}

// A body read that fails, with any error, pauses the watchdog as the end of the body does: no timeout fires on a
// body nobody reads after a failure (#305's review).
func TestAFailedBodyReadPausesTheWatchdog(t *testing.T) {
	_, watch := newWatchdog(context.Background(), 50*time.Millisecond)
	t.Cleanup(watch.stop) // the second read re-arms it: no timer outlives the test
	body := &idleBody{body: io.NopCloser(&brokenThenData{}), watch: watch}
	buffer := make([]byte, 8)
	if _, err := body.Read(buffer); err == nil || err == errTimedOut {
		t.Fatalf("the first read: %v, want the body's own error", err)
	}
	time.Sleep(250 * time.Millisecond)
	count, err := body.Read(buffer)
	equal(t, []any{count, err}, []any{4, error(nil)})
}
