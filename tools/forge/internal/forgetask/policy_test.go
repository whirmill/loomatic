package forgetask

// tools/forge/tests/test_forge_task.py's ForgeTaskTests, one to one: [post_merge] and its packages and skip tables,
// the policy validators, the expected-jobs check and its path matcher.

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// toml is a policy written as TOML, parsed as the policy reader parses it.
func parsePolicy(t *testing.T, text string) object {
	t.Helper()
	data, err := parseTOML(text)
	must(t, err)
	return data
}

// obj builds an ordered object from key, value pairs.
func obj(pairs ...any) object { return jsonvalue.NewObject(pairs...) }

// makeRepoErr is makeRepo's Stop message for data ("" when it passes).
func makeRepoErr(t *testing.T, data object) string {
	t.Helper()
	a := newApp(Deps{Environ: []string{"PATH=/nonexistent"}})
	_, err := a.makeRepo(data, "", "/x", "", "test")
	var stop *Stop
	if errors.As(err, &stop) {
		return stop.Message
	}
	must(t, err)
	return ""
}

func makeRepoOK(t *testing.T, data object) *Repo {
	t.Helper()
	a := newApp(Deps{Environ: []string{"PATH=/nonexistent"}})
	repo, err := a.makeRepo(data, "", "/x", "refs/remotes/origin/main", "test")
	must(t, err)
	return repo
}

func TestAPostMergePolicyNeedsABoundedCommand(t *testing.T) {
	for _, bad := range []object{obj("timeout", int64(10)), obj("command", "x", "timeout", int64(99999)),
		obj("command", "", "timeout", int64(5)), obj("command", "x", "timeout", true)} {
		message := makeRepoErr(t, obj("repo", "o/r", "post_merge", bad))
		contains(t, message, "post_merge")
	}
	repo := makeRepoOK(t, obj("repo", "o/r", "post_merge", obj("command", "make sync")))
	equal(t, *repo.PostMerge, PostMerge{"make sync", 900})
}

const packagesCommand = `touch "$HOME/packages-command-ran"; py="$HOME/.local/lib/loomatic/python3"; [ -x "$py" ] || ` +
	`py=python3; "$py" setup.py install --yes`

// packagePolicy is a policy on origin's default branch with a [post_merge] sync and, unless paths is nil, a
// packages table.
func (f *fixture) packagePolicy(paths []string) {
	text := config + "[post_merge]\ncommand = \"true\"\ntimeout = 60\n"
	if paths != nil {
		listed, _ := json.Marshal(paths)
		command, _ := json.Marshal(packagesCommand)
		text += "[post_merge.packages]\npaths = " + strings.ReplaceAll(string(listed), `","`, `", "`) + "\ncommand = " +
			string(command) + "\n"
	}
	f.config("", false, text)
}

// changeOnHead pushes a commit on the PR head changing files; with update, the head merges origin's default branch
// instead.
func (f *fixture) changeOnHead(update bool, files ...string) {
	for _, rel := range files {
		f.write(filepath.Join(f.feat, rel), rel+" changed\n")
	}
	if update {
		f.git(f.feat, "fetch", "-q", "origin", "main")
		f.git(f.feat, "merge", "-q", "--no-edit", "FETCH_HEAD")
	} else {
		f.git(f.feat, "add", "-A")
		f.git(f.feat, "commit", "-qm", "packages")
	}
	f.git(f.feat, "push", "-q", "origin", "feat/x")
	f.setHead(f.git(f.feat, "rev-parse", "HEAD"))
}

func TestFinishPrintsThePackageCommandForEachSyncedMachineOnly(t *testing.T) {
	// m2 has no git-ff-default, m-down is unreachable and m-off disabled: the loop skips them, so they get no command,
	// with the reason.
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}, {"m2", "Sources/o/r", false}, {"m-down", "", true},
		{"m-off", "Sources/o/r", true}}, nil)
	f.packagePolicy([]string{"deps/Brewfile", "pkgs/*/package-lock.json"})
	f.changeOnHead(false, "pkgs/a/package-lock.json", "src/app.txt")
	result := f.finish()
	code(t, result, 0)
	out := result.stdout
	contains(t, out, "Packages the merge changes pkgs/a/package-lock.json ([post_merge.packages] in "+
		".agents/forge.toml): the post-merge sync does not install packages; on each synced machine, in its checkout, "+
		"run `"+packagesCommand+"`\n")
	contains(t, out, "Packages here: `"+packagesCommand+"` in "+f.main+"\n")
	contains(t, out, "Packages m1: `"+packagesCommand+"` in "+filepath.Join(base, "home-m1/Sources/o/r")+"\n")
	contains(t, out, "Packages m2: none (skipped: git-ff-default not installed there)\n")
	contains(t, out, "Packages m-down: none (skipped: unreachable: ssh: connect to host user@m-down")
	contains(t, out, "Packages m-off: none (skipped: disabled in Herdr)\n")
	equal(t, strings.Count(out, "\nPackages "), 6)
	// After the post-merge loop, in the machines' order; the command is printed, never run.
	truth(t, strings.Index(out, "PostMerge here: ") < strings.Index(out, "Packages the merge"))
	truth(t, strings.Index(out, "Packages m1:") < strings.Index(out, "Packages m2:"))
	truth(t, !f.anyCall(func(c []string) bool { return strings.Contains(joined(c), "setup.py") }), "never sent to a machine")
	truth(t, len(findNamed(t, f.base, "packages-command-ran")) == 0, "never run anywhere")
}

func findNamed(t *testing.T, root, name string) []string {
	var found []string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Name() == name {
			found = append(found, path)
		}
		return nil
	})
	return found
}

const (
	skipTable = "[post_merge.skip]\nfile = \"~/.local/state/loomatic/installed.json\"\nkey = \"profile\"\n" +
		"values = [\"access-only\"]\n"
	skippedLine = "skipped (~/.local/state/loomatic/installed.json names profile access-only)"
)

func (f *fixture) record(base, label, profile string) {
	data, _ := json.MarshalIndent(jsonMap{"format": 1, "profile": profile, "components": []string{"zsh"}}, "", "  ")
	f.write(filepath.Join(base, "home-"+label, ".local/state/loomatic/installed.json"), string(data)+"\n")
}

func TestFinishSkipsAMachineWhoseRecordNamesASkippedProfile(t *testing.T) {
	// m1 is an access-only home, m2 a full one, m3 has no record: only m1 is skipped, before any zsh call reaches it.
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}, {"m2", "Sources/o/r", true}, {"m3", "Sources/o/r", true}}, nil)
	f.record(base, "m1", "access-only")
	f.record(base, "m2", "full")
	f.config("", false, config+"[post_merge]\ncommand = \"touch \\\"$HOME/post-merge-ran\\\"\"\ntimeout = 60\n"+skipTable)
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	contains(t, result.stdout, "Machine  m1: "+skippedLine+"\n")
	truth(t, f.git(filepath.Join(base, "home-m1/Sources/o/r"), "rev-parse", "HEAD") != merged)
	truth(t, !f.exists(filepath.Join(base, "home-m1/post-merge-ran")))
	for _, label := range []string{"m2", "m3"} {
		contains(t, result.stdout, "Machine  "+label+": ~/Sources/o/r: main fast-forwarded")
		equal(t, f.git(filepath.Join(base, "home-"+label+"/Sources/o/r"), "rev-parse", "HEAD"), merged)
		truth(t, f.exists(filepath.Join(base, "home-"+label+"/post-merge-ran")))
	}
	var toM1 []string
	for _, call := range f.callsWith("ssh") {
		if strings.Contains(joined(call), "user@m1") {
			toM1 = append(toM1, call[len(call)-1])
		}
	}
	equal(t, len(toM1), 1, toM1)
	truth(t, strings.HasPrefix(toM1[0], "sh -c "), toM1)
}

func TestASkippedProfileMachineGetsNoPackageCommandWithItsReason(t *testing.T) {
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}, {"m2", "Sources/o/r", true}}, nil)
	f.record(base, "m2", "access-only")
	command, _ := json.Marshal(packagesCommand)
	f.config("", false, config+"[post_merge]\ncommand = \"true\"\ntimeout = 60\n"+skipTable+
		"[post_merge.packages]\npaths = [\"deps/Brewfile\"]\ncommand = "+string(command)+"\n")
	f.changeOnHead(false, "deps/Brewfile")
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Packages m1: `"+packagesCommand+"` in "+filepath.Join(base, "home-m1/Sources/o/r")+"\n")
	contains(t, result.stdout, "Packages m2: none ("+strings.Replace(skippedLine, "skipped (", "skipped: ", 1)+"\n")
}

func TestAHostileMalformedOversizedOrMissingRecordNeverSkipsAndRunsNothing(t *testing.T) {
	// Each record says access-only only in a form the skip must not trust (or not at all): none is skipped, every one
	// is fast-forwarded and gets its post-merge, and nothing in a record ever runs. The read is bounded.
	records := []struct {
		label string
		data  []byte // nil: a symlink to /dev/zero; empty: no record
	}{
		{"bad-json", []byte(`{"profile": "access-only"`)},
		{"array", []byte(`["access-only"]`)},
		{"not-a-string", []byte(`{"profile": ["access-only"]}`)},
		{"injection", []byte(`{"profile": "$(touch \"$HOME/pwned\")access-only; touch \"$HOME/pwned\""}`)},
		{"oversized", append([]byte(`{"profile": "access-only"}`), []byte(strings.Repeat(" ", 70000))...)},
		// Over the bound only in bytes: newline translation of its CRLF padding would halve it below.
		{"oversized-crlf", append([]byte(`{"profile": "access-only"}`), []byte(strings.Repeat("\r\n", 35000))...)},
		{"not-utf8", []byte("{\"profile\": \"access-only\", \"note\": \"\xff\xfe\"}")},
		{"deep", []byte(strings.Repeat("[", 65536))},
		{"endless", nil},
		{"missing", []byte{}},
	}
	f := newFixture(t)
	var specs []machineSpec
	for _, record := range records {
		specs = append(specs, machineSpec{record.label, "Sources/o/r", true})
	}
	base := f.machines(specs, nil)
	for _, record := range records {
		path := filepath.Join(base, "home-"+record.label, ".local/state/loomatic/installed.json")
		must(t, os.MkdirAll(filepath.Dir(path), 0o755))
		switch {
		case record.data == nil:
			must(t, os.Symlink("/dev/zero", path))
		case len(record.data) > 0:
			must(t, os.WriteFile(path, record.data, 0o644))
		}
	}
	f.config("", false, config+"[post_merge]\ncommand = \"touch \\\"$HOME/post-merge-ran\\\"\"\ntimeout = 60\n"+skipTable)
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	notContains(t, result.stdout, "skipped (")
	for _, record := range records {
		contains(t, result.stdout, "Machine  "+record.label+": ~/Sources/o/r: main fast-forwarded")
		equal(t, f.git(filepath.Join(base, "home-"+record.label+"/Sources/o/r"), "rev-parse", "HEAD"), merged, record.label)
		truth(t, f.exists(filepath.Join(base, "home-"+record.label+"/post-merge-ran")), record.label)
	}
	equal(t, len(findNamed(t, base, "pwned")), 0, "a record's content never runs")
}

func TestTheRecordPathIsReadLiterallyNeverExpandedByTheShell(t *testing.T) {
	// A configured path with shell syntax names that literal file under the home: the skip still reads it, and the
	// syntax never runs.
	name := `$(touch "$HOME/pwned")` + "`touch \"$HOME/pwned\"`" + `;touch "$HOME/pwned" *`
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}}, nil)
	f.write(filepath.Join(base, "home-m1/.local/state", name, "installed.json"), "{\"profile\": \"access-only\"}\n")
	escaped := strings.ReplaceAll(strings.ReplaceAll("~/.local/state/"+name+"/installed.json", `\`, `\\`), `"`, `\"`)
	skip := strings.Replace(skipTable, "~/.local/state/loomatic/installed.json", escaped, 1)
	f.config("", false, config+"[post_merge]\ncommand = \"true\"\ntimeout = 60\n"+skip)
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Machine  m1: skipped (~/.local/state/"+name+"/installed.json names profile access-only)\n")
	equal(t, len(findNamed(t, base, "pwned")), 0, "the configured path never runs")
}

func TestPostMergeSkipPolicyIsValidated(t *testing.T) {
	entry := func(pairs ...any) object {
		o := obj("file", "~/.local/state/loomatic/installed.json", "key", "profile", "values", []any{"access-only"})
		for index := 0; index < len(pairs); index += 2 {
			o.Set(pairs[index].(string), pairs[index+1])
		}
		return o
	}
	for _, bad := range []struct {
		value   any
		message string
	}{{"x", "needs exactly file, key and values"},
		{entry("extra", int64(1)), "needs exactly file, key and values"},
		{obj("file", "~/.local/state/loomatic/installed.json", "key", "profile"), "needs exactly file, key and values"},
		{entry("file", "/etc/passwd"), "file must be a path under the home"},
		{entry("file", "~/../x.json"), "file must be a path under the home"},
		{entry("file", "~/"), "file must be a path under the home"},
		{entry("key", ""), "key must be the record's key"},
		{entry("values", []any{}), "values must be a non-empty list"},
		{entry("values", []any{"a", "a"}), "values must be a non-empty list"}} {
		message := makeRepoErr(t, obj("repo", "o/r", "post_merge", obj("command", "true", "skip", bad.value)))
		truth(t, strings.HasPrefix(message, ".agents/forge.toml: [post_merge.skip]"), message)
		contains(t, message, bad.message)
	}
	repo := makeRepoOK(t, obj("repo", "o/r", "post_merge", obj("command", "true", "skip", entry())))
	equal(t, *repo.MachineSkip, MachineSkip{"~/.local/state/loomatic/installed.json", "profile", []string{"access-only"}})
	truth(t, makeRepoOK(t, obj("repo", "o/r", "post_merge", obj("command", "true"))).MachineSkip == nil)
}

func TestAnUnreadableMergedDiffWarnsInsteadOfFailingTheFinish(t *testing.T) {
	f := newFixture(t)
	notice := &PackageNotice{[]string{"pkgs/**"}, packagesCommand}
	// git cannot even start here (a missing working directory): the notice warns, it never fails.
	lines := f.app().packageNotice(notice, filepath.Join(f.base, "no-such-checkout"), strings.Repeat("0", 40), nil)
	truth(t, len(lines) > 0 && strings.Contains(lines[0], "cannot be read"), lines)
}

func TestFinishPrintsNoPackageNoticeWhenNoListedPathChanged(t *testing.T) {
	// The policy commit on main changed .agents/forge.toml after the branch point, and the up-to-date head contains
	// it: the diff runs from the default tip before the merge, so only the PR's own change.txt counts.
	f := newFixture(t)
	f.machines([]machineSpec{{"m1", "Sources/o/r", true}}, nil)
	f.packagePolicy([]string{".agents/forge.toml", "deps/**"})
	f.changeOnHead(true)
	truth(t, f.git(f.main, "diff", "--name-only", f.initial, f.head, "--", ".agents") != "")
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "PostMerge here: post-merge ok")
	notContains(t, result.stdout, "Packages")
}

func TestFinishWithoutAPackagesTablePrintsNoPackageNotice(t *testing.T) {
	f := newFixture(t)
	f.machines([]machineSpec{{"m1", "Sources/o/r", true}}, nil)
	f.packagePolicy(nil)
	f.changeOnHead(false, "deps/Brewfile", "pkgs/a/package-lock.json")
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "PostMerge here: post-merge ok")
	notContains(t, result.stdout, "Packages")
}

// repoRoot is the repository's root (this package is tools/forge/internal/forgetask).
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../../..")
	must(t, err)
	return root
}

func TestLoomaticsPackagesTableAndTheManifestsCoarseTrigger(t *testing.T) {
	text, err := os.ReadFile(filepath.Join(repoRoot(t), ".agents/forge.toml"))
	must(t, err)
	data := parsePolicy(t, string(text))
	truth(t, get(get(data, "post_merge"), "packages") != nil)
	notice := makeRepoOK(t, data).Packages
	equal(t, notice.Command, "installer/sync install --yes")
	listed := []string{"installer/Brewfile", "installer/Brewfile.optional", "installer/mise.toml",
		"installer/uv-tools.toml", "installer/linux-packages.txt", "pi-packages/pi-render/package-lock.json",
		"pi-packages/pi-gpu/package-lock.json", "installer/manifest.toml"}
	others := []string{"package-lock.json", "pi-packages/pi-render/package.json", "installer/sync.py", "installer/sync",
		"installer/lib/loomatic_installer/install.py", "installer/Brewfile.lock.json", "tools/forge/x.py"}
	rules := matcher(notice.Paths)
	var matched []string
	for _, path := range append(append([]string{}, listed...), others...) {
		if matches(rules, path) {
			matched = append(matched, path)
		}
	}
	equal(t, matched, listed)
	// Any manifest change prints the notice (coarse, until stage 8d leaves only package lists).
	f := newFixture(t)
	f.machines([]machineSpec{{"m1", "Sources/o/r", true}}, nil)
	f.packagePolicy(notice.Paths)
	f.changeOnHead(false, "installer/manifest.toml")
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Packages the merge changes installer/manifest.toml ([post_merge.packages]")
	contains(t, result.stdout, "Packages m1: `"+packagesCommand+"` in ")
}

func TestAPackagesTableIsValidatedAndAnUnreadableDiffStillNotifies(t *testing.T) {
	for _, bad := range []any{[]any{}, obj("paths", []any{"a"}), obj("paths", []any{}, "command", "x"),
		obj("paths", []any{"!a"}, "command", "x"), obj("paths", []any{"a{b}"}, "command", "x"),
		obj("paths", []any{"a", "a"}, "command", "x"), obj("paths", []any{"a"}, "command", " "),
		obj("paths", []any{"a"}, "command", "x", "when", "always")} {
		message := makeRepoErr(t, obj("repo", "o/r", "post_merge", obj("command", "sync", "packages", bad)))
		contains(t, message, "[post_merge.packages]")
	}
	truth(t, makeRepoOK(t, obj("repo", "o/r", "post_merge", obj("command", "sync"))).Packages == nil)
	equal(t, skipReason("~/r: main fast-forwarded 1 commit; post-merge skipped (no checkout there is at the merge)"),
		"the post-merge command was skipped: no checkout there is at the merge")
	// The fixture's first commit has no parent: the diff cannot be read, and the notice says so.
	f := newFixture(t)
	notice := &PackageNotice{[]string{"deps/**"}, "make install"}
	lines := f.app().packageNotice(notice, f.main, f.initial, []Synced{{Name: "here", Checkouts: []string{f.main}},
		{Name: "m1", Skipped: "unreachable"}})
	truth(t, strings.HasPrefix(lines[0], "Packages the merged diff "+f.initial[:12]+"^1.."+f.initial[:12]+
		" cannot be read ("), lines)
	equal(t, lines[1:], []string{"Packages here: `make install` in " + f.main, "Packages m1: none (skipped: unreachable)"})
}

func TestMirrorAndMalformedMergeMethodAndProjectStopNamingTheKey(t *testing.T) {
	// forge-task pushes no mirror: a leftover [[mirror]] stops instead of being skipped silently.
	for _, bad := range []struct {
		key   string
		value any
		want  string
	}{{"mirror", []any{obj("remote", "m", "branch", "main")}, `\[\[mirror\]\] is no longer supported`},
		{"mirror", []any{}, `\[\[mirror\]\] is no longer supported`},
		{"merge_method", "fast", `merge_method must be one of merge, squash, rebase`},
		{"merge_method", []any{"merge"}, `merge_method must be one of`},
		{"project", int64(3), `project must be a Project title`},
		{"project", "", `project must be a Project title`}} {
		message := makeRepoErr(t, obj("repo", "o/r", bad.key, bad.value))
		truth(t, regexp.MustCompile(`^\.agents/forge\.toml: `+bad.want).MatchString(message), message)
	}
	repo := makeRepoOK(t, obj("repo", "o/r", "merge_method", "squash", "project", "Work"))
	equal(t, []string{repo.MergeMethod, repo.Project}, []string{"squash", "Work"})
}

// A TOML date or time where the policy wants a string stops as the Python stops: tomllib's datetime.date, time and
// datetime are no str (and their repr is in the message), never accepted as their text.
func TestATOMLDateTimeIsNeverAPolicyString(t *testing.T) {
	for _, entry := range []struct{ text, want string }{
		{"project = 2026-01-01", ".agents/forge.toml: project must be a Project title (got datetime.date(2026, 1, 1))"},
		{"required_checks = [2026-01-01]", ".agents/forge.toml: required_checks must be a non-empty list of check names"},
		{"[status]\nstart = 2026-01-01", ".agents/forge.toml: [status] values must be Project Status names (start)"},
		{"develop = 2026-01-01T10:00:00Z", ".agents/forge.toml: develop must be a branch name other than the default branch  (no whitespace, no leading -; got datetime.datetime(2026, 1, 1, 10, 0, tzinfo=datetime.timezone.utc))"},
		{"merge_author = 10:30:00", ".agents/forge.toml: merge_author must be \"git\" (got datetime.time(10, 30))"},
		{"merge_method = 2026-01-01T10:00:00.1234567+02:00", ".agents/forge.toml: merge_method must be one of merge, squash, rebase (got datetime.datetime(2026, 1, 1, 10, 0, 0, 123456, tzinfo=datetime.timezone(datetime.timedelta(seconds=7200))))"},
		{"project = 2026-01-01T10:00:05-05:30", ".agents/forge.toml: project must be a Project title (got datetime.datetime(2026, 1, 1, 10, 0, 5, tzinfo=datetime.timezone(datetime.timedelta(days=-1, seconds=66600))))"},
		{"project = 1979-05-27T07:32:00", ".agents/forge.toml: project must be a Project title (got datetime.datetime(1979, 5, 27, 7, 32))"},
		{"[post_merge]\ncommand = 1979-05-27", ".agents/forge.toml: [post_merge] needs a command and a timeout of at most 3600 s"},
		{"project = 2026-01-01T10:00:00+00:00", ".agents/forge.toml: project must be a Project title (got datetime.datetime(2026, 1, 1, 10, 0, tzinfo=datetime.timezone.utc))"},
		{"[post_merge]\ncommand = \"x\"\npackages = 2026-01-01", ".agents/forge.toml: [post_merge.packages] needs exactly paths and command (got date)"},
		{"[post_merge]\ncommand = \"x\"\n[post_merge.packages]\npaths = [1979-05-27]\ncommand = \"y\"", ".agents/forge.toml: [post_merge.packages]: paths must be a non-empty list of distinct patterns"},
		{"[post_merge]\ncommand = \"x\"\n[post_merge.skip]\nfile = 1979-05-27T00:00:00Z\nkey = \"k\"\nvalues = [\"v\"]", ".agents/forge.toml: [post_merge.skip]: file must be a path under the home, as ~/PATH (got datetime.datetime(1979, 5, 27, 0, 0, tzinfo=datetime.timezone.utc))"},
		{"[[expected_jobs]]\nworkflow = 07:00:00.5\njobs = [\"a\"]\npaths = [\"b\"]", ".agents/forge.toml: [[expected_jobs]] entry 1: workflow must be a file under .github/workflows/ (got datetime.time(7, 0, 0, 500000))"},
		{"expected_jobs = [2026-01-01]", ".agents/forge.toml: [[expected_jobs]] entry 1 needs exactly workflow, jobs and paths (got date)"},
	} {
		data := parsePolicy(t, entry.text)
		data.Set("repo", "o/r")
		equal(t, makeRepoErr(t, data), entry.want)
	}
}

// the expected-jobs check (#174)

const (
	muxWorkflow   = ".github/workflows/unit-mux.yml"
	forgeWorkflow = ".github/workflows/unit-forge.yml"
	expectedTable = "[[expected_jobs]]\nworkflow = \"" + muxWorkflow + "\"\njobs = [\"mux (1)\", \"mux (2)\"]\n" +
		"paths = [\"tools/mux/**\", \"!tools/mux/**.md\"]\n\n" +
		"[[expected_jobs]]\nworkflow = \"" + forgeWorkflow + "\"\njobs = [\"forge\"]\npaths = [\"tools/forge/**\"]\n"
)

// expected sets main's policy with the expected-jobs table (after top-level keys top) and brings PR 9's head up to
// main with the changed files.
func (f *fixture) expected(top string, changed ...string) {
	f.config("", false, top+config+expectedTable)
	f.feature(changed...)
}

func (f *fixture) feature(changed ...string) {
	f.git(f.feat, "fetch", "-q", "origin")
	f.git(f.feat, "merge", "-q", "--no-edit", "origin/main")
	for _, name := range changed {
		f.write(filepath.Join(f.feat, name), name+"\n")
	}
	f.git(f.feat, "add", "-A")
	f.git(f.feat, "commit", "-qm", "work")
	f.git(f.feat, "push", "-q", "origin", "feat/x")
	f.setHead(f.git(f.feat, "rev-parse", "HEAD"))
}

type job struct{ name, status, conclusion any }

func passed(name string) job { return job{name, "completed", "success"} }

// runOf is a pull_request run of workflow on head ("": PR 9's).
func (f *fixture) runOf(id int, workflow, head string, attempt int, jobs ...job) jsonMap {
	if head == "" {
		head = f.head
	}
	rows := []any{}
	for _, entry := range jobs {
		rows = append(rows, jsonMap{"name": entry.name, "status": entry.status, "conclusion": entry.conclusion, "head_sha": head})
	}
	return jsonMap{"id": id, "path": workflow, "head_sha": head, "event": "pull_request", "run_attempt": attempt, "jobs": rows}
}

func (f *fixture) apiReads() []string {
	reads := []string{}
	for _, call := range f.callsWith("api", "--paginate") {
		if strings.Contains(call[2], "/actions/runs") {
			reads = append(reads, call[2])
		}
	}
	return reads
}

func TestExpectedJobsPassWhenEveryAffectedJobPassedOnTheLatestRun(t *testing.T) {
	f := newFixture(t)
	f.expected("", "tools/mux/a.py", "tools/forge/b.py")
	f.update(jsonMap{"runs": []any{
		f.runOf(90, muxWorkflow, "", 1, job{"mux (1)", "completed", "failure"}, passed("mux (2)")),
		f.runOf(101, muxWorkflow, "", 2, passed("mux (1)"), passed("mux (2)"), passed("lint")),
		f.runOf(102, forgeWorkflow, "", 1, passed("forge")),
		f.runOf(103, ".github/workflows/ci.yml", "", 1, passed("pr-gate"))}})
	base := f.git(f.main, "rev-parse", "HEAD") // main's tip, the merge base of the head brought up to it
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "Jobs     3 changed paths from "+base[:12]+" to the head "+f.head[:12]+
		"; 2 of 2 expected workflows affected\n")
	contains(t, result.stdout, "Jobs     "+muxWorkflow+" run 101 attempt 2: mux (1), mux (2) passed\n")
	contains(t, result.stdout, "Jobs     "+forgeWorkflow+" run 102 attempt 1: forge passed\n")
	equal(t, f.apiReads(), []string{"repos/o/r/actions/runs?head_sha=" + f.head + "&event=pull_request&per_page=100",
		"repos/o/r/actions/runs/101/jobs?filter=latest&per_page=100",
		"repos/o/r/actions/runs/102/jobs?filter=latest&per_page=100"})
	equal(t, pr(f.state())["state"], "MERGED")
}

func TestExpectedJobsRefuseAbsentSkippedPendingFailedAndAPartialShardSet(t *testing.T) {
	f := newFixture(t)
	f.expected("", "tools/mux/a.py")
	for _, entry := range []struct {
		runs []any
		line string
	}{{[]any{}, muxWorkflow + " / mux (1): missing (no run)"},
		{[]any{f.runOf(101, muxWorkflow, "", 1, passed("mux (1)"))}, muxWorkflow + " / mux (2): missing"},
		{[]any{f.runOf(101, muxWorkflow, "", 1, passed("mux (1)"), job{"mux (2)", "completed", "skipped"})},
			muxWorkflow + " / mux (2): skipped"},
		{[]any{f.runOf(101, muxWorkflow, "", 1, passed("mux (1)"), job{"mux (2)", "in_progress", nil})},
			muxWorkflow + " / mux (2): pending (in_progress)"},
		{[]any{f.runOf(101, muxWorkflow, "", 1, passed("mux (1)"), job{"mux (2)", "completed", "failure"})},
			muxWorkflow + " / mux (2): failure"},
		{[]any{f.runOf(101, muxWorkflow, "", 1, passed("mux (1)"), job{"mux (2)", "completed", "cancelled"})},
			muxWorkflow + " / mux (2): cancelled"}} {
		f.update(jsonMap{"runs": entry.runs})
		result := f.finish()
		code(t, result, 1)
		contains(t, result.stderr, "expected jobs (expected_jobs in .agents/forge.toml) missing or not passing on the "+
			"head "+f.head[:12])
		contains(t, result.stderr, entry.line)
	}
	truth(t, !f.called("pr", "merge"))
}

func TestExpectedJobsRefuseARunOfAnEarlierHeadAndAHeadBehindTheBase(t *testing.T) {
	f := newFixture(t)
	f.expected("", "tools/mux/a.py")
	earlier := f.git(f.feat, "rev-parse", "HEAD~1")
	f.update(jsonMap{"runs": []any{f.runOf(101, muxWorkflow, earlier, 1, passed("mux (1)"), passed("mux (2)"))}})
	stale := f.finish()
	code(t, stale, 1)
	contains(t, stale.stderr, "include runs of another head (not "+f.head[:12]+")")
	contains(t, stale.stderr, "run 101 of "+muxWorkflow+": head "+earlier[:12])
	f.update(jsonMap{"runs": []any{f.runOf(101, muxWorkflow, "", 1, passed("mux (1)"), passed("mux (2)"))}})
	f.write(filepath.Join(f.main, "later.txt"), "later\n")
	f.git(f.main, "add", "later.txt")
	f.git(f.main, "commit", "-qm", "later")
	f.git(f.main, "push", "-q", "origin", "main")
	behind := f.finish()
	code(t, behind, 1)
	contains(t, behind.stderr, "the head "+f.head[:12]+" does not contain the current main tip "+
		f.git(f.main, "rev-parse", "HEAD")[:12])
	truth(t, !f.called("pr", "merge"))
}

func TestExpectedJobsADocsOnlyPRPassesWithTheRequiredCheckAlone(t *testing.T) {
	// tools/mux/README.md is excluded by the mux entry's `!tools/mux/**.md`.
	f := newFixture(t)
	f.expected("required_checks = [\"pr-gate\"]\n", "docs/guide.md", "tools/mux/README.md")
	f.update(jsonMap{"checks": []any{jsonMap{"name": "pr-gate", "state": "SUCCESS", "bucket": "pass"},
		jsonMap{"name": "mux (1)", "state": "SKIPPED", "bucket": "skipping"}}, "runs_error": true})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "required pr-gate passed; other checks: 0 passed, 1 skipped")
	contains(t, result.stdout, "; 0 of 2 expected workflows affected\n")
	equal(t, f.apiReads(), []string{}, "nothing affected: no run is read")
}

func TestExpectedJobsAnUnaffectedUnitsAbsentJobPasses(t *testing.T) {
	f := newFixture(t)
	f.expected("", "tools/forge/b.py")
	f.update(jsonMap{"runs": []any{f.runOf(102, forgeWorkflow, "", 1, passed("forge"))}})
	result := f.finish()
	code(t, result, 0)
	contains(t, result.stdout, "; 1 of 2 expected workflows affected\n")
	contains(t, result.stdout, "Jobs     "+forgeWorkflow+" run 102 attempt 1: forge passed\n")
	notContains(t, result.stdout, muxWorkflow)
}

func TestExpectedJobsRefuseAnUndeterminableAffectedSet(t *testing.T) {
	f := newFixture(t)
	f.expected("", "tools/mux/a.py")
	f.update(jsonMap{"runs": []any{f.runOf(101, muxWorkflow, "", 1, passed("mux (1)"), passed("mux (2)"))},
		"runs_error": true})
	failed := f.finish()
	code(t, failed, 1)
	contains(t, failed.stderr, "the affected set is undeterminable: `gh api repos/o/r/actions/runs?head_sha=")
	contains(t, failed.stderr, "HTTP 502")
	f.update(jsonMap{"runs_error": false, "runs_total": 3})
	truncated := f.finish()
	code(t, truncated, 1)
	contains(t, truncated.stderr, "listed 1 of 3 workflow_runs (a truncated listing)")
	// A head this checkout cannot read: the changed paths cannot be computed.
	gone := strings.Repeat("1", 40)
	f.edit(func(state jsonMap) {
		pr(state)["headRefName"], pr(state)["headRefOid"] = "feat/gone", gone
		delete(state, "runs_total")
	})
	unreadable := f.finishAt(gone)
	code(t, unreadable, 1)
	contains(t, unreadable.stderr, "the affected set is undeterminable: cannot read the head "+gone[:12]+" from origin")
	truth(t, !f.called("pr", "merge"))
}

func TestExpectedJobsAbsentTableFinishesAsBefore(t *testing.T) {
	// Another repository (no [[expected_jobs]]) is unaffected: the same steps, no run read.
	f := newFixture(t)
	result := f.finish()
	code(t, result, 0)
	var prefixes []string
	for _, line := range strings.Split(strings.TrimSuffix(result.stdout, "\n"), "\n") {
		prefixes = append(prefixes, line[:min(9, len(line))])
	}
	// Audit: the Project audit every finish into the default branch runs first without a develop policy (#520).
	equal(t, prefixes, []string{"Config   ", "PR       ", "Audit    ", "Ready    ", "Checks   ", "Merged   ", "Issue    ",
		"Default  ", "Worktree ", "Branch   "})
	equal(t, f.apiReads(), []string{})
}

func TestExpectedJobsDoNotApplyIntoDevelop(t *testing.T) {
	// No CI runs on a PR into develop: the check belongs to the promotion PR, as required_checks does.
	f := newFixture(t)
	f.config("", false, "develop = \"develop\"\n"+config+expectedTable)
	f.git(f.main, "push", "-q", "origin", "main:develop")
	f.feature("tools/mux/a.py")
	f.edit(func(state jsonMap) { pr(state)["baseRefName"] = "develop" })
	f.update(jsonMap{"runs": []any{}, "runs_error": true})
	result := f.finish()
	code(t, result, 0)
	notContains(t, result.stdout, "Jobs")
	equal(t, f.apiReads(), []string{})
}

func TestExpectedJobsPolicyIsValidated(t *testing.T) {
	entry := func(pairs ...any) object {
		o := obj("workflow", muxWorkflow, "jobs", []any{"mux (1)"}, "paths", []any{"tools/mux/**"})
		for index := 0; index < len(pairs); index += 2 {
			o.Set(pairs[index].(string), pairs[index+1])
		}
		return o
	}
	for _, bad := range []struct {
		value   any
		message string
	}{{[]any{}, "must be one or more tables"},
		{obj("workflow", muxWorkflow), "must be one or more tables"},
		{[]any{entry("extra", int64(1))}, "needs exactly workflow, jobs and paths"},
		{[]any{obj("workflow", muxWorkflow, "jobs", []any{"x"})}, "needs exactly workflow, jobs and paths"},
		{[]any{entry("workflow", "unit-mux.yml")}, "workflow must be a file under .github/workflows/"},
		{[]any{entry("jobs", []any{})}, "jobs must be a non-empty list of distinct names"},
		{[]any{entry("jobs", []any{"a", "a"})}, "jobs must be a non-empty list of distinct names"},
		{[]any{entry("paths", "tools/**")}, "paths must be a non-empty list"},
		{[]any{entry("paths", []any{"!docs/**"})}, "paths needs a pattern without !"},
		{[]any{entry("paths", []any{"tools/{a,b}/**"})}, "unsupported path pattern 'tools/{a,b}/**'"},
		{[]any{entry(), entry()}, muxWorkflow + " is listed twice"}} {
		message := makeRepoErr(t, obj("repo", "o/r", "expected_jobs", bad.value))
		truth(t, strings.HasPrefix(message, ".agents/forge.toml: [[expected_jobs]]"), message)
		contains(t, message, bad.message)
	}
	repo := makeRepoOK(t, obj("repo", "o/r", "expected_jobs", []any{entry()}))
	equal(t, repo.ExpectedJobs, []ExpectedJobs{{muxWorkflow, []string{"mux (1)"}, []string{"tools/mux/**"}}})
	equal(t, len(makeRepoOK(t, obj("repo", "o/r")).ExpectedJobs), 0)
}

func TestExpectedJobsGlobMatcherFollowsGitHubPathsSyntax(t *testing.T) {
	cases := []struct {
		patterns []string
		path     string
		affected bool
	}{ // GitHub's filter pattern cheat sheet and the forms a table uses
		{[]string{"*"}, "README.md", true}, {[]string{"*"}, "docs/README.md", false},
		{[]string{"*.jsx?"}, "page.js", true}, {[]string{"*.jsx?"}, "page.jsx", true}, {[]string{"*.jsx?"}, "page.jsxx", false},
		{[]string{"a+b.txt"}, "aaab.txt", true}, {[]string{"a+b.txt"}, "b.txt", false},
		{[]string{"**"}, "all/the/way/down.txt", true}, {[]string{"**.js"}, "js/index.js", true},
		{[]string{"**.js"}, "index.ts", false},
		{[]string{"docs/*"}, "docs/a.md", true}, {[]string{"docs/*"}, "docs/sub/a.md", false},
		{[]string{"docs/**"}, "docs/sub/a.md", true}, {[]string{"docs/**"}, "docsx/a.md", false},
		{[]string{"docs/**/*.md"}, "docs/a.md", true}, {[]string{"docs/**/*.md"}, "docs/x/y/a.md", true},
		{[]string{"docs/**/*.md"}, "docs/x/a.txt", false},
		{[]string{"**/docs/**"}, "docs/hello.md", true}, {[]string{"**/docs/**"}, "space/docs/plan/s.doc", true},
		{[]string{"**/README.md"}, "README.md", true}, {[]string{"**/README.md"}, "js/README.md", true},
		{[]string{"**/*src/**"}, "a/src/app.js", true}, {[]string{"**/*src/**"}, "my-src/code/js/app.js", true},
		{[]string{"**/*-post.md"}, "my-post.md", true}, {[]string{"**/*-post.md"}, "path/their-post.md", true},
		{[]string{"**/migrate-*.sql"}, "db/migrate-v1.0.sql", true},
		{[]string{"[CB]at"}, "Cat", true}, {[]string{"[CB]at"}, "Hat", false}, {[]string{"[1-2]00"}, "200", true},
		{[]string{"[1-2]00"}, "300", false}, {[]string{"tools/mux/shard[0-9a-z]/**"}, "tools/mux/shardb/x.py", true},
		{[]string{`a\*b`}, "a*b", true}, {[]string{`a\*b`}, "axb", false},
		{[]string{"*.md", "!README.md"}, "README.md", false}, {[]string{"*.md", "!README.md"}, "guide.md", true},
		{[]string{"*.md", "!README.md", "README*"}, "README.md", true},
		{[]string{"*.md", "!README.md", "README*"}, "docs/README.md", false},
		{[]string{"tools/mux/**", "!tools/mux/**.md"}, "tools/mux/docs/x.md", false},
		{[]string{"tools/mux/**", "!tools/mux/**.md"}, "tools/mux/lib/x.py", true},
		{[]string{"ci/!x"}, "ci/!x", true}}
	for _, entry := range cases {
		equal(t, matches(matcher(entry.patterns), entry.path), entry.affected, entry.patterns, entry.path)
	}
	for _, pattern := range []string{"?a", "*?", "**+", "***", "[a", "[]", "[a.b]", "{a,b}", "a\\"} {
		_, err := compilePattern(pattern)
		truth(t, err != nil, pattern)
	}
}

// The repository's own [[expected_jobs]] table (tests/repo/ci_paths_test.go's forge check, ported with the Python
// forge-task's removal, #307): finish's parser accepts it, one entry per unit workflow, and its GitHub `paths` matcher
// selects, for every tracked file, exactly what the closure semantics select (tests/repo/ci_paths_test.go's
// `ciMatches`: a "dir/**" pattern is the prefix "dir/", any other the path itself); ci_paths_test.go keeps each entry's
// paths equal to its unit's closure, so finish requires a unit workflow exactly when a change reaches that unit.
func TestTheRepositorysExpectedJobsMatchEachTrackedFileAsTheClosuresDo(t *testing.T) {
	root := repoRoot(t)
	text, err := os.ReadFile(filepath.Join(root, ".agents/forge.toml"))
	must(t, err)
	entries, err := parseExpectedJobs(parsePolicy(t, string(text)))
	must(t, err)
	listed, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil || len(listed) == 0 {
		t.Skip("not a Git checkout")
	}
	files := strings.Split(strings.TrimRight(string(listed), "\x00"), "\x00")
	workflows, err := filepath.Glob(filepath.Join(root, ".github/workflows/unit-*.yml"))
	must(t, err)
	var want []string
	for _, workflow := range workflows {
		want = append(want, ".github/workflows/"+filepath.Base(workflow))
	}
	var got []string
	closure := func(path string, patterns []string) bool {
		for _, pattern := range patterns {
			if strings.HasSuffix(pattern, "/**") && strings.HasPrefix(path, strings.TrimSuffix(pattern, "**")) ||
				path == pattern {
				return true
			}
		}
		return false
	}
	for _, entry := range entries {
		got = append(got, entry.Workflow)
		rules := matcher(entry.Paths)
		for _, file := range files {
			equal(t, matches(rules, file), closure(file, entry.Paths), entry.Workflow, file)
		}
	}
	slices.Sort(got)
	equal(t, got, want)
	// The closures reach real files: forge's own entry selects its sources, not a docs-only change.
	for _, entry := range entries {
		if entry.Workflow == ".github/workflows/unit-forge.yml" {
			rules := matcher(entry.Paths)
			truth(t, matches(rules, "tools/forge/internal/forgetask/watchdog.go") && matches(rules, ".agents/forge.toml"))
			truth(t, !matches(rules, "docs/bootstrap.md") && !matches(rules, "tools/forgery/x"))
		}
	}
}
