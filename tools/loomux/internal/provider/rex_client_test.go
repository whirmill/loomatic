package provider_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// client.bounded_call's kill()+wait() (not communicate()): past its bound the call is killed and reaped, never kept
// waiting on a pipe a child of it still holds.
func TestABoundedCallPastItsBoundNeverWaitsOnAPipeAGrandchildHolds(t *testing.T) {
	started := time.Now()
	_, err := provider.BoundedCall([]string{"/bin/sh", "-c", "sleep 6; :"}, nil, 0.5, nil)
	var timeout *provider.ErrCallTimeout
	if !errors.As(err, &timeout) {
		t.Fatalf("not its timeout: %v", err)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("returned its timeout after %s: it waited on the grandchild's pipe", took)
	}
}

// Within its bound a call's whole output comes back, its children's included, with its exit status.
func TestABoundedCallReturnsItsOutputAndStatus(t *testing.T) {
	done, err := provider.BoundedCall([]string{"/bin/sh", "-c", "echo out; (sleep 0.2; echo late) & echo err >&2; exit 3"},
		nil, 10, nil)
	if err != nil || done.Code != 3 || done.Stdout != "out\nlate\n" || strings.TrimSpace(done.Stderr) != "err" {
		t.Fatalf("%+v %v", done, err)
	}
	if done, err = provider.BoundedCall([]string{"/bin/sh", "-c", "kill -TERM $$"}, nil, 0, nil); err != nil || done.Code != -15 {
		t.Fatalf("a signal: %+v %v", done, err)
	}
}
