package provider

// test_herdr_events.py's ModuleTests: Herdr's event bus (events.subscribe over the session's Unix socket) against a
// fake Herdr server. Its lane wait and watch cases, and the held stream's, are the lane engine's.

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// fakeHerdrServer accepts subscriptions, records them and pushes events to every subscriber.
type fakeHerdrServer struct {
	t        *testing.T
	listener net.Listener
	refuse   string
	mu       sync.Mutex
	requests []map[string]any
	clients  []net.Conn
}

func newFakeHerdrServer(t *testing.T, path, refuse string) *fakeHerdrServer {
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeHerdrServer{t: t, listener: listener, refuse: refuse}
	go s.serve()
	t.Cleanup(s.close)
	return s
}

func (s *fakeHerdrServer) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		line, _ := bufio.NewReader(conn).ReadString('\n')
		var request map[string]any
		json.Unmarshal([]byte(line), &request)
		s.mu.Lock()
		s.requests = append(s.requests, request)
		s.mu.Unlock()
		if s.refuse != "" {
			answer, _ := json.Marshal(map[string]any{"id": request["id"], "error": map[string]any{"code": s.refuse}})
			conn.Write(append(answer, '\n'))
			conn.Close()
			continue
		}
		answer, _ := json.Marshal(map[string]any{"id": request["id"], "result": map[string]any{"type": "subscription_started"}})
		conn.Write(append(answer, '\n'))
		s.mu.Lock()
		s.clients = append(s.clients, conn)
		s.mu.Unlock()
	}
}

func (s *fakeHerdrServer) waitSubscribers(count int) {
	s.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		n := len(s.clients)
		s.mu.Unlock()
		if n >= count {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Fatalf("expected %d subscribers", count)
}

func (s *fakeHerdrServer) emit(event string, data map[string]any) {
	line, _ := json.Marshal(map[string]any{"event": event, "data": data})
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.clients {
		conn.Write(append(line, '\n'))
	}
}

func (s *fakeHerdrServer) subscriptions() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, _ := json.Marshal(s.requests[len(s.requests)-1]["params"].(map[string]any)["subscriptions"])
	return string(data)
}

func (s *fakeHerdrServer) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.clients {
		conn.Close()
	}
	s.clients = nil
	s.listener.Close()
}

// shortDir is a directory near /tmp: a Unix socket path is short (104 bytes on macOS).
func shortDir(t *testing.T) string {
	dir, err := os.MkdirTemp("/tmp", "ev-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func paneExited() []*jsonvalue.Object {
	return []*jsonvalue.Object{jsonvalue.NewObject("type", "pane.exited")}
}

// test_subscribe_then_events_and_timeouts
func TestSubscribeThenEventsAndTimeouts(t *testing.T) {
	sock := filepath.Join(shortDir(t), "h.sock")
	server := newFakeHerdrServer(t, sock, "")
	sub, err := Subscribe(paneExited(), sock, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if got := server.subscriptions(); got != `[{"type":"pane.exited"}]` {
		t.Fatalf("subscriptions %s", got)
	}
	if event, err := sub.Next(0.05); event != nil || err != nil {
		t.Fatalf("an event before any: %v %v", event, err)
	}
	server.waitSubscribers(1)
	server.emit("pane_exited", map[string]any{"pane_id": "w1:p2", "workspace_id": "w1"})
	event, err := sub.Next(5)
	if err != nil || event.Str("event") != "pane_exited" || PaneOf(event) != "w1:p2" {
		t.Fatalf("%v %v", event, err)
	}
	updated, _ := jsonvalue.DecodeString(`{"event": "pane_updated", "data": {"pane": {"pane_id": "w1:p3"}}}`)
	if got := PaneOf(updated.(*jsonvalue.Object)); got != "w1:p3" {
		t.Fatalf("pane_of %q", got)
	}
}

// test_refusal_missing_socket_and_dropped_stream_are_unavailable
func TestRefusalMissingSocketAndDroppedStreamAreUnavailable(t *testing.T) {
	dir := shortDir(t)
	sock := filepath.Join(dir, "h.sock")
	server := newFakeHerdrServer(t, sock, "unknown_method")
	_, err := Subscribe(paneExited(), sock, 5)
	var unavailable *ErrEventsUnavailable
	if !asUnavailable(err, &unavailable) || !strings.Contains(err.Error(), "unknown_method") {
		t.Fatalf("refused: %v", err)
	}
	if _, err := Subscribe(nil, filepath.Join(dir, "missing.sock"), 5); !asUnavailable(err, &unavailable) {
		t.Fatalf("missing socket: %v", err)
	}
	server.close()
	os.Remove(sock)
	server = newFakeHerdrServer(t, sock, "")
	sub, err := Subscribe(nil, sock, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	server.waitSubscribers(1)
	server.mu.Lock()
	server.clients[0].Close()
	server.mu.Unlock()
	if _, err := sub.Next(5); !asUnavailable(err, &unavailable) {
		t.Fatalf("dropped stream: %v", err)
	}
}

func asUnavailable(err error, target **ErrEventsUnavailable) bool {
	found, ok := err.(*ErrEventsUnavailable)
	if ok {
		*target = found
	}
	return ok
}

// test_a_waker_ends_a_wait_at_once_and_the_stream_still_delivers
func TestAWakerEndsAWaitAtOnceAndTheStreamStillDelivers(t *testing.T) {
	sock := filepath.Join(shortDir(t), "h.sock")
	server := newFakeHerdrServer(t, sock, "")
	sub, err := Subscribe(paneExited(), sock, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	waker := NewWaker()
	sub.WakeOn(waker)
	server.waitSubscribers(1)
	time.AfterFunc(200*time.Millisecond, waker.Set)
	started := time.Now()
	if event, err := sub.Next(20); event != nil || err != nil {
		t.Fatalf("woken: %v %v", event, err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the waker took %v", elapsed)
	}
	if event, err := sub.Next(0.05); event != nil || err != nil { // cleared: the next wait waits again
		t.Fatalf("after the wake: %v %v", event, err)
	}
	server.emit("pane_exited", map[string]any{"pane_id": "w1:p2"})
	if event, err := sub.Next(5); err != nil || PaneOf(event) != "w1:p2" {
		t.Fatalf("%v %v", event, err)
	}
}

// test_socket_path_prefers_the_session_variable
func TestSocketPathPrefersTheSessionVariable(t *testing.T) {
	sock := filepath.Join(shortDir(t), "h.sock")
	t.Setenv("HERDR_SOCKET_PATH", sock)
	if got := SocketPath(); got != sock {
		t.Fatalf("%q", got)
	}
}

// A closed subscription fails every Next at once, the second as the first, and a Close beside a Next is no race
// (review A4 of PR #323; run under -race).
func TestAClosedSubscriptionFailsEveryNextAtOnce(t *testing.T) {
	sock := filepath.Join(shortDir(t), "h.sock")
	newFakeHerdrServer(t, sock, "")
	sub, err := Subscribe(paneExited(), sock, 5)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); sub.Next(0.2) }()
	sub.Close()
	<-done
	var unavailable *ErrEventsUnavailable
	for attempt := range 3 {
		began := time.Now()
		if _, err := sub.Next(5); !asUnavailable(err, &unavailable) || time.Since(began) > time.Second {
			t.Fatalf("Next %d after Close: %v after %s", attempt+1, err, time.Since(began))
		}
	}
}
