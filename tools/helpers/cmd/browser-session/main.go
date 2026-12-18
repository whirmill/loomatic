// Command browser-session runs one explicitly named Playwright CLI session with finite idle expiry (the
// browser-debug skill's helper):
//
//	browser-session --session NAME [--idle-timeout-ms MS] COMMAND [ARGS...]
//
// Only the owned-session commands run; session, expiry, profile and attachment overrides are refused (exit 2). An
// open checks the pinned playwright-cli version and uses an isolated configuration. Exit: playwright-cli's.
package main

import (
	"os"

	"github.com/whirmill/loomatic/tools/helpers/internal/browsersession"
)

func main() {
	os.Exit(browsersession.Main(os.Args[1:], browsersession.Deps{}))
}
