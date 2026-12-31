package bootstrap

// #649: the routing table an install leaves in effect is loaded by the loomux that install brings before anything is
// written; loomux, then Pi's files, then the overlay's table; a run that cannot bring loomux changes none of them. On
// the go sync root's machine (a fake mise and go), whose fake go here builds FAKE_LANE_SOURCE as loomux: a script that
// answers `lane route --json` as a lane of its version would.

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
)

// laneScript is a loomux of a version: it refuses a table holding a refused word, only under the name lane.
func laneScript(version string, refused ...string) string {
	script := "#!/bin/sh\n# lane " + version + "\ntable=\"$XDG_CONFIG_HOME/loomux/routing.toml\"\n" +
		"[ \"${0##*/} $*\" = \"lane route --json\" ] || exit 64\nprintf 'lane " + version + "\\n' >> \"" + "@LOG@" + "\"\n" +
		"case \"$(cat \"$table\")\" in\n"
	for _, word := range refused {
		script += "*" + word + "*) echo \"lane route: $table: [billing]: unknown key " + word + "\" >&2; exit 1 ;;\n"
	}
	return script + "esac\necho '[]'\n"
}

const (
	cohortFakeGo = `#!/bin/sh
if [ "$1" = mod ]; then
  if [ "${GOPROXY-}" = off ] && [ -n "$FAKE_MODULES_MISSING" ]; then exit 1; fi
  exit 0
fi
printf 'go-args %s\n' "$*" >> "$FAKE_LOG"
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift; fi
  shift
done
cat "$FAKE_LANE_SOURCE" > "$out" && chmod 755 "$out"
`
	plainTable = "[roles.dev]\nclass = \"write\"\nkind = \"claude\"\n"
	aliasTable = plainTable + "[billing.pi_aliases]\nopenai-codex-alt = \"openai-codex\"\n"
	wrongTable = plainTable + "[billing]\nmistyped = true\n"
	corePath   = ".pi/agent/packages/pi-loomatic-core/index.ts"
)

type cohortMachine struct {
	*goMachine
	overlay, lane string
	stubs         *app.Stubs
}

func newCohortMachine(t *testing.T) *cohortMachine {
	c := &cohortMachine{goMachine: newGoMachine(t)}
	c.overlay, c.lane = filepath.Join(c.root, "overlay"), filepath.Join(c.root, "lane-source")
	writeText(t, c.fakeGo, cohortFakeGo)
	writeText(t, filepath.Join(c.overlay, app.OverlayManifest),
		"format = 1\n[files]\n\""+app.RoutingConfig+"\" = \"routing.toml\"\n\"~/.gitconfig.local\" = \"gitconfig\"\n")
	writeText(t, filepath.Join(c.overlay, "gitconfig"), "[user]\n  name = Example User\n")
	c.checkout(t, laneScript("new", "mistyped"))
	return c
}

// checkout is what this checkout's loomux builds to.
func (c *cohortMachine) checkout(t *testing.T, script string) {
	writeText(t, c.lane, strings.ReplaceAll(script, "@LOG@", c.log))
}

func (c *cohortMachine) table(t *testing.T, text string) {
	writeText(t, filepath.Join(c.overlay, "routing.toml"), text)
}

// installedLane puts a loomux with its lane link in the home, as an earlier install did.
func (c *cohortMachine) installedLane(t *testing.T, script string) {
	bin := filepath.Join(c.home, ".local/bin")
	writeText(t, filepath.Join(bin, "loomux"), strings.ReplaceAll(script, "@LOG@", c.log))
	if err := os.Chmod(filepath.Join(bin, "loomux"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loomux", filepath.Join(bin, "lane")); err != nil {
		t.Fatal(err)
	}
}

// withGo puts the pinned Go where an earlier explicit install did.
func (c *cohortMachine) withGo(t *testing.T) {
	goPath := filepath.Join(c.root, "mise/mise_data_dir/installs/go", c.pin, "bin/go")
	writeText(t, goPath, cohortFakeGo)
	if err := os.Chmod(goPath, 0o755); err != nil {
		t.Fatal(err)
	}
}

func (c *cohortMachine) run(t *testing.T, components string, argv []string, extra ...string) (int, string) {
	t.Helper()
	c.goMachine.stubs = c.stubs
	return c.install(t, components, argv, append([]string{"FAKE_LANE_SOURCE=" + c.lane}, extra...)...)
}

func (c *cohortMachine) withOverlay(argv ...string) []string {
	return append(argv, "--overlay", c.overlay)
}

func (c *cohortMachine) configurationOnly(argv ...string) []string {
	return append(argv, "--skip-dependency-install")
}

// state is every path of the home with its type, mode and content.
func (c *cohortMachine) state(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(c.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		text := info.Mode().String()
		switch {
		case info.Mode().IsRegular():
			text += readText(t, path)
		case info.Mode()&os.ModeSymlink != 0:
			link, _ := os.Readlink(path)
			text += link
		}
		out[path] = text
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func (c *cohortMachine) unchanged(t *testing.T, before map[string]string, output string) {
	t.Helper()
	if after := c.state(t); !reflect.DeepEqual(before, after) {
		for path, text := range after {
			if before[path] != text {
				t.Errorf("changed: %s", path)
			}
		}
		t.Fatalf("the refused install changed the home\n%s", tail(output))
	}
}

func (c *cohortMachine) routing() string { return filepath.Join(c.home, ".config/loomux/routing.toml") }

// expectOrder checks each marker is in output, in this order.
func expectOrder(t *testing.T, output string, markers ...string) {
	t.Helper()
	at := 0
	for _, marker := range markers {
		index := strings.Index(output[at:], marker)
		if index < 0 {
			t.Fatalf("%q is missing or out of order\n%s", marker, output)
		}
		at += index
	}
}

// (a) A key the installed lane refuses and the one being installed accepts goes in, in one run: binary, then table.
// From a home without the pinned Go or a cached module (the package step brings them), and again on the
// configuration-only sync.
func TestANewKeyIsCheckedByTheLoomuxTheInstallBringsNotTheInstalledOne(t *testing.T) {
	for _, configurationOnly := range []bool{false, true} {
		c := newCohortMachine(t)
		c.installedLane(t, laneScript("old", "pi_aliases"))
		c.table(t, aliasTable)
		argv := c.withOverlay()
		if configurationOnly {
			c.withGo(t)
			argv = c.configurationOnly(argv...)
		}
		code, output := c.run(t, "mux", argv)
		if code != 0 || readText(t, c.routing()) != aliasTable ||
			readText(t, filepath.Join(c.home, ".local/bin/lane")) != readText(t, c.lane) {
			t.Fatalf("%v: %d\n%s", configurationOnly, code, tail(output))
		}
		expectOrder(t, output, "accepted by the lane this install brings", "Installing overlay file "+
			filepath.Join(c.home, ".gitconfig.local"), "Installing "+filepath.Join(c.home, ".local/bin/loomux"),
			"Installing overlay file "+c.routing())
		// Built once, checked by that build alone.
		if len(c.calls(t, "go-args ")) != 1 || !reflect.DeepEqual(c.calls(t, "lane "), []string{"lane new"}) {
			t.Fatalf("%q %q", c.calls(t, "go-args "), c.calls(t, "lane "))
		}
	}
}

// (b) A table the new loomux refuses stops the install with the home as it was, though the installed lane accepts it;
// where the pinned Go is there, before the package step too. git brings the same loomux as mux.
func TestATableTheNewLoomuxRefusesStopsTheInstallBeforeAnythingChanges(t *testing.T) {
	for _, component := range []string{"mux", "git"} {
		for _, warm := range []bool{false, true} {
			c := newCohortMachine(t)
			c.installedLane(t, laneScript("old"))
			c.table(t, wrongTable)
			if warm {
				c.withGo(t)
			}
			before := c.state(t)
			code, output := c.run(t, component, c.withOverlay())
			if code != 1 || !strings.Contains(output, "routing table: "+filepath.Join(c.overlay, "routing.toml")+
				" is refused by the lane this install brings (loomux built from ./tools/loomux/cmd/loomux): lane route: "+
				filepath.Join(c.overlay, "routing.toml")+": [billing]: unknown key mistyped; no binary, Pi file or "+
				"configuration was changed") {
				t.Fatalf("%s %v: %d\n%s", component, warm, code, tail(output))
			}
			c.unchanged(t, before, output)
			if warm != (len(c.calls(t, "mise ")) == 0) {
				t.Fatalf("package step: %q", c.calls(t, "mise "))
			}
			if !reflect.DeepEqual(c.calls(t, "lane "), []string{"lane new"}) {
				t.Fatalf("%q", c.calls(t, "lane "))
			}
		}
	}
}

// (c) A table no overlay manages is checked where the machine's lane reads it: under XDG_CONFIG_HOME, inside or
// outside the home, else ~/.config; never written.
func TestAnUnmanagedRoutingTableIsCheckedWhereLaneReadsIt(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	for _, base := range []string{filepath.Join(c.home, "xdg"), filepath.Join(c.root, "xdg"), ""} {
		config := base
		if config == "" {
			config = filepath.Join(c.home, ".config")
		} else {
			writeText(t, c.routing(), plainTable) // not the one in effect
		}
		table := filepath.Join(config, "loomux/routing.toml")
		writeText(t, table, wrongTable)
		before := c.state(t)
		code, output := c.run(t, "mux", nil, "XDG_CONFIG_HOME="+base)
		if code != 1 || !strings.Contains(output, "routing table: "+table+" is refused by the lane this install brings") {
			t.Fatalf("%s: %d\n%s", table, code, tail(output))
		}
		c.unchanged(t, before, output)
		writeText(t, table, aliasTable)
		if code, output := c.run(t, "mux", nil, "XDG_CONFIG_HOME="+base); code != 0 || readText(t, table) != aliasTable ||
			!strings.Contains(output, "Routing table "+table+": accepted by the lane this install brings") {
			t.Fatalf("%s: %d\n%s", table, code, tail(output))
		}
		if err := os.RemoveAll(filepath.Join(c.home, ".local")); err != nil {
			t.Fatal(err)
		}
	}
	if code, output := c.run(t, "mux", nil, "XDG_CONFIG_HOME=relative"); code != 1 ||
		!strings.Contains(output, "XDG_CONFIG_HOME must be absolute") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
}

// A run that cannot build loomux (no module in the cache, or no pinned Go) refuses to change the Pi packages or the
// table beside the installed lane; with neither to change it only skips the build (#308).
func TestWithoutItsLoomuxARunChangesNoOtherPieceOfTheCohort(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	c.table(t, plainTable)
	if code, output := c.run(t, "mux,pi", c.withOverlay(c.configurationOnly()...)); code != 0 ||
		!strings.Contains(output, "lane and Pi packages match: both are this checkout's") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	missing := "FAKE_MODULES_MISSING=1"
	c.checkout(t, laneScript("newer"))
	code, output := c.run(t, "mux,pi", c.configurationOnly(), missing)
	if code != 0 || !strings.Contains(output, "Configuration only: mux not synced: the Go modules go.sum pins are not all in the module cache") ||
		!strings.Contains(output, "lane and Pi packages not verified as a pair") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	core := filepath.Join(c.repo, "pi-packages/pi-loomatic-core/index.ts")
	former := readText(t, core)
	for _, change := range []struct {
		pi, table bool
		names     string
	}{{true, false, "the Pi packages pi-loomatic-core beside"}, {false, true, "the routing table (from "},
		{true, true, "the Pi packages pi-loomatic-core and the routing table (from "}} {
		writeText(t, core, former)
		c.table(t, plainTable)
		if change.pi {
			writeText(t, core, "// the next one\n")
		}
		if change.table {
			c.table(t, aliasTable)
		}
		before := c.state(t)
		code, output := c.run(t, "mux,pi", c.configurationOnly(), missing)
		if code != 1 || !strings.Contains(output, change.names) || !strings.Contains(output, "nothing was changed. Run "+
			"installer/sync install --yes --components mux,pi") {
			t.Fatalf("%+v: %d\n%s", change, code, tail(output))
		}
		c.unchanged(t, before, output)
	}
	// With the modules back, the whole cohort goes in: loomux, Pi, the table.
	code, output = c.run(t, "git,mux,pi", c.configurationOnly())
	if code != 0 || readText(t, filepath.Join(c.home, corePath)) != "// the next one\n" || readText(t, c.routing()) != aliasTable {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	expectOrder(t, output, "Installing "+filepath.Join(c.home, ".local/bin/loomux"), filepath.Join(c.home, corePath),
		filepath.Join(c.home, ".gitconfig"), "Installing overlay file "+c.routing(), "lane and Pi packages match")
}

// A home with no lane and no way to build one: nothing reads a table there, so the rest syncs and the table waits.
func TestAHomeWithoutALaneGetsNoTableAheadOfItsLoomux(t *testing.T) {
	c := newCohortMachine(t)
	c.table(t, plainTable)
	code, output := c.run(t, "mux", c.withOverlay(c.configurationOnly()...))
	if code != 0 || exists(c.routing()) || !exists(filepath.Join(c.home, ".gitconfig.local")) ||
		!strings.Contains(output, "held back: this run brings no loomux to check the routing table with") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	if code, output := c.run(t, "mux", nil); code != 0 || readText(t, c.routing()) != plainTable {
		t.Fatalf("%d\n%s", code, tail(output))
	}
}

// An npm package Pi needs and cannot get fails the run with loomux and Pi's files in place and the former table: the
// new table never goes ahead of Pi. A Pi source missing from the checkout refuses the run before anything changes.
func TestTheTableWaitsForPi(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	writeText(t, c.routing(), plainTable)
	c.table(t, aliasTable)
	c.stubs = &app.Stubs{PackageLists: func(*app.App, []string) error { return nil },
		PiExtensions: func(*app.App) error { return errors.New("npm: no matching version in the cache") }}
	code, output := c.run(t, "mux,pi", c.withOverlay())
	if code != 1 || !strings.Contains(output, "npm: no matching version") || readText(t, c.routing()) != plainTable ||
		!exists(filepath.Join(c.home, corePath)) || !exists(filepath.Join(c.home, ".local/bin/lane")) {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	if err := os.Remove(filepath.Join(c.repo, "pi-packages/pi-loomatic-core/index.ts")); err != nil {
		t.Fatal(err)
	}
	c.checkout(t, laneScript("newer"))
	before := c.state(t)
	code, output = c.run(t, "mux,pi", c.withOverlay())
	if code != 1 || !strings.Contains(output, "Missing Pi source: ") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.unchanged(t, before, output)
}

// The configuration-only sync fails on a lane and a Pi package of different checkouts, after syncing; an explicit
// install of one of them says so; one that would add a new table to the mismatch is refused.
func TestALaneAndAPiPackageOfDifferentCheckoutsAreReported(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	if code, output := c.run(t, "mux,pi", c.configurationOnly()); code != 0 {
		t.Fatal(tail(output))
	}
	writeText(t, filepath.Join(c.repo, "pi-packages/pi-loomatic-core/index.ts"), "// the next one\n")
	c.checkout(t, laneScript("newer"))
	message := "lane and Pi packages do not match: the Pi packages pi-loomatic-core are not this checkout's; run " +
		"installer/sync install --yes --components mux,pi"
	code, output := c.run(t, "mux", c.configurationOnly())
	if code != 1 || !strings.Contains(output, "bootstrap error: "+message) || strings.Contains(output, "did not finish") ||
		readText(t, filepath.Join(c.home, ".local/bin/lane")) != readText(t, c.lane) {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	if code, output := c.run(t, "mux", nil); code != 0 || !strings.Contains(output, "[bootstrap] "+message) {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.table(t, plainTable)
	before := c.state(t)
	code, output = c.run(t, "mux", c.withOverlay())
	if code != 1 || !strings.Contains(output, "but leave this home's Pi packages pi-loomatic-core as another checkout "+
		"installed them") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.unchanged(t, before, output)
	// A lane that is not the loomux the run installed: git places loomux and leaves the lane name alone.
	lane := filepath.Join(c.home, ".local/bin/lane")
	if err := os.Remove(lane); err != nil {
		t.Fatal(err)
	}
	writeText(t, lane, "#!/bin/sh\n# another lane\n")
	code, output = c.run(t, "git,pi", c.configurationOnly())
	if code != 1 || !strings.Contains(output, "lane and Pi packages do not match: "+lane+" is not the loomux this run "+
		"installed; run ") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
}

func TestADryRunNamesTheRoutingCheckAndBuildsNothing(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	c.table(t, wrongTable)
	before := c.state(t)
	code, output := c.run(t, "mux", c.withOverlay("--dry-run"))
	if code != 0 || len(c.calls(t, "go-args ")) > 0 || !strings.Contains(output, "Would check the routing table "+
		filepath.Join(c.overlay, "routing.toml")+" with the loomux this install brings") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.unchanged(t, before, output)
}

// The checkout's own loomux, really built, is what the gate runs: it loads the current keys and refuses a mistyped one.
func TestTheRealLoomuxChecksTheTable(t *testing.T) {
	goroot := goToolchain()
	if goroot == "" {
		t.Skip("no Go toolchain on this machine to stand in for the pinned one")
	}
	c := newCohortMachine(t)
	c.goroot = goroot
	built := filepath.Join(c.root, "real-loomux")
	build := exec.Command(filepath.Join(goroot, "bin/go"), "build", "-trimpath", "-buildvcs=false", "-o", built,
		"./"+app.LoomuxPackage)
	build.Dir = fixture.Checkout()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	c.lane = built // the fake go copies it: the fixture repository holds a stub of loomux's sources
	c.withGo(t)
	c.table(t, aliasTable)
	if code, output := c.run(t, "mux", c.withOverlay()); code != 0 || readText(t, c.routing()) != aliasTable {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.table(t, wrongTable)
	before := c.state(t)
	code, output := c.run(t, "mux", nil)
	if code != 1 || !strings.Contains(output, "is refused by the lane this install brings") ||
		!strings.Contains(output, "mistyped") || slices.Contains(c.calls(t, "lane "), "lane new") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.unchanged(t, before, output)
}
