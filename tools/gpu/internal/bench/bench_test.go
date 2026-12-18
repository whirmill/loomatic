package bench

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// Save reports a failed close of the report (the Python's with block raises it), not only a failed write.
func TestSaveReturnsTheCloseError(t *testing.T) {
	failed := errors.New("close failed")
	closeFileBefore := closeFile
	closeFile = func(handle *os.File) error { _ = handle.Close(); return failed }
	defer func() { closeFile = closeFileBefore }()
	path, err := Save(py.NewObject("profile", "p"), filepath.Join(gputest.Root(t), "reports"), time.Now())
	if !errors.Is(err, failed) {
		t.Errorf("Save = %q, %v; want the close error", path, err)
	}
}
