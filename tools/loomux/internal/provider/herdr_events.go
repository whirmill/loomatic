package provider

// Herdr's event bus (the Python's herdr_events): one subscription on the API socket. `events.subscribe` is a socket
// request (newline-delimited JSON); a subscription answers `subscription_started`, then streams
// {"event": ..., "data": {...}} messages until the socket closes.

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// ErrEventsUnavailable is no socket, a server without the method, or a dropped connection.
type ErrEventsUnavailable struct{ Message string }

func (e *ErrEventsUnavailable) Error() string { return e.Message }

// SocketPath is the socket of the session this process runs in: HERDR_SOCKET_PATH, else the default one when it
// exists; "" for none.
func SocketPath() string {
	if named := os.Getenv("HERDR_SOCKET_PATH"); named != "" {
		return named
	}
	path := filepath.Join(shared.Home(), ".config/herdr/herdr.sock")
	if _, err := os.Stat(path); err == nil {
		return path
	}
	return ""
}

// Subscription is one events.subscribe on a Herdr socket.
type Subscription struct {
	conn    net.Conn
	mu      sync.Mutex
	buffer  []byte
	waker   *Waker
	reading chan readResult
}

type readResult struct {
	data []byte
	err  error
}

// Subscribe subscribes to subscriptions on path ("": SocketPath).
func Subscribe(subscriptions []*jsonvalue.Object, path string, connectTimeout float64) (*Subscription, error) {
	if path == "" {
		path = SocketPath()
	}
	if path == "" {
		return nil, &ErrEventsUnavailable{"no Herdr socket (HERDR_SOCKET_PATH unset)"}
	}
	conn, err := net.DialTimeout("unix", path, seconds(connectTimeout))
	if err != nil {
		return nil, &ErrEventsUnavailable{"events.subscribe: " + socketError(err)}
	}
	subscription := &Subscription{conn: conn}
	items := make([]any, len(subscriptions))
	for index, item := range subscriptions {
		items[index] = item
	}
	request := jsonvalue.NewObject("id", fmt.Sprintf("herdr-events-%d", os.Getpid()), "method", "events.subscribe",
		"params", jsonvalue.NewObject("subscriptions", items))
	conn.SetWriteDeadline(time.Now().Add(seconds(connectTimeout)))
	if _, err := conn.Write([]byte(jsonvalue.Dump(request) + "\n")); err != nil {
		subscription.Close()
		return nil, &ErrEventsUnavailable{"events.subscribe: " + socketError(err)}
	}
	answer, err := subscription.read(connectTimeout)
	if err != nil {
		subscription.Close()
		return nil, &ErrEventsUnavailable{"events.subscribe: " + err.Error()}
	}
	result, _ := jsonvalue.Get(answer, "result").(*jsonvalue.Object)
	if answer == nil || result.Value("type") != "subscription_started" {
		subscription.Close()
		code := jsonvalue.Get(jsonvalue.Get(answer, "error"), "code")
		if !jsonvalue.Truthy(code) {
			code = "no answer"
		}
		return nil, &ErrEventsUnavailable{fmt.Sprintf("events.subscribe refused (%s)", jsonvalue.Str(code))}
	}
	return subscription, nil
}

func socketError(err error) string {
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Err != nil {
		var syscallErr *os.SyscallError
		if errors.As(opErr.Err, &syscallErr) {
			return shared.OSErrorText(syscallErr.Err)
		}
		if opErr.Timeout() {
			return "timed out"
		}
	}
	return shared.OSErrorText(err)
}

// Close closes the socket.
func (s *Subscription) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		s.conn.Close()
		s.conn = nil
	}
}

// WakeOn lets waker end a Next at once, with no event.
func (s *Subscription) WakeOn(waker *Waker) { s.waker = waker }

// read is the next message, or nil when timeout seconds pass without one (or the waker is set).
func (s *Subscription) read(timeout float64) (*jsonvalue.Object, error) {
	deadline := time.Now().Add(seconds(timeout))
	for bytes.IndexByte(s.buffer, '\n') < 0 {
		left := time.Until(deadline)
		if left <= 0 {
			return nil, nil
		}
		chunk, err, ok := s.chunk(left)
		if !ok {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if len(chunk) == 0 {
			return nil, errors.New("the Herdr server closed the event stream")
		}
		s.buffer = append(s.buffer, chunk...)
	}
	index := bytes.IndexByte(s.buffer, '\n')
	line := s.buffer[:index]
	s.buffer = append([]byte{}, s.buffer[index+1:]...)
	value, err := jsonvalue.Decode(line)
	if err != nil {
		return nil, err
	}
	object, _ := value.(*jsonvalue.Object)
	if object == nil {
		object = jsonvalue.NewObject()
	}
	return object, nil
}

// chunk reads once from the socket within left: (data, err, true), or ok false at the timeout or a wake (a read
// still in flight is kept for the next call).
func (s *Subscription) chunk(left time.Duration) ([]byte, error, bool) {
	if s.reading == nil {
		s.mu.Lock()
		conn := s.conn
		s.mu.Unlock()
		if conn == nil { // closed: every read fails at once, as on Python's closed socket
			return nil, errors.New("[Errno 9] Bad file descriptor"), true
		}
		s.reading = make(chan readResult, 1)
		go func(out chan readResult) {
			buffer := make([]byte, 65536)
			conn.SetReadDeadline(time.Time{})
			n, err := conn.Read(buffer)
			if n > 0 {
				out <- readResult{buffer[:n], nil}
				return
			}
			if err != nil && errors.Is(err, net.ErrClosed) {
				out <- readResult{nil, errors.New("[Errno 9] Bad file descriptor")}
				return
			}
			out <- readResult{nil, nil}
		}(s.reading)
	}
	var woken <-chan struct{}
	if s.waker != nil {
		woken = s.waker.C()
	}
	timer := time.NewTimer(left)
	defer timer.Stop()
	select {
	case result := <-s.reading:
		s.reading = nil
		return result.data, result.err, true
	case <-woken:
		return nil, nil, false
	case <-timer.C:
		return nil, nil, false
	}
}

// Next is the next event as {"event": name, "data": {...}}, or nil at the timeout.
func (s *Subscription) Next(timeout float64) (*jsonvalue.Object, error) {
	deadline := time.Now().Add(seconds(max(0, timeout)))
	for {
		message, err := s.read(max(0, time.Until(deadline).Seconds()))
		if err != nil {
			return nil, &ErrEventsUnavailable{err.Error()}
		}
		if message == nil || message.Has("event") {
			return message, nil
		}
	}
}

// PaneOf is the pane an event is about (pane.updated nests it under data.pane).
func PaneOf(event *jsonvalue.Object) string {
	data := event.Value("data")
	if !jsonvalue.Truthy(data) {
		return ""
	}
	if pane := jsonvalue.Get(data, "pane_id"); jsonvalue.Truthy(pane) {
		return jsonvalue.Str(pane)
	}
	nested := jsonvalue.Get(data, "pane")
	if pane := jsonvalue.Get(nested, "pane_id"); jsonvalue.Truthy(pane) {
		return jsonvalue.Str(pane)
	}
	return ""
}
