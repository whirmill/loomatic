package shared

// test_mux_shared_foundations.py: the SSH runner and the control path.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// fakeSSH is a directory holding an ssh running body, and the PATH that finds it first.
func fakeSSH(t *testing.T, body string) string {
	directory := t.TempDir()
	os.WriteFile(filepath.Join(directory, "ssh"), []byte("#!/bin/sh\n"+body), 0o755)
	return gokit.SystemPath(directory)
}

func sshError(t *testing.T, err error, pattern string) {
	t.Helper()
	var failure *SSHError
	if !errors.As(err, &failure) || !strings.Contains(failure.Message, pattern) {
		t.Fatalf("%v, want an SSHError with %q", err, pattern)
	}
}

// test_ssh_run_returns_the_call_and_names_the_machine_when_it_cannot_run
func TestSSHRunReturnsTheCallAndNamesTheMachineWhenItCannotRun(t *testing.T) {
	t.Setenv("PATH", fakeSSH(t, "for last; do :; done\necho \"ran: $last\"\nexit 3\n"))
	done, err := SSHRun("me@box", []string{"true"}, SSHCall{Label: "box", Login: true, Capture: true})
	if err != nil || done.Code != 3 || !strings.Contains(done.Stdout, "ran: zsh -lc true") {
		t.Fatalf("%+v %v", done, err)
	}
	t.Setenv("PATH", fakeSSH(t, "exec sleep 30\n"))
	_, err = SSHRun("me@box", []string{"true"}, SSHCall{Label: "box", Login: true, Timeout: 0.5})
	sshError(t, err, "ssh to box did not finish within 0.5 s")
	t.Setenv("PATH", filepath.Join(t.TempDir(), "empty"))
	_, err = SSHRun("me@box", []string{"true"}, SSHCall{Login: true})
	sshError(t, err, "ssh to me@box failed")
}

const noZsh = "for last; do :; done\ncase \"$last\" in \"zsh -lc\"*) exit 127 ;; *) exit 1 ;; esac\n"

// test_ssh_run_names_a_machine_without_zsh
func TestSSHRunNamesAMachineWithoutZsh(t *testing.T) {
	t.Setenv("PATH", fakeSSH(t, noZsh))
	_, err := SSHRun("me@box", []string{"lane", "status"}, SSHCall{Label: "box", Login: true})
	sshError(t, err, "zsh is not installed on box")
	done, err := SSHRun("me@box", []string{"/bin/true"}, SSHCall{Label: "box"})
	if err != nil || done.Code != 1 {
		t.Fatalf("%+v %v", done, err)
	}
}

// test_ssh_run_probes_for_zsh_in_the_calls_environment
func TestSSHRunProbesForZshInTheCallsEnvironment(t *testing.T) {
	env := gokit.With(os.Environ(), "PATH="+fakeSSH(t, noZsh)) // only the call's environment finds this ssh
	t.Setenv("PATH", filepath.Join(t.TempDir(), "empty"))
	_, err := SSHRun("me@box", []string{"lane", "status"}, SSHCall{Label: "box", Login: true, Env: env})
	sshError(t, err, "zsh is not installed on box")
}

// test_ssh_run_bounds_its_zsh_probe_by_the_calls_timeout
func TestSSHRunBoundsItsZshProbeByTheCallsTimeout(t *testing.T) {
	t.Setenv("PATH", fakeSSH(t, "for last; do :; done\ncase \"$last\" in \"zsh -lc\"*) exit 127 ;; *) exec sleep 20 ;; esac\n"))
	began := time.Now()
	done, err := SSHRun("me@box", []string{"lane", "status"}, SSHCall{Label: "box", Login: true, Timeout: 1})
	if err != nil || done.Code != 127 {
		t.Fatalf("a probe that cannot finish is not taken as missing zsh: %+v %v", done, err)
	}
	if elapsed := time.Since(began); elapsed >= 10*time.Second {
		t.Fatalf("the zsh probe outlived the call's timeout: %s", elapsed)
	}
}

// test_the_control_path_fits_a_socket_address_for_a_long_home
func TestTheControlPathFitsASocketAddressForALongHome(t *testing.T) {
	shortRoot, err := os.MkdirTemp("/tmp", "mux-go-ssh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(shortRoot) })
	saved := SSHControlTmp
	SSHControlTmp = shortRoot
	t.Cleanup(func() { SSHControlTmp = saved })
	longHome := filepath.Join(t.TempDir(), strings.Repeat("h", 90), "home")
	controlPath := func(state string) string {
		t.Setenv("HOME", longHome)
		t.Setenv("XDG_STATE_HOME", state)
		var paths []string
		for _, word := range SSHArgv("me@box", []string{"lane", "status"}, true, false) {
			if strings.HasPrefix(word, "ControlPath=") {
				paths = append(paths, strings.TrimPrefix(word, "ControlPath="))
			}
		}
		if len(paths) != 1 {
			t.Fatal(paths)
		}
		return paths[0]
	}
	fallback := controlPath("")
	if fallback != fmt.Sprintf("%s/loomux-ssh-%d/%%C", shortRoot, os.Getuid()) {
		t.Fatal(fallback)
	}
	if len(strings.Replace(fallback, "%C", strings.Repeat("0", 40), 1))+len(".0123456789abcdef") >= 104 {
		t.Fatal("too long", fallback)
	}
	if _, err := os.Stat(filepath.Join(longHome, ".local/state/loomux-ssh")); err == nil {
		t.Fatal("made under the long home")
	}
	if got := controlPath(shortRoot + "/s"); got != shortRoot+"/s/loomux-ssh/%C" {
		t.Fatal(got)
	}
	os.Chmod(filepath.Join(shortRoot, fmt.Sprintf("loomux-ssh-%d", os.Getuid())), 0o755)
	if got := controlPath(""); got != "none" {
		t.Fatal("a shared /tmp fallback kept multiplexing:", got)
	}
	argv := SSHArgv("me@box", []string{"lane", "forwarded", "--interface", "1"}, true, true)
	if strings.Join(argv[9:13], " ") != "-o ControlMaster=no -o ControlPath=none" {
		t.Fatal(argv)
	}
}
