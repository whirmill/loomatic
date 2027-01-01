package repo

// The port of test_pi_package_manifests.py (#312): the local Pi packages' contracts, no registry access. The
// installer's table of each package's installed files (picfg.PackageFiles) is read from its Go source.

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const piScope = "@whirmill/"

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	value := map[string]any{}
	if err := json.Unmarshal([]byte(readFile(t, path)), &value); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return value
}

func piPackages(t *testing.T) string { return filepath.Join(repoRoot(t), "pi-packages") }

// settingsPackageSources is each settings package entry's source, a string or a {"source": ...} object.
func settingsPackageSources(t *testing.T, baseline map[string]any) []string {
	var sources []string
	for _, entry := range baseline["packages"].([]any) {
		if text, ok := entry.(string); ok {
			sources = append(sources, text)
		} else {
			sources = append(sources, entry.(map[string]any)["source"].(string))
		}
	}
	return sources
}

// packageIdentity is a settings source's identity as the installer reads it (picfg.PackageIdentity): an npm source
// without its version.
func packageIdentity(source string) string {
	name, ok := strings.CutPrefix(source, "npm:")
	if !ok {
		return source
	}
	if index := strings.LastIndex(name, "@"); index > 0 {
		name = name[:index]
	}
	return "npm:" + name
}

// piPackageFiles is picfg.PackageFiles: package name -> its installed files.
func piPackageFiles(t *testing.T) map[string][]string {
	found := map[string][]string{}
	for _, item := range goList(t, loadGoPackage(t, "tools/installer/internal/picfg").value(t, "PackageFiles")) {
		fields := goList(t, item)
		found[fields[0].(string)] = stringList(t, fields[1])
	}
	return found
}

func piBaseline(t *testing.T) map[string]any {
	return readJSONFile(t, filepath.Join(repoRoot(t), "dotfiles/pi/.pi/agent/settings.json"))
}

// localPiPackages are pi-packages' directories with a package.json, discovered: a new package is checked as it lands.
func localPiPackages(t *testing.T) []string {
	entries, err := os.ReadDir(piPackages(t))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && isFile(filepath.Join(piPackages(t), entry.Name(), "package.json")) {
			names = append(names, entry.Name())
		}
	}
	if !slices.Contains(names, "pi-agy-acp") || !slices.Contains(names, "pi-loomatic-core") {
		t.Fatalf("pi-packages discovered: %v", names)
	}
	return names
}

func TestLocalPackagesAreNotPublishable(t *testing.T) {
	for _, name := range localPiPackages(t) {
		pkg := filepath.Join(piPackages(t), name)
		info := readJSONFile(t, filepath.Join(pkg, "package.json"))
		if info["name"] != piScope+name || info["private"] != true {
			t.Errorf("%s: name %v, private %v: local sources must not be published accidentally", name, info["name"], info["private"])
		}
		for _, key := range []string{"publishConfig", "scripts"} {
			if _, ok := info[key]; ok {
				t.Errorf("%s has %s", name, key)
			}
		}
		if !isFile(filepath.Join(pkg, "README.md")) || exists(filepath.Join(pkg, ".npmrc")) {
			t.Errorf("%s: a README.md and no .npmrc", name)
		}
		files := stringList(t, info["files"])
		if slices.Contains(files, ".npmrc") {
			t.Errorf("%s ships .npmrc", name)
		}
		for _, file := range files {
			if !exists(filepath.Join(pkg, file)) {
				t.Errorf("%s: %s is missing", name, file)
			}
		}
		for dependency := range table(info, "dependencies") {
			if strings.HasPrefix(dependency, "@earendil-works/pi-") {
				t.Errorf("%s depends on %s", name, dependency)
			}
		}
		for _, paths := range table(info, "pi") {
			for _, item := range stringList(t, paths) {
				if !exists(filepath.Join(pkg, item)) {
					t.Errorf("%s: %s is missing", name, item)
				}
			}
		}
	}
}

func TestInstallerInstallsEveryLocalPackageFile(t *testing.T) {
	// The installer copies exactly picfg.PackageFiles: a source file a package's entry points need but the table
	// lacks never reaches ~/.pi/agent/packages (#644 shipped pi-aliases.ts and pi-failure.ts without it, so Pi
	// registered no alias). Every local package is in the table, with each of its files Git sees (tracked or new,
	// not ignored) but its hermetic tests/, and nothing else. The GPU kits' own copy of pi-gpu's list matches too.
	installed := piPackageFiles(t)
	local := localPiPackages(t)
	if names := slices.Sorted(maps.Keys(installed)); !slices.Equal(names, local) {
		t.Errorf("picfg.PackageFiles packages %v, pi-packages %v", names, local)
	}
	for _, name := range local {
		prefix := "pi-packages/" + name + "/"
		var files []string
		for _, path := range gitFiles(t, prefix) {
			if relative := strings.TrimPrefix(path, prefix); !strings.HasPrefix(relative, "test/") {
				files = append(files, relative)
			}
		}
		if want := slices.Sorted(slices.Values(installed[name])); !slices.Equal(files, want) {
			t.Errorf("%s: files %v, picfg.PackageFiles %v", name, files, want)
		}
	}
	gpu := slices.Sorted(slices.Values(stringList(t, loadGoPackage(t, "tools/gpu/internal/install").value(t, "PackageFiles"))))
	if want := slices.Sorted(slices.Values(installed["pi-gpu"])); !slices.Equal(gpu, want) {
		t.Errorf("tools/gpu/internal/install.PackageFiles %v, picfg.PackageFiles[pi-gpu] %v", gpu, want)
	}
}

func TestNoRegistryReleaseReceiptsOrFormerScope(t *testing.T) {
	// Local packages are never published: no release receipts in the tree, and the settings baseline installs none
	// of them from a registry.
	if exists(filepath.Join(repoRoot(t), "dotfiles/pi/package-releases.json")) {
		t.Error("release receipts in the tree")
	}
	local := map[string]bool{}
	for _, path := range glob(t, piPackages(t), "*/package.json") {
		name := readJSONFile(t, path)["name"].(string)
		if !strings.HasPrefix(name, piScope) {
			t.Errorf("%s is outside %s", name, piScope)
		}
		local[strings.TrimPrefix(name, piScope)] = true
	}
	if len(local) == 0 {
		t.Fatal("no local package")
	}
	for _, source := range settingsPackageSources(t, piBaseline(t)) {
		if strings.HasPrefix(source, "npm:") {
			name := strings.TrimPrefix(packageIdentity(source), "npm:")
			if local[name[strings.LastIndex(name, "/")+1:]] {
				t.Errorf("the baseline installs %s from a registry", source)
			}
		}
	}
}

func TestRenderDependenciesAreExactPinsLockedByTheirLockfile(t *testing.T) {
	pkg := filepath.Join(piPackages(t), "pi-render")
	info := readJSONFile(t, filepath.Join(pkg, "package.json"))
	lock := readJSONFile(t, filepath.Join(pkg, "package-lock.json"))
	packages := table(lock, "packages")
	if lock["name"] != info["name"] || table(packages, "")["name"] != info["name"] {
		t.Error("the lock names another package")
	}
	want := map[string]any{"@shikijs/engine-javascript": "4.6.0", "@shikijs/langs": "4.6.0", "@shikijs/primitive": "4.6.0"}
	if !reflect.DeepEqual(info["dependencies"], any(want)) {
		t.Errorf("dependencies: %v", info["dependencies"])
	}
	if !reflect.DeepEqual(info["pi"], any(map[string]any{"extensions": []any{"./index.ts"}})) {
		t.Errorf("pi: %v", info["pi"])
	}
	if lock["lockfileVersion"] != float64(3) || !reflect.DeepEqual(table(packages, "")["dependencies"], info["dependencies"]) {
		t.Error("the lock is no version 3 lock of the manifest's dependencies")
	}
	for name, version := range want {
		if table(packages, "node_modules/"+name)["version"] != version {
			t.Errorf("%s is not locked at %v", name, version)
		}
	}
	for key, value := range packages {
		if key == "" {
			continue
		}
		entry := value.(map[string]any)
		resolved, _ := entry["resolved"].(string)
		integrity, _ := entry["integrity"].(string)
		if entry["license"] != "MIT" || !strings.HasPrefix(resolved, "https://registry.npmjs.org/") ||
			!strings.HasPrefix(integrity, "sha512-") || entry["hasInstallScript"] == true {
			t.Errorf("%s: license %v, resolved %q, integrity %q, install script %v", key, entry["license"], resolved,
				integrity, entry["hasInstallScript"])
		}
	}
	if exists(filepath.Join(pkg, "node_modules")) {
		t.Error("node_modules must never be committed")
	}
}

func TestCoreRegistersBothFormerPackagesEntryPointsInLoadOrder(t *testing.T) {
	// pi-aliases.ts first (#644: the OpenAI subscription aliases, registered and checked in its factory, before Pi is
	// ready), then herdr-lane-wait's entry points, then pi-rex-status's index.ts (now rex-status.ts), as the two loaded.
	core := filepath.Join(piPackages(t), "pi-loomatic-core")
	info := readJSONFile(t, filepath.Join(core, "package.json"))
	want := []string{"./pi-aliases.ts", "./index.ts", "./blocked.ts", "./root-notify.ts", "./lane-guard.ts", "./herdr-status.ts",
		"./background.ts", "./sanitize-context.ts", "./lane-prompt.ts", "./rex-status.ts"}
	if pi := table(info, "pi"); len(pi) != 1 || !slices.Equal(stringList(t, pi["extensions"]), want) {
		t.Errorf("pi: %v", info["pi"])
	}
	entries, err := os.ReadDir(core)
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, entry := range entries {
		if name := entry.Name(); name != "package.json" && name != "test" { // test/: its hermetic tests
			sources = append(sources, name)
		}
	}
	files := slices.Sorted(slices.Values(stringList(t, info["files"])))
	if !slices.Equal(files, sources) {
		t.Errorf("files %v, sources %v", files, sources)
	}
}

func TestGPUKitsShareOneUnpackagedDependencyFreeRunner(t *testing.T) {
	common := filepath.Join(piPackages(t), "pi-gpu")
	// One package: the one /gpu extension and the runner, which is not an extension; every file is installed.
	info := readJSONFile(t, filepath.Join(common, "package.json"))
	if !reflect.DeepEqual(info["pi"], any(map[string]any{"extensions": []any{"./index.ts"}})) {
		t.Errorf("pi: %v", info["pi"])
	}
	var files []string
	for _, path := range walkFiles(t, common, nil) {
		if relative := rel(t, common, path); !strings.HasPrefix(relative, "test/") {
			files = append(files, relative)
		}
	}
	installed := piPackageFiles(t)["pi-gpu"]
	if !slices.Equal(files, slices.Sorted(slices.Values(installed))) {
		t.Errorf("files %v, picfg.PackageFiles %v", files, installed)
	}
	source := readFile(t, filepath.Join(common, "gpu-job.ts"))
	imports := regexp.MustCompile(`(?m)^import (type )?.* from "([^"]+)";$`).FindAllStringSubmatch(source, -1)
	// Pi loads .ts directly: Node built-ins only, plus Pi's own types (erased at load).
	var typed []string
	for _, match := range imports {
		if match[1] != "" {
			typed = append(typed, match[2])
		} else if !strings.HasPrefix(match[2], "node:") {
			t.Errorf("gpu-job.ts imports %s", match[2])
		}
	}
	if slices.Sort(typed); !slices.Equal(slices.Compact(typed), []string{"@earendil-works/pi-coding-agent"}) {
		t.Errorf("type imports: %v", typed)
	}
	packages := piBaseline(t)["packages"].([]any)
	if !slices.ContainsFunc(packages, func(entry any) bool {
		return reflect.DeepEqual(entry, any(map[string]any{"source": "./packages/pi-gpu", "extensions": []any{}}))
	}) {
		t.Error("the baseline does not load pi-gpu without extensions")
	}
	index := readFile(t, filepath.Join(common, "index.ts"))
	if !strings.Contains(index, `from "./gpu-job.ts";`) {
		t.Error("index.ts does not import the runner")
	}
	for _, moved := range []string{"setInterval", `"mux-job"`, "env -i", "MUX_BACKEND", "function active(", "tmux"} {
		if strings.Contains(index, moved) {
			t.Errorf("the extension duplicates the runner's %s", moved)
		}
	}
	// No TypeScript port of the provider logic (D20, #227): the providers are the provider interface's (gpu-provider,
	// tools/gpu/cmd), which the extension only asks.
	_, body, _ := strings.Cut(index, "*/")
	for _, logic := range []string{"colab", "vast", "azure", "--hours", "--yes", "offers", "profiles.json", "T4"} {
		if strings.Contains(body, logic) {
			t.Errorf("index.ts holds provider logic: %s", logic)
		}
	}
	for _, word := range []string{`"describe"`, `"plan"`} {
		if !strings.Contains(index, word) {
			t.Errorf("index.ts does not ask %s", word)
		}
	}
	// The Pi baseline syncs the runner with the kits it serves: picfg.SourceRoots installs every file of
	// PackageFiles under .pi/agent/packages/<package>.
	roots := readRepo(t, "tools/installer/internal/picfg/picfg.go")
	if !strings.Contains(roots, "for _, pkg := range PackageFiles {") ||
		!strings.Contains(roots, `filepath.Join(target, "packages", pkg.Name, name)`) {
		t.Error("picfg.SourceRoots does not install PackageFiles under .pi/agent/packages")
	}
}

func TestNativeDelegationIsOff(t *testing.T) {
	data, _ := json.Marshal(piBaseline(t)["packages"])
	if strings.Contains(string(data), "subagent") {
		t.Error("the Pi baseline loads a subagent package")
	}
}

func TestMemoryIsSkillOnlyAndNotAChildSkill(t *testing.T) {
	pkg := filepath.Join(piPackages(t), "pi-engram-memory")
	info := readJSONFile(t, filepath.Join(pkg, "package.json"))
	if !reflect.DeepEqual(info["pi"], any(map[string]any{"extensions": []any{"./extensions/engram.ts"}})) ||
		!slices.Equal(stringList(t, info["files"]), []string{"extensions", "README.md"}) {
		t.Errorf("pi %v, files %v", info["pi"], info["files"])
	}
	if slices.ContainsFunc(slices.Collect(maps.Keys(info)), func(key string) bool { return key == "bin" || key == "dependencies" }) {
		t.Error("pi-engram-memory has bin or dependencies")
	}
	source := readFile(t, filepath.Join(pkg, "extensions/engram.ts"))
	for _, word := range []string{"registerTool", "session_before_compact"} {
		if strings.Contains(source, word) {
			t.Errorf("engram.ts names %s", word)
		}
	}
	sources := settingsPackageSources(t, piBaseline(t))
	if !slices.Contains(sources, "./packages/pi-engram-memory") || slices.Contains(sources, "./packages/pi-subagent-policy") {
		t.Errorf("the baseline's packages: %v", sources)
	}
	if slices.ContainsFunc(sources, func(source string) bool { return strings.HasPrefix(source, "npm:"+piScope) }) {
		t.Error("the baseline installs a local package from the registry")
	}
	if strings.Contains(readRepo(t, "skills/selection.toml"), "engram-memory") {
		t.Error("skills/selection.toml selects engram-memory")
	}
	if exists(filepath.Join(repoRoot(t), ".pi/skills/engram-pilot/SKILL.md")) {
		t.Error("the engram-pilot skill is back")
	}
}
