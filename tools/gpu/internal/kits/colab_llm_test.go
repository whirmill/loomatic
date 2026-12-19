package kits

// The port of tools/gpu/tests/test_colab_llm.py: hermetic Colab integration checks; no network, real credentials or
// paid resources. The component installs through the Go planner (componentHome.install, as the installer drives it);
// what only the installer's engine does (its install record and markers, still Python until stage 7) runs through
// installerDriver.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/gpu/internal/colab"
	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/install"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
)

var colabKit = gputest.Path("tools/gpu/providers/colab")

// colabCase is the Python suite's ColabTests fixture: a temporary home and the environment the component and the
// launcher read.
type colabCase struct {
	*componentHome
	root, agent, shim string
}

func newColab(t *testing.T) *colabCase {
	t.Helper()
	before := pycacheSnapshot(t)
	t.Cleanup(func() { checkNoBytecode(t, before) })
	root := gputest.Root(t)
	home := mkdir(t, filepath.Join(root, "home with spaces"))
	h := &componentHome{t, home, map[string]string{"HOME": home, "PATH": systemPath(), "PI_CODING_AGENT_DIR": "",
		"COLAB_LLM_PORT": "18000", "COLAB_LLM_SESSION": "llm", "COLAB_BIN": ""}}
	return &colabCase{h, root, filepath.Join(home, ".pi/agent"), shimDir(t, root)}
}

// environ is the process environment a launcher gets: the case's, PATH with the python3 shim first, then extra.
func (c *colabCase) environ(extra ...string) []string {
	var out []string
	for key, value := range c.componentHome.environ {
		if key != "PATH" {
			out = append(out, key+"="+value)
		}
	}
	return withEnv(append(out, "PATH="+c.shim+":"+systemPath()), extra...)
}

// snapshot maps each file under the home to its content.
func (c *colabCase) snapshot() map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(c.home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			relative, _ := filepath.Rel(c.home, path)
			out[relative] = gputest.Read(c.t, path)
		}
		return nil
	})
	return out
}

func (c *colabCase) seed(name, value string) string {
	path := filepath.Join(c.agent, name)
	gputest.Write(c.t, path, value)
	return path
}

func (c *colabCase) fake(name, body string) string {
	path := filepath.Join(c.home, ".local/bin", name)
	gputest.Executable(c.t, path, "#!/usr/bin/env bash\n"+body+"\n")
	return path
}

func (c *colabCase) runCLI(extra []string, args ...string) gputest.Result {
	c.t.Helper()
	return gputest.Run(c.t, c.environ(extra...), "", "", 10*time.Second,
		append([]string{filepath.Join(c.home, ".local/bin/colab-llm")}, args...)...)
}

func (c *colabCase) cli(args ...string) gputest.Result { c.t.Helper(); return c.runCLI(nil, args...) }

func (c *colabCase) unchanged(before map[string]string) {
	c.t.Helper()
	if after := c.snapshot(); !reflect.DeepEqual(before, after) {
		c.t.Errorf("the home changed")
	}
}

func TestColabDefaultSSHSocketFitsMacOSTemporaryListener(t *testing.T) {
	var template string
	for _, line := range py.SplitLines(gputest.Read(t, filepath.Join(colabKit, "ssh_config"))) {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "ControlPath" {
			template = strings.Trim(fields[1], `"'`)
		}
	}
	path := strings.NewReplacer("%d", "/Users/example", "%n", "llm", "%C", strings.Repeat("a", 40)).Replace(template)
	// OpenSSH appends a dot + 16 random bytes while creating its master socket.
	if len(path)+17+1 >= 104 {
		t.Errorf("socket path %q too long", path)
	}
	contains(t, path, "/colab-llm/ssh/cm-")
}

func TestColabOptInOnly(t *testing.T) {
	manifest := readManifest(t)
	for _, platform := range []string{"darwin", "linux", "default"} {
		for _, name := range manifest.Defaults.Components[platform] {
			if name == "colab-llm" {
				t.Errorf("colab-llm is a %s default", platform)
			}
		}
	}
}

// formerInstall is a home as the kit left it under its former name: installed, then every directory at its
// colab-qwen name, the launcher pointing there (and its receipt saying so), a private key and the former marker.
func (c *colabCase) formerInstall() (key, launcher string) {
	t := c.t
	c.install(false, "colab-llm")
	share := filepath.Join(c.home, ".local/share/colab-llm")
	state := filepath.Join(c.home, ".local/state/colab-llm")
	config := filepath.Join(c.home, ".config/colab-llm")
	keyPath := filepath.Join(state, "ssh/id_ed25519")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(state, 0o700)
	gputest.Write(t, keyPath, "not-a-key-test-fixture")
	_ = os.Chmod(keyPath, 0o600)
	launcher = filepath.Join(c.home, ".local/bin/colab-llm")
	old := strings.ReplaceAll(gputest.Read(t, launcher), "/.local/share/colab-llm/", "/.local/share/colab-qwen/")
	gputest.Write(t, launcher, old)
	_ = os.Chmod(launcher, 0o755)
	receiptPath := filepath.Join(share, ".loomatic-managed.json")
	receipt := gputest.LoadFile(t, receiptPath)
	sum := sha256.Sum256([]byte(old))
	at(receipt, "files").Set("launcher", hex.EncodeToString(sum[:]))
	gputest.JSON(t, receiptPath, receipt)
	for _, path := range []string{share, state, config} {
		if err := os.Rename(path, filepath.Join(filepath.Dir(path), "colab-qwen")); err != nil {
			t.Fatal(err)
		}
	}
	loomatic := filepath.Join(c.home, ".local/state/loomatic")
	_ = os.Remove(filepath.Join(loomatic, "colab-llm.installed")) // the installer's marker (the Go planner writes none)
	gputest.Write(t, filepath.Join(loomatic, "colab-qwen.installed"), "colab-qwen installed by loomatic bootstrap\n")
	return filepath.Join(c.home, ".local/state/colab-qwen/ssh/id_ed25519"), launcher
}

func inode(t *testing.T, path string) uint64 {
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return uint64(info.Sys().(*syscall.Stat_t).Ino)
}

func TestColabTheFormerColabQwenDirectoriesMoveOnceWithTheirKey(t *testing.T) {
	python := realPython(t) // the installer's install record and markers are its Python engine's (stage 7)
	c := newColab(t)
	keyBefore, launcher := c.formerInstall()
	node := inode(t, keyBefore)
	if !strings.Contains(installer(t, python, c.componentHome, "opt-in"), `"colab-llm"`) { // by its former marker
		t.Errorf("the former marker does not select colab-llm")
	}
	output := c.install(false, "colab-llm")
	for _, name := range []string{".local/share/colab-qwen", ".local/state/colab-qwen", ".config/colab-qwen"} {
		if gputest.Exists(filepath.Join(c.home, name)) {
			t.Errorf("%s still exists", name)
		}
		contains(t, output, "Moving "+filepath.Join(c.home, name))
	}
	key := filepath.Join(c.home, ".local/state/colab-llm/ssh/id_ed25519")
	// Renamed, not copied: the same file, its mode and its directory's.
	if inode(t, key) != node || gputest.Read(t, key) != "not-a-key-test-fixture" {
		t.Errorf("the key was not moved as is")
	}
	keyInfo, _ := os.Stat(key)
	stateInfo, _ := os.Stat(filepath.Dir(filepath.Dir(key)))
	if keyInfo.Mode().Perm() != 0o600 || stateInfo.Mode().Perm() != 0o700 {
		t.Errorf("modes %o %o", keyInfo.Mode().Perm(), stateInfo.Mode().Perm())
	}
	contains(t, gputest.Read(t, launcher), "/.local/share/colab-llm/colab-llm")
	if !gputest.Exists(filepath.Join(c.home, ".config/colab-llm/profiles.json")) {
		t.Errorf("profiles.json lost")
	}
	// The installer's own sync of the moved kit (its marker, its Go commands first) is the installers' tests' since
	// #309: installer/tests/test_gpu_kits.py and installer/internal/app/gpu_kits_test.go.
}

func TestColabTheMoveRefusesBothNamesALiveJobAndADryRunMovesNothing(t *testing.T) {
	c := newColab(t)
	key, _ := c.formerInstall()
	state := filepath.Dir(filepath.Dir(key))
	contains(t, c.install(true, "colab-llm"), "Would move "+state)
	if !common.IsDir(state) {
		t.Errorf("a dry run moved %s", state)
	}
	gputest.Write(t, filepath.Join(state, "job-llm.json"), "{}")
	if !raisesWith("ValueError", "stop the Colab job", func() { c.install(false, "colab-llm") }) {
		t.Errorf("a live job did not stop the move")
	}
	_ = os.Remove(filepath.Join(state, "job-llm.json"))
	mkdir(t, filepath.Join(c.home, ".local/state/colab-llm"))
	err := py.Catch(func() { c.install(false, "colab-llm") })
	var exception *py.Exception
	if !errors.As(err, &exception) || !regexpMust(`Both .* exist`).MatchString(exception.Message) {
		t.Errorf("both names did not stop the move: %v", err)
	}
	if gputest.Read(t, key) != "not-a-key-test-fixture" {
		t.Errorf("the key changed")
	}
	if gputest.Exists(filepath.Join(c.home, ".local/share/colab-llm")) {
		t.Errorf("a refusal moved something")
	}
}

func TestColabTheInstallRecordMapsTheFormerName(t *testing.T) {
	python := realPython(t) // the installer's own engine (stage 7)
	c := newColab(t)
	record := filepath.Join(c.home, ".local/state/loomatic/installed.json")
	gputest.Write(t, record, `{"format": 1, "commit": null, "components": ["colab-qwen", "zsh"], "dependencies": []}`)
	if !strings.Contains(installer(t, python, c.componentHome, "opt-in"), `"colab-llm"`) {
		t.Errorf("the former record does not select colab-llm")
	}
	installer(t, python, c.componentHome, "record", `["git"]`)
	if got := py.Get(gputest.LoadFile(t, record), "components"); !py.Eq(got, []any{"colab-llm", "git", "zsh"}) {
		t.Errorf("components %v", got)
	}
}

func modTimes(t *testing.T, home string, names map[string]string) map[string]int64 {
	out := map[string]int64{}
	for name := range names {
		info, err := os.Stat(filepath.Join(home, name))
		if err != nil {
			t.Fatal(err)
		}
		out[name] = info.ModTime().UnixNano()
	}
	return out
}

func TestColabRepeatPreservesLocalAndNeverReadsAuth(t *testing.T) {
	c := newColab(t)
	protected := map[string]string{"auth.json": "opaque-fixture", "extensions/local.ts": "// local", "sessions/example": "session",
		"trust.json": "trust"}
	for name, value := range protected {
		c.seed(name, value)
	}
	c.seed("settings.json", `{"defaultProvider":"personal"}`)
	models := `{"local": true, "providers": {"personal": {"apiKey": "fixture-only", "models": [{"id": "personal"}]}, "colab": ` +
		`{"baseUrl": "http://custom.invalid/v1", "apiKey": "fixture-only", "headers": {"X-Local": "yes"}, "models": ` +
		`[{"id": "qwen3.8-27b-swift-a100", "contextWindow": 42, "samplingParams": {"top_k": 99}}, {"id": "my-profile"}]}}}`
	c.seed("models.json", models)
	c.install(false, "colab-llm")
	merged := at(gputest.LoadFile(t, filepath.Join(c.agent, "models.json")), "providers")
	if !py.Eq(py.Get(merged, "personal"), at(gputest.Loads(t, models), "providers", "personal")) {
		t.Errorf("personal changed")
	}
	provider := at(merged, "colab")
	first := at(provider, "models", 0)
	if py.Get(provider, "baseUrl") != "http://custom.invalid/v1" || py.Get(provider, "apiKey") != "fixture-only" ||
		py.Str(py.Get(first, "contextWindow")) != "42" || py.Str(py.Get(at(first, "samplingParams"), "top_k")) != "99" {
		t.Errorf("colab %v", provider)
	}
	for name, value := range protected {
		if gputest.Read(t, filepath.Join(c.agent, name)) != value {
			t.Errorf("%s changed", name)
		}
	}
	before := c.snapshot()
	stamps := modTimes(t, c.home, before)
	c.install(false, "colab-llm")
	c.unchanged(before)
	if !reflect.DeepEqual(stamps, modTimes(t, c.home, before)) {
		t.Errorf("a repeat rewrote files")
	}
	if gputest.Exists(filepath.Join(c.home, ".local/state/colab-llm")) || gputest.Exists(filepath.Join(c.home, "colab-llm")) ||
		gputest.Exists(filepath.Join(c.home, "colab-qwen")) {
		t.Errorf("unexpected directories")
	}
	// The component copies its files: no link (the Python suite also saw the installer's own hook-interpreter link,
	// which the installer's suites cover).
	_ = filepath.WalkDir(c.home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type()&fs.ModeSymlink != 0 {
			t.Errorf("a link: %s", path)
		}
		return nil
	})
	if info, _ := os.Stat(filepath.Join(c.agent, "models.json")); info.Mode().Perm() != 0o600 {
		t.Errorf("models.json mode %o", info.Mode().Perm())
	}
}

func TestColabCustomAgentOutsideHome(t *testing.T) {
	c := newColab(t)
	custom := filepath.Join(c.root, "custom-agent")
	c.componentHome.environ["PI_CODING_AGENT_DIR"] = custom
	c.install(false, "colab-llm")
	if !gputest.Exists(filepath.Join(custom, "models.json")) || gputest.Exists(filepath.Join(c.agent, "models.json")) {
		t.Errorf("models.json not in the custom agent only")
	}
}

func TestColabDryRunNoWrites(t *testing.T) {
	c := newColab(t)
	c.install(true, "colab-llm")
	if snapshot := c.snapshot(); len(snapshot) != 0 {
		t.Errorf("a dry run wrote %v", snapshot)
	}
}

func TestColabChangedPlanAndCompetingWriterArePreserved(t *testing.T) {
	c := newColab(t)
	planner := c.planner()
	writes := planner.Plan("colab-llm")
	c.seed("models.json", `{"providers":{"personal":{"models":[{"id":"fixture"}]}}}`)
	before := c.snapshot()
	if !raisesWith("ValueError", "changed since planning", func() { planner.Apply(writes, "colab-llm") }) {
		t.Errorf("a changed target was overwritten")
	}
	c.unchanged(before)
	_ = os.Remove(filepath.Join(c.agent, "models.json"))
	writes = planner.Plan("colab-llm")
	gputest.Write(t, filepath.Join(c.home, ".config/colab-llm/system-append.md"), "concurrent personal prompt")
	before = c.snapshot()
	if !raisesWith("ValueError", "changed since planning", func() { planner.Apply(writes, "colab-llm") }) {
		t.Errorf("a concurrent prompt was overwritten")
	}
	c.unchanged(before)
	release := common.ConfigurationLock(c.componentHome.environ, []string{c.agent})
	if !raisesWith("ValueError", "writer is active", func() { c.install(false, "colab-llm") }) {
		t.Errorf("a second writer was not refused")
	}
	release()
	c.unchanged(before)
}

func TestColabBadJSONAndUnmanagedConflictsFailBeforeWrites(t *testing.T) {
	c := newColab(t)
	for _, value := range []string{"malformed fixture (not a credential)", "[]", `{"providers":[]}`, `{"providers":{"colab":{"models":[{}]}}}`} {
		target := c.seed("models.json", value)
		before := c.snapshot()
		if err := py.Catch(func() { c.install(false, "colab-llm") }); err == nil {
			t.Errorf("%q: installed", value)
		}
		c.unchanged(before)
		_ = os.Remove(target)
	}
	c.install(false, "colab-llm")
	gputest.Write(t, filepath.Join(c.home, ".local/share/colab-llm/colab-llm"), "local edit")
	before := c.snapshot()
	if !raisesWith("ValueError", "reconcile manually", func() { c.install(false, "colab-llm") }) {
		t.Errorf("a local edit was not refused")
	}
	c.unchanged(before)
}

func TestColabAReceiptUnderItsFormerNameVouchesForNothing(t *testing.T) {
	// A home a sync before the project's rename left (the receipt named .dotfiles-managed.json) is no longer read: its
	// files are not ours to overwrite, so the install refuses and changes nothing (fail safe).
	c := newColab(t)
	c.install(false, "colab-llm")
	code := filepath.Join(c.home, ".local/share/colab-llm")
	launcher := filepath.Join(c.home, ".local/bin/colab-llm")
	gputest.Write(t, launcher, gputest.Read(t, launcher)+"# drift\n")
	receipt := gputest.LoadFile(t, filepath.Join(code, ".loomatic-managed.json"))
	sum := sha256.Sum256([]byte(gputest.Read(t, launcher)))
	at(receipt, "files").Set("launcher", hex.EncodeToString(sum[:]))
	_ = os.Remove(filepath.Join(code, ".loomatic-managed.json"))
	gputest.JSON(t, filepath.Join(code, ".dotfiles-managed.json"), receipt)
	before := c.snapshot()
	if !raisesWith("ValueError", "reconcile manually", func() { c.install(false, "colab-llm") }) {
		t.Errorf("a former receipt vouched")
	}
	c.unchanged(before)
}

func TestColabSymlinkAndRepoTargetRefused(t *testing.T) {
	c := newColab(t)
	outside := mkdir(t, filepath.Join(c.root, "outside"))
	if err := os.Symlink(outside, filepath.Join(c.home, ".local")); err != nil {
		t.Fatal(err)
	}
	if !raisesWith("ValueError", "symlinked", func() { c.install(false, "colab-llm") }) {
		t.Errorf("a symlinked target was used")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("wrote outside: %v", entries)
	}
	_ = os.Remove(filepath.Join(c.home, ".local"))
	c.componentHome.environ["PI_CODING_AGENT_DIR"] = gputest.Path("dotfiles/pi/.pi/agent")
	if !raisesWith("ValueError", "repository", func() { c.install(false, "colab-llm") }) {
		t.Errorf("a repository target was used")
	}
	c.componentHome.environ["PI_CODING_AGENT_DIR"] = "relative/agent"
	if !raisesWith("ValueError", "absolute", func() { c.install(false, "colab-llm") }) {
		t.Errorf("a relative agent was used")
	}
}

func copyTree(t *testing.T, source, target string) {
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(source, path)
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(target, relative), 0o755)
		}
		if strings.Contains(path, "__pycache__") {
			return nil
		}
		info, _ := entry.Info()
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(target, relative), data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestColabUpdateSourceAndLocalConfigSeeds(t *testing.T) {
	c := newColab(t)
	c.install(false, "colab-llm")
	config := filepath.Join(c.home, ".config/colab-llm")
	doc := gputest.LoadFile(t, filepath.Join(config, "profiles.json")).(py.Object)
	at(doc, "profiles", py.Str(py.Get(doc, "default"))).Set("max_len", number("12345"))
	gputest.JSON(t, filepath.Join(config, "profiles.json"), doc)
	prompt := filepath.Join(config, "system-append.md")
	if err := os.Rename(prompt, filepath.Join(config, "system-append.md.off")); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(c.root, "updated-repo")
	for _, tree := range []string{"tools/gpu/providers/colab", "tools/gpu/catalog", "tools/gpu/lib", "pi-packages/pi-gpu"} {
		copyTree(t, gputest.Path(tree), filepath.Join(repo, tree)) // the generic layer every kit installs, the Pi package
	}
	gputest.Copy(t, gputest.Path("tools/gpu/install/kits.toml"), filepath.Join(repo, "tools/gpu/install/kits.toml"))
	launcher := filepath.Join(repo, "tools/gpu/providers/colab/colab-llm")
	gputest.Write(t, launcher, gputest.Read(t, launcher)+"\n# new managed revision\n")
	planner := install.NewPlanner(repo, c.home, c.componentHome.environ)
	planner.Apply(planner.Plan("colab-llm"), "colab-llm")
	if gputest.Read(t, filepath.Join(c.home, ".local/share/colab-llm/colab-llm")) != gputest.Read(t, launcher) {
		t.Errorf("the launcher was not updated")
	}
	if !py.Eq(gputest.LoadFile(t, filepath.Join(config, "profiles.json")), doc) {
		t.Errorf("the local profiles changed")
	}
	if gputest.Exists(prompt) {
		t.Errorf("the disabled prompt was seeded again")
	}
}

func TestColabLocalCLIProxyAndStopWithoutCacheOrAuth(t *testing.T) {
	c := newColab(t)
	c.install(false, "colab-llm")
	for _, command := range []string{"--help", "profiles", "pi-sync"} {
		ok(t, c.cli(command))
	}
	if gputest.Exists(filepath.Join(c.home, ".local/state/colab-llm")) {
		t.Errorf("a state directory was made")
	}
	calls := filepath.Join(c.root, "calls")
	fakeColab := c.fake("colab", fmt.Sprintf(`printf "%%s\n" "$*" >> %s; exit 0`, shellQuote(calls)))
	c.fake("ssh", fmt.Sprintf(`printf "ssh %%s\n" "$*" >> %s; exit 7`, shellQuote(calls)))
	bin := []string{"COLAB_BIN=" + fakeColab}
	failed(t, c.runCLI(bin, "up", "test-t4")) // no key, no allocation
	if gputest.Exists(calls) {
		t.Errorf("allocated without a key")
	}
	result := c.runCLI(bin, "stop")
	ok(t, result)
	commands := py.SplitLines(gputest.Read(t, calls))
	if commands[0] != "stop -s llm" {
		t.Errorf("commands %v", commands)
	}
	for _, line := range commands {
		if strings.Contains(line, "cache") || strings.Contains(line, "usage") || strings.Contains(line, "new") {
			t.Errorf("unexpected call %q", line)
		}
	}
	lacks(t, result.Stdout, "failed:")
	proxy := filepath.Join(c.home, ".local/share/colab-llm/lib/proxy.sh")
	failed(t, gputest.Run(t, c.environ(bin...), "", "", 10*time.Second, proxy, "llm"))
	if got := py.SplitLines(gputest.Read(t, calls)); !reflect.DeepEqual(got, commands) {
		t.Errorf("the proxy called colab without a session: %v", got)
	}
	gputest.Write(t, filepath.Join(c.home, ".config/colab-cli/sessions.json"), `{"llm": {"fixture": true}}`)
	ok(t, gputest.Run(t, c.environ(bin...), "", "", 10*time.Second, proxy, "llm"))
	contains(t, gputest.Read(t, calls), "ssh --proxy-mode -s llm -i")
	// A broken personal profile must never block the shared stop path.
	gputest.Write(t, filepath.Join(c.home, ".config/colab-llm/profiles.json"), "invalid fixture JSON")
	ok(t, c.runCLI(bin, "stop"))
	// Failure to stop is not presented as a successful shutdown.
	gputest.Executable(t, fakeColab, "#!/usr/bin/env bash\nexit 7\n")
	failed(t, c.runCLI(bin, "stop"))
}

func TestColabProxySurvivesParentJobHangup(t *testing.T) {
	c := newColab(t)
	c.install(false, "colab-llm")
	gputest.Write(t, filepath.Join(c.home, ".config/colab-cli/sessions.json"), `{"llm": {"fixture": true}}`)
	// Simulate the HUP delivered when the launching job's terminal (its mux-job window) closes. No SSH/auth: the
	// fake CLI merely signals itself and reports survival.
	fakeColab := c.fake("colab", "kill -HUP $$\nprintf 'bridge-alive\\n'")
	result := gputest.Run(t, c.environ("COLAB_BIN="+fakeColab), "", "", 10*time.Second,
		filepath.Join(c.home, ".local/share/colab-llm/lib/proxy.sh"), "llm")
	ok(t, result)
	if strings.TrimSpace(result.Stdout) != "bridge-alive" {
		t.Errorf("stdout %q", result.Stdout)
	}
}

const colabSessionsFake = `if [ "$1" = sessions ]; then echo "[llm] endpoint | Hardware: T4 | Shape: STANDARD"; fi`

const colabProbeSSH = `case "$*" in
  *"probe.sh setup"*) printf 'install=done\ndl=done\nbytes=0\n' ;;
  *"probe.sh boot"*) printf 'health=200\nalive=1\ntotal=0\n' ;;
esac
exit 0`

func (c *colabCase) kitKey() string {
	key := filepath.Join(c.home, ".local/state/colab-llm/ssh/id_ed25519")
	gputest.Write(c.t, key, "not-a-key-test-fixture")
	return key
}

func TestColabStubbedUpWithNativeBashAndEmptyIncludeList(t *testing.T) {
	c := newColab(t)
	c.install(false, "colab-llm")
	// All external operations and credential readers are fake, including the macOS Keychain command; even the public
	// HF metadata request is disabled (the Python suite replaced lib/hfsize.py with `print(0)`; here hf-size is the
	// Go helper behind the shim, its hub a closed local port: it answers 0 as unknown).
	fakeColab := c.fake("colab", colabSessionsFake)
	credentialReader := filepath.Join(c.root, "credential-reader-called")
	c.fake("security", "touch "+shellQuote(credentialReader)+"; exit 1")
	c.fake("scp", "exit 0")
	c.fake("ssh", colabProbeSSH)
	key := c.kitKey()
	result := gputest.Run(t, c.environ("COLAB_BIN="+fakeColab, "HF_TOKEN=", "COLAB_LLM_USE_HF_TOKEN=0"), "", "", 15*time.Second,
		"/bin/bash", filepath.Join(c.home, ".local/share/colab-llm/colab-llm"), "up", "test-t4")
	ok(t, result)
	contains(t, result.Stdout, "ready: colab/test-t4")
	if gputest.Exists(credentialReader) {
		t.Errorf("Public model must not query Keychain")
	}
	if gputest.Read(t, key) != "not-a-key-test-fixture" {
		t.Errorf("the key changed")
	}
}

func TestColabCancelledInflightAllocationIsStopped(t *testing.T) {
	c := newColab(t)
	c.install(false, "colab-llm")
	calls := filepath.Join(c.root, "allocation-calls")
	cancel := filepath.Join(c.root, "cancel")
	fakeColab := c.fake("colab", fmt.Sprintf("printf '%%s\\n' \"$*\" >> %s\nif [ \"$1\" = new ]; then touch %s; fi\nexit 0",
		shellQuote(calls), shellQuote(cancel)))
	c.fake("ssh", "exit 7")
	c.kitKey()
	extra := []string{"COLAB_BIN=" + fakeColab, "COLAB_LLM_CANCEL_FILE=" + cancel}
	result := c.runCLI(extra, "start", "T4")
	failed(t, result)
	contains(t, result.Stdout, "allocation cancelled")
	if got := py.SplitLines(gputest.Read(t, calls)); !reflect.DeepEqual(got, []string{"sessions", "new -s llm --gpu T4", "stop -s llm"}) {
		t.Errorf("calls %v", got)
	}
	_ = os.Remove(calls)
	failed(t, c.runCLI(extra, "start", "T4"))
	if gputest.Exists(calls) {
		t.Errorf("already-cancelled job must not query or allocate")
	}
}

func TestColabIdleWatchStopsTheVMWhenVllmIsQuiet(t *testing.T) {
	c := newColab(t)
	c.install(false, "colab-llm")
	calls := filepath.Join(c.root, "idle-calls")
	fakeColab := c.fake("colab", fmt.Sprintf("printf '%%s\\n' \"$*\" >> %s; exit 0", shellQuote(calls)))
	c.fake("ssh", "exit 0")
	metrics := &fakeMetrics{text: "vllm:num_requests_running{model_name=\"m\"} 1\nvllm:prompt_tokens_total{model_name=\"m\"} 10\n"}
	port := serveHTTP(t, metrics)
	state := filepath.Join(c.home, ".local/state/colab-llm/serving-llm")
	gputest.Write(t, state, "profile=test-t4\n")
	watch := exec.Command(filepath.Join(c.home, ".local/bin/colab-llm"), "idle-watch", "0.05")
	watch.Env = c.environ("COLAB_BIN="+fakeColab, fmt.Sprintf("COLAB_LLM_PORT=%d", port), "COLAB_LLM_IDLE_POLL=1")
	var output strings.Builder
	watch.Stdout, watch.Stderr = &output, &output
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- watch.Wait() }()
	select { // a running request: never idle
	case <-done:
		t.Fatalf("idle-watch ended while a request ran: %s", output.String())
	case <-time.After(4500 * time.Millisecond):
	}
	if gputest.Exists(calls) {
		t.Errorf("stopped while busy")
	}
	metrics.set("vllm:num_requests_running{model_name=\"m\"} 0\nvllm:prompt_tokens_total{model_name=\"m\"} 10\n")
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		_ = watch.Process.Kill()
		t.Fatalf("idle-watch did not stop the VM")
	}
	contains(t, output.String(), "idle for")
	if got := py.SplitLines(gputest.Read(t, calls)); !reflect.DeepEqual(got, []string{"stop -s llm"}) {
		t.Errorf("calls %v", got)
	}
	if gputest.Exists(state) || gputest.Exists(filepath.Join(c.home, ".local/state/colab-llm/idle-llm.pid")) {
		t.Errorf("state left")
	}
}

// With loomux-job installed (#310) the cancel stops the job through it, with its selection variable; mux-job (the
// test below) only where that alone is.
func TestColabCancelJobPrefersLoomuxJob(t *testing.T) {
	c := newColab(t)
	c.install(false, "colab-llm")
	state := filepath.Dir(mkdir(t, filepath.Join(c.home, ".local/state/colab-llm/env")))
	record := filepath.Join(state, "job-llm.json")
	calls := filepath.Join(c.root, "mux-calls")
	c.fake("mux-job", fmt.Sprintf(`echo "mux-job $MUX_BACKEND $*" >>%s`, shellQuote(calls)))
	c.fake("loomux-job", fmt.Sprintf(`echo "loomux-job $LOOMUX_BACKEND $*" >>%s`, shellQuote(calls)))
	gputest.Write(t, record, `{"run": "colab-llm-llm-1-2", "job": "colab-llm", "backend": "rex", "command": "up", "args": ["up", "test-t4"]}`)
	ok(t, gputest.Run(t, c.environ("GPU_KIT_DIR="+filepath.Join(c.home, ".local/share/colab-llm")), "", "",
		30*time.Second, filepath.Join(c.shim, "colab-profiles"), "cancel-job", "llm"))
	if got := py.SplitLines(gputest.Read(t, calls)); !reflect.DeepEqual(got, []string{"loomux-job rex stop colab-llm"}) {
		t.Errorf("calls %v", got)
	}
	if gputest.Exists(record) {
		t.Errorf("the record stayed")
	}
}

func TestColabCancelJobStopsTheRecordedMuxJobOnItsBackend(t *testing.T) {
	// `colab-llm stop` (and /colab stop) cancel the Pi job through its record: cancel marker, mux-job stop on the
	// recorded backend, snapshot and record gone. A fake mux-job; no Rex, Herdr or Colab call.
	c := newColab(t)
	c.install(false, "colab-llm")
	state := mkdir(t, filepath.Join(c.home, ".local/state/colab-llm/env"))
	state = filepath.Dir(state)
	record := filepath.Join(state, "job-llm.json")
	calls := filepath.Join(c.root, "mux-calls")
	code := filepath.Join(c.home, ".local/share/colab-llm")
	run := func() gputest.Result {
		return gputest.Run(t, c.environ("GPU_KIT_DIR="+code), "", "", 30*time.Second, filepath.Join(c.shim, "colab-profiles"),
			"cancel-job", "llm")
	}
	cancelJob := func(rc int, said string) gputest.Result {
		c.fake("mux-job", fmt.Sprintf(`echo "$MUX_BACKEND $*" >>%s; %s exit %d`, shellQuote(calls), said, rc))
		gputest.Write(t, record, `{"run": "colab-llm-llm-1-2", "job": "colab-llm", "backend": "herdr", "command": "up", "args": ["up", "test-t4"]}`)
		gputest.Write(t, filepath.Join(state, "env/colab-llm-llm-1-2"), "export HOME=/nowhere\n")
		return run()
	}
	ok(t, cancelJob(0, ""))
	if got := py.SplitLines(gputest.Read(t, calls)); !reflect.DeepEqual(got, []string{"herdr stop colab-llm"}) {
		t.Errorf("calls %v", got)
	}
	if !gputest.Exists(filepath.Join(state, "cancel-colab-llm-llm-1-2")) || gputest.Exists(filepath.Join(state, "env/colab-llm-llm-1-2")) ||
		gputest.Exists(record) {
		t.Errorf("cancel marker, snapshot or record wrong")
	}
	// A job mux-job no longer knows (cleaned or pruned) is over: the record goes too.
	ok(t, cancelJob(1, `echo "colab-llm: no such job";`))
	if gputest.Exists(record) {
		t.Errorf("the record of an unknown job stayed")
	}
	// A stop that fails keeps the record (the cleanup handle) and says so.
	result := cancelJob(1, `echo "colab-llm: stopped (exit 143); window still open: w1";`)
	contains(t, result.Stdout, "Local deletion not confirmed")
	if !gputest.Exists(record) {
		t.Errorf("a failed stop dropped the record")
	}
	// A record of the former tmux runner is named, not guessed at.
	gputest.Write(t, record, `{"session": "colab-llm-llm-1-2", "command": "up", "args": ["up"]}`)
	result = run()
	failed(t, result)
	contains(t, result.Stderr, "former tmux job runner")
	if !gputest.Exists(record) {
		t.Errorf("the former record was dropped")
	}
}

func TestColabCustomPiSyncIsIdempotent(t *testing.T) {
	c := newColab(t)
	custom := filepath.Join(c.root, "agent")
	c.componentHome.environ["PI_CODING_AGENT_DIR"] = custom
	c.install(false, "colab-llm")
	path := filepath.Join(custom, "models.json")
	before := gputest.Read(t, path)
	ok(t, c.cli("pi-sync"))
	if gputest.Read(t, path) != before {
		t.Errorf("pi-sync changed models.json")
	}
	if gputest.Exists(c.agent) {
		t.Errorf("the default agent was made")
	}
	document := colab.LoadProfiles(filepath.Join(colabKit, "profiles.json"), vastCatalog)
	desired := colab.Provider(document, "18000")
	merged := common.MergeModels(py.NewObject(), desired, "colab")
	if !py.Eq(common.MergeModels(merged, desired, "colab"), merged) {
		t.Errorf("the merge is not idempotent")
	}
	if !raises("ValueError", func() { colab.Provider(document, "invalid") }) {
		t.Errorf("an invalid port passed")
	}
}

func TestColabModelsJoinAnExistingModelScope(t *testing.T) {
	c := newColab(t)
	c.seed("settings.json", `{"enabledModels":["zai/glm-5.3-flash","colab/x"]}`)
	c.install(false, "colab-llm")
	if got := py.Get(gputest.LoadFile(t, filepath.Join(c.agent, "settings.json")), "enabledModels"); !py.Eq(got,
		[]any{"zai/glm-5.3-flash", "colab/x", "colab/*"}) {
		t.Errorf("enabledModels %v", got)
	}
	c.clean("colab-llm") // added once, then stable
}

func TestColabExistingColabGlobIsKeptAndNoScopeIsNotCreated(t *testing.T) {
	c := newColab(t)
	c.seed("settings.json", `{"enabledModels":["colab/*","zai/glm-5.3-flash"]}`)
	c.install(false, "colab-llm")
	if got := py.Get(gputest.LoadFile(t, filepath.Join(c.agent, "settings.json")), "enabledModels"); !py.Eq(got,
		[]any{"colab/*", "zai/glm-5.3-flash"}) {
		t.Errorf("enabledModels %v", got)
	}
	c.seed("settings.json", `{"theme":"local"}`)
	c.install(false, "colab-llm")
	settings := gputest.LoadFile(t, filepath.Join(c.agent, "settings.json")).(py.Object)
	if settings.Has("enabledModels") || py.Get(settings, "theme") != "local" { // Pi offers every model without a scope
		t.Errorf("settings %v", settings)
	}
}

func TestColabTunnelSSHMasterDoesNotInheritLauncherStdio(t *testing.T) {
	// fable-b #3: the persistent ssh -f master must not inherit the launcher's stdout/stderr.
	c := newColab(t)
	c.install(false, "colab-llm")
	c.kitKey()
	c.fake("ssh", "case \"$*\" in\n  *\"-f\"*\"-L\"*) echo \"channel 3: open failed: connect failed\" >&2 ;;\nesac\nexit 0")
	result := c.cli("tunnel")
	ok(t, result)
	lacks(t, result.Stdout+result.Stderr, "channel 3: open failed: connect failed")
}

func TestColabLogsRejectsNonNumericLineCountWithoutCallingSSH(t *testing.T) {
	// carbon-b F14: colab-llm logs must validate its line count instead of interpolating shell metacharacters.
	c := newColab(t)
	c.install(false, "colab-llm")
	sshLog := filepath.Join(c.root, "ssh.log")
	c.fake("ssh", fmt.Sprintf(`printf "%%s\n" "$*" >> %s; exit 0`, shellQuote(sshLog)))
	for _, bad := range []string{"40; touch /tmp/pwn", "$(id)", "abc", "-5", "10 20"} {
		if c.cli("logs", bad).Code == 0 {
			t.Errorf("accepted invalid line count %q", bad)
		}
		if gputest.Exists(sshLog) {
			t.Errorf("ssh called for invalid line count %q", bad)
		}
	}
	ok(t, c.cli("logs", "25"))
	contains(t, gputest.Read(t, sshLog), "tail -n 25")
}

func TestColabPullRejectsInvalidRepoArgumentsWithoutCallingSSH(t *testing.T) {
	// carbon-b F14: colab-llm pull must validate/quote non-profile repo arguments before remote setup.sh.
	c := newColab(t)
	c.install(false, "colab-llm")
	c.kitKey()
	sshLog := filepath.Join(c.root, "ssh.log")
	c.fake("scp", "exit 0")
	c.fake("ssh", fmt.Sprintf(`printf "%%s\n" "$*" >> %s; exit 0`, shellQuote(sshLog)))
	for _, bad := range []string{"org/model; touch /tmp/pwn", "org/model$(id)", "org/model`id`", "org/model with spaces", "--flag"} {
		if c.cli("pull", bad).Code == 0 {
			t.Errorf("accepted invalid repo %q", bad)
		}
		if gputest.Exists(sshLog) {
			t.Errorf("ssh called for invalid repo %q", bad)
		}
	}
	ok(t, c.cli("pull", "org/model"))
	contains(t, gputest.Read(t, sshLog), "org/model")
}

func TestColabServeAndSetupDoNotInjectUnquotedEnvIntoRemoteShell(t *testing.T) {
	// carbon-b F14: GPU_UTIL (serve.sh) and VLLM_VERSION (setup.sh) must not execute shell metacharacters.
	c := newColab(t)
	c.install(false, "colab-llm")
	c.kitKey()
	fakeColab := c.fake("colab", colabSessionsFake)
	c.fake("scp", "exit 0")
	for _, item := range []struct{ name, prefix, needle, stub string }{
		{"GPU_UTIL", "0.90", "/content/serve.sh", "bash /content/serve.sh"},
		{"VLLM_VERSION", "0.32.0", "/content/setup.sh", "bash /content/setup.sh"}} {
		probeDir := mkdir(t, filepath.Join(c.root, "probe-"+item.name))
		marker := filepath.Join(probeDir, "injected")
		value := item.prefix + "; touch " + shellQuote(marker) + " #"
		sshCommands := filepath.Join(c.root, "ssh-cmds-"+item.name+".log")
		c.fake("ssh", "cmd=\"${@: -1}\"\nprintf '%s\\n' \"$cmd\" >> "+shellQuote(sshCommands)+"\n"+colabProbeSSH)
		result := c.runCLI([]string{"COLAB_BIN=" + fakeColab, "HF_TOKEN=", "COLAB_LLM_USE_HF_TOKEN=0", "COLAB_LLM_IDLE_MIN=0",
			item.name + "=" + value}, "up", "test-t4")
		if result.Code != 0 {
			continue
		}
		var matched []string
		for _, line := range py.SplitLines(gputest.Read(t, sshCommands)) {
			if strings.Contains(line, item.needle) {
				matched = append(matched, line)
			}
		}
		if len(matched) == 0 {
			t.Errorf("no ssh command containing %s", item.needle)
		}
		for _, remote := range matched {
			gputest.Run(t, []string{"PATH=" + systemPath()}, "", probeDir, 10*time.Second, "/bin/bash", "-c",
				strings.ReplaceAll(remote, item.stub, "true"))
		}
		if gputest.Exists(marker) {
			t.Errorf("%s injected command into remote shell: %q", item.name, matched)
		}
	}
}

func TestColabARepositoryTargetUnderASymlinkedRootIsRefusedAsTheRepository(t *testing.T) {
	// #309: a checkout reached through a symlinked root (macOS /tmp is /private/tmp): a target inside it is refused as
	// a repository target, the paths compared resolved, not as a symlinked one.
	c := newColab(t)
	link := filepath.Join(c.root, "linked-checkout")
	if err := os.Symlink(gputest.Repo(), link); err != nil {
		t.Fatal(err)
	}
	c.componentHome.environ["PI_CODING_AGENT_DIR"] = filepath.Join(link, "dotfiles/pi/.pi/agent")
	planner := install.NewPlanner(link, c.home, c.componentHome.environ)
	if !raisesWith("ValueError", "must not be inside the repository", func() { planner.Plan("colab-llm") }) {
		t.Errorf("a repository target under a symlinked root was not refused as one")
	}
	c.componentHome.environ["PI_CODING_AGENT_DIR"] = filepath.Join(gputest.Repo(), "dotfiles/pi/.pi/agent")
	if !raisesWith("ValueError", "must not be inside the repository", func() { install.NewPlanner(link, c.home, c.componentHome.environ).Plan("colab-llm") }) {
		t.Errorf("a resolved repository target was not refused through the linked checkout")
	}
}

// PR #326 re-review #1: without gpu-helper, start (and up) allocates nothing, even over an existing local record that
// the missing helper cannot read, status and the proxy say gpu-helper is missing, and stop still stops the VM with no
// Go command at all (colab-profiles only cancels recorded retries).
func TestColabWithoutItsGoCommandsAllocatesNothingAndStopStillStops(t *testing.T) {
	c := newColab(t)
	c.install(false, "colab-llm")
	c.kitKey()
	gputest.Write(t, filepath.Join(c.home, ".config/colab-cli/sessions.json"), `{"llm": {"fixture": true}}`)
	calls := filepath.Join(c.root, "calls")
	// An allocation fails at once: a launcher that reached `colab new` stops there instead of polling the VM.
	fakeColab := c.fake("colab", fmt.Sprintf(`printf "%%s\n" "$*" >> %s; [ "$1" != new ]`, shellQuote(calls)))
	c.fake("ssh", fmt.Sprintf(`printf "ssh %%s\n" "$*" >> %s; exit 0`, shellQuote(calls)))
	c.fake("scp", fmt.Sprintf(`printf "scp %%s\n" "$*" >> %s; exit 0`, shellQuote(calls)))
	minimal := []string{"COLAB_BIN=" + fakeColab, "PATH=" + systemPath()}
	for _, name := range []string{"gpu-helper", "colab-profiles"} {
		path := filepath.Join(c.home, ".local/bin", name)
		if gputest.Exists(path) {
			t.Fatalf("the install wrote %s: the test needs it missing", path)
		}
	}
	for _, check := range []struct {
		args    []string
		missing string
	}{
		{[]string{"start", "T4"}, "gpu-helper colab-profiles"},
		{[]string{"up", "test-t4"}, "gpu-helper colab-profiles"},
		{[]string{"status"}, "gpu-helper"},
		{[]string{"profiles"}, "colab-profiles"},
	} {
		result := c.runCLI(minimal, check.args...)
		failed(t, result)
		contains(t, result.Stderr, "missing the kit's Go commands: "+check.missing+" (not on PATH")
	}
	installedCommand(t, c.home, "colab-profiles")
	result := c.runCLI(minimal, "start", "T4")
	failed(t, result)
	contains(t, result.Stderr, "missing the kit's Go commands: gpu-helper (not on PATH")
	if gputest.Exists(calls) {
		t.Errorf("colab or ssh ran without gpu-helper: %s", gputest.Read(t, calls))
	}
	proxy := filepath.Join(c.home, ".local/share/colab-llm/lib/proxy.sh")
	result = gputest.Run(t, c.environ(minimal...), "", "", 10*time.Second, proxy, "llm")
	failed(t, result)
	contains(t, result.Stderr, "gpu-helper is missing")
	if gputest.Exists(calls) {
		t.Errorf("the proxy ran colab without gpu-helper: %s", gputest.Read(t, calls))
	}
	uninstalledCommand(t, c.home, "colab-profiles")
	result = c.runCLI(minimal, "stop")
	ok(t, result)
	contains(t, result.Stdout, "colab-profiles is missing: recorded allocation retries were not cancelled")
	if got := py.SplitLines(gputest.Read(t, calls)); len(got) == 0 || got[0] != "stop -s llm" {
		t.Errorf("calls %v", got)
	}
	_ = os.Remove(calls)
	installedCommand(t, c.home, "gpu-helper")
	result = c.runCLI(minimal, "status")
	ok(t, result)
	contains(t, result.Stdout, "tunnel: not reachable on 18000")
}

// A gpu-helper that answers neither yes (0) nor no (1) about the local record (exit 2: broken) stops start before
// `colab new`, which would overwrite the record of a live, billed VM.
func TestColabAnUnansweredLocalRecordCheckAllocatesNothing(t *testing.T) {
	c := newColab(t)
	c.install(false, "colab-llm")
	c.kitKey()
	calls := filepath.Join(c.root, "calls")
	fakeColab := c.fake("colab", fmt.Sprintf(`printf "%%s\n" "$*" >> %s; exit 0`, shellQuote(calls)))
	c.fake("gpu-helper", "exit 2")
	installedCommand(t, c.home, "colab-profiles")
	result := c.runCLI([]string{"COLAB_BIN=" + fakeColab, "PATH=" + systemPath()}, "start", "T4")
	failed(t, result)
	contains(t, result.Stderr, "gpu-helper could not check the local session record (exit 2): nothing was allocated")
	if got := py.SplitLines(gputest.Read(t, calls)); !reflect.DeepEqual(got, []string{"sessions"}) {
		t.Errorf("calls %v", got)
	}
}
