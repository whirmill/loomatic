package service

// The record directory after the loomux rename's compatibility release (#310, v0.2.0): only loomux-service/<backend>
// is read; a record a release before the switch left under mux-service/<backend> is neither listed nor stopped.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestARecordUnderTheFormerMuxServiceDirectoryIsNotRead(t *testing.T) {
	root := home(t)
	entry := testEntry
	entry.StateParts = []string{"loomux-service", "fake"}
	svc, _, out := serviceOf(t, entry)
	former := filepath.Join(root, "state/mux-service/fake")
	os.MkdirAll(former, 0o755)
	record := `{"backend": "fake", "command": ["former"]}`
	os.WriteFile(filepath.Join(former, "old.json"), []byte(record), 0o644)
	mustStart(t, svc, root, "web", []string{"sleep", "60"}, startOptions{})
	want(t, svc.Store.Names(), []string{"web"})
	if svc.Store.Read("old") != nil {
		t.Fatal("the former record is read")
	}
	out.take()
	svc.List()
	listed, _ := out.take()
	if strings.Contains(listed, "old") || !strings.Contains(listed, "web\t") {
		t.Fatalf("list: %q", listed)
	}
	want(t, svc.Stop([]string{"old"}), 1)
	stdout, _ := out.take()
	if !strings.Contains(stdout, "old: not started by loomux-service") {
		t.Fatalf("stop: %q", stdout)
	}
	want(t, svc.Stop([]string{"web"}), 0)
	if data, err := os.ReadFile(filepath.Join(former, "old.json")); err != nil || string(data) != record {
		t.Fatalf("the former record changed: %q %v", data, err)
	}
}
