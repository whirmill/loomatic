package syncmain

// The harness components install the root contracts rendered with the home's profile, and a bad profile stops the
// install before any write (#311: ported from the former tests/repo/test_root_contracts.py, which drove the Python
// engine's BootstrapApp; on the fixture repository, or the checkout with LOOMATIC_INSTALLER_TREES=checkout).

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
)

const bilingualProfile = "[language]\nuser = \"French\"\nlane = \"English\"\n\n[runtime]\n" +
	"claude = \"example-model/medium\"\npi = \"example-provider/example-model / medium\"\n"

// The former test_root_contracts.py::test_bootstrap_installs_the_render_with_the_home_profile
func TestTheInstallRendersTheContractsWithTheHomesProfile(t *testing.T) {
	for _, profile := range []string{"", bilingualProfile} {
		f := newEntryFixture(t)
		profilePath := contracts.HomeProfilePath(f.home)
		if profile != "" {
			writeTestFile(t, profilePath, profile)
		}
		done := f.sync(t, "install", "--yes", "--skip-dependency-install", "--components", "pi,codex,claude,antigravity",
			"--home", f.home)
		if done.code != 0 {
			t.Fatalf("install: %d\n%s\n%s", done.code, done.stdout, done.stderr)
		}
		values, err := contracts.ParseProfile(profile, "profile")
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range harness.Harnesses {
			want, err := contracts.Render(h.Key, filepath.Join(f.repo, "contracts"), values)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(filepath.Join(f.home, h.InstalledContract)); err != nil || string(got) != want {
				t.Errorf("%s (profile %t): %v\n%s", h.InstalledContract, profile != "", err, got)
			}
		}
		if drift, err := contracts.InstalledDrift(f.repo, f.home); err != nil || len(drift) != 0 {
			t.Fatalf("drift after the install: %v %v", drift, err)
		}
		if checked := f.sync(t, "render-contracts", "--installed", "--home", f.home); checked.code != 0 {
			t.Fatalf("render-contracts --installed: %d\n%s%s", checked.code, checked.stdout, checked.stderr)
		}
		if profile == "" {
			continue
		}
		// A changed profile is drift until the next install renders it.
		writeTestFile(t, profilePath, "[language]\nuser = \"German\"\n")
		drift, err := contracts.InstalledDrift(f.repo, f.home)
		var every []string
		for _, h := range harness.Harnesses {
			every = append(every, h.InstalledContract)
		}
		if err != nil || !slices.Equal(drift, every) {
			t.Fatalf("drift after a profile change: %v %v, want %v", drift, err, every)
		}
		if checked := f.sync(t, "render-contracts", "--installed", "--home", f.home); checked.code == 0 {
			t.Fatalf("render-contracts --installed passed on drift:\n%s", checked.stdout)
		}
	}
}

// The former test_root_contracts.py::test_a_bad_profile_stops_the_install_before_any_write
func TestABadProfileStopsTheInstallBeforeAnyWrite(t *testing.T) {
	f := newEntryFixture(t)
	writeTestFile(t, contracts.HomeProfilePath(f.home), "[language]\nreply = 'x'\n")
	for _, component := range []string{"pi", "codex", "claude", "antigravity"} {
		done := f.sync(t, "install", "--yes", "--skip-dependency-install", "--components", component, "--home", f.home)
		if done.code == 0 || !strings.Contains(done.stdout+done.stderr, "unknown key language.reply") {
			t.Errorf("%s: %d\n%s\n%s", component, done.code, done.stdout, done.stderr)
		}
	}
	var files []string
	filepath.WalkDir(f.home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			relative, _ := filepath.Rel(f.home, path)
			files = append(files, relative)
		}
		return nil
	})
	if !slices.Equal(files, []string{contracts.ProfilePath}) {
		t.Fatalf("the home has %v, want only the profile", files)
	}
}

func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}
