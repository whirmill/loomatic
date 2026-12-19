package cli

import (
	"strconv"
	"testing"
)

// A REMAINDER positional (argparse.REMAINDER) after a required option and an int option: the first value and
// everything after it, options and "--" included, go to the remainder.
func buildRemainder() (*Parser, func() string) {
	var session string
	idle := 600000
	var args []string
	p := New("tool", "Run one session.")
	p.String(&session, "", "--session").Required()
	p.Int(&idle, "", "--idle-timeout-ms")
	p.Args(&args, "args", Remainder, "")
	return p, func() string {
		return session + "|" + strconv.Itoa(idle) + "|" + pyStr(append([]string{}, args...), true)
	}
}

func TestRemainderLikeArgparse(t *testing.T) { checkRecorded(t, remainderRecorded, buildRemainder) }

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations.
var remainderRecorded = []recorded{
	{[]string{"--session", "x", "open", "--headed"}, 0, "=x|600000|['open', '--headed']", ""},
	{[]string{"open", "--session", "x"}, 2, "", "usage: tool [-h] --session SESSION [--idle-timeout-ms IDLE_TIMEOUT_MS] ...\ntool: error: the following arguments are required: --session\n"},
	{[]string{"--session", "x", "--", "open"}, 0, "=x|600000|['--', 'open']", ""},
	{[]string{"--session", "x"}, 0, "=x|600000|[]", ""},
	{[]string{"--session", "x", "--headed", "open"}, 2, "", "usage: tool [-h] --session SESSION [--idle-timeout-ms IDLE_TIMEOUT_MS] ...\ntool: error: unrecognized arguments: --headed\n"},
	{[]string{"--session", "x", "open", "--session", "y"}, 0, "=x|600000|['open', '--session', 'y']", ""},
	{[]string{"--sess", "x", "open"}, 0, "=x|600000|['open']", ""},
	{[]string{"--session", "x", "open", "-h"}, 0, "=x|600000|['open', '-h']", ""},
	{[]string{"--session=x", "--", "--", "a"}, 0, "=x|600000|['--', '--', 'a']", ""},
	{[]string{"--idle-timeout-ms", "5", "--session", "s", "snapshot", "-s=o"}, 0, "=s|5|['snapshot', '-s=o']", ""},
	{[]string{"-h"}, 0, "usage: tool [-h] --session SESSION [--idle-timeout-ms IDLE_TIMEOUT_MS] ...\n\nRun one session.\n\npositional arguments:\n  args\n\noptions:\n  -h, --help            show this help message and exit\n  --session SESSION\n  --idle-timeout-ms IDLE_TIMEOUT_MS\n", ""},
}

// A raw description and epilog (argparse.RawDescriptionHelpFormatter): printed as they are, not wrapped, the blank
// lines they add collapsed to one.
func buildRaw() (*Parser, func() string) {
	const doc = "Hydrate it: copy, then install a very long description line that argparse would wrap at eighty columns."
	var source string
	var paths []string
	p := New("tool", doc)
	p.RawDescription = true
	p.Epilog = "  tool [--from BRANCH]\n\n1. Copy:   spaces  kept\n   indented.\n\n\nExit: 0 done.\n"
	from := p.String(&source, "copy from this branch's worktree (default: the primary worktree)", "--from").Metavar("BRANCH")
	p.Args(&paths, "PATH", Any, "files")
	return p, func() string { return pyStr(source, from.Given()) + "|" + pyStr(paths, true) }
}

func TestRawDescriptionLikeArgparse(t *testing.T) { checkRecorded(t, rawRecorded, buildRaw) }

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations.
var rawRecorded = []recorded{
	{[]string{"-h"}, 0, "usage: tool [-h] [--from BRANCH] [PATH ...]\n\nHydrate it: copy, then install a very long description line that argparse would wrap at eighty columns.\n\npositional arguments:\n  PATH           files\n\noptions:\n  -h, --help     show this help message and exit\n  --from BRANCH  copy from this branch's worktree (default: the primary\n                 worktree)\n\n  tool [--from BRANCH]\n\n1. Copy:   spaces  kept\n   indented.\n\nExit: 0 done.\n", ""},
	{[]string{"--from", "main", "a", "b"}, 0, "=main|['a', 'b']", ""},
	{[]string{"--bad"}, 2, "", "usage: tool [-h] [--from BRANCH] [PATH ...]\ntool: error: unrecognized arguments: --bad\n"},
}

// A positional of the wrong kind is a programming error: Arg's panic names every nargs Args takes, Remainder too.
func TestArgRefusesAListNargsNamingRemainder(t *testing.T) {
	defer func() {
		if got := recover(); got != "cli: Arg takes One or Optional; Args takes Any, Some or Remainder" {
			t.Errorf("panic %v", got)
		}
	}()
	var target string
	New("tool", "").Arg(&target, "args", Remainder, "")
}
