package kits

// The Pi extension tests' PATH (#346): node may live beside the real loomux, loomux-job and their former names
// (~/.local/bin on a workstation), so a test that added node's directory to PATH ran the real loomux against the
// machine's Rex or Herdr and job store wherever its fakes had none. The guard plants that layout with canaries (never
// run) and checks that every multiplexer name a test's PATH resolves is one of its fakes.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
)

// multiplexerNames are the names gpu-job.ts calls (loomux and loomux-job) and the other multiplexer commands installed
// beside them, former names included (#310's mux, mux-job and mux-service a home may still hold): none may resolve
// outside a test's fakes.
var multiplexerNames = []string{"loomux", "loomux-job", "loomux-service", "mux", "mux-job", "mux-service", "herdr-job",
	"herdr-service", "lane", "rex", "herdr"}

// lookPathIn is the file exec.LookPath would run for name with path as PATH ("" when none).
func lookPathIn(path, name string) string {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

func TestPiExtensionTestsResolveTheMultiplexerOnlyToTheirFakes(t *testing.T) {
	node := nodeBinary(t)
	// A workstation's layout: node in a directory with the real multiplexer commands (canaries: they record a call).
	root := gputest.Root(t)
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := mkdir(t, filepath.Join(root, "local-bin"))
	called := filepath.Join(root, "canary-calls")
	if err := os.Symlink(node, filepath.Join(bin, "node")); err != nil {
		t.Fatal(err)
	}
	for _, name := range multiplexerNames {
		gputest.Executable(t, filepath.Join(bin, name), "#!/bin/sh\necho \""+name+" $*\" >>"+shellQuote(called)+"\nexit 97\n")
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got := nodeBinary(t); got != filepath.Join(bin, "node") {
		t.Fatalf("node resolves to %s, not the planted %s", got, filepath.Join(bin, "node"))
	}

	oneKit, azure, vast := newOneKit(t), newPiAzure(t), newPiVast(t)
	for _, c := range []struct{ name, fakes, path string }{
		{"one-kit", oneKit.fakes, oneKit.path}, {"azure", azure.fakes, azure.path}, {"vast", vast.fakes, vast.path},
	} {
		if got := lookPathIn(c.path, "node"); got == "" {
			t.Errorf("%s: node not on PATH %s", c.name, c.path)
		}
		for _, name := range multiplexerNames {
			if got := lookPathIn(c.path, name); got != "" && filepath.Dir(got) != c.fakes {
				t.Errorf("%s: %s resolves to %s, outside the fakes %s", c.name, name, got, c.fakes)
			}
		}
	}
	if gputest.Exists(called) {
		t.Errorf("a canary ran: %s", gputest.Read(t, called))
	}
}
