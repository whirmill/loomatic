package auditcodex

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// The sanitized census fixtures (tools/helpers/tests/test_audit_codex_processes.py's test_sanitized_census_fixtures).
func TestSanitizedCensusFixtures(t *testing.T) {
	cases := map[string]string{
		"node /cache/@playwright/cli/node_modules/playwright-core/lib/entry/cliDaemon.js task-a": "playwright-cli-daemon",
		"node /cache/playwright-core/lib/entry/dashboardApp.js":                                  "playwright-cli-dashboard",
		"/Applications/Firefox.app/Contents/MacOS/firefox":                                       "",
		// shell command text is never mistaken for a browser process
		"zsh -lc playwright-cli --json list": "",
	}
	for args, want := range cases {
		if got := Classify(args); got != want {
			t.Errorf("Classify(%q) = %q, want %q", args, got, want)
		}
	}
}

// The census groups the kept processes per family in the order first seen and prints no argument text; recorded
// from the Python's main() on the same ps output.
func TestCensusPrintsGroupsAndRowsWithoutArgv(t *testing.T) {
	ps := "  101     1  2048   01:02:03 S    node /x/cliDaemon.js --secret-token=abc\n" +
		"  102   101   512      00:05 R    /bin/zsh -lc playwright-cli list\n" +
		"  103     1  1024 1-02:03:04 Ss   node /x/chrome-devtools-mcp/index.js\n" +
		"  104     1   100      00:01 S    node /y/cliDaemon.js\n" +
		"malformed\n"
	var stdout, stderr bytes.Buffer
	code := Main(nil, Deps{PS: func() (string, error) { return ps, nil }, Stdout: &stdout, Stderr: &stderr})
	want := `{
  "note": "Heuristic census; RSS may double-count shared pages. Age, PPID=1 and sleep do not establish abandonment or safe cleanup. No argv or environment is emitted.",
  "groups": {
    "playwright-cli-daemon": {
      "count": 2,
      "rss_kib": 2148
    },
    "chrome-devtools": {
      "count": 1,
      "rss_kib": 1024
    }
  },
  "processes": [
    {
      "pid": 101,
      "ppid": 1,
      "rss_kib": 2048,
      "elapsed": "01:02:03",
      "state": "S",
      "family": "playwright-cli-daemon"
    },
    {
      "pid": 103,
      "ppid": 1,
      "rss_kib": 1024,
      "elapsed": "1-02:03:04",
      "state": "Ss",
      "family": "chrome-devtools"
    },
    {
      "pid": 104,
      "ppid": 1,
      "rss_kib": 100,
      "elapsed": "00:01",
      "state": "S",
      "family": "playwright-cli-daemon"
    }
  ]
}
`
	if code != 0 || stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("exit %d\nstdout %s\nstderr %s", code, stdout.String(), stderr.String())
	}
	if bytes.Contains(stdout.Bytes(), []byte("secret-token")) {
		t.Error("the census printed a process's argument text")
	}
	stdout.Reset()
	code = Main(nil, Deps{PS: func() (string, error) { return "", nil }, Stdout: &stdout, Stderr: &stderr})
	if want := "{\n  \"note\": \"" + Note + "\",\n  \"groups\": {},\n  \"processes\": []\n}\n"; code != 0 || stdout.String() != want {
		t.Errorf("empty census: exit %d, %q", code, stdout.String())
	}
}

// ps failing or printing a malformed number fails the census (exit 1), as the Python's crash did.
func TestPSFailureExitsOne(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Main(nil, Deps{PS: func() (string, error) { return "", errors.New("exit status 1") }, Stdout: &stdout,
		Stderr: &stderr}); code != 1 || stdout.Len() != 0 {
		t.Errorf("ps failure: exit %d, stdout %q", code, stdout.String())
	}
	stderr.Reset()
	if code := Main(nil, Deps{PS: func() (string, error) { return "x 1 2 3 S node cliDaemon.js\n", nil },
		Stdout: &stdout, Stderr: &stderr}); code != 1 || stderr.String() != "audit-codex-processes: unexpected ValueError: invalid literal for int() with base 10: 'x'\n" {
		t.Errorf("malformed pid: exit %d, stderr %q", code, stderr.String())
	}
}
