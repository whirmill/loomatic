package pkglists_test

// test_package_lists.py (PackageListTableTests and PackageSelectionTests): the one manifest and package-list check:
// the manifest's packages, the Brewfiles, linux-packages.txt, mise.toml with mise.lock and uv-tools.toml hold exactly
// the moved inventory rows. The expected tables are testdata/package_lists.json, a frozen copy of the Python suite's
// literals (PACKAGES, MISE, MISE_URLS, FORMER_SHA256, RETIRED, ...), its fake tools' scripts too; the package steps'
// cases are in app/package_steps_test.go.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// expected is the frozen literals of the Python suite.
func expected(t *testing.T) *py.Object {
	t.Helper()
	data, err := os.ReadFile("testdata/package_lists.json")
	if err != nil {
		t.Fatal(err)
	}
	value, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return py.Dict(value)
}

func repo(t *testing.T) string {
	t.Helper()
	root, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func loadManifest(t *testing.T, root string) *py.Object {
	t.Helper()
	data, err := app.LoadManifest(filepath.Join(root, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readTOML(t *testing.T, path string) *py.Object {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s is missing", path)
	}
	value, err := py.LoadsTOML(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// entries is a list file's entries, comments and blank lines dropped.
func entries(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s is missing", path)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if text := strings.TrimSpace(strings.SplitN(line, "#", 2)[0]); text != "" {
			out = append(out, text)
		}
	}
	return out
}

func strs(value any) []string {
	names, _ := py.StringList(value)
	return names
}

func components(data *py.Object) *py.Object { return py.Dict(data.Value("components")) }

func TestTheManifestAndTheListsHoldExactlyTheMovedRows(t *testing.T) {
	root, want := repo(t), expected(t)
	data := loadManifest(t, root)
	if problems := manifest.Validate(data); len(problems) != 0 {
		t.Fatalf("manifest: %v", problems)
	}
	declared, implies := py.NewObject(), py.NewObject()
	for _, name := range components(data).Keys() {
		config := py.Dict(components(data).Value(name))
		if py.Truthy(config.Value("packages")) {
			declared.Set(name, config.Value("packages"))
		}
		if config.Has("implies") {
			implies.Set(name, config.Value("implies"))
		}
	}
	if !py.Equal(declared, want.Value("PACKAGES")) {
		t.Errorf("packages %s", py.MustDumps(declared, py.DumpOptions{}))
	}
	dependencies := py.Dict(want.Value("COMPONENT_DEPENDENCIES"))
	for _, name := range dependencies.Keys() {
		if got := py.Dict(components(data).Value(name)).Value("dependencies"); !py.Equal(got, dependencies.Value(name)) {
			t.Errorf("%s dependencies %v", name, got)
		}
	}
	if !py.Equal(implies, want.Value("IMPLIES")) {
		t.Errorf("implies %s", py.MustDumps(implies, py.DumpOptions{}))
	}
	brew := py.Dict(want.Value("BREW"))
	for _, relative := range brew.Keys() {
		if got := entries(t, filepath.Join(root, relative)); !slices.Equal(got, strs(brew.Value(relative))) {
			t.Errorf("%s: %v", relative, got)
		}
	}
	if got := entries(t, filepath.Join(root, "installer/linux-packages.txt")); !slices.Equal(got, strs(want.Value("DISTRO"))) {
		t.Errorf("linux-packages.txt: %v", got)
	}
	if got := readTOML(t, filepath.Join(root, "installer/mise.toml")); !py.Equal(got, py.NewObject("tools", want.Value("MISE"))) {
		t.Errorf("mise.toml differs: %s", py.MustDumps(got, py.DumpOptions{}))
	}
	if got := readTOML(t, filepath.Join(root, "installer/uv-tools.toml")); !py.Equal(got, py.NewObject("tools", want.Value("UV"))) {
		t.Errorf("uv-tools.toml differs: %s", py.MustDumps(got, py.DumpOptions{}))
	}
	// The install code of a moved row left with it, and the dependency engine with the last of them (#239).
	if data.Has("dependencies") || data.Has("aliases") || py.Dict(data.Value("defaults")).Has("dependencies") {
		t.Error("a dependency table, alias or default dependency is left")
	}
	defaults := py.Dict(py.Get(data.Value("defaults"), "components"))
	for _, name := range strs(want.Value("OPT_IN")) {
		for _, platform := range defaults.Keys() {
			if slices.Contains(strs(defaults.Value(platform)), name) {
				t.Errorf("%s is a %s default", name, platform)
			}
		}
	}
	defaultPackages := py.Dict(want.Value("DEFAULT_PACKAGE_COMPONENTS"))
	for _, name := range defaultPackages.Keys() {
		for _, platform := range strs(defaultPackages.Value(name)) {
			if !slices.Contains(strs(defaults.Value(platform)), name) {
				t.Errorf("%s is no %s default", name, platform)
			}
		}
	}
	// A retired name maps to the components now carrying it.
	retired := py.Dict(want.Value("RETIRED"))
	if !py.Equal(py.Get(data.Value("retired"), "dependencies"), retired) {
		t.Errorf("retired %s", py.MustDumps(py.Get(data.Value("retired"), "dependencies"), py.DumpOptions{}))
	}
	for _, name := range retired.Keys() {
		for _, component := range strs(retired.Value(name)) {
			if !components(data).Has(component) {
				t.Errorf("%s: %s is no component", name, component)
			}
		}
	}
	// One line per key, sorted: each group's pull request adds its own lines (merges stay line-local).
	text, _ := os.ReadFile(filepath.Join(root, "installer/manifest.toml"))
	_, after, _ := strings.Cut(string(text), "[retired.dependencies]\n")
	block, _, _ := strings.Cut(after, "\n\n")
	var keys []string
	for _, line := range strings.Split(block, "\n") {
		keys = append(keys, strings.SplitN(line, " = ", 2)[0])
	}
	sortedKeys := slices.Clone(retired.Keys())
	sort.Strings(sortedKeys)
	if !slices.Equal(keys, sortedKeys) {
		t.Errorf("[retired.dependencies]: one line per key, sorted: %v", keys)
	}
	if problems := pkglists.Problems(pkglists.Load(root), data); len(problems) != 0 {
		t.Errorf("problems %v", problems)
	}
}

// The two writers of ~/.local/bin/rex never meet: the shim syncs on darwin only, the server binary installs on Linux
// only; Rex.app's cask is macOS's only.
func TestTheRexServerAndTheRexShimNeverShareAPlatform(t *testing.T) {
	root := repo(t)
	data := loadManifest(t, root)
	var shim []any
	for _, item := range py.Iter(py.Dict(components(data).Value("rex")).Value("sync_roots")) {
		if py.Get(item, "target") == "~/.local/bin/rex" {
			shim = append(shim, py.GetOr(py.Dict(item), "platform", nil))
		}
		if py.GetOr(py.Dict(item), "platform", nil) != "darwin" {
			t.Error("a rex sync root installs on Linux")
		}
	}
	if !py.Equal(shim, []any{"darwin"}) {
		t.Errorf("shim %v", shim)
	}
	if got := py.GetOr(py.Dict(py.GetOr(py.Dict(readTOML(t, filepath.Join(root, "installer/mise.toml")).Value("tools")), "http:rex", py.NewObject())), "os", nil); !py.Equal(got, []any{"linux"}) {
		t.Errorf("http:rex os %v", got)
	}
	loaded := pkglists.Load(root)
	// On macOS, rex-app-settings is a Go command (#308): the go key and mise come with it.
	for platform, want := range map[string]map[string][]string{
		"darwin": {"brew": {"rex-app", "mise"}, "distro": nil, "mise": {"go"}, "uv": nil},
		"linux":  {"brew": nil, "distro": {"mise"}, "mise": {"http:rex"}, "uv": nil},
	} {
		got := pkglists.Selection(loaded, data, []string{"rex"}, platform)
		for _, source := range pkglists.Order {
			if !slices.Equal(got[source], want[source]) {
				t.Errorf("%s %s: %v", platform, source, got[source])
			}
		}
	}
}

// #262: the full profile's antidote and the access-only profile's pinned checkout are one release.
func TestMisesAntidoteIsTheTagOfTheAccessOnlyCheckout(t *testing.T) {
	root := repo(t)
	antidote, ok := py.Dict(readTOML(t, filepath.Join(root, "installer/mise.toml")).Value("tools")).Value(app.MiseAntidote).(*py.Object)
	if !ok || app.MiseAntidote != "http:antidote" {
		t.Fatal("installer/mise.toml has no http:antidote")
	}
	if app.AntidoteVersion != "v"+py.Str(antidote.Value("version")) || app.AntidoteCommit != "db7fc72fe4def06248893584f43857c0858a7a3e" {
		t.Errorf("version %s commit %s", app.AntidoteVersion, app.AntidoteCommit)
	}
	platforms := py.Dict(antidote.Value("platforms"))
	for _, platform := range platforms.Keys() {
		if url := py.Get(platforms.Value(platform), "url"); url != "https://github.com/mattmc3/antidote/archive/refs/tags/"+app.AntidoteVersion+".tar.gz" {
			t.Errorf("%s url %v", platform, url)
		}
	}
}

// The system copies' report runs for FormerSystemKeys (#249): a renamed or removed mise.toml key would silently drop
// its tool's report.
func TestTheFormerSystemKeysAreMiseTomlKeys(t *testing.T) {
	tools := py.Dict(readTOML(t, filepath.Join(repo(t), "installer/mise.toml")).Value("tools"))
	for _, key := range app.FormerSystemKeys {
		if !tools.Has(key) {
			t.Errorf("%s is no mise.toml key", key)
		}
	}
}

func version(value any) string {
	if object, ok := value.(*py.Object); ok {
		return py.Str(object.Value("version"))
	}
	return py.Str(value)
}

var sha256Checksum = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func TestTheMiseLockIsReadableByTheOldestMiseAndCoversEveryPlatform(t *testing.T) {
	root, want := repo(t), expected(t)
	installer := filepath.Join(root, "installer")
	lock := readTOML(t, filepath.Join(installer, "mise.lock"))
	// mise 2026.11.8 reads lockfile format 4 at most: never mise lock --upgrade.
	if number, ok := lock.Value("lockfile_version").(int64); !ok || number > 4 {
		t.Errorf("lockfile_version %v", lock.Value("lockfile_version"))
	}
	mise, urls, sidecars := py.Dict(want.Value("MISE")), py.Dict(want.Value("MISE_URLS")), py.Dict(want.Value("NPM_SIDECARS"))
	former := py.Dict(want.Value("FORMER_SHA256"))
	goKeys := strs(want.Value("GO_KEYS"))
	covered := append(append(slices.Clone(urls.Keys()), sidecars.Keys()...), goKeys...)
	if !slices.Equal(slices.Sorted(slices.Values(covered)), slices.Sorted(slices.Values(mise.Keys()))) {
		t.Errorf("covered %v", covered)
	}
	tools := py.Dict(lock.Value("tools"))
	for _, key := range mise.Keys() {
		value := mise.Value(key)
		pinned := version(value)
		var locked []*py.Object
		for _, entry := range py.Iter(tools.Value(key)) {
			if py.Get(entry, "version") == pinned {
				locked = append(locked, py.Dict(entry))
			}
		}
		if len(locked) != 1 {
			t.Errorf("%s locked %d times", key, len(locked))
			continue
		}
		entry := locked[0]
		if sidecars.Has(key) {
			// The aube sidecar: the package's exact pin and its whole graph, committed beside mise.lock.
			path := py.Str(sidecars.Value(key))
			if py.Get(entry.Value("aube"), "path") != path || !sha256Checksum.MatchString(py.Str(py.Get(entry.Value("aube"), "digest"))) {
				t.Errorf("%s aube %v", key, entry.Value("aube"))
			}
			packageJSON, _ := os.ReadFile(filepath.Join(installer, path, "package.json"))
			parsed, _ := py.Loads(string(packageJSON))
			if !py.Equal(py.Get(parsed, "dependencies"), py.NewObject(key[4:], pinned)) {
				t.Errorf("%s sidecar dependencies %v", key, py.Get(parsed, "dependencies"))
			}
			graph, _ := os.ReadFile(filepath.Join(installer, path, "aube-lock.yaml"))
			if !regexp.MustCompile(`(?m)^  '?` + regexp.QuoteMeta(key[4:]+"@"+pinned) + `'?:$`).Match(graph) {
				t.Errorf("%s sidecar graph lacks its root", key)
			}
			continue
		}
		if slices.Contains(goKeys, key) {
			if entry.Has("platforms.linux-x64") { // Go's checksum database, not a download
				t.Errorf("%s has a download", key)
			}
			continue
		}
		// A key limited to some systems is locked for exactly their platforms.
		var systems []string
		if object, ok := value.(*py.Object); ok {
			systems = strs(object.Value("os"))
		}
		var platforms, lockedPlatforms []string
		for _, platform := range strs(want.Value("LOCK_PLATFORMS")) {
			if len(systems) == 0 || slices.Contains(systems, strings.Split(platform, "-")[0]) {
				platforms = append(platforms, "platforms."+platform)
			}
		}
		for _, name := range entry.Keys() {
			if strings.HasPrefix(name, "platforms.") {
				lockedPlatforms = append(lockedPlatforms, name)
			}
		}
		sort.Strings(lockedPlatforms)
		if !slices.Equal(lockedPlatforms, platforms) {
			t.Errorf("%s platforms %v, want %v", key, lockedPlatforms, platforms)
		}
		for _, name := range platforms {
			platform := strings.TrimPrefix(name, "platforms.")
			download := py.Dict(py.GetOr(entry, name, py.NewObject()))
			checksum, url := py.Str(py.GetOr(download, "checksum", "")), py.Str(py.GetOr(download, "url", ""))
			if !sha256Checksum.MatchString(checksum) || !strings.HasPrefix(url, py.Str(urls.Value(key))) {
				t.Errorf("%s %s: %s %s", key, platform, checksum, url)
			}
			if pins, ok := former.Value(key).(*py.Object); ok && pins.Has(platform) {
				formerValue := pins.Value(platform)
				expect := "sha256:" + py.Str(formerValue)
				if object, ok := formerValue.(*py.Object); ok {
					expect = py.Str(object.Value("checksum"))
				}
				if checksum != expect {
					t.Errorf("%s %s checksum %s, the former %s", key, platform, checksum, expect)
				}
			}
		}
		if strings.HasPrefix(key, "http:") {
			// F4: the lock holds mise.toml's own url per platform, and the rename (agy) it installs under, if any.
			object := py.Dict(value)
			var options any
			if object.Has("rename_exe") {
				options = py.NewObject("rename_exe", object.Value("rename_exe"))
			}
			if !py.Equal(py.GetOr(entry, "options", nil), options) {
				t.Errorf("%s options %v", key, entry.Value("options"))
			}
			for _, name := range platforms {
				platform := strings.TrimPrefix(name, "platforms.")
				if py.Get(entry.Value(name), "url") != py.Get(py.Get(object.Value("platforms"), platform), "url") {
					t.Errorf("%s %s url", key, platform)
				}
			}
		}
	}
	// Every committed sidecar belongs to a key.
	found, _ := filepath.Glob(filepath.Join(installer, ".mise/locks/*/*"))
	var relative []string
	for _, path := range found {
		name, _ := filepath.Rel(installer, path)
		relative = append(relative, name)
	}
	var sidecarPaths []string
	for _, key := range sidecars.Keys() {
		sidecarPaths = append(sidecarPaths, py.Str(sidecars.Value(key)))
	}
	if !slices.Equal(slices.Sorted(slices.Values(relative)), slices.Sorted(slices.Values(sidecarPaths))) {
		t.Errorf("sidecars %v", relative)
	}
}

func issuesContain(issues []string, part string) bool {
	return slices.ContainsFunc(issues, func(issue string) bool { return strings.Contains(issue, part) })
}

func TestARetiredDependencyMapsOnlyToComponentsAndIsNoCurrentName(t *testing.T) {
	root := repo(t)
	data := loadManifest(t, root)
	if !py.Dict(py.GetOr(data, "retired", py.NewObject())).Has("dependencies") {
		t.Fatal("installer/manifest.toml has no [retired.dependencies]")
	}
	// A current dependency or alias under a retired name cannot happen any more: the tables are refused whole (#239).
	for expected, mutate := range map[string]func(*py.Object){
		"retired.dependencies.kubectl must list the component names": func(broken *py.Object) {
			py.Dict(py.Get(broken.Value("retired"), "dependencies")).Set("kubectl", []any{"kubectl"})
		},
		"retired.dependencies.helm must list the component names": func(broken *py.Object) {
			py.Dict(py.Get(broken.Value("retired"), "dependencies")).Set("helm", "kubernetes-azure")
		},
		"retired must hold only a dependencies table": func(broken *py.Object) {
			py.Dict(broken.Value("retired")).Set("components", py.NewObject())
		},
	} {
		broken := loadManifest(t, root)
		mutate(broken)
		if issues := manifest.Validate(broken); !issuesContain(issues, expected) {
			t.Errorf("%s: %v", expected, issues)
		}
	}
	if issues := manifest.Validate(data); len(issues) != 0 {
		t.Errorf("issues %v", issues)
	}
}

// Every npm: key runs on mise's node, which mise must install first: a component naming one names node too. node is a
// core tool, the one bare key allowed.
func TestAComponentNamingNpmKeysNamesNodeAndNodeIsMisesCoreTool(t *testing.T) {
	root := repo(t)
	data := loadManifest(t, root)
	loaded := pkglists.Load(root)
	if problems := pkglists.Problems(loaded, data); len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	for _, name := range []string{"nvim", "lsp-extra", "pi", "browser-debug"} {
		broken := py.DeepCopy(data).(*py.Object)
		packages := py.Dict(py.Get(components(broken).Value(name), "packages"))
		keys := strs(packages.Value("mise"))
		if !slices.Contains(keys, "node") {
			t.Errorf("%s names no node beside its npm: keys", name)
			continue
		}
		var kept []any
		for _, key := range keys {
			if key != "node" {
				kept = append(kept, key)
			}
		}
		packages.Set("mise", kept)
		if problems := pkglists.Problems(loaded, broken); !slices.Contains(problems, "components."+name+".packages.mise names npm: keys "+
			"without node, which runs them and mise installs first") {
			t.Errorf("%s: %v", name, problems)
		}
	}
	loaded.Mise.Set("kubectl", py.NewObject("version", "1.37.4"))
	if !issuesContain(pkglists.Problems(loaded, data), "kubectl must name its backend") {
		t.Error("a bare key was accepted")
	}
}

func TestImpliesNamesOtherComponentsOnly(t *testing.T) {
	root := repo(t)
	for _, value := range []any{[]any{"no-such-component"}, []any{"claude"}, []any{}, "agent-shell"} {
		broken := loadManifest(t, root)
		py.Dict(components(broken).Value("claude")).Set("implies", value)
		if !slices.Contains(manifest.Validate(broken), "components.claude.implies must be a non-empty list of other components") {
			t.Errorf("%v: %v", value, manifest.Validate(broken))
		}
	}
}

// A configuration-only sync keeps a dependencies-kind component the home lacks out of the record; a file-syncing one
// would be synced and recorded there.
func TestImpliesNamesDependenciesKindComponentsOnly(t *testing.T) {
	root := repo(t)
	for _, target := range []string{"posting", "nvim", "codex"} {
		broken := loadManifest(t, root)
		py.Dict(components(broken).Value("claude")).Set("implies", []any{"agent-shell", target})
		if !slices.Contains(manifest.Validate(broken), "components.claude.implies must name dependencies-kind components only") {
			t.Errorf("%s: %v", target, manifest.Validate(broken))
		}
	}
}

func TestImpliesRefusesACycleThroughOtherComponents(t *testing.T) {
	root := repo(t)
	for _, cycle := range [][]string{{"agent-shell", "lazydocker"}, {"agent-shell", "lazydocker", "toolkit"}} {
		broken := loadManifest(t, root)
		for index, name := range cycle {
			py.Dict(components(broken).Value(name)).Set("implies", []any{cycle[(index+1)%len(cycle)]})
		}
		if !slices.ContainsFunc(manifest.Validate(broken), func(issue string) bool { return strings.HasSuffix(issue, ".implies forms a cycle") }) {
			t.Errorf("%v: %v", cycle, manifest.Validate(broken))
		}
		py.Dict(components(broken).Value(cycle[len(cycle)-1])).Delete("implies") // the same chain, open: no cycle
		if issues := manifest.Validate(broken); len(issues) != 0 {
			t.Errorf("%v open: %v", cycle, issues)
		}
	}
}

func TestInconsistentListsAreProblems(t *testing.T) {
	root, want := repo(t), expected(t)
	data := loadManifest(t, root)
	cutoff := py.Str(want.Value("CUTOFF"))
	lockFormat := "lockfile_version must be an integer from 1 to 4"
	lazydocker := `"aqua:jesseduffield/lazydocker" = "0.25.2"`
	type change struct {
		expected, relative, old string
		new                     *string
	}
	text := func(value string) *string { return &value }
	for _, item := range []change{
		{lockFormat, "installer/mise.lock", "lockfile_version = 4", text("lockfile_version = 5")},
		{lockFormat, "installer/mise.lock", "lockfile_version = 4", text("lockfile_version = true")},
		{lockFormat, "installer/mise.lock", "lockfile_version = 4", text("lockfile_version = 0")},
		{"belongs to no component's packages", "installer/linux-packages.txt", "\nmise\n", text("\nmise\nhtop\n")},
		{"never a registry short name", "installer/mise.toml", `"aqua:jesseduffield/lazydocker"`, text(`"lazydocker"`)},
		// A release named by its full date is an exact pin (marksman's, #249); a partial date or latest is not.
		{"marksman must pin an exact version, not '2026-02'", "installer/mise.toml",
			`"aqua:artempyanykh/marksman" = "2026-02-08"`, text(`"aqua:artempyanykh/marksman" = "2026-02"`)},
		{"marksman must pin an exact version, not 'latest'", "installer/mise.toml",
			`"aqua:artempyanykh/marksman" = "2026-02-08"`, text(`"aqua:artempyanykh/marksman" = "latest"`)},
		// mise's name is macos: darwin would match no platform and skip every checksum check.
		{"os names darwin", "installer/mise.toml", lazydocker,
			text(`"aqua:jesseduffield/lazydocker" = { version = "0.25.2", os = ["linux", "darwin"] }`)},
		{"tools.posting.package must be", "installer/uv-tools.toml", "posting==2.11.1", text("posting>=2.11.1")},
		{"tools.posting.exclude-newer", "installer/uv-tools.toml", `exclude-newer = "` + cutoff + "\"\n\n",
			text("exclude-newer = \"yesterday\"\n\n")},
		{"no sha256 checksum for linux-x64", "installer/mise.lock", `checksum = "sha256:0d9dbfc2`, text(`checksum = "md5:0d9dbfc2`)},
		// An npm: key keeps its cutoff and its aube sidecar (F6); a go: key needs no download checksum.
		{"npm:basedpyright must set minimum_release_age", "installer/mise.toml",
			`"npm:basedpyright" = { version = "1.39.9", minimum_release_age = "2026-06-28T00:00:00Z" }`, text(`"npm:basedpyright" = "1.39.9"`)},
		{"npm:basedpyright 1.39.9 has no aube sidecar", "installer/mise.lock",
			`aube = { path = ".mise/locks/npm-basedpyright/1.39.9", digest = "sha256:`,
			text(`aube = { path = ".mise/locks/npm-basedpyright/1.39.9", digest = "md5:`)},
		{"must be a .mise/locks directory", "installer/mise.lock", `path = ".mise/locks/npm-basedpyright/`, text(`path = "../npm-basedpyright/`)},
		{"sidecar .mise/locks/npm-basedpyright/1.39.9 lacks aube-lock.yaml",
			"installer/.mise/locks/npm-basedpyright/1.39.9/aube-lock.yaml", "lockfileVersion", nil},
		{"go:golang.org/x/tools/gopls 0.25.0 must be locked exactly once", "installer/mise.lock",
			"[[tools.\"go:golang.org/x/tools/gopls\"]]\nversion = \"0.25.0\"", text("[[tools.\"go:golang.org/x/tools/gopls\"]]\nversion = \"0.24.0\"")},
	} {
		copyRoot := t.TempDir()
		for _, name := range []string{"Brewfile", "Brewfile.optional", "linux-packages.txt", "mise.toml", "mise.lock", "uv-tools.toml"} {
			data, err := os.ReadFile(filepath.Join(root, "installer", name))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(copyRoot, "installer"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(copyRoot, "installer", name), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if out, err := exec.Command("cp", "-R", filepath.Join(root, "installer/.mise"), filepath.Join(copyRoot, "installer/.mise")).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if problems := pkglists.Problems(pkglists.Load(copyRoot), data); len(problems) != 0 { // the copy itself is consistent
			t.Fatalf("copy problems %v", problems)
		}
		path := filepath.Join(copyRoot, item.relative)
		content, _ := os.ReadFile(path)
		if !strings.Contains(string(content), item.old) {
			t.Fatalf("%s lacks %q", item.relative, item.old)
		}
		if item.new == nil {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte(strings.Replace(string(content), item.old, *item.new, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if problems := pkglists.Problems(pkglists.Load(copyRoot), data); !issuesContain(problems, item.expected) {
			t.Errorf("%s: %v", item.expected, problems)
		}
	}
}

func expectSelection(t *testing.T, got map[string][]string, want map[string][]string, label string) {
	t.Helper()
	for _, source := range pkglists.Order {
		if !slices.Equal(got[source], want[source]) {
			t.Errorf("%s %s: %v, want %v", label, source, got[source], want[source])
		}
	}
}

func TestEntriesFollowThePlatform(t *testing.T) {
	root, want := repo(t), expected(t)
	a, err := app.New(root, t.TempDir(), loadManifest(t, root), true, app.Deps{Stdout: io_discard{}, Stderr: io_discard{}})
	if err != nil {
		t.Fatal(err)
	}
	// uv for the uv tools: mise's on both platforms (F12, #249), mise itself the distro's or the Brewfile's.
	for platform, expect := range map[string]map[string][]string{
		"linux":  {"distro": {"mise"}, "mise": {"aqua:astral-sh/uv", "aqua:jesseduffield/lazydocker"}, "uv": {"harlequin", "posting"}},
		"darwin": {"brew": {"mise"}, "mise": {"aqua:astral-sh/uv", "aqua:jesseduffield/lazydocker"}, "uv": {"harlequin", "posting"}},
	} {
		a.Platform.Key = platform
		expectSelection(t, a.PackageSelection([]string{"posting", "lazydocker", "harlequin", "ssh"}), expect, platform)
	}
	// Each list's entries once, by component name: kubernetes-azure's mise keys and mise itself.
	a.Platform.Key = "darwin"
	kubernetes := strs(py.Get(py.Get(want.Value("PACKAGES"), "kubernetes-azure"), "mise"))
	expectSelection(t, a.PackageSelection([]string{"lazydocker", "kubernetes-azure"}), map[string][]string{"brew": {"mise"},
		"uv": {"azure-cli"}, "mise": append(kubernetes, "aqua:jesseduffield/lazydocker")}, "kubernetes-azure")
	expectSelection(t, a.PackageSelection([]string{"ssh"}), map[string][]string{}, "ssh")
	// git and zsh (rows 20 and 21): the Brewfile's on macOS, the distro's on Linux; antidote from mise on both (#262).
	// git's go sync root (forge-task, #307) implies the pinned Go and mise, right after git's own entries.
	expectSelection(t, a.PackageSelection([]string{"git", "zsh"}), map[string][]string{"brew": {"git", "mise", "zsh"},
		"mise": {"go", "http:antidote"}}, "darwin git zsh")
	a.Platform.Key = "linux"
	expectSelection(t, a.PackageSelection([]string{"git", "zsh"}), map[string][]string{"distro": {"git", "mise", "zsh"},
		"mise": {"go", "http:antidote"}}, "linux git zsh")
}

type io_discard struct{}

func (io_discard) Write(data []byte) (int, error) { return len(data), nil }
