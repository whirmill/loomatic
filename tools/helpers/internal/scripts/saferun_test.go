package scripts

// tools/helpers/tests/test_safe_run.py, one to one: safe-run's private TMPDIR and masked secret stores, through
// --dry-run (no sandbox runs), and the live runs where the sandbox backend exists.

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// probeVariable makes this test binary a network probe (the Python's python -c probe): it connects to 127.0.0.1:<port>
// and prints net-ok or no-network.
const probeVariable = "SAFE_RUN_TEST_PROBE_PORT"

func init() {
	if port := os.Getenv(probeVariable); port != "" {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 2*time.Second)
		if err != nil {
			fmt.Println("no-network")
		} else {
			conn.Close()
			fmt.Println("net-ok")
		}
		os.Exit(0)
	}
}

// secretStores are the stores safe-run masks: (path under HOME, created as a directory).
var secretStores = []struct {
	name  string
	isDir bool
}{
	{".ssh", true}, {".gnupg", true}, {"Library/Keychains", true}, {".aws", true}, {".netrc", false},
	{".config/gh", true}, {".config/glab-cli", true}, {".config/zsh/secrets.zsh", false}, {".kube", true},
	{".azure", true}, {".docker/config.json", false}, {".pi/agent/auth.json", false}, {".codex/auth.json", false},
	{".claude/.credentials.json", false}, {".claude.json", false},
}

type sandbox struct {
	t                    *testing.T
	root, home, bin, tmp string
	script               string
}

func newSandbox(t *testing.T) *sandbox {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &sandbox{t: t, root: root, home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin"),
		tmp: filepath.Join(root, "tmp"), script: filepath.Join(bin, "safe-run")} // bin: the unit's
	for _, store := range secretStores {
		target := filepath.Join(s.home, store.name)
		if store.isDir {
			os.MkdirAll(target, 0o700)
		} else {
			os.MkdirAll(filepath.Dir(target), 0o700)
			os.WriteFile(target, nil, 0o600)
		}
	}
	os.MkdirAll(s.tmp, 0o700)
	os.MkdirAll(s.bin, 0o755)
	return s
}

func (s *sandbox) bash(env []string, args ...string) (int, string, string) {
	s.t.Helper()
	command := exec.Command("bash", append([]string{s.script}, args...)...)
	command.Env, command.Dir = env, s.root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), stdout.String(), stderr.String()
	} else if err != nil {
		s.t.Fatal(err)
	}
	return 0, stdout.String(), stderr.String()
}

// dryRun is safe-run --dry-run's command words; system names the backend through a fake uname.
func (s *sandbox) dryRun(system string, options ...string) []string {
	s.t.Helper()
	path := os.Getenv("PATH")
	if system != "" { // a fake uname picks the backend; --dry-run never starts it
		os.WriteFile(filepath.Join(s.bin, "uname"), []byte("#!/bin/sh\necho "+system+"\n"), 0o755)
		path = s.bin + ":" + path
	}
	env := []string{"PATH=" + path, "HOME=" + s.home, "TMPDIR=" + s.tmp + "/"}
	code, stdout, stderr := s.bash(env, append(append([]string{"--dry-run"}, options...), "--", "true")...)
	if code != 0 {
		s.t.Fatalf("safe-run --dry-run: exit %d: %s", code, stderr)
	}
	if left, _ := os.ReadDir(s.tmp); len(left) != 0 {
		s.t.Errorf("the private directory is not removed after the run: %v", left)
	}
	return ShlexSplit(stdout)
}

func (s *sandbox) privateDir(argv []string) string {
	s.t.Helper()
	var values []string
	for _, word := range argv {
		if value, ok := strings.CutPrefix(word, "TMPDIR="); ok {
			values = append(values, value)
		}
	}
	if len(values) != 1 || !regexp.MustCompile(`^`+regexp.QuoteMeta(s.tmp)+`/saferun\.[A-Za-z0-9]{6}$`).MatchString(values[0]) {
		s.t.Fatalf("TMPDIR values %q in %q", values, argv)
	}
	return values[0]
}

func setUpSafeRun(t *testing.T) *sandbox { return newSandbox(t) }

func TestSeatbeltProfileSetsTmpdirAndMasksTheStores(t *testing.T) {
	s := setUpSafeRun(t)
	argv := s.dryRun("Darwin", "--temp-home")
	if argv[0] != "sandbox-exec" || argv[1] != "-p" {
		t.Fatalf("argv %q", argv)
	}
	profile, command := argv[2], argv[3:]
	private := s.privateDir(argv)
	if strings.Join(command, "\x00") != strings.Join([]string{"env", "TMPDIR=" + private, "HOME=" + private + "/home", "true"}, "\x00") {
		t.Errorf("command %q", command)
	}
	for _, want := range []string{`(subpath "` + private + `")`, `(subpath "/private/tmp")(subpath "/tmp")`} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile lacks %s", want)
		}
	}
	for _, store := range secretStores {
		target := filepath.Join(s.home, store.name)
		if want := `(deny file-read* (subpath "` + target + `"))(deny file-write* (subpath "` + target + `"))`; !strings.Contains(profile, want) {
			t.Errorf("profile lacks %s", want)
		}
	}
	trusted := s.dryRun("Darwin", "--trust-home")
	if strings.Contains(trusted[2], "deny file-read*") || strings.Join(trusted[3:], " ") != "env TMPDIR="+s.privateDir(trusted)+" true" {
		t.Errorf("--trust-home: %q", trusted)
	}
}

func TestBwrapArgumentsSetTmpdirAndMaskTheStores(t *testing.T) {
	s := setUpSafeRun(t)
	argv := s.dryRun("Linux")
	if argv[0] != "bwrap" {
		t.Fatalf("argv %q", argv)
	}
	private := s.privateDir(argv)
	if tail := argv[len(argv)-3:]; strings.Join(tail, " ") != "env TMPDIR="+private+" true" {
		t.Errorf("tail %q", tail)
	}
	joined := ShlexJoin(argv)
	if want := ShlexJoin([]string{"--tmpfs", "/tmp", "--bind", private, private}); !strings.Contains(joined, want) {
		t.Errorf("lacks %s", want)
	}
	for _, store := range secretStores {
		target := filepath.Join(s.home, store.name)
		mask := []string{"--ro-bind", "/dev/null", target}
		if store.isDir {
			mask = []string{"--tmpfs", target}
		}
		if !strings.Contains(joined, ShlexJoin(mask)) {
			t.Errorf("lacks %s", ShlexJoin(mask))
		}
	}
	if strings.Contains(ShlexJoin(s.dryRun("Linux", "--trust-home")), s.home) {
		t.Error("--trust-home still masks under HOME")
	}
}

func TestHelpNamesWhatIsWritableAndMasked(t *testing.T) {
	s := setUpSafeRun(t)
	code, text, stderr := s.bash(os.Environ(), "--help")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, phrase := range []string{"TMPDIR", "SHARED system /tmp", "private, empty tmpfs", "--trust-home", "not a confidentiality"} {
		if !strings.Contains(text, phrase) {
			t.Errorf("help lacks %q", phrase)
		}
	}
	words := strings.Fields(strings.ReplaceAll(text, "#", " "))
	for _, store := range secretStores {
		if !contains(words, store.name) {
			t.Errorf("help does not name %s", store.name)
		}
	}
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func requireSeatbelt(t *testing.T) {
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		t.Skip("macOS Seatbelt only")
	}
}

func TestSeatbeltRunWritesTmpdirAndCannotReadAMaskedFile(t *testing.T) {
	requireSeatbelt(t)
	s := setUpSafeRun(t)
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + s.home, "TMPDIR=" + s.tmp}
	_, stdout, stderr := s.bash(env, "--", "sh", "-c", `touch "$TMPDIR/x" && echo tmp-ok; cat "$HOME/.claude.json" 2>/dev/null || echo masked`)
	if strings.Contains(stderr, "sandbox_apply") {
		t.Skip("already inside a sandbox that forbids nesting")
	}
	if got := strings.Fields(stdout); strings.Join(got, " ") != "tmp-ok masked" {
		t.Errorf("got %q: %s", got, stderr)
	}
}

// D9 smoke test: a real safe-run (Seatbelt, or bubblewrap on Linux) cannot read a secret store under HOME nor connect
// to a listener on this machine's loopback, which the same command reaches outside it and with --network. Hermetic:
// a fixture secret and a local listener, nothing leaves the machine.
func TestASafeRunMasksTheSecretsAndHasNoNetwork(t *testing.T) {
	s := setUpSafeRun(t)
	// The probe is a copy of this test binary inside the run's directory: bubblewrap puts an empty tmpfs over /tmp,
	// where go test builds it on Linux, and binds the working directory (s.root) back over that tmpfs. The copy is
	// checked through the Linux arguments on every system. Only Linux puts the test binary itself under /tmp (macOS
	// builds it under $TMPDIR, /var/folders): so that the check is known to catch a probe under /tmp on macOS too,
	// it must also see a path there as hidden (the PR #315 re-review).
	probe := copyProbe(t, filepath.Join(s.bin, "probe"))
	mounts := s.dryRun("Linux")
	if !bwrapShows(mounts, probe) {
		t.Fatalf("the probe %s is hidden inside bubblewrap: %q", probe, mounts)
	}
	if hidden := "/tmp/go-build0/b001/scripts.test"; bwrapShows(mounts, hidden) {
		t.Fatalf("the check misses bubblewrap's tmpfs over /tmp: %s shows in %q", hidden, mounts)
	}
	backend := "bwrap"
	if runtime.GOOS == "darwin" {
		backend = "sandbox-exec"
	}
	if _, err := exec.LookPath(backend); err != nil {
		t.Skip("no sandbox backend here (sandbox-exec on macOS, bwrap on Linux)")
	}
	os.WriteFile(filepath.Join(s.home, ".config/zsh/secrets.zsh"), []byte("export FIXTURE_TOKEN=fixture-secret-value\n"), 0o600)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	script := `cat "$HOME/.config/zsh/secrets.zsh" 2>/dev/null || echo masked; ` + ShlexJoin([]string{probe})
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + s.home, "TMPDIR=" + s.tmp, fmt.Sprintf("%s=%d", probeVariable, port)}
	runIt := func(options ...string) []string {
		_, stdout, stderr := s.bash(env, append(options, "--", "sh", "-c", script)...)
		if strings.Contains(stderr, "sandbox_apply") || strings.Contains(stderr, "bwrap:") {
			t.Skipf("the sandbox cannot start here: %.200s", strings.TrimSpace(stderr))
		}
		return strings.Fields(stdout)
	}
	outside := exec.Command("sh", "-c", script)
	outside.Env = env
	output, _ := outside.Output()
	if got := strings.Fields(string(output)); strings.Join(got, " ") != "export FIXTURE_TOKEN=fixture-secret-value net-ok" {
		t.Fatalf("outside: %q", got)
	}
	if got := runIt(); strings.Join(got, " ") != "masked no-network" {
		t.Errorf("inside: %q", got)
	}
	if got := runIt("--network"); strings.Join(got, " ") != "masked net-ok" {
		t.Errorf("--network: %q", got)
	}
}

// copyProbe copies this test binary to target (executable) and returns target.
func copyProbe(t *testing.T, target string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return target
}

// bwrapShows reports whether path is visible inside the mounts of a bwrap command line: the last mount over it (or
// over a directory above it) is a bind, not a tmpfs. Bubblewrap mounts in argument order, a later one over an earlier.
func bwrapShows(argv []string, path string) bool {
	visible := false
	under := func(dest string) bool { return dest == "/" || path == dest || strings.HasPrefix(path, dest+"/") }
	for index := 1; index < len(argv); index++ {
		switch argv[index] {
		case "--bind", "--ro-bind", "--dev-bind":
			if index += 2; under(argv[index]) {
				visible = argv[index-1] == argv[index] // a source bound at its own path
			}
		case "--tmpfs", "--dev", "--proc":
			if index++; under(argv[index]) {
				visible = false
			}
		case "--die-with-parent", "--new-session", "--unshare-net":
		default:
			return visible // the command
		}
	}
	return visible
}

func denies(profile, path string) bool {
	escaped := regexp.QuoteMeta(path)
	return regexp.MustCompile(`\(deny file-read\* \((?:subpath|literal) "`+escaped+`"\)\)`).MatchString(profile) &&
		regexp.MustCompile(`\(deny file-write\* \((?:subpath|literal) "`+escaped+`"\)\)`).MatchString(profile)
}

// carbon-b F9: Seatbelt evaluates denies against kernel-resolved real paths, so symlinked secret dirs and files under
// $HOME must have their resolved targets denied in the Seatbelt profile.
func TestSeatbeltMasksSymlinkedSecretDirsAndFiles(t *testing.T) {
	s := setUpSafeRun(t)
	realSSH, realNetrc := s.symlinkedStores("vault", "SECRET")
	argv := s.dryRun("Darwin")
	if argv[0] != "sandbox-exec" || argv[1] != "-p" {
		t.Fatalf("argv %q", argv)
	}
	for label, resolved := range map[string]string{"symlinked .ssh dir": realSSH, "symlinked .netrc file": realNetrc} {
		if !denies(argv[2], resolved) {
			t.Errorf("%s: %s not denied", label, resolved)
		}
	}
}

// symlinkedStores replaces ~/.ssh and ~/.netrc with links to a vault under the test root.
func (s *sandbox) symlinkedStores(vault, secret string) (string, string) {
	realSSH := filepath.Join(s.root, vault, "real-ssh")
	os.MkdirAll(realSSH, 0o700)
	os.WriteFile(filepath.Join(realSSH, "id_ed25519"), []byte(secret+"-SSH-KEY\n"), 0o600)
	realNetrc := filepath.Join(s.root, vault, "real-netrc")
	os.WriteFile(realNetrc, []byte(secret+"-NETRC\n"), 0o600)
	os.RemoveAll(filepath.Join(s.home, ".ssh"))
	os.Symlink(realSSH, filepath.Join(s.home, ".ssh"))
	os.Remove(filepath.Join(s.home, ".netrc"))
	os.Symlink(realNetrc, filepath.Join(s.home, ".netrc"))
	return realSSH, realNetrc
}

// carbon-b F9: safe-run masks the Antigravity, Vast, Colab and Hugging Face credential stores on Darwin (Seatbelt) and
// Linux (bwrap), at directory or credential-file granularity.
func TestMasksAntigravityVastColabAndHFStores(t *testing.T) {
	s := setUpSafeRun(t)
	extra := []string{".gemini/oauth_creds.json", ".gemini/google_accounts.json", ".config/vastai/vast_api_key",
		".config/colab-cli/token.json", ".cache/huggingface/token"}
	for _, name := range extra {
		target := filepath.Join(s.home, name)
		os.MkdirAll(filepath.Dir(target), 0o700)
		os.WriteFile(target, []byte("secret-fixture\n"), 0o600)
	}
	darwin := s.dryRun("Darwin")[2]
	linux := s.dryRun("Linux")
	tmpfs, devnull := map[string]bool{}, map[string]bool{}
	for index := range linux {
		if index+1 < len(linux) && linux[index] == "--tmpfs" {
			tmpfs[linux[index+1]] = true
		}
		if index+2 < len(linux) && linux[index] == "--ro-bind" && linux[index+1] == "/dev/null" {
			devnull[linux[index+2]] = true
		}
	}
	for _, name := range extra {
		target := filepath.Join(s.home, name)
		var ancestors []string // the secret and each parent under HOME
		for current := target; current != s.home; current = filepath.Dir(current) {
			ancestors = append(ancestors, current)
		}
		masked := false
		for _, path := range ancestors {
			masked = masked || denies(darwin, path)
		}
		if !masked {
			t.Errorf("Darwin: the Seatbelt profile does not mask %s", name)
		}
		masked = devnull[target]
		for _, path := range ancestors[1:] {
			masked = masked || tmpfs[path]
		}
		if !masked {
			t.Errorf("Linux: the bwrap arguments do not mask %s", name)
		}
	}
}

// carbon-b F9 (live macOS Seatbelt): symlinked ~/.ssh and ~/.netrc are unreadable inside safe-run.
func TestSeatbeltRunCannotReadSymlinkedSecretStores(t *testing.T) {
	requireSeatbelt(t)
	s := setUpSafeRun(t)
	realSSH, realNetrc := s.symlinkedStores("live-vault", "SECRET")
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + s.home, "TMPDIR=" + s.tmp}
	script := `cat "$HOME/.ssh/id_ed25519" 2>/dev/null || echo ssh-link-masked; ` +
		`cat "$HOME/.netrc" 2>/dev/null || echo netrc-link-masked; ` +
		"cat " + ShlexJoin([]string{filepath.Join(realSSH, "id_ed25519")}) + " 2>/dev/null || echo ssh-target-masked; " +
		"cat " + ShlexJoin([]string{realNetrc}) + " 2>/dev/null || echo netrc-target-masked"
	_, stdout, stderr := s.bash(env, "--", "sh", "-c", script)
	if strings.Contains(stderr, "sandbox_apply") {
		t.Skip("already inside a sandbox that forbids nesting")
	}
	if got := strings.Join(strings.Fields(stdout), " "); got != "ssh-link-masked netrc-link-masked ssh-target-masked netrc-target-masked" {
		t.Errorf("got %q: %s", got, stderr)
	}
}
