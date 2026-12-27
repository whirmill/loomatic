package lane

// The stream of `lane subscribe --mine` to one other machine (#552): one held SSH call per machine, whose `lane
// forwarded` runs the listener there (subscribe_there.go) for the caller's lanes on it. This file: what crosses it, and
// this machine's end of the call; what the listener here does with it is subscribe_far.go.
//
// After the envelope each side writes JSON lines; the peer's begin with StreamMark and carry the envelope's nonce, so
// that nothing a login shell prints reads as one. The caller writes only once the peer's first frame came (the envelope
// is read as one line).
//
//	peer:   hello; serving + missing (lanes: instances); event (its number) + its fields; place; rows + quota; pong
//	caller: lanes (all of them, each time they change); ack or skip (an event's number); ping
//
// An event, a place and rows are each about one lane, named with the instance the caller asked for (lane, expect).
//
// The order is the guarantee: an event's rows and place come only after its ack, and its ack only after its line was
// written here. Whatever ends the stream in between, the event is told again under the same id. Pings both ways end a
// stream whose connection died with no end of input: neither side takes one silent for StreamSilenceS for alive.

import (
	"bufio"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// SubscribeCommand is the forwarded command of a stream.
const SubscribeCommand = "subscribe"

// StreamMark begins the peer's lines of a stream.
const StreamMark = "\x1elane-stream "

const (
	// StreamPingS is how often the caller's side pings; StreamSilenceS how long either side goes without a line from the
	// other before it takes the stream for dead (its first line included).
	StreamPingS    = 15.0
	StreamSilenceS = 60.0
	// StreamRetryS and StreamRetryMaxS bound the pause before a stream is started again, doubled each time it fails; one
	// that served for StreamRetryMaxS starts over from the first.
	StreamRetryS    = 1.0
	StreamRetryMaxS = 60.0
	// streamStopS is how long a stream this side ends has to end by itself.
	streamStopS = 2.0
	// streamStderrMax is how much of ssh's stderr is kept, for the reason of its end.
	streamStderrMax = 4096
)

// streamCall is a stream's running process: its pid, its ends, what stops it and what waits for it (its exit code and
// the end of its stderr).
type streamCall struct {
	PID  int64
	In   io.WriteCloser
	Out  io.ReadCloser
	Kill func()
	Wait func() (int, string)
}

// end stops the process: the peer's input ends with it, and so does this side's reading, a child of ssh that still holds
// its output or not.
func (c *streamCall) end() {
	c.In.Close()
	c.Kill()
	time.AfterFunc(ReaderJoinS*time.Second, func() { c.Out.Close() })
}

// dialStream starts target's stream (a seam: a test answers as the peer).
var dialStream = dialForwarded

func dialForwarded(target Target, iface int) (*streamCall, error) {
	argv := forwardArgv(target, iface)
	process := exec.Command(argv[0], argv[1:]...)
	errs := &tailWriter{max: streamStderrMax}
	process.Stderr = errs
	process.WaitDelay = ReaderJoinS * time.Second // a child of it may hold its stderr longer
	in, err := process.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := process.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	if err := process.Start(); err != nil {
		return nil, Fail("%s", startErrorText(err, argv[0]))
	}
	Current.Add(process) // stopped with this listener
	return &streamCall{PID: int64(process.Process.Pid), In: in, Out: out,
		Kill: func() { process.Process.Kill() },
		Wait: func() (int, string) {
			process.Wait()
			Current.Remove(process)
			return provider.ExitCode(process.ProcessState), errs.text()
		}}, nil
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	mu   sync.Mutex
	max  int
	data []byte
}

func (w *tailWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.data = append(w.data, data...)
	if over := len(w.data) - w.max; over > 0 {
		w.data = append([]byte(nil), w.data[over:]...)
	}
	return len(data), nil
}

func (w *tailWriter) text() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return replaceInvalid(append([]byte(nil), w.data...))
}

// streamEnd is how a stream ended: why ("" for by itself, with nothing left there), and whether the peer refused it.
type streamEnd struct {
	why     string
	refused bool
}

// streamLink is this side of one stream, from its start to its end. Its frames and its end go to post, in order, on its
// own goroutine; send, stop and ended may be called from any other.
type streamLink struct {
	target Target
	nonce  string
	post   func(frame *jsonvalue.Object, end *streamEnd)
	done   chan struct{} // closed once its process ended and all was posted

	mu      sync.Mutex
	call    *streamCall
	last    time.Time // the peer's last line
	heard   bool      // it wrote one: it reads this side's
	stopped bool      // ended by this side
	silent  bool      // ended for the peer's silence
	over    bool
}

// openStream starts a stream to target on command (Payload: the lanes).
func openStream(target Target, command *Command, post func(*jsonvalue.Object, *streamEnd)) *streamLink {
	s := &streamLink{target: target, nonce: tokenHex(16), post: post, done: make(chan struct{}), last: time.Now()}
	text, err := jsonvalue.Dumps(envelopeOf(command, target, s.nonce), jsonout.Options{UTF8: true})
	go func() {
		defer close(s.done)
		if err != nil {
			s.post(nil, &streamEnd{why: errText(err)})
			return
		}
		s.run(text+"\n", commandInterface(command))
	}()
	return s
}

func (s *streamLink) run(envelope string, iface int) {
	call, err := dialStream(s.target, iface)
	if err != nil {
		s.finish()
		s.post(nil, &streamEnd{why: errText(err)})
		return
	}
	s.mu.Lock()
	s.call = call
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		call.end()
	}
	exited := make(chan struct{})
	go s.keepAlive(exited)
	go io.WriteString(call.In, envelope) // ends with the process at the latest, whatever ssh waits for
	trailer := s.read(call.Out)
	s.finish()
	call.In.Close()
	timer := time.AfterFunc(seconds(streamStopS), call.Kill) // its output ended: it is ending
	code, errs := call.Wait()
	timer.Stop()
	close(exited)
	s.post(nil, s.endOf(code, errs, trailer))
}

// read posts the peer's frames until its output ends: its trailer, if one came.
func (s *streamLink) read(out io.Reader) *jsonvalue.Object {
	var trailer *jsonvalue.Object
	reader := bufio.NewReader(out)
	for {
		raw, err := reader.ReadString('\n')
		if err != nil { // a line cut short is no line
			return trailer
		}
		raw = replaceInvalid([]byte(raw))
		if rest, ok := strings.CutPrefix(raw, Trailer); ok {
			// a refusal before the envelope was read carries no nonce
			if data := jsonvalue.DecodeObject(rest); data != nil && (jsonvalue.Eq(data.Value("nonce"), s.nonce) ||
				!data.Has("nonce") && data.Truthy("error")) {
				trailer = data
			}
			continue
		}
		rest, ok := strings.CutPrefix(raw, StreamMark)
		if !ok {
			continue
		}
		frame := jsonvalue.DecodeObject(rest)
		if frame == nil || !jsonvalue.Eq(frame.Value("nonce"), s.nonce) {
			continue
		}
		s.mu.Lock()
		s.last, s.heard = time.Now(), true
		s.mu.Unlock()
		if !frame.Has("hello") && !frame.Has("pong") {
			s.post(frame, nil)
		}
	}
}

// keepAlive pings the peer and ends the stream once it is silent for StreamSilenceS, until exited.
func (s *streamLink) keepAlive(exited <-chan struct{}) {
	ticker := time.NewTicker(seconds(StreamPingS))
	defer ticker.Stop()
	for {
		select {
		case <-exited:
			return
		case <-ticker.C:
		}
		s.mu.Lock()
		call, heard, silent := s.call, s.heard, time.Since(s.last) >= seconds(StreamSilenceS)
		s.silent = s.silent || silent
		s.mu.Unlock()
		if silent {
			call.end()
			return
		}
		if heard {
			go s.send(jsonvalue.NewObject("ping", 1)) // never holds the check of the peer's silence
		}
	}
}

// send writes one line to the peer; false once the stream ended or the peer wrote nothing yet.
func (s *streamLink) send(message *jsonvalue.Object) bool {
	s.mu.Lock()
	call, open := s.call, s.heard && !s.over
	s.mu.Unlock()
	if !open {
		return false
	}
	_, err := io.WriteString(call.In, jsonLine(message)+"\n")
	return err == nil
}

func (s *streamLink) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.over = true
}

// ended is whether the peer is gone: an event read from it before is told again by the next stream.
func (s *streamLink) ended() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.over
}

// pid is its process's (0 before it started).
func (s *streamLink) pid() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.call == nil {
		return 0
	}
	return s.call.PID
}

// stop ends the stream: the peer ends on the end of its input, and the process is stopped past streamStopS.
func (s *streamLink) stop() {
	s.mu.Lock()
	call, first := s.call, !s.stopped
	s.stopped = true
	s.mu.Unlock()
	if call == nil || !first {
		return
	}
	call.In.Close()
	go func() {
		select {
		case <-s.done:
		case <-time.After(seconds(streamStopS)):
			call.end()
		}
	}()
}

// endOf says how the stream ended.
func (s *streamLink) endOf(code int, errs string, trailer *jsonvalue.Object) *streamEnd {
	s.mu.Lock()
	silent := s.silent
	s.mu.Unlock()
	detail := tail(collapseSpaces(errs), 200)
	switch {
	case silent:
		return &streamEnd{why: "it stopped answering"}
	case trailer.Truthy("error"):
		if name := jsonvalue.Str(trailer.Value("error")); name == "envelope" || name == "interface" {
			return &streamEnd{why: "its lane streams no events to this one (sync the mux component on the machine that is " +
				"behind: installer/sync install --yes --skip-dependency-install)", refused: true}
		}
		return &streamEnd{why: cut(jsonvalue.Str(trailer.Value("message")), 200), refused: true}
	case trailer != nil && code == 0:
		return &streamEnd{}
	}
	return &streamEnd{why: orDefault(detail, "exit "+jsonvalue.Str(code))}
}
