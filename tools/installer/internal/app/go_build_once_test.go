package app

// The go sync roots' per-run record (#334, PR #354 review): InstallGoBinary places a target once per run when every
// component installing it names the same package (the GPU kits' loomgpu), and only then.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
)

const (
	loomgpuPackage = "tools/gpu/cmd/loomgpu"
	otherPackage   = "tools/helpers/cmd/wt-hydrate"
)

// A target the run placed from one package is built again for another package: the record names the package.
func TestADifferentPackageAtAPlacedTargetIsBuiltAgain(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	target := filepath.Join(home, ".local/bin/loomgpu")
	for _, pkg := range []string{loomgpuPackage, otherPackage} {
		if installed, err := a.InstallGoBinary("vast-llm", pkg, target); err != nil || !installed {
			t.Fatalf("%s: installed %v, %v\n%s", pkg, installed, err, a.out)
		}
	}
	out := a.out.String()
	if !strings.Contains(out, "Installing "+target+" built from ./"+otherPackage) ||
		strings.Contains(out, "placed earlier in this run") {
		t.Errorf("the second package was not built\n%s", out)
	}
	if got := string(readFile(t, target)); got != "fixture go build\n" {
		t.Errorf("target %q: not the second package's build", got)
	}
}

// A build that failed is not recorded: the next component's go sync root builds the target again.
func TestAFailedBuildIsNotRecorded(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	goPath, err := fixture.ProvideFakeGo(home, fixtureRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	// The pinned Go downloads nothing and fails every build.
	writeFile(t, goPath, []byte("#!/bin/sh\n[ \"$1\" = mod ] && exit 0\necho 'fixture build failure' >&2\nexit 1\n"), 0o755)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	target := filepath.Join(home, ".local/bin/loomgpu")
	if installed, err := a.InstallGoBinary("colab-llm", loomgpuPackage, target); err == nil || installed {
		t.Fatalf("the failing build: installed %v, %v\n%s", installed, err, a.out)
	}
	if err := os.WriteFile(goPath, []byte(fixture.FakePinnedGo), 0o755); err != nil {
		t.Fatal(err)
	}
	if installed, err := a.InstallGoBinary("vast-llm", loomgpuPackage, target); err != nil || !installed {
		t.Fatalf("the next build: installed %v, %v\n%s", installed, err, a.out)
	}
	out := a.out.String()
	if strings.Contains(out, "placed earlier in this run") || !strings.Contains(out, "Installing "+target+" built from ./"+
		loomgpuPackage) || !fileExists(target) {
		t.Errorf("the target was not built after the failed build\n%s", out)
	}
}

// A dry run of the three kits says loomgpu is built once and left as placed for the other two, and writes nothing.
func TestADryRunOfSeveralKitsBuildsLoomgpuOnceAndWritesNothing(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	a, err := syncKits(t, home, true, "colab-llm", "vast-llm", "azure-llm")
	if err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	out := a.out.String()
	target := filepath.Join(home, ".local/bin/loomgpu")
	if got := strings.Count(out, "Would build "+target+" from ./"+loomgpuPackage); got != 1 {
		t.Errorf("%d build lines\n%s", got, out)
	}
	if got := strings.Count(out, "Would leave "+target+" as this run places it above"); got != 2 {
		t.Errorf("%d leave lines\n%s", got, out)
	}
	if files := homeTree(t, home); len(files) != 0 {
		t.Errorf("a dry run wrote %v", files)
	}
}
