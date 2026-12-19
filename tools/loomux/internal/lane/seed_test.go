package lane

import (
	"os"
	"path/filepath"
	"testing"
)

// seed writes files (relative path -> content) under home, their directories created.
func seed(t *testing.T, home string, files map[string]string) {
	t.Helper()
	for relative, content := range files {
		path := filepath.Join(home, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
