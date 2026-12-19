package manifest_test

// test_bootstrap_manifest.py's manifest checks (validate_manifest); its install preflight test is in the app
// package, its probe timeout tests in the runner package.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func checkoutManifest(t *testing.T) *py.Object {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixture.Checkout(), "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return table
}

// object builds a nested *py.Object from alternating keys and values.
func object(pairs ...any) *py.Object { return py.NewObject(pairs...) }

func anyIssue(issues []string, text string) bool {
	for _, issue := range issues {
		if strings.Contains(issue, text) {
			return true
		}
	}
	return false
}

func TestRepositoryManifestIsSupplyChainReady(t *testing.T) {
	if issues := manifest.Validate(checkoutManifest(t)); len(issues) > 0 {
		t.Fatalf("repository manifest has supply-chain issues: %v", issues)
	}
}

func TestOptInComponentsNeedAnInstalledMarker(t *testing.T) {
	kit := func(extra ...any) *py.Object {
		component := object("kind", "sync_gpu_kit", "targets", []any{"~/.local/share/vast-llm"})
		for index := 0; index < len(extra); index += 2 {
			component.Set(extra[index].(string), extra[index+1])
		}
		return object("defaults", object("components", object("default", []any{})), "components",
			object("kit", component))
	}
	if issues := manifest.Validate(kit("installed_marker", "~/.local/state/loomatic/kit.installed")); len(issues) > 0 {
		t.Fatalf("valid marker was rejected: %v", issues)
	}
	if len(manifest.Validate(kit())) == 0 {
		t.Fatal("opt-in component without installed_marker was accepted")
	}
	for _, marker := range []any{"~/.local/share/vast-llm", "~/.elsewhere", "~/.local/state/loomatic/other.installed",
		"~/.local/state/loomatic/../kit.installed", "~/.local/state/loomatic/kit", int64(1)} {
		if len(manifest.Validate(kit("installed_marker", marker))) == 0 {
			t.Fatalf("marker %s was accepted", py.Repr(marker))
		}
	}
	deps := object("defaults", object("components", object("default", []any{})), "components",
		object("kit", object("kind", "dependencies", "installed_marker", "~/.local/state/loomatic/kit.x")))
	if !anyIssue(manifest.Validate(deps), "installed_marker") {
		t.Fatal("dependencies marker not checked")
	}
	// Every opt-in component of the real manifest follows the rule.
	real := checkoutManifest(t)
	defaults := map[string]bool{}
	table := py.Dict(py.Dict(real.Value("defaults")).Value("components"))
	for _, platform := range table.Keys() {
		for _, name := range py.Iter(table.Value(platform)) {
			defaults[py.Str(name)] = true
		}
	}
	components := manifest.Components(real)
	for _, name := range components.Keys() {
		if !defaults[name] {
			marker := py.Dict(components.Value(name)).Value("installed_marker")
			if !py.Equal(marker, "~/.local/state/loomatic/"+name+".installed") {
				t.Fatalf("%s marker: %s", name, py.Repr(marker))
			}
		}
	}
	defaulted := kit()
	defaulted.Set("defaults", object("components", object("default", []any{"kit"})))
	if issues := manifest.Validate(defaulted); len(issues) > 0 {
		t.Fatalf("default component was asked for a marker: %v", issues)
	}
}

func TestLocalPiPackageCutoffIsATimestampOnThePiComponent(t *testing.T) {
	build := func(kind string, value any) *py.Object {
		return object("components", object("kit", object("kind", kind, "npm_before", value)))
	}
	if issues := manifest.Validate(build("sync_pi", "2026-11-03T00:00:00Z")); len(issues) > 0 {
		t.Fatalf("valid npm_before was rejected: %v", issues)
	}
	for _, item := range []struct {
		kind  string
		value any
	}{{"sync_pi", "2026-11-03"}, {"sync_pi", int64(20261103)}, {"sync", "2026-11-03T00:00:00Z"}} {
		if !anyIssue(manifest.Validate(build(item.kind, item.value)), "npm_before") {
			t.Fatalf("npm_before %s on %s was accepted", py.Repr(item.value), item.kind)
		}
	}
	pi := py.Dict(manifest.Components(checkoutManifest(t)).Value("pi"))
	if !py.Truthy(pi.Value("npm_before")) {
		t.Fatal("the pi component lacks the npm_before cutoff its local lockfiles need")
	}
}

func TestTheRetiredDependencyTablesAreRefused(t *testing.T) {
	for _, item := range []struct {
		path     string
		manifest *py.Object
	}{
		{"dependencies", object("dependencies", object())},
		{"dependencies", object("dependencies", object("tool", object("detect_commands", []any{"tool"})))},
		{"dependencies", object("dependencies", object("tool", object("installers", object())))},
		{"dependencies", object("dependencies", object("tool", object("installers",
			object("default", object("method", "package")))))},
		{"defaults.dependencies", object("defaults", object("dependencies", object("default", []any{})))},
		{"aliases.dependencies", object("aliases", object("dependencies", object("full", []any{"tool"})))},
	} {
		t.Run(py.Repr(item.manifest), func(t *testing.T) {
			issues := manifest.Validate(item.manifest)
			found := false
			for _, issue := range issues {
				found = found || strings.HasPrefix(issue, "["+item.path+"] is retired")
			}
			if !found {
				t.Fatalf("[%s] was accepted: %v", item.path, issues)
			}
		})
	}
	component := object("components", object("kit", object("kind", "sync", "dependencies", []any{"tool"})))
	if !anyIssue(manifest.Validate(component), "components.kit.dependencies is retired") {
		t.Fatal("a component naming dependencies was accepted")
	}
	bare := object("components", object("kit", object("kind", "dependencies")))
	if !anyIssue(manifest.Validate(bare), "components.kit.packages is required") {
		t.Fatal("a dependencies-kind component without packages was accepted")
	}
	if issues := manifest.Validate(object("retired", object("dependencies", object("tool", []any{})))); len(issues) > 0 {
		t.Fatalf("a [retired.dependencies] entry for a manual step was refused: %v", issues)
	}
}

func TestRetiredOpencodeAndFffMcpSurfacesAreAbsent(t *testing.T) {
	path := filepath.Join(fixture.Checkout(), "installer/manifest.toml")
	table := checkoutManifest(t)
	text, _ := os.ReadFile(path)
	if manifest.Components(table).Has("opencode") {
		t.Fatal("OpenCode remains a bootstrap component")
	}
	if py.Dict(py.GetOr(table, "dependencies", py.NewObject())).Has("fff-mcp") {
		t.Fatal("FFF MCP remains a bootstrap dependency")
	}
	if strings.Contains(strings.ToLower(string(text)), "fff-mcp") {
		t.Fatal("FFF MCP remains in the bootstrap manifest")
	}
}
