package bootstrap

// test_install_selection.py's test_the_retired_partial_sync_option_is_refused.

import (
	"bytes"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
)

func TestTheRetiredPartialSyncOptionIsRefused(t *testing.T) {
	var stdout, stderr bytes.Buffer
	args, code, ok := Parse([]string{"install", "--changed-since", "installed"}, Deps{App: app.Deps{Stdout: &stdout, Stderr: &stderr}})
	if args != nil || ok || code != 2 {
		t.Fatalf("ok %v, code %d: %s", ok, code, stderr.String())
	}
}
