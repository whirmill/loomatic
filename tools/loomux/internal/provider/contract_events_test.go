package provider_test

// test_mux_provider_contract.py: event streams (the lane engine's own event cases are the engine lane's).

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// eventServer is a Herdr event bus: it accepts subscriptions and pushes events (as the provider's stream reads them).
type eventServer struct {
	listener net.Listener
	mu       sync.Mutex
	clients  []net.Conn
}

func newEventServer(t *testing.T, path string) *eventServer {
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	s := &eventServer{listener: listener}
	go s.serve()
	t.Cleanup(s.close)
	return s
}

func (s *eventServer) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		line, _ := bufio.NewReader(conn).ReadBytes('\n')
		var request map[string]any
		json.Unmarshal(line, &request)
		answer, _ := json.Marshal(map[string]any{"id": request["id"], "result": map[string]any{
			"type": "subscription_started"}})
		conn.Write(append(answer, '\n'))
		s.mu.Lock()
		s.clients = append(s.clients, conn)
		s.mu.Unlock()
	}
}

func (s *eventServer) connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clients) > 0
}

func (s *eventServer) emit(event string, data map[string]any) {
	line, _ := json.Marshal(map[string]any{"event": event, "data": data})
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.clients {
		conn.Write(append(line, '\n'))
	}
}

func (s *eventServer) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.clients {
		conn.Close()
	}
	s.listener.Close()
}

func waitConnected(t *testing.T, server *eventServer) {
	deadline := time.Now().Add(10 * time.Second)
	for !server.connected() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
}

func eventsUnavailable(t *testing.T, err error) {
	t.Helper()
	if code, _ := provider.CodeOf(err); code != provider.EventsUnavailable {
		t.Fatalf("%v: code %q, want %s", err, code, provider.EventsUnavailable)
	}
}

// test_events_stream_an_agents_state_change
func TestEventsStreamAnAgentsStateChange(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		if h.name == "rex" {
			ids, err := h.p.OpenPane(h.workspace, "job-late", h.base, []string{"sh", "-c",
				`sleep 1.5; printf '\033]7501;state=working:app=fake\033\\'; sleep 60`}, nil)
			if err != nil {
				t.Fatal(err)
			}
			pane := h.paneOf(ids)
			stream, err := h.p.Events([]string{pane})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			var event *provider.Event
			deadline := time.Now().Add(20 * time.Second)
			for time.Now().Before(deadline) && (event == nil || event.Kind != "state") {
				event, _ = stream.Next(1)
			}
			if event == nil {
				t.Fatal("no state event")
			}
			want(t, []any{event.Kind, event.Panes, event.State}, []any{"state", []string{pane}, "working"})
			return
		}
		path := filepath.Join(h.base, "h.sock")
		server := newEventServer(t, path)
		t.Setenv("HERDR_SOCKET_PATH", path)
		stream, err := h.p.Events([]string{"w1:p5"})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		waitConnected(t, server)
		server.emit("pane_agent_status_changed", map[string]any{"pane_id": "w1:p5", "agent_status": "blocked"})
		event, err := stream.Next(5)
		if err != nil || event == nil {
			t.Fatal(event, err)
		}
		want(t, []any{event.Kind, event.Panes, event.State}, []any{"state", []string{"w1:p5"}, "blocked"})
	})
}

// test_events_run_on_the_providers_own_cli_and_fail_as_its_error
func TestEventsRunOnTheProvidersOwnCLIAndFailAsItsError(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		if h.name == "rex" {
			t.Setenv("LANE_REX", filepath.Join(h.base, "no-such-rex"))
			t.Setenv("LOOMUX_SERVICE_REX", filepath.Join(h.base, "no-such-rex"))
			stream, err := h.p.Events([]string{h.caller})
			if err != nil {
				t.Fatal(err)
			}
			if event, _ := stream.Next(0.1); event != nil {
				t.Fatal("an event", event)
			}
			stream.Close()
			if len(rowsOf(h.calls(), "events")) == 0 {
				t.Fatal("rex events never ran")
			}
			t.Setenv("FAKE_REX_NO_EVENTS", "1")
			_, err = h.p.Events([]string{h.caller})
			errorWith(t, err, "rex events")
			return
		}
		t.Setenv("HERDR_SOCKET_PATH", filepath.Join(h.base, "no-server.sock"))
		_, err := h.p.Events([]string{herdrCaller})
		errorWith(t, err, "herdr events")
		path := filepath.Join(h.base, "h.sock")
		server := newEventServer(t, path)
		t.Setenv("HERDR_SOCKET_PATH", path)
		stream, err := h.p.Events([]string{herdrCaller})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		waitConnected(t, server)
		server.close()
		_, err = stream.Next(5)
		errorWith(t, err, "herdr events")
	})
}

// test_an_event_streams_failure_carries_the_events_unavailable_code (and
// test_an_event_streams_failure_code_is_readable_whatever_error_factory_the_tool_gave: Go's one error type keeps the
// code whatever the tool does with the message; the fake's half below)
func TestAnEventStreamsFailureCarriesTheEventsUnavailableCode(t *testing.T) {
	each(t, real, func(t *testing.T, h *harness) {
		if h.name == "rex" {
			t.Setenv("FAKE_REX_EVENTS_DIE_AFTER", "0.5")
			stream, err := h.p.Events([]string{h.caller})
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for err == nil && time.Now().Before(deadline) {
				_, err = stream.Next(1)
			}
			stream.Close()
			errorWith(t, err, "rex events ended")
			eventsUnavailable(t, err)
			t.Setenv("FAKE_REX_NO_EVENTS", "1")
			_, err = h.p.Events([]string{h.caller})
			eventsUnavailable(t, err)
			return
		}
		t.Setenv("HERDR_SOCKET_PATH", filepath.Join(h.base, "no-server.sock"))
		_, err := h.p.Events([]string{herdrCaller})
		eventsUnavailable(t, err)
		path := filepath.Join(h.base, "h.sock")
		server := newEventServer(t, path)
		t.Setenv("HERDR_SOCKET_PATH", path)
		stream, err := h.p.Events([]string{herdrCaller})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		waitConnected(t, server)
		server.close()
		_, err = stream.Next(5)
		eventsUnavailable(t, err)
	})
}

// test_an_event_streams_failure_code_is_readable_whatever_error_factory_the_tool_gave (the in-memory fake's half)
func TestTheFakesEventFailuresCarryTheirCodes(t *testing.T) {
	h := newHarness(t, "fake")
	h.fake.Streams = false
	_, err := h.fake.Events([]string{"p1"})
	eventsUnavailable(t, err)
	_, err = h.fake.Capture("p404", 0)
	if code, _ := provider.CodeOf(err); code != "pane_not_found" {
		t.Fatalf("%v: code %q", err, code)
	}
}

// test_herdr_events_without_the_event_module_are_the_providers_error: Go's event reader is in this package
// (herdr_events.go), never missing; a socket that is not there is the same error with the same code.
func TestHerdrEventsWithoutASocketAreTheProvidersError(t *testing.T) {
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(t.TempDir(), "h.sock"))
	_, err := provider.New("herdr", "loomux-job").Events([]string{"w1:p1"})
	if err == nil || !strings.HasPrefix(err.Error(), "herdr events: ") {
		t.Fatal(err)
	}
	eventsUnavailable(t, err)
}
