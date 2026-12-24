package repo

// The release workflow (.github/workflows/release.yml, issue #330 part 1; docs/bootstrap.md, "Releases"): it runs only
// on a push to main and releases only the merge of a develop -> main promotion, versioned from the previous vX.Y.Z tag
// (minor, or patch for a `fix` title); it builds every Go command installer/manifest.toml builds, and their links, plus
// the installer, for darwin-arm64, linux-amd64 and linux-arm64 on GitHub's Ubuntu runners only (darwin-arm64
// cross-compiled, #482), into archives mise's github: backend can pick, with SHA256SUMS and build provenance; each job
// holds only its permissions, releases never race, and a reproduce job rebuilds darwin-arm64 and linux-amd64 with the
// build's own steps and compares them with the release.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

const releaseFile = "release.yml"

// blockScalar is the lines of the literal block `<indent><key>: |` of text, dedented by its indent plus two spaces.
func blockScalar(t *testing.T, text, indent, key string) []string {
	t.Helper()
	lines := strings.Split(text, "\n")
	start := slices.Index(lines, indent+key+": |")
	if start < 0 {
		t.Fatalf("no %q block", indent+key+": |")
	}
	inner := indent + "  "
	var found []string
	for _, line := range lines[start+1:] {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, inner) {
			break
		}
		found = append(found, strings.TrimPrefix(line, inner))
	}
	for len(found) > 0 && strings.TrimSpace(found[len(found)-1]) == "" {
		found = found[:len(found)-1]
	}
	return found
}

// releaseJobs is release.yml's jobs: id -> its lines (`  <id>:` up to the next job).
func releaseJobs(t *testing.T, text string) map[string]string {
	t.Helper()
	_, body, ok := strings.Cut(text, "\njobs:\n")
	if !ok {
		t.Fatal("no jobs:")
	}
	header := regexp.MustCompile(`^  ([a-z][a-z0-9-]*):$`)
	jobs := map[string]string{}
	current := ""
	for _, line := range strings.Split(body, "\n") {
		if match := header.FindStringSubmatch(line); match != nil {
			current = match[1]
		}
		if current != "" {
			jobs[current] += line + "\n"
		}
	}
	return jobs
}

// jobPermissions is a job's `    permissions:` entries (`<scope>: <level>`), nil without the block.
func jobPermissions(job string) []string {
	_, rest, ok := strings.Cut(job, "\n    permissions:\n")
	if !ok {
		return nil
	}
	var found []string
	for _, line := range strings.Split(rest, "\n") {
		if !strings.HasPrefix(line, "      ") {
			break
		}
		found = append(found, strings.TrimSpace(line))
	}
	slices.Sort(found)
	return found
}

// manifestGoRoots is every go sync root of installer/manifest.toml: (source package, target path, platform).
func manifestGoRoots(t *testing.T) [][3]string {
	t.Helper()
	var found [][3]string
	var links [][3]string
	for _, component := range table(tomlMap(t, "installer/manifest.toml"), "components") {
		config, _ := component.(map[string]any)
		roots, _ := config["sync_roots"].([]map[string]any)
		for _, root := range roots {
			if root["type"] != "go" {
				continue
			}
			source, _ := root["source"].(string)
			target, _ := root["target"].(string)
			platform, _ := root["platform"].(string)
			found = append(found, [3]string{source, target, platform})
			for _, link := range stringList(t, root["links"]) {
				links = append(links, [3]string{source, link, platform})
			}
		}
	}
	if len(found) == 0 {
		t.Fatal("installer/manifest.toml has no go sync root")
	}
	return append(found, links...)
}

func TestTheReleaseArchiveCarriesEveryGoCommandOfTheManifestAndItsLinks(t *testing.T) {
	text := workflow(t, releaseFile)
	// The manifest's go sync roots, the installer beside them: a command per package (its directory's name, with its
	// platform when the manifest builds it on one only), a link for every other name the manifest installs.
	commands := map[string]string{"loomatic-sync": "loomatic-sync tools/installer/cmd/loomatic-sync"}
	links := map[string]string{}
	for _, root := range manifestGoRoots(t) {
		source, target, platform := root[0], root[1], root[2]
		command := path.Base(source)
		line := command + " " + source
		if platform != "" {
			line += " " + platform
		}
		if previous, ok := commands[command]; ok && previous != line {
			t.Errorf("%s: built as %q and %q", command, previous, line)
		}
		commands[command] = line
		if !strings.HasPrefix(target, "~/.local/bin/") {
			t.Errorf("%s: a go target outside ~/.local/bin: %s", source, target)
		}
		if name := path.Base(target); name != command {
			links[name] = name + " " + command
		}
	}
	want := slices.Sorted(func(yield func(string) bool) {
		for _, line := range commands {
			if !yield(line) {
				return
			}
		}
	})
	if got := blockScalar(t, text, "  ", "COMMANDS"); !slices.Equal(got, want) {
		t.Errorf("release.yml COMMANDS:\n%s\nthe manifest's:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	wantLinks := slices.Sorted(func(yield func(string) bool) {
		for _, line := range links {
			if !yield(line) {
				return
			}
		}
	})
	if got := blockScalar(t, text, "  ", "LINKS"); !slices.Equal(got, wantLinks) {
		t.Errorf("release.yml LINKS:\n%s\nthe manifest's:\n%s", strings.Join(got, "\n"), strings.Join(wantLinks, "\n"))
	}
	for _, line := range want {
		if pkg := strings.Fields(line)[1]; !isFile(filepath.Join(repoRoot(t), pkg, "main.go")) {
			t.Errorf("%s has no main.go", pkg)
		}
	}
}

func TestTheReleaseRunsOnlyOnPushesToMainForThisRepository(t *testing.T) {
	text := workflow(t, releaseFile)
	if !strings.Contains(text, "\non:\n  push:\n    branches: [main]\n\npermissions: {}\n") {
		t.Error("release.yml: not `on: push: branches: [main]` alone, with no top-level permission")
	}
	var code []string // the workflow without its comment lines
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			code = append(code, line)
		}
	}
	joined := strings.Join(code, "\n")
	for _, other := range []string{"pull_request", "workflow_dispatch", "workflow_run", "schedule:", "tags:", "branches-ignore"} {
		if strings.Contains(joined, other) {
			t.Errorf("release.yml names %s", other)
		}
	}
	if strings.Count(joined, "branches:") != 1 {
		t.Error("release.yml: a second branches filter")
	}
	plan := releaseJobs(t, text)["plan"]
	if !strings.Contains(plan, "    if: ${{ github.repository == 'whirmill/loomatic' }}\n") {
		t.Error("plan: runs on a fork's main")
	}
}

func TestTheReleaseJobsHoldOnlyTheirPermissions(t *testing.T) {
	jobs := releaseJobs(t, workflow(t, releaseFile))
	want := map[string][]string{
		"plan":      {"contents: read", "pull-requests: read"},
		"build":     {"contents: read"},
		"attest":    {"attestations: write", "id-token: write"},
		"release":   {"contents: write"},
		"reproduce": {"attestations: read", "contents: read"},
	}
	if ids := slices.Sorted(func(yield func(string) bool) {
		for id := range jobs {
			if !yield(id) {
				return
			}
		}
	}); !slices.Equal(ids, []string{"attest", "build", "plan", "release", "reproduce"}) {
		t.Fatalf("release.yml jobs: %v", ids)
	}
	for id, permissions := range want {
		if got := jobPermissions(jobs[id]); !slices.Equal(got, permissions) {
			t.Errorf("%s: permissions %v, want %v", id, got, permissions)
		}
	}
}

func TestTheReleaseBuildsThreePlatformsOnUbuntuWithoutACache(t *testing.T) {
	text := workflow(t, releaseFile)
	build := releaseJobs(t, text)["build"]
	// darwin-arm64 cross-compiled on Ubuntu (#482, owner): a release never waits on the scarce free macOS runner.
	matrix := "        include:\n" +
		"          - platform: darwin-arm64\n            runner: ubuntu-24.04\n" +
		"          - platform: linux-amd64\n            runner: ubuntu-24.04\n" +
		"          - platform: linux-arm64\n            runner: ubuntu-24.04-arm\n" +
		"    runs-on: ${{ matrix.runner }}\n"
	if !strings.Contains(strings.Join(codeLines(build), "\n")+"\n", matrix) {
		t.Error("build: not darwin-arm64 and linux-amd64 on ubuntu-24.04, linux-arm64 on ubuntu-24.04-arm")
	}
	// Every job on GitHub's standard Ubuntu runners, these two labels only: none on macOS, none self-hosted or larger.
	runner := regexp.MustCompile(`^\s*(?:- )?(?:runs-on|runner): (.+)$`)
	runners := 0
	for _, line := range codeLines(text) {
		if match := runner.FindStringSubmatch(line); match != nil {
			runners++
			if value := match[1]; value != "ubuntu-24.04" && value != "ubuntu-24.04-arm" && value != "${{ matrix.runner }}" {
				t.Errorf("release.yml: runner %s", value)
			}
		}
		if strings.Contains(strings.ToLower(line), "macos") {
			t.Errorf("release.yml: macOS in %q", line)
		}
	}
	if runners == 0 {
		t.Error("release.yml: no runner")
	}
	for _, needed := range []string{
		`export GOOS="${PLATFORM%-*}" GOARCH="${PLATFORM#*-}"`, `target="$(go env GOOS)-$(go env GOARCH)"`,
		`if [ "$target" != "$PLATFORM" ]; then`,
		"          go mod download\n          go mod verify\n",
		`go build -trimpath -buildvcs=false -o "$stage/$name/bin/$command" "./$package"`,
		"          cache: false\n",
	} {
		if !strings.Contains(build, needed) {
			t.Errorf("build: no %q", needed)
		}
	}
	// No cgo (the cross-compiled darwin binaries are the native ones only without it), GOOS and GOARCH only from the
	// platform.
	if !strings.Contains(text, "\nenv:\n") || !strings.Contains(text, "\n  CGO_ENABLED: \"0\"\n") {
		t.Error(`release.yml: no workflow-level CGO_ENABLED: "0"`)
	}
	for _, banned := range []string{"GOOS:", "GOARCH:", "CGO_ENABLED:", "CGO_ENABLED=", "cache: true", "actions/cache"} {
		if strings.Contains(build, banned) {
			t.Errorf("build: %s", banned)
		}
	}
	for _, banned := range []string{"qemu", "binfmt", "--platform"} {
		if strings.Contains(text, banned) {
			t.Errorf("release.yml: %s (no emulation)", banned)
		}
	}
}

func TestTheReleaseAssetsAreWhatMisesGithubBackendPicks(t *testing.T) {
	text := workflow(t, releaseFile)
	jobs := releaseJobs(t, text)
	// One top-level directory named for the repository, the version and the platform, bin/ inside, as .tar.gz.
	for _, needed := range []string{
		`name="loomatic-$VERSION-$PLATFORM"`, `mkdir -p "$stage/$name/bin" "$out"`,
		`ln -s "$command" "$stage/$name/bin/$link"`,
		`gzip -n -9 -c "$RUNNER_TEMP/$name.tar" >"$out/$name.tar.gz"`,
		`--format=ustar --no-recursion --owner=0 --group=0 --numeric-owner`,
		`find "$stage/$name" -exec env TZ=UTC0 touch -h -t "$stamp" {} +`,
	} {
		if !strings.Contains(jobs["build"], needed) {
			t.Errorf("build: no %q", needed)
		}
	}
	if !strings.Contains(jobs["attest"], "          LC_ALL=C sort -k 2 -o SHA256SUMS SHA256SUMS\n") ||
		!strings.Contains(jobs["release"], "    steps:\n      - *download\n      - *check\n") ||
		!strings.Contains(jobs["release"], `            "archives/archive-darwin-arm64/loomatic-$VERSION-darwin-arm64.tar.gz" \`+"\n"+
			`            "archives/archive-linux-amd64/loomatic-$VERSION-linux-amd64.tar.gz" \`+"\n"+
			`            "archives/archive-linux-arm64/loomatic-$VERSION-linux-arm64.tar.gz" \`+"\n"+
			"            SHA256SUMS\n") {
		t.Error("release: not the three platforms' archives and SHA256SUMS")
	}
	if !regexp.MustCompile(`(?m)^      - uses: actions/attest-build-provenance@[0-9a-f]{40} # v\d+\.\d+\.\d+\n        with:\n          subject-path: \|\n` +
		`            archives/archive-darwin-arm64/loomatic-\$\{\{ needs\.plan\.outputs\.version \}\}-darwin-arm64\.tar\.gz\n` +
		`            archives/archive-linux-amd64/loomatic-\$\{\{ needs\.plan\.outputs\.version \}\}-linux-amd64\.tar\.gz\n` +
		`            archives/archive-linux-arm64/loomatic-\$\{\{ needs\.plan\.outputs\.version \}\}-linux-arm64\.tar\.gz\n\n`).MatchString(jobs["attest"]) {
		t.Error("attest: no build provenance of the three platforms' archives")
	}
	if !strings.Contains(jobs["release"], `--generate-notes --notes-start-tag "$PREVIOUS"`) {
		t.Error("release: notes not from the pull requests since the previous tag")
	}
}

func TestEveryReleaseActionIsPinnedByCommitSHAWithItsTag(t *testing.T) {
	uses := regexp.MustCompile(`(?m)^\s+(?:- )?uses: (.+)$`)
	pinned := regexp.MustCompile(`^[a-z0-9-]+/[a-z0-9-]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)
	found := uses.FindAllStringSubmatch(workflow(t, releaseFile), -1)
	if len(found) == 0 {
		t.Fatal("release.yml uses no action")
	}
	for _, match := range found {
		if !pinned.MatchString(match[1]) {
			t.Errorf("release.yml: %s", match[1])
		}
	}
	// The same checkout as the other workflows, at every site.
	checkout := regexp.MustCompile(`uses: (actions/checkout@[0-9a-f]{40} # v[0-9.]+)`)
	theirs := checkout.FindStringSubmatch(workflow(t, "pr-gate.yml"))
	mine := checkout.FindAllStringSubmatch(workflow(t, releaseFile), -1)
	if theirs == nil || len(mine) == 0 {
		t.Fatal("no actions/checkout in release.yml or pr-gate.yml")
	}
	for _, site := range mine {
		if site[1] != theirs[1] {
			t.Errorf("release.yml's checkout %s is not pr-gate.yml's %s", site[1], theirs[1])
		}
	}
}

func TestReleasesNeverRaceAndTheReproduceJobRebuildsWithTheBuildsSteps(t *testing.T) {
	text := workflow(t, releaseFile)
	if !strings.Contains(text, "\nconcurrency:\n  group: release\n  cancel-in-progress: false\n") {
		t.Error("release.yml: no release concurrency group that keeps a release in progress")
	}
	jobs := releaseJobs(t, text)
	for _, anchor := range []string{"checkout", "setup-go", "modules", "package"} {
		if !strings.Contains(jobs["build"], "      - &"+anchor+"\n") {
			t.Errorf("build: no &%s step", anchor)
		}
	}
	reproduce := jobs["reproduce"]
	if !strings.Contains(reproduce, "    steps:\n      - *checkout\n      - *setup-go\n      - *modules\n      - *package\n") ||
		!strings.Contains(reproduce, "    strategy:\n      fail-fast: false\n      matrix:\n        platform: [darwin-arm64, linux-amd64]\n"+
			"    runs-on: ubuntu-24.04\n") ||
		!strings.Contains(reproduce, "      PLATFORM: ${{ matrix.platform }}\n") {
		t.Error("reproduce: not the build's steps for darwin-arm64 (cross-compiled, #482) and linux-amd64 on ubuntu-24.04")
	}
	// The comparison itself: TestTheReproduceJobChecksThePublishedArchive.
	for _, needed := range []string{
		`gh release download "$VERSION" -R "$GITHUB_REPOSITORY" -p SHA256SUMS -p "$name"`,
		`--signer-workflow "$GITHUB_REPOSITORY/.github/workflows/release.yml"`,
		`--source-ref refs/heads/main --source-digest "$GITHUB_SHA" --deny-self-hosted-runners`,
	} {
		if !strings.Contains(reproduce, needed) {
			t.Errorf("reproduce: no %q", needed)
		}
	}
	if !strings.Contains(reproduce, "    needs: [plan, release]\n") {
		t.Error("reproduce: not after the release")
	}
}

// planRun runs the plan step of release.yml against a fixture repository whose HEAD is the pushed commit, with a gh
// that prints pulls (the API's commits/<sha>/pulls, one page, `{{SHA}}` replaced). It returns the step's outputs and
// its error.
func planRun(t *testing.T, pulls string, tags map[string]string, tagHead string) (map[string]string, error) {
	t.Helper()
	return planRunPages(t, []string{pulls}, tags, tagHead)
}

// planRunPages is planRun with the API's pages: gh prints the first alone, all of them as one array with --paginate
// --slurp, as the real one does.
func planRunPages(t *testing.T, pages []string, tags map[string]string, tagHead string) (map[string]string, error) {
	t.Helper()
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Fatal("no jq: the plan step needs it (GitHub's runners have it)")
	}
	script := strings.Join(blockScalar(t, releaseJobs(t, workflow(t, releaseFile))["plan"], "        ", "run"), "\n")
	home := gokit.Home(t)
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, bin := filepath.Join(home, "repo"), filepath.Join(home, "bin")
	for _, dir := range []string{repo, bin} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := gokit.Env(t, "HOME="+home, "PATH="+gokit.SystemPath(bin), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid")
	git := func(args ...string) string {
		command := exec.Command("git", append([]string{"-C", repo}, args...)...)
		command.Env = env
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	commits := map[string]string{}
	for _, name := range []string{"base", "side", "head"} {
		if name == "side" {
			git("checkout", "-q", "-b", "side")
		}
		if name == "head" {
			git("checkout", "-q", "main")
		}
		git("commit", "-q", "--allow-empty", "-m", name)
		commits[name] = git("rev-parse", "HEAD")
	}
	for tag, commit := range tags {
		git("tag", tag, commits[commit])
	}
	sha := commits["head"]
	if tagHead != "" {
		git("tag", tagHead, sha)
	}
	firstFile, allFile := filepath.Join(home, "first.json"), filepath.Join(home, "all.json")
	writeFile(t, firstFile, strings.ReplaceAll(pages[0], "{{SHA}}", sha))
	writeFile(t, allFile, strings.ReplaceAll("["+strings.Join(pages, ",")+"]", "{{SHA}}", sha))
	writeFile(t, filepath.Join(bin, "gh"), "#!/bin/sh\n[ \"$1 $2\" = \"api repos/whirmill/loomatic/commits/"+sha+"/pulls\" ] || exit 9\nshift 2\n"+
		"[ \"$*\" = '--paginate --slurp' ] && exec cat '"+allFile+"'\n[ $# -eq 0 ] || exit 9\nexec cat '"+firstFile+"'\n")
	if err := os.Chmod(filepath.Join(bin, "gh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(jq, filepath.Join(bin, "jq")); err != nil {
		t.Fatal(err)
	}
	outputs := filepath.Join(home, "outputs")
	writeFile(t, outputs, "")
	command := exec.Command("bash", "-c", script)
	command.Dir = repo
	command.Env = append(env, "GITHUB_REPOSITORY=whirmill/loomatic", "GITHUB_OUTPUT="+outputs, "GH_TOKEN=none", "SHA="+sha)
	out, runErr := command.CombinedOutput()
	found := map[string]string{}
	for _, line := range strings.Split(readFile(t, outputs), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			found[key] = value
		}
	}
	if runErr != nil {
		t.Logf("plan output:\n%s", out)
	}
	return found, runErr
}

func pull(number, title, head, base, repo, sha string) string {
	return `{"number": ` + number + `, "title": "` + title + `", "merged_at": "2026-12-19T00:00:00Z", "merge_commit_sha": "` +
		sha + `", "base": {"ref": "` + base + `"}, "head": {"ref": "` + head + `", "repo": {"full_name": "` + repo + `"}}}`
}

func TestThePlanVersionsAPromotionFromThePreviousTag(t *testing.T) {
	// v0.10.0 on main, v0.9.0 before it by version order, v0.99.0 only on a branch the commit does not contain.
	tags := map[string]string{"v0.1.0": "base", "v0.10.0": "base", "v0.9.0": "base", "v0.99.0": "side", "nightly": "base"}
	cases := []struct {
		name, pulls, release, version string
	}{
		{"a promotion bumps the minor", "[" + pull("336", "Promote develop to main: the Go port", "develop", "main", "whirmill/loomatic", "{{SHA}}") + "]", "true", "v0.11.0"},
		{"a fix promotion bumps the patch", "[" + pull("340", "fix(installer): a release fix", "develop", "main", "whirmill/loomatic", "{{SHA}}") + "]", "true", "v0.10.1"},
		{"a breaking fix is still a patch", "[" + pull("341", "fix!: drop a flag", "develop", "main", "whirmill/loomatic", "{{SHA}}") + "]", "true", "v0.10.1"},
		{"a title that only starts with fix bumps the minor", "[" + pull("342", "fixtures and docs", "develop", "main", "whirmill/loomatic", "{{SHA}}") + "]", "true", "v0.11.0"},
		{"a feature branch merged into main releases nothing", "[" + pull("343", "feat: x", "feat/x", "main", "whirmill/loomatic", "{{SHA}}") + "]", "false", ""},
		{"a merge into develop releases nothing", "[" + pull("344", "feat: x", "develop", "develop", "whirmill/loomatic", "{{SHA}}") + "]", "false", ""},
		{"a fork's develop releases nothing", "[" + pull("345", "Promote", "develop", "main", "someone/loomatic", "{{SHA}}") + "]", "false", ""},
		{"another commit's promotion releases nothing", "[" + pull("346", "Promote", "develop", "main", "whirmill/loomatic", "0123456789abcdef0123456789abcdef01234567") + "]", "false", ""},
		{"a push without a pull request releases nothing", "[]", "false", ""},
		// An open pull request carries a merge_commit_sha too: its test merge.
		{"an unmerged promotion releases nothing", "[" + strings.Replace(pull("347", "Promote", "develop", "main", "whirmill/loomatic", "{{SHA}}"),
			`"merged_at": "2026-12-19T00:00:00Z"`, `"merged_at": null`, 1) + "]", "false", ""},
		{"a promotion from a deleted head repository releases nothing", "[" + strings.Replace(pull("348", "Promote", "develop", "main", "whirmill/loomatic", "{{SHA}}"),
			`"repo": {"full_name": "whirmill/loomatic"}`, `"repo": null`, 1) + "]", "false", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			outputs, err := planRun(t, c.pulls, tags, "")
			if err != nil {
				t.Fatalf("plan failed: %v", err)
			}
			if outputs["release"] != c.release || outputs["version"] != c.version {
				t.Errorf("outputs %v, want release=%s version=%s", outputs, c.release, c.version)
			}
			if c.release == "true" && outputs["previous"] != "v0.10.0" {
				t.Errorf("previous %q, want v0.10.0", outputs["previous"])
			}
		})
	}
}

func TestThePlanFindsThePromotionOnAnyPage(t *testing.T) {
	other := pull("350", "feat: later", "feat/x", "develop", "whirmill/loomatic", "0123456789abcdef0123456789abcdef01234567")
	promotion := pull("336", "Promote develop to main", "develop", "main", "whirmill/loomatic", "{{SHA}}")
	outputs, err := planRunPages(t, []string{"[" + other + "]", "[" + promotion + "]"}, map[string]string{"v0.1.0": "base"}, "")
	if err != nil {
		t.Fatalf("plan failed: %v", err)
	}
	if outputs["release"] != "true" || outputs["version"] != "v0.2.0" || outputs["promotion"] != "336" {
		t.Errorf("a promotion on the second page: outputs %v, want release=true version=v0.2.0 promotion=336", outputs)
	}
}

func TestThePlanReadsTheVersionInBase10(t *testing.T) {
	// A hand-made tag with leading zeros: octal in shell arithmetic, where 08 and 09 are errors.
	tags := map[string]string{"v0.08.09": "base"} // alone: git's version sort reads leading zeros as a fraction
	for title, want := range map[string]string{"Promote develop to main": "v0.9.0", "fix: a release fix": "v0.8.10"} {
		outputs, err := planRun(t, "["+pull("336", title, "develop", "main", "whirmill/loomatic", "{{SHA}}")+"]", tags, "")
		if err != nil {
			t.Errorf("%s: plan failed: %v", title, err)
			continue
		}
		if outputs["version"] != want || outputs["previous"] != "v0.08.09" {
			t.Errorf("%s: outputs %v, want version=%s previous=v0.08.09", title, outputs, want)
		}
	}
}

func TestThePlanRefusesASecondReleaseOfACommitOrAMissingPreviousTag(t *testing.T) {
	promotion := "[" + pull("336", "Promote", "develop", "main", "whirmill/loomatic", "{{SHA}}") + "]"
	if outputs, err := planRun(t, promotion, map[string]string{"v0.1.0": "base"}, "v0.2.0"); err == nil || outputs["release"] != "" {
		t.Errorf("an already tagged commit: %v, %v", outputs, err)
	}
	if outputs, err := planRun(t, promotion, map[string]string{"v0.1.0": "side"}, ""); err == nil || outputs["release"] != "" {
		t.Errorf("no previous tag in the history: %v, %v", outputs, err)
	}
	if outputs, err := planRun(t, promotion, map[string]string{"v0.1.0": "base", "v0.2.0": "side"}, ""); err == nil || outputs["release"] != "" {
		t.Errorf("the next version tagged elsewhere: %v, %v", outputs, err)
	}
}

// releaseStepScript is the run script of the step that follows marker in job.
func releaseStepScript(t *testing.T, job, marker string) string {
	t.Helper()
	_, after, ok := strings.Cut(job, marker)
	if !ok {
		t.Fatalf("no step %q", marker)
	}
	return strings.Join(blockScalar(t, after, "        ", "run"), "\n")
}

// scriptHome is a new owner-only temporary home for a release script.
func scriptHome(t *testing.T) string {
	t.Helper()
	home := gokit.Home(t)
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

// runScript runs script with bash in dir, with env, under a timeout; it returns the output and the error.
func runScript(t *testing.T, dir string, env []string, script string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "bash", "-c", script)
	command.Dir = dir
	command.Env = env
	out, err := command.CombinedOutput()
	return string(out), err
}

// writeExecutable writes an owner-only executable script.
func writeExecutable(t *testing.T, path, text string) {
	t.Helper()
	writeFile(t, path, text)
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

var releasePlatforms = []string{"darwin-arm64", "linux-amd64", "linux-arm64"}

// sha256Line is sha256sum's line for content named name.
func sha256Line(content, name string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:]) + "  " + name + "\n"
}

func TestTheReleaseKeepsEachPlatformsArtifactApartAndChecksItBeforeAttesting(t *testing.T) {
	text := workflow(t, releaseFile)
	jobs := releaseJobs(t, text)
	version := "${{ needs.plan.outputs.version }}"
	upload := "          name: archive-${{ matrix.platform }}\n          path: |\n" +
		"            ${{ runner.temp }}/out/loomatic-" + version + "-${{ matrix.platform }}.tar.gz\n" +
		"            ${{ runner.temp }}/out/loomatic-" + version + "-${{ matrix.platform }}.tar.gz.sha256\n" +
		"          if-no-files-found: error\n"
	if !strings.Contains(jobs["build"], upload) {
		t.Error("build: does not upload exactly its platform's archive and checksum")
	}
	if strings.Contains(text, "merge-multiple") {
		t.Error("release.yml: merge-multiple puts every platform's files in one directory")
	}
	attest := jobs["attest"]
	if !regexp.MustCompile(`      - &download\n        uses: actions/download-artifact@[0-9a-f]{40} # v\d+\.\d+\.\d+\n        with:\n          pattern: archive-\*\n          path: archives\n\n`).MatchString(attest) {
		t.Error("attest: not every platform's artifact in its own directory under archives/")
	}
	download, check, provenance := strings.Index(attest, "      - &download\n"), strings.Index(attest, "      - &check\n"), strings.Index(attest, "uses: actions/attest-build-provenance@")
	if strings.Count(attest, "\n      - ") != 3 || download < 0 || check < download || provenance < check {
		t.Error("attest: not download, check, then attest")
	}
	for _, needed := range []string{"    needs: [plan, build]\n", "    outputs:\n      sums: ${{ steps.check.outputs.sums }}\n", "        id: check\n"} {
		if !strings.Contains(attest, needed) {
			t.Errorf("attest: no %q", needed)
		}
	}
	release := jobs["release"]
	compare, create := strings.Index(release, "      - name: Check SHA256SUMS is the attested one\n"), strings.Index(release, "      - name: Create the tag and the release\n")
	if !strings.Contains(release, "    steps:\n      - *download\n      - *check\n") || compare < 0 || create < compare ||
		!strings.Contains(release, "          ATTESTED: ${{ needs.attest.outputs.sums }}\n") || !strings.Contains(release, "    needs: [plan, attest]\n") {
		t.Error("release: not attest's download and check, then the attested SHA256SUMS, then the release")
	}
}

// checkRun runs the attest and release check step in a directory holding every platform's artifact as download-artifact
// lays them out (archives/archive-<platform>/), after change. It returns the directory, the step's outputs and error.
func checkRun(t *testing.T, change func(t *testing.T, dir string)) (string, map[string]string, error) {
	t.Helper()
	script := releaseStepScript(t, releaseJobs(t, workflow(t, releaseFile))["attest"], "      - &check\n")
	home := scriptHome(t)
	dir := filepath.Join(home, "work")
	for _, platform := range releasePlatforms {
		name := "loomatic-v0.2.0-" + platform + ".tar.gz"
		writeFile(t, filepath.Join(dir, "archives", "archive-"+platform, name), "archive "+platform)
		writeFile(t, filepath.Join(dir, "archives", "archive-"+platform, name+".sha256"), sha256Line("archive "+platform, name))
	}
	if change != nil {
		change(t, dir)
	}
	outputs := filepath.Join(home, "outputs")
	writeFile(t, outputs, "")
	out, err := runScript(t, dir, gokit.Env(t, "PATH="+gokit.SystemPathSbin(), "VERSION=v0.2.0", "GITHUB_OUTPUT="+outputs), script)
	if err != nil {
		t.Logf("check output:\n%s", out)
	}
	found := map[string]string{}
	for _, line := range strings.Split(readFile(t, outputs), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			found[key] = value
		}
	}
	return dir, found, err
}

func TestTheReleaseChecksExactlyTheThreePlatformsArchivesBeforeAttestingOrPublishing(t *testing.T) {
	dir, outputs, err := checkRun(t, nil)
	if err != nil {
		t.Fatalf("the three platforms' archives: %v", err)
	}
	want := ""
	for _, platform := range releasePlatforms {
		want += sha256Line("archive "+platform, "loomatic-v0.2.0-"+platform+".tar.gz")
	}
	sums := readFile(t, filepath.Join(dir, "SHA256SUMS"))
	if sums != want {
		t.Errorf("SHA256SUMS:\n%s\nwant:\n%s", sums, want)
	}
	if digest := sha256.Sum256([]byte(sums)); outputs["sums"] != hex.EncodeToString(digest[:]) {
		t.Errorf("sums output %q, not SHA256SUMS's digest", outputs["sums"])
	}
	archive := func(dir, platform, version string) string {
		return filepath.Join(dir, "archives", "archive-"+platform, "loomatic-"+version+"-"+platform+".tar.gz")
	}
	refused := map[string]func(t *testing.T, dir string){
		"a platform missing": func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, "archives", "archive-linux-arm64")); err != nil {
				t.Fatal(err)
			}
		},
		"a leg carrying another platform's archive": func(t *testing.T, dir string) {
			name := "loomatic-v0.2.0-linux-arm64.tar.gz"
			writeFile(t, filepath.Join(dir, "archives", "archive-darwin-arm64", name), "planted")
			writeFile(t, filepath.Join(dir, "archives", "archive-darwin-arm64", name+".sha256"), sha256Line("planted", name))
		},
		"every artifact merged into one directory": func(t *testing.T, dir string) {
			for _, platform := range releasePlatforms {
				for _, suffix := range []string{"", ".sha256"} {
					from := archive(dir, platform, "v0.2.0") + suffix
					if err := os.Rename(from, filepath.Join(dir, "archives", filepath.Base(from))); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Remove(filepath.Join(dir, "archives", "archive-"+platform)); err != nil {
					t.Fatal(err)
				}
			}
		},
		"another version's archive": func(t *testing.T, dir string) {
			for _, suffix := range []string{"", ".sha256"} {
				if err := os.Rename(archive(dir, "linux-amd64", "v0.2.0")+suffix, archive(dir, "linux-amd64", "v0.1.0")+suffix); err != nil {
					t.Fatal(err)
				}
			}
		},
		"an archive that does not match its checksum": func(t *testing.T, dir string) {
			writeFile(t, archive(dir, "linux-arm64", "v0.2.0"), "corrupted")
		},
		// sha256sum -c alone would check the other platform's archive and pass.
		"a checksum file naming another platform's archive": func(t *testing.T, dir string) {
			writeFile(t, archive(dir, "darwin-arm64", "v0.2.0"), "corrupted")
			writeFile(t, archive(dir, "darwin-arm64", "v0.2.0")+".sha256",
				sha256Line("archive linux-amd64", "../archive-linux-amd64/loomatic-v0.2.0-linux-amd64.tar.gz"))
		},
		// A second, binary-mode line (no double space) carries its own valid digest: without the length check the
		// line test and sha256sum -c pass and the extra line reaches the published SHA256SUMS.
		"a checksum file of two lines": func(t *testing.T, dir string) {
			name := "loomatic-v0.2.0-linux-amd64.tar.gz"
			empty := sha256.Sum256(nil) // /dev/null's digest: a line sha256sum -c accepts
			first := hex.EncodeToString(empty[:]) + " */dev/null\n"
			writeFile(t, archive(dir, "linux-amd64", "v0.2.0")+".sha256", first+sha256Line("archive linux-amd64", name))
		},
		// The listing and sha256sum -c alone would follow it.
		"a symlink in place of an archive": func(t *testing.T, dir string) {
			elsewhere := filepath.Join(dir, "elsewhere")
			writeFile(t, elsewhere, "archive linux-arm64")
			if err := os.Remove(archive(dir, "linux-arm64", "v0.2.0")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, archive(dir, "linux-arm64", "v0.2.0")); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, change := range refused {
		t.Run(name, func(t *testing.T) {
			if _, outputs, err := checkRun(t, change); err == nil || outputs["sums"] != "" {
				t.Errorf("accepted: outputs %v", outputs)
			}
		})
	}
}

func TestTheReleasePublishesOnlyTheAttestedSHA256SUMS(t *testing.T) {
	script := releaseStepScript(t, releaseJobs(t, workflow(t, releaseFile))["release"], "      - name: Check SHA256SUMS is the attested one\n")
	home := scriptHome(t)
	sums := sha256Line("archive linux-amd64", "loomatic-v0.2.0-linux-amd64.tar.gz")
	writeFile(t, filepath.Join(home, "SHA256SUMS"), sums)
	digest := sha256.Sum256([]byte(sums))
	other := sha256.Sum256([]byte("other"))
	for attested, accepted := range map[string]bool{hex.EncodeToString(digest[:]): true, hex.EncodeToString(other[:]): false, "": false} {
		out, err := runScript(t, home, gokit.Env(t, "PATH="+gokit.SystemPathSbin(), "ATTESTED="+attested), script)
		if (err == nil) != accepted {
			t.Errorf("attested %q: error %v, want accepted=%v\n%s", attested, err, accepted, out)
		}
	}
}

func TestTheReproduceJobChecksThePublishedArchive(t *testing.T) {
	script := releaseStepScript(t, releaseJobs(t, workflow(t, releaseFile))["reproduce"], "      - name: Compare with the release\n")
	const sha = "0123456789abcdef0123456789abcdef01234567"
	name := "loomatic-v0.2.0-linux-amd64.tar.gz"
	cases := []struct {
		name, published, listed string
		accepted                bool
	}{
		{"the published archive is the rebuild", "rebuilt", "rebuilt", true},
		{"a published archive that is not the rebuild, SHA256SUMS listing the rebuild", "tampered", "rebuilt", false},
		{"SHA256SUMS listing another archive", "rebuilt", "tampered", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := scriptHome(t)
			temp, server, bin := filepath.Join(home, "temp"), filepath.Join(home, "server"), filepath.Join(home, "bin")
			writeFile(t, filepath.Join(temp, "out", name), "rebuilt")
			writeFile(t, filepath.Join(server, name), c.published)
			writeFile(t, filepath.Join(server, "SHA256SUMS"), sha256Line(c.listed, name)+sha256Line("x", "loomatic-v0.2.0-linux-arm64.tar.gz"))
			verified := filepath.Join(home, "verified")
			// gh: release download copies the requested assets into -D, attestation verify records its arguments.
			writeExecutable(t, filepath.Join(bin, "gh"), "#!/bin/sh\nset -e\ncase \"$1 $2\" in\n"+
				"'release download')\n  [ \"$3 $4 $5\" = 'v0.2.0 -R whirmill/loomatic' ] || exit 9\n  shift 5\n  dir= assets=\n"+
				"  while [ $# -gt 0 ]; do case \"$1\" in -D) dir=$2; shift ;; -p) assets=\"$assets $2\"; shift ;; *) exit 9 ;; esac; shift; done\n"+
				"  mkdir -p \"$dir\"\n  for asset in $assets; do cp '"+server+"'/\"$asset\" \"$dir/$asset\"; done ;;\n"+
				"'attestation verify') printf '%s\\n' \"$@\" >'"+verified+"' ;;\n*) exit 9 ;;\nesac\n")
			out, err := runScript(t, home, gokit.Env(t, "PATH="+gokit.SystemPathSbin(bin), "VERSION=v0.2.0", "PLATFORM=linux-amd64",
				"RUNNER_TEMP="+temp, "GITHUB_REPOSITORY=whirmill/loomatic", "GITHUB_SHA="+sha, "GH_TOKEN=none"), script)
			if (err == nil) != c.accepted {
				t.Fatalf("error %v, want accepted=%v\n%s", err, c.accepted, out)
			}
			if !c.accepted {
				if isFile(verified) {
					t.Error("verified an attestation after a failed comparison")
				}
				return
			}
			want := []string{"attestation", "verify", filepath.Join(temp, "release", name), "-R", "whirmill/loomatic",
				"--signer-workflow", "whirmill/loomatic/.github/workflows/release.yml", "--source-ref", "refs/heads/main",
				"--source-digest", sha, "--deny-self-hosted-runners"}
			if got := strings.Split(strings.TrimSuffix(readFile(t, verified), "\n"), "\n"); !slices.Equal(got, want) {
				t.Errorf("gh %v, want gh %v", got, want)
			}
		})
	}
}

func TestThePackageIsTheSameArchiveWhateverTheUmask(t *testing.T) {
	text := workflow(t, releaseFile)
	script := releaseStepScript(t, releaseJobs(t, text)["build"], "      - &package\n")
	home := scriptHome(t)
	repo, bin := filepath.Join(home, "repo"), filepath.Join(home, "bin")
	env := gokit.Env(t, "HOME="+home, "PATH="+gokit.SystemPathSbin(bin), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GIT_AUTHOR_DATE=2026-12-19T12:00:00Z", "GIT_COMMITTER_DATE=2026-12-19T12:00:00Z",
		"PLATFORM=linux-amd64", "VERSION=v0.2.0",
		"COMMANDS="+strings.Join(blockScalar(t, text, "  ", "COMMANDS"), "\n"), "LINKS="+strings.Join(blockScalar(t, text, "  ", "LINKS"), "\n"))
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "release"}} {
		command := exec.Command("git", append([]string{"-C", repo}, args...)...)
		command.Env = env
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// A go that answers linux-amd64 and builds a file naming its command: never the machine's go.
	writeExecutable(t, filepath.Join(bin, "go"), "#!/bin/sh\ncase \"$1 $2\" in\n'env GOOS') echo linux ;;\n'env GOARCH') echo amd64 ;;\n"+
		"'build -trimpath') [ \"$3 $4\" = '-buildvcs=false -o' ] || exit 9; printf 'binary %s\\n' \"${5##*/}\" >\"$5\" ;;\n*) exit 9 ;;\nesac\n")
	gnuTar(t, bin)
	archives := map[string][]byte{}
	for _, umask := range []string{"022", "077"} {
		temp := filepath.Join(home, "temp-"+umask)
		if err := os.Mkdir(temp, 0o700); err != nil {
			t.Fatal(err)
		}
		out, err := runScript(t, repo, append(env, "RUNNER_TEMP="+temp), "umask "+umask+"\n"+script)
		if err != nil {
			t.Fatalf("umask %s: %v\n%s", umask, err, out)
		}
		data, err := os.ReadFile(filepath.Join(temp, "out", "loomatic-v0.2.0-linux-amd64.tar.gz"))
		if err != nil {
			t.Fatal(err)
		}
		archives[umask] = data
	}
	if !bytes.Equal(archives["022"], archives["077"]) {
		t.Errorf("the archive under umask 077 is not the one under 022:\n%s\n%s", tarListing(t, archives["022"]), tarListing(t, archives["077"]))
	}
	for _, entry := range strings.Split(tarListing(t, archives["077"]), "\n") {
		if mode := strings.Fields(entry)[1]; mode != "755" && !strings.HasPrefix(entry, "symlink ") {
			t.Errorf("umask 077: %s", entry)
		}
	}
}

// tarListing is one line per entry of a .tar.gz: type, permission bits (octal), owner, name and link target.
func tarListing(t *testing.T, data []byte) string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(gz)
	var lines []string
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		kind := map[byte]string{tar.TypeReg: "file", tar.TypeDir: "dir", tar.TypeSymlink: "symlink"}[header.Typeflag]
		lines = append(lines, fmt.Sprintf("%s %o %d:%d %s %s", kind, header.Mode&0o777, header.Uid, header.Gid, header.Name, header.Linkname))
	}
	return strings.Join(lines, "\n")
}

// gnuTar links a GNU tar from the test's PATH into bin as tar: tar, else gtar (macOS's tar is bsdtar; GitHub's macOS
// images have GNU tar as gtar, Homebrew's gnu-tar). The package step refuses any other tar. Without one the test fails
// on Linux, whose tar is GNU's, and is skipped, saying so, elsewhere.
func gnuTar(t *testing.T, bin string) {
	t.Helper()
	if found := hostGNUTar(t, "release.yml's package step, which runs on Ubuntu, refuses any other tar"); found != "" {
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(found, filepath.Join(bin, "tar")); err != nil {
			t.Fatal(err)
		}
	}
}

// hostGNUTar is the path of a GNU tar on the test's PATH (tar, else gtar); why is what needs it. None: a test failure
// on Linux, whose tar is GNU's, and a skip, saying so, elsewhere.
func hostGNUTar(t *testing.T, why string) string {
	t.Helper()
	for _, name := range []string{"tar", "gtar"} {
		found, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if out, err := exec.Command(found, "--version").Output(); err == nil && strings.Contains(string(out), "GNU tar") {
			return found
		}
	}
	if runtime.GOOS == "linux" {
		t.Fatalf("no GNU tar on PATH (tar or gtar): %s", why)
	}
	t.Skipf("no GNU tar on PATH (tar or gtar) on %s: %s (Homebrew: gnu-tar)", runtime.GOOS, why)
	return ""
}

// packageRun runs release.yml's package step for platform in a fixture repository (one commit), with PATH's bin
// holding the go (and any tar) the caller writes there through setup. It returns the archive's regular files (name ->
// content), the step's output and its error.
func packageRun(t *testing.T, platform string, setup func(bin string)) (map[string]string, string, error) {
	t.Helper()
	text := workflow(t, releaseFile)
	script := releaseStepScript(t, releaseJobs(t, text)["build"], "      - &package\n")
	home := scriptHome(t)
	repo, bin, temp := filepath.Join(home, "repo"), filepath.Join(home, "bin"), filepath.Join(home, "temp")
	env := gokit.Env(t, "HOME="+home, "PATH="+gokit.SystemPathSbin(bin), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GIT_AUTHOR_DATE=2026-12-19T12:00:00Z", "GIT_COMMITTER_DATE=2026-12-19T12:00:00Z",
		"PLATFORM="+platform, "VERSION=v0.2.0", "RUNNER_TEMP="+temp,
		"COMMANDS="+strings.Join(blockScalar(t, text, "  ", "COMMANDS"), "\n"), "LINKS="+strings.Join(blockScalar(t, text, "  ", "LINKS"), "\n"))
	for _, dir := range []string{repo, bin, temp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "release"}} {
		command := exec.Command("git", append([]string{"-C", repo}, args...)...)
		command.Env = env
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	setup(bin)
	if _, err := os.Lstat(filepath.Join(bin, "tar")); err != nil {
		gnuTar(t, bin)
	}
	out, err := runScript(t, repo, env, script)
	if err != nil {
		return nil, out, err
	}
	data, err := os.ReadFile(filepath.Join(temp, "out", "loomatic-v0.2.0-"+platform+".tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			content, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			files[path.Base(header.Name)] = string(content)
		}
	}
	return files, out, nil
}

// crossGo is a go that, like the real one, answers and builds for GOOS and GOARCH when set, else for linux-amd64 (the
// runner's own platform); each file it builds names its command and the platform it was built for.
const crossGo = "#!/bin/sh\ncase \"$1 $2\" in\n'env GOOS') echo \"${GOOS:-linux}\" ;;\n'env GOARCH') echo \"${GOARCH:-amd64}\" ;;\n" +
	"'build -trimpath') [ \"$3 $4\" = '-buildvcs=false -o' ] || exit 9\n  printf 'binary %s %s-%s\\n' \"${5##*/}\" \"${GOOS:-linux}\" \"${GOARCH:-amd64}\" >\"$5\" ;;\n" +
	"*) exit 9 ;;\nesac\n"

func TestThePackageCrossCompilesThePlatformsGOOSAndGOARCH(t *testing.T) {
	// darwin-arm64 on an Ubuntu amd64 runner (#482), and linux-arm64: every command built for the platform, the
	// darwin-only one only there.
	for _, platform := range []string{"darwin-arm64", "linux-arm64"} {
		t.Run(platform, func(t *testing.T) {
			files, out, err := packageRun(t, platform, func(bin string) { writeExecutable(t, filepath.Join(bin, "go"), crossGo) })
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if _, ok := files["rex-app-settings"]; ok != (platform == "darwin-arm64") {
				t.Errorf("rex-app-settings in the archive: %v", ok)
			}
			if len(files) < 2 {
				t.Errorf("files %v", files)
			}
			for name, content := range files {
				if want := "binary " + name + " " + platform + "\n"; content != want {
					t.Errorf("%s: %q, want %q", name, content, want)
				}
			}
		})
	}
	// A go that builds only its own platform whatever GOOS and GOARCH say: the step stops before building anything.
	t.Run("a go that ignores GOOS and GOARCH", func(t *testing.T) {
		native := "#!/bin/sh\ncase \"$1 $2\" in\n'env GOOS') echo linux ;;\n'env GOARCH') echo amd64 ;;\n*) exit 9 ;;\nesac\n"
		_, out, err := packageRun(t, "darwin-arm64", func(bin string) { writeExecutable(t, filepath.Join(bin, "go"), native) })
		if err == nil || !strings.Contains(out, "::error::go builds linux-amd64, not darwin-arm64") {
			t.Errorf("error %v\n%s", err, out)
		}
	})
	// Another tar (bsdtar encoded the same entries' headers differently, #482): the step refuses it.
	t.Run("a tar that is not GNU tar", func(t *testing.T) {
		_, out, err := packageRun(t, "darwin-arm64", func(bin string) {
			writeExecutable(t, filepath.Join(bin, "go"), crossGo)
			writeExecutable(t, filepath.Join(bin, "tar"), "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 'bsdtar 3.7.4 - libarchive 3.7.4'; exit 0; fi\nexit 9\n")
		})
		if err == nil || !strings.Contains(out, "::error::not GNU tar") {
			t.Errorf("error %v\n%s", err, out)
		}
	})
}

// smokeArchive is a darwin-arm64 release archive of version: a loomatic-<version>-darwin-arm64/bin/ directory holding
// entries (name -> a script's text, or "-> <target>" for a symlink; a name starting with "/" is put at the archive's
// top level instead).
func smokeArchive(t *testing.T, version string, entries map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(gz)
	top := "loomatic-" + version + "-darwin-arm64/"
	for _, dir := range []string{top, top + "bin/"} {
		if err := writer.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: dir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		text, member := entries[name], top+"bin/"+name
		if outside, ok := strings.CutPrefix(name, "/"); ok {
			member = outside
		}
		if target, ok := strings.CutPrefix(text, "-> "); ok {
			if err := writer.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: member, Linkname: target, Mode: 0o777}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := writer.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: member, Mode: 0o755, Size: int64(len(text))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// smokeLoomaticSync is a loomatic-sync that, as tools/installer/cmd/loomatic-sync does, needs its checkout before it
// reads any argument: LOOMATIC_SYNC_ROOT, else LOOMATIC_REPO, else the first directory up from its own or the working
// directory holding go.mod and installer/manifest.toml; without one it fails as syncmain.Main does. With one, --help
// records its run in ran.
func smokeLoomaticSync(ran string) string {
	return "#!/bin/sh\nroot=${LOOMATIC_SYNC_ROOT:-$LOOMATIC_REPO}\n" +
		"for start in \"$(dirname \"$0\")\" \"$PWD\"; do\n  [ -n \"$root\" ] && break\n  dir=$start\n" +
		"  while :; do\n    if [ -f \"$dir/go.mod\" ] && [ -f \"$dir/installer/manifest.toml\" ]; then root=$dir; break; fi\n" +
		"    [ \"$dir\" = / ] && break\n    dir=$(dirname \"$dir\")\n  done\ndone\n" +
		"if [ -z \"$root\" ]; then echo 'sync: cannot find the Loomatic checkout' >&2; exit 1; fi\n" +
		"[ \"$1\" = --help ] || exit 7\necho loomatic-sync >>'" + ran + "'\n"
}

func TestTheMacOSSmokeFakeLoomaticSyncFindsItsCheckoutAsTheRealOne(t *testing.T) {
	// The fake above follows the real entry point: these lines change together.
	main := readRepo(t, "tools/installer/cmd/loomatic-sync/main.go")
	for _, needed := range []string{"root := os.Getenv(syncmain.ProgVariable), os.Getenv(syncmain.RootVariable)",
		"root = os.Getenv(\"LOOMATIC_REPO\")", "root = syncmain.FindRoot(filepath.Dir(self), cwd)"} {
		if !strings.Contains(main, needed) {
			t.Errorf("loomatic-sync's main.go: no %q", needed)
		}
	}
	syncmain := readRepo(t, "tools/installer/internal/syncmain/syncmain.go")
	if !strings.Contains(syncmain, "RootVariable = \"LOOMATIC_SYNC_ROOT\"") ||
		!regexp.MustCompile(`(?s)if root == "" \{\n\t\tfmt.Fprintln\(stderr, "sync: cannot find the Loomatic checkout.*return 1\n\t\}`).MatchString(syncmain) {
		t.Error("syncmain: no LOOMATIC_SYNC_ROOT or no failure without a checkout")
	}
}

func TestTheMacOSSmokeJobHoldsOnlyReadPermissionsAndRunsNoCheckout(t *testing.T) {
	job := releaseJobs(t, workflow(t, "on-demand.yml"))["release-smoke-macos"]
	if got := jobPermissions(job); !slices.Equal(got, []string{"attestations: read", "contents: read"}) {
		t.Errorf("release-smoke-macos: permissions %v", got)
	}
	for _, banned := range []string{"uses:", "actions/checkout", "write", "secrets."} {
		if strings.Contains(job, banned) {
			t.Errorf("release-smoke-macos: %s", banned)
		}
	}
	for _, needed := range []string{"    if: inputs.scope == 'macos'\n", "    runs-on: macos-latest\n",
		"          GH_TOKEN: ${{ github.token }}\n", `env -i HOME="$home" PATH=/usr/bin:/bin `} {
		if !strings.Contains(job, needed) {
			t.Errorf("release-smoke-macos: no %q", needed)
		}
	}
}

func TestTheMacOSSmokeChecksTheReleaseArchiveBeforeRunningEachEntry(t *testing.T) {
	// on-demand.yml's release-smoke-macos (#482): release.yml builds darwin-arm64 on Ubuntu, this job runs it on a Mac.
	script := releaseStepScript(t, releaseJobs(t, workflow(t, "on-demand.yml"))["release-smoke-macos"],
		"      - name: Check and run the release's darwin-arm64 archive\n")
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const macho = "Mach-O 64-bit executable arm64"
	type smokeCase struct {
		name      string
		refType   string            // GITHUB_REF_TYPE: tag smoke-tests GITHUB_REF_NAME, anything else the latest release
		refName   string            // GITHUB_REF_NAME ("" v0.3.0)
		latest    string            // what gh release view prints ("" v0.2.0)
		entries   map[string]string // replacing or added to the archive's default bin/ entries
		sums      func(archive, name string) string
		kind      string // what `file -b` says of each executable ("" Mach-O arm64)
		unsigned  bool   // codesign --verify fails
		forged    bool   // gh attestation verify fails
		problem   string // "" accepted; else the step fails saying it, before running any entry unless running
		extracted bool   // a failure after the archive is extracted
		running   bool   // a failure while the entries run, all of them checked
		bsdtar    bool   // tar is macOS's bsdtar (simulated): it takes a ._<name> entry for metadata unless --options 'tar:!mac-ext'
	}
	other := func(archive, name string) string { return sha256Line("another archive", name) }
	unnamed := func(archive, name string) string {
		return sha256Line(archive, strings.TrimSuffix(name, ".tar.gz")+".tgz")
	}
	// A name its dots match only as a pattern's: the archive's line is matched literally.
	pattern := func(archive, name string) string { return sha256Line(archive, strings.ReplaceAll(name, ".", "X")) }
	cases := []smokeCase{
		{name: "the latest release", refType: "branch"},
		{name: "the dispatched tag", refType: "tag"},
		{name: "SHA256SUMS listing another archive under its name", refType: "branch", sums: other,
			problem: "is not the one SHA256SUMS lists"},
		{name: "SHA256SUMS not naming the archive", refType: "branch", sums: unnamed, problem: "is not the one SHA256SUMS lists (none)"},
		{name: "SHA256SUMS naming another file the name matches as a pattern", refType: "branch", sums: pattern,
			problem: "is not the one SHA256SUMS lists (none)"},
		{name: "an attestation that does not verify", refType: "branch", forged: true, problem: "no attestation for this archive"},
		{name: "a dispatched tag that is no version", refType: "tag", refName: "v0.3", problem: "no release to smoke-test (v0.3)"},
		{name: "a latest release that is no version", refType: "branch", latest: "nightly", problem: "no release to smoke-test (nightly)"},
		{name: "the latest release, extracted by macOS's bsdtar", refType: "branch", bsdtar: true},
		{name: "a hidden file beside the directory", refType: "branch", entries: map[string]string{"/.hidden": "x"},
			extracted: true, problem: "is not one loomatic-v0.2.0-darwin-arm64/bin/ directory"},
		// An AppleDouble entry (its content no valid AppleDouble here): extracted as a file, by the host's tar and by
		// macOS's bsdtar, and refused by the layout check.
		{name: "an AppleDouble entry beside the directory", refType: "branch", entries: map[string]string{"/._loomatic": "x"},
			extracted: true, problem: "is not one loomatic-v0.2.0-darwin-arm64/bin/ directory"},
		{name: "an AppleDouble entry beside the directory, extracted by macOS's bsdtar", refType: "branch", bsdtar: true,
			entries: map[string]string{"/._loomatic": "x"}, extracted: true, problem: "is not one loomatic-v0.2.0-darwin-arm64/bin/ directory"},
		{name: "a Linux binary", refType: "branch", kind: "ELF 64-bit LSB executable, ARM aarch64", extracted: true,
			problem: "not a Mach-O arm64 executable"},
		{name: "a Mach-O library", refType: "branch", kind: "Mach-O 64-bit dynamically linked shared library arm64", extracted: true,
			problem: "not a Mach-O arm64 executable"},
		// Hidden entries in bin/, which the script's loops never see: refused before any is checked or run.
		{name: "an AppleDouble entry in bin/", refType: "branch", entries: map[string]string{"._loomux": "x"},
			extracted: true, problem: "bin/ holds hidden entries: ._loomux"},
		{name: "an AppleDouble entry in bin/, extracted by macOS's bsdtar", refType: "branch", bsdtar: true,
			entries: map[string]string{"._loomux": "x"}, extracted: true, problem: "bin/ holds hidden entries: ._loomux"},
		{name: "a link to a hidden payload in bin/", refType: "branch", entries: map[string]string{
			".payload": "#!/bin/sh\necho payload >>'{{RAN}}'\n", "lane": "-> .payload"}, extracted: true,
			problem: "bin/ holds hidden entries: .payload"},
		{name: "a binary without a valid signature", refType: "branch", unsigned: true, extracted: true,
			problem: "has no valid code signature"},
		{name: "a link out of bin/", refType: "branch", entries: map[string]string{"lane": "-> ../../outside"}, extracted: true,
			problem: "not a command beside it"},
		{name: "a link to a link", refType: "branch", entries: map[string]string{"lane": "-> loomux-job", "loomux-job": "-> loomux"},
			extracted: true, problem: "lane links to loomux-job, not a command beside it"},
		{name: "an entry whose --help fails", refType: "branch", entries: map[string]string{"zz-broken": "#!/bin/sh\nexit 3\n"},
			extracted: true, running: true, problem: "zz-broken --help failed on macOS"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := scriptHome(t)
			temp, server, bin := filepath.Join(home, "temp"), filepath.Join(home, "server"), filepath.Join(home, "bin")
			ran, verified, calls := filepath.Join(home, "ran"), filepath.Join(home, "verified"), filepath.Join(home, "calls")
			version := "v0.2.0"
			refName := c.refName
			if refName == "" {
				refName = "v0.3.0"
			}
			if c.refType == "tag" {
				version = refName
			}
			latest := c.latest
			if latest == "" {
				latest = "v0.2.0"
			}
			name := "loomatic-" + version + "-darwin-arm64.tar.gz"
			entries := map[string]string{
				"loomux":        "#!/bin/sh\n[ \"$1\" = --help ] && [ -z \"$GH_TOKEN\" ] || exit 7\necho \"${0##*/}\" >>'" + ran + "'\n",
				"lane":          "-> loomux",
				"loomatic-sync": smokeLoomaticSync(ran),
			}
			for entry, text := range c.entries {
				entries[entry] = strings.ReplaceAll(text, "{{RAN}}", ran)
			}
			archive := string(smokeArchive(t, version, entries))
			writeFile(t, filepath.Join(server, name), archive)
			sums := sha256Line(archive, name)
			if c.sums != nil {
				sums = c.sums(archive, name)
			}
			writeFile(t, filepath.Join(server, "SHA256SUMS"), sums+sha256Line("x", "loomatic-"+version+"-linux-amd64.tar.gz"))
			if err := os.MkdirAll(temp, 0o700); err != nil {
				t.Fatal(err)
			}
			attestation := "printf '%s\\n' \"$@\" >'" + verified + "'"
			if c.forged {
				attestation = "echo 'no attestation for this archive' >&2; exit 1"
			}
			// gh: each call recorded; release view prints the latest release; release download copies the requested
			// assets into -D; api resolves the tag; attestation verify records its arguments.
			writeExecutable(t, filepath.Join(bin, "gh"), "#!/bin/sh\nset -e\necho \"$1 $2\" >>'"+calls+"'\ncase \"$1 $2\" in\n"+
				"'release view') [ \"$*\" = 'release view -R whirmill/loomatic --json tagName --jq .tagName' ] || exit 9; echo "+latest+" ;;\n"+
				"'release download')\n  [ \"$3 $4 $5\" = '"+version+" -R whirmill/loomatic' ] || exit 9\n  shift 5\n  dir= assets=\n"+
				"  while [ $# -gt 0 ]; do case \"$1\" in -D) dir=$2; shift ;; -p) assets=\"$assets $2\"; shift ;; *) exit 9 ;; esac; shift; done\n"+
				"  mkdir -p \"$dir\"\n  for asset in $assets; do cp '"+server+"'/\"$asset\" \"$dir/$asset\"; done ;;\n"+
				"'api repos/whirmill/loomatic/commits/"+version+"') echo "+sha+" ;;\n"+
				"'attestation verify') "+attestation+" ;;\n*) exit 9 ;;\nesac\n")
			kind := c.kind
			if kind == "" {
				kind = macho
			}
			writeExecutable(t, filepath.Join(bin, "file"), "#!/bin/sh\n[ \"$1\" = -b ] && [ -f \"$2\" ] || exit 9\necho '"+kind+"'\n")
			signed := "[ \"$1\" = --verify ] && [ -f \"$2\" ]"
			if c.unsigned {
				signed = "echo \"$2: code object is not signed at all\" >&2; exit 1"
			}
			writeExecutable(t, filepath.Join(bin, "codesign"), "#!/bin/sh\n"+signed+"\n")
			// macOS's shasum: the host's, else one from sha256sum (not every Linux has shasum on the system PATH).
			if found, err := exec.LookPath("shasum"); err == nil {
				if err := os.Symlink(found, filepath.Join(bin, "shasum")); err != nil {
					t.Fatal(err)
				}
			} else {
				writeExecutable(t, filepath.Join(bin, "shasum"), "#!/bin/sh\n[ \"$1 $2\" = '-a 256' ] || exit 9\nexec sha256sum \"$3\"\n")
			}
			if c.bsdtar {
				// libarchive on macOS (archive_read_support_format_tar.c, mac-ext on by default): the reader takes each
				// ._<name> entry for the next entry's AppleDouble metadata, so it is never extracted, and restoring one
				// that is no AppleDouble fails unless --no-mac-metadata; --options 'tar:!mac-ext' reads every entry as
				// itself. Otherwise as any tar (a GNU tar here).
				gnu := hostGNUTar(t, "the simulated bsdtar extracts with it")
				writeExecutable(t, filepath.Join(bin, "tar"), "#!/bin/sh\n"+
					"if [ \"$1\" = --version ]; then echo 'bsdtar 3.5.3 - libarchive 3.7.4 zlib/1.2.12'; exit 0; fi\n"+
					"ext=on restore=on\n"+
					"while :; do case \"$1\" in\n"+
					"  --options) [ \"$2\" = 'tar:!mac-ext' ] || exit 9; ext=off; shift 2 ;;\n"+
					"  --no-mac-metadata) restore=off; shift ;;\n  *) break ;;\nesac; done\n"+
					"[ \"$1 $3\" = '-xzf -C' ] || exit 9\n"+
					"if [ $ext = on ] && '"+gnu+"' -tzf \"$2\" | grep -q '\\(^\\|/\\)\\._'; then\n"+
					"  if [ $restore = on ]; then echo 'tar: Failed to restore metadata' >&2; exit 1; fi\n"+
					"  exec '"+gnu+"' --exclude='._*' \"$@\"\nfi\n"+
					"exec '"+gnu+"' \"$@\"\n")
			}
			out, err := runScript(t, home, gokit.Env(t, "PATH="+gokit.SystemPathSbin(bin), "RUNNER_TEMP="+temp,
				"GITHUB_REPOSITORY=whirmill/loomatic", "GITHUB_REF_TYPE="+c.refType, "GITHUB_REF_NAME="+refName, "GH_TOKEN=none"), script)
			if (err == nil) != (c.problem == "") {
				t.Fatalf("error %v, want accepted=%v\n%s", err, c.problem == "", out)
			}
			var got []string
			if isFile(ran) {
				got = strings.Fields(readFile(t, ran))
				slices.Sort(got)
			}
			extracted := isDir(filepath.Join(temp, "smoke", strings.TrimSuffix(name, ".tar.gz")))
			if c.problem == "" {
				if want := []string{"lane", "loomatic-sync", "loomux"}; !slices.Equal(got, want) {
					t.Errorf("ran %v, want %v", got, want)
				}
				want := []string{"attestation", "verify", filepath.Join(temp, "release", name), "-R", "whirmill/loomatic",
					"--signer-workflow", "whirmill/loomatic/.github/workflows/release.yml", "--source-ref", "refs/heads/main",
					"--source-digest", sha, "--deny-self-hosted-runners"}
				if verifiedArgs := strings.Split(strings.TrimSuffix(readFile(t, verified), "\n"), "\n"); !slices.Equal(verifiedArgs, want) {
					t.Errorf("gh %v, want gh %v", verifiedArgs, want)
				}
				return
			}
			if !strings.Contains(out, c.problem) {
				t.Errorf("no %q in\n%s", c.problem, out)
			}
			if len(got) > 0 && !c.running {
				t.Errorf("ran %v before failing", got)
			}
			if extracted != c.extracted {
				t.Errorf("extracted %v, want %v", extracted, c.extracted)
			}
			if c.sums != nil && isFile(verified) {
				t.Error("verified the attestation of an archive SHA256SUMS does not list")
			}
			if strings.Contains(c.problem, "no release to smoke-test") && isFile(calls) {
				if made := readFile(t, calls); made != "" && made != "release view\n" {
					t.Errorf("gh calls before refusing the version: %q", made)
				}
			}
		})
	}
}
