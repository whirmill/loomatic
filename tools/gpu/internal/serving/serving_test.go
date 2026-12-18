package serving

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// HFFiles bounds every request by HFTimeout even with a caller's client that has no timeout (vast-profiles hf-files
// passes kit.Deps' &http.Client{}): a stalled Hub raises instead of hanging.
func TestHFFilesTimesOutWithACallersClientWithoutTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		select {
		case <-release:
		case <-time.After(30 * time.Second):
		}
	}))
	defer server.Close()
	defer close(release)
	base, timeout := HFBase, HFTimeout
	HFBase, HFTimeout = server.URL, 200*time.Millisecond
	defer func() { HFBase, HFTimeout = base, timeout }()
	done := make(chan error, 1)
	go func() {
		done <- py.Catch(func() { HFFiles(&http.Client{}, "org/repo", "0123456789abcdef0123456789abcdef01234567", nil) })
	}()
	select {
	case err := <-done:
		if _, ok := err.(*py.Exception); !ok {
			t.Errorf("HFFiles against a stalled Hub = %v, want a raised timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("HFFiles against a stalled Hub still waiting after 5 s (no timeout on the caller's client)")
	}
}
