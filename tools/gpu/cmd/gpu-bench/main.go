// Command gpu-bench is the GPU kits' bench (the port of tools/gpu/lib/bench.py): the profile checks against the
// running instance's OpenAI-compatible endpoint (the tunnel), one JSON report saved and printed or summarized. It
// sends no credentials and prints no prompt file contents. Exit 0 when every test passes, 1 otherwise, 130 when
// interrupted.
package main

import (
	"os"
	"os/signal"

	"github.com/whirmill/loomatic/tools/gpu/internal/bench"
	"github.com/whirmill/loomatic/tools/gpu/internal/kit"
)

func main() {
	// Ctrl-C ends the run like the Python's KeyboardInterrupt: exit 130.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	go func() {
		<-interrupts
		os.Exit(130)
	}()
	os.Exit(bench.Main(os.Args[1:], kit.Deps{}))
}
