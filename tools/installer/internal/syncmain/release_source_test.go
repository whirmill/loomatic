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

// The fake mise: --version, the go key (the fake go) and the release key, checked as mise checks a locked github:
// tool (the lock's provenance requirement with the attestation settings on, the attestation, the archive's sha256).
const releaseFakeMise = `#!/bin/sh
if [ "$1" = --version ]; then printf '%s\n' "${FAKE_MISE_VERSION:-2026.11.8 linux-x64 (2026-11-14)}"; exit 0; fi
printf 'mise %s\n' "$*" >>"$FAKE_LOG"
[ "$1" = install ] || exit 0
digest() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -c1-64; }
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
    printf 'mise-release attestations=%s,%s locked=%s\n' "${MISE_GITHUB_ATTESTATIONS-unset}" \
      "${MISE_GITHUB_GITHUB_ATTESTATIONS-unset}" "${MISE_LOCKED-unset}" >>"$FAKE_LOG"
    if ! grep -qx 'provenance = "github-attestations"' "$lock" || [ "${MISE_GITHUB_ATTESTATIONS-}" != true ] ||
      [ "${MISE_GITHUB_GITHUB_ATTESTATIONS-}" != true ]; then
      echo 'mise ERROR Lockfile requires github-attestations provenance but the verification setting is disabled' >&2
      exit 1
    fi
    if [ -n "${FAKE_ATTESTATION_FAILS-}" ]; then echo 'mise ERROR GitHub attestation verification failed' >&2; exit 1; fi
    url=$(sed -n 's/^url = "\(.*\)"$/\1/p' "$lock")
    file=$FAKE_RELEASES/${url#https://github.com/whirmill/loomatic/releases/download/}
    want=$(sed -n 's/^checksum = "sha256:\(.*\)"$/\1/p' "$lock")
    got=$(digest "$file")
    if [ "$want" != "$got" ]; then printf 'mise ERROR Checksum mismatch: %s %s\n' "$want" "$got" >&2; exit 1; fi
    version=$(sed -n 's/^version = "\(.*\)"$/\1/p' "$lock")
    dir=$MISE_DATA_DIR/installs/github-whirmill-loomatic/$version
    rm -rf "$dir" && mkdir -p "$dir" && tar -xzf "$file" -C "$dir" --strip-components=1 || exit 1 ;;
  esac
done
`

// The fake curl: the request's URL from $FAKE_RELEASES (github.com's release downloads by tag, another host's under
// its name), or the redirect FAKE_REDIRECT names ("<from> <to>"); --write-out's status and redirect, as curl -w.
const releaseFakeCurl = `#!/bin/sh
out='' url=''
while [ $# -gt 0 ]; do
  case $1 in
  --output) out=$2; shift ;;
  --write-out|--proto|--max-time|--max-filesize) shift ;;
  --) url=$2; break ;;
  esac
  shift
done
printf 'curl %s\n' "$url" >>"$FAKE_LOG"
case " ${FAKE_REDIRECT-} " in " $url "*) printf '302 %s' "${FAKE_REDIRECT#* }"; exit 0 ;; esac
case $url in
https://github.com/whirmill/loomatic/releases/download/*) file=$FAKE_RELEASES/${url#https://github.com/whirmill/loomatic/releases/download/} ;;
https://*) rest=${url#https://}; file=$FAKE_RELEASES/hosts/$rest ;;
*) echo "curl: (1) Protocol not supported" >&2; exit 1 ;;
esac
if [ -f "$file" ]; then cat "$file" >"$out"; printf '200 '; else printf '404 '; fi
`

var releaseTools = []string{"sh", "bash", "env", "cat", "mkdir", "chmod", "ln", "git", "ls", "tr", "basename", "sed",
	"grep", "cut", "cp", "rm", "tar", "gzip", "sha256sum", "shasum", "dirname"}

type releaseMachine struct {
	root, repo, home, log, releases, lockCopy, pin string
	env                                            []string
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
	for name, body := range map[string]string{"mise": releaseFakeMise, "curl": releaseFakeCurl,
		"go": "#!/bin/sh\nprintf 'path-go %s\\n' \"$*\" >>\"$FAKE_LOG\"\nexit 9\n"} {
		writeReleaseFile(t, filepath.Join(bin, name), body)
		if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeReleaseFile(t, m.log, "")
	m.env = []string{"PATH=" + bin + ":" + toolDir, "HOME=" + m.home, "FAKE_LOG=" + m.log, "FAKE_GO_SOURCE=" + fakeGo,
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
	for _, entry := range []struct {
		name string
		mode int64
		body string
	}{{top + "/", 0o755, ""}, {top + "/bin/", 0o755, ""}, {top + "/bin/hello", 0o755, text}} {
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
	if got := m.calls(t, "mise-release"); !slices.Equal(got, []string{"mise-release attestations=true,true locked=1"}) {
		t.Fatalf("%v", got)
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
		"v0.2.0 "+asset+" "+digest+" "+dir+"\n" {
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
