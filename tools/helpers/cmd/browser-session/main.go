// Command browser-session runs one explicitly named Playwright CLI session with finite idle expiry (the
// browser-debug skill's helper):
//
//	browser-session --session NAME [--idle-timeout-ms MS] COMMAND [ARGS...]
//
// Only the owned-session commands run; session, expiry, profile and attachment overrides are refused (exit 2). An
// open checks the pinned playwright-cli version and uses an isolated configuration. Exit: playwright-cli's, 130
// interrupted.
package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/whirmill/loomatic/tools/helpers/internal/browsersession"
)

func main() {
	// Ctrl-C ends the run like the Python's KeyboardInterrupt: playwright-cli is stopped, the temporary global
	// configuration root removed, exit 130.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code := browsersession.Main(os.Args[1:], browsersession.Deps{Context: ctx})
	stop()
	os.Exit(code)
}
