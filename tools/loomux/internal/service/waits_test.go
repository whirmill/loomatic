package service

// #148: the waits wake on their event (a signal, a record change) instead of a tight poll, on both backends' fakes;
// their timeouts and outcomes are those of the polls.

import (
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

var waitBackends = []string{"rex", "herdr"}

// serviceOn is a core over a running fake with backend's capabilities, name and record format.
func serviceOn(t *testing.T, backend string) (*Core, *runningFake, *captured) {
	entry := testEntry
	entry.Pretty = backend == "rex"
	svc, fake, out := serviceOf(t, entry, shared.Capabilities[backend]...)
	fake.name = backend
	return svc, fake, out
}

// nativeWatch skips where this platform has no native file watch (the record waits keep their 100 ms poll there).
func nativeWatch(t *testing.T, path string) {
	t.Helper()
	watcher := shared.NewFileWatcher([]string{path}, false)
	mode := watcher.Mode()
	watcher.Close()
	if mode == "poll" {
		t.Skipf("no native file watch here (%s): the record waits poll every 100 ms", mode)
	}
}

// slowPolls makes every poll of the core take 5 s: a wait that returns sooner was woken by its event.
func slowPolls(svc *Core) { svc.Sleep = func(time.Duration) { time.Sleep(5 * time.Second) } }

// test: waitStarted (with and without --ready) and waitUntilIdle return at once on a record update
func TestRecordWaitsWakeOnTheRecordsUpdateNotOnAPoll(t *testing.T) {
	for _, backend := range waitBackends {
		for _, which := range []string{"started", "ready", "idle"} {
			t.Run(backend+"/"+which, func(t *testing.T) {
				home(t)
				svc, fake, _ := serviceOn(t, backend)
				fields := []any{"backend", backend}
				if which == "idle" {
					pid, started := liveProcess(t)
					fields = append(fields, "runner_pid", int64(pid), "runner_started", started, "health", "up")
				}
				_, runToken := recordRun(svc, fake, "web", fields...)
				nativeWatch(t, svc.Store.Path("web"))
				slowPolls(svc)
				change := map[string][]any{"started": {"runner_pid", int64(os.Getpid())}, "ready": {"health", "up"},
					"idle": {"stopped_at", Now()}}[which]
				began := time.Now()
				var updated time.Time
				var mu sync.Mutex
				time.AfterFunc(200*time.Millisecond, func() {
					mu.Lock()
					defer mu.Unlock()
					updated = time.Now() // the update begins: the wait cannot end before it
					svc.Store.Update("web", runToken, change...)
				})
				switch which {
				case "idle":
					idle, err := svc.waitUntilIdle("web", runToken)
					if !idle || err != nil {
						t.Fatalf("idle %v, %v", idle, err)
					}
				default:
					args := LaunchArgs{TimeoutS: int64(5)}
					if which == "ready" {
						args.Ready = ptr("ready")
					}
					if err := svc.waitStarted("web", runToken, args, "where"); err != nil {
						t.Fatal(err)
					}
				}
				ended := time.Now()
				mu.Lock()
				defer mu.Unlock()
				if updated.IsZero() || ended.Before(updated) {
					t.Fatalf("returned after %v, before the update", ended.Sub(began))
				}
				if late := ended.Sub(updated); late >= 300*time.Millisecond {
					t.Fatalf("returned %v after the record update (%v in all): it polled", late, ended.Sub(began))
				}
			})
		}
	}
}

// test: with the watch, the waits still end at their timeouts, and a runner gone without a word by the backstop
func TestRecordWaitsKeepTheirTimeoutsAndSeeASilentRunnerDeathByTheBackstop(t *testing.T) {
	for _, backend := range waitBackends {
		t.Run(backend, func(t *testing.T) {
			home(t)
			os.Setenv("LOOMUX_SERVICE_STOP_S", "0.4")
			svc, fake, _ := serviceOn(t, backend)
			pid, started := liveProcess(t)
			_, runToken := recordRun(svc, fake, "web", "backend", backend, "runner_pid", int64(pid), "runner_started",
				started)

			began := time.Now()
			err := svc.waitStarted("web", runToken, LaunchArgs{TimeoutS: 0.4, Ready: ptr("ready")}, "where")
			refused(t, err, `^web not ready after 0\.4 s; `)
			if took := time.Since(began); took < 400*time.Millisecond || took >= 900*time.Millisecond {
				t.Fatalf("not ready after %v", took)
			}

			began = time.Now()
			idle, err := svc.waitUntilIdle("web", runToken)
			if idle || err != nil {
				t.Fatalf("idle %v, %v", idle, err)
			}
			if took := time.Since(began); took < 400*time.Millisecond || took >= 900*time.Millisecond {
				t.Fatalf("still running after %v", took)
			}

			os.Setenv("LOOMUX_SERVICE_STOP_S", "5")
			time.AfterFunc(200*time.Millisecond, func() { syscall.Kill(pid, syscall.SIGKILL) })
			began = time.Now()
			idle, err = svc.waitUntilIdle("web", runToken)
			if !idle || err != nil {
				t.Fatalf("idle %v, %v", idle, err)
			}
			if took := time.Since(began); took >= 200*time.Millisecond+time.Second+500*time.Millisecond { // RecordBackstop
				t.Fatalf("a silent runner death seen after %v", took)
			}
		})
	}
}

// test: the respawn pause ends at once on a Ctrl-C or a hangup
func TestThePauseEndsAtOnceOnASignal(t *testing.T) {
	for _, backend := range waitBackends {
		for _, signum := range []syscall.Signal{syscall.SIGINT, syscall.SIGHUP} {
			t.Run(backend+"/"+signum.String(), func(t *testing.T) {
				home(t)
				svc, fake, _ := serviceOn(t, backend)
				noExec(svc)
				_, runToken := recordRun(svc, fake, "tunnel", "backend", backend, "respawn", 5.0, "health", "down",
					"next_run_at", Now()+5)
				runner := svc.NewRunner("tunnel", runToken, []string{"true"})
				stop := runner.signals()
				defer stop()
				sent := make(chan time.Time, 1)
				time.AfterFunc(20*time.Millisecond, func() { // just after the pause first looked
					sent <- time.Now()
					syscall.Kill(os.Getpid(), signum)
				})
				began := time.Now()
				again := runner.pause(5)
				ended := time.Now()
				if again {
					t.Fatalf("the pause ran its whole delay (%v)", ended.Sub(began))
				}
				if late := ended.Sub(<-sent); late >= 100*time.Millisecond {
					t.Fatalf("the pause ended %v after the signal", late)
				}
				record := svc.Store.Read("tunnel")
				health := map[syscall.Signal]string{syscall.SIGINT: "interrupted", syscall.SIGHUP: "down"}[signum]
				if record.Has("next_run_at") || record.Str("health") != health {
					t.Fatal(jsonvalue.Dump(record))
				}
			})
		}
	}
}

// test: an interrupt noted before the pause does not end it; without a signal it sleeps its whole delay
func TestThePauseIgnoresAnEarlierInterruptAndSleepsItsDelay(t *testing.T) {
	for _, backend := range waitBackends {
		t.Run(backend, func(t *testing.T) {
			home(t)
			svc, fake, _ := serviceOn(t, backend)
			_, runToken := recordRun(svc, fake, "tunnel", "backend", backend, "respawn", 0.3, "health", "down")
			runner := svc.NewRunner("tunnel", runToken, []string{"true"})
			stop := runner.signals()
			defer stop()
			syscall.Kill(os.Getpid(), syscall.SIGINT)
			for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
				runner.mu.Lock()
				noted := len(runner.interrupts)
				runner.mu.Unlock()
				if noted > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the interrupt was never noted")
				}
			}
			time.Sleep(10 * time.Millisecond)
			began := time.Now()
			if !runner.pause(0.3) {
				t.Fatal("an earlier interrupt ended the pause")
			}
			if took := time.Since(began); took < 300*time.Millisecond || took >= 600*time.Millisecond {
				t.Fatalf("the pause took %v", took)
			}
			want(t, svc.Store.Read("tunnel").Str("health"), "down")
		})
	}
}
