package syncmain

// The release binary source's shell side (#330 part 2, installer/release-source.sh): without the pinned Go,
// installer/sync runs a release's loomatic-sync only from the verified install of the release whose tag is exactly the
// checkout's commit, and installer/bootstrap installs that release (SHA256SUMS, a machine-local mise.lock, the
// attestation) instead of the Go. A checkout of the four scripts in a Git repository, a fake mise and curl first on a
// system PATH (releaseFakeMise, releaseFakeCurl), a fake release tree in a temporary directory: never the network.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// The release's fake loomatic-sync: it records how it was run.
const releaseFakeSync = "#!/bin/sh\nprintf 'release-sync %s | root=%s prog=%s\\n' \"$*\" \"$LOOMATIC_SYNC_ROOT\" " +
	"\"$LOOMATIC_SYNC_PROG\" >>\"$FAKE_LOG\"\n"

type releaseShell struct {
	base, checkout, home, data, log, releases string
	cwd                                       string // where the scripts start ("": a new empty directory)
	env                                       []string
}

func newReleaseShell(t *testing.T) *releaseShell {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &releaseShell{base: base, checkout: filepath.Join(base, "checkout"), home: filepath.Join(base, "home"),
		log: filepath.Join(base, "log"), releases: filepath.Join(base, "releases")}
	s.data = filepath.Join(s.home, "mise")
	bin := filepath.Join(base, "bin")
	for _, directory := range []string{filepath.Join(s.checkout, "installer"), s.home, bin, s.releases} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"installer/sync", "installer/bootstrap", "installer/mise.toml",
		"installer/release-source.sh"} {
		data, err := os.ReadFile(gokit.RepoPath(t, name))
		if errors.Is(err, fs.ErrNotExist) && name == "installer/release-source.sh" {
			continue // a checkout before #330 has none: its scripts then fail the assertions, not the setup
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.checkout, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeReleaseFile(t, filepath.Join(s.checkout, "tools/hello/README"), "hello\n")
	for name, body := range map[string]string{"mise": releaseFakeMise, "curl": releaseFakeCurl, "git": releaseFakeGit} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	s.env = gokit.Env(t, "HOME="+s.home, "PATH="+gokit.SystemPath(bin), "FAKE_LOG="+s.log, "FAKE_RELEASES="+s.releases,
		"FAKE_REAL_GIT="+realGit, "FAKE_REMOTE="+s.checkout,
		"FAKE_LOCK_COPY="+filepath.Join(base, "mise.lock.copy"), "FAKE_GO_SOURCE="+filepath.Join(base, "no-go"),
		"MISE_DATA_DIR="+s.data, "XDG_CACHE_HOME="+filepath.Join(base, "cache"))
	s.git(t, "init", "-q")
	s.commit(t, "the fixture")
	return s
}

func (s *releaseShell) git(t *testing.T, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", s.checkout, "-c", "user.name=Fixture", "-c",
		"user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
	command.Env = gokit.With(gokit.Env(t), "HOME="+filepath.Join(s.base, "git-home"), "GIT_CONFIG_NOSYSTEM=1")
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (s *releaseShell) commit(t *testing.T, message string) {
	t.Helper()
	s.git(t, "add", "-A")
	s.git(t, "commit", "-q", "--allow-empty", "-m", message)
}

func releaseShellPlatform(t *testing.T) string {
	t.Helper()
	platform := runtime.GOOS + "-" + runtime.GOARCH
	if !slices.Contains([]string{"darwin-arm64", "linux-amd64", "linux-arm64"}, platform) {
		t.Skipf("the releases have no %s archive", platform)
	}
	return platform
}

// publish lays out tag's release with a bin/loomatic-sync (releaseFakeSync) and a SHA256SUMS whose line for it is
// digest (""): its true one); it returns the archive's true digest.
func (s *releaseShell) publish(t *testing.T, tag, digest string) string {
	t.Helper()
	return s.publishSync(t, tag, digest, releaseFakeSync)
}

// publishSync is publish with the archive's loomatic-sync body sync.
func (s *releaseShell) publishSync(t *testing.T, tag, digest, sync string) string {
	t.Helper()
	platform := releaseShellPlatform(t)
	name := "loomatic-" + tag + "-" + platform + ".tar.gz"
	top := strings.TrimSuffix(name, ".tar.gz")
	var buffer bytes.Buffer
	zipped := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(zipped)
	for _, entry := range []struct{ name, body string }{{top + "/", ""}, {top + "/bin/", ""},
		{top + "/bin/loomatic-sync", sync}} {
		header := &tar.Header{Name: entry.name, Mode: 0o755, Size: int64(len(entry.body)), Typeflag: tar.TypeReg}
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
	directory := filepath.Join(s.releases, tag)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, name), buffer.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buffer.Bytes())
	actual := hex.EncodeToString(sum[:])
	if digest == "" {
		digest = actual
	}
	writeReleaseFile(t, filepath.Join(directory, "SHA256SUMS"), digest+"  "+name+"\n")
	return actual
}

// install places a release's loomatic-sync where mise installs tag's version, and a receipt line (nothing when "").
func (s *releaseShell) install(t *testing.T, tag, receipt string) string {
	t.Helper()
	return s.installAt(t, s.data, tag, receipt)
}

// installAt is install with mise's data directory data.
func (s *releaseShell) installAt(t *testing.T, data, tag, receipt string) string {
	t.Helper()
	dir := filepath.Join(data, "installs/github-whirmill-loomatic", strings.TrimPrefix(tag, "v"))
	writeReleaseFile(t, filepath.Join(dir, "bin/loomatic-sync"), releaseFakeSync)
	if err := os.Chmod(filepath.Join(dir, "bin/loomatic-sync"), 0o755); err != nil {
		t.Fatal(err)
	}
	if receipt != "" {
		writeReleaseFile(t, filepath.Join(s.home, ".local/state/loomatic/release-install"), receipt+"\n")
	}
	return dir
}

func (s *releaseShell) recordRelease(t *testing.T) {
	t.Helper()
	writeReleaseFile(t, filepath.Join(s.home, ".local/state/loomatic/installed.json"),
		"{\n  \"binary_source\": \"release\",\n  \"components\": [],\n  \"format\": 1\n}\n")
}

func (s *releaseShell) run(t *testing.T, script string, args ...string) (syncResult, string) {
	t.Helper()
	command := exec.Command("/bin/sh", append([]string{filepath.Join(s.checkout, "installer", script)}, args...)...)
	command.Env, command.Dir = s.env, s.cwd
	if s.cwd == "" {
		command.Dir = t.TempDir()
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(s.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	_ = os.Remove(s.log)
	return syncResult{code, stdout.String(), stderr.String()}, string(data)
}

// installer/sync without the pinned Go runs a release's loomatic-sync only from the install the receipt vouches for:
// the tag at HEAD, this platform, mise's install directory of that version; another version's, another path's, a
// link, a later commit, a checkout with local changes, or no release source chosen exits 69 and runs nothing.
func TestTheWrapperRunsOnlyTheVerifiedReleaseInstallerOfTheTagAtHEAD(t *testing.T) {
	platform := releaseShellPlatform(t)
	digest := strings.Repeat("ab", 32)
	args := []string{"install", "--yes", "--skip-dependency-install"}
	for _, check := range []struct {
		name string
		prep func(t *testing.T, s *releaseShell)
		runs bool
	}{
		{"the verified install of the tag at HEAD", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.2.0", "")
			s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
		}, true},
		{"chosen by the flag instead of the record", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.2.0", "")
			s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
			if err := os.Remove(filepath.Join(s.home, ".local/state/loomatic/installed.json")); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"no receipt", func(t *testing.T, s *releaseShell) { s.install(t, "v0.2.0", "") }, false},
		{"another version's install", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.1.0", "")
			s.install(t, "v0.1.0", "v0.1.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
		}, false},
		{"another path's loomatic-sync", func(t *testing.T, s *releaseShell) {
			other := filepath.Join(s.base, "elsewhere")
			writeReleaseFile(t, filepath.Join(other, "bin/loomatic-sync"), releaseFakeSync)
			if err := os.Chmod(filepath.Join(other, "bin/loomatic-sync"), 0o755); err != nil {
				t.Fatal(err)
			}
			s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+other)
		}, false},
		{"another platform's receipt", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.2.0", "")
			s.install(t, "v0.2.0", "v0.2.0 plan9-amd64 "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
		}, false},
		{"a linked loomatic-sync", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.2.0", "")
			s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
			target := filepath.Join(s.base, "linked-sync")
			writeReleaseFile(t, target, releaseFakeSync)
			if err := os.Chmod(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "bin/loomatic-sync")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, "bin/loomatic-sync")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a later commit", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.2.0", "")
			s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
			writeReleaseFile(t, filepath.Join(s.checkout, "tools/hello/README"), "hello again\n")
			s.commit(t, "a later commit")
		}, false},
		{"local changes in the Go sources", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.2.0", "")
			s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
			writeReleaseFile(t, filepath.Join(s.checkout, "tools/hello/extra.go"), "package hello\n")
		}, false},
		{"a linked version directory", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.2.0", "")
			s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
			if err := os.Rename(dir, dir+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dir+".real", dir); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a linked receipt", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.2.0", "")
			copied := filepath.Join(s.base, "receipt-copy")
			writeReleaseFile(t, copied, "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir+"\n")
			receipt := filepath.Join(s.home, ".local/state/loomatic/release-install")
			if err := os.Symlink(copied, receipt); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the source binary source", func(t *testing.T, s *releaseShell) {
			dir := s.install(t, "v0.2.0", "")
			s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
			if err := os.Remove(filepath.Join(s.home, ".local/state/loomatic/installed.json")); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(check.name, func(t *testing.T) {
			s := newReleaseShell(t)
			s.git(t, "tag", "v0.2.0")
			s.recordRelease(t)
			check.prep(t, s)
			argv := args
			if check.name == "chosen by the flag instead of the record" {
				argv = append(slices.Clone(args), "--binary-source", "release")
			}
			result, log := s.run(t, "sync", argv...)
			if check.runs {
				want := "release-sync " + strings.Join(argv, " ") + " | root=" + s.checkout + " prog=sync\n"
				if result.code != 0 || log != want {
					t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
				}
				return
			}
			if result.code != 69 || strings.Contains(log, "release-sync") ||
				!strings.Contains(result.stderr, "the pinned Go (go ") {
				t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
			}
			if check.name != "the source binary source" && !strings.Contains(result.stderr, "(binary source release: ") {
				t.Fatalf("no reason given: %s", result.stderr)
			}
		})
	}
}

// installer/bootstrap with the release source and no pinned Go: the release of the tag at HEAD through mise (the lock
// from its SHA256SUMS, provenance required, attestation verification on), never the Go, then installer/sync install,
// which runs that release's loomatic-sync. A checkout that is no release's commit exits 69 and installs nothing; a
// release whose digest or attestation fails exits 1, with no receipt and no installer run.
func TestBootstrapWithTheReleaseSourceInstallsTheVerifiedReleaseInsteadOfGo(t *testing.T) {
	platform := releaseShellPlatform(t)
	args := []string{"--binary-source", "release", "--yes"}
	t.Run("at a release tag", func(t *testing.T) {
		s := newReleaseShell(t)
		s.git(t, "tag", "v0.2.0")
		digest := s.publish(t, "v0.2.0", "")
		result, log := s.run(t, "bootstrap", args...)
		dir := filepath.Join(s.data, "installs/github-whirmill-loomatic/0.2.0")
		if result.code != 0 || !strings.Contains(log, releaseMiseLine+"\n") ||
			strings.Contains(log, "mise install --locked go") ||
			!strings.HasSuffix(log, "release-sync install "+strings.Join(args, " ")+" | root="+s.checkout+" prog=sync\n") {
			t.Fatalf("%d %q\n%s\n%s", result.code, log, result.stdout, result.stderr)
		}
		lock := readReleaseFile(t, filepath.Join(s.base, "mise.lock.copy"))
		if !strings.Contains(lock, "checksum = \"sha256:"+digest+"\"\n") ||
			!strings.Contains(lock, "provenance = \"github-attestations\"\n") {
			t.Fatal(lock)
		}
		if got := readReleaseFile(t, filepath.Join(s.home, ".local/state/loomatic/release-install")); got !=
			"v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir+"\n" {
			t.Fatalf("receipt %q", got)
		}
	})
	for _, check := range []struct {
		name, want string
		code       int
		prep       func(t *testing.T, s *releaseShell)
		extra      []string
	}{
		{name: "an untagged commit", code: 69, want: "binary source release: the checkout's commit ",
			prep: func(t *testing.T, s *releaseShell) { s.publish(t, "v0.2.0", "") }},
		{name: "a checksum mismatch", code: 1, want: "binary source release: refusing the release v0.2.0: mise did " +
			"not install it", prep: func(t *testing.T, s *releaseShell) {
			s.git(t, "tag", "v0.2.0")
			s.publish(t, "v0.2.0", strings.Repeat("0", 64))
		}},
		{name: "a failed attestation", code: 1, want: "binary source release: refusing the release v0.2.0: mise did " +
			"not install it", prep: func(t *testing.T, s *releaseShell) {
			s.git(t, "tag", "v0.2.0")
			s.publish(t, "v0.2.0", "")
		}, extra: []string{"FAKE_ATTESTATION_FAILS=1"}},
		{name: "a mise too old to verify it", code: 1, want: "refusing the release v0.2.0: mise '2026.10.2' cannot " +
			"verify its provenance attestation", prep: func(t *testing.T, s *releaseShell) {
			s.git(t, "tag", "v0.2.0")
			s.publish(t, "v0.2.0", "")
		}, extra: []string{"FAKE_MISE_VERSION=2026.10.2"}},
		{name: "a redirect off GitHub", code: 1, want: "refusing the release v0.2.0: its SHA256SUMS redirects to " +
			"'https://downloads.example.invalid/SHA256SUMS', not an HTTPS URL on github.com",
			prep: func(t *testing.T, s *releaseShell) {
				s.git(t, "tag", "v0.2.0")
				s.publish(t, "v0.2.0", "")
			}, extra: []string{"FAKE_REDIRECT=https://github.com/whirmill/loomatic/releases/download/v0.2.0/SHA256SUMS " +
				"https://downloads.example.invalid/SHA256SUMS"}},
		{name: "an unpublished release", code: 69, want: "binary source release: the release v0.3.0 cannot be had: it " +
			"is not published", prep: func(t *testing.T, s *releaseShell) { s.git(t, "tag", "v0.3.0") }},
	} {
		t.Run(check.name, func(t *testing.T) {
			s := newReleaseShell(t)
			check.prep(t, s)
			s.env = gokit.With(s.env, check.extra...)
			result, log := s.run(t, "bootstrap", args...)
			if result.code != check.code || !strings.Contains(result.stderr, check.want) ||
				strings.Contains(log, "release-sync") || strings.Contains(log, "mise install --locked go") ||
				releaseExists(filepath.Join(s.home, ".local/state/loomatic/release-install")) {
				t.Fatalf("%d %q\n%s\n%s", result.code, log, result.stdout, result.stderr)
			}
		})
	}
}

func releaseExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// The review fixes of #349 on installer/bootstrap's release path: no inherited MISE_* setting reaches the install
// (a hostile MISE_LOCKFILE or MISE_URL_REPLACEMENTS would install a forged archive), a mise that does not honor the
// forced provenance settings is refused, curl reads no ~/.curlrc, an oversized SHA256SUMS (curl exit 63) is refused,
// the public remote's tag must be the checkout's commit, and another --home never takes this home's release path.
func TestBootstrapsReleasePathHoldsAgainstItsEnvironment(t *testing.T) {
	args := []string{"--binary-source", "release", "--yes"}
	sums := "https://github.com/whirmill/loomatic/releases/download/v0.2.0/SHA256SUMS"
	t.Run("hostile mise settings", func(t *testing.T) {
		s := newReleaseShell(t)
		s.git(t, "tag", "v0.2.0")
		s.publish(t, "v0.2.0", "")
		s.env = gokit.With(s.env, "MISE_LOCKFILE=false", `MISE_URL_REPLACEMENTS={"https://github.com":"http://127.0.0.1:9"}`,
			"MISE_LOCKED_SCOPES=project", "MISE_LOCKED_VERIFY_PROVENANCE=false", "MISE_PROVENANCE_API_FAILURES_FATAL=false")
		result, log := s.run(t, "bootstrap", args...)
		if result.code != 0 || strings.Contains(log, "forged-sync") || !strings.Contains(log, releaseMiseLine+"\n") ||
			!strings.Contains(log, "release-sync install") {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
	})
	for _, check := range []struct {
		name, want string
		code       int
		prep       func(t *testing.T, s *releaseShell)
	}{
		{"a mise that ignores the provenance settings", "refusing the release v0.2.0: mise does not honor " +
			"MISE_GITHUB_ATTESTATIONS=true", 1, func(t *testing.T, s *releaseShell) {
			s.env = gokit.With(s.env, "FAKE_MISE_IGNORES=1")
		}},
		{"a curlrc that follows redirects", "refusing the release v0.2.0: its SHA256SUMS redirects to " +
			"'https://downloads.example.invalid/SHA256SUMS'", 1, func(t *testing.T, s *releaseShell) {
			writeReleaseFile(t, filepath.Join(s.home, ".curlrc"), "location\n")
			writeReleaseFile(t, filepath.Join(s.releases, "hosts/downloads.example.invalid/SHA256SUMS"),
				readReleaseFile(t, filepath.Join(s.releases, "v0.2.0/SHA256SUMS")))
			s.env = gokit.With(s.env, "FAKE_REDIRECT="+sums+" https://downloads.example.invalid/SHA256SUMS")
		}},
		{"an oversized SHA256SUMS", "refusing the release v0.2.0: its SHA256SUMS is larger than 65536 bytes", 1,
			func(t *testing.T, s *releaseShell) {
				path := filepath.Join(s.releases, "v0.2.0/SHA256SUMS")
				writeReleaseFile(t, path, readReleaseFile(t, path)+strings.Repeat(strings.Repeat("1", 64)+"  pad\n", 1000))
			}},
		{"the public remote's tag on another commit", "refusing the release v0.2.0: the public remote's v0.2.0 is " +
			"commit ", 1, func(t *testing.T, s *releaseShell) {
			other := filepath.Join(s.base, "upstream")
			if err := os.MkdirAll(other, 0o755); err != nil {
				t.Fatal(err)
			}
			upstream := &releaseShell{base: s.base, checkout: other}
			upstream.git(t, "init", "-q")
			upstream.git(t, "commit", "-q", "--allow-empty", "-m", "upstream")
			upstream.git(t, "tag", "v0.2.0")
			s.env = gokit.With(s.env, "FAKE_REMOTE="+other)
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			s := newReleaseShell(t)
			s.git(t, "tag", "v0.2.0")
			s.publish(t, "v0.2.0", "")
			check.prep(t, s)
			result, log := s.run(t, "bootstrap", args...)
			if result.code != check.code || !strings.Contains(result.stderr, check.want) ||
				strings.Contains(log, "release-sync") || strings.Contains(log, "mise install --locked go") ||
				releaseExists(filepath.Join(s.home, ".local/state/loomatic/release-install")) {
				t.Fatalf("%d %q\n%s\n%s", result.code, log, result.stdout, result.stderr)
			}
		})
	}
	t.Run("another home", func(t *testing.T) {
		s := newReleaseShell(t)
		s.git(t, "tag", "v0.2.0")
		s.publish(t, "v0.2.0", "")
		writeReleaseFile(t, filepath.Join(s.checkout, "installer/sync"), "#!/bin/sh\nprintf 'sync-stub %s\\n' \"$*\" >>\"$FAKE_LOG\"\n")
		writeReleaseFile(t, filepath.Join(s.base, "no-go"), "#!/bin/sh\n")
		other := filepath.Join(s.base, "other-home")
		result, log := s.run(t, "bootstrap", append(slices.Clone(args), "--home", other)...)
		if result.code != 0 || !strings.Contains(log, "mise install --locked go\n") || strings.Contains(log, "mise-release") ||
			!strings.Contains(log, "sync-stub install --binary-source release --yes --home "+other+"\n") ||
			releaseExists(filepath.Join(s.home, ".local/state/loomatic/release-install")) {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
	})
}

// #349 review 3 on the shell side: bootstrap keeps an installed release only when the receipt vouches for the very
// digest SHA256SUMS lists now; a rebuilt release of the same tag is reinstalled (--force) and its own loomatic-sync runs.
func TestBootstrapReinstallsAReleaseWhoseDigestChanged(t *testing.T) {
	s := newReleaseShell(t)
	s.git(t, "tag", "v0.2.0")
	s.publish(t, "v0.2.0", "")
	args := []string{"--binary-source", "release", "--yes"}
	if result, log := s.run(t, "bootstrap", args...); result.code != 0 || !strings.Contains(log, "release-sync install") {
		t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
	}
	rebuilt := "#!/bin/sh\nprintf 'rebuilt-sync %s\\n' \"$*\" >>\"$FAKE_LOG\"\n"
	digest := s.publishSync(t, "v0.2.0", "", rebuilt)
	result, log := s.run(t, "bootstrap", args...)
	if result.code != 0 || !strings.Contains(log, "mise install --locked --force github:whirmill/loomatic\n") ||
		!strings.Contains(log, "rebuilt-sync install") || strings.Contains(log, "release-sync") ||
		!strings.Contains(readReleaseFile(t, filepath.Join(s.home, ".local/state/loomatic/release-install")), " "+digest+" ") {
		t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
	}
}

// installer/sync with trailing slashes on HOME and MISE_DATA_DIR still finds the receipt's install (#349 review 9);
// a receipt of a commit the tag no longer names is never trusted; bootstrap's --dry-run names the release it would
// install and its --skip-dependency-install runs only a verified one; access-only takes no --binary-source.
func TestTheReleaseShellPathsMatchTheReceiptExactly(t *testing.T) {
	platform := releaseShellPlatform(t)
	digest := strings.Repeat("ab", 32)
	t.Run("trailing slashes", func(t *testing.T) {
		s := newReleaseShell(t)
		s.git(t, "tag", "v0.2.0")
		s.recordRelease(t)
		dir := s.install(t, "v0.2.0", "")
		s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
		s.env = gokit.With(s.env, "HOME="+s.home+"/", "MISE_DATA_DIR="+s.data+"//")
		result, log := s.run(t, "sync", "install", "--yes", "--skip-dependency-install")
		if result.code != 0 || !strings.Contains(log, "release-sync install") {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
	})
	t.Run("a tag moved to another commit", func(t *testing.T) {
		s := newReleaseShell(t)
		s.git(t, "tag", "v0.2.0")
		s.recordRelease(t)
		dir := s.install(t, "v0.2.0", "")
		s.install(t, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
		writeReleaseFile(t, filepath.Join(s.checkout, "tools/hello/README"), "hello again\n")
		s.commit(t, "a later commit")
		s.git(t, "tag", "-f", "v0.2.0")
		result, log := s.run(t, "sync", "install", "--yes", "--skip-dependency-install")
		if result.code != 69 || strings.Contains(log, "release-sync") ||
			!strings.Contains(result.stderr, "no verified install of the release v0.2.0 for the commit") {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
	})
	t.Run("bootstrap's dry run and configuration-only sync", func(t *testing.T) {
		s := newReleaseShell(t)
		s.git(t, "tag", "v0.2.0")
		s.publish(t, "v0.2.0", "")
		result, log := s.run(t, "bootstrap", "--binary-source", "release", "--dry-run")
		if result.code != 0 || !strings.Contains(result.stdout, "Would install the release v0.2.0 with mise") || log != "" {
			t.Fatalf("%d %q\n%s%s", result.code, log, result.stdout, result.stderr)
		}
		result, log = s.run(t, "bootstrap", "--binary-source", "release", "--skip-dependency-install")
		if result.code != 69 || log != "" {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
		if result, _ := s.run(t, "bootstrap", "--binary-source", "release", "--yes"); result.code != 0 {
			t.Fatalf("%d\n%s", result.code, result.stderr)
		}
		result, log = s.run(t, "bootstrap", "--binary-source", "release", "--skip-dependency-install")
		if result.code != 0 || log != "release-sync install --binary-source release --skip-dependency-install | root="+
			s.checkout+" prog=sync\n" {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
	})
	t.Run("access-only", func(t *testing.T) {
		s := newReleaseShell(t)
		result, log := s.run(t, "bootstrap", "--profile", "access-only", "--binary-source", "release", "--yes")
		if result.code != 2 || !strings.Contains(result.stderr, "not --binary-source") || log != "" {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
	})
}

// withoutKeys is environ without the entries of keys.
func withoutKeys(environ []string, keys ...string) []string {
	var out []string
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(keys, name) {
			out = append(out, entry)
		}
	}
	return out
}

// #349 review 2, finding 1 on the shell side: bootstrap's check of the public remote's tag reads no .git/config of the
// directory it starts in and no inherited GIT_CONFIG_COUNT, GIT_CONFIG_PARAMETERS or GIT_DIR: the install takes the
// checkout's own commit, and installer/sync then runs its release.
func TestBootstrapsRemoteTagCheckReadsNoInheritedOrLocalGitConfiguration(t *testing.T) {
	for _, check := range []string{"a .git/config where it starts", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS",
		"GIT_DIR"} {
		t.Run(check, func(t *testing.T) {
			s := newReleaseShell(t)
			s.git(t, "tag", "v0.2.0")
			s.publish(t, "v0.2.0", "")
			hostile := filepath.Join(s.base, "hostile")
			entries, _ := hostileRemote(t, s.base, hostile)
			switch check {
			case "a .git/config where it starts":
				s.cwd = hostile
			case "GIT_CONFIG_COUNT":
				extra := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(entries))}
				for index, entry := range entries {
					extra = append(extra, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", index, entry[0]),
						fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", index, entry[1]))
				}
				s.env = gokit.With(s.env, extra...)
			case "GIT_CONFIG_PARAMETERS":
				var pairs []string
				for _, entry := range entries {
					pairs = append(pairs, "'"+entry[0]+"'='"+entry[1]+"'")
				}
				s.env = gokit.With(s.env, "GIT_CONFIG_PARAMETERS="+strings.Join(pairs, " "))
			case "GIT_DIR":
				s.env = gokit.With(s.env, "GIT_DIR="+filepath.Join(hostile, ".git"))
			}
			result, log := s.run(t, "bootstrap", "--binary-source", "release", "--yes")
			receipt := filepath.Join(s.home, ".local/state/loomatic/release-install")
			if result.code != 0 || strings.Contains(log, "git-ls-remote-rewritten") ||
				!strings.Contains(log, "release-sync install") || !releaseExists(receipt) ||
				strings.Fields(readReleaseFile(t, receipt))[3] != s.git(t, "rev-parse", "HEAD") {
				t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
			}
		})
	}
}

// #349 review 2, finding 2: with MISE_DATA_DIR unset, mise's data directory comes from XDG_DATA_HOME or HOME, and a
// trailing slash there leaves a repeated slash inside the path; the shell writes and reads the receipt's directory as
// Go's filepath.Clean does, so bootstrap's receipt, installer/sync and the Go installer agree.
func TestRepeatedSlashesInMisesDataDirectoryMatchTheReceipt(t *testing.T) {
	platform := releaseShellPlatform(t)
	digest := strings.Repeat("ab", 32)
	t.Run("XDG_DATA_HOME with a trailing slash", func(t *testing.T) {
		s := newReleaseShell(t)
		s.git(t, "tag", "v0.2.0")
		s.recordRelease(t)
		xdg := filepath.Join(s.base, "xdg")
		dir := s.installAt(t, filepath.Join(xdg, "mise"), "v0.2.0", "")
		s.installAt(t, filepath.Join(xdg, "mise"), "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+
			s.git(t, "rev-parse", "HEAD")+" "+dir)
		s.env = append(withoutKeys(s.env, "MISE_DATA_DIR", "XDG_DATA_HOME"), "XDG_DATA_HOME="+xdg+"/")
		result, log := s.run(t, "sync", "install", "--yes", "--skip-dependency-install")
		if result.code != 0 || !strings.Contains(log, "release-sync install") {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
	})
	t.Run("HOME with a trailing slash, no XDG_DATA_HOME", func(t *testing.T) {
		s := newReleaseShell(t)
		s.git(t, "tag", "v0.2.0")
		s.recordRelease(t)
		data := filepath.Join(s.home, ".local/share/mise")
		dir := s.installAt(t, data, "v0.2.0", "")
		s.installAt(t, data, "v0.2.0", "v0.2.0 "+platform+" "+digest+" "+s.git(t, "rev-parse", "HEAD")+" "+dir)
		s.env = append(withoutKeys(s.env, "MISE_DATA_DIR", "XDG_DATA_HOME", "HOME"), "HOME="+s.home+"/")
		result, log := s.run(t, "sync", "install", "--yes", "--skip-dependency-install")
		if result.code != 0 || !strings.Contains(log, "release-sync install") {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
	})
	t.Run("bootstrap then installer/sync, HOME with a trailing slash", func(t *testing.T) {
		s := newReleaseShell(t)
		s.git(t, "tag", "v0.2.0")
		s.publish(t, "v0.2.0", "")
		s.env = append(withoutKeys(s.env, "MISE_DATA_DIR", "XDG_DATA_HOME", "HOME"), "HOME="+s.home+"/")
		result, log := s.run(t, "bootstrap", "--binary-source", "release", "--yes")
		want := filepath.Join(s.home, ".local/share/mise/installs/github-whirmill-loomatic/0.2.0")
		if result.code != 0 || !strings.Contains(log, "release-sync install") ||
			!strings.HasSuffix(readReleaseFile(t, filepath.Join(s.home, ".local/state/loomatic/release-install")),
				" "+want+"\n") {
			t.Fatalf("%d %q\n%s", result.code, log, result.stderr)
		}
	})
}
