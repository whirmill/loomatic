package syncmain

// test_bootstrap_overlay.py (its command-line cases): `install --overlay PATH` through the installer: an unmatched
// machine label refused before any write, the global mise config from the overlay, the remembered overlay reapplied
// and forgotten with the contracts rendered from its profile, refusals that print no secret, and the [selection]
// with the real manifest. The engine cases are in app/overlay_test.go.

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	overlaySecret = "overlay-fixture-secret-value"
	privateKey    = "-----BEGIN OPENSSH PRIVATE KEY-----\n" + overlaySecret + "\n-----END OPENSSH PRIVATE KEY-----\n" // gitleaks:allow (synthetic test value)
	routingText   = "[roles.writer]\nclass = \"write\"\nkind = \"claude\"\neffort = \"high\"\n"
	miseConfig    = "[tools]\nnode = \"24\"\n\n[settings]\nexperimental = false\n"
)

type overlayCLI struct {
	t                         *testing.T
	repo, root, home, overlay string
}

func newOverlayCLI(t *testing.T) *overlayCLI {
	raw, err := os.MkdirTemp("", "overlay-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	o := &overlayCLI{t, fixtureRepo(t), root, filepath.Join(root, "home"), filepath.Join(root, "overlay")}
	for _, dir := range []string{o.home, o.overlay} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

func (o *overlayCLI) write(relative, text string) {
	mustWrite(o.t, filepath.Join(o.overlay, relative), text)
}

func (o *overlayCLI) manifest(text string) { o.write("loomatic-overlay.toml", "format = 1\n"+text) }

func (o *overlayCLI) standard() {
	o.manifest("[files]\n\"~/.config/loomatic/profile.toml\" = \"profile.toml\"\n" +
		"\"~/.gitconfig.local\" = \"gitconfig.local\"\n\"~/.ssh/config.local\" = \"ssh-config.local\"\n" +
		"[machines.box2.files]\n\"~/.config/loomux/routing.toml\" = \"box2/routing.toml\"\n" +
		"\"~/.gitconfig.local\" = \"box2/gitconfig.local\"\n" +
		"[machines.box3.files]\n\"~/.codex/config.local.toml\" = \"box3/codex.toml\"\n")
	o.write("profile.toml", "[language]\nuser = \"French\"\n")
	o.write("gitconfig.local", "[user]\n  name = Example User\n")
	o.write("ssh-config.local", "Host box\n  User me\n")
	o.write("box2/routing.toml", routingText)
	o.write("box2/gitconfig.local", "[user]\n  name = Box Two\n")
	o.write("box3/codex.toml", "model = \"example\"\n")
}

func (o *overlayCLI) env() []string {
	return append(entryEnv(o.home, gokit.SystemPath()), "CLAUDE_CONFIG_DIR=")
}

func (o *overlayCLI) install(args ...string) syncResult {
	o.t.Helper()
	return runSync(o.t, o.repo, o.env(), append([]string{"install", "--yes", "--skip-dependency-install", "--home", o.home},
		args...)...)
}

func (o *overlayCLI) ok(done syncResult) syncResult {
	o.t.Helper()
	if done.code != 0 {
		o.t.Fatalf("exit %d: %s%s", done.code, done.stderr, done.stdout[max(0, len(done.stdout)-2000):])
	}
	return done
}

func (o *overlayCLI) record() *py.Object {
	o.t.Helper()
	data, err := os.ReadFile(filepath.Join(o.home, ".local/state/loomatic/installed.json"))
	if err != nil {
		o.t.Fatal(err)
	}
	value, err := py.Loads(string(data))
	if err != nil {
		o.t.Fatal(err)
	}
	return py.Dict(value)
}

func (o *overlayCLI) contractsAgree() {
	o.t.Helper()
	if done := runSync(o.t, o.repo, o.env(), "render-contracts", "--installed", "--home", o.home); done.code != 0 {
		o.t.Errorf("the installed contracts disagree: %s", done.stderr)
	}
}

func (o *overlayCLI) homeEmpty() bool {
	entries, _ := os.ReadDir(o.home)
	return len(entries) == 0
}

func (o *overlayCLI) read(relative string) string {
	data, _ := os.ReadFile(filepath.Join(o.home, relative))
	return string(data)
}

func TestCliRefusesAnUnmatchedMachineLabelBeforeAnyWrite(t *testing.T) {
	o := newOverlayCLI(t)
	o.standard()
	refused := o.install("--components", "claude", "--overlay", o.overlay, "--overlay-machine", "box9")
	if refused.code == 0 || !strings.Contains(refused.stdout+refused.stderr, "machine label 'box9' matches no") {
		t.Errorf("exit %d: %s", refused.code, refused.stderr)
	}
	if lexists(filepath.Join(o.home, ".gitconfig.local")) || lexists(filepath.Join(o.home, ".local/state/loomatic/installed.json")) {
		t.Error("the refused install wrote")
	}
}

// The runtime policy (#255): mise's global config comes from the private overlay, never from this repository; an
// install writes it with its mode.
func TestCliInstallsTheGlobalMiseConfigFromTheOverlay(t *testing.T) {
	o := newOverlayCLI(t)
	o.manifest("[files]\n\"~/.config/mise/config.toml\" = \"mise/config.toml\"\n")
	o.write("mise/config.toml", miseConfig)
	o.ok(o.install("--components", "git", "--overlay", o.overlay))
	target := filepath.Join(o.home, ".config/mise/config.toml")
	info, err := os.Stat(target)
	if err != nil || o.read(".config/mise/config.toml") != miseConfig || info.Mode().Perm() != 0o644 {
		t.Errorf("%v %v", info, err)
	}
}

func TestCliInstallsRemembersReappliesAndForgetsTheOverlay(t *testing.T) {
	o := newOverlayCLI(t)
	o.standard()
	o.ok(o.install("--components", "claude", "--overlay", o.overlay, "--overlay-machine", "box2"))
	if got := o.record().Value("overlay"); !py.Equal(got, py.NewObject("path", o.overlay, "machine", "box2")) {
		t.Errorf("overlay %v", got)
	}
	if !strings.Contains(o.read(".claude/CLAUDE.md"), "French") || o.read(".config/loomux/routing.toml") != routingText {
		t.Error("the overlay was not applied")
	}
	o.contractsAgree()
	// A later configuration-only sync of the recorded selection reapplies it: a new profile re-renders the installed
	// contract although no component changed.
	o.write("profile.toml", "[language]\nuser = \"German\"\n")
	again := o.ok(o.install())
	if !strings.Contains(again.stdout, "reapplying the remembered") || !strings.Contains(o.read(".claude/CLAUDE.md"), "German") {
		t.Errorf("not reapplied: %s", again.stdout)
	}
	o.contractsAgree()
	o.ok(o.install("--components", "claude", "--overlay", "none"))
	if o.record().Has("overlay") {
		t.Error("the overlay was not forgotten")
	}
	if !strings.Contains(o.read(".claude/CLAUDE.md"), "German") { // its files stay
		t.Error("the overlay's rendering was undone")
	}
}

func TestCliRefusalsPrintNoSecret(t *testing.T) {
	o := newOverlayCLI(t)
	o.manifest("[files]\n\"~/.ssh/config.local\" = \"ssh-config.local\"\n")
	o.write("ssh-config.local", privateKey)
	refused := o.install("--components", "claude", "--overlay", o.overlay)
	if refused.code != 1 || !strings.Contains(refused.stderr, "holds a private key") ||
		strings.Contains(refused.stdout+refused.stderr, overlaySecret) {
		t.Errorf("exit %d: %s", refused.code, refused.stderr)
	}
	if lexists(filepath.Join(o.home, ".ssh")) || lexists(filepath.Join(o.home, ".claude")) {
		t.Error("the refused install wrote")
	}
	inside := o.install("--components", "claude", "--overlay", filepath.Join(o.repo, "config"))
	if inside.code != 1 || !strings.Contains(inside.stderr, "inside this repository") {
		t.Errorf("inside: exit %d: %s", inside.code, inside.stderr)
	}
	if machine := o.install("--components", "claude", "--overlay-machine", "box2"); !strings.Contains(machine.stderr, "--overlay-machine needs --overlay") {
		t.Errorf("machine only: %s", machine.stderr)
	}
}

// antigen: the manifest's last dependency until it became a manual step (#171, 8f), a retired name now.
func (o *overlayCLI) realSelection() {
	o.manifest("[selection]\ncomponents = [\"posting\"]\ndependencies = [\"antigen\"]\n" +
		"[machines.box2.selection]\ncomponents = [\"lazydocker\"]\n")
}

func TestCliDryRunPlansDefaultsAndSelectionAndWritesNothing(t *testing.T) {
	o := newOverlayCLI(t)
	o.realSelection()
	planned := o.ok(o.install("--dry-run", "--overlay", o.overlay, "--overlay-machine", "box2"))
	for _, part := range []string{"Overlay selection [selection] and [machines.box2.selection]: components posting, " +
		"lazydocker added to the defaults", o.home + "/.config/posting/config.yaml", "lazydocker syncs no files"} {
		if !strings.Contains(planned.stdout, part) {
			t.Errorf("stdout lacks %q", part)
		}
	}
	if strings.Contains(planned.stdout, "dependencies antigen added") ||
		!strings.Contains(planned.stderr, "'antigen' is no longer a dependency: it is a documented manual step now") {
		t.Errorf("antigen: %s", planned.stderr)
	}
	if !o.homeEmpty() {
		t.Error("the dry run wrote")
	}
	explicit := o.ok(o.install("--dry-run", "--components", "claude", "--dependencies", "antigen", "--overlay", o.overlay,
		"--overlay-machine", "box2"))
	if !strings.Contains(explicit.stdout, "components not added, --components") ||
		strings.Contains(explicit.stdout, "dependencies not added") {
		t.Errorf("stdout %s", explicit.stdout)
	}
	for _, where := range []string{"--dependencies", "overlay: [selection] dependencies"} {
		if !strings.Contains(explicit.stderr, "Deprecated: "+where+": 'antigen' is no longer a dependency: it is a documented manual step now") {
			t.Errorf("stderr lacks %s's line: %s", where, explicit.stderr)
		}
	}
	if strings.Contains(explicit.stdout, ".config/posting") || strings.Contains(explicit.stdout, "lazydocker") || !o.homeEmpty() {
		t.Error("the explicit list kept the overlay's selection, or the dry run wrote")
	}
}

func deprecatedNames(stderr string) []string {
	var out []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "[bootstrap] Deprecated: ") {
			out = append(out, strings.Split(line, "'")[1])
		}
	}
	return out
}

// The AKS toolchain left the manifest's dependencies for the package lists (#171): an overlay that still names them
// selects the kubernetes-azure component instead, one deprecation line per name; az-log-analytics selects nothing.
func TestCliAnOverlayNamingTheFormerAksDependenciesStillLoadsAndSyncs(t *testing.T) {
	o := newOverlayCLI(t)
	o.manifest("[selection]\ndependencies = [\"kubernetes-azure\", \"kubectl\", \"az-log-analytics\"]\n" +
		"[machines.box2.selection]\ndependencies = [\"helm\"]\n")
	synced := o.ok(o.install("--overlay", o.overlay, "--overlay-machine", "box2"))
	if got := deprecatedNames(synced.stderr); !slices.Equal(got, []string{"kubernetes-azure", "kubectl", "az-log-analytics", "helm"}) {
		t.Errorf("deprecated %v", got)
	}
	if !strings.Contains(strings.Split(synced.stderr, "\n")[2]+synced.stderr, "documented manual step") ||
		!strings.Contains(synced.stdout, "Overlay selection [selection] and [machines.box2.selection]: components kubernetes-azure added to the defaults") {
		t.Errorf("stdout %s", synced.stdout)
	}
	record := o.record()
	components, _ := py.StringList(record.Value("components"))
	if slices.Contains(components, "kubernetes-azure") || !py.Equal(record.Value("overlay"), py.NewObject("path", o.overlay, "machine", "box2")) {
		t.Errorf("record %s", py.MustDumps(record, py.DumpOptions{}))
	}
	if info, err := os.Stat(filepath.Join(o.home, ".gitconfig")); err != nil || !info.Mode().IsRegular() {
		t.Error("~/.gitconfig was not synced")
	}
}

func TestCliRetiredDependencyNamesSelectTheirComponent(t *testing.T) {
	o := newOverlayCLI(t)
	planned := o.ok(o.install("--dry-run", "--components", "git", "--dependencies", "kubectl,git"))
	for _, part := range []string{"[bootstrap] Deprecated: --dependencies: 'kubectl' is no longer a dependency: the package " +
		"lists install it with the component kubernetes-azure", "name kubernetes-azure in --components and drop 'kubectl'"} {
		if !strings.Contains(planned.stderr, part) {
			t.Errorf("stderr lacks %q", part)
		}
	}
	for _, part := range []string{"Retired dependency names: also installing kubernetes-azure", "kubernetes-azure syncs no files"} {
		if !strings.Contains(planned.stdout, part) {
			t.Errorf("stdout lacks %q", part)
		}
	}
	refused := o.install("--dry-run", "--components", "git", "--dependencies", "kubectl,no-such-tool")
	if refused.code != 1 || !strings.Contains(refused.stderr, "Unknown selection item: no-such-tool") || !o.homeEmpty() {
		t.Errorf("exit %d: %s", refused.code, refused.stderr)
	}
}

// The language servers left the manifest's dependencies for the package lists (#171): an overlay that still names
// them selects the nvim or lsp-extra component instead, one deprecation line per name; lsp-rust selects nothing.
func TestCliAnOverlayNamingTheFormerLanguageServerDependenciesStillLoadsAndSyncs(t *testing.T) {
	o := newOverlayCLI(t)
	o.manifest("[selection]\ndependencies = [\"lsp\", \"lsp-go\", \"lsp-rust\"]\n" +
		"[machines.box2.selection]\ndependencies = [\"lsp-extra\", \"stylua\"]\n")
	synced := o.ok(o.install("--overlay", o.overlay, "--overlay-machine", "box2"))
	if got := deprecatedNames(synced.stderr); !slices.Equal(got, []string{"lsp", "lsp-go", "lsp-rust", "lsp-extra", "stylua"}) {
		t.Errorf("deprecated %v", got)
	}
	if !strings.Contains(synced.stdout, "Overlay selection [selection] and [machines.box2.selection]: components nvim, lsp-extra added to the defaults") {
		t.Errorf("stdout %s", synced.stdout)
	}
	if info, err := os.Stat(filepath.Join(o.home, ".config/nvim/init.lua")); err != nil || !info.Mode().IsRegular() {
		t.Error("nvim's configuration did not sync")
	}
	components, _ := py.StringList(o.record().Value("components"))
	if !slices.Contains(components, "nvim") || slices.Contains(components, "lsp-extra") {
		t.Errorf("components %v", components)
	}
	planned := o.ok(o.install("--dry-run", "--components", "git", "--dependencies", "lsp-terraform,git", "--overlay", "none"))
	if !strings.Contains(planned.stderr, "'lsp-terraform' is no longer a dependency: the package lists install it with the component lsp-extra") ||
		!strings.Contains(planned.stdout, "Retired dependency names: also installing lsp-extra") {
		t.Errorf("planned %s %s", planned.stdout, planned.stderr)
	}
}

func TestCliRefusesAnUnknownSelectionNameBeforeAnyWrite(t *testing.T) {
	o := newOverlayCLI(t)
	o.manifest("[selection]\ncomponents = [\"posting\", \"no-such-tool\"]\n")
	refused := o.install("--overlay", o.overlay)
	if refused.code != 1 || !strings.Contains(refused.stderr, "[selection] components: unknown 'no-such-tool' (valid: ") ||
		!strings.Contains(strings.SplitN(refused.stderr, "valid:", 2)[1], "posting") || !o.homeEmpty() {
		t.Errorf("exit %d: %s", refused.code, refused.stderr)
	}
}

// yazi left Loomatic: an overlay (or command line) still naming it fails closed, before any write, saying it was
// removed and what to do instead of listing every valid name.
func TestCliRefusesARemovedSelectionNameNamingTheRemoval(t *testing.T) {
	o := newOverlayCLI(t)
	o.manifest("[selection]\ncomponents = [\"posting\"]\n[machines.box2.selection]\ncomponents = [\"yazi\"]\ndependencies = [\"yazi\"]\n")
	refused := o.install("--overlay", o.overlay)
	if refused.code != 1 || !strings.Contains(refused.stderr, "[machines.box2.selection] components: 'yazi' was removed from "+
		"Loomatic (docs/cleanup.md, \"Retired: yazi\"); drop it from the overlay selection") ||
		strings.Contains(refused.stderr, "valid:") || !o.homeEmpty() {
		t.Errorf("exit %d: %s", refused.code, refused.stderr)
	}
	o.manifest("")
	refused = o.install("--components", "nvim,yazi")
	if refused.code != 1 || !strings.Contains(refused.stderr, "'yazi' was removed from Loomatic (docs/cleanup.md, \"Retired: "+
		"yazi\"); drop it from the components selection") || !o.homeEmpty() {
		t.Errorf("exit %d: %s", refused.code, refused.stderr)
	}
}

// The configuration-only sync of the recorded selection (8.1, #171): the remembered overlay's selection is added, its
// dependencies are not installed, and a dependencies-kind component the home does not have yet installs nothing. The
// record is one an earlier Loomatic wrote (with the retired commit): its fields are read as before.
func TestCliConfigurationOnlySyncAppliesTheRememberedSelectionWithoutItsDependencies(t *testing.T) {
	o := newOverlayCLI(t)
	o.realSelection()
	head, err := exec.Command("git", "-C", o.repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	record := py.NewObject("format", int64(1), "commit", strings.TrimSpace(string(head)), "components", []any{"posting"},
		"dependencies", []any{}, "overlay", py.NewObject("path", o.overlay, "machine", "box2"))
	mustWrite(t, filepath.Join(o.home, ".local/state/loomatic/installed.json"), py.MustDumps(record, py.DumpOptions{}))
	synced := o.ok(o.install("--dry-run"))
	for _, part := range []string{"components lazydocker added to the defaults", "Installed opt-in components: also syncing posting",
		"lazydocker syncs no files; its packages are skipped on a configuration-only run"} {
		if !strings.Contains(synced.stdout, part) {
			t.Errorf("stdout lacks %q", part)
		}
	}
	for _, part := range []string{"Overlay selection not installed yet", "dependencies antigen added", "Would install"} {
		if strings.Contains(synced.stdout, part) {
			t.Errorf("stdout has %q", part)
		}
	}
	if !strings.Contains(synced.stderr, "'antigen' is no longer a dependency: it is a documented manual step now") {
		t.Errorf("stderr %s", synced.stderr)
	}
}
