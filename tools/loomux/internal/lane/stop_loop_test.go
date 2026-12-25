package lane

// Releasing the last stop handler ends its signal goroutine (review B of PR #323): no stopLoop parked for ever per
// install cycle in a long-lived process.

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestReleasingTheLastStopHandlerEndsItsSignalLoop(t *testing.T) {
	for range 3 {
		release := installStop(func(os.Signal) {})
		release()
	}
	var stacks string
	// sleep poll: until the signal loop ended
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		buffer := make([]byte, 1<<20)
		stacks = string(buffer[:runtime.Stack(buffer, true)])
		if !strings.Contains(stacks, "lane.stopLoop(") {
			return
		}
	}
	t.Fatalf("a stop loop outlived its handlers:\n%s", stacks)
}
