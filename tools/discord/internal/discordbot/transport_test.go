package discordbot

// The real HTTP transports against loopback servers; no external network (tools/discord/tests/test_discord_cli.py's
// RealTransportTests).

import (
	"context"
	"encoding/json"
	"io"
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
	equal(t, err, error(&DiscordError{"Discord API redirected to 127.0.0.1; not followed"}))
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
