package repo

// The release workflow (.github/workflows/release.yml, issue #330 part 1; docs/bootstrap.md, "Releases"): it runs only
// on a push to main and releases only the merge of a develop -> main promotion, versioned from the previous vX.Y.Z tag
// (minor, or patch for a `fix` title); it builds every Go command installer/manifest.toml builds, and their links, plus
// the installer, natively on darwin-arm64, linux-amd64 and linux-arm64, into archives mise's github: backend can pick,
// with SHA256SUMS and build provenance; each job holds only its permissions, releases never race, and a reproduce job
// rebuilds one platform with the build's own steps and compares it with the release.

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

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

func TestTheReleaseBuildsNativelyOnThreePlatformsWithoutACache(t *testing.T) {
	text := workflow(t, releaseFile)
	build := releaseJobs(t, text)["build"]
	matrix := "        include:\n" +
		"          - platform: darwin-arm64\n            runner: macos-15\n" +
		"          - platform: linux-amd64\n            runner: ubuntu-24.04\n" +
		"          - platform: linux-arm64\n            runner: ubuntu-24.04-arm\n" +
		"    runs-on: ${{ matrix.runner }}\n"
	if !strings.Contains(build, matrix) {
		t.Error("build: not the three native platforms")
	}
	for _, needed := range []string{
		`native="$(go env GOOS)-$(go env GOARCH)"`, `if [ "$native" != "$PLATFORM" ]; then`,
		"          go mod download\n          go mod verify\n",
		`go build -trimpath -buildvcs=false -o "$stage/$name/bin/$command" "./$package"`,
		"          cache: false\n",
	} {
		if !strings.Contains(build, needed) {
			t.Errorf("build: no %q", needed)
		}
	}
	for _, banned := range []string{"GOOS:", "GOARCH:", "GOOS=", "GOARCH=", "cache: true", "actions/cache"} {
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
	if !strings.Contains(jobs["release"], "cat loomatic-*.tar.gz.sha256 | LC_ALL=C sort -k 2 >SHA256SUMS") ||
		!strings.Contains(jobs["release"], "archives/loomatic-*.tar.gz archives/SHA256SUMS") {
		t.Error("release: not the archives and SHA256SUMS")
	}
	if !regexp.MustCompile(`(?m)^      - uses: actions/attest-build-provenance@[0-9a-f]{40} # v\d+\.\d+\.\d+\n        with:\n          subject-path: archives/loomatic-\*\.tar\.gz$`).MatchString(jobs["attest"]) {
		t.Error("attest: no build provenance of the archives")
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
	// The same checkout as the other workflows.
	checkout := regexp.MustCompile(`uses: (actions/checkout@[0-9a-f]{40} # v[0-9.]+)`)
	if mine, theirs := checkout.FindStringSubmatch(workflow(t, releaseFile)), checkout.FindStringSubmatch(workflow(t, "pr-gate.yml")); mine == nil || theirs == nil || mine[1] != theirs[1] {
		t.Error("release.yml's checkout is not pr-gate.yml's")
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
		!strings.Contains(reproduce, "      PLATFORM: linux-amd64\n") {
		t.Error("reproduce: not the build's steps for linux-amd64")
	}
	for _, needed := range []string{
		`gh release download "$VERSION" -R "$GITHUB_REPOSITORY" -p SHA256SUMS`,
		`if [ -z "$published" ] || [ "$published" != "$rebuilt" ]; then`,
		"--source-ref refs/heads/main --deny-self-hosted-runners",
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
// that prints pulls (the API's commits/<sha>/pulls, `{{SHA}}` replaced). It returns the step's outputs and its error.
func planRun(t *testing.T, pulls string, tags map[string]string, tagHead string) (map[string]string, error) {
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
	pullsFile := filepath.Join(home, "pulls.json")
	writeFile(t, pullsFile, strings.ReplaceAll(pulls, "{{SHA}}", sha))
	writeFile(t, filepath.Join(bin, "gh"), "#!/bin/sh\n[ \"$1 $2\" = \"api repos/whirmill/loomatic/commits/"+sha+"/pulls\" ] || exit 9\nexec cat '"+pullsFile+"'\n")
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
