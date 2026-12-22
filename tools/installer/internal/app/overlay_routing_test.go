package app

// #415: roles are routing-table data, so an overlay routing.toml is loaded by the machine's installed lane before
// anything is written: a table that lane refuses (roles or classes an older binary does not know) fails the sync,
// never half-applies; without an installed lane there is nothing to check yet.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// olderLane is an installed lane that knows only the built-in roles, as a binary before classes: it refuses a table
// with [roles.engineer] and records the table and environment it was given.
const olderLane = `#!/bin/sh
table="$XDG_CONFIG_HOME/loomux/routing.toml"
cp "$table" "$LANE_SEEN_DIR/table" 2>/dev/null
printf '%s\n' "$*" > "$LANE_SEEN_DIR/argv"
env > "$LANE_SEEN_DIR/env"
if grep -q 'roles.engineer' "$table"; then
  echo "lane route: $table: [roles.engineer]: unknown role (known: writer, review, ops, coordinator)" >&2
  exit 1
fi
echo '[]'
`

const engineerTable = routingText + "\n[roles.engineer]\nclass = \"write\"\nkind = \"codex\"\n"

func (f *overlayFixture) installLane(seen string) {
	f.t.Helper()
	script := strings.Replace(olderLane, "$LANE_SEEN_DIR", seen, -1)
	writeFile(f.t, filepath.Join(f.home, InstalledLane), []byte(script), 0o755)
}

func TestAnOverlayRoutingTableTheInstalledLaneRefusesFailsTheSync(t *testing.T) {
	f := newOverlayFixture(t)
	seen := filepath.Join(f.root, "seen")
	os.MkdirAll(seen, 0o755)
	f.installLane(seen)
	f.manifest("[files]\n\"~/.config/loomux/routing.toml\" = \"routing.toml\"\n")
	source := f.write("routing.toml", engineerTable)
	// The check runs with the installer's PATH (LoadOverlay's lookup), never the process's own.
	path := filepath.Join(f.root, "marker-bin") + ":" + gokit.SystemPath()
	lookup := envOf(map[string]string{"PATH": path})
	_, err := LoadOverlay(f.overlay, f.home, "", lookup, nil)
	if err == nil || !strings.Contains(err.Error(), "is refused by this machine's lane ("+filepath.Join(f.home,
		InstalledLane)+"): lane route: "+source+": [roles.engineer]: unknown role") {
		t.Fatal(err)
	}
	if env := "\n" + readText(t, filepath.Join(seen, "env")); !strings.Contains(env, "\nPATH="+path+"\n") {
		t.Errorf("env %s", env)
	}
	message := err.Error()
	if !strings.Contains(message, "needs the newer binary first") || strings.Contains(message, "loomatic-routing-") ||
		strings.Contains(message, overlaySecret) ||
		!strings.Contains(message, "check the binary with `lane route` (it lists the roles with their classes), then "+
			"add the table and check `lane route <role>`") {
		t.Error(message)
	}
	if _, err := os.Stat(filepath.Join(f.home, ".config/loomux/routing.toml")); !os.IsNotExist(err) {
		t.Errorf("the table was written: %v", err)
	}
	if got := readText(t, filepath.Join(seen, "table")); got != engineerTable {
		t.Errorf("lane read %q", got)
	}
	if argv := strings.TrimSpace(readText(t, filepath.Join(seen, "argv"))); argv != "route --json" {
		t.Errorf("argv %q", argv)
	}
	env := readText(t, filepath.Join(seen, "env"))
	if !strings.Contains(env, "HOME="+f.home+"\n") || strings.Contains(env, "XDG_CONFIG_HOME="+f.home) ||
		!strings.Contains(env, "XDG_STATE_HOME=") {
		t.Errorf("env %s", env)
	}
	// A table that lane loads passes, and nothing of the check is left behind.
	f.write("routing.toml", routingText)
	if plan, err := LoadOverlay(f.overlay, f.home, "", lookup, nil); err != nil || len(plan.Files) != 1 ||
		string(plan.Files[0].Content) != routingText {
		t.Fatal(plan, err)
	}
	scratch := ""
	for _, line := range strings.Split(readText(t, filepath.Join(seen, "env")), "\n") {
		if value, ok := strings.CutPrefix(line, "TMPDIR="); ok {
			scratch = value
		}
	}
	if _, err := os.Stat(scratch); scratch == "" || !os.IsNotExist(err) || !strings.Contains(scratch, "loomatic-routing-") {
		t.Errorf("scratch %q: %v", scratch, err)
	}
}

func TestWithoutAnInstalledLaneTheOverlayRoutingTableIsOnlyCheckedAsToml(t *testing.T) {
	f := newOverlayFixture(t)
	f.manifest("[files]\n\"~/.config/loomux/routing.toml\" = \"routing.toml\"\n")
	f.write("routing.toml", engineerTable)
	if plan, err := f.load(""); err != nil || len(plan.Files) != 1 {
		t.Fatal(plan, err)
	}
	f.write("routing.toml", "[roles\n")
	f.refused(regexp.QuoteMeta("not valid TOML"), "")
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A lane that cannot be told present fails the sync: only a lane that does not exist skips the check (B3 review).
func TestAnInstalledLaneThatCannotBeStattedFailsTheSync(t *testing.T) {
	f := newOverlayFixture(t)
	f.manifest("[files]\n\"~/.config/loomux/routing.toml\" = \"routing.toml\"\n")
	source := f.write("routing.toml", routingText)
	lane := filepath.Join(f.home, InstalledLane)
	// A directory where the lane goes is no lane: refused, never skipped.
	if err := os.MkdirAll(lane, 0o755); err != nil {
		t.Fatal(err)
	}
	f.refused(regexp.QuoteMeta("overlay: "+source+" (for ~/.config/loomux/routing.toml) cannot be checked by this "+
		"machine's lane ("+lane+"): it is no file; nothing was written"), "")
	if err := os.Remove(lane); err != nil {
		t.Fatal(err)
	}
	// A lane in a directory that cannot be searched: os.Stat fails with no ErrNotExist.
	writeFile(t, lane, []byte("#!/bin/sh\necho '[]'\n"), 0o755)
	bin := filepath.Dir(lane)
	if err := os.Chmod(bin, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(bin, 0o755) })
	if _, err := os.Stat(lane); err == nil || os.IsNotExist(err) {
		t.Skipf("this user can stat %s in an unsearchable directory (root?): %v", lane, err)
	}
	f.refused(regexp.QuoteMeta("cannot be checked by this machine's lane ("+lane+"): stat "+lane+": permission "+
		"denied; nothing was written"), "")
	if _, err := os.Stat(filepath.Join(f.home, ".config/loomux/routing.toml")); !os.IsNotExist(err) {
		t.Errorf("the table was written: %v", err)
	}
}
