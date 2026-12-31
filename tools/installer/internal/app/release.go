package app

// The binary source (#330 part 2): where Loomatic's Go commands (the go sync roots) come from. `source`, the default,
// builds them from the checkout with the pinned Go (gobuild.go). `release`, opt-in, installs the release whose tag is
// exactly the checkout's commit through mise's github: backend and places its commands instead: never a release of
// another commit. When the checkout is not a release tag's commit, or its release cannot be had, the commands are built
// locally where the pinned Go is, and otherwise the install stops (exit 69) saying why; a release that fails its checks
// (SHA256SUMS, its provenance attestation, a mise too old to verify it) is refused, never installed and never replaced
// by a local build.
//
// The tag: the public remote's (git ls-remote of ReleaseRemote, no login) must name the checkout's commit, so a local
// tag that drifted or was moved never selects another commit's release (a mismatch is refused). The checksums: a tag's
// commit cannot carry its own release's digests (the archives are built after it), so an explicit install fetches the
// release's SHA256SUMS (curl -q, HTTPS only, bounded in size and time, redirects only to GitHub's download hosts),
// takes this platform's one line and writes a machine-local mise config and mise.lock (format 4: the asset's url, its
// sha256 and `provenance = "github-attestations"`) in a scratch directory, then runs `mise install --locked
// github:whirmill/loomatic` in an environment of its own (releaseMiseEnv: no inherited MISE_* setting but the data,
// cache and state directories) with provenance verification forced on at install time (locked_verify_provenance: a
// locked install otherwise trusts the lock's provenance line and checks only the digest) and API failures fatal. mise
// refuses an archive whose digest is not SHA256SUMS' and one whose GitHub attestation for the repository it cannot
// verify; the attestation binds the repository, not the workflow or the commit (the remote tag check covers the
// commit). A receipt (ReleaseReceipt: tag, platform, digest, commit, install directory) records the verified install;
// the configuration-only sync, which downloads nothing, and installer/sync, which runs the release's loomatic-sync where
// the pinned Go is missing, trust an installed release only through it, for the checkout's very commit.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
)

const (
	// BinarySourceKey is the install record's key for the binary source (absent: SourceBuild).
	BinarySourceKey = "binary_source"
	SourceBuild     = "source"
	SourceRelease   = "release"
	// ReleaseRepository publishes the releases (.github/workflows/release.yml).
	ReleaseRepository = "whirmill/loomatic"
	// ReleaseMiseKey is the mise tool of the releases; ReleaseInstallsName its directory under mise's installs.
	ReleaseMiseKey      = "github:" + ReleaseRepository
	ReleaseInstallsName = "github-whirmill-loomatic"
	// ReleaseMiseFloor is the oldest mise known to verify a github: tool's attestation and to refuse a lock that
	// requires provenance with the verification off (installer/mise.lock's oldest mise, docs/package-sources.md).
	ReleaseMiseFloor = "2026.11.8"
	// ReleaseRemote is the public remote whose tags name the releases' commits (git ls-remote, no login).
	ReleaseRemote = "https://github.com/" + ReleaseRepository + ".git"
	// ReleaseReceipt is the verified install's receipt under the home: one line
	// `<tag> <platform> <sha256> <commit> <dir>`.
	ReleaseReceipt = paths.State + "/release-install"
	// UnavailableExit is a needed tool or release missing (EX_UNAVAILABLE, installer/sync's 69).
	UnavailableExit = 69
	// ReleaseSumsLimit bounds SHA256SUMS (three lines today); ReleaseFetchSeconds each request.
	ReleaseSumsLimit    = 64 << 10
	ReleaseFetchSeconds = 30
	releaseRedirects    = 3
)

var (
	// BinarySources are the --binary-source choices, the default first.
	BinarySources = []string{SourceBuild, SourceRelease}
	// ReleaseDownload is where a tag's assets are: <ReleaseDownload>/<tag>/<asset>.
	ReleaseDownload = "https://github.com/" + ReleaseRepository + "/releases/download"
	// ReleaseHosts are the hosts a SHA256SUMS request may be redirected to (GitHub's release asset hosts), HTTPS only.
	ReleaseHosts = []string{"github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"}
	releaseTag   = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	sumsLine     = regexp.MustCompile(`^([0-9a-f]{64})  ([A-Za-z0-9._-]+)$`)
	sha256Hex    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitHex    = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	// releaseSettings are the mise settings the release install forces on, each checked with `mise settings get` before
	// the install: a mise that does not honor one is refused.
	releaseSettings = [][2]string{{"MISE_GITHUB_ATTESTATIONS", "github_attestations"},
		{"MISE_GITHUB_GITHUB_ATTESTATIONS", "github.github_attestations"},
		{"MISE_LOCKED_VERIFY_PROVENANCE", "locked_verify_provenance"},
		{"MISE_PROVENANCE_API_FAILURES_FATAL", "provenance_api_failures_fatal"}}
	miseVersion = regexp.MustCompile(`^(?:mise )?([0-9]+)\.([0-9]+)\.([0-9]+)`)
	// releasePlatforms maps GOOS-GOARCH to the release asset's platform and mise's lock platform.
	releasePlatforms = map[string][2]string{"darwin-arm64": {"darwin-arm64", "macos-arm64"},
		"linux-amd64": {"linux-amd64", "linux-x64"}, "linux-arm64": {"linux-arm64", "linux-arm64"}}
)

// Unavailable is an install that cannot go on without something missing (a release, the pinned Go): exit 69.
type Unavailable struct{ Message string }

func (e *Unavailable) Error() string { return e.Message }

// ExitCode is UnavailableExit.
func (e *Unavailable) ExitCode() int { return UnavailableExit }

// releaseState is a run's decision about the release, made once.
type releaseState struct {
	decided bool
	tag     string // the checkout's release tag (vX.Y.Z), "" when it is none
	commit  string // the checkout's commit
	bin     string // the verified release's bin directory, "" when its commands are not taken from it
	why     string // why they are not, for the lines and the refusals
	logged  bool
	receipt string // the line RecordRelease writes for the release this run installed
}

// ReleasePlatform is this machine's release asset platform (darwin-arm64, linux-amd64, linux-arm64) and mise's lock
// platform for it; ok false on a platform the releases do not cover.
func ReleasePlatform() (asset, lock string, ok bool) {
	names, ok := releasePlatforms[runtime.GOOS+"-"+runtime.GOARCH]
	return names[0], names[1], ok
}

// ReleaseAsset is the archive of tag for asset platform.
func ReleaseAsset(tag, platform string) string { return "loomatic-" + tag + "-" + platform + ".tar.gz" }

// BinarySource is this run's binary source: --binary-source, else the install record's, else SourceBuild.
func (a *App) BinarySource() string {
	if a.ToldBinarySource != "" {
		return a.ToldBinarySource
	}
	if recorded, _ := a.ReadInstallRecord().Value(BinarySourceKey).(string); slices.Contains(BinarySources, recorded) {
		return recorded
	}
	return SourceBuild
}

// gitOutput runs git in the checkout (bounded), its trimmed output; ok false on any failure.
func (a *App) gitOutput(args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(a.ctx, 60*time.Second)
	defer cancel()
	git := a.Which("git")
	if git == "" {
		return "", false
	}
	cmd := exec.CommandContext(ctx, git, append([]string{"-C", a.RepoRoot}, args...)...)
	// The checkout's own repository, never one an inherited GIT_DIR or GIT_WORK_TREE (a git hook's) names.
	cmd.Env = append(withoutEnv(a.env(), func(name string) bool { return slices.Contains(repositoryVariables, name) }),
		"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	var out bytes.Buffer
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return "", false
	}
	return strings.TrimSpace(out.String()), true
}

// CheckoutRelease is the release tag the checkout is exactly (HEAD carries one vX.Y.Z tag and the Go sources it
// builds from, go.mod, go.sum, internal/ and tools/, have no local change, untracked files included) and its commit,
// or "" and why not.
func (a *App) CheckoutRelease() (string, string, string) {
	commit, ok := a.gitOutput("rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if !ok || !commitHex.MatchString(commit) {
		return "", "", a.RepoRoot + " is not a Git checkout with a commit"
	}
	short := commit[:min(12, len(commit))]
	listed, _ := a.gitOutput("tag", "--points-at", "HEAD")
	var tags []string
	for _, name := range strings.Fields(listed) {
		if releaseTag.MatchString(name) {
			tags = append(tags, name)
		}
	}
	switch {
	case len(tags) == 0:
		return "", commit, "the checkout's commit " + short + " is not a release tag's (vX.Y.Z)"
	case len(tags) > 1:
		return "", commit, "the checkout's commit " + short + " carries more than one release tag (" +
			strings.Join(tags, ", ") + ")"
	}
	changes, ok := a.gitOutput("status", "--porcelain", "--untracked-files=all", "--", "go.mod", "go.sum", "internal",
		"tools")
	if !ok {
		return "", commit, "git status failed in " + a.RepoRoot
	}
	if changes != "" {
		return "", commit, "the checkout (" + tags[0] + ") has local changes in the Go sources (go.mod, go.sum, internal/, " +
			"tools/)"
	}
	return tags[0], commit, ""
}

// repositoryVariables point git at another repository or work tree than the one it is run on.
var repositoryVariables = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
	"GIT_OBJECT_DIRECTORY", "GIT_NAMESPACE"}

// withoutEnv is environ without the KEY=VALUE entries whose key drop reports.
func withoutEnv(environ []string, drop func(string) bool) []string {
	var out []string
	for _, entry := range environ {
		if name, _, ok := cut(entry); ok && !drop(name) {
			out = append(out, entry)
		}
	}
	return out
}

// RemoteTagCommit checks the public remote's tag against commit: git ls-remote of ReleaseRemote, the tag's commit (its
// peeled ^{} line for an annotated one). Unreachable, or a tag the remote does not have, is unavailable; another commit
// is refused. Isolated from every configuration that could rewrite the url or allow another protocol: no inherited
// GIT_* variable (GIT_CONFIG_COUNT, GIT_CONFIG_PARAMETERS, GIT_DIR, GIT_SSL_NO_VERIFY, ...), no system or global
// configuration, and run from a fresh scratch directory under GIT_CEILING_DIRECTORIES, so no repository's .git/config
// (url.*.insteadOf, protocol.file.allow) is read; no login and no prompt.
func (a *App) RemoteTagCommit(tag, commit string) error {
	git := a.Which("git")
	if git == "" {
		return &fetchError{message: "git is missing, so the public remote's " + tag + " cannot be checked"}
	}
	directory, err := os.MkdirTemp("", "loomatic-remote-tag-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	scratch := resolvedDir(directory)
	work := filepath.Join(scratch, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(a.ctx, (ReleaseFetchSeconds+5)*time.Second)
	defer cancel()
	ref := "refs/tags/" + tag
	cmd := exec.CommandContext(ctx, git, "-c", "credential.helper=", "-c", "protocol.allow=never", "-c",
		"protocol.https.allow=always", "ls-remote", "--tags", "--", ReleaseRemote, ref, ref+"^{}")
	cmd.Dir = work
	cmd.Env = append(withoutEnv(a.env(), func(name string) bool { return strings.HasPrefix(name, "GIT_") }),
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CEILING_DIRECTORIES="+scratch, "LC_ALL=C", "GIT_HTTP_LOW_SPEED_LIMIT=1",
		"GIT_HTTP_LOW_SPEED_TIME="+strconv.Itoa(ReleaseFetchSeconds))
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return &fetchError{message: fmt.Sprintf("the public remote %s cannot be reached (git ls-remote: %v): %s",
			ReleaseRemote, err, strings.TrimSpace(errOut.String()))}
	}
	direct, peeled := "", ""
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		hash, name, found := strings.Cut(line, "\t")
		if !found || !commitHex.MatchString(hash) {
			continue
		}
		switch name {
		case ref:
			direct = hash
		case ref + "^{}":
			peeled = hash
		}
	}
	remote := peeled
	if remote == "" {
		remote = direct
	}
	switch {
	case remote == "":
		return &fetchError{message: "the public remote " + ReleaseRemote + " has no tag " + tag}
	case remote != commit:
		return &fetchError{true, fmt.Sprintf("the public remote's %s is commit %s, not the checkout's %s", tag, remote,
			commit)}
	}
	return nil
}

// releaseVersion is mise's version of tag (vX.Y.Z: X.Y.Z).
func releaseVersion(tag string) string { return strings.TrimPrefix(tag, "v") }

// ReleaseInstallDir is where mise installs tag's release for this run's home.
func (a *App) ReleaseInstallDir(tag string) string {
	return filepath.Join(a.MiseInstalls(a.MiseDataEnv()), ReleaseInstallsName, releaseVersion(tag))
}

// releaseRefused is a release that failed a check: refused, never installed and never replaced by a local build.
func releaseRefused(tag, format string, args ...any) error {
	return runner.Errorf("binary source release: refusing the release %s: %s", tag, fmt.Sprintf(format, args...))
}

// fetchError is a SHA256SUMS that could not be had (unavailable: the release may not be published yet) or one that is
// refused (a check failed).
type fetchError struct {
	refused bool
	message string
}

func (e *fetchError) Error() string { return e.message }

// allowedRedirect reports location (an absolute URL) is an HTTPS URL on one of ReleaseHosts.
func allowedRedirect(location string) bool {
	parsed, err := url.Parse(location)
	return err == nil && parsed.Scheme == "https" && parsed.User == nil && parsed.Port() == "" &&
		slices.Contains(ReleaseHosts, parsed.Hostname())
}

// FetchReleaseSums fetches tag's SHA256SUMS with curl into memory: HTTPS only, each request bounded by
// ReleaseFetchSeconds and the body by ReleaseSumsLimit, at most releaseRedirects redirects, each to an HTTPS URL on
// ReleaseHosts (curl follows none itself).
func (a *App) FetchReleaseSums(tag string) ([]byte, error) {
	curl := a.Which("curl")
	if curl == "" {
		return nil, &fetchError{message: "curl is missing, so its SHA256SUMS cannot be fetched"}
	}
	scratch, err := os.MkdirTemp("", "loomatic-release-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	body := filepath.Join(scratch, "SHA256SUMS")
	location := ReleaseDownload + "/" + tag + "/SHA256SUMS"
	for hop := 0; ; hop++ {
		_ = os.Remove(body)
		ctx, cancel := context.WithTimeout(a.ctx, (ReleaseFetchSeconds+5)*time.Second)
		// -q first: no ~/.curlrc (it could follow redirects or weaken TLS); curl follows no redirect itself.
		cmd := exec.CommandContext(ctx, curl, "-q", "--silent", "--show-error", "--proto", "=https", "--proto-redir",
			"=https", "--max-time",
			strconv.Itoa(ReleaseFetchSeconds), "--max-filesize", strconv.Itoa(ReleaseSumsLimit), "--output", body,
			"--write-out", "%{http_code} %{redirect_url}", "--", location)
		cmd.Env = a.env()
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		runErr := cmd.Run()
		cancel()
		status, redirect, _ := strings.Cut(strings.TrimSpace(out.String()), " ")
		if runErr != nil {
			if exit, ok := runErr.(*exec.ExitError); ok && exit.ExitCode() == 63 {
				return nil, &fetchError{true, fmt.Sprintf("its SHA256SUMS is larger than %d bytes", ReleaseSumsLimit)}
			}
			return nil, &fetchError{message: fmt.Sprintf("fetching %s failed (%v): %s", location, runErr,
				strings.TrimSpace(errOut.String()))}
		}
		switch status {
		case "200":
			data, err := os.ReadFile(body)
			if err != nil {
				return nil, err
			}
			if len(data) > ReleaseSumsLimit {
				return nil, &fetchError{true, fmt.Sprintf("its SHA256SUMS is larger than %d bytes", ReleaseSumsLimit)}
			}
			return data, nil
		case "301", "302", "303", "307", "308":
			if hop >= releaseRedirects {
				return nil, &fetchError{true, "its SHA256SUMS redirects more than " + strconv.Itoa(releaseRedirects) +
					" times"}
			}
			if !allowedRedirect(redirect) {
				return nil, &fetchError{true, fmt.Sprintf("its SHA256SUMS redirects to %s, not an HTTPS URL on %s",
					py.ReprString(redirect), strings.Join(ReleaseHosts, ", "))}
			}
			location = redirect
		case "404":
			return nil, &fetchError{message: "it is not published (" + location + " is not found)"}
		default:
			return nil, &fetchError{message: fmt.Sprintf("fetching %s answered HTTP %s", location, status)}
		}
	}
}

// ReleaseDigest is asset's sha256 in a SHA256SUMS: every line `<64 hex>  <name>`, each name once, asset's present.
func ReleaseDigest(sums []byte, asset string) (string, error) {
	text := strings.TrimSuffix(string(sums), "\n")
	if text == "" {
		return "", errors.New("its SHA256SUMS is empty")
	}
	seen := map[string]bool{}
	digest := ""
	for index, line := range strings.Split(text, "\n") {
		match := sumsLine.FindStringSubmatch(line)
		if match == nil {
			return "", fmt.Errorf("its SHA256SUMS line %d is not `<sha256>  <file>`: %s", index+1, py.ReprString(line))
		}
		if seen[match[2]] {
			return "", fmt.Errorf("its SHA256SUMS lists %s more than once", match[2])
		}
		seen[match[2]] = true
		if match[2] == asset {
			digest = match[1]
		}
	}
	if digest == "" {
		return "", fmt.Errorf("its SHA256SUMS lists no %s", asset)
	}
	return digest, nil
}

// releaseLock is the machine-local mise.lock of tag's release on lock platform: its url, digest and provenance.
func releaseLock(tag, lockPlatform, assetURL, digest string) string {
	version := releaseVersion(tag)
	return fmt.Sprintf("lockfile_version = 4\n\n[[tools.%[1]q]]\nversion = %[2]q\nbackend = %[1]q\nspecifiers = [%[2]q]\n\n"+
		"[tools.%[1]q.\"platforms.%[3]s\"]\nchecksum = \"sha256:%[4]s\"\nurl = %[5]q\nprovenance = \"github-attestations\"\n",
		ReleaseMiseKey, version, lockPlatform, digest, assetURL)
}

// miseAtLeastFloor reports mise's --version output is ReleaseMiseFloor or newer.
func miseAtLeastFloor(output string) bool {
	match := miseVersion.FindStringSubmatch(strings.TrimSpace(output))
	floor := miseVersion.FindStringSubmatch(ReleaseMiseFloor)
	if match == nil {
		return false
	}
	for index := 1; index <= 3; index++ {
		got, _ := strconv.Atoi(match[index])
		want, _ := strconv.Atoi(floor[index])
		if got != want {
			return got > want
		}
	}
	return true
}

// releaseReceipt is a verified install's receipt.
type releaseReceipt struct{ tag, platform, digest, commit, dir string }

// ReadReleaseReceipt is the home's receipt (the zero value when there is none or it is not one regular file of one
// well-formed line: a symbolic link is never read).
func (a *App) ReadReleaseReceipt() releaseReceipt {
	path := filepath.Join(a.Home, ReleaseReceipt)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return releaseReceipt{}
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.HasSuffix(string(data), "\n") || strings.Count(string(data), "\n") != 1 {
		return releaseReceipt{}
	}
	fields := strings.SplitN(strings.TrimSuffix(string(data), "\n"), " ", 5)
	if len(fields) != 5 || !releaseTag.MatchString(fields[0]) || !sha256Hex.MatchString(fields[2]) ||
		!commitHex.MatchString(fields[3]) || !filepath.IsAbs(fields[4]) {
		return releaseReceipt{}
	}
	return releaseReceipt{fields[0], fields[1], fields[2], fields[3], fields[4]}
}

// receiptVouches is the receipt's digest when it names tag's verified install for commit on this platform at its
// install directory, a real directory (not a link) holding a real bin directory; "" otherwise.
func (a *App) receiptVouches(tag, commit string) string {
	asset, _, ok := ReleasePlatform()
	receipt := a.ReadReleaseReceipt()
	dir := a.ReleaseInstallDir(tag)
	bin := filepath.Join(dir, "bin")
	if !ok || receipt.tag != tag || receipt.platform != asset || receipt.commit != commit || receipt.dir != dir ||
		isLink(dir) || !isDir(dir) || isLink(bin) || !isDir(bin) {
		return ""
	}
	return receipt.digest
}

// releaseMiseEnv is the release install's environment: the caller's without any MISE_* variable, then mise's data,
// cache and state directories for this home and the settings the install needs, set explicitly (an inherited
// MISE_LOCKFILE=false, MISE_URL_REPLACEMENTS or MISE_LOCKED_SCOPES could bypass the lock or its urls).
func (a *App) releaseMiseEnv(scratch, config string) []string {
	data := a.MiseDataEnv()
	env := withoutEnv(a.env(), func(name string) bool { return strings.HasPrefix(name, "MISE_") })
	env = append(env, "MISE_DATA_DIR="+filepath.Dir(a.MiseInstalls(data)))
	for _, name := range []string{"MISE_CACHE_DIR", "MISE_STATE_DIR"} {
		if value := py.Text(data.Value(name)); value != "" {
			env = append(env, name+"="+value)
		}
	}
	configDir := filepath.Join(scratch, "config")
	env = append(env, "MISE_GLOBAL_CONFIG_FILE="+config, "MISE_CONFIG_DIR="+configDir,
		"MISE_SYSTEM_CONFIG_FILE="+filepath.Join(configDir, "system.toml"), "MISE_CEILING_PATHS="+scratch,
		"MISE_LOCKED=1", "MISE_LOCKFILE=true", "MISE_LOCKED_SCOPES=global", "MISE_YES=1")
	for _, setting := range releaseSettings {
		env = append(env, setting[0]+"=true")
	}
	return env
}

// usesRelease reports the run takes the Go commands from a release: release source and a selected component with a go
// sync root.
func (a *App) usesRelease(components []string) bool {
	if a.BinarySource() != SourceRelease {
		return false
	}
	for _, name := range components {
		if config, ok := a.Components().Value(name).(*py.Object); ok && len(a.GoSyncRoots(config)) > 0 {
			return true
		}
	}
	return false
}

// namesGoKey reports a component names the go key itself (packages.mise), not only through a go sync root.
func (a *App) namesGoKey(components []string) bool {
	for _, name := range components {
		for _, entry := range pkglists.ComponentPackages(a.Manifest, name) {
			if entry.Source == "mise" && slices.Contains(entry.Entries, pkglists.Go) {
				return true
			}
		}
	}
	return false
}

// PrepareRelease is the explicit install's release step (its package step, after mise's keys): with the release
// source and a selected Go command, the checkout's release installed and verified through mise, or why not.
func (a *App) PrepareRelease(components []string) error {
	if !a.usesRelease(components) || a.release.decided {
		return nil
	}
	state := &a.release
	state.decided = true
	tag, commit, why := a.CheckoutRelease()
	state.tag, state.commit = tag, commit
	if tag == "" {
		state.why = why
		return nil
	}
	asset, lockPlatform, ok := ReleasePlatform()
	if !ok {
		state.why = "the releases have no " + runtime.GOOS + "-" + runtime.GOARCH + " archive"
		return nil
	}
	if a.Runner.DryRun {
		a.Runner.Logf("Would install the release %s (%s, its tag checked on %s, its archive against its SHA256SUMS and "+
			"attestation) and take the Go commands from it", tag, ReleaseMiseKey, ReleaseRemote)
		state.bin = filepath.Join(a.ReleaseInstallDir(tag), "bin")
		return nil
	}
	mise := a.LocalCommand("mise")
	if mise == "" {
		state.why = "mise is missing (it installs the release)"
		return nil
	}
	unavailable := func(err error) (bool, error) {
		var failure *fetchError
		if !errors.As(err, &failure) {
			return false, err
		}
		if failure.refused {
			return false, releaseRefused(tag, "%s", failure.message)
		}
		state.why = "the release " + tag + " cannot be had: " + failure.message
		return true, nil
	}
	if err := a.RemoteTagCommit(tag, commit); err != nil {
		if skip, err := unavailable(err); skip || err != nil {
			return err
		}
	}
	sums, err := a.FetchReleaseSums(tag)
	if err != nil {
		if skip, err := unavailable(err); skip || err != nil {
			return err
		}
	}
	name := ReleaseAsset(tag, asset)
	digest, err := ReleaseDigest(sums, name)
	if err != nil {
		return releaseRefused(tag, "%v", err)
	}
	directory, err := os.MkdirTemp("", "bootstrap-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	scratch := resolvedDir(directory)
	for _, sub := range []string{"config", "work"} {
		if err := os.Mkdir(filepath.Join(scratch, sub), 0o777); err != nil {
			return err
		}
	}
	config := filepath.Join(scratch, "mise.toml")
	env := a.releaseMiseEnv(scratch, config)
	cwd := filepath.Join(scratch, "work")
	version, err := a.Runner.Run([]string{mise, "--version"}, runner.Options{Cwd: cwd, Capture: true, NoCheck: true,
		Env: env})
	if err != nil || version.ReturnCode != 0 || !miseAtLeastFloor(version.Stdout) {
		return releaseRefused(tag, "mise %s cannot verify its provenance attestation: mise %s or newer verifies it "+
			"(upgrade mise, or install with --binary-source source)", py.ReprString(strings.TrimSpace(version.Stdout)),
			ReleaseMiseFloor)
	}
	for _, setting := range releaseSettings {
		got, err := a.Runner.Run([]string{mise, "settings", "get", setting[1]}, runner.Options{Cwd: cwd, Capture: true,
			NoCheck: true, Env: env})
		if err != nil || got.ReturnCode != 0 || strings.TrimSpace(got.Stdout) != "true" {
			return releaseRefused(tag, "mise does not honor %s=true (its %s is %s), so it may skip the provenance "+
				"attestation: upgrade mise, or install with --binary-source source", setting[0], setting[1],
				py.ReprString(strings.TrimSpace(got.Stdout)))
		}
	}
	assetURL := ReleaseDownload + "/" + tag + "/" + name
	if err := os.WriteFile(config, []byte(fmt.Sprintf("[tools]\n%q = %q\n", ReleaseMiseKey, releaseVersion(tag))),
		0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(scratch, "mise.lock"), []byte(releaseLock(tag, lockPlatform, assetURL,
		digest)), 0o644); err != nil {
		return err
	}
	command := []string{mise, "install", "--locked"}
	if a.receiptVouches(tag, commit) != digest {
		// Only the very install the receipt vouches for, of this digest, is kept: anything else is reinstalled and
		// verified (mise skips an installed version otherwise).
		command = append(command, "--force")
	}
	a.Runner.Logf("Binary source release: installing %s %s (%s, sha256 %s from its SHA256SUMS, provenance attestation "+
		"verified by mise)", ReleaseMiseKey, tag, name, digest)
	if _, err := a.Runner.Run(append(command, ReleaseMiseKey), runner.Options{Cwd: cwd, Env: env}); err != nil {
		return releaseRefused(tag, "mise did not install it (its digest against SHA256SUMS, or its provenance "+
			"attestation): %v", err)
	}
	dir := a.ReleaseInstallDir(tag)
	bin := filepath.Join(dir, "bin")
	if isLink(dir) || !isDir(dir) || isLink(bin) || !isDir(bin) {
		return releaseRefused(tag, "mise installed no real %s", bin)
	}
	state.receipt = fmt.Sprintf("%s %s %s %s %s\n", tag, asset, digest, commit, dir)
	state.bin = bin
	return nil
}

// RecordRelease writes the receipt of the release this run installed (PrepareRelease). It is the package step's: the
// gate may fetch the release before it to check the routing table with, and a refusal there leaves the home as it was.
func (a *App) RecordRelease() error {
	if a.release.receipt == "" {
		return nil
	}
	if err := a.EnsureDirectory(filepath.Join(a.Home, paths.State)); err != nil {
		return err
	}
	return bsync.AtomicWriteBytes(filepath.Join(a.Home, ReleaseReceipt), []byte(a.release.receipt), bsync.Mode(0o644))
}

// resolvedDir is directory with its symlinked parents resolved (macOS: /var), for MISE_CEILING_PATHS.
func resolvedDir(directory string) string {
	if resolved, err := filepath.EvalSymlinks(directory); err == nil {
		return resolved
	}
	return directory
}

// ReleaseBin is the bin directory the run takes the Go commands from, "" when it builds them. Decided once: the
// explicit install's package step installs the release (PrepareRelease); any other run (the configuration-only sync,
// which downloads nothing) takes an installed release of the checkout's tag only where the receipt vouches for it.
func (a *App) ReleaseBin() string {
	state := &a.release
	if !state.decided && a.BinarySource() == SourceRelease {
		state.decided = true
		tag, commit, why := a.CheckoutRelease()
		state.tag, state.commit, state.why = tag, commit, why
		switch {
		case tag == "":
		case a.receiptVouches(tag, commit) != "":
			state.bin = filepath.Join(a.ReleaseInstallDir(tag), "bin")
		case a.Runner.DryRun:
			state.why = "the release " + tag + " is not installed (a dry run installs nothing)"
		default:
			state.why = "the release " + tag + " is not installed (an explicit install installs it: " + ExplicitInstall + ")"
		}
	}
	if state.bin == "" && state.why != "" && !state.logged {
		state.logged = true
		a.Runner.Logf("Binary source release: %s; the Go commands are built from the checkout with the pinned Go "+
			"where it is (never a release of another commit)", state.why)
	}
	return state.bin
}

// releaseWhy is why the release source does not provide the commands ("" with the source source).
func (a *App) releaseWhy() string {
	if a.BinarySource() != SourceRelease {
		return ""
	}
	a.ReleaseBin()
	return a.release.why
}

// releaseCommand is the release's file of command package pkg (bin/<binary>): a regular executable file.
func (a *App) releaseCommand(bin, pkg string) (string, error) {
	path := filepath.Join(bin, filepath.Base(pkg))
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", runner.Errorf("binary source release: the release %s has no command %s (%s)", a.release.tag,
			filepath.Base(pkg), path)
	}
	return path, nil
}
