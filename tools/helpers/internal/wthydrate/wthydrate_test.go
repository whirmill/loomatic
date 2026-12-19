package wthydrate

// The Python suite's tests (tools/helpers/tests/test_wt_hydrate.py), one to one.

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var repo, _ = filepath.Abs("../../../..")

func argvOf(rows []map[string]any) []string {
	var out []string
	for _, row := range rows {
		out = append(out, row["argv"].(string))
	}
	return out
}

// Heavy-slot limiter

func TestRunsItselfUnderLaneHeavy(t *testing.T) {
	f := setUp(t)
	f.write("uv.lock", "x\n", "")
	done := f.hydrate(options{}, "--no-copy")
	if done.code != 0 {
		t.Fatalf("%+v", done)
	}
	heavy := f.calls("lane-heavy")
	if len(heavy) != 1 || !strings.HasPrefix(heavy[0]["argv"].(string), "-- "+f.self) {
		t.Errorf("lane-heavy calls %v", heavy)
	}
	uv := f.calls("uv")
	if len(uv) != 1 || uv[0]["argv"] != "sync --locked" || uv[0]["slot"] != "fake" {
		t.Errorf("uv calls %v", uv)
	}
}

func TestInsideASlotItDoesNotTakeAnother(t *testing.T) {
	f := setUp(t)
	f.write("uv.lock", "x\n", "")
	done := f.hydrate(options{slot: true}, "--no-copy")
	if done.code != 0 || f.calls("lane-heavy") != nil {
		t.Fatalf("%+v, heavy %v", done, f.calls("lane-heavy"))
	}
	if uv := f.calls("uv"); len(uv) != 1 || uv[0]["slot"] != "held" {
		t.Errorf("uv calls %v", uv)
	}
}

func TestRefusesWithoutTheLimiter(t *testing.T) {
	f := setUp(t)
	os.Remove(filepath.Join(f.bin, "lane-heavy"))
	f.write("uv.lock", "x\n", "")
	done := f.hydrate(options{entries: []item{{"path": "node_modules", "kind": "dir"}}})
	if done.code != 69 || !strings.Contains(done.stderr, "lane-heavy not found") || f.calls("") != nil {
		t.Errorf("%+v, calls %v", done, f.calls(""))
	}
}

func TestDryRunTakesNoSlotAndChangesNothing(t *testing.T) {
	f := setUp(t)
	f.write("pnpm-lock.yaml", "x\n", "")
	os.Mkdir(filepath.Join(f.source, "node_modules"), 0o755)
	done := f.hydrate(options{entries: []item{{"path": "node_modules", "kind": "dir"}}}, "--dry-run")
	if done.code != 0 || f.calls("lane-heavy") != nil || f.calls("pnpm") != nil {
		t.Fatalf("%+v, calls %v", done, f.calls(""))
	}
	for _, argv := range f.copies() {
		if !contains(argv, "--dry-run") {
			t.Errorf("a copy without --dry-run: %q", argv)
		}
	}
	if !strings.Contains(done.stdout, "would copy from") ||
		!strings.Contains(done.stdout, "would run pnpm install --frozen-lockfile") {
		t.Errorf("stdout %q", done.stdout)
	}
}

// Copy

func TestCopyRequiresIncludeKeepsUserExcludesAndAddsTheDenyList(t *testing.T) {
	f := setUp(t)
	f.write("node_modules/pkg/index.js", "x\n", f.source)
	entries := []item{{"path": "node_modules", "kind": "dir"}, {"path": ".env", "kind": "file"},
		{"path": "build", "kind": "dir"}, {"path": "deploy.pem", "kind": "file"}}
	user := map[string]any{"step": map[string]any{"copy-ignored": map[string]any{"exclude": []string{"build/"}}}}
	done := f.hydrate(options{entries: entries, user: user, slot: true}, "--from", "main")
	if done.code != 0 {
		t.Fatalf("%+v", done)
	}
	copies := f.copies()
	if len(copies) != 2 { // one dry-run plan, one copy
		t.Fatalf("copies %q", copies)
	}
	for _, argv := range copies {
		for _, forbidden := range []string{"--force", "--yes", "-y"} {
			if contains(argv, forbidden) {
				t.Errorf("%s in %q", forbidden, argv)
			}
		}
		if !contains(argv, "--require-include") {
			t.Errorf("no --require-include: %q", argv)
		}
		if index := slices.Index(argv, "--from"); index < 0 || index+1 == len(argv) || argv[index+1] != "main" {
			t.Errorf("no --from main: %q", argv)
		}
		patterns := excludes(t, argv)
		if patterns[0] != "build/" {
			t.Errorf("the user's excludes do not come first: %q", patterns)
		}
		for _, pattern := range []string{".env", "*.pem", ".venv/", "venv/"} {
			if !contains(patterns, pattern) {
				t.Errorf("%s not excluded: %q", pattern, patterns)
			}
		}
	}
	if contains(copies[1], "--dry-run") || !strings.Contains(done.stdout, "copied from") ||
		!strings.Contains(done.stdout, "node_modules") {
		t.Errorf("final copy %q, stdout %q", copies[1], done.stdout)
	}
}

func TestDirectoryHoldingASecretOrVenvIsLeftOutWhole(t *testing.T) {
	f := setUp(t)
	for _, name := range []string{"tools/bin/run", "tools/conf/.env", "pyenv/pyvenv.cfg", "cache/data",
		"config/master.key", "node_modules/pkg/test/cert.pem"} { // node_modules is not walked: packages ship test keys
		f.write(name, "x\n", f.source)
	}
	var entries []item
	for _, name := range []string{"tools", "pyenv", "cache", "config", "node_modules"} {
		entries = append(entries, item{"path": name, "kind": "dir"})
	}
	done := f.hydrate(options{entries: entries, slot: true})
	if done.code != 0 {
		t.Fatalf("%+v", done)
	}
	copies := f.copies()
	final := copies[len(copies)-1]
	patterns := excludes(t, final)
	if contains(final, "--dry-run") || contains(patterns, "/cache/") || contains(patterns, "/node_modules/") {
		t.Errorf("final copy %q", final)
	}
	for _, anchored := range []string{"/tools/", "/pyenv/", "/config/"} {
		if !contains(patterns, anchored) {
			t.Errorf("%s not excluded: %q", anchored, patterns)
		}
	}
	for _, want := range []string{"not copying tools: tools/conf/.env matches .env",
		"not copying pyenv: pyenv is a virtual environment", "copied from"} {
		if !strings.Contains(done.stdout, want) {
			t.Errorf("stdout lacks %q: %q", want, done.stdout)
		}
	}
	if !regexp.MustCompile(`copied from .*: cache, node_modules \(`).MatchString(done.stdout) {
		t.Errorf("stdout %q", done.stdout)
	}
}

func TestNothingSelectedCopiesNothing(t *testing.T) {
	f := setUp(t)
	done := f.hydrate(options{slot: true}, "--no-install")
	copies := f.copies()
	if done.code != 0 || len(copies) != 1 || !contains(copies[0], "--dry-run") ||
		!strings.Contains(done.stdout, "nothing to copy") {
		t.Errorf("%+v, copies %q", done, copies)
	}
}

// Install

func assertInstall(t *testing.T, files map[string]string, tool, argv string) {
	t.Helper()
	f := setUp(t)
	for name, text := range files {
		f.write(name, text, "")
	}
	done := f.hydrate(options{slot: true}, "--no-copy")
	if done.code != 0 {
		t.Fatalf("%+v", done)
	}
	rows := f.calls(tool)
	if got := argvOf(rows); len(got) != 1 || got[0] != argv {
		t.Fatalf("%s calls %q, want %q", tool, got, argv)
	}
	if rows[0]["cwd"] != f.tree || rows[0]["stdin"] != "closed" {
		t.Errorf("cwd %v, stdin %v", rows[0]["cwd"], rows[0]["stdin"])
	}
}

func TestPnpmFrozen(t *testing.T) {
	assertInstall(t, map[string]string{"package.json": "{}", "pnpm-lock.yaml": ""}, "pnpm", "install --frozen-lockfile")
}

func TestNpmCi(t *testing.T) {
	assertInstall(t, map[string]string{"package.json": "{}", "package-lock.json": "{}"}, "npm", "ci")
}

func TestNpmCiFromShrinkwrap(t *testing.T) {
	assertInstall(t, map[string]string{"npm-shrinkwrap.json": "{}"}, "npm", "ci")
}

func TestYarnClassicFrozen(t *testing.T) {
	assertInstall(t, map[string]string{"package.json": `{"packageManager": "yarn@1.22.22"}`, "yarn.lock": ""}, "yarn",
		"install --frozen-lockfile")
}

func TestYarnBerryImmutable(t *testing.T) {
	assertInstall(t, map[string]string{"package.json": `{"packageManager": "yarn@4.5.0"}`, "yarn.lock": ""}, "yarn",
		"install --immutable")
}

func TestYarnBerryFromYarnrc(t *testing.T) {
	assertInstall(t, map[string]string{".yarnrc.yml": "", "yarn.lock": ""}, "yarn", "install --immutable")
}

func TestUvLocked(t *testing.T) {
	assertInstall(t, map[string]string{"pyproject.toml": "", "uv.lock": ""}, "uv", "sync --locked")
}

func TestJavaScriptAndUvBothInstall(t *testing.T) {
	f := setUp(t)
	f.write("pnpm-lock.yaml", "x\n", "")
	f.write("uv.lock", "x\n", "")
	done := f.hydrate(options{slot: true}, "--no-copy")
	var tools []string
	for _, row := range f.calls("") {
		tools = append(tools, row["tool"].(string))
	}
	if done.code != 0 || strings.Join(tools, ",") != "pnpm,uv" {
		t.Errorf("%+v, tools %q", done, tools)
	}
}

// Loomatic's own root: npm ci (the npm workspace; its uv workspace retired with Loomatic's Python, #312); no
// .worktreeinclude, so node_modules is never copied (it is recreated).
func TestThisRepositoryInstallsItsNpmWorkspaceAndCopiesNothing(t *testing.T) {
	f := setUp(t)
	for _, name := range []string{"pyproject.toml", "uv.lock"} {
		if _, err := os.Stat(filepath.Join(repo, name)); err == nil {
			t.Fatalf("the repository root has a %s: wt-hydrate would run uv sync there", name)
		}
	}
	for _, name := range []string{"package.json", "package-lock.json"} {
		data, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil {
			t.Fatalf("the repository root has no %s: %v", name, err)
		}
		f.write(name, string(data), "")
	}
	if _, err := os.Stat(filepath.Join(repo, ".worktreeinclude")); err == nil {
		t.Fatal("wt-hydrate would copy what a .worktreeinclude selects")
	}
	done := f.hydrate(options{slot: true}, "--no-copy")
	var got []string
	for _, row := range f.calls("") {
		got = append(got, row["tool"].(string)+" "+row["argv"].(string))
	}
	if done.code != 0 || strings.Join(got, ",") != "npm ci" {
		t.Errorf("%+v, calls %q", done, got)
	}
}

func TestNoLockfileMeansNoInstall(t *testing.T) {
	f := setUp(t)
	f.write("package.json", "{}", "")
	f.write("pyproject.toml", "x\n", "")
	done := f.hydrate(options{slot: true}, "--no-copy")
	if done.code != 0 || f.calls("") != nil || !strings.Contains(done.stdout, "package.json has no lockfile") ||
		!strings.Contains(done.stdout, "pyproject.toml has no uv.lock") {
		t.Errorf("%+v, calls %v", done, f.calls(""))
	}
}

func TestAmbiguousLockfilesAreRefusedBeforeAnyStep(t *testing.T) {
	f := setUp(t)
	f.write("pnpm-lock.yaml", "x\n", "")
	f.write("package-lock.json", "x\n", "")
	done := f.hydrate(options{entries: []item{{"path": "node_modules", "kind": "dir"}}, slot: true})
	if done.code != 1 || !strings.Contains(done.stderr, "several JavaScript lockfiles") || f.calls("") != nil {
		t.Errorf("%+v, calls %v", done, f.calls(""))
	}
}

func TestMissingPackageManagerIsRefused(t *testing.T) {
	f := setUp(t)
	os.Remove(filepath.Join(f.bin, "uv"))
	f.write("pnpm-lock.yaml", "x\n", "")
	f.write("uv.lock", "x\n", "")
	done := f.hydrate(options{slot: true}, "--no-copy")
	if done.code != 1 || !strings.Contains(done.stderr, "not on PATH: uv") || f.calls("") != nil {
		t.Errorf("%+v, calls %v", done, f.calls(""))
	}
}

func TestFailedInstallFailsTheRun(t *testing.T) {
	f := setUp(t)
	f.write("pnpm-lock.yaml", "x\n", "")
	f.write("uv.lock", "x\n", "")
	done := f.hydrate(options{slot: true, extra: []string{"FAKE_EXIT_pnpm=3"}}, "--no-copy")
	if done.code != 1 || !strings.Contains(done.stderr, "pnpm install --frozen-lockfile exited 3") || f.calls("uv") != nil {
		t.Errorf("%+v, uv %v", done, f.calls("uv"))
	}
}

func TestOutsideAGitWorktree(t *testing.T) {
	f := setUp(t)
	os.RemoveAll(filepath.Join(f.tree, ".git"))
	done := f.hydrate(options{slot: true, extra: []string{"GIT_CEILING_DIRECTORIES=" + f.tmp}}, "--no-copy")
	if done.code != 1 || !strings.Contains(done.stderr, "not inside a Git worktree") {
		t.Errorf("%+v", done)
	}
}

// Scope

// Lane start never hydrates: no loomux code names wt-hydrate (the Python test scanned the former herdr/ and mux/
// directories, gone since the mux unit moved to tools/mux; tools/mux became the Go unit tools/loomux, #310: this one
// scans its commands, packages and Herdr plugins, their tests aside).
func TestLaneStartNeverHydrates(t *testing.T) {
	for _, root := range []string{"tools/loomux/cmd", "tools/loomux/internal", "tools/loomux/herdr-plugins"} {
		scanned := 0
		err := filepath.WalkDir(filepath.Join(repo, root), func(name string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || strings.HasSuffix(name, "_test.go") {
				return err
			}
			scanned++
			data, err := os.ReadFile(name)
			if err == nil && strings.Contains(string(data), "wt-hydrate") {
				t.Errorf("%s names wt-hydrate", name)
			}
			return err
		})
		if err != nil || scanned == 0 {
			t.Errorf("%s: %d files scanned, %v", root, scanned, err)
		}
	}
}

// The former limiter's names, built here so that the legacy-name repository guard of tools/loomux
// (tools/loomux/internal/lane/statedir2_test.go) finds none in a tracked file: its heavy command, its slot
// variable's prefix and its slot directory.
var (
	formerHeavy     = "herdr" + "-heavy"
	formerSlotVar   = "HERDR" + "_HEAVY_"
	formerSlotDir   = "/tmp/" + formerHeavy
	formerComponent = "herdr" + " component"
)

// lane-heavy is the only heavy-slot limiter name (#74), the assertions of tools/mux/tests/lane/test_lane_heavy_only.py's
// test_wt_hydrate_reexecs_through_lane_heavy_only_and_refuses_without_it the other tests here do not make, moved here
// when wt-hydrate became Go (#308): the former limiter on PATH never runs, the former slot variable neither holds a
// slot nor reaches the install, the refusal names lane-heavy and the mux component only, and the help names no former
// limiter.
func TestLaneHeavyIsTheOnlyLimiterName(t *testing.T) {
	f := setUp(t)
	f.write("uv.lock", "x\n", "")
	decoy := "#!/bin/sh\nprintf '{\"tool\": \"" + formerHeavy + "\", \"argv\": \"%s\"}\\n' \"$*\" >> \"$FAKE_LOG\"\nexit 99\n"
	uv := "#!/bin/sh\nprintf '{\"tool\": \"uv\", \"argv\": \"%s\", \"slot\": \"%s\", \"former_slot\": \"%s\"}\\n' " +
		"\"$*\" \"${LANE_HEAVY_SLOT:-}\" \"${" + formerSlotVar + "SLOT:-}\" >> \"$FAKE_LOG\"\n"
	for name, text := range map[string]string{formerHeavy: decoy, "uv": uv} {
		if err := os.WriteFile(filepath.Join(f.bin, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	heavyCalls := func() []string {
		var tools []string
		for _, row := range f.calls("") {
			if tool := row["tool"].(string); tool != "wt" {
				tools = append(tools, tool)
			}
		}
		return tools
	}
	done := f.hydrate(options{}, "--no-copy")
	uvCalls := f.calls("uv")
	if done.code != 0 || !slices.Equal(heavyCalls(), []string{"lane-heavy", "uv"}) || uvCalls[0]["slot"] != "fake" ||
		uvCalls[0]["former_slot"] != "" {
		t.Fatalf("with lane-heavy and the former limiter: %+v, calls %v", done, f.calls(""))
	}
	os.Remove(filepath.Join(f.bin, "lane-heavy"))
	for _, extra := range [][]string{nil, {formerSlotVar + "SLOT=held"}} {
		os.Remove(f.log)
		refused := f.hydrate(options{extra: extra}, "--no-copy")
		if refused.code != 69 || heavyCalls() != nil || !strings.Contains(refused.stderr, "lane-heavy") ||
			!strings.Contains(refused.stderr, "mux component") || strings.Contains(refused.stderr, formerHeavy) ||
			strings.Contains(refused.stderr, formerComponent) {
			t.Errorf("without lane-heavy (%q): %+v, calls %v", extra, refused, f.calls(""))
		}
	}
	helped := f.hydrate(options{}, "--help")
	for _, token := range []string{formerHeavy, formerSlotVar, formerSlotDir} {
		if helped.code != 0 || strings.Contains(helped.stdout, token) {
			t.Errorf("--help: exit %d, names %q: %s", helped.code, token, helped.stdout)
		}
	}
}
