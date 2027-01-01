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
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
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
// where the pinned Go is there, before the package step too. git and herdr bring the same loomux as mux.
func TestATableTheNewLoomuxRefusesStopsTheInstallBeforeAnythingChanges(t *testing.T) {
	for _, component := range []string{"mux", "git", "herdr"} {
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
	// A lane that is not the loomux the run installed: git places loomux and leaves the lane name alone. Pi's files are
	// this checkout's already (one that would change them is refused: TestPiPackagesChangeOnlyBesideTheirOwnLoomux).
	if code, output := c.run(t, "mux,pi", c.configurationOnly()); code != 0 {
		t.Fatal(tail(output))
	}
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

// A home with neither the pinned Go nor its modules: the refusal comes before the renamed GPU kit's directory moves and
// before any other package, having fetched only what loads the table, and says so.
func TestAColdInstallFetchesOnlyWhatChecksTheTableBeforeAnythingChanges(t *testing.T) {
	for _, components := range []string{"mux,colab-llm", "mux,pi", "git,pi,colab-llm"} {
		c := newCohortMachine(t)
		c.installedLane(t, laneScript("old"))
		c.table(t, wrongTable)
		writeText(t, filepath.Join(c.home, ".config/colab-qwen/profiles.toml"), "# the user's\n")
		before := c.state(t)
		code, output := c.run(t, components, c.withOverlay())
		if code != 1 || !strings.Contains(output, "unknown key mistyped; no binary, Pi file or configuration was changed "+
			"(it only fetched the pinned Go and the Go modules to check with, into mise's and Go's own directories). Fix") {
			t.Fatalf("%s: %d\n%s", components, code, tail(output))
		}
		c.unchanged(t, before, output)
		if calls := c.calls(t, "mise "); !reflect.DeepEqual(calls, []string{"mise install --locked go"}) {
			t.Fatalf("%s: %q", components, calls)
		}
	}
	// Accepted, the same install goes on: the kit's directory moves, after the check (the fake go's loomgpu then fails it).
	c := newCohortMachine(t)
	c.table(t, aliasTable)
	writeText(t, filepath.Join(c.home, ".config/colab-qwen/profiles.toml"), "# the user's\n")
	_, output := c.run(t, "mux,colab-llm", c.withOverlay())
	expectOrder(t, output, "accepted by the lane this install brings", "Moving "+filepath.Join(c.home, ".config/colab-qwen"))
	if readText(t, filepath.Join(c.home, ".config/colab-llm/profiles.toml")) != "# the user's\n" {
		t.Fatal(tail(output))
	}
}

// Without mise (a distro package the installer never installs) loomux cannot be had: refused beside an installed lane
// with nothing changed; a home without one goes on and has its table held back.
func TestWithoutMiseATableWaitsOrIsRefused(t *testing.T) {
	c := newCohortMachine(t)
	if err := os.Remove(filepath.Join(c.bin, "mise")); err != nil {
		t.Fatal(err)
	}
	c.table(t, plainTable)
	code, output := c.run(t, "mux", c.withOverlay())
	if code != app.PendingExit || exists(c.routing()) || !strings.Contains(output, "held back: this run brings no loomux") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.installedLane(t, laneScript("old"))
	before := c.state(t)
	code, output = c.run(t, "mux", c.withOverlay())
	if code != 1 || !strings.Contains(output, "loomux cannot be built now: mise, which installs the pinned Go, is a distro "+
		"package this machine lacks") || !strings.Contains(output, "it would change the routing table (from ") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.unchanged(t, before, output)
}

// On a Mac without mise, Homebrew brings it first, alone; a refusal names it with the rest.
func TestARefusalNamesTheMiseHomebrewBrought(t *testing.T) {
	c := newCohortMachine(t)
	c.platform = &platforms.Platform{Key: "darwin", InstallerPriority: []string{"brew"}}
	mise := filepath.Join(c.bin, "mise")
	if err := os.Rename(mise, filepath.Join(c.root, "brewed-mise")); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(c.bin, "brew"), "#!/bin/sh\nprintf 'brew %s\\n' \"$1 $2\" >> \"$FAKE_LOG\"\ncat \"${4#--file=}\" \"${5#--file=}\" "+
		"2>/dev/null >> \"$FAKE_LOG\"\nln -s ../brewed-mise '"+mise+"'\n")
	if err := os.Chmod(filepath.Join(c.bin, "brew"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.installedLane(t, laneScript("old"))
	c.table(t, wrongTable)
	before := c.state(t)
	code, output := c.run(t, "mux,git", c.withOverlay())
	if code != 1 || !strings.Contains(output, "no binary, Pi file or configuration was changed (it only installed mise with "+
		"Homebrew, then fetched the pinned Go and the Go modules to check with, into mise's and Go's own directories). Fix") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.unchanged(t, before, output)
	if got := c.calls(t, "brew "); !reflect.DeepEqual(got, []string{"brew bundle install", `brew "mise"`}) {
		t.Fatalf("%q", got)
	}
}

// git and herdr place loomux but not the lane name: a lane that is a file of its own stays in effect, so that lane, not
// the loomux beside it, checks the overlay's table. One that leads to loomux, by any link, is the new one.
func TestALaneTheRunDoesNotReplaceChecksTheTable(t *testing.T) {
	for _, component := range []string{"git", "herdr"} {
		c := newCohortMachine(t)
		c.withGo(t)
		c.installedLane(t, laneScript("old", "pi_aliases"))
		lane := filepath.Join(c.home, ".local/bin/lane")
		if err := os.Remove(lane); err != nil {
			t.Fatal(err)
		}
		own := strings.ReplaceAll(laneScript("own", "pi_aliases"), "@LOG@", c.log)
		writeText(t, lane, own)
		if err := os.Chmod(lane, 0o755); err != nil {
			t.Fatal(err)
		}
		c.table(t, aliasTable)
		before := c.state(t)
		code, output := c.run(t, component, c.withOverlay(c.configurationOnly()...))
		if code != 1 || !strings.Contains(output, "is refused by this machine's lane ("+lane+"): lane route: ") ||
			!strings.Contains(output, "This run does not replace that lane") || !strings.Contains(output, "--components mux;") {
			t.Fatalf("%s: %d\n%s", component, code, tail(output))
		}
		c.unchanged(t, before, output)
		if calls := c.calls(t, "lane "); !reflect.DeepEqual(calls, []string{"lane own"}) {
			t.Fatalf("%s: checked by %q", component, calls)
		}
		// One it loads goes in, though the loomux placed beside it would refuse it.
		c.checkout(t, laneScript("new", "claude"))
		c.table(t, plainTable)
		if code, output := c.run(t, component, c.withOverlay(c.configurationOnly()...)); code != 0 ||
			readText(t, c.routing()) != plainTable || readText(t, lane) != own {
			t.Fatalf("%s: %d\n%s", component, code, tail(output))
		}
		// An absolute link through another one is the new loomux's.
		hop := filepath.Join(c.root, "hop")
		if err := errors.Join(os.Remove(lane), os.Symlink(filepath.Join(c.home, ".local/bin/loomux"), hop),
			os.Symlink(hop, lane)); err != nil {
			t.Fatal(err)
		}
		if code, output := c.run(t, component, c.withOverlay(c.configurationOnly()...)); code != 1 ||
			!strings.Contains(output, "is refused by the lane this install brings") {
			t.Fatalf("%s: %d\n%s", component, code, tail(output))
		}
	}
}

// A ~/.local/bin linked into the checkout becomes a real directory before loomux is placed, with a copy of what each link
// in it led to: a lane linked to loomux there is left the old binary under git and herdr, so it checks the table. mux
// links it again, so the new loomux does.
func TestALaneTheInstallCopiesOutOfTheCheckoutChecksTheTable(t *testing.T) {
	for _, component := range []string{"git", "herdr", "mux"} {
		c := newCohortMachine(t)
		c.withGo(t)
		c.installedLane(t, laneScript("old", "pi_aliases"))
		bin, legacy := filepath.Join(c.home, ".local/bin"), filepath.Join(c.repo, "legacy-bin")
		if err := errors.Join(os.Rename(bin, legacy), os.Symlink(legacy, bin)); err != nil {
			t.Fatal(err)
		}
		lane, loomux := filepath.Join(bin, "lane"), filepath.Join(bin, "loomux")
		old := readText(t, lane)
		c.table(t, aliasTable)
		before := c.state(t)
		code, output := c.run(t, component, c.withOverlay(c.configurationOnly()...))
		if component == "mux" {
			if code != 0 || readText(t, c.routing()) != aliasTable || readText(t, lane) != readText(t, c.lane) {
				t.Fatalf("%d\n%s", code, tail(output))
			}
			continue
		}
		if code != 1 || !strings.Contains(output, "is refused by this machine's lane ("+lane+"): lane route: ") ||
			!strings.Contains(output, "--components mux;") {
			t.Fatalf("%s: %d, the table is there: %v, lane is the old one: %v\n%s", component, code, exists(c.routing()),
				readText(t, lane) == old, tail(output))
		}
		c.unchanged(t, before, output)
		if calls := c.calls(t, "lane "); !reflect.DeepEqual(calls, []string{"lane old"}) {
			t.Fatalf("%s: checked by %q", component, calls)
		}
		// One the old lane loads goes in, and that lane is what the install leaves beside the new loomux.
		c.checkout(t, laneScript("new", "claude"))
		c.table(t, plainTable)
		if code, output := c.run(t, component, c.withOverlay(c.configurationOnly()...)); code != 0 ||
			readText(t, c.routing()) != plainTable || readText(t, lane) != old || readText(t, loomux) != readText(t, c.lane) {
			t.Fatalf("%s: %d\n%s", component, code, tail(output))
		}
	}
}

// A run that changes Pi packages calling loomux and leaves the lane as it is: only beside a lane that is this
// checkout's loomux. Pi alone, a GPU kit's pi-gpu, and git beside a lane of its own.
func TestPiPackagesChangeOnlyBesideTheirOwnLoomux(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	if code, output := c.run(t, "mux,pi", c.configurationOnly()); code != 0 {
		t.Fatal(tail(output))
	}
	core := filepath.Join(c.repo, "pi-packages/pi-loomatic-core/index.ts")
	gpu := filepath.Join(c.repo, "pi-packages/pi-gpu/index.ts")
	lane := filepath.Join(c.home, ".local/bin/lane")
	writeText(t, core, "// the next one\n")
	if code, output := c.run(t, "pi", c.configurationOnly()); code != 0 ||
		readText(t, filepath.Join(c.home, corePath)) != "// the next one\n" ||
		!strings.Contains(output, "lane and Pi packages match") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	refused := func(components string, argv []string, names, why, run string, extra ...string) {
		t.Helper()
		before, packages := c.state(t), len(c.calls(t, "mise "))
		code, output := c.run(t, components, argv, extra...)
		if code != 1 || !strings.Contains(output, "this run would change the Pi packages "+names+" beside a lane of "+
			"another checkout: "+lane+" "+why) || !strings.Contains(output, "nothing was changed. Run installer/sync "+
			"install --yes --components "+run) {
			t.Fatalf("%s: %d\n%s", components, code, tail(output))
		}
		c.unchanged(t, before, output)
		if len(c.calls(t, "mise ")) != packages {
			t.Fatalf("%s: the package step ran\n%s", components, tail(output))
		}
	}
	c.checkout(t, laneScript("newer"))
	writeText(t, core, "// the one after\n")
	writeText(t, gpu, "// the one after\n")
	const differs, unknown = "is not this checkout's loomux, and this run does not replace it", "is not replaced by this run, " +
		"which cannot build this checkout's loomux to compare it with"
	refused("pi", c.configurationOnly(), "pi-gpu, pi-loomatic-core", differs, "mux,pi")
	refused("pi", nil, "pi-gpu, pi-loomatic-core", differs, "mux,pi")
	refused("pi", c.configurationOnly(), "pi-gpu, pi-loomatic-core", unknown, "mux,pi", "FAKE_MODULES_MISSING=1")
	refused("vast-llm", nil, "pi-gpu", differs, "mux,pi,vast-llm")
	if err := os.Remove(lane); err != nil {
		t.Fatal(err)
	}
	writeText(t, lane, "#!/bin/sh\n# another lane\n")
	refused("git,pi", c.configurationOnly(), "pi-gpu, pi-loomatic-core", differs, "mux,pi")
	if code, output := c.run(t, "mux,pi", c.configurationOnly()); code != 0 ||
		readText(t, filepath.Join(c.home, corePath)) != "// the one after\n" {
		t.Fatalf("%d\n%s", code, tail(output))
	}
}

// A Pi package that calls loomux counts without pi-loomatic-core's manifest: a GPU kit's pi-gpu, a leftover, a file of a
// package, or one under PI_CODING_AGENT_DIR. One that is this checkout's asks for no other.
func TestALeftoverPiPackageIsPartOfTheCohort(t *testing.T) {
	for _, item := range []struct{ name, file, agent string }{{"pi-gpu", "index.ts", ""}, {"pi-agy-acp", "acp.ts", ""},
		{"pi-loomatic-core", "listener.ts", ""}, {"pi-gpu", "package.json", "agent"}} {
		c := newCohortMachine(t)
		c.withGo(t)
		c.installedLane(t, laneScript("old"))
		c.table(t, aliasTable)
		packages, extra := filepath.Join(c.home, ".pi/agent/packages"), []string{}
		if item.agent != "" {
			packages = filepath.Join(c.home, item.agent, "packages")
			extra = append(extra, "PI_CODING_AGENT_DIR="+filepath.Join(c.home, item.agent))
		}
		directory := filepath.Join(packages, item.name)
		writeText(t, filepath.Join(directory, item.file), "// another checkout's\n")
		before := c.state(t)
		code, output := c.run(t, "mux", c.withOverlay(), extra...)
		if code != 1 || !strings.Contains(output, "but leave this home's Pi packages "+item.name+" as another checkout "+
			"installed them") || !strings.Contains(output, "or remove "+directory+" if this machine no longer uses them") {
			t.Fatalf("%+v: %d\n%s", item, code, tail(output))
		}
		c.unchanged(t, before, output)
		if calls := c.calls(t, "mise "); len(calls) > 0 {
			t.Fatalf("%+v: %q", item, calls)
		}
		code, output = c.run(t, "mux", c.configurationOnly(), extra...)
		if code != 1 || !strings.Contains(output, "lane and Pi packages do not match: the Pi packages "+item.name+
			" are not this checkout's; run ") || !strings.Contains(output, "or remove "+directory) {
			t.Fatalf("%+v: %d\n%s", item, code, tail(output))
		}
		if item.name != "pi-gpu" {
			continue
		}
		for _, name := range []string{"package.json", "README.md", "gpu-job.ts", "index.ts"} {
			writeText(t, filepath.Join(directory, name), readText(t, filepath.Join(c.repo, "pi-packages/pi-gpu", name)))
		}
		if code, output := c.run(t, "mux", c.withOverlay(c.configurationOnly()...), extra...); code != 0 ||
			readText(t, c.routing()) != aliasTable || !strings.Contains(output, "lane and Pi packages match") {
			t.Fatalf("%+v: %d\n%s", item, code, tail(output))
		}
	}
}

// Another --home than the user's own has its own table: the user's XDG_CONFIG_HOME, outside it, is not read.
func TestAnotherHomesTableIsNotTheUsersXdgOne(t *testing.T) {
	c := newCohortMachine(t)
	xdg := filepath.Join(c.root, "user/xdg")
	writeText(t, filepath.Join(xdg, "loomux/routing.toml"), plainTable)
	writeText(t, c.routing(), wrongTable)
	extra := []string{"HOME=" + filepath.Join(c.root, "user"), "XDG_CONFIG_HOME=" + xdg}
	if code, output := c.run(t, "mux", nil, extra...); code != 1 ||
		!strings.Contains(output, "routing table: "+c.routing()+" is refused by the lane this install brings") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	writeText(t, filepath.Join(xdg, "loomux/routing.toml"), wrongTable)
	writeText(t, c.routing(), plainTable)
	if code, output := c.run(t, "mux", nil, extra...); code != 0 {
		t.Fatalf("%d\n%s", code, tail(output))
	}
}

func TestAnUnreadableUnmanagedTableStopsTheInstall(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	if err := os.MkdirAll(c.routing(), 0o755); err != nil {
		t.Fatal(err)
	}
	before := c.state(t)
	code, output := c.run(t, "mux", nil)
	if code != 1 || !strings.Contains(output, "routing table: "+c.routing()+" cannot be read (") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.unchanged(t, before, output)
}

// A run that cannot build loomux and changes no piece of the cohort still has the installed lane check the overlay's
// table: the one in effect must load.
func TestWithoutItsLoomuxTheInstalledLaneChecksAnUnchangedTable(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	c.installedLane(t, laneScript("old", "claude"))
	c.table(t, plainTable)
	writeText(t, c.routing(), plainTable)
	before := c.state(t)
	code, output := c.run(t, "mux", c.withOverlay(c.configurationOnly()...), "FAKE_MODULES_MISSING=1")
	if code != 1 || !strings.Contains(output, "is refused by this machine's lane (") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.unchanged(t, before, output)
}

// A machine with a GPU kit whose sync can build neither loomux nor the kit changes neither: the pair is not verified,
// which is no mismatch (#308: the run goes on).
func TestAKitSkippedWithItsLoomuxIsNoMismatch(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	c.installedLane(t, laneScript("old"))
	index := filepath.Join(c.home, ".pi/agent/packages/pi-gpu/index.ts")
	writeText(t, index, "// the former one\n")
	code, output := c.run(t, "mux,vast-llm", c.configurationOnly(), "FAKE_MODULES_MISSING=1")
	if code != 0 || readText(t, index) != "// the former one\n" ||
		!strings.Contains(output, "lane and Pi packages not verified as a pair") ||
		!strings.Contains(output, "--components mux,vast-llm") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
}

// A lane link that leads nowhere is no lane: the loomux git brings checks the table.
func TestADanglingLaneLeavesTheCheckToTheNewLoomux(t *testing.T) {
	c := newCohortMachine(t)
	c.withGo(t)
	lane := filepath.Join(c.home, ".local/bin/lane")
	if err := errors.Join(os.MkdirAll(filepath.Dir(lane), 0o755), os.Symlink(filepath.Join(c.root, "gone"), lane)); err != nil {
		t.Fatal(err)
	}
	c.table(t, wrongTable)
	before := c.state(t)
	code, output := c.run(t, "git", c.withOverlay(c.configurationOnly()...))
	if code != 1 || !strings.Contains(output, "is refused by the lane this install brings") {
		t.Fatalf("%d\n%s", code, tail(output))
	}
	c.unchanged(t, before, output)
}
