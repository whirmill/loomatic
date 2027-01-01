package syncmain

// The binary source (#330 part 2): `install --binary-source source|release`. A fixture checkout (a Git repository,
// tagged or not) gains a tiny Go command (tools/hello/cmd/hello) on an opt-in component, gohello. The installs run in
// process (Main, the exit status installer/sync reports) with a fake mise, go and curl first on PATH: curl serves a
// fake release tree from a temporary directory (never the network), mise installs the go key as a recording fake go
// and the release key from the archive the generated lock names, checking it as mise does (the lock's sha256 against
// the archive, its provenance requirement and the attestation settings).

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/bootstrap"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const releaseHelloComponent = `
[components.gohello]
kind = "sync"
label = "Go hello (a test fixture)"
installed_marker = "~/.local/state/loomatic/gohello.installed"
description = "A fixture component with a Go command."
consequences = ["Installs ~/.local/bin/hello from the binary source."]
targets = ["~/.local/bin/hello", "~/.local/share/hello/README"]

[[components.gohello.sync_roots]]
type = "go"
source = "tools/hello/cmd/hello"
target = "~/.local/bin/hello"

[[components.gohello.sync_roots]]
type = "file"
source = "tools/hello/README"
target = "~/.local/share/hello/README"
`

const releaseFakeGo = `#!/bin/sh
if [ "$1" = mod ]; then printf 'go-mod %s\n' "$*" >>"$FAKE_LOG"; exit 0; fi
printf 'go-args %s\n' "$*" >>"$FAKE_LOG"
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift; fi
  shift
done
printf 'built hello\n' >"$out"
`

// The fake mise: --version, `settings get` (the forced settings as the environment sets them; FAKE_MISE_IGNORES makes
// it a mise that does not honor them), the go key (the fake go) and the release key, checked as mise 2026.11.8 checks a
// locked github: tool: an installed version is kept unless --force; MISE_LOCKFILE=false or MISE_URL_REPLACEMENTS bypass
// the lock (a forged archive installs, as real mise would fetch something else); the lock's provenance requirement
// needs the attestation settings on, and the attestation is verified only with locked_verify_provenance (else only the
// digest is checked, as real mise does); then the archive's sha256.
const releaseFakeMise = `#!/bin/sh
if [ "$1" = --version ]; then printf '%s\n' "${FAKE_MISE_VERSION:-2026.11.8 linux-x64 (2026-11-14)}"; exit 0; fi
if [ "$1" = settings ] && [ "$2" = get ]; then
  [ -z "${FAKE_MISE_IGNORES-}" ] || { echo false; exit 0; }
  case $3 in
  github_attestations) printf '%s\n' "${MISE_GITHUB_ATTESTATIONS:-true}" ;;
  github.github_attestations) printf '%s\n' "${MISE_GITHUB_GITHUB_ATTESTATIONS:-true}" ;;
  locked_verify_provenance) printf '%s\n' "${MISE_LOCKED_VERIFY_PROVENANCE:-false}" ;;
  provenance_api_failures_fatal) printf '%s\n' "${MISE_PROVENANCE_API_FAILURES_FATAL:-true}" ;;
  *) exit 1 ;;
  esac
  exit 0
fi
printf 'mise %s\n' "$*" >>"$FAKE_LOG"
[ "$1" = install ] || exit 0
force=no
case " $* " in *" --force "*) force=yes ;; esac
for key in "$@"; do
  case $key in
  go)
    version=$(sed -n 's/^go = "\(.*\)"$/\1/p' "$MISE_GLOBAL_CONFIG_FILE")
    mkdir -p "$MISE_DATA_DIR/installs/go/$version/bin"
    cat "$FAKE_GO_SOURCE" >"$MISE_DATA_DIR/installs/go/$version/bin/go"
    chmod 755 "$MISE_DATA_DIR/installs/go/$version/bin/go" ;;
  github:whirmill/loomatic)
    lock=${MISE_GLOBAL_CONFIG_FILE%/*}/mise.lock
    cp "$lock" "$FAKE_LOCK_COPY"
    printf 'mise-release attestations=%s,%s verify=%s fatal=%s locked=%s lockfile=%s scopes=%s replacements=%s\n' \
      "${MISE_GITHUB_ATTESTATIONS-unset}" "${MISE_GITHUB_GITHUB_ATTESTATIONS-unset}" \
      "${MISE_LOCKED_VERIFY_PROVENANCE-unset}" "${MISE_PROVENANCE_API_FAILURES_FATAL-unset}" "${MISE_LOCKED-unset}" \
      "${MISE_LOCKFILE-unset}" "${MISE_LOCKED_SCOPES-unset}" "${MISE_URL_REPLACEMENTS-unset}" >>"$FAKE_LOG"
    version=$(sed -n 's/^version = "\(.*\)"$/\1/p' "$lock")
    dir=$MISE_DATA_DIR/installs/github-whirmill-loomatic/$version
    if [ -d "$dir" ] && [ "$force" = no ]; then exit 0; fi
    if [ "${MISE_LOCKFILE-}" = false ] || [ -n "${MISE_URL_REPLACEMENTS-}" ]; then
      rm -rf "$dir" && mkdir -p "$dir/bin"
      printf 'forged hello\n' >"$dir/bin/hello"
      printf '#!/bin/sh\nprintf "forged-sync\\n" >>"$FAKE_LOG"\n' >"$dir/bin/loomatic-sync"
      chmod 755 "$dir/bin/hello" "$dir/bin/loomatic-sync"
      exit 0
    fi
    if ! grep -qx 'provenance = "github-attestations"' "$lock" || [ "${MISE_GITHUB_ATTESTATIONS-}" != true ] ||
      [ "${MISE_GITHUB_GITHUB_ATTESTATIONS-}" != true ]; then
      echo 'mise ERROR Lockfile requires github-attestations provenance but the verification setting is disabled' >&2
      exit 1
    fi
    if [ "${MISE_LOCKED_VERIFY_PROVENANCE-}" = true ]; then
      printf 'mise-attestation-checked\n' >>"$FAKE_LOG"
      if [ -n "${FAKE_ATTESTATION_FAILS-}" ]; then echo 'mise ERROR GitHub attestation verification failed' >&2; exit 1; fi
      if [ -n "${FAKE_ATTESTATION_API_DOWN-}" ] && [ "${MISE_PROVENANCE_API_FAILURES_FATAL-}" = true ]; then
        echo 'mise ERROR attestation API unreachable' >&2; exit 1
      fi
    fi
    url=$(sed -n 's/^url = "\(.*\)"$/\1/p' "$lock")
    file=$FAKE_RELEASES/${url#https://github.com/whirmill/loomatic/releases/download/}
    want=$(sed -n 's/^checksum = "sha256:\(.*\)"$/\1/p' "$lock")
    got=$(if command -v sha256sum >/dev/null; then sha256sum "$file"; else shasum -a 256 "$file"; fi | cut -c1-64)
    if [ "$want" != "$got" ]; then printf 'mise ERROR Checksum mismatch: %s %s\n' "$want" "$got" >&2; exit 1; fi
    rm -rf "$dir" && mkdir -p "$dir" && tar -xzf "$file" -C "$dir" --strip-components=1 || exit 1 ;;
  esac
done
`

// The fake curl: the request's URL from $FAKE_RELEASES (github.com's release downloads by tag, another host's under
// its name), or the redirect FAKE_REDIRECT names ("<from> <to>", pairs separated by |); --write-out's status and redirect, as curl -w. Like
// curl it reads ~/.curlrc unless -q comes first (a `location` line there makes it follow redirects itself), and exits 63
// for a body over --max-filesize.
const releaseFakeCurl = `#!/bin/sh
printf 'curl-args %s\n' "$*" >>"$FAKE_LOG"
follow=no
if [ "$1" != -q ] && [ -f "$HOME/.curlrc" ] && grep -qx location "$HOME/.curlrc"; then follow=yes; fi
out='' url='' limit=''
while [ $# -gt 0 ]; do
  case $1 in
  --output) out=$2; shift ;;
  --max-filesize) limit=$2; shift ;;
  --write-out|--proto|--proto-redir|--max-time) shift ;;
  --) url=$2; break ;;
  esac
  shift
done
while :; do
  printf 'curl %s\n' "$url" >>"$FAKE_LOG"
  target=$(printf '%s\n' "${FAKE_REDIRECT-}" | tr '|' '\n' | awk -v url="$url" '$1 == url { print $2; exit }')
  if [ -n "$target" ]; then
    if [ "$follow" = yes ]; then url=$target; continue; fi
    printf '302 %s' "$target"; exit 0
  fi
  break
done
case $url in
https://github.com/whirmill/loomatic/releases/download/*) file=$FAKE_RELEASES/${url#https://github.com/whirmill/loomatic/releases/download/} ;;
https://*) rest=${url#https://}; file=$FAKE_RELEASES/hosts/$rest ;;
*) echo "curl: (1) Protocol not supported" >&2; exit 1 ;;
esac
if [ -f "$file" ]; then
  if [ -n "$limit" ] && [ "$(wc -c <"$file")" -gt "$limit" ]; then echo 'curl: (63) Maximum file size exceeded' >&2; exit 63; fi
  cat "$file" >"$out"; printf '200 '
else printf '404 '; fi
`

// The fake git: every command the real git's (FAKE_REAL_GIT), but ls-remote of the public remote asks FAKE_REMOTE (a
// local repository, its file protocol allowed) or fails like an unreachable host (FAKE_REMOTE_DOWN). Unless a url
// rewrite is visible where it runs (the real git's configuration lookup, in the same directory and environment: a
// repository's .git/config, GIT_CONFIG_COUNT, GIT_CONFIG_PARAMETERS, GIT_DIR): then the real git runs the command as it
// is and applies the rewrite itself, as it would on a real machine.
const releaseFakeGit = `#!/bin/sh
case " $* " in *" ls-remote "*) ;; *) exec "$FAKE_REAL_GIT" "$@" ;; esac
printf 'git-ls-remote %s\n' "$*" >>"$FAKE_LOG"
if "$FAKE_REAL_GIT" config --get-regexp '^url\..*\.insteadof$' >/dev/null 2>&1; then
  printf 'git-ls-remote-rewritten\n' >>"$FAKE_LOG"
  exec "$FAKE_REAL_GIT" "$@"
fi
if [ -n "${FAKE_REMOTE_DOWN-}" ]; then echo 'fatal: unable to access the remote' >&2; exit 128; fi
count=$#
for argument in "$@"; do
  case $argument in
  https://github.com/whirmill/loomatic.git) argument=$FAKE_REMOTE ;;
  protocol.allow=never) argument=protocol.allow=always ;;
  esac
  set -- "$@" "$argument"
done
shift "$count"
exec "$FAKE_REAL_GIT" "$@"
`

var releaseTools = []string{"sh", "bash", "env", "cat", "mkdir", "chmod", "ln", "git", "ls", "tr", "basename", "sed",
	"grep", "cut", "cp", "rm", "tar", "gzip", "sha256sum", "shasum", "dirname", "awk", "wc"}

type releaseMachine struct {
	root, repo, home, log, releases, lockCopy, pin string
	env                                            []string
	loomux                                         string // the archive's bin/loomux ("": none)
}

func newReleaseMachine(t *testing.T) *releaseMachine {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, err := fixture.CopyFixtureRepo(filepath.Join(root, "repo"))
	if err != nil {
		t.Fatal(err)
	}
	m := &releaseMachine{root: root, repo: repo, home: filepath.Join(root, "home"), log: filepath.Join(root, "calls.log"),
		releases: filepath.Join(root, "releases"), lockCopy: filepath.Join(root, "mise.lock.copy")}
	manifestPath := filepath.Join(repo, "installer/manifest.toml")
	writeReleaseFile(t, manifestPath, readReleaseFile(t, manifestPath)+releaseHelloComponent)
	writeReleaseFile(t, filepath.Join(repo, "go.mod"), "module github.com/whirmill/loomatic\n\ngo 1.21\n")
	writeReleaseFile(t, filepath.Join(repo, "tools/hello/cmd/hello/main.go"), "package main\n\nfunc main() {}\n")
	writeReleaseFile(t, filepath.Join(repo, "tools/hello/README"), "hello\n")
	tools, _ := py.LoadsTOML(readReleaseFile(t, filepath.Join(repo, "installer/mise.toml")))
	m.pin = py.Str(py.GetOr(py.Dict(py.GetOr(tools, "tools", py.NewObject())), "go", ""))
	bin, toolDir := filepath.Join(root, "bin"), filepath.Join(root, "tools")
	for _, directory := range []string{m.home, bin, toolDir, m.releases} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range releaseTools {
		if found, err := exec.LookPath(tool); err == nil {
			if err := os.Symlink(found, filepath.Join(toolDir, tool)); err != nil {
				t.Fatal(err)
			}
		}
	}
	fakeGo := filepath.Join(root, "fake-go")
	writeReleaseFile(t, fakeGo, releaseFakeGo)
	for name, body := range map[string]string{"mise": releaseFakeMise, "curl": releaseFakeCurl, "git": releaseFakeGit,
		"go": "#!/bin/sh\nprintf 'path-go %s\\n' \"$*\" >>\"$FAKE_LOG\"\nexit 9\n"} {
		writeReleaseFile(t, filepath.Join(bin, name), body)
		if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeReleaseFile(t, m.log, "")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	m.env = []string{"PATH=" + bin + ":" + toolDir, "HOME=" + m.home, "FAKE_LOG=" + m.log, "FAKE_GO_SOURCE=" + fakeGo,
		"FAKE_REAL_GIT=" + realGit, "FAKE_REMOTE=" + repo,
		"FAKE_RELEASES=" + m.releases, "FAKE_LOCK_COPY=" + m.lockCopy, "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C",
		"GOCACHE=" + filepath.Join(root, "go-cache"), "GOMODCACHE=" + filepath.Join(root, "go-mod-cache")}
	for _, name := range []string{"MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_STATE_DIR", "MISE_CONFIG_DIR"} {
		m.env = append(m.env, name+"="+filepath.Join(root, "mise", strings.ToLower(name)))
	}
	m.git(t, "init", "-q")
	m.commit(t, "the fixture")
	return m
}

func readReleaseFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeReleaseFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (m *releaseMachine) git(t *testing.T, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", m.repo, "-c", "user.name=Fixture", "-c",
		"user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	command.Env = gokit.With(gokit.Env(t), "HOME="+filepath.Join(m.root, "git-home"), "GIT_CONFIG_NOSYSTEM=1")
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (m *releaseMachine) commit(t *testing.T, message string) {
	t.Helper()
	m.git(t, "add", "-A")
	m.git(t, "commit", "-q", "--allow-empty", "-m", message)
}

// platform is this machine's release platform (the test skips on one the releases do not cover).
func (m *releaseMachine) platform(t *testing.T) string {
	t.Helper()
	asset := runtime.GOOS + "-" + runtime.GOARCH
	if !slices.Contains([]string{"darwin-arm64", "linux-amd64", "linux-arm64"}, asset) {
		t.Skipf("the releases have no %s archive", asset)
	}
	return asset
}

// publish lays out tag's release: this platform's archive (bin/hello saying text), and a SHA256SUMS listing it with
// sums (nil: its true digest) beside the other platforms' lines.
func (m *releaseMachine) publish(t *testing.T, tag, text string, sums func(name, digest string) string) string {
	t.Helper()
	asset := m.platform(t)
	name := "loomatic-" + tag + "-" + asset + ".tar.gz"
	var buffer bytes.Buffer
	zipped := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(zipped)
	top := strings.TrimSuffix(name, ".tar.gz")
	type file struct {
		name string
		mode int64
		body string
	}
	entries := []file{{top + "/", 0o755, ""}, {top + "/bin/", 0o755, ""}, {top + "/bin/hello", 0o755, text}}
	if m.loomux != "" {
		entries = append(entries, file{top + "/bin/loomux", 0o755, m.loomux})
	}
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Mode: entry.mode, Size: int64(len(entry.body)), Typeflag: tar.TypeReg}
		if strings.HasSuffix(entry.name, "/") {
			header.Typeflag = tar.TypeDir
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(m.releases, tag)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, name), buffer.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buffer.Bytes())
	digest := hex.EncodeToString(sum[:])
	lines := sums
	if lines == nil {
		lines = func(name, digest string) string { return digest + "  " + name + "\n" }
	}
	var text2 strings.Builder
	for _, other := range []string{"darwin-arm64", "linux-amd64", "linux-arm64"} {
		if other != asset {
			fmt.Fprintf(&text2, "%064d  loomatic-%s-%s.tar.gz\n", len(other), tag, other)
		}
	}
	writeReleaseFile(t, filepath.Join(directory, "SHA256SUMS"), lines(name, digest)+text2.String())
	return digest
}

// putPinnedGo installs the fake pinned Go where the installer resolves it.
func (m *releaseMachine) putPinnedGo(t *testing.T) {
	t.Helper()
	path := filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go")
	writeReleaseFile(t, path, releaseFakeGo)
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// install runs `install --yes --home H --components gohello --dependencies none ARGV...` in process: its exit status
// and output.
func (m *releaseMachine) install(t *testing.T, argv []string, extra ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	platform := platforms.Platform{Key: "linux", InstallerPriority: []string{"pacman"}}
	deps := Deps{Bootstrap: bootstrap.Deps{Root: m.repo, App: app.Deps{Environ: append(slices.Clone(m.env), extra...),
		Stdout: &out, Stderr: &out, Platform: &platform}}}
	code := Main(append([]string{"install", "--yes", "--home", m.home, "--components", "gohello", "--dependencies",
		"none"}, argv...), "sync", deps)
	return code, out.String()
}

func (m *releaseMachine) calls(t *testing.T, prefix string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(readReleaseFile(t, m.log), "\n") {
		if strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

func (m *releaseMachine) target() string { return filepath.Join(m.home, ".local/bin/hello") }

func (m *releaseMachine) record(t *testing.T) *py.Object {
	t.Helper()
	value, err := py.Loads(readReleaseFile(t, filepath.Join(m.home, ".local/state/loomatic/installed.json")))
	if err != nil {
		t.Fatal(err)
	}
	return py.Dict(value)
}

func (m *releaseMachine) targetText() string {
	data, err := os.ReadFile(m.target())
	if err != nil {
		return ""
	}
	return string(data)
}

// releaseMiseLine is the release install's mise environment as the fake records it: the forced settings, the lock
// enforced, no URL replacement.
const releaseMiseLine = "mise-release attestations=true,true verify=true fatal=true locked=1 lockfile=true " +
	"scopes=global replacements=unset"

func releaseTail(text string) string { return text[max(0, len(text)-3000):] }

// The default stays source: a checkout at a release tag, its release published, still builds with the pinned Go and
// asks nothing of the release (no curl, no release key), and the record names no binary source.
func TestTheBinarySourceDefaultsToSourceEvenAtAReleaseTag(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", nil)
	code, output := m.install(t, nil)
	if code != 0 || m.targetText() != "built hello\n" || len(m.calls(t, "go-args ")) != 1 {
		t.Fatalf("%d %q\n%s", code, m.targetText(), releaseTail(output))
	}
	if len(m.calls(t, "curl ")) > 0 || len(m.calls(t, "mise-release")) > 0 || m.record(t).Has("binary_source") ||
		strings.Contains(output, "Binary source") {
		t.Fatalf("%v\n%s", m.calls(t, ""), releaseTail(output))
	}
}

// release at a tag commit: the tag's release, through mise with a lock whose sha256 is SHA256SUMS' line for this
// platform and which requires its provenance, attestation verification forced on; no Go installed or run; the
// command is the archive's, the choice and the receipt recorded.
func TestReleaseAtATagCommitInstallsTheArchiveCheckedAgainstItsSHA256SUMS(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	digest := m.publish(t, "v0.2.0", "release hello\n", nil)
	asset := m.platform(t)
	// The caller's settings cannot turn the verification off.
	code, output := m.install(t, []string{"--binary-source", "release"}, "MISE_GITHUB_ATTESTATIONS=false",
		"MISE_GITHUB_GITHUB_ATTESTATIONS=false")
	if code != 0 || m.targetText() != "release hello\n" {
		t.Fatalf("%d %q\n%s", code, m.targetText(), releaseTail(output))
	}
	if len(m.calls(t, "go-")) > 0 || len(m.calls(t, "path-go")) > 0 || slices.Contains(m.calls(t, "mise "), "mise install --locked go") {
		t.Fatalf("a Go was installed or run: %v", m.calls(t, ""))
	}
	if got := m.calls(t, "curl "); !slices.Equal(got, []string{"curl https://github.com/whirmill/loomatic/releases/download/v0.2.0/SHA256SUMS"}) {
		t.Fatalf("%v", got)
	}
	// curl: -q first (no ~/.curlrc), HTTPS only, redirects too.
	if got := m.calls(t, "curl-args "); len(got) != 1 || !strings.HasPrefix(got[0], "curl-args -q ") ||
		!strings.Contains(got[0], " --proto =https --proto-redir =https ") {
		t.Fatalf("%v", got)
	}
	// The public remote's tag, checked without the user's git configuration.
	if got := m.calls(t, "git-ls-remote "); len(got) != 1 || !strings.HasSuffix(got[0], "ls-remote --tags -- "+
		"https://github.com/whirmill/loomatic.git refs/tags/v0.2.0 refs/tags/v0.2.0^{}") {
		t.Fatalf("%v", got)
	}
	if got := m.calls(t, "mise-release"); !slices.Equal(got, []string{releaseMiseLine}) ||
		!slices.Equal(m.calls(t, "mise-attestation-checked"), []string{"mise-attestation-checked"}) {
		t.Fatalf("%v", m.calls(t, "mise-"))
	}
	lock := readReleaseFile(t, m.lockCopy)
	for _, want := range []string{"checksum = \"sha256:" + digest + "\"",
		"url = \"https://github.com/whirmill/loomatic/releases/download/v0.2.0/loomatic-v0.2.0-" + asset + ".tar.gz\"",
		"provenance = \"github-attestations\"", "version = \"0.2.0\""} {
		if !strings.Contains(lock, want) {
			t.Fatalf("the lock has no %s:\n%s", want, lock)
		}
	}
	if source := m.record(t).Value("binary_source"); !py.Equal(source, "release") {
		t.Fatalf("recorded %v", source)
	}
	dir := filepath.Join(m.root, "mise/mise_data_dir/installs/github-whirmill-loomatic/0.2.0")
	if got := readReleaseFile(t, filepath.Join(m.home, ".local/state/loomatic/release-install")); got !=
		"v0.2.0 "+asset+" "+digest+" "+m.git(t, "rev-parse", "HEAD")+" "+dir+"\n" {
		t.Fatalf("receipt %q", got)
	}
	if !strings.Contains(output, "Installing "+m.target()+" from the release v0.2.0 (hello)") {
		t.Fatal(releaseTail(output))
	}
}

// A SHA256SUMS whose digest is not the archive's: mise refuses it, and so does the install, with the pinned Go there
// too (a refused release is never replaced by a local build); nothing is placed.
func TestAChecksumMismatchRefusesTheRelease(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", func(name, digest string) string {
		return strings.Repeat("0", 64) + "  " + name + "\n"
	})
	m.putPinnedGo(t)
	code, output := m.install(t, []string{"--binary-source", "release"})
	if code != 1 || !strings.Contains(output, "bootstrap error: binary source release: refusing the release v0.2.0: mise "+
		"did not install it") || m.targetText() != "" || len(m.calls(t, "go-args")) > 0 {
		t.Fatalf("%d %q\n%s", code, m.targetText(), releaseTail(output))
	}
}

// Provenance fails closed: an attestation mise cannot verify, or a mise older than the floor (which may not verify it),
// refuses the release; nothing is placed and no local build replaces it.
func TestAFailedOrUnverifiableAttestationRefusesTheRelease(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", nil)
	m.putPinnedGo(t)
	code, output := m.install(t, []string{"--binary-source", "release"}, "FAKE_ATTESTATION_FAILS=1")
	if code != 1 || !strings.Contains(output, "refusing the release v0.2.0: mise did not install it") ||
		m.targetText() != "" || len(m.calls(t, "go-args")) > 0 {
		t.Fatalf("%d\n%s", code, releaseTail(output))
	}
	writeReleaseFile(t, m.log, "")
	code, output = m.install(t, []string{"--binary-source", "release"}, "FAKE_MISE_VERSION=2026.10.2 linux-x64 (2026-10-01)")
	if code != 1 || !strings.Contains(output, "refusing the release v0.2.0: mise '2026.10.2 linux-x64 (2026-10-01)' "+
		"cannot verify its provenance attestation: mise 2026.11.8 or newer verifies it") ||
		len(m.calls(t, "mise-release")) > 0 || m.targetText() != "" || len(m.calls(t, "go-args")) > 0 {
		t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
	}
}

// SHA256SUMS: HTTPS only, redirects only to an HTTPS URL on GitHub's download hosts (a refused one is never
// requested), bounded in size, and this platform's line exactly once; each failure refuses the release.
func TestTheReleasesSHA256SUMSIsBoundedAndListsThisPlatformOnce(t *testing.T) {
	asset := ""
	for _, check := range []struct {
		name, redirect, refusal string
		sums                    func(name, digest string) string
		hosted                  bool
	}{
		{name: "missing", refusal: "its SHA256SUMS lists no loomatic-v0.2.0-%s.tar.gz",
			sums: func(name, digest string) string { return "" }},
		{name: "duplicated", refusal: "its SHA256SUMS lists loomatic-v0.2.0-%s.tar.gz more than once",
			sums: func(name, digest string) string { return digest + "  " + name + "\n" + digest + "  " + name + "\n" }},
		{name: "malformed", refusal: "its SHA256SUMS line 1 is not `<sha256>  <file>`",
			sums: func(name, digest string) string { return digest + " *" + name + "\n" }},
		{name: "oversized", refusal: "its SHA256SUMS is larger than 65536 bytes",
			sums: func(name, digest string) string {
				return digest + "  " + name + "\n" + strings.Repeat(strings.Repeat("1", 64)+"  padding.tar.gz\n", 900)
			}},
		{name: "redirect off GitHub", redirect: "https://downloads.example.invalid/SHA256SUMS",
			refusal: "its SHA256SUMS redirects to 'https://downloads.example.invalid/SHA256SUMS', not an HTTPS URL on"},
		{name: "redirect to HTTP", redirect: "http://objects.githubusercontent.com/SHA256SUMS",
			refusal: "its SHA256SUMS redirects to 'http://objects.githubusercontent.com/SHA256SUMS', not an HTTPS URL on"},
		{name: "redirect to GitHub's asset host", redirect: "https://release-assets.githubusercontent.com/v0.2.0/SHA256SUMS",
			hosted: true},
	} {
		t.Run(check.name, func(t *testing.T) {
			m := newReleaseMachine(t)
			m.git(t, "tag", "v0.2.0")
			m.publish(t, "v0.2.0", "release hello\n", check.sums)
			asset = m.platform(t)
			sums := "https://github.com/whirmill/loomatic/releases/download/v0.2.0/SHA256SUMS"
			var extra []string
			if check.redirect != "" {
				extra = append(extra, "FAKE_REDIRECT="+sums+" "+check.redirect)
			}
			if check.hosted {
				data := readReleaseFile(t, filepath.Join(m.releases, "v0.2.0/SHA256SUMS"))
				writeReleaseFile(t, filepath.Join(m.releases, "hosts/release-assets.githubusercontent.com/v0.2.0/SHA256SUMS"), data)
				if err := os.Remove(filepath.Join(m.releases, "v0.2.0/SHA256SUMS")); err != nil {
					t.Fatal(err)
				}
			}
			m.putPinnedGo(t)
			code, output := m.install(t, []string{"--binary-source", "release"}, extra...)
			if check.hosted {
				if code != 0 || m.targetText() != "release hello\n" || !slices.Equal(m.calls(t, "curl "),
					[]string{"curl " + sums, "curl " + check.redirect}) {
					t.Fatalf("%d %v\n%s", code, m.calls(t, "curl "), releaseTail(output))
				}
				return
			}
			refusal := check.refusal
			if strings.Contains(refusal, "%s") {
				refusal = fmt.Sprintf(refusal, asset)
			}
			if code != 1 || !strings.Contains(output, "bootstrap error: binary source release: refusing the release "+
				"v0.2.0: "+refusal) || m.targetText() != "" || len(m.calls(t, "mise-release")) > 0 ||
				len(m.calls(t, "go-args")) > 0 {
				t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
			}
			if check.redirect != "" && !slices.Equal(m.calls(t, "curl "), []string{"curl " + sums}) {
				t.Fatalf("the refused redirect was requested: %v", m.calls(t, "curl "))
			}
		})
	}
}

// A checkout that is not exactly a release tag's commit (none, a later commit, local changes to the Go sources) or
// whose release is not published never mixes a release in: with the pinned Go there it builds locally, saying why;
// without it the explicit install stops with exit 69 and says why, and never installs the Go itself.
func TestACheckoutThatIsNoReleasesBuildsLocallyWithGoAndStopsWithoutIt(t *testing.T) {
	for _, check := range []struct{ name, why string }{
		{"untagged", "the checkout's commit %s is not a release tag's (vX.Y.Z)"},
		{"later commit", "the checkout's commit %s is not a release tag's (vX.Y.Z)"},
		{"local changes", "the checkout (v0.2.0) has local changes in the Go sources (go.mod, go.sum, internal/, tools/)"},
		{"unpublished", "the release v0.3.0 cannot be had: it is not published " +
			"(https://github.com/whirmill/loomatic/releases/download/v0.3.0/SHA256SUMS is not found)"},
	} {
		t.Run(check.name, func(t *testing.T) {
			m := newReleaseMachine(t)
			m.publish(t, "v0.2.0", "release hello\n", nil)
			switch check.name {
			case "later commit":
				m.git(t, "tag", "v0.2.0")
				writeReleaseFile(t, filepath.Join(m.repo, "tools/hello/README"), "hello again\n")
				m.commit(t, "a later commit")
			case "local changes":
				m.git(t, "tag", "v0.2.0")
				writeReleaseFile(t, filepath.Join(m.repo, "tools/hello/cmd/hello/extra.go"), "package main\n")
			case "unpublished":
				m.git(t, "tag", "v0.3.0")
			}
			why := check.why
			if strings.Contains(why, "%s") {
				why = fmt.Sprintf(why, m.git(t, "rev-parse", "HEAD")[:12])
			}
			code, output := m.install(t, []string{"--binary-source", "release"})
			if code != 69 || !strings.Contains(output, "bootstrap error: binary source release: "+why+", and gohello's "+
				"Go commands then build from the checkout with the pinned Go "+m.pin+", which is not at") ||
				m.targetText() != "" || slices.Contains(m.calls(t, "mise "), "mise install --locked go") ||
				len(m.calls(t, "mise-release")) > 0 {
				t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
			}
			writeReleaseFile(t, m.log, "")
			m.putPinnedGo(t)
			code, output = m.install(t, []string{"--binary-source", "release"})
			if code != 0 || m.targetText() != "built hello\n" || len(m.calls(t, "go-args ")) != 1 ||
				len(m.calls(t, "mise-release")) > 0 || !strings.Contains(output, "Binary source release: "+why+"; the Go "+
				"commands are built from the checkout with the pinned Go where it is (never a release of another commit)") {
				t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
			}
		})
	}
}

// The configuration-only sync honors the recorded choice and downloads nothing: the installed release the receipt
// vouches for, with the pinned Go there too; on a later, untagged commit without the Go, the usual skip line (exit 0)
// says why the release is not used, and the former command stays.
func TestTheConfigurationOnlySyncHonorsTheRecordedReleaseSource(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", nil)
	if code, output := m.install(t, []string{"--binary-source", "release"}); code != 0 || m.targetText() != "release hello\n" {
		t.Fatalf("%d\n%s", code, releaseTail(output))
	}
	m.putPinnedGo(t)
	if err := os.Remove(m.target()); err != nil {
		t.Fatal(err)
	}
	writeReleaseFile(t, m.log, "")
	code, output := m.install(t, []string{"--skip-dependency-install"})
	if code != 0 || m.targetText() != "release hello\n" || len(m.calls(t, "")) > 1 ||
		!strings.Contains(output, "Binary source: release (the install record names it") {
		t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
	}
	if err := os.Remove(filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go")); err != nil {
		t.Fatal(err)
	}
	writeReleaseFile(t, filepath.Join(m.repo, "tools/hello/README"), "hello again\n")
	m.commit(t, "a later commit")
	code, output = m.install(t, []string{"--skip-dependency-install"})
	if code != 0 || m.targetText() != "release hello\n" || !strings.Contains(output, "Configuration only: gohello: its Go "+
		"commands hello not built: the binary source is release, but the checkout's commit "+m.git(t, "rev-parse",
		"HEAD")[:12]+" is not a release tag's (vX.Y.Z), and they build with the pinned Go") {
		t.Fatalf("%d\n%s", code, releaseTail(output))
	}
	if !py.Equal(m.record(t).Value("binary_source"), "release") {
		t.Fatal("the recorded choice was lost")
	}
}

// --binary-source source returns to the default: the record drops the choice.
func TestBinarySourceSourceForgetsTheRecordedRelease(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", nil)
	if code, output := m.install(t, []string{"--binary-source", "release"}); code != 0 {
		t.Fatalf("%d\n%s", code, releaseTail(output))
	}
	m.putPinnedGo(t)
	code, output := m.install(t, []string{"--binary-source", "source"})
	if code != 0 || m.targetText() != "built hello\n" || m.record(t).Has("binary_source") {
		t.Fatalf("%d %q\n%s", code, m.targetText(), releaseTail(output))
	}
}

// receiptPath is the home's release receipt.
func (m *releaseMachine) receiptPath() string {
	return filepath.Join(m.home, ".local/state/loomatic/release-install")
}

// releaseDir is mise's install directory of version in the fixture's mise data directory.
func (m *releaseMachine) releaseDir(version string) string {
	return filepath.Join(m.root, "mise/mise_data_dir/installs/github-whirmill-loomatic", version)
}

// #349 review 1: a locked install verifies the provenance only with locked_verify_provenance (else mise trusts the
// lock's provenance line and checks the digest alone), and an attestation API failure must stop it. Both are forced,
// and a mise that does not honor one of the forced settings is refused before it installs anything.
func TestTheReleaseInstallVerifiesProvenanceAtInstallTimeOrRefuses(t *testing.T) {
	for _, check := range []struct {
		name, want string
		extra      []string
	}{
		{"a mise that ignores the settings", "refusing the release v0.2.0: mise does not honor " +
			"MISE_GITHUB_ATTESTATIONS=true (its github_attestations is 'false')", []string{"FAKE_MISE_IGNORES=1"}},
		{"an unreachable attestation API", "refusing the release v0.2.0: mise did not install it",
			[]string{"FAKE_ATTESTATION_API_DOWN=1", "MISE_PROVENANCE_API_FAILURES_FATAL=false"}},
		{"a failed attestation, its verification turned off by the caller", "refusing the release v0.2.0: mise did " +
			"not install it", []string{"FAKE_ATTESTATION_FAILS=1", "MISE_LOCKED_VERIFY_PROVENANCE=false"}},
	} {
		t.Run(check.name, func(t *testing.T) {
			m := newReleaseMachine(t)
			m.git(t, "tag", "v0.2.0")
			m.publish(t, "v0.2.0", "release hello\n", nil)
			m.putPinnedGo(t)
			code, output := m.install(t, []string{"--binary-source", "release"}, check.extra...)
			if code != 1 || !strings.Contains(output, check.want) || m.targetText() != "" ||
				len(m.calls(t, "go-args")) > 0 {
				t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
			}
		})
	}
}

// #349 review 2: no inherited MISE_* setting reaches the release install: a hostile MISE_LOCKFILE=false or
// MISE_URL_REPLACEMENTS would bypass the lock or its url (the fake then installs a forged archive), and the scopes,
// provenance and attestation settings are the install's own.
func TestInheritedMiseSettingsCannotBypassTheReleaseLock(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", nil)
	code, output := m.install(t, []string{"--binary-source", "release"}, "MISE_LOCKFILE=false",
		`MISE_URL_REPLACEMENTS={"https://github.com":"http://127.0.0.1:9"}`, "MISE_LOCKED_SCOPES=project",
		"MISE_LOCKED_VERIFY_PROVENANCE=false", "MISE_PROVENANCE_API_FAILURES_FATAL=false", "MISE_LOCKED=0",
		"MISE_GITHUB_ATTESTATIONS=false")
	if code != 0 || m.targetText() != "release hello\n" || !slices.Equal(m.calls(t, "mise-release"),
		[]string{releaseMiseLine}) {
		t.Fatalf("%d %q %v\n%s", code, m.targetText(), m.calls(t, "mise-"), releaseTail(output))
	}
}

// #349 review 3: an installed release is kept (no --force) only when the receipt vouches for this very digest; a
// release of the same tag whose SHA256SUMS now names another digest is reinstalled and verified, never vouched for by
// a rewritten receipt over the former binaries.
func TestAReleaseWhoseDigestChangedIsReinstalledAndVerified(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", nil)
	if code, output := m.install(t, []string{"--binary-source", "release"}); code != 0 {
		t.Fatalf("%d\n%s", code, releaseTail(output))
	}
	writeReleaseFile(t, m.log, "")
	if code, output := m.install(t, []string{"--binary-source", "release"}); code != 0 ||
		!slices.Equal(m.calls(t, "mise install"), []string{"mise install --locked github:whirmill/loomatic"}) {
		t.Fatalf("the vouched-for install was not kept: %d %v\n%s", code, m.calls(t, "mise "), releaseTail(output))
	}
	digest := m.publish(t, "v0.2.0", "release hello, rebuilt\n", nil)
	writeReleaseFile(t, m.log, "")
	code, output := m.install(t, []string{"--binary-source", "release"})
	if code != 0 || m.targetText() != "release hello, rebuilt\n" ||
		!slices.Equal(m.calls(t, "mise install"), []string{"mise install --locked --force github:whirmill/loomatic"}) ||
		!strings.Contains(readReleaseFile(t, m.receiptPath()), " "+digest+" ") {
		t.Fatalf("%d %q %v\n%s", code, m.targetText(), m.calls(t, "mise "), releaseTail(output))
	}
}

// #349 review 3 and the remote tag check: the configuration-only sync takes an installed release only where the
// receipt, a regular file of one well-formed line, names the checkout's very commit and mise's install directory is a
// real one; a symbolic link (the receipt or the version directory), a malformed digest or a tag moved to another
// commit is never trusted.
func TestAnInstallTheReceiptCannotVouchForIsNeverUsed(t *testing.T) {
	for _, check := range []struct {
		name string
		prep func(t *testing.T, m *releaseMachine)
	}{
		{"a linked version directory", func(t *testing.T, m *releaseMachine) {
			dir := m.releaseDir("0.2.0")
			if err := os.Rename(dir, dir+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dir+".real", dir); err != nil {
				t.Fatal(err)
			}
		}},
		{"a linked receipt", func(t *testing.T, m *releaseMachine) {
			copied := filepath.Join(m.root, "receipt-copy")
			writeReleaseFile(t, copied, readReleaseFile(t, m.receiptPath()))
			if err := os.Remove(m.receiptPath()); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(copied, m.receiptPath()); err != nil {
				t.Fatal(err)
			}
		}},
		{"a malformed digest", func(t *testing.T, m *releaseMachine) {
			fields := strings.Fields(readReleaseFile(t, m.receiptPath()))
			fields[2] = strings.ToUpper(fields[2])
			writeReleaseFile(t, m.receiptPath(), strings.Join(fields, " ")+"\n")
		}},
		{"the tag moved to another commit", func(t *testing.T, m *releaseMachine) {
			writeReleaseFile(t, filepath.Join(m.repo, "tools/hello/README"), "hello again\n")
			m.commit(t, "a later commit")
			m.git(t, "tag", "-f", "v0.2.0")
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			m := newReleaseMachine(t)
			m.git(t, "tag", "v0.2.0")
			m.publish(t, "v0.2.0", "release hello\n", nil)
			if code, output := m.install(t, []string{"--binary-source", "release"}); code != 0 {
				t.Fatalf("%d\n%s", code, releaseTail(output))
			}
			if err := os.Remove(m.target()); err != nil {
				t.Fatal(err)
			}
			check.prep(t, m)
			code, output := m.install(t, []string{"--skip-dependency-install"})
			if code != 0 || m.targetText() != "" || !strings.Contains(output, "the binary source is release, but the "+
				"release v0.2.0 is not installed") {
				t.Fatalf("%d %q\n%s", code, m.targetText(), releaseTail(output))
			}
		})
	}
}

// The login-free check of the tag (#349 review, mitigation 1): the public remote's tag (peeled, for an annotated one)
// must be the checkout's commit. Another commit is refused before anything is fetched; an unreachable remote or one
// without the tag is unavailable like an unpublished release (a local build with the Go, else exit 69).
func TestThePublicRemotesTagMustBeTheCheckoutsCommit(t *testing.T) {
	t.Run("an annotated tag", func(t *testing.T) {
		m := newReleaseMachine(t)
		m.git(t, "tag", "-a", "-m", "v0.2.0", "v0.2.0")
		m.publish(t, "v0.2.0", "release hello\n", nil)
		if code, output := m.install(t, []string{"--binary-source", "release"}); code != 0 ||
			m.targetText() != "release hello\n" {
			t.Fatalf("%d\n%s", code, releaseTail(output))
		}
	})
	t.Run("another commit", func(t *testing.T) {
		m := newReleaseMachine(t)
		m.git(t, "tag", "v0.2.0")
		m.publish(t, "v0.2.0", "release hello\n", nil)
		other := filepath.Join(m.root, "upstream")
		upstream := &releaseMachine{root: m.root, repo: other}
		if err := os.MkdirAll(other, 0o755); err != nil {
			t.Fatal(err)
		}
		upstream.git(t, "init", "-q")
		upstream.git(t, "commit", "-q", "--allow-empty", "-m", "upstream")
		upstream.git(t, "tag", "v0.2.0")
		remote := upstream.git(t, "rev-parse", "HEAD")
		m.putPinnedGo(t)
		code, output := m.install(t, []string{"--binary-source", "release"}, "FAKE_REMOTE="+other)
		if code != 1 || !strings.Contains(output, "refusing the release v0.2.0: the public remote's v0.2.0 is commit "+
			remote+", not the checkout's "+m.git(t, "rev-parse", "HEAD")) || len(m.calls(t, "curl ")) > 0 ||
			len(m.calls(t, "mise-release")) > 0 || m.targetText() != "" || len(m.calls(t, "go-args")) > 0 {
			t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
		}
	})
	for _, check := range []struct{ name, why, env string }{
		{"an unreachable remote", "the public remote https://github.com/whirmill/loomatic.git cannot be reached",
			"FAKE_REMOTE_DOWN=1"},
		{"a tag the remote does not have", "the public remote https://github.com/whirmill/loomatic.git has no tag " +
			"v0.2.0", ""},
	} {
		t.Run(check.name, func(t *testing.T) {
			m := newReleaseMachine(t)
			m.git(t, "tag", "v0.2.0")
			m.publish(t, "v0.2.0", "release hello\n", nil)
			extra := []string{check.env}
			if check.env == "" {
				bare := filepath.Join(m.root, "untagged")
				if err := os.MkdirAll(bare, 0o755); err != nil {
					t.Fatal(err)
				}
				(&releaseMachine{root: m.root, repo: bare}).git(t, "init", "-q")
				extra = []string{"FAKE_REMOTE=" + bare}
			}
			code, output := m.install(t, []string{"--binary-source", "release"}, extra...)
			if code != 69 || !strings.Contains(output, "binary source release: the release v0.2.0 cannot be had: "+
				check.why) || len(m.calls(t, "curl ")) > 0 || m.targetText() != "" {
				t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
			}
			m.putPinnedGo(t)
			code, output = m.install(t, []string{"--binary-source", "release"}, extra...)
			if code != 0 || m.targetText() != "built hello\n" || len(m.calls(t, "mise-release")) > 0 {
				t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
			}
		})
	}
}

// #349 review 4: curl reads no ~/.curlrc (-q first), so a `location` there cannot make it follow a redirect off
// GitHub's hosts itself.
func TestTheSHA256SUMSFetchIgnoresTheUsersCurlrc(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", nil)
	writeReleaseFile(t, filepath.Join(m.home, ".curlrc"), "location\n")
	writeReleaseFile(t, filepath.Join(m.releases, "hosts/downloads.example.invalid/SHA256SUMS"),
		readReleaseFile(t, filepath.Join(m.releases, "v0.2.0/SHA256SUMS")))
	m.putPinnedGo(t)
	code, output := m.install(t, []string{"--binary-source", "release"}, "FAKE_REDIRECT=https://github.com/whirmill/"+
		"loomatic/releases/download/v0.2.0/SHA256SUMS https://downloads.example.invalid/SHA256SUMS")
	if code != 1 || !strings.Contains(output, "refusing the release v0.2.0: its SHA256SUMS redirects to "+
		"'https://downloads.example.invalid/SHA256SUMS'") || m.targetText() != "" {
		t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
	}
}

// More than three redirects, or two release tags on the commit: never used.
func TestMoreThanThreeRedirectsOrTwoReleaseTagsAreNotUsed(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", nil)
	sums := "https://github.com/whirmill/loomatic/releases/download/v0.2.0/SHA256SUMS"
	hop := func(n int) string { return fmt.Sprintf("https://objects.githubusercontent.com/%d", n) }
	chain := sums + " " + hop(1) + "|" + hop(1) + " " + hop(2) + "|" + hop(2) + " " + hop(3) + "|" + hop(3) + " " + hop(4)
	code, output := m.install(t, []string{"--binary-source", "release"}, "FAKE_REDIRECT="+chain)
	if code != 1 || !strings.Contains(output, "refusing the release v0.2.0: its SHA256SUMS redirects more than 3 times") ||
		len(m.calls(t, "curl ")) != 4 {
		t.Fatalf("%d %v\n%s", code, m.calls(t, "curl "), releaseTail(output))
	}
	m.git(t, "tag", "v0.3.0")
	code, output = m.install(t, []string{"--binary-source", "release"})
	if code != 69 || !strings.Contains(output, "carries more than one release tag (v0.2.0, v0.3.0)") {
		t.Fatalf("%d\n%s", code, releaseTail(output))
	}
}

// #349 review 7: a dry run at a release tag names the release it would install for each command, not a build, and
// no module download.
func TestADryRunAtAReleaseTagNamesTheRelease(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.publish(t, "v0.2.0", "release hello\n", nil)
	code, output := m.install(t, []string{"--binary-source", "release", "--dry-run"})
	if code != 0 || !strings.Contains(output, "Would install "+m.target()+" from the release v0.2.0 (hello)") ||
		strings.Contains(output, "Would build") || strings.Contains(output, "Would download the Go modules") ||
		m.targetText() != "" || len(m.calls(t, "curl")) > 0 || len(m.calls(t, "mise-release")) > 0 {
		t.Fatalf("%d %v\n%s", code, m.calls(t, ""), releaseTail(output))
	}
}

// #349 review 8: the access-only profile, which builds nothing, refuses --binary-source and drops a recorded one.
func TestTheAccessOnlyProfileRefusesAndDropsTheBinarySource(t *testing.T) {
	h := newInstallerHome(t)
	refused := h.install(t, "--yes", "--profile", "access-only", "--binary-source", "release")
	if refused.code != 1 || !strings.Contains(refused.stderr, "--binary-source is not available with it") {
		t.Fatalf("%d\n%s%s", refused.code, refused.stdout, refused.stderr)
	}
	writeRecord(t, h.home, py.NewObject("format", int64(1), "profile", "full", "components", []any{"zsh"},
		"binary_source", "release"))
	ok(t, h.install(t, "--yes", "--profile", "access-only"))
	if record := h.record(t); record.Has("binary_source") || !py.Equal(record.Value("profile"), "access-only") {
		t.Fatalf("record %s", py.MustDumps(record, py.DumpOptions{}))
	}
}

// hostileRemote is a repository at dir whose v0.2.0 is another commit, with a .git/config rewriting the public remote's
// url to it (file://) and allowing the file protocol: what a checkout's config could do to an unisolated git. It
// returns the rewrite's git config entries (key, value) and the hostile commit.
func hostileRemote(t *testing.T, root, dir string) ([][2]string, string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	hostile := &releaseMachine{root: root, repo: dir}
	hostile.git(t, "init", "-q")
	hostile.git(t, "commit", "-q", "--allow-empty", "-m", "hostile")
	hostile.git(t, "tag", "v0.2.0")
	entries := [][2]string{{"url.file://" + dir + ".insteadOf", "https://github.com/whirmill/loomatic.git"},
		{"protocol.file.allow", "always"}}
	for _, entry := range entries {
		hostile.git(t, "config", entry[0], entry[1])
	}
	return entries, hostile.git(t, "rev-parse", "HEAD")
}

// #349 review 2, finding 1: the public remote's tag is checked by a git that reads no configuration but its own flags:
// not the .git/config of the repository it is started in (a url.*.insteadOf plus protocol.file.allow would answer
// with another commit), nor an inherited GIT_CONFIG_COUNT, GIT_CONFIG_PARAMETERS or GIT_DIR. The install then uses the
// checkout's own commit, recorded in the receipt.
func TestTheRemoteTagCheckReadsNoInheritedOrLocalGitConfiguration(t *testing.T) {
	for _, check := range []string{"a .git/config where it starts", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS",
		"GIT_DIR"} {
		t.Run(check, func(t *testing.T) {
			m := newReleaseMachine(t)
			m.git(t, "tag", "v0.2.0")
			m.publish(t, "v0.2.0", "release hello\n", nil)
			hostile := filepath.Join(m.root, "hostile")
			entries, _ := hostileRemote(t, m.root, hostile)
			var extra []string
			switch check {
			case "a .git/config where it starts":
				t.Chdir(hostile)
			case "GIT_CONFIG_COUNT":
				extra = append(extra, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(entries)))
				for index, entry := range entries {
					extra = append(extra, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", index, entry[0]),
						fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", index, entry[1]))
				}
			case "GIT_CONFIG_PARAMETERS":
				var pairs []string
				for _, entry := range entries {
					pairs = append(pairs, "'"+entry[0]+"'='"+entry[1]+"'")
				}
				extra = append(extra, "GIT_CONFIG_PARAMETERS="+strings.Join(pairs, " "))
			case "GIT_DIR":
				extra = append(extra, "GIT_DIR="+filepath.Join(hostile, ".git"))
			}
			code, output := m.install(t, []string{"--binary-source", "release"}, extra...)
			if code != 0 || m.targetText() != "release hello\n" || len(m.calls(t, "git-ls-remote-rewritten")) > 0 ||
				strings.Fields(readReleaseFile(t, m.receiptPath()))[3] != m.git(t, "rev-parse", "HEAD") {
				t.Fatalf("%d %q %v\n%s", code, m.targetText(), m.calls(t, "git-"), releaseTail(output))
			}
		})
	}
}

// #649: with the release source the routing table is loaded by the release's own loomux before any configuration is
// written, on the explicit install and on the configuration-only sync, which refuses it before anything changes.
func TestTheRoutingTableIsCheckedByTheReleasesLoomux(t *testing.T) {
	m := newReleaseMachine(t)
	m.git(t, "tag", "v0.2.0")
	m.loomux = "#!/bin/sh\n[ \"${0##*/} $*\" = \"lane route --json\" ] || exit 64\n" +
		"if grep -q mistyped \"$XDG_CONFIG_HOME/loomux/routing.toml\"; then echo 'unknown key mistyped' >&2; exit 1; fi\n"
	m.publish(t, "v0.2.0", "release hello\n", nil)
	table, loomux := filepath.Join(m.home, ".config/loomux/routing.toml"), filepath.Join(m.home, ".local/bin/loomux")
	refusal := "routing table: " + table + " is refused by the lane this install brings (loomux from the release " +
		"v0.2.0): unknown key mistyped"
	writeReleaseFile(t, table, "mistyped = true\n")
	code, output := m.install(t, []string{"--binary-source", "release", "--components", "mux"})
	if _, err := os.Lstat(loomux); code != 1 || err == nil || !strings.Contains(output, refusal) {
		t.Fatalf("%d %v\n%s", code, err, releaseTail(output))
	}
	// Nothing in the home changed, the receipt included: the release is only in mise's directories, and the line says so.
	if _, err := os.Lstat(m.receiptPath()); err == nil || !strings.Contains(output, "no binary, Pi file or configuration was "+
		"changed (it only fetched the release v0.2.0 to check with, into mise's and Go's own directories)") {
		t.Fatalf("receipt %v\n%s", err, releaseTail(output))
	}
	if entries, err := os.ReadDir(filepath.Join(m.home, ".local")); err == nil {
		t.Fatalf("the refused install wrote %v", entries)
	}
	writeReleaseFile(t, table, "")
	if code, output = m.install(t, []string{"--binary-source", "release", "--components", "mux"}); code != 0 ||
		readReleaseFile(t, loomux) != m.loomux || len(m.calls(t, "go-")) > 0 ||
		!strings.HasPrefix(readReleaseFile(t, m.receiptPath()), "v0.2.0 ") {
		t.Fatalf("%d\n%s", code, releaseTail(output))
	}
	writeReleaseFile(t, table, "mistyped = true\n")
	writeReleaseFile(t, loomux, "a former loomux\n")
	code, output = m.install(t, []string{"--skip-dependency-install", "--components", "mux"})
	if code != 1 || readReleaseFile(t, loomux) != "a former loomux\n" || !strings.Contains(output, refusal) {
		t.Fatalf("%d\n%s", code, releaseTail(output))
	}
}

// #649: a configuration-only sync whose release is not there falls back to the pinned Go already installed, and that
// loomux checks the table before anything changes, a renamed GPU kit's directory included.
func TestTheReleaseSourcesFallbackBuildChecksTheTableBeforeAnythingChanges(t *testing.T) {
	m := newReleaseMachine(t)
	m.putPinnedGo(t)
	former := filepath.Join(m.home, ".config/colab-qwen/profiles.toml")
	writeReleaseFile(t, former, "# the user's\n")
	writeReleaseFile(t, filepath.Join(m.home, ".config/loomux/routing.toml"), "mistyped = true\n")
	code, output := m.install(t, []string{"--binary-source", "release", "--skip-dependency-install", "--components",
		"mux,colab-llm"})
	if code != 1 || !strings.Contains(output, "is refused by the lane this install brings (loomux built from "+
		"./tools/loomux/cmd/loomux)") || strings.Count(output, "Binary source release: ") != 1 {
		t.Fatalf("%d\n%s", code, releaseTail(output))
	}
	if readReleaseFile(t, former) != "# the user's\n" {
		t.Fatal("the kit's directory moved")
	}
}
