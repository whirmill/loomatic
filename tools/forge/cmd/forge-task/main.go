// Command forge-task runs the mechanical GitHub steps of the forge-pr-workflow skill: issue and Project status,
// draft PR, verified finish (start, track, status, open, ready, finish).
//
// Every command first prints `Config <remote>/<branch>@<sha12>`: the policy read from the owning remote's default
// branch, never from the current worktree. Exit 0 when done; 1 with a "needs a human" message on stderr; 2 on bad
// usage; 130 interrupted. It never forces, resets, rebases or changes repository settings.
package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/whirmill/loomatic/tools/forge/internal/forgetask"
)

func main() {
	ctx, stop := interruptContext()
	defer stop()
	code := forgetask.Main(os.Args[1:], forgetask.Deps{Context: ctx})
	stop()
	os.Exit(code)
}

// interruptContext is cancelled by the first Ctrl-C (the commands stop and forge-task exits 130), which also
// releases the handler: a second Ctrl-C terminates the process the default way, even during the cleanup.
func interruptContext() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx, stop
}
