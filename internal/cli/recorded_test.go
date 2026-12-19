package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// recorded is one command line and what Python 3.14's argparse did with it: the exit code, stdout ("=" and a
// summary of the parsed values on success) and stderr.
type recorded struct {
	args           []string
	code           int
	stdout, stderr string
}

// checkRecorded parses each recorded command line with a new parser from build and compares the outcome.
func checkRecorded(t *testing.T, cases []recorded, build func() (*Parser, func() string)) {
	t.Helper()
	t.Setenv("COLUMNS", "80")
	for _, test := range cases {
		p, summary := build()
		var stdout, stderr bytes.Buffer
		p.Stdout, p.Stderr = &stdout, &stderr
		code, ok := p.Run(test.args)
		if ok {
			stdout.WriteString("=" + summary())
		}
		if code != test.code || stdout.String() != test.stdout || stderr.String() != test.stderr {
			t.Errorf("%q: code %d, want %d\nstdout %q\nwant   %q\nstderr %q\nwant   %q", test.args, code, test.code,
				stdout.String(), test.stdout, stderr.String(), test.stderr)
		}
	}
}

// pyStr is Python's str() of a parsed value: None for an option not given, True/False, a list as its repr.
func pyStr(value any, given bool) string {
	if !given {
		return "None"
	}
	switch v := value.(type) {
	case bool:
		if v {
			return "True"
		}
		return "False"
	case []string:
		items := make([]string, len(v))
		for index, item := range v {
			items[index] = "'" + item + "'"
		}
		return "[" + strings.Join(items, ", ") + "]"
	}
	return fmt.Sprint(value)
}

// pyJSON is json.dumps of a parsed value (null when not given).
func pyJSON(value any, given bool) string {
	if !given {
		return "null"
	}
	data, _ := json.Marshal(value)
	return strings.ReplaceAll(string(data), `","`, `", "`)
}
