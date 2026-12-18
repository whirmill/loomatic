package app

// Shared test support of the install app's suites (the Python suites' BootstrapApp on the fixture repository).

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/installer/internal/fixture"
	"github.com/whirmill/loomatic/installer/internal/platforms"
	"github.com/whirmill/loomatic/installer/internal/py"
	"github.com/whirmill/loomatic/installer/internal/runner"
	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) {
	if os.Getenv(childVariable) != "" {
		os.Exit(runChild(os.Getenv(childVariable), os.Args[1:]))
	}
	os.Exit(gokit.Main(m))
}

// fixtureRepo is the shared fixture repository (read-only).
func fixtureRepo(t testing.TB) string {
	t.Helper()
	root, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// tempHome is a resolved temporary directory (macOS's sit behind the /var link), short like Python's tempfile
// names: a launcher's #! line past MAX_SHEBANG is not rewritten, and t.TempDir's names carry the test's.
func tempHome(t testing.TB) string {
	t.Helper()
	raw, err := os.MkdirTemp("", "h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	home, err := filepath.EvalSymlinks(raw)
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func loadManifest(t testing.TB, repo string) *py.Object {
	t.Helper()
	data, err := LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// testApp is an App on repo for home with its output captured.
type testApp struct {
	*App
	out, err *bytes.Buffer
}

func newTestApp(t testing.TB, repo, home string, dryRun bool, platform *platforms.Platform) *testApp {
	t.Helper()
	var out, errs bytes.Buffer
	a, err := New(repo, home, loadManifest(t, repo), dryRun, Deps{Stdout: &out, Stderr: &errs, Platform: platform})
	if err != nil {
		t.Fatal(err)
	}
	return &testApp{a, &out, &errs}
}

func readFile(t testing.TB, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeFile(t testing.TB, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// asError is errors.As.
func asError(err error, target any) bool { return err != nil && errorsAs(err, target) }

// bootstrapError is the installer's error type, for asError.
type bootstrapError = runner.BootstrapError

// manifestApp is newTestApp with another manifest.
func manifestApp(t testing.TB, repo, home string, manifestData *py.Object) *testApp {
	t.Helper()
	var out, errs bytes.Buffer
	a, err := New(repo, home, manifestData, false, Deps{Stdout: &out, Stderr: &errs})
	if err != nil {
		t.Fatal(err)
	}
	return &testApp{a, &out, &errs}
}
