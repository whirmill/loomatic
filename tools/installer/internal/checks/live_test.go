package checks

// test_check_live_auth.py: the live-auth adapters use only safe, local operations and redact account data. The
// probes run as the Go binary does them (ClaudeAuth, PiCredentials) with a fake claude and pi on PATH.

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func executableFile(t *testing.T, path, source string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0o755); err != nil {
		t.Fatal(err)
	}
}

func runProbe(probe func([]string, Deps) int, environ []string) (int, string) {
	var stdout, stderr bytes.Buffer
	code := probe(nil, Deps{Stdout: &stdout, Stderr: &stderr, Environ: environ})
	return code, stdout.String() + stderr.String()
}

func TestClaudeLiveAuthAdapterUsesOnlyAuthStatusJSON(t *testing.T) {
	for _, item := range []struct {
		status         string
		exit, expected int
	}{
		{`{"loggedIn": true, "email": "fixture@example.test", "orgName": "fixture-org", "token": "fixture-token"}`, 0, 0},
		{`{"loggedIn": false, "email": "fixture@example.test", "orgId": "fixture-org-id"}`, 0, 1},
		{"not JSON: fixture-token", 0, 1},
		{`{"loggedIn": true, "email": "fixture@example.test"}`, 17, 1},
	} {
		t.Run(item.status, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			calls := filepath.Join(root, "calls")
			executableFile(t, filepath.Join(bin, "claude"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$CLAUDE_CALLS\"\n"+
				"if [ \"$*\" = \"auth status --json\" ]; then\n  printf '%s\\n' \"$CLAUDE_STATUS\"\n  exit \"$CLAUDE_EXIT\"\nfi\n"+
				"printf '%s\\n' 'unexpected Claude operation' >&2\nexit 91\n")
			environ := []string{"HOME=" + filepath.Join(root, "home"), "PATH=" + bin + ":" + gokit.SystemPath(),
				"CLAUDE_CALLS=" + calls, "CLAUDE_STATUS=" + item.status, "CLAUDE_EXIT=" + strconv.Itoa(item.exit)}
			code, output := runProbe(ClaudeAuth, environ)
			if code != item.expected {
				t.Fatalf("exit %d, want %d: %s", code, item.expected, output)
			}
			if data, _ := os.ReadFile(calls); string(data) != "auth status --json\n" {
				t.Fatalf("calls %q", data)
			}
			for _, secret := range []string{"fixture@example.test", "fixture-org", "fixture-org-id", "fixture-token"} {
				if strings.Contains(output, secret) {
					// secret is a fake fixture string the probe must not echo; naming it shows which one leaked.
					// nosemgrep: secret-value-printed-go
					t.Fatalf("%q leaked: %s", secret, output)
				}
			}
		})
	}
}

func piEnviron(t *testing.T, root, home string) []string {
	bin := filepath.Join(root, "bin")
	executableFile(t, filepath.Join(bin, "pi"), "#!/bin/sh\nprintf '%s\\n' 'Pi CLI must not run' >&2\nexit 91\n")
	return []string{"HOME=" + home, "PATH=" + bin + ":" + gokit.SystemPath()}
}

func TestPiLiveCredentialAdapterIsLocalAndDoesNotRunPi(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	executableFile(t, filepath.Join(home, ".pi/agent/auth.json"), `{"fixture-provider": {"token": "credential-secret"}}`)
	code, output := runProbe(PiCredentials, piEnviron(t, root, home))
	if code != 0 {
		t.Fatal(output)
	}
	for _, secret := range []string{"fixture-provider", "credential-secret"} {
		if strings.Contains(output, secret) {
			// secret is a fake fixture string the probe must not echo; naming it shows which one leaked.
			// nosemgrep: secret-value-printed-go
			t.Fatalf("%q leaked: %s", secret, output)
		}
	}
}

func TestPiLiveCredentialAdapterUsesPiCodingAgentDirWithoutPrintingIt(t *testing.T) {
	root := t.TempDir()
	agent := filepath.Join(root, "private-agent-dir")
	executableFile(t, filepath.Join(agent, "auth.json"), `{"private-provider": {"token": "private-token"}}`)
	environ := append(piEnviron(t, root, filepath.Join(root, "home")), "PI_CODING_AGENT_DIR="+agent)
	code, output := runProbe(PiCredentials, environ)
	if code != 0 {
		t.Fatal(output)
	}
	for _, secret := range []string{"private-agent-dir", "private-provider", "private-token"} {
		if strings.Contains(output, secret) {
			// secret is a fake fixture string the probe must not echo; naming it shows which one leaked.
			// nosemgrep: secret-value-printed-go
			t.Fatalf("%q leaked: %s", secret, output)
		}
	}
}

func TestPiLiveCredentialAdapterRedactsMissingEmptyAndCorruptAuth(t *testing.T) {
	for name, contents := range map[string]*string{"missing": nil, "empty": new(string),
		"corrupt": func() *string { text := "not JSON: private-token"; return &text }()} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			if contents != nil {
				executableFile(t, filepath.Join(home, ".pi/agent/auth.json"), *contents)
			}
			code, output := runProbe(PiCredentials, piEnviron(t, root, home))
			if code != 1 || strings.Contains(output, "private-token") {
				t.Fatalf("exit %d: %s", code, output)
			}
		})
	}
}
