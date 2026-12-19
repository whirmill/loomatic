package bootstrap

// test_codex_daemon.py's test_doctor_reports_the_daemon_package_next_to_the_codex_pin: doctor's report and text name
// the app-server daemon's package beside the codex pin.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func TestDoctorReportsTheDaemonPackageNextToTheCodexPin(t *testing.T) {
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.MkdirTemp("", "h")
	t.Cleanup(func() { os.RemoveAll(raw) })
	home, _ := filepath.EvalSymlinks(raw)
	release := filepath.Join(home, ".codex/packages/app-server-daemon/releases/0.170.0-aarch64-apple-darwin")
	for path, text := range map[string]string{
		filepath.Join(release, "codex-package.json"):                                 `{"version": "0.170.0", "target": "aarch64-apple-darwin"}`,
		filepath.Join(home, ".codex/packages/app-server-daemon/auto-update-version"): "0.170.0-aarch64-apple-darwin\n",
		filepath.Join(home, ".codex/app-server-daemon/daemon-updater.pid"):           "{}"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(release, filepath.Join(home, ".codex/packages/app-server-daemon/current")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", gokit.SystemPath())
	manifestData, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a, err := app.New(repo, home, manifestData, false, app.Deps{Stdout: &log, Stderr: &log})
	if err != nil {
		t.Fatal(err)
	}
	report := a.Doctor([]string{"codex"}, false)
	daemon := py.Dict(py.Dict(py.Dict(report.Value("components")).Value("codex")).Value("daemon"))
	if !py.Equal(daemon.Value("version"), "0.170.0") || daemon.Value("exact") != false {
		t.Fatal(py.Repr(daemon))
	}
	var out bytes.Buffer
	PrintDoctor(&out, report, "text")
	for _, text := range []string{"app-server daemon package: 0.170.0, latest channel at",
		"(not pinned; the codex component pins it)"} {
		if !strings.Contains(out.String(), text) {
			t.Fatalf("missing %q in %s", text, out.String())
		}
	}
}
