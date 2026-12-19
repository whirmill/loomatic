package app

// test_bootstrap_manifest.py's test_install_preflight_is_scoped_to_the_selected_components: a component-only install
// probes no package manager, and a selected component's missing source fails the preflight. (Its last part, the
// retired dependency engine's apply_install arguments refused with a TypeError, has no Go counterpart: the Go
// ApplyInstall has no such parameters.)

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestInstallPreflightIsScopedToTheSelectedComponents(t *testing.T) {
	root := tempHome(t)
	writeFile(t, filepath.Join(root, "selected"), []byte("selected"), 0o644)
	manifestData := py.NewObject("components", py.NewObject(
		"selected", py.NewObject("kind", "sync", "sync_roots", []any{py.NewObject("source", "selected",
			"target", "~/selected")}),
		"unrelated", py.NewObject("kind", "sync", "sync_roots", []any{py.NewObject("source", "missing",
			"target", "~/missing")})))
	var probes []string
	saved := availableInstallers
	availableInstallers = func(platform platforms.Platform) []string {
		probes = append(probes, "called")
		return nil
	}
	t.Cleanup(func() { availableInstallers = saved })
	var out strings.Builder
	a, err := New(root, filepath.Join(root, "home"), manifestData, true, Deps{Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyInstall([]string{"selected"}, true); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(probes) > 0 {
		t.Fatalf("component-only install probed package managers: %v", probes)
	}
	err = a.ApplyInstall([]string{"unrelated"}, true)
	if err == nil {
		t.Fatal("selected missing component did not fail")
	}
	if !strings.Contains(err.Error(), "missing") {
		t.Fatalf("selected missing component error unclear: %v", err)
	}
	_ = os.Remove
}
