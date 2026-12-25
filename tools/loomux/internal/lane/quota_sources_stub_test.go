package lane

// The agy a lane test's structured quota source runs (#514): only the fake its test names (agyBinEnv: a directory with
// an agy), never the machine's own agy (the test environment keeps the caller's PATH).

import (
	"os"
	"os/exec"
	"path/filepath"
)

func init() {
	agyQuotaPath = func() (string, error) {
		if dir := os.Getenv(agyBinEnv); dir != "" {
			return filepath.Join(dir, "agy"), nil
		}
		return "", exec.ErrNotFound
	}
}
