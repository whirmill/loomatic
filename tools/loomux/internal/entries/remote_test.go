package entries

// test_mux_remote_no_zsh.py (#2), the services' and ssh_argv's cases: a remote service operation fails clearly when
// zsh is missing on a saved machine, with no shell fallback (fake ssh, herdr and rex; the tool is this test binary in
// its child mode). Its three `lane start --machine` cases are the lane engine's.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const childMarker = "LOOMUX_ENTRIES_TEST_CHILD"

func TestMain(m *testing.M) {
	if backend := os.Getenv(childMarker); backend != "" {
		os.Exit(Service(backend).Main(os.Args[1:]))
	}
	os.Exit(gokit.Main(m))
}

const noZshFix = "install zsh there; on umbrelOS after every OS update: sudo apt-get install -y zsh"

const fakeSSH = `#!/bin/sh
for last; do :; done
if [ -n "$FAKE_SSH_DOWN" ]; then
  echo "ssh: connect to host umbrel port 22: Connection refused" >&2
  exit 255
fi
PATH="$FAKE_REMOTE_PATH" exec sh -c "$last"
`

const fakeHerdr = `#!/bin/sh
case "$*" in
  "machine list --json")
    printf '[{"id":"m1","label":"umbrel","target":"me@umbrel","enabled":true,"session":"default"}]\n' ;;
  *) echo '{"error":{"code":"unexpected"}}' >&2; exit 1 ;;
esac
`

const fakeRex = `#!/bin/sh
case "$*" in
  *"hosts --json"*)
    printf '{"home":{"label":""},"hosts":[{"host":{"label":"umbrel","endpoints":["ssh://me@umbrel"]}}]}\n' ;;
  *) echo "unexpected rex call: $*" >&2; exit 4 ;;
esac
`

func executable(t *testing.T, path, body string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

type remote struct {
	t                                      *testing.T
	base, bin, noZsh, withZsh, cli, marker string
	home, state                            string
}

func newRemote(t *testing.T) *remote {
	base := gokit.Home(t)
	r := &remote{t: t, base: base, bin: filepath.Join(base, "bin"), noZsh: filepath.Join(base, "no-zsh-system"),
		withZsh: filepath.Join(base, "with-zsh-bin"), cli: filepath.Join(base, "remote-cli-bin"),
		marker: filepath.Join(base, "remote-command-ran"), home: filepath.Join(base, "home"),
		state: filepath.Join(base, "state")}
	executable(t, filepath.Join(r.bin, "ssh"), fakeSSH)
	executable(t, filepath.Join(r.bin, "herdr"), fakeHerdr)
	executable(t, filepath.Join(r.bin, "rex"), fakeRex)
	// The system directories without zsh: every other command linked into one directory.
	os.MkdirAll(r.noZsh, 0o755)
	for _, dir := range gokit.SystemDirs {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			link := filepath.Join(r.noZsh, entry.Name())
			if _, err := os.Lstat(link); entry.Name() != "zsh" && err != nil {
				os.Symlink(filepath.Join(dir, entry.Name()), link)
			}
		}
	}
	executable(t, filepath.Join(r.withZsh, "zsh"), "#!/bin/sh\n[ \"$1\" = \"-lc\" ] && exec sh -c \"$2\"\nexit 2\n")
	for _, tool := range []string{"lane", "loomux-service", "mux-service", "herdr-service"} {
		executable(t, filepath.Join(r.cli, tool), "#!/bin/sh\necho \""+tool+" $*\" >> "+shared.Quote(r.marker)+
			"\nprintf '{\"ok\":true}\\n'\n")
	}
	os.MkdirAll(r.home, 0o755)
	return r
}

func (r *remote) run(backend string, zsh, cli, down bool) (int, string) {
	r.t.Helper()
	var remotePath []string
	if zsh {
		remotePath = append(remotePath, r.withZsh)
	}
	if cli {
		remotePath = append(remotePath, r.cli)
	}
	remotePath = append(remotePath, r.noZsh)
	extra := []string{"PATH=" + r.bin + ":" + r.noZsh, "HOME=" + r.home, "XDG_STATE_HOME=" + r.state,
		"XDG_CONFIG_HOME=" + filepath.Join(r.base, "config"), "LOOMUX_BACKEND=" + backend, "LOOMUX_NOTICE_TTY=none",
		"FAKE_REMOTE_PATH=" + strings.Join(remotePath, ":"), "LANE_REX=" + filepath.Join(r.bin, "rex"),
		"LOOMUX_SERVICE_REX=" + filepath.Join(r.bin, "rex"), childMarker + "=" + backend}
	if down {
		extra = append(extra, "FAKE_SSH_DOWN=1")
	}
	self, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	command := exec.Command(self, "list", "--machine", "umbrel")
	command.Env = gokit.Env(r.t, extra...)
	out, err := command.CombinedOutput()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		r.t.Fatal(err)
	}
	return code, string(out)
}

// test_remote_services_missing_zsh_fail_clearly_without_fallback (loomux-service on Rex, herdr-service on Herdr)
func TestRemoteServicesMissingZshFailClearlyWithoutFallback(t *testing.T) {
	r := newRemote(t)
	for _, backend := range []string{"rex", "herdr"} {
		os.Remove(r.marker)
		code, text := r.run(backend, false, true, false)
		if code == 0 || exists(r.marker) || !strings.Contains(text, "umbrel") ||
			!strings.Contains(text, "zsh is not installed") || !strings.Contains(text, noZshFix) {
			t.Fatalf("%s, zsh missing: %d %q (ran: %v)", backend, code, text, exists(r.marker))
		}
		os.Remove(r.marker)
		if code, text := r.run(backend, true, true, false); code != 0 || !exists(r.marker) {
			t.Fatalf("%s, zsh present: %d %q", backend, code, text)
		}
		if code, text := r.run(backend, false, true, true); code != 255 || strings.Contains(text, "zsh is not installed") {
			t.Fatalf("%s, ssh down: %d %q", backend, code, text)
		}
		if code, text := r.run(backend, true, false, false); code == 0 || strings.Contains(text, "zsh is not installed") {
			t.Fatalf("%s, zsh present, CLI missing: %d %q", backend, code, text)
		}
	}
}

// test_ssh_argv_login_false_still_runs_without_zsh
func TestSSHArgvLoginFalseStillRunsWithoutZsh(t *testing.T) {
	r := newRemote(t)
	direct := filepath.Join(r.base, "direct-tool")
	executable(t, direct, "#!/bin/sh\necho direct-ok\n")
	argv := shared.SSHArgv("me@umbrel", []string{direct}, false, false)
	command := exec.Command(filepath.Join(r.bin, argv[0]), argv[1:]...)
	command.Env = gokit.Env(t, "PATH="+r.bin+":"+r.noZsh, "FAKE_REMOTE_PATH="+r.noZsh)
	out, err := command.Output()
	if err != nil || strings.TrimSpace(string(out)) != "direct-ok" {
		t.Fatalf("%v %q", err, out)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// #334: the Herdr entry's --machine call names the backend (RemoteBackend: LOOMUX_BACKEND=herdr), which the next
// release's loomux-service needs there, and for this compatibility release still runs herdr-service, the one command
// a machine on the previous release has. The Rex entry's runs loomux-service itself (#310's compatibility release,
// v0.2.0, installs it); neither sends a former MUX_* name.
func TestRemoteCallsSendTheirCommandAndTheLoomuxNamesOnly(t *testing.T) {
	if !Service("herdr").Entry.RemoteBackend {
		t.Error("the Herdr service entry does not send its backend to a machine")
	}
	r := newRemote(t)
	for _, tool := range []string{"lane", "loomux-service", "mux-service", "herdr-service"} {
		executable(t, filepath.Join(r.cli, tool), "#!/bin/sh\necho \""+tool+" $* backend=${LOOMUX_BACKEND:-} "+
			"machine=${LOOMUX_SERVICE_MACHINE:-} former=${MUX_BACKEND:-}${MUX_SERVICE_MACHINE:-}\" >> "+
			shared.Quote(r.marker)+"\nprintf '{\"ok\":true}\\n'\n")
	}
	for backend, ran := range map[string]string{"herdr": "herdr-service list backend=herdr", "rex": "loomux-service list"} {
		os.Remove(r.marker)
		if code, text := r.run(backend, true, true, false); code != 0 {
			t.Fatalf("%s list --machine: %d %q", backend, code, text)
		}
		data, _ := os.ReadFile(r.marker)
		if got := string(data); !strings.HasPrefix(got, ran+" ") || !strings.HasSuffix(got, " former=\n") {
			t.Fatalf("%s: the machine ran %q", backend, got)
		}
	}
}
