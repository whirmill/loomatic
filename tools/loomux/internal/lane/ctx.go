package lane

// The mutable state of one lane process (mux_lane/ctx.py). Main resets it (resetCtx); an in-process test does too.

import (
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// runningCalls is ctx.CURRENT: the running multiplexer and ssh calls, stopped with this wait (provider.Running).
type runningCalls struct {
	mu    sync.Mutex
	calls []*exec.Cmd
}

func (r *runningCalls) Add(command *exec.Cmd) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, command)
}

func (r *runningCalls) Remove(command *exec.Cmd) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index, held := range r.calls {
		if held == command {
			r.calls = append(r.calls[:index:index], r.calls[index+1:]...)
			return
		}
	}
}

// Terminate sends SIGTERM to every running call.
func (r *runningCalls) Terminate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, command := range r.calls {
		if command.Process != nil {
			command.Process.Signal(syscall.SIGTERM)
		}
	}
}

// Current is ctx.CURRENT.
var Current = &runningCalls{}

// StopSignals are the signals a wait's or watch's stop handler takes.
var StopSignals = []os.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT}

// The process's state (ctx.py's module variables).
var (
	ReplacedMarkers []string // this wait's or watch's replacement markers (stoppedWith reads them)
	Checkpointed    bool     // this wait ended on a non-settling event (exit 4)
	Notice          bool     // ...the job notice
	Reported        []string // the once-per-send outcomes reported after the last wait; nil when unknown
	ReportedKnown   bool
	Delivery        []*staged // the outcomes this wait or watch gives its caller (delivery.stage, delivery.commit)
	Caller          = "default"
	Delivering      bool
	Stopping        bool
	WatchLines      = map[string]string{}
	Backend         string // the lane being worked on's multiplexer ("" means the launcher's)
	LauncherBackend string // the launcher's ("" for none chosen)
	Tool            = "lane"
	Sub             *SubLane          // the coordinator lane a start runs in
	Forwarded       *Envelope         // a command another machine forwarded here
	Overlay         string            // a forwarded command's scratch directory ("" for none)
	ForwardResult   *jsonvalue.Object // what a forwarded command adds to its trailer, else nil
	StartTouched    bool              // a start went past its last refusal that makes nothing (#407: created: false)
	AtStop          []func()
	ArchivedDirs    = map[string]string{}  // lane directory -> its archive (pruning.archive), per call
	Live            = map[string]*fileID{} // lane directory -> its identity at arm (nil: it had none)
)

// fileID is a directory's (device, inode).
type fileID struct{ Dev, Ino uint64 }

// stopMu orders a stop handler against the main flow's delivery: Python ran a handler between two bytecodes of the
// main thread, Go runs it on its own goroutine.
var stopMu sync.Mutex

// stopInstalled is whether a stop handler of this tool is installed (signal.getsignal is one of ours).
var stopInstalled bool

// resetCtx is a fresh process's state.
func resetCtx() {
	ReplacedMarkers, Checkpointed, Notice, Reported, ReportedKnown = nil, false, false, nil, false
	Delivery, Caller, Delivering, Stopping = nil, "default", false, false
	WatchLines = map[string]string{}
	Backend, LauncherBackend, Tool, Sub = "", "", "lane", nil
	Forwarded, Overlay, ForwardResult, AtStop = nil, "", nil, nil
	StartTouched, placingToken = false, ""
	clearCall()
	instances = map[string]LaneBackend{}
}

// clearCall starts a wait's or watch's own archive and live-directory maps.
func clearCall() {
	ArchivedDirs = map[string]string{}
	Live = map[string]*fileID{}
}

// atStop adds what a stop cleans before the process exits (AtStop, under stopMu: the stop handler runs on its own
// goroutine).
func atStop(cleanup func()) {
	stopMu.Lock()
	AtStop = append(AtStop, cleanup)
	stopMu.Unlock()
}

// runAtStop runs what a stopped wait or watch cleans before it exits, last added first: each taken from AtStop under
// stopMu, run outside it.
func runAtStop() {
	for {
		stopMu.Lock()
		if len(AtStop) == 0 {
			stopMu.Unlock()
			return
		}
		last := AtStop[len(AtStop)-1]
		AtStop = AtStop[:len(AtStop)-1]
		stopMu.Unlock()
		func() {
			defer func() { recover() }()
			last()
		}()
	}
}

// awaitStop is the main flow's end once a stop owns the process: it waits for the stop handler's exit (a seam: a test
// ends its goroutine instead).
var awaitStop = func() { select {} }

// The stop handlers installed, the last one current (signal.signal's handler as a stack: each install's restore
// puts the one before it back); with none the stop signals take their default action again.
var (
	stopHandlers []*stopHandler
	stopChannel  chan os.Signal
)

type stopHandler struct{ run func(os.Signal) }

// installStop is signal.signal(signum, handler) for every stop signal: handler runs on its own goroutine, never
// while the main flow delivers (beginDelivering), at most once (Stopping). It returns the restore.
func installStop(handler func(os.Signal)) func() {
	entry := &stopHandler{handler}
	stopMu.Lock()
	stopHandlers = append(stopHandlers, entry)
	stopInstalled = true
	if stopChannel == nil {
		stopChannel = make(chan os.Signal, 4)
		signal.Notify(stopChannel, StopSignals...)
		go stopLoop(stopChannel)
	}
	stopMu.Unlock()
	return func() {
		stopMu.Lock()
		defer stopMu.Unlock()
		for index, held := range stopHandlers {
			if held == entry {
				stopHandlers = append(stopHandlers[:index:index], stopHandlers[index+1:]...)
				break
			}
		}
		stopInstalled = len(stopHandlers) > 0
		if !stopInstalled && stopChannel != nil {
			signal.Stop(stopChannel) // no signal reaches it after this: closing it ends its stopLoop
			signal.Reset(StopSignals...)
			close(stopChannel)
			stopChannel = nil
		}
	}
}

// installEarlyStop is a handler that runs even while another is being installed: forwarded.stopped_early's, which
// ignores every later stop signal.
func stopLoop(channel chan os.Signal) {
	for sig := range channel {
		stopMu.Lock()
		if len(stopHandlers) == 0 || Delivering || Stopping {
			stopMu.Unlock()
			continue
		}
		Stopping = true
		handler := stopHandlers[len(stopHandlers)-1]
		stopMu.Unlock()
		handler.run(sig)
	}
}

// stopIfReplaced runs the stop handler, as SIGTERM would, when a replacement marker names this process: a wait or
// watch a newer one left running while it settled (ReplaceRunning, WatchMain: #444) and that stopped settling (its
// lane was sent to before it could deliver) ends as replaced, never as a second wait on the lane. Never while it
// delivers, and at most once (Stopping).
func stopIfReplaced() {
	named := false
	for _, marker := range ReplacedMarkers {
		if pid, ok := jsonvalue.Int(readJSON(marker).Value("pid")); ok && pid == int64(os.Getpid()) {
			named = true
		}
	}
	if !named {
		return
	}
	stopMu.Lock()
	if len(stopHandlers) == 0 || Delivering || Stopping {
		stopMu.Unlock()
		return
	}
	Stopping = true
	handler := stopHandlers[len(stopHandlers)-1]
	stopMu.Unlock()
	handler.run(syscall.SIGTERM)
}

// dropReplaced removes the replacement markers that name this process: a newer wait or watch left it running while it
// settled, and it delivered (#444).
func dropReplaced() {
	for _, marker := range ReplacedMarkers {
		if pid, ok := jsonvalue.Int(readJSON(marker).Value("pid")); ok && pid == int64(os.Getpid()) {
			os.Remove(marker)
		}
	}
}

// beginDelivering sets Delivering (a stop signal from now on is a no-op); a stop already under way owns the process:
// this goroutine waits for its exit.
func beginDelivering() {
	stopMu.Lock()
	if Stopping {
		stopMu.Unlock()
		select {}
	}
	Delivering = true
	stopMu.Unlock()
}

func endDelivering() {
	stopMu.Lock()
	Delivering = false
	stopMu.Unlock()
}

// stoppedWith is ctx.stopped_with: a finished call that died of a stop signal while a replacement marker of this
// process names it was stopped with this process: that signal is raised here (the stop handler exits the process).
func stoppedWith(code int) {
	if code >= 0 {
		return
	}
	sig := syscall.Signal(-code)
	known := false
	for _, stop := range StopSignals {
		if stop == sig {
			known = true
		}
	}
	stopMu.Lock()
	installed := stopInstalled
	stopMu.Unlock()
	if !known || !installed {
		return
	}
	for _, marker := range ReplacedMarkers {
		if namesThisProcess(marker) {
			raiseStop(sig)
		}
	}
}

// raiseStop raises sig in this process; the stop handler ends it (a seam: the Python test catches the signal).
var raiseStop = func(sig syscall.Signal) {
	syscall.Kill(os.Getpid(), sig)
	select {}
}

func namesThisProcess(marker string) bool {
	record := jsonvalue.ReadObject(marker)
	if record == nil {
		return false
	}
	pid, ok := jsonvalue.Int(record.Value("pid"))
	return ok && pid == int64(os.Getpid())
}
