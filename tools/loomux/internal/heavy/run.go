package heavy

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

const usage = "usage: lane-heavy [--wait-min N] [--] <command>..."

// run is `lane-heavy [--wait-min N] [--] <command>...`.
func (d Deps) run(argv []string) (int, error) {
	waitMinutes, given := 0.0, false
	for len(argv) > 0 && strings.HasPrefix(argv[0], "-") {
		option := argv[0]
		argv = argv[1:]
		if option == "--" {
			break
		}
		var value string
		switch {
		case option == "--wait-min" && len(argv) > 0:
			value, argv = argv[0], argv[1:]
		case strings.HasPrefix(option, "--wait-min="):
			value = strings.SplitN(option, "=", 2)[1]
		default:
			return 0, fail("unknown option %s; %s", option, strings.TrimPrefix(usage, "usage: "))
		}
		number, err := shared.PyFloat(value)
		if err != nil {
			return 0, fail("--wait-min %s is not a number", jsonvalue.Quote(value))
		}
		if number < 0 {
			return 0, fail("--wait-min must be at least 0")
		}
		waitMinutes, given = number, true
	}
	if len(argv) == 0 {
		return 0, fail("no command; %s", strings.TrimPrefix(usage, "usage: "))
	}
	if !given {
		waitMinutes = shared.ConstantFloat("mux_heavy.WAIT_MIN", waitMin)
	}
	poll := math.Max(0.01, shared.ConstantFloat("mux_heavy.POLL_S", pollS))
	backstop := math.Max(0.01, shared.ConstantFloat("mux_heavy.BACKSTOP_S", backstopS))
	nice := shared.ConstantInt("mux_heavy.NICE", niceness)
	total, err := MaxSlots()
	if err != nil {
		return 0, err
	}
	if held := os.Getenv(SlotEnv); held != "" { // already inside a slot
		threads := os.Getenv(ThreadsEnv)
		if threads == "" {
			threads = strconv.Itoa(max(1, Cores()/total))
		}
		return d.execute(argv, held, 0, threads, nil, nil), nil // the outer lane-heavy's badge stays its own
	}
	threads := strconv.Itoa(max(1, Cores()/total))
	directory, err := slotDir(true)
	if err != nil {
		return 0, err
	}
	waiting := filepath.Join(directory, "waiting")
	marker := filepath.Join(waiting, fmt.Sprintf("%d.json", os.Getpid()))
	if isDir(waiting) {
		pruneWaiting(waiting)
	}
	slot, fd, busy, err := takeSlot(directory, total)
	if err != nil {
		return 0, err
	}
	var stopped syscall.Signal
	if slot == 0 && waitMinutes > 0 { // 0 tries once: no marker, no notice, no wait
		slot, fd, stopped, err = d.wait(directory, waiting, marker, argv, total, busy, waitMinutes, poll, backstop)
		if err != nil {
			return 0, err
		}
	}
	if stopped != 0 { // die of it, as before the wait handled it
		dieOf(stopped)
		return 128 + int(stopped), nil
	}
	if slot == 0 {
		rows, err := slots(directory)
		if err != nil {
			return 0, err
		}
		var holders strings.Builder
		count := 0
		for _, row := range rows {
			if row.Truthy("busy") {
				count++
				fmt.Fprintf(&holders, "\n  slot %s: %s", jsonvalue.Str(row.Value("slot")), holderLine(row))
			}
		}
		fmt.Fprintf(d.Stderr, "lane-heavy: no free slot after %s min (%d busy); the command did not run: %s%s\nRetry "+
			"later, wait longer (--wait-min N) or check who holds them: lane-heavy status\n",
			jsonvalue.FormatG(waitMinutes), count, shared.Join(argv), holders.String())
		return exTempfail, nil
	}
	info := filepath.Join(directory, fmt.Sprintf("slot-%d.json", slot))
	if err := writeJSON(info, describe(argv), false); err != nil {
		unix.Close(fd)
		return 0, fail("cannot write in the slot directory %s: %s%s", directory, strerror(err), sandboxHint)
	}
	badge := fmt.Sprintf("heavy: slot %d/%d", slot, total)
	shown, released := false, false
	show := func() { shown = true; d.showSlot(badge, badge) }
	release := func() { // once: the descriptor's number may be another file's after its close
		if !released {
			released = true
			os.Remove(info) // while still holding the lock, so a new holder's record is never removed
			closeSlot(fd)   // releases the slot
			if shown {      // after the release: the display never holds the slot longer
				d.showSlot("", badge)
			}
		}
	}
	defer release() // a safety net: execute releases first, while it still catches the signals
	return d.execute(argv, strconv.Itoa(slot), nice, threads, show, release), nil
}

// wait waits for a slot with a waiting marker and the queued notice; TERM or HUP ends it (stopped). It tries the slots
// again when a slot record changes (a release removes it), then retryS later, doubling, while none is free; at least
// every backstop seconds (a holder killed by SIGKILL frees its lock with no file event), every poll seconds once the
// watch broke. Waiters are not queued: the first live try wins.
func (d Deps) wait(directory, waiting, marker string, argv []string, total, busy int, minutes, poll, backstop float64) (
	slot, fd int, stopped syscall.Signal, err error) {
	signals := make(chan os.Signal, 2)
	for _, signum := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(signum) { // one ignored, as under nohup, stays ignored
			signal.Notify(signals, signum)
		}
	}
	shown := false
	defer func() {
		os.Remove(marker)
		if shown {
			d.showQueued("")
		}
		if stopped == 0 {
			signal.Stop(signals)
			// A signal caught before the Stop (with the wake that won, during the try or the clear) still ends the
			// wait: the slot taken is released and the command never starts.
			if got := pending(signals); got != 0 && slot != 0 {
				closeSlot(fd)
				slot, fd, stopped = 0, -1, got
			}
		}
	}()
	os.Mkdir(waiting, 0o700)
	if err := writeJSON(marker, describe(argv), false); err != nil {
		return 0, -1, 0, fail("cannot write in the slot directory %s: %s%s", directory, strerror(err), sandboxHint)
	}
	fmt.Fprintf(d.Stderr, "lane-heavy: no free slot (%d busy); waiting up to %s min for one (lane-heavy status shows "+
		"who holds them)\n", busy, jsonvalue.FormatG(minutes))
	deadline := time.Now().Add(time.Duration(minutes * 60 * float64(time.Second)))
	wake, broken, stopWatch := watchSlots(directory, total, backstop)
	defer stopWatch()
	shown = true
	d.showQueued(fmt.Sprintf("heavy: queued (%d slots busy)", total))
	if got := pending(signals); got != 0 { // caught while the notice was shown: no try
		signal.Stop(signals)
		return 0, -1, got, nil
	}
	if slot, fd, _, err = takeSlot(directory, total); err != nil { // a release before the watch began woke nothing
		return 0, -1, 0, err
	}
	retry := 0.0 // after a wake: the next try's pause, doubling up to the period
	for slot == 0 && time.Now().Before(deadline) {
		period := poll
		if wake != nil {
			period = backstop
		}
		pause := period
		if retry > 0 && retry < period {
			pause = retry
		}
		timer := time.NewTimer(min(seconds(pause), max(0, time.Until(deadline))))
		select {
		case got := <-signals:
			timer.Stop()
			signal.Stop(signals)
			return 0, -1, got.(syscall.Signal), nil
		case <-wake:
			retry = retryS
		case <-broken: // the poll from now on
			wake, broken = nil, nil
		case <-timer.C:
			if retry *= 2; retry >= period {
				retry = 0
			}
		}
		timer.Stop()
		if got := pending(signals); got != 0 { // ready with the wake or the timer, which the select chose
			signal.Stop(signals)
			return 0, -1, got, nil
		}
		if slot, fd, _, err = takeSlot(directory, total); err != nil {
			return 0, -1, 0, err
		}
	}
	return slot, fd, 0, nil
}

// pending is the signal waiting in signals, if any (0 if none), without waiting.
func pending(signals <-chan os.Signal) syscall.Signal {
	select {
	case got := <-signals:
		return got.(syscall.Signal)
	default:
		return 0
	}
}

// watchSlots watches the slot records (shared.FileWatcher: kqueue on macOS, inotify on Linux, else a 0.25 s stat poll)
// until stop: wake (one pending at most) on a change, broken closed when the watch broke. Its goroutine owns the
// watcher, checks stop before each wait and ends within backstop seconds of stop.
func watchSlots(directory string, total int, backstop float64) (wake, broken <-chan struct{}, stop func()) {
	paths := make([]string, 0, total)
	for slot := 1; slot <= total; slot++ {
		paths = append(paths, filepath.Join(directory, fmt.Sprintf("slot-%d.json", slot)))
	}
	watcher := newSlotWatcher(paths)
	woken, gone, done := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	go func() {
		defer watcher.Close()
		for {
			select {
			case <-done:
				return
			default:
			}
			result := watcher.Next(backstop)
			select {
			case <-done:
				return
			default:
			}
			switch result {
			case shared.WatchChanged:
				select {
				case woken <- struct{}{}:
				default:
				}
			case shared.WatchBroken:
				close(gone)
				return
			}
		}
	}()
	return woken, gone, func() { close(done) }
}

// newSlotWatcher watches the slot records (a test breaks it).
var newSlotWatcher = func(paths []string) *shared.FileWatcher { return shared.NewFileWatcher(paths, false) }

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

// showQueued shows (or clears) the slot wait beside the terminal this runs in; display only, silent on any failure.
func (d Deps) showQueued(title string) { d.showSlot(title, "heavy: queued") }

// showSlot shows title with badge (or clears it: title "") beside every terminal this runs in, as this process's own
// record (lane-heavy-<pid>): the slot wait, then the slot held; display only, silent on any failure.
func (d Deps) showSlot(title, badge string) {
	state := "clear"
	if title != "" {
		state = "working"
	}
	for _, terminal := range provider.Terminals(nil) {
		func() {
			defer func() { recover() }()
			p := d.provider(terminal.Name)
			p.SidebarStatus(terminal.IDs, "", "lane-heavy", state, title, provider.StatusOptions{
				Record: fmt.Sprintf("lane-heavy-%d", os.Getpid()), Badge: badge})
		}()
	}
}

func (d Deps) provider(name string) provider.Provider {
	if d.Provider != nil {
		return d.Provider(name)
	}
	return provider.New(name, "lane-heavy")
}

// execute runs the command (niced, TERM and HUP passed on, INT and QUIT left to it) and ends as it did; show (nil
// in a nested lane-heavy) shows the slot held, once TERM, HUP, INT and QUIT are caught, and release (nil there too)
// releases it and clears the badge while they still are, on every path, so no signal leaves the badge shown.
func (d Deps) execute(argv []string, slot string, nice int, threads string, show, release func()) int {
	if nice != 0 {
		// Linux sets a thread's niceness, and a child inherits its forking thread's: this goroutine keeps the
		// reniced thread through the start (never unlocked: the thread ends with the goroutine).
		runtime.LockOSThread()
		renice(nice)
	}
	forwarded := make(chan os.Signal, 4)
	signal.Notify(forwarded, syscall.SIGTERM, syscall.SIGHUP)
	terminal := make(chan os.Signal, 4) // the terminal sends these to the command too: caught, so not inherited
	signal.Notify(terminal, syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Stop(terminal)
	defer signal.Stop(forwarded)
	if release != nil { // deferred after the Stops, so it runs before them: a signal during it is still caught
		defer release()
	}
	if show != nil { // synchronous and bounded, so no badge write lands while the command runs
		show()
	}
	select { // a signal before the command started (while show ran): it does not start
	case got := <-forwarded:
		return endBy(got.(syscall.Signal), release)
	case got := <-terminal: // the terminal's Ctrl-C or Ctrl-\ reached lane-heavy alone: no command to leave it to
		return endBy(got.(syscall.Signal), release)
	default:
	}
	child := exec.Command(argv[0], argv[1:]...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	child.Env = withEnv(os.Environ(), SlotEnv, slot, ThreadsEnv, threads)
	if err := child.Start(); err != nil {
		var execErr *exec.Error
		if errors.As(err, &execErr) || errors.Is(err, syscall.ENOENT) {
			fmt.Fprintf(d.Stderr, "lane-heavy: %s: command not found\n", argv[0])
			return 127
		}
		fmt.Fprintf(d.Stderr, "lane-heavy: %s: %s\n", argv[0], strerror(err))
		return 126
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case got := <-forwarded:
				child.Process.Signal(got)
			case <-terminal:
			case <-done:
				return
			}
		}
	}()
	child.Wait()
	close(done)
	status, _ := child.ProcessState.Sys().(syscall.WaitStatus)
	if !status.Signaled() {
		return child.ProcessState.ExitCode()
	}
	return endBy(status.Signal(), release)
}

// endBy ends lane-heavy by signum, the signal that ended the command or stopped it before it started: it releases the
// slot first (release may be nil), then dies of it, or exits 128 + signum for a crash signal (the command's crash is
// reported; lane-heavy does not crash too).
func endBy(signum syscall.Signal, release func()) int {
	if release != nil {
		release()
	}
	if !crashSignals[signum] {
		dieOf(signum)
	}
	return 128 + int(signum)
}

// closeSlot closes a slot's lock descriptor (a test counts its calls).
var closeSlot = unix.Close

// dieOf ends this process by signum's default action, as os.kill(os.getpid(), signum) does in Python: the Go runtime
// acts on a signal it no longer relays on another thread, so this waits for it (returning, after a second, only
// if the signal did not end the process).
func dieOf(signum syscall.Signal) {
	signal.Reset(signum)
	syscall.Kill(os.Getpid(), signum)
	time.Sleep(time.Second)
}

// withEnv is environ with each key set to its value (replaced where present).
func withEnv(environ []string, pairs ...string) []string {
	out := make([]string, 0, len(environ)+len(pairs)/2)
	set := map[string]string{}
	for index := 0; index+1 < len(pairs); index += 2 {
		set[pairs[index]] = pairs[index+1]
	}
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := set[key]; !replaced {
			out = append(out, entry)
		}
	}
	for index := 0; index+1 < len(pairs); index += 2 {
		out = append(out, pairs[index]+"="+pairs[index+1])
	}
	return out
}
