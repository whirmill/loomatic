package discordbot

// The test kit: a fake Discord and CDN on one httptest TLS server, reached through a dialer that always connects to
// it (whatever the host: no request can leave the machine), a fake clock and a run helper calling Main in-process.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

const token = "MTIz.fake-token.SECRET-value-42"

const (
	alpha, beta, gamma                = "100000000000000001", "100000000000000002", "100000000000000003"
	ops, generalA, generalB, random   = "200000000000000001", "200000000000000002", "200000000000000003", "200000000000000004"
	bot, user                         = "300000000000000001", "300000000000000002"
	webhookID, threadID, otherThread  = "500000000000000001", "700000000000000001", "700000000000000002"
	messageOne, messageTwo, messageX9 = "400000000000000001", "400000000000000002", "400000000000000009"
)

type m = map[string]any

func guildsFixture() []any {
	return []any{m{"id": alpha, "name": "Alpha"}, m{"id": beta, "name": "Beta"}, m{"id": gamma, "name": "Gamma"}}
}

func channelsFixture() map[string][]any {
	channel := func(id, name, guild string) m {
		return m{"id": id, "name": name, "type": 0, "guild_id": guild, "permission_overwrites": []any{}}
	}
	return map[string][]any{
		alpha: {channel(ops, "ops", alpha), channel(generalA, "general", alpha)},
		beta:  {channel(generalB, "general", beta)},
		gamma: {channel(random, "random", gamma)},
	}
}

// response is a fake answer: body nil (empty), []byte (raw) or a JSON value; chunks stream a CDN body.
type response struct {
	status  int
	headers map[string]string
	body    any
	chunks  [][]byte
	stall   time.Duration // a CDN answer then waits this long (or until the client gives up) before it ends
	wait    time.Duration // a CDN answer waits this long before its headers
	gap     time.Duration // and this long before each chunk
}

// pause waits d or until the client gives up.
func pause(r *http.Request, d time.Duration) {
	if d > 0 {
		select {
		case <-time.After(d):
		case <-r.Context().Done():
		}
	}
}

func ok(body any) response { return response{status: 200, body: body} }

// call is one request the fake received.
type call struct {
	Method, Path string
	Query        map[string]string
	Headers      http.Header
	Body         any
	Parts        []part
	URL          string
}

type part struct {
	Name, Filename, ContentType string
	Data                        []byte
}

type fake struct {
	t         *testing.T
	mu        sync.Mutex
	calls     []call
	routes    map[string][]response
	handlers  map[string]func(call) response
	cdnCalls  []call
	cdnRoutes map[string][]response
	channels  map[string][]any
	server    *httptest.Server
	plain     *httptest.Server
	client    *http.Client
}

func key(method, path string) string { return method + " " + path }

// newFake routes (METHOD, /path) to responses: a list is consumed in order, its last item repeats.
func newFake(t *testing.T, channels map[string][]any) *fake {
	t.Helper()
	if channels == nil {
		channels = channelsFixture()
	}
	f := &fake{t: t, routes: map[string][]response{}, handlers: map[string]func(call) response{},
		cdnRoutes: map[string][]response{}, channels: channels}
	f.routes[key("GET", "/users/@me")] = []response{ok(m{"id": bot, "username": "bot", "bot": true})}
	f.routes[key("GET", "/users/@me/guilds")] = []response{ok(guildsFixture())}
	for guild, list := range channels {
		f.routes[key("GET", "/guilds/"+guild+"/channels")] = []response{ok(list)}
		for _, c := range list {
			f.routes[key("GET", "/channels/"+c.(m)["id"].(string))] = []response{ok(c)}
		}
	}
	f.routes[key("GET", "/guilds/"+alpha+"/members/search")] = []response{ok([]any{
		m{"user": m{"id": user, "username": "mallory", "global_name": "Mallory"}, "roles": []any{}}})}
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	f.plain = httptest.NewServer(http.HandlerFunc(f.serve)) // the same fake over plain HTTP (the Python's side)
	t.Cleanup(f.plain.Close)
	pool := x509.NewCertPool()
	pool.AddCert(f.server.Certificate())
	address := f.server.Listener.Addr().String()
	f.client = &http.Client{Transport: &http.Transport{
		// Every host (discord.com, the CDN, anything else) is this server: nothing leaves the machine.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "example.com"},
	}}
	return f
}

var multipartType = regexp.MustCompile(`^multipart/form-data`)

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	query := map[string]string{}
	for k, v := range r.URL.Query() {
		query[k] = v[len(v)-1]
	}
	c := call{Method: r.Method, Path: r.URL.Path, Query: query, Headers: r.Header.Clone(),
		URL: "https://" + r.Host + r.URL.RequestURI()}
	switch host {
	case "discord.com":
	case "cdn.discordapp.com", "media.discordapp.net":
		f.mu.Lock()
		f.cdnCalls = append(f.cdnCalls, c)
		routes, found := f.cdnRoutes[c.URL]
		var answer response
		if !found {
			answer = response{status: 404}
		} else {
			answer = routes[0]
			if len(routes) > 1 {
				f.cdnRoutes[c.URL] = routes[1:]
			}
		}
		f.mu.Unlock()
		for k, v := range answer.headers {
			w.Header().Set(k, v)
		}
		pause(r, answer.wait)
		w.WriteHeader(answer.status)
		if answer.gap > 0 { // the headers now, the first chunk after the gap
			w.(http.Flusher).Flush()
		}
		for _, chunk := range answer.chunks {
			pause(r, answer.gap)
			w.Write(chunk)
			w.(http.Flusher).Flush()
		}
		pause(r, answer.stall)
		return
	default:
		f.t.Errorf("a request to %s left the fake's hosts", r.Host)
		w.WriteHeader(421)
		return
	}
	c.Path = strings.TrimPrefix(c.Path, "/api/v10")
	if multipartType.MatchString(r.Header.Get("Content-Type")) {
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		reader := multipart.NewReader(bytes.NewReader(data), params["boundary"])
		for {
			p, err := reader.NextPart()
			if err != nil {
				break
			}
			content, _ := io.ReadAll(p)
			c.Parts = append(c.Parts, part{p.FormName(), p.FileName(), p.Header.Get("Content-Type"), content})
		}
		if len(c.Parts) > 0 {
			json.Unmarshal(c.Parts[0].Data, &c.Body)
		}
	} else if len(data) > 0 {
		if err := json.Unmarshal(data, &c.Body); err != nil {
			f.t.Errorf("a request body is not JSON: %q", data)
		}
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	handler := f.handlers[key(c.Method, c.Path)]
	routes, found := f.routes[key(c.Method, c.Path)]
	var answer response
	switch {
	case c.Method == "PATCH" && regexp.MustCompile(`^/guilds/\d+/channels$`).MatchString(c.Path) && parentChanges(c.Body) > 1:
		answer = response{status: 400, body: m{"message": "Only one channel can have a parent_id modified at a time",
			"code": 40009}}
	case handler != nil:
		f.mu.Unlock()
		answer = handler(c)
		f.mu.Lock()
	case !found && c.Method == "DELETE":
		answer = response{status: 200}
	case !found:
		answer = ok(m{"id": "900000000000000001"})
	default:
		answer = routes[0]
		if len(routes) > 1 {
			f.routes[key(c.Method, c.Path)] = routes[1:]
		}
	}
	f.mu.Unlock()
	for k, v := range answer.headers {
		w.Header().Set(k, v)
	}
	var raw []byte
	switch body := answer.body.(type) {
	case nil:
	case []byte:
		raw = body
	default:
		raw, _ = json.Marshal(body)
	}
	w.WriteHeader(answer.status)
	w.Write(raw)
}

func parentChanges(body any) int {
	count := 0
	if entries, ok := body.([]any); ok {
		for _, entry := range entries {
			if _, has := entry.(map[string]any)["parent_id"]; has {
				count++
			}
		}
	}
	return count
}

func (f *fake) route(method, path string, answers ...response) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[key(method, path)] = answers
}

// handle answers (METHOD, /path) with a function of the request (instead of its routes).
func (f *fake) handle(method, path string, handler func(call) response) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[key(method, path)] = handler
}

func (f *fake) cdn(rawURL string, answers ...response) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cdnRoutes[rawURL] = answers
}

func (f *fake) clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.cdnCalls = nil, nil
}

func (f *fake) all() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

func (f *fake) last() call {
	calls := f.all()
	if len(calls) == 0 {
		f.t.Fatalf("no request was made")
	}
	return calls[len(calls)-1]
}

// mutations are the (METHOD path) of every request but a GET.
func (f *fake) mutations() []string {
	var out []string
	for _, c := range f.all() {
		if c.Method != "GET" {
			out = append(out, c.Method+" "+c.Path)
		}
	}
	return out
}

// clock is a fake monotonic clock whose sleeps only move it.
type clock struct {
	now    float64
	sleeps []float64
}

func (c *clock) sleep(seconds float64) error {
	c.sleeps = append(c.sleeps, float64(int64(seconds*1000+0.5))/1000)
	c.now += seconds
	return nil
}

func (c *clock) time() float64 { return c.now }

// suite is one test's fake Discord, clock and home.
type suite struct {
	t     *testing.T
	fake  *fake
	clock *clock
	home  string
}

func newSuite(t *testing.T) *suite {
	t.Helper()
	// A fake HOME: the token fallback must never read the real ~/.config/zsh/secrets.zsh.
	return &suite{t: t, fake: newFake(t, nil), clock: &clock{}, home: gokit.Home(t)}
}

type runOptions struct {
	noToken   bool
	tokenSet  string
	stdin     string
	stdout    io.Writer                 // instead of the returned buffer (whose text is then empty)
	transport func(Transport) Transport // wraps the fake's transport
}

// run calls Main as the CLI would run; it returns the exit code, stdout and stderr.
func (s *suite) run(args ...string) (int, string, string) { return s.runWith(runOptions{}, args...) }

func (s *suite) runWith(options runOptions, args ...string) (int, string, string) {
	s.t.Helper()
	environ := map[string]string{"HOME": s.home}
	switch {
	case options.tokenSet != "":
		environ[TokenEnv] = options.tokenSet
	case !options.noToken:
		environ[TokenEnv] = token
	}
	var stdout, stderr bytes.Buffer
	var out io.Writer = &stdout
	if options.stdout != nil {
		out = options.stdout
	}
	transport := HTTPTransport(s.fake.client)
	if options.transport != nil {
		transport = options.transport(transport)
	}
	code := Main(args, Deps{
		Context:   context.Background(),
		Environ:   func(name string) (string, bool) { value, found := environ[name]; return value, found },
		Transport: transport,
		Fetch:     HTTPFetch(s.fake.client),
		Sleep:     s.clock.sleep,
		Clock:     s.clock.time,
		Stdin:     strings.NewReader(options.stdin),
		Stdout:    out,
		Stderr:    &stderr,
	})
	return code, stdout.String(), stderr.String()
}

func (s *suite) writeSecrets(text string) {
	s.t.Helper()
	path := filepath.Join(s.home, ".config/zsh/secrets.zsh")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// jsonValue parses JSON text (the expected side of a comparison, in encoding/json's types).
func jsonValue(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, text)
	}
	return value
}

// asJSON is a Go value as encoding/json reads it back (float64 numbers, map[string]any objects).
func asJSON(t *testing.T, value any) any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return jsonValue(t, string(data))
}

func equal(t *testing.T, got, want any, context ...any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s\ngot  %#v\nwant %#v", fmt.Sprint(context...), got, want)
	}
}

func contains(t *testing.T, text, want string, context ...any) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Errorf("%s: %q not in\n%s", fmt.Sprint(context...), want, text)
	}
}

func lacks(t *testing.T, text, unwanted string, context ...any) {
	t.Helper()
	if strings.Contains(text, unwanted) {
		t.Errorf("%s: %q unexpectedly in\n%s", fmt.Sprint(context...), unwanted, text)
	}
}

func code(t *testing.T, got, want int, output ...string) {
	t.Helper()
	if got != want {
		t.Errorf("exit %d, want %d\n%s", got, want, strings.Join(output, "\n"))
	}
}

// unquote is urllib.parse.unquote.
func unquote(text string) string {
	value, err := url.PathUnescape(text)
	if err != nil {
		return text
	}
	return value
}

func regexpMatch(pattern, text string) bool { return regexp.MustCompile(pattern).MatchString(text) }
