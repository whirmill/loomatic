package app

// test_bootstrap_overlay.py (its engine cases): `install --overlay PATH`: the overlay manifest, its allow-list and
// secret refusals, backups, symlink safety and its [selection] of optional components and retired dependency names.
// The command-line cases are in syncmain/overlay_test.go. Adapted: Python's patch of Path.read_bytes ("a source was
// read") is a source with no permissions (a read before the refusal fails with another error).

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	overlaySecret = "overlay-fixture-secret-value"
	privateKey    = "-----BEGIN OPENSSH PRIVATE KEY-----\n" + overlaySecret + "\n-----END OPENSSH PRIVATE KEY-----\n" // gitleaks:allow (synthetic test value)
	profileText   = "[language]\nuser = \"French\"\n"
	routingText   = "[roles.writer]\nclass = \"write\"\nkind = \"claude\"\neffort = \"high\"\n"
	// A generic direnv helper (paths only) a one-line .envrc calls, and direnv's [global] options.
	direnvrcText   = "use_tool_config() {\n  export EXAMPLE_TOOL_CONFIG_DIR=\"$HOME/.config/example-tool/$1\"\n}\n"
	direnvTOMLText = "[global]\nhide_env_diff = true\n"
	muxConfigText  = "backend = \"herdr\"\n"
	// mise's global config: a default runtime and a setting (docs/bootstrap.md, "Runtime policy").
	miseConfigText = "[tools]\nnode = \"24\"\n\n[settings]\nexperimental = false\n"
)

func tomlObject(t *testing.T, text string) *py.Object {
	t.Helper()
	value, err := py.LoadsTOML(text)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// selectableManifest is defaults, opt-in components (one renamed) and retired dependency names (retired: its TOML).
func selectableManifest(t *testing.T, retired string) *py.Object {
	if retired == "" {
		retired = "old-tool = [\"extra\"]\n"
	}
	return tomlObject(t, "[defaults.components]\ndefault = [\"base\"]\n[components.base]\nkind = \"sync\"\n"+
		"[components.extra]\nkind = \"sync\"\n[components.kit]\nkind = \"sync\"\nrenamed_from = [\"old-kit\"]\n"+
		"[components.other]\nkind = \"sync\"\n[retired.dependencies]\n"+retired)
}

type overlayFixture struct {
	t                   *testing.T
	root, home, overlay string
}

func newOverlayFixture(t *testing.T) *overlayFixture {
	root := tempHome(t)
	f := &overlayFixture{t, root, filepath.Join(root, "home"), filepath.Join(root, "overlay")}
	for _, dir := range []string{f.home, f.overlay} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *overlayFixture) write(relative, text string) string {
	path := filepath.Join(f.overlay, relative)
	writeFile(f.t, path, []byte(text), 0o644)
	return path
}

func (f *overlayFixture) manifest(text string) { f.write(OverlayManifest, "format = 1\n"+text) }

func (f *overlayFixture) standard() {
	f.manifest("[files]\n\"~/.config/loomatic/profile.toml\" = \"profile.toml\"\n" +
		"\"~/.gitconfig.local\" = \"gitconfig.local\"\n\"~/.ssh/config.local\" = \"ssh-config.local\"\n" +
		"[machines.box2.files]\n\"~/.config/loomux/routing.toml\" = \"box2/routing.toml\"\n" +
		"\"~/.gitconfig.local\" = \"box2/gitconfig.local\"\n" +
		"[machines.box3.files]\n\"~/.codex/config.local.toml\" = \"box3/codex.toml\"\n")
	f.write("profile.toml", profileText)
	f.write("gitconfig.local", "[user]\n  name = Example User\n")
	f.write("ssh-config.local", "Host box\n  User me\n")
	f.write("box2/routing.toml", routingText)
	f.write("box2/gitconfig.local", "[user]\n  name = Box Two\n")
	f.write("box3/codex.toml", "model = \"example\"\n")
}

func noEnv(string) (string, bool) { return "", false }

func envOf(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { value, ok := values[name]; return value, ok }
}

func (f *overlayFixture) load(machine string) (*OverlayPlan, error) {
	return LoadOverlay(f.overlay, f.home, machine, noEnv, nil)
}

// refused checks the overlay is refused with pattern, never naming the secret.
func (f *overlayFixture) refused(pattern, machine string) string {
	f.t.Helper()
	_, err := f.load(machine)
	if err == nil || !regexp.MustCompile(pattern).MatchString(err.Error()) {
		f.t.Fatalf("refusal %v, want %q", err, pattern)
	}
	if strings.Contains(err.Error(), overlaySecret) {
		f.t.Errorf("the refusal named the secret: %v", err)
	}
	return err.Error()
}

func (f *overlayFixture) singleRepo() string {
	repo := filepath.Join(f.root, "repo")
	writeFile(f.t, filepath.Join(repo, "source"), []byte("managed\n"), 0o644)
	return repo
}

// app is an installer of repo for the fixture's home with manifestData, its output captured.
func (f *overlayFixture) app(repo string, manifestData *py.Object, dryRun bool) *testApp {
	f.t.Helper()
	var out, errs bytes.Buffer
	a, err := New(repo, f.home, manifestData, dryRun, Deps{Stdout: &out, Stderr: &errs,
		Environ: []string{"HOME=" + f.home, "CLAUDE_CONFIG_DIR=", "PATH=" + gokit.SystemPath()}})
	if err != nil {
		f.t.Fatal(err)
	}
	return &testApp{a, &out, &errs}
}

func (f *overlayFixture) install(a *testApp, components ...string) string {
	f.t.Helper()
	a.out.Reset()
	if err := a.ApplyInstall(components, true); err != nil {
		f.t.Fatalf("%v\n%s", err, a.out)
	}
	return a.out.String()
}

func targetNames(plan *OverlayPlan) []string {
	var out []string
	for _, item := range plan.Files {
		out = append(out, item.TargetName)
	}
	return out
}

func TestCommonFilesAndAMachineSectionThatWinsPerTarget(t *testing.T) {
	f := newOverlayFixture(t)
	f.standard()
	plan, err := f.load("")
	if err != nil {
		t.Fatal(err)
	}
	if got := targetNames(plan); !slices.Equal(got, []string{"~/.config/loomatic/profile.toml", "~/.ssh/config.local", "~/.gitconfig.local"}) {
		t.Errorf("targets %v", got)
	}
	plan, err = f.load("box2")
	if err != nil {
		t.Fatal(err)
	}
	chosen := map[string][2]string{}
	for _, item := range plan.Files {
		relative, _ := filepath.Rel(f.overlay, item.Source)
		chosen[item.TargetName] = [2]string{relative, item.Section}
	}
	for name, want := range map[string][2]string{"~/.gitconfig.local": {"box2/gitconfig.local", "machines.box2.files"},
		"~/.config/loomux/routing.toml":   {"box2/routing.toml", "machines.box2.files"},
		"~/.config/loomatic/profile.toml": {"profile.toml", "files"}} {
		if chosen[name] != want {
			t.Errorf("%s: %v, want %v", name, chosen[name], want)
		}
	}
	if _, ok := chosen["~/.codex/config.local.toml"]; ok {
		t.Error("another machine's file was chosen")
	}
	// A label matching no machine table fails closed instead of installing only the common [files].
	if message := f.refused(`machine label 'box9' matches no \[machines.<label>\] table`, "box9"); !strings.Contains(message, "labels: box2, box3") {
		t.Errorf("message %q", message)
	}
	// Without any machine table a label has nothing to miss: the common [files] apply.
	f.manifest("[files]\n\"~/.gitconfig.local\" = \"gitconfig.local\"\n")
	labelled, err1 := f.load("box9")
	common, err2 := f.load("")
	if err1 != nil || err2 != nil || !slices.Equal(targetNames(labelled), targetNames(common)) {
		t.Errorf("%v %v %v %v", labelled, common, err1, err2)
	}
}

func TestManifestShapeIsChecked(t *testing.T) {
	f := newOverlayFixture(t)
	f.write(OverlayManifest, "[files]\n")
	f.refused("needs format = 1", "")
	f.manifest("[extra]\n")
	f.refused("unknown keys extra", "")
	f.manifest("[machines.box2]\nother = 1\n")
	f.refused(`\[machines.box2\] may hold only a files and a selection table`, "")
	if err := os.Remove(filepath.Join(f.overlay, OverlayManifest)); err != nil {
		t.Fatal(err)
	}
	f.refused("missing or not a regular file", "")
}

// The name the manifest had before the project became Loomatic is not read: no manifest, refused.
func TestAFormerManifestNameIsNoManifest(t *testing.T) {
	f := newOverlayFixture(t)
	f.write("loomry-overlay.toml", "format = 1\n[files]\n\"~/.gitconfig.local\" = \"gitconfig.local\"\n")
	f.write("gitconfig.local", "[user]\n  name = Former\n")
	f.refused("missing or not a regular file", "")
}

func TestTargetsOutsideTheAllowListAreRefused(t *testing.T) {
	f := newOverlayFixture(t)
	f.manifest("[files]\n\"~/.zshrc\" = \"zshrc\"\n")
	f.write("zshrc", "x\n")
	if message := f.refused("refuses ~/.zshrc", ""); !strings.Contains(message, "not a machine-local target Loomatic knows") {
		t.Errorf("message %q", message)
	}
}

func TestSecretTargetsAreRefusedBeforeAnySourceIsRead(t *testing.T) {
	for _, target := range []string{"~/.config/zsh/secrets.zsh", "~/.ssh/id_ed25519", "~/.codex/auth.json", "~/.claude.json",
		"~/.aws/credentials", "~/.azure/msal_token_cache.json", "~/.config/gh/hosts.yml", "~/.pi/agent/sessions/x.jsonl",
		"~/.config/api-token.txt"} {
		t.Run(target, func(t *testing.T) {
			f := newOverlayFixture(t)
			// In another machine's section too: a refused target fails on every machine.
			f.manifest("[machines.box3.files]\n\"" + target + "\" = \"secret\"\n")
			source := f.write("secret", privateKey)
			if err := os.Chmod(source, 0); err != nil { // a read before the refusal fails otherwise
				t.Fatal(err)
			}
			f.refused("secrets never go in an overlay", "")
		})
	}
}

func TestSourcesMustBePlainFilesInsideTheOverlayWithoutSecrets(t *testing.T) {
	f := newOverlayFixture(t)
	outside := filepath.Join(f.root, "outside.toml")
	writeFile(t, outside, []byte(profileText), 0o644)
	if err := os.Symlink(outside, filepath.Join(f.overlay, "linked.toml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.root, filepath.Join(f.overlay, "linkdir")); err != nil {
		t.Fatal(err)
	}
	f.write("key.toml", privateKey)
	f.write("keys/id_ed25519", privateKey)
	for source, reason := range map[string]string{"../outside.toml": "must stay inside the overlay",
		outside: "must stay inside the overlay", "keys/id_ed25519": "secret pattern",
		"missing.toml": "missing or not a regular file", "linked.toml": "goes through a symlink",
		"linkdir/profile.toml": "goes through a symlink", "key.toml": "holds a private key"} {
		f.manifest("[files]\n\"~/.config/loomatic/profile.toml\" = \"" + source + "\"\n")
		f.refused(regexp.QuoteMeta(reason), "")
	}
}

// test_bootstrap_overlay.py::...::test_a_former_mux_target_installs_its_loomux_file_and_never_beside_it (#310).
// #310 after its compatibility release (v0.2.0): an overlay naming a former ~/.config/mux file is refused (fail closed),
// as any target Loomatic does not know.
func TestAFormerMuxTargetIsRefused(t *testing.T) {
	f := newOverlayFixture(t)
	for _, name := range []string{"config", "routing"} {
		f.manifest("[files]\n\"~/.config/mux/" + name + ".toml\" = \"" + name + ".toml\"\n")
		f.write(name+".toml", "backend = \"rex\"\n")
		if message := f.refused("refuses ~/.config/mux/"+name+".toml", ""); !strings.Contains(message,
			"not a machine-local target Loomatic knows") {
			t.Fatalf("%s: %s", name, message)
		}
	}
}

func TestContentItsReaderRejectsIsRefused(t *testing.T) {
	f := newOverlayFixture(t)
	for _, item := range []struct{ target, source, text, reason string }{
		{"~/.config/loomatic/profile.toml", "profile.toml", "[language]\nnope = \"x\"\n", "unknown key language.nope"},
		{"~/.config/loomux/routing.toml", "routing.toml", "[roles\n", "not valid TOML"},
		{"~/.config/direnv/direnv.toml", "direnv.toml", "[global\n", "not valid TOML"},
		{"~/.config/mise/config.toml", "mise-config.toml", "[tools\n", "not valid TOML"},
	} {
		f.manifest("[files]\n\"" + item.target + "\" = \"" + item.source + "\"\n")
		f.write(item.source, item.text)
		f.refused(regexp.QuoteMeta(item.reason), "")
	}
	// This machine's backend choice: valid TOML is not enough, `backend` must name rex or herdr.
	f.manifest("[files]\n\"~/.config/loomux/config.toml\" = \"mux-config.toml\"\n")
	for _, text := range []string{"backend = \n", "backend = \"tmux\"\n", "other = 1\n", "backend = 1\n"} {
		f.write("mux-config.toml", text)
		reason := `needs backend = "rex" or "herdr"`
		if text == "backend = \n" {
			reason = "not valid TOML"
		}
		f.refused(regexp.QuoteMeta(reason), "")
	}
	for _, backend := range []string{"rex", "herdr"} {
		f.write("mux-config.toml", "# this machine\nbackend = \""+backend+"\"\n")
		plan, err := f.load("")
		if err != nil || plan.Files[0].Target != filepath.Join(f.home, ".config/loomux/config.toml") {
			t.Errorf("%s: %v %v", backend, plan, err)
		}
	}
	// Its [placement] table (#407): the parser lane start uses, so the overlay never installs a table lane refuses.
	placed := "backend = \"rex\"\n[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = 1\n"
	for text, reason := range map[string]string{
		placed + "arch = \"x86_64\"\n":                                `placement.machines.local.arch: "x86_64" is not one of amd64, arm64`,
		placed + "[placement.machines.box2]\nweight = 0\n":            "placement.machines.box2.weight: 0 is not a positive number",
		strings.Replace(placed, "balanced", "overflow", 1):            `placement.policy: "overflow" is not one of off, balanced`,
		placed + "[placement.brake]\nswap = 1\n":                      "placement.brake.swap: unknown key",
		"backend = \"rex\"\n[placement]\npolicy = \"balanced\"\n":     "placement.machines.local: missing",
		placed + "[placement.machines.Local]\nweight = 1\n":           `spelled "local"`,
		"backend = \"herdr\"\n[placement]\npolicy = \"off\"\nx = 1\n": "placement.x: unknown key",
	} {
		f.write("mux-config.toml", text)
		f.refused(regexp.QuoteMeta(reason), "")
	}
	f.write("mux-config.toml", placed+"arch = \"arm64\"\n[placement.machines.box2]\nweight = 2\narch = \"amd64\"\n")
	if plan, err := f.load(""); err != nil || len(plan.Files) != 1 {
		t.Errorf("a valid placement table is refused: %v %v", plan, err)
	}
}

func TestXdgConfigHomeMovesTheXdgTargetsInsideTheHomeOnly(t *testing.T) {
	f := newOverlayFixture(t)
	for name, item := range map[string][3]string{
		"~/.config/loomux/routing.toml": {"routing.toml", routingText, "loomux/routing.toml"},
		"~/.config/loomux/config.toml":  {"mux-config.toml", muxConfigText, "loomux/config.toml"},
		"~/.config/direnv/direnvrc":     {"direnvrc", direnvrcText, "direnv/direnvrc"},
		"~/.config/direnv/direnv.toml":  {"direnv.toml", direnvTOMLText, "direnv/direnv.toml"},
		"~/.config/mise/config.toml":    {"mise-config.toml", miseConfigText, "mise/config.toml"},
	} {
		f.manifest("[files]\n\"" + name + "\" = \"" + item[0] + "\"\n")
		f.write(item[0], item[1])
		if plan, err := f.load(""); err != nil || plan.Files[0].Target != filepath.Join(f.home, name[2:]) {
			t.Errorf("%s: %v %v", name, plan, err)
		}
		plan, err := LoadOverlay(f.overlay, f.home, "", envOf(map[string]string{"XDG_CONFIG_HOME": filepath.Join(f.home, "xdg")}), nil)
		if err != nil || plan.Files[0].Target != filepath.Join(f.home, "xdg", item[2]) {
			t.Errorf("%s under XDG: %v %v", name, plan, err)
		}
		_, err = LoadOverlay(f.overlay, f.home, "", envOf(map[string]string{"XDG_CONFIG_HOME": filepath.Join(f.root, "elsewhere")}), nil)
		if err == nil || !strings.Contains(err.Error(), "outside --home") {
			t.Errorf("%s outside: %v", name, err)
		}
	}
}

func TestDirenvFilesAreInstalledWithTheirMode(t *testing.T) {
	f := newOverlayFixture(t)
	f.manifest("[files]\n\"~/.config/direnv/direnvrc\" = \"direnv/direnvrc\"\n\"~/.config/direnv/direnv.toml\" = \"direnv/direnv.toml\"\n")
	f.write("direnv/direnvrc", direnvrcText)
	f.write("direnv/direnv.toml", direnvTOMLText)
	a := f.app(f.singleRepo(), singleManifest(), false)
	if _, err := a.SetOverlay(f.overlay, ""); err != nil {
		t.Fatal(err)
	}
	f.install(a)
	for name, text := range map[string]string{"direnvrc": direnvrcText, "direnv.toml": direnvTOMLText} {
		installed := filepath.Join(f.home, ".config/direnv", name)
		info, err := os.Stat(installed)
		if err != nil || string(readFile(t, installed)) != text || info.Mode().Perm() != 0o644 {
			t.Errorf("%s: %v %v", name, info, err)
		}
	}
}

func walkNamed(t *testing.T, root, name string) []string {
	t.Helper()
	var found []string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && filepath.Base(path) == name {
			found = append(found, path)
		}
		return nil
	})
	return found
}

func TestInstallBacksUpChangesKeepsIdenticalFilesAndNeverFollowsLinks(t *testing.T) {
	f := newOverlayFixture(t)
	f.standard()
	writeFile(t, filepath.Join(f.home, ".config/loomatic/profile.toml"), []byte("# old profile\n"), 0o644)
	gitconfig := filepath.Join(f.home, ".gitconfig.local")
	writeFile(t, gitconfig, []byte("[user]\n  name = Box Two\n"), 0o600)
	if err := os.Chmod(gitconfig, 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(gitconfig)
	victim := filepath.Join(f.root, "victim")
	writeFile(t, victim, []byte("not mine\n"), 0o644)
	if err := os.MkdirAll(filepath.Join(f.home, ".config/loomux"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(f.home, ".config/loomux/routing.toml")); err != nil {
		t.Fatal(err)
	}
	a := f.app(f.singleRepo(), singleManifest(), false)
	if _, err := a.SetOverlay(f.overlay, "box2"); err != nil {
		t.Fatal(err)
	}
	output := f.install(a, "single")
	if string(readFile(t, filepath.Join(f.home, ".config/loomatic/profile.toml"))) != profileText {
		t.Error("the profile was not installed")
	}
	backups := filepath.Join(f.home, ".local/state/loomatic/backups")
	var kept []string
	for _, path := range walkNamed(t, backups, "profile.toml") {
		kept = append(kept, string(readFile(t, path)))
	}
	if !slices.Equal(kept, []string{"# old profile\n"}) {
		t.Errorf("backups %q", kept)
	}
	after, _ := os.Stat(gitconfig)
	beforeSys, afterSys := before.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
	if beforeSys.Ino != afterSys.Ino || !before.ModTime().Equal(after.ModTime()) {
		t.Error("an identical file was rewritten")
	}
	if !strings.Contains(output, "unchanged (machines.box2.files)") {
		t.Errorf("output %s", output)
	}
	routing := filepath.Join(f.home, ".config/loomux/routing.toml")
	if info, _ := os.Lstat(routing); info.Mode()&os.ModeSymlink != 0 || string(readFile(t, routing)) != routingText {
		t.Error("the routing link was followed or not replaced")
	}
	if string(readFile(t, victim)) != "not mine\n" {
		t.Error("the link's target was written")
	}
	if !slices.ContainsFunc(walkNamed(t, backups, "routing.toml"), func(path string) bool {
		info, err := os.Lstat(path)
		return err == nil && info.Mode()&os.ModeSymlink != 0
	}) {
		t.Error("the link was not backed up as a link")
	}
	if info, _ := os.Stat(filepath.Join(f.home, ".ssh")); info.Mode().Perm() != 0o700 {
		t.Errorf("~/.ssh %o", info.Mode().Perm())
	}
	if info, _ := os.Stat(filepath.Join(f.home, ".ssh/config.local")); info.Mode().Perm() != 0o600 {
		t.Errorf("~/.ssh/config.local %o", info.Mode().Perm())
	}
	if string(readFile(t, filepath.Join(f.home, ".managed"))) != "managed\n" {
		t.Error("the component was not synced")
	}
}

func TestExistingStricterModeIsKept(t *testing.T) {
	f := newOverlayFixture(t)
	f.manifest("[files]\n\"~/.gitconfig.local\" = \"gitconfig.local\"\n")
	f.write("gitconfig.local", "[user]\n  name = New\n")
	target := filepath.Join(f.home, ".gitconfig.local")
	writeFile(t, target, []byte("[user]\n  name = Old\n"), 0o600)
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	a := f.app(f.singleRepo(), singleManifest(), false)
	if _, err := a.SetOverlay(f.overlay, ""); err != nil {
		t.Fatal(err)
	}
	f.install(a)
	info, _ := os.Stat(target)
	if info.Mode().Perm() != 0o600 || string(readFile(t, target)) != "[user]\n  name = New\n" {
		t.Errorf("mode %o", info.Mode().Perm())
	}
}

func TestDryRunShowsThePlanAndWritesNothing(t *testing.T) {
	f := newOverlayFixture(t)
	f.standard()
	a := f.app(f.singleRepo(), singleManifest(), true)
	if _, err := a.SetOverlay(f.overlay, "box2"); err != nil {
		t.Fatal(err)
	}
	output := f.install(a)
	if !strings.Contains(output, "Installing overlay file "+filepath.Join(f.home, ".config/loomux/routing.toml")) {
		t.Errorf("output %s", output)
	}
	if entries, _ := os.ReadDir(f.home); len(entries) != 0 {
		t.Errorf("the dry run wrote %v", entries)
	}
}

func TestAChangedProfileOrCodexOverlaySyncsTheInstalledComponentsRenderingFromIt(t *testing.T) {
	f := newOverlayFixture(t)
	f.standard()
	repo := fixtureRepo(t)
	a := f.app(repo, loadManifest(t, repo), false)
	if _, err := a.SetOverlay(f.overlay, "box3"); err != nil {
		t.Fatal(err)
	}
	if got := a.OverlayDependents(nil); len(got) != 0 { // no harness installed here
		t.Errorf("dependents %v", got)
	}
	for _, relative := range []string{".claude/CLAUDE.md", ".pi/agent/AGENTS.md", ".codex/config.toml"} {
		writeFile(t, filepath.Join(f.home, relative), []byte("x\n"), 0o644)
	}
	if got := a.OverlayDependents([]string{"pi"}); !slices.Equal(got, []string{"claude", "codex"}) {
		t.Errorf("dependents %v", got)
	}
	writeFile(t, filepath.Join(f.home, ".config/loomatic/profile.toml"), []byte(profileText), 0o644)
	writeFile(t, filepath.Join(f.home, ".codex/config.local.toml"), []byte("model = \"example\"\n"), 0o644)
	if got := a.OverlayDependents(nil); len(got) != 0 { // nothing it renders from changes
		t.Errorf("dependents %v", got)
	}
}

// The selection: [selection] and [machines.<label>.selection], optional components and retired dependency names an
// overlay adds to the platform defaults.

func (f *overlayFixture) selection(extra string) {
	f.manifest("[selection]\ncomponents = [\"extra\", \"old-kit\"]\n[machines.box2.selection]\ncomponents = [\"other\", \"extra\"]\n" +
		"[machines.box3.files]\n\"~/.gitconfig.local\" = \"gitconfig.local\"\n" + extra)
	f.write("gitconfig.local", "[user]\n  name = Example User\n")
}

func (f *overlayFixture) loadSelection(machine string, manifestData *py.Object) (OverlaySelection, error) {
	plan, err := LoadOverlay(f.overlay, f.home, machine, noEnv, CatalogOf(manifestData))
	if err != nil {
		return OverlaySelection{}, err
	}
	return plan.Selection, nil
}

func (f *overlayFixture) mustSelection(machine string, manifestData *py.Object) OverlaySelection {
	f.t.Helper()
	selection, err := f.loadSelection(machine, manifestData)
	if err != nil {
		f.t.Fatal(err)
	}
	return selection
}

func TestTheCommonSelectionAndAMachineOneAddUpWithFormerNamesResolved(t *testing.T) {
	f := newOverlayFixture(t)
	selectable := selectableManifest(t, "")
	f.selection("")
	common := f.mustSelection("", selectable)
	if !slices.Equal(common.Components, []string{"extra", "kit"}) || !slices.Equal(common.Sections, []string{"selection"}) {
		t.Errorf("common %+v", common) // old-kit is kit's former name (renamed_from)
	}
	box2 := f.mustSelection("box2", selectable)
	if !slices.Equal(box2.Components, []string{"extra", "kit", "other"}) ||
		!slices.Equal(box2.Sections, []string{"selection", "machines.box2.selection"}) {
		t.Errorf("box2 %+v", box2)
	}
	if got := f.mustSelection("box3", selectable).Components; !slices.Equal(got, []string{"extra", "kit"}) {
		t.Errorf("box3 %v", got) // a files-only label: the common one
	}
	// Without a catalog only the shape is checked and the names are kept as written.
	if plan, err := f.load(""); err != nil || !slices.Equal(plan.Selection.Components, []string{"extra", "old-kit"}) {
		t.Errorf("no catalog: %v %v", plan, err)
	}
	f.manifest("[files]\n")
	if f.mustSelection("", selectable).Any() {
		t.Error("an empty overlay selected something")
	}
}

func expectRefusal(t *testing.T, err error, pattern string) {
	t.Helper()
	if err == nil || !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Errorf("refusal %v, want %q", err, pattern)
	}
}

func TestUnknownNamesFailClosedOnEveryMachineWithTheValidOnes(t *testing.T) {
	f := newOverlayFixture(t)
	selectable := selectableManifest(t, "")
	for _, item := range []struct{ text, section, machine, unknown, valid string }{
		{"[selection]\ncomponents = [\"extra\", \"nope\"]\n", "selection", "box2", "unknown 'nope'", "valid: base, extra, kit, old-kit, other"},
		// dependencies: the retired names only (#239)
		{"[machines.box9.selection]\ndependencies = [\"missing-tool\"]\n", "machines.box9.selection", "", "unknown 'missing-tool'", "valid: old-tool"},
	} {
		f.manifest(item.text)
		_, err := f.loadSelection(item.machine, selectable)
		if err == nil || !strings.Contains(err.Error(), "["+item.section+"]") || !strings.Contains(err.Error(), item.unknown) ||
			!strings.Contains(err.Error(), item.valid) {
			t.Errorf("%s: %v", item.section, err)
		}
	}
	// Selectors are not names.
	for _, token := range []string{"all", "default", "none"} {
		f.manifest("[selection]\ncomponents = [\"" + token + "\"]\n")
		_, err := f.loadSelection("", selectable)
		expectRefusal(t, err, "unknown '"+token+"'")
	}
}

func nonEmptyLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// [retired.dependencies]: a former dependency name -> the components carrying it now (empty: a manual step).
func TestRetiredDependencyNamesSelectTheComponentsCarryingThemWithADeprecationLine(t *testing.T) {
	f := newOverlayFixture(t)
	manifestData := selectableManifest(t, "old-tool = [\"extra\"]\nold-pair = [\"kit\", \"other\"]\nmanual-tool = []\n")
	f.manifest("[selection]\ndependencies = [\"old-tool\", \"manual-tool\"]\n[machines.box2.selection]\ndependencies = [\"old-pair\"]\n")
	common, err := f.loadSelection("", manifestData)
	if err != nil {
		t.Fatalf("a retired dependency name was refused: %v", err)
	}
	// Its carriers are kept apart from the components the overlay lists (a command-line list leaves them out).
	deprecations := common.Deprecations()
	if len(common.Components) != 0 || !slices.Equal(common.RetiredComponents, []string{"extra"}) || len(deprecations) != 2 {
		t.Fatalf("common %+v %q", common, deprecations)
	}
	for _, part := range []string{"overlay: [selection] dependencies: 'old-tool' is no longer a dependency: the package " +
		"lists install it with the component extra", "name extra in [selection] components and drop 'old-tool'"} {
		if !strings.Contains(deprecations[0], part) {
			t.Errorf("%q lacks %q", deprecations[0], part)
		}
	}
	if !strings.Contains(deprecations[1], "'manual-tool' is no longer a dependency: it is a documented manual step now") {
		t.Errorf("%q", deprecations[1])
	}
	box2 := f.mustSelection("box2", manifestData)
	if !slices.Equal(box2.RetiredComponents, []string{"extra", "kit", "other"}) ||
		!strings.Contains(box2.Deprecations()[len(box2.Deprecations())-1], "[machines.box2.selection] dependencies: 'old-pair'") {
		t.Errorf("box2 %+v", box2)
	}
	// Logged once each, on stderr, when an install adds the overlay's selection.
	a := f.app(f.root, manifestData, true)
	if _, err := a.SetOverlay(f.overlay, ""); err != nil {
		t.Fatal(err)
	}
	if a.err.String() != "" {
		t.Errorf("stderr before the selection: %s", a.err)
	}
	a.AddOverlaySelection([]string{"base"}, false, false)
	lines := nonEmptyLines(a.err.String())
	if len(lines) != 2 {
		t.Fatalf("stderr %q", lines)
	}
	for _, line := range lines {
		if parts := strings.SplitN(line, ": ", 3); parts[0] != "[bootstrap] Deprecated" || parts[1] != "overlay" {
			t.Errorf("line %q", line)
		}
	}
	// A retired name listed twice is one retired name: one line, its carriers once.
	f.manifest("[selection]\ndependencies = [\"old-pair\", \"old-pair\"]\n")
	if twice := f.mustSelection("", manifestData); len(twice.Deprecations()) != 1 || !slices.Equal(twice.RetiredComponents, []string{"kit", "other"}) {
		t.Errorf("twice %+v", twice)
	}
	// A retired name only for dependencies, and any other unknown name still fails closed.
	for text, pattern := range map[string]string{"[selection]\ncomponents = [\"old-tool\"]\n": "components: unknown 'old-tool'",
		"[selection]\ndependencies = [\"old-tool\", \"nope\"]\n": "dependencies: unknown 'nope'"} {
		f.manifest(text)
		_, err := f.loadSelection("", manifestData)
		expectRefusal(t, err, pattern)
	}
}

// --dependencies names only retired dependency names now (#239): each selects its carriers with one deprecation line;
// a name given twice is one retired name; none selects nothing; any other name, the former selectors all and default
// included, fails closed with the error an unknown dependency always raised.
func TestDependenciesOnTheCommandLineAcceptOnlyRetiredNames(t *testing.T) {
	f := newOverlayFixture(t)
	manifestData := selectableManifest(t, "old-tool = [\"extra\"]\nold-pair = [\"kit\", \"other\"]\n")
	text := func(value string) *string { return &value }
	for _, item := range []struct {
		raw      *string
		carriers []string
		lines    int
	}{
		{text("old-tool"), []string{"extra"}, 1}, {text("old-tool,old-tool"), []string{"extra"}, 1},
		{text("old-tool old-pair"), []string{"extra", "kit", "other"}, 2}, {text("old-tool,none"), nil, 0},
		{text("none"), nil, 0}, {text(""), nil, 0}, {nil, nil, 0},
	} {
		a := f.app(f.root, manifestData, true)
		if err := a.ResolveDependencies(item.raw, ""); err != nil {
			t.Fatal(err)
		}
		lines := nonEmptyLines(a.err.String())
		if !slices.Equal(a.RetiredDependencyComponents, item.carriers) || len(lines) != item.lines ||
			(item.lines > 0 && !strings.Contains(a.err.String(), "--dependencies: 'old-tool' is no longer a dependency")) {
			t.Errorf("%v: %v %q", item.raw, a.RetiredDependencyComponents, lines)
		}
	}
	for _, raw := range []string{"tool", "old-tool,tool", "all", "default"} {
		parts := strings.Split(raw, ",")
		err := f.app(f.root, manifestData, true).ResolveDependencies(&raw, "")
		var refused *bootstrapError
		if !asError(err, &refused) || err.Error() != "Unknown selection item: "+parts[len(parts)-1] {
			t.Errorf("%s: %v", raw, err)
		}
	}
	// A name Loomatic removed says so, as before.
	removed := "tmux"
	expectRefusal(t, f.app(f.root, manifestData, true).ResolveDependencies(&removed, ""), "'tmux' was removed from Loomatic")
}

// A home whose record lists every former dependency a component adopts has the component.
func TestAComponentAdoptsTheFormerDependenciesMappedToIt(t *testing.T) {
	f := newOverlayFixture(t)
	adopting := "[defaults.components]\ndefault = [\"base\"]\n[components.base]\nkind = \"sync\"\n" +
		"[components.extra]\nkind = \"dependencies\"\nadopts_dependencies = [\"old-tool\"]\n" +
		"[components.kit]\nkind = \"sync\"\nrenamed_from = [\"old-kit\"]\n[components.other]\nkind = \"sync\"\n"
	manifestData := tomlObject(t, adopting+"[retired.dependencies]\nold-tool = [\"extra\"]\n")
	for _, issue := range manifest.Validate(manifestData) {
		if strings.Contains(issue, "adopts_dependencies") {
			t.Errorf("issue %s", issue)
		}
	}
	unmapped := tomlObject(t, adopting+"[retired.dependencies]\nold-tool = [\"kit\"]\n")
	if !slices.ContainsFunc(manifest.Validate(unmapped), func(issue string) bool { return strings.Contains(issue, "extra.adopts_dependencies") }) {
		t.Error("an unmapped adopted dependency was accepted")
	}
	writeFile(t, filepath.Join(f.home, ".local/state/loomatic/installed.json"),
		[]byte(`{"format": 1, "components": ["base"], "dependencies": ["git", "old-tool"]}`), 0o644)
	got, err := f.app(f.root, manifestData, true).InstalledOptInComponents(nil)
	if err != nil || !slices.Equal(got, []string{"extra"}) {
		t.Errorf("opt-in %v %v", got, err)
	}
}

func TestTheSelectionShapeIsChecked(t *testing.T) {
	f := newOverlayFixture(t)
	selectable := selectableManifest(t, "")
	for text, pattern := range map[string]string{
		"[selection]\ncomponents = [\"extra\"]\nfiles = [\"x\"]\n": `\[selection\]: unknown keys files`,
		"[selection]\ncomponents = \"extra\"\n":                    `components must be a list of component names`,
		"[selection]\ndependencies = [1]\n":                        `dependencies must be a list of retired dependency names`,
		"[selection]\ncomponents = [\"\"]\n":                       `components must be a list`,
		"selection = [\"extra\"]\n":                                `\[selection\] must be a table`,
		"[machines.box2.selection]\npath = \"~/.ssh\"\n":           `\[machines.box2.selection\]: unknown keys path`,
		"[machines.box2]\nselection = 1\n":                         `\[machines.box2.selection\] must be a table`,
	} {
		f.manifest(text)
		_, err := f.loadSelection("", selectable)
		expectRefusal(t, err, pattern)
	}
}

func TestAnUnmatchedLabelIsRefusedWhenTheMachineTablesHoldOnlySelections(t *testing.T) {
	f := newOverlayFixture(t)
	selectable := selectableManifest(t, "")
	f.manifest("[selection]\ncomponents = [\"extra\"]\n[machines.box2.selection]\ncomponents = [\"other\"]\n")
	_, err := f.loadSelection("box9", selectable)
	expectRefusal(t, err, `machine label 'box9' matches no \[machines.<label>\] table \(labels: box2\).*\[machines.box9.selection\]`)
	f.manifest("[selection]\ncomponents = [\"extra\"]\n") // no machine table: the common selection applies
	if got := f.mustSelection("box9", selectable).Components; !slices.Equal(got, []string{"extra"}) {
		t.Errorf("components %v", got)
	}
}

func TestTheSelectionAddsToTheDefaultsUnlessTheCommandLineGivesTheList(t *testing.T) {
	f := newOverlayFixture(t)
	f.selection("")
	a := f.app(f.root, selectableManifest(t, ""), true)
	if _, err := a.SetOverlay(f.overlay, "box2"); err != nil {
		t.Fatal(err)
	}
	defaults, err := a.ResolveComponents(nil)
	if err != nil {
		t.Fatal(err)
	}
	a.out.Reset()
	if got := a.AddOverlaySelection(defaults, false, false); !slices.Equal(got, []string{"base", "extra", "kit", "other"}) {
		t.Errorf("components %v", got) // the defaults stay, first
	}
	if !strings.Contains(a.out.String(), "[selection] and [machines.box2.selection]: components extra, kit, other added") {
		t.Errorf("output %s", a.out)
	}
	a.out.Reset()
	if got := a.AddOverlaySelection([]string{"base"}, true, true); !slices.Equal(got, []string{"base"}) ||
		!strings.Contains(a.out.String(), "components not added, --components") {
		t.Errorf("given %v: %s", got, a.out)
	}
	a.Overlay = nil
	if got := a.AddOverlaySelection([]string{"base"}, false, false); !slices.Equal(got, []string{"base"}) {
		t.Errorf("no overlay %v", got)
	}
}

// The carriers of a retired name come from the overlay's dependencies list: like the rest of the overlay's selection,
// --components or --dependencies (the command line) wins, and the deprecation line says so.
func TestACommandLineListLeavesOutTheComponentsOfTheOverlaysRetiredDependencyNames(t *testing.T) {
	f := newOverlayFixture(t)
	manifestData := selectableManifest(t, "old-tool = [\"extra\"]\npair = [\"other\"]\nmanual-tool = []\n")
	f.manifest("[selection]\ndependencies = [\"old-tool\", \"pair\", \"manual-tool\"]\n")
	for _, item := range []struct {
		components, dependencies bool
		flag                     string
	}{{false, true, "--dependencies (or LOOMATIC_DEPENDENCIES)"}, {true, false, "--components (or LOOMATIC_PACKAGES)"},
		{true, true, "--components (or LOOMATIC_PACKAGES)"}, {false, false, ""}} {
		a := f.app(f.root, manifestData, true)
		if _, err := a.SetOverlay(f.overlay, ""); err != nil {
			t.Fatal(err)
		}
		components := a.AddOverlaySelection([]string{"base"}, item.components, item.dependencies)
		lines := nonEmptyLines(a.err.String())
		output := a.out.String()
		if len(lines) != 3 || !strings.Contains(lines[2], "'manual-tool' is no longer a dependency: it is a documented manual step") {
			t.Fatalf("%+v: stderr %q", item, lines)
		}
		if item.flag == "" {
			if !slices.Equal(components, []string{"base", "extra", "other"}) ||
				!strings.Contains(output, "components extra, other added to the defaults") ||
				!strings.Contains(lines[0], "'old-tool' is no longer a dependency: the package lists install it with the component extra") ||
				!strings.Contains(lines[0], "selected instead") || !strings.Contains(lines[1], "selected instead") {
				t.Errorf("no flag: %v %s %q", components, output, lines)
			}
			continue
		}
		if !slices.Equal(components, []string{"base"}) ||
			!strings.Contains(output, "components extra, other for its retired dependency names not added, "+item.flag+" chooses") {
			t.Errorf("%s: %v %s", item.flag, components, output)
		}
		for _, line := range lines[:2] {
			if strings.Contains(line, "selected instead") || !strings.Contains(line, "; "+item.flag+" chooses this run's ") ||
				!strings.Contains(line, "so this run adds none of them for it") {
				t.Errorf("%s: %q", item.flag, line)
			}
		}
		if !strings.Contains(lines[0], "name extra in [selection] components and drop 'old-tool'") ||
			!strings.Contains(lines[1], "name other in [selection] components and drop 'pair'") {
			t.Errorf("%s: %q", item.flag, lines)
		}
	}
}

// [machines.box2.selection] names only a retired name that is now a manual step (no carrier): it selects nothing, so
// the log names [selection] alone; its deprecation line still says what became of the name.
func TestASectionOfManualStepRetiredNamesOnlyIsNotNamedAsContributing(t *testing.T) {
	f := newOverlayFixture(t)
	f.manifest("[selection]\ncomponents = [\"extra\"]\n[machines.box2.selection]\ndependencies = [\"manual-tool\"]\n")
	a := f.app(f.root, selectableManifest(t, "manual-tool = []\n"), true)
	if _, err := a.SetOverlay(f.overlay, "box2"); err != nil {
		t.Fatal(err)
	}
	components := a.AddOverlaySelection([]string{"base"}, false, false)
	output := a.out.String()
	if !slices.Equal(components, []string{"base", "extra"}) ||
		!strings.Contains(output, "Overlay selection [selection]: components extra added to the defaults") ||
		strings.Contains(output, "[machines.box2.selection]:") ||
		!strings.Contains(a.err.String(), "'manual-tool' is no longer a dependency: it is a documented manual step") {
		t.Errorf("%v %s %s", components, output, a.err)
	}
}

// One [selection] with components and a retired dependency name: both add to the defaults (the listed components
// first); --components leaves out both (each with its own line), --dependencies only the carrier.
func TestAnOverlaysComponentsAndRetiredDependencyNamesAddUpUnlessTheCommandLineChooses(t *testing.T) {
	f := newOverlayFixture(t)
	manifestData := selectableManifest(t, "old-tool = [\"extra\"]\n")
	f.manifest("[selection]\ncomponents = [\"kit\"]\ndependencies = [\"old-tool\"]\n")
	for _, item := range []struct {
		components, dependencies bool
		expected                 []string
	}{{false, false, []string{"base", "kit", "extra"}}, {true, false, []string{"base"}}, {false, true, []string{"base", "kit"}}} {
		a := f.app(f.root, manifestData, true)
		if _, err := a.SetOverlay(f.overlay, ""); err != nil {
			t.Fatal(err)
		}
		components := a.AddOverlaySelection([]string{"base"}, item.components, item.dependencies)
		log := a.out.String()
		if !slices.Equal(components, item.expected) || len(nonEmptyLines(a.err.String())) != 1 {
			t.Errorf("%+v: %v %s", item, components, a.err)
		}
		var want []string
		switch {
		case !item.components && !item.dependencies:
			want = []string{"Overlay selection [selection]: components kit, extra added to the defaults"}
			if !strings.Contains(a.err.String(), "selected instead") {
				t.Errorf("stderr %s", a.err)
			}
		case item.components:
			want = []string{"Overlay selection [selection]: components not added, --components",
				"Overlay selection [selection]: components extra for its retired dependency names not added, --components " +
					"(or LOOMATIC_PACKAGES) chooses the components"}
			if strings.Contains(log, "added to the defaults") {
				t.Errorf("log %s", log)
			}
		default:
			want = []string{"Overlay selection [selection]: components extra for its retired dependency names not added, " +
				"--dependencies (or LOOMATIC_DEPENDENCIES) chooses the dependencies",
				"Overlay selection [selection]: components kit added to the defaults"}
		}
		for _, part := range want {
			if !strings.Contains(log, part) {
				t.Errorf("%+v: log lacks %q:\n%s", item, part, log)
			}
		}
	}
}
