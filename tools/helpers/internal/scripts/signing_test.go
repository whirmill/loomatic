package scripts

// tools/helpers/tests/test_agent_signing.py, one to one (its installer test aside, see the unit's PR B): harness
// commits sign with the harness key as the user; user shells sign with plain ssh-keygen unless the user opts into
// another signer (1Password's op-ssh-sign) in their own global Git config.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var harnesses = []string{"codex", "claude", "pi", "antigravity"}

// process is the CLI binary of a harness, when it differs from the key name.
var process = map[string]string{"antigravity": "agy"}

// fakeOp stands in for op-ssh-sign: it records the call and signs with the "user" key.
const fakeOp = `#!/bin/bash
echo op >> "$HOME/op.log"
args=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    -f) args+=(-f "$HOME/.ssh/user_key"); shift 2 ;;
    -U) shift ;;
    *) args+=("$1"); shift ;;
  esac
done
exec ssh-keygen "${args[@]}"
`

type signing struct {
	t                         *testing.T
	root, home, bin, repo, pi string
	fingerprints              map[string]string
	env                       []string
}

func must(t *testing.T, name string, args ...string) string {
	t.Helper()
	output, err := exec.Command(name, args...).Output()
	if err != nil {
		t.Fatalf("%s %q: %v", name, args, err)
	}
	return string(output)
}

func newSigning(t *testing.T) *signing {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen is absent")
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	s := &signing{t: t, root: root, home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin"),
		repo: filepath.Join(root, "repo"), fingerprints: map[string]string{}}
	ssh := filepath.Join(s.home, ".ssh")
	os.MkdirAll(ssh, 0o700)
	var signers []string
	for _, name := range append([]string{"user"}, harnesses...) {
		key := filepath.Join(ssh, "id_ed25519_"+name+"_github")
		if name == "user" {
			key = filepath.Join(ssh, "user_key")
		}
		must(t, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", name, "-f", key)
		public := strings.Fields(readFile(t, key+".pub"))
		signers = append(signers, "me@example.com "+public[0]+" "+public[1])
		s.fingerprints[name] = strings.Fields(must(t, "ssh-keygen", "-lf", key+".pub"))[1]
	}
	os.WriteFile(filepath.Join(s.home, "allowed_signers"), []byte(strings.Join(signers, "\n")+"\n"), 0o600)
	os.WriteFile(filepath.Join(root, "op-ssh-sign"), []byte(fakeOp), 0o755)
	userPublic := strings.TrimSpace(readFile(t, filepath.Join(ssh, "user_key.pub")))
	os.WriteFile(filepath.Join(s.home, ".gitconfig"), []byte("[user]\n  name = Me\n  email = me@example.com\n"+
		"  signingkey = "+userPublic+"\n[gpg]\n  format = ssh\n"+
		"[gpg \"ssh\"]\n  program = "+filepath.Join(bin, "agent-aware-ssh-sign")+"\n  allowedSignersFile = "+
		filepath.Join(s.home, "allowed_signers")+"\n[commit]\n  gpgsign = true\n"), 0o600)
	// Copies of bash give each launcher the process name the signer looks for.
	os.MkdirAll(s.bin, 0o755)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(bash)
	for _, name := range []string{"claude", "codex", "agy", "herdr", "tmux", "node"} {
		os.WriteFile(filepath.Join(s.bin, name), data, 0o755)
	}
	s.pi = filepath.Join(root, "lib/node_modules/pi-coding-agent/dist/cli.sh")
	os.MkdirAll(filepath.Dir(s.pi), 0o755)
	os.WriteFile(s.pi, []byte(`eval "$1"`+"\n"), 0o644)
	os.MkdirAll(s.repo, 0o755)
	s.env = []string{"HOME=" + s.home, "PATH=" + os.Getenv("PATH"), "OP_SSH_SIGN_PROGRAM=" + filepath.Join(root, "op-ssh-sign"),
		"GIT_CONFIG_NOSYSTEM=1"}
	s.git(nil, "init", "-q", s.repo)
	return s
}

func readFile(t *testing.T, path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func quote(text string) string { return "'" + strings.ReplaceAll(text, "'", `'"'"'`) + "'" }

func (s *signing) git(extra []string, args ...string) string {
	s.t.Helper()
	command := exec.Command("git", args...)
	command.Dir, command.Env = s.repo, append(append([]string{}, s.env...), extra...)
	if _, err := os.Stat(s.repo); err != nil {
		command.Dir = s.root
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		s.t.Fatalf("git %q: %v %s", args, err, stderr.String())
	}
	return stdout.String()
}

func (s *signing) launcher(name, inner string) string {
	// The trailing exit keeps bash from exec-ing the last command away.
	inner += "; exit $?"
	if name == "pi" {
		return filepath.Join(s.bin, "node") + " " + s.pi + " " + quote(inner)
	}
	binary := name
	if renamed, ok := process[name]; ok {
		binary = renamed
	}
	return filepath.Join(s.bin, binary) + " -c " + quote(inner)
}

// runTree runs command under a copy of bash named tmux: a barrier, so the harness running this test does not count.
func (s *signing) runTree(command string, extra ...string) (int, string) {
	s.t.Helper()
	run := exec.Command(filepath.Join(s.bin, "tmux"), "-c", command+"; exit $?")
	run.Dir, run.Env = s.repo, append(append([]string{}, s.env...), extra...)
	var stderr bytes.Buffer
	run.Stderr = &stderr
	err := run.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), stderr.String()
	} else if err != nil {
		s.t.Fatal(err)
	}
	return 0, stderr.String()
}

func (s *signing) last(format string) string {
	return strings.TrimSpace(s.git(nil, "log", "-1", "--format="+format, "HEAD"))
}

func (s *signing) opCalls() int {
	data, err := os.ReadFile(filepath.Join(s.home, "op.log"))
	if err != nil {
		return 0
	}
	return len(strings.Fields(string(data)))
}

func (s *signing) ok(command string, extra ...string) {
	s.t.Helper()
	if code, stderr := s.runTree(command, extra...); code != 0 {
		s.t.Fatalf("%s: exit %d: %s", command, code, stderr)
	}
}

func TestEachHarnessSignsWithItsOwnKeyAsTheUser(t *testing.T) {
	s := newSigning(t)
	for _, name := range harnesses {
		s.ok(s.launcher(name, "git commit -q --allow-empty -m "+name))
		if got, want := s.last("%G? %GF %cn <%ce>"), "G "+s.fingerprints[name]+" Me <me@example.com>"; got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if s.opCalls() != 0 {
		t.Errorf("op-ssh-sign ran %d times", s.opCalls())
	}
}

func TestUserShellUses1PasswordEvenWithLeakedMarkers(t *testing.T) {
	s := newSigning(t)
	s.ok("git commit -q --allow-empty -m user", "CODEX_THREAD_ID=leaked", "CLAUDECODE=1", "PI_CODING_AGENT=true")
	if got := s.last("%G? %GF"); got != "G "+s.fingerprints["user"] || s.opCalls() != 1 {
		t.Errorf("%q, op calls %d", got, s.opCalls())
	}
}

// without1Password is the environment of a user with no OP_SSH_SIGN_PROGRAM, signing with a private key file (no
// agent); settings go into ~/.gitconfig.local, included from ~/.gitconfig as the overlay's file is.
func (s *signing) without1Password(settings ...string) {
	var env []string
	for _, entry := range s.env {
		if !strings.HasPrefix(entry, "OP_SSH_SIGN_PROGRAM=") {
			env = append(env, entry)
		}
	}
	s.env = env
	config, _ := os.OpenFile(filepath.Join(s.home, ".gitconfig"), os.O_APPEND|os.O_WRONLY, 0o600)
	config.WriteString("[user]\n  signingkey = " + filepath.Join(s.home, ".ssh/user_key") + "\n[include]\n  path = ~/.gitconfig.local\n")
	config.Close()
	local := ""
	if len(settings) > 0 {
		local = "[agent-aware-ssh-sign]\n"
		for _, setting := range settings {
			local += "  " + setting + "\n"
		}
	}
	os.WriteFile(filepath.Join(s.home, ".gitconfig.local"), []byte(local), 0o600)
}

func (s *signing) fakeOpOnPath() {
	dir := filepath.Join(s.root, "op-bin")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "op-ssh-sign"), []byte(fakeOp), 0o755)
	for index, entry := range s.env {
		if path, ok := strings.CutPrefix(entry, "PATH="); ok {
			s.env[index] = "PATH=" + dir + ":" + path
		}
	}
}

func TestUserShellSignsWithSSHKeygenByDefault(t *testing.T) {
	s := newSigning(t)
	s.without1Password()
	s.ok("git commit -q --allow-empty -m user")
	if got := s.last("%G? %GF"); got != "G "+s.fingerprints["user"] || s.opCalls() != 0 {
		t.Errorf("%q, op calls %d", got, s.opCalls())
	}
}

func TestUserProgram1PasswordOptsIntoOpSSHSign(t *testing.T) {
	s := newSigning(t)
	s.without1Password("userProgram = 1password")
	s.fakeOpOnPath()
	s.ok("git commit -q --allow-empty -m user")
	if got := s.last("%G? %GF"); got != "G "+s.fingerprints["user"] || s.opCalls() != 1 {
		t.Errorf("%q, op calls %d", got, s.opCalls())
	}
}

func TestUserProgramNamesAnySigner(t *testing.T) {
	s := newSigning(t)
	s.without1Password("userProgram = " + filepath.Join(s.root, "op-ssh-sign"))
	s.ok("git commit -q --allow-empty -m user")
	if s.opCalls() != 1 {
		t.Errorf("op calls %d", s.opCalls())
	}
}

func TestRepositoryOrCommandLineConfigCannotChooseTheUserSigner(t *testing.T) {
	s := newSigning(t)
	s.without1Password()
	hijack := filepath.Join(s.root, "op-ssh-sign")
	s.git(nil, "config", "agent-aware-ssh-sign.userProgram", hijack)
	for _, command := range []string{"git commit -q --allow-empty -m repo",
		"git -c agent-aware-ssh-sign.userProgram=" + hijack + " commit -q --allow-empty -m cli"} {
		s.ok(command, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=agent-aware-ssh-sign.userProgram", "GIT_CONFIG_VALUE_0="+hijack)
		if got := s.last("%G? %GF"); got != "G "+s.fingerprints["user"] {
			t.Errorf("%s: %q", command, got)
		}
	}
	if s.opCalls() != 0 {
		t.Errorf("the hijacked signer ran %d times", s.opCalls())
	}
}

func TestUserProgram1PasswordWithout1PasswordFailsClosed(t *testing.T) {
	for _, path := range []string{"/Applications/1Password.app/Contents/MacOS/op-ssh-sign", "/opt/1Password/op-ssh-sign"} {
		if _, err := os.Stat(path); err == nil {
			t.Skip("1Password is installed here: the fallback would find the real op-ssh-sign")
		}
	}
	s := newSigning(t)
	s.without1Password("userProgram = 1password")
	if code, stderr := s.runTree("git commit -q --allow-empty -m user"); code == 0 || !strings.Contains(stderr, "op-ssh-sign is not installed") {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func TestMultiplexerStartedInsideAHarnessStopsTheWalk(t *testing.T) {
	s := newSigning(t)
	s.ok(s.launcher("claude", s.launcher("herdr", "git commit -q --allow-empty -m pane")))
	if got := s.last("%GF"); got != s.fingerprints["user"] {
		t.Errorf("%q", got)
	}
}

func TestNearestHarnessWins(t *testing.T) {
	s := newSigning(t)
	s.ok(s.launcher("codex", s.launcher("pi", "git commit -q --allow-empty -m nested")))
	if got := s.last("%GF"); got != s.fingerprints["pi"] {
		t.Errorf("%q", got)
	}
}

func TestHarnessTagIsSignedWithItsKey(t *testing.T) {
	s := newSigning(t)
	s.runTree("git commit -q --allow-empty -m base")
	s.ok(s.launcher("claude", "git tag -s -m release v1"))
	verify := exec.Command("git", "tag", "-v", "v1")
	verify.Dir, verify.Env = s.repo, s.env
	var stderr bytes.Buffer
	verify.Stderr = &stderr
	if err := verify.Run(); err != nil || !strings.Contains(stderr.String(), s.fingerprints["claude"]) {
		t.Errorf("git tag -v: %v %s", err, stderr.String())
	}
}

func TestHarnessRefusesAForeignIdentity(t *testing.T) {
	s := newSigning(t)
	for label, attempt := range map[string]struct {
		command string
		extra   []string
	}{
		"config override": {"git -c user.email=other@example.com commit -q --allow-empty -m x", nil},
		"committer env":   {"git commit -q --allow-empty -m x", []string{"GIT_COMMITTER_NAME=Other"}},
	} {
		if code, stderr := s.runTree(s.launcher("claude", attempt.command), attempt.extra...); code == 0 ||
			!strings.Contains(stderr, "refusing to sign as") {
			t.Errorf("%s: exit %d: %s", label, code, stderr)
		}
	}
	// The author may differ (for example a rebased contribution); the committer is the user.
	s.ok(s.launcher("claude", "git commit -q --allow-empty -m x --author 'Other <o@example.com>'"))
}

func TestMissingHarnessKeyFailsClosed(t *testing.T) {
	s := newSigning(t)
	os.Remove(filepath.Join(s.home, ".ssh/id_ed25519_pi_github"))
	if code, stderr := s.runTree(s.launcher("pi", "git commit -q --allow-empty -m x")); code == 0 ||
		!strings.Contains(stderr, "signing key not found") || s.opCalls() != 0 {
		t.Errorf("exit %d, op calls %d: %s", code, s.opCalls(), stderr)
	}
}
