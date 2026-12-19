package app

// test_gpu_kits.py: the GPU kit components (colab-llm, vast-llm, azure-llm) on the Go commands (#309, the gpu
// switchover). A kit's go sync roots are built into ~/.local/bin before its files, because the plan renders the kit's
// Pi models with that gpu-provider (pi-models); the kit installs no Python helper any more, and the former ones go while
// unmodified. Without the pinned Go a kit is not synced at all (GoOnly): a home of the Python era keeps its working kit
// as it is, and a fresh home gets none. The fixture pinned Go (fixture.FakePinnedGo) builds a gpu-provider script whose
// pi-models prints a fixture provider.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/gpukit"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

var gpuKits = []struct {
	kit, provider, port string
	commands            []string
}{
	{"colab-llm", "colab", "18000", []string{"gpu-provider", "gpu-helper", "gpu-eval", "colab-profiles"}},
	{"vast-llm", "vast", "18081", []string{"gpu-provider", "gpu-helper", "gpu-bench", "gpu-eval", "vast-profiles"}},
	{"azure-llm", "azure", "18082", []string{"gpu-provider", "gpu-helper", "gpu-bench", "gpu-eval", "azure-profiles"}},
}

var formerHelpers = []string{"lib/gpu.py", "lib/gpu_common.py", "lib/serving.py", "lib/bench.py", "lib/vast_profiles.py"}

func gpuKitEnv(t *testing.T) {
	for _, name := range []string{"PI_CODING_AGENT_DIR", "VAST_API_KEY", "FIXTURE_PI_MODELS_REFUSAL"} {
		t.Setenv(name, "")
	}
	for _, name := range []string{"COLAB_LLM_PORT", "VAST_LLM_PORT", "AZURE_LLM_PORT"} {
		t.Setenv(name, "")
		os.Unsetenv(name) // each kit's default port
	}
}

// homeTree is every file under root (relative path -> content), links as their target.
func homeTree(t *testing.T, root string) map[string]string {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(root, path)
		if entry.Type()&fs.ModeSymlink != 0 {
			target, _ := os.Readlink(path)
			out[relative] = target
		} else if entry.Type().IsRegular() {
			out[relative] = string(readFile(t, path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func syncKits(t *testing.T, home string, dryRun bool, components ...string) (*testApp, error) {
	t.Helper()
	a := newTestApp(t, fixtureRepo(t), home, dryRun, nil)
	return a, a.ApplyInstall(components, true)
}

func recordedComponents(t *testing.T, home string) []string {
	names, _ := py.StringList(py.Dict(readJSON(t, filepath.Join(home, ".local/state/loomatic/installed.json"))).Value("components"))
	return names
}

// pythonEraKit lays out a vast-llm kit as the Python era installed it: its code with the Python helpers (each in the
// receipt, the one named modified edited by hand), its launcher, its marker and its install record.
func pythonEraKit(t *testing.T, home, modified string) string {
	code := filepath.Join(home, ".local/share/vast-llm")
	hashes := py.NewObject()
	for _, name := range append(slices.Clone(formerHelpers), "vast-llm") {
		content := "# the former " + name + "\n"
		written := content
		if name == modified {
			written = "# edited by hand\n"
		}
		writeFile(t, filepath.Join(code, name), []byte(written), 0o644)
		sum := sha256.Sum256([]byte(content))
		hashes.Set("code/"+name, hex.EncodeToString(sum[:]))
	}
	launcher := filepath.Join(home, ".local/bin/vast-llm")
	writeFile(t, launcher, []byte("#!/usr/bin/env bash\nexec '"+filepath.Join(code, "vast-llm")+"' \"$@\"\n"), 0o755)
	sum := sha256.Sum256(readFile(t, launcher))
	hashes.Set("launcher", hex.EncodeToString(sum[:]))
	writeFile(t, filepath.Join(code, ".loomatic-managed.json"),
		[]byte(py.MustDumps(py.NewObject("files", hashes), py.DumpOptions{Indent: 2, SortKeys: true})+"\n"), 0o644)
	hasComponent(t, home, "vast-llm")
	writeFile(t, filepath.Join(home, ".local/state/loomatic/installed.json"),
		[]byte(`{"format": 1, "components": ["vast-llm"]}`), 0o644)
	return code
}

func TestEachKitBuildsItsGoCommandsFirstThenSyncsItsFilesAndTheRenderedPiModels(t *testing.T) {
	gpuKitEnv(t)
	for _, item := range gpuKits {
		t.Run(item.kit, func(t *testing.T) {
			home := tempHome(t)
			if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
				t.Fatal(err)
			}
			a, err := syncKits(t, home, false, item.kit)
			if err != nil {
				t.Fatalf("%v\n%s", err, a.out)
			}
			for _, command := range item.commands {
				if !fileExists(filepath.Join(home, ".local/bin", command)) {
					t.Errorf("%s not built", command)
				}
			}
			code := filepath.Join(home, ".local/share", item.kit)
			if !fileExists(filepath.Join(code, item.kit)) {
				t.Errorf("no launcher in %s", code)
			}
			for name := range homeTree(t, code) {
				if strings.HasSuffix(name, ".py") && !strings.HasPrefix(name, "remote/") {
					t.Errorf("a Python helper installed: %s", name)
				}
			}
			lines := strings.Split(a.out.String(), "\n")
			built := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, "built from ./tools/gpu/cmd/") })
			synced := slices.IndexFunc(lines, func(line string) bool {
				return strings.HasPrefix(line, "[bootstrap] Syncing") && strings.Contains(line, "/.local/share/"+item.kit+"/")
			})
			if built < 0 || synced < 0 || built > synced {
				t.Errorf("built at %d, synced at %d\n%s", built, synced, a.out)
			}
			models := py.Dict(py.Dict(py.Dict(readJSON(t, filepath.Join(home, ".pi/agent/models.json"))).Value("providers")).Value(item.provider))
			if got := py.Str(models.Value("baseUrl")); got != "http://127.0.0.1:"+item.port+"/v1" {
				t.Errorf("baseUrl %s", got)
			}
			var ids []string
			for _, model := range py.Iter(models.Value("models")) {
				ids = append(ids, py.Str(py.Dict(model).Value("id")))
			}
			if !reflect.DeepEqual(ids, []string{"fixture-" + item.kit}) {
				t.Errorf("models %v", ids)
			}
			if !fileExists(filepath.Join(home, ".local/state/loomatic", item.kit+".installed")) ||
				!slices.Contains(recordedComponents(t, home), item.kit) || a.StoppedComponents[item.kit] {
				t.Errorf("%s not marked, recorded, or stopped", item.kit)
			}
		})
	}
}

// PR #326 review #4: preview names the commands a kit builds into ~/.local/bin, and a conflicting file there moves to
// the run's backup (installGoBinary).
func TestTheManifestListsEachKitsGoCommandsAsTargetsAndBackupTargets(t *testing.T) {
	manifest := loadManifest(t, fixtureRepo(t))
	for _, item := range gpuKits {
		component := py.Dict(py.Dict(manifest.Value("components")).Value(item.kit))
		var roots []string
		for _, root := range py.Iter(component.Value("sync_roots")) {
			if value := py.Dict(root); py.Str(value.Value("type")) == "go" {
				roots = append(roots, py.Str(value.Value("target")))
			}
		}
		var want []string
		for _, command := range item.commands {
			want = append(want, "~/.local/bin/"+command)
		}
		if !reflect.DeepEqual(roots, want) {
			t.Errorf("%s: roots %q", item.kit, roots)
		}
		targets, _ := py.StringList(component.Value("targets"))
		backups, _ := py.StringList(component.Value("backup_targets"))
		for _, target := range roots {
			if !slices.Contains(targets, target) || !slices.Contains(backups, target) {
				t.Errorf("%s: %s is not a target and a backup target", item.kit, target)
			}
		}
	}
}

func TestTheFormerKitsPythonHelpersGoWhileUnmodifiedOnceItsGoCommandsBuild(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	code := pythonEraKit(t, home, "lib/serving.py")
	if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	if a, err := syncKits(t, home, false, "vast-llm"); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	for _, name := range formerHelpers {
		if kept := fileExists(filepath.Join(code, name)); kept != (name == "lib/serving.py") {
			t.Errorf("%s: kept %v", name, kept)
		}
	}
	if !fileExists(filepath.Join(home, ".local/bin/vast-profiles")) {
		t.Error("vast-profiles not built")
	}
}

func TestWithoutThePinnedGoAPythonEraKitStaysAsItIsAndRecorded(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	pythonEraKit(t, home, "")
	before := homeTree(t, home)
	a, err := syncKits(t, home, false, "vast-llm")
	if err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	var lines []string
	for _, line := range strings.Split(a.out.String(), "\n") {
		if strings.Contains(line, "vast-llm") && strings.Contains(line, "not synced") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "[bootstrap] Configuration only: vast-llm not synced: its Go commands build with the pinned Go ") ||
		!strings.HasSuffix(lines[0], "installer/sync install --yes --components vast-llm") {
		t.Fatalf("lines %q\n%s", lines, a.out)
	}
	after := homeTree(t, home)
	for name, content := range before {
		if strings.HasPrefix(name, ".local/share/vast-llm/") || strings.HasPrefix(name, ".local/bin/") || strings.HasPrefix(name, ".pi/") {
			if after[name] != content {
				t.Errorf("%s changed", name)
			}
		}
	}
	for name := range after {
		if strings.HasPrefix(name, ".local/bin/gpu-") || strings.HasPrefix(name, ".pi/") {
			t.Errorf("%s written", name)
		}
	}
	if !a.StoppedComponents["vast-llm"] || !slices.Contains(recordedComponents(t, home), "vast-llm") {
		t.Errorf("stopped %v, recorded %v", a.StoppedComponents, recordedComponents(t, home))
	}
}

func TestWithoutThePinnedGoAFreshHomeGetsNoKitAndNoRecord(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	a, err := syncKits(t, home, false, "colab-llm")
	if err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	if !strings.Contains(a.out.String(), "Configuration only: colab-llm not synced: ") {
		t.Errorf("no line\n%s", a.out)
	}
	for _, path := range []string{".local/share/colab-llm", ".local/bin/colab-llm", ".local/state/loomatic/colab-llm.installed"} {
		if fileExists(filepath.Join(home, path)) {
			t.Errorf("%s written", path)
		}
	}
	if slices.Contains(recordedComponents(t, home), "colab-llm") {
		t.Error("colab-llm recorded")
	}
}

func TestARefusedPiModelsStopsTheKitBeforeAnyOfItsFiles(t *testing.T) {
	gpuKitEnv(t)
	t.Setenv("FIXTURE_PI_MODELS_REFUSAL", "Invalid VAST_LLM_PORT")
	home := tempHome(t)
	if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	_, err := syncKits(t, home, false, "vast-llm")
	var bootstrap *bootstrapError
	if !errors.As(err, &bootstrap) || err.Error() != "Invalid VAST_LLM_PORT" {
		t.Fatalf("error %v", err)
	}
	if !fileExists(filepath.Join(home, ".local/bin/gpu-provider")) { // its Go commands came first
		t.Error("gpu-provider not built")
	}
	for _, path := range []string{".local/share/vast-llm", ".pi/agent/models.json"} {
		if fileExists(filepath.Join(home, path)) {
			t.Errorf("%s written", path)
		}
	}
}

func TestADryRunNamesTheGoBuildsAndThePiModelsAndWritesNothing(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	a, err := syncKits(t, home, true, "azure-llm")
	if err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	for _, command := range gpuKits[2].commands {
		if !strings.Contains(a.out.String(), "Would build "+home+"/.local/bin/"+command+" from ./tools/gpu/cmd/"+command) {
			t.Errorf("no build line for %s", command)
		}
	}
	if !strings.Contains(a.out.String(), "Would render the azure provider's Pi models with "+home+"/.local/bin/gpu-provider pi-models and merge them into "+home+"/.pi/agent/models.json") {
		t.Errorf("no Pi models line\n%s", a.out)
	}
	if files := homeTree(t, home); len(files) != 0 {
		t.Errorf("a dry run wrote %v", files)
	}
}

func TestTheFormerColabQwenKitMovesAndSyncsWithItsMarkerOnlyWithItsGoCommands(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	for _, relative := range []string{".local/state/colab-qwen/ssh", ".local/share/colab-qwen", ".config/colab-qwen"} {
		if err := os.MkdirAll(filepath.Join(home, relative), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(home, ".local/state/colab-qwen/ssh/id_ed25519"), []byte("not-a-key-test-fixture"), 0o600)
	hasComponent(t, home, "colab-qwen")
	a, err := syncKits(t, home, false, "colab-llm")
	if err != nil || !strings.Contains(a.out.String(), "Configuration only: colab-llm not synced: ") {
		t.Fatalf("%v\n%s", err, a.out)
	}
	if !fileExists(filepath.Join(home, ".local/state/colab-qwen/ssh/id_ed25519")) || fileExists(filepath.Join(home, ".local/state/colab-llm")) {
		t.Fatal("the former kit moved without its Go commands")
	}
	if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	if a, err = syncKits(t, home, false, "colab-llm"); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	if !regexp.MustCompile(`Moving ` + regexp.QuoteMeta(filepath.Join(home, ".local/state/colab-qwen"))).MatchString(a.out.String()) {
		t.Errorf("no move line\n%s", a.out)
	}
	if string(readFile(t, filepath.Join(home, ".local/state/colab-llm/ssh/id_ed25519"))) != "not-a-key-test-fixture" ||
		!fileExists(filepath.Join(home, ".local/share/colab-llm/colab-llm")) ||
		!fileExists(filepath.Join(home, ".local/state/loomatic/colab-llm.installed")) {
		t.Error("the moved kit did not sync with its marker")
	}
}

func TestTheDoctorChecksAKitWithoutItsGoCommands(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	report := py.Dict(py.Dict(a.Doctor([]string{"vast-llm"}, false).Value("components")).Value("vast-llm"))
	if !py.Truthy(report.Value("ok")) {
		t.Errorf("vast-llm: %v", report)
	}
	if files := homeTree(t, home); len(files) != 0 {
		t.Errorf("the doctor wrote %v", files)
	}
}

func TestARepositoryTargetUnderASymlinkedRootIsRefusedAsTheRepository(t *testing.T) {
	// #309: a checkout reached through a symlinked root (macOS /tmp is /private/tmp): a target inside it is refused as a
	// repository target, both sides resolved, never only as a symlinked path.
	gpuKitEnv(t)
	repo := fixtureRepo(t)
	home := tempHome(t)
	link := filepath.Join(filepath.Dir(home), filepath.Base(home)+"-linked-checkout")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(link) })
	spec, err := gpukit.LoadSpec(link)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{filepath.Join(link, "dotfiles/pi/.pi/agent"), filepath.Join(repo, "dotfiles/pi/.pi/agent")} {
		_, err := spec.Plan(link, home, "colab-llm", append(os.Environ(), "PI_CODING_AGENT_DIR="+agent), nil)
		if err == nil || err.Error() != "Colab target must not be inside the repository" {
			t.Errorf("agent %s: %v", agent, err)
		}
	}
}

// piGPUFormer is the pi-gpu package a Python-era kit installed: its index.ts ran the kit's lib/gpu.py.
var piGPUFormer = []string{"package.json", "README.md", "gpu-job.ts", "index.ts"}

func piGPUFormerContent(name string) string { return "// the Python-era pi-gpu " + name + "\n" }

// pythonEraPackage adds the Python-era kit's pi-gpu package (piGPUFormer) to its home and its receipt.
func pythonEraPackage(t *testing.T, home string) {
	receiptPath := filepath.Join(home, ".local/share/vast-llm/.loomatic-managed.json")
	receipt := py.Dict(readJSON(t, receiptPath))
	hashes := py.Dict(receipt.Value("files"))
	for _, name := range piGPUFormer {
		content := piGPUFormerContent(name)
		writeFile(t, filepath.Join(home, ".pi/agent/packages/pi-gpu", name), []byte(content), 0o644)
		sum := sha256.Sum256([]byte(content))
		hashes.Set("package/"+name, hex.EncodeToString(sum[:]))
	}
	writeFile(t, receiptPath, []byte(py.MustDumps(receipt, py.DumpOptions{Indent: 2, SortKeys: true})+"\n"), 0o644)
}

// PR #326 review #2: the new index.ts runs ~/.local/bin/gpu-provider; replacing the Python-era one before the kit
// builds it would leave /gpu without a kit (stop and down included) on a working kit.
func TestAPiSyncKeepsAPythonEraKitsPiGPUPackageUntilTheKitBuildsItsGoCommands(t *testing.T) {
	gpuKitEnv(t)
	var home, pkg string
	for _, components := range [][]string{{"pi", "vast-llm"}, {"pi"}} {
		home = tempHome(t)
		pkg = filepath.Join(home, ".pi/agent/packages/pi-gpu")
		pythonEraKit(t, home, "")
		pythonEraPackage(t, home)
		a, err := syncKits(t, home, false, components...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", components, err, a.out)
		}
		for _, name := range piGPUFormer {
			if got := string(readFile(t, filepath.Join(pkg, name))); got != piGPUFormerContent(name) {
				t.Errorf("%v: %s replaced: %q", components, name, got)
			}
		}
		want := "[bootstrap] Keeping the installed Pi package " + pkg + ": a GPU kit still runs on its Python-era helpers " +
			"(vast-llm); installer/sync install --yes --components vast-llm builds its Go commands and replaces the package"
		if !strings.Contains(a.out.String(), want) {
			t.Errorf("%v: no keeping line\n%s", components, a.out)
		}
		if !fileExists(filepath.Join(home, ".pi/agent/AGENTS.md")) {
			t.Errorf("%v: the rest of Pi not synced", components)
		}
	}
	// With its Go commands the kit, synced after Pi, replaces the package and its receipt.
	repo := fixtureRepo(t)
	if _, err := fixture.ProvideFakeGo(home, repo); err != nil {
		t.Fatal(err)
	}
	if a, err := syncKits(t, home, false, "pi", "vast-llm"); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	for _, name := range piGPUFormer {
		if !reflect.DeepEqual(readFile(t, filepath.Join(pkg, name)), readFile(t, filepath.Join(repo, "pi-packages/pi-gpu", name))) {
			t.Errorf("%s not replaced", name)
		}
	}
	files := py.Dict(py.Dict(readJSON(t, filepath.Join(home, ".local/share/vast-llm/.loomatic-managed.json"))).Value("files"))
	sum := sha256.Sum256(readFile(t, filepath.Join(repo, "pi-packages/pi-gpu/index.ts")))
	if got := py.Str(files.Value("package/index.ts")); got != hex.EncodeToString(sum[:]) {
		t.Errorf("receipt package/index.ts %s", got)
	}
	// Then a Pi sync syncs it again.
	writeFile(t, filepath.Join(pkg, "README.md"), []byte("stale\n"), 0o644)
	a, err := syncKits(t, home, false, "pi")
	if err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	if strings.Contains(a.out.String(), "Keeping the installed Pi package") ||
		!reflect.DeepEqual(readFile(t, filepath.Join(pkg, "README.md")), readFile(t, filepath.Join(repo, "pi-packages/pi-gpu/README.md"))) {
		t.Errorf("README.md not synced again\n%s", a.out)
	}
}

// PR #326 review #3: a hand-edited Python-era kit this run leaves as it is (StoppedComponents) must not fail the whole
// sync in the preflight.
func TestWithoutThePinnedGoThePreflightLeavesAStoppedKitAlone(t *testing.T) {
	gpuKitEnv(t)
	home := tempHome(t)
	code := pythonEraKit(t, home, "vast-llm")
	a, err := syncKits(t, home, false, "pi", "vast-llm")
	if err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	if !a.StoppedComponents["vast-llm"] || !strings.Contains(a.out.String(), "Configuration only: vast-llm not synced: ") {
		t.Errorf("stopped %v\n%s", a.StoppedComponents, a.out)
	}
	if got := string(readFile(t, filepath.Join(code, "vast-llm"))); got != "# edited by hand\n" {
		t.Errorf("launcher %q", got)
	}
	if !fileExists(filepath.Join(home, ".pi/agent/AGENTS.md")) {
		t.Error("Pi not synced")
	}
}

// test_install_record_maps_the_former_name (from the gpu unit's TestColabTheInstallRecordMapsTheFormerName, which drove
// the Python engine until #311): a record naming the former colab-qwen selects colab-llm, and the next record lists
// colab-llm in its place beside the recorded and the new components.
func TestColabTheInstallRecordMapsTheFormerName(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	record := filepath.Join(home, ".local/state/loomatic/installed.json")
	writeFile(t, record, []byte(`{"format": 1, "commit": null, "components": ["colab-qwen", "zsh"], "dependencies": []}`), 0o644)
	a := newTestApp(t, repo, home, false, nil)
	if optIn, err := a.InstalledOptInComponents(nil); err != nil || !slices.Contains(optIn, "colab-llm") {
		t.Fatalf("the former record does not select colab-llm: %v %v", optIn, err)
	}
	if err := a.WriteInstallRecord([]string{"git"}); err != nil {
		t.Fatal(err)
	}
	var written struct{ Components []string }
	data, _ := os.ReadFile(record)
	if err := json.Unmarshal(data, &written); err != nil || !slices.Equal(written.Components, []string{"colab-llm", "git", "zsh"}) {
		t.Fatalf("components %v (%v)", written.Components, err)
	}
}
