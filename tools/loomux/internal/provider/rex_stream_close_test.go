package provider_test

// RexStream.Close while its reader reads a busy `rex events` (review A3 of PR #323): the stream owns its pipe, so the
// process is reaped alone and the pipe closed after it, never Wait closing it under the reader; two Closes at once
// stop it once (run under -race).

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

func TestRexStreamCloseWhileReadingStopsTheProcessOnceAndEndsTheReader(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "events.pid")
	rex := filepath.Join(dir, "rex")
	script := "#!/bin/sh\necho $$ > '" + pidFile + "'\nwhile :; do echo '{\"type\":\"noise\"}'; done\n"
	if err := os.WriteFile(rex, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	stream, err := provider.NewRexStream([]string{"block:01"}, rex, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(pidFile)
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal("no pid recorded:", err)
	}
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) }) // the fake this test started, if Close left it
	var closing sync.WaitGroup
	for range 2 {
		closing.Add(1)
		go func() { defer closing.Done(); stream.Close() }()
	}
	closing.Wait()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatal("the closed stream's process is still there:", err)
	}
	for {
		event, err := stream.Next(5)
		var coded *provider.Error
		if errors.As(err, &coded) && coded.Code == provider.EventsUnavailable {
			break
		}
		if event == nil && err == nil {
			t.Fatal("the closed stream's reader did not end")
		}
	}
}
