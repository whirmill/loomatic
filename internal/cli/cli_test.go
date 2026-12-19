package cli

import (
	"bytes"
	"os"
	"slices"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// The expected outputs are Python 3.14's argparse on the same declarations (recorded with COLUMNS=80).
const demoUsage = "usage: demo [-h] [--repo REPO] [--yes] [--count COUNT] [--mode {a,b}]\n" +
	"            [--remote REMOTE] [--tag TAG]\n" +
	"            name [rest ...]\n"

type demo struct {
	name, repo, mode, remote string
	rest, tags               []string
	yes                      bool
	count                    int
	parser                   *Parser
	stdout, stderr           bytes.Buffer
}

func newDemo() *demo {
	d := &demo{count: 1}
	p := New("demo", "A demo.")
	p.Stdout, p.Stderr = &d.stdout, &d.stderr
	p.Arg(&d.name, "name", One, "the name")
	p.Args(&d.rest, "rest", Any, "more")
	p.String(&d.repo, "the repository", "--repo", "-r")
	p.Flag(&d.yes, "really", "--yes")
	p.Int(&d.count, "how many", "--count")
	p.String(&d.mode, "the mode", "--mode").Choices("a", "b")
	p.String(&d.remote, "remote", "--remote")
	p.Append(&d.tags, "tags", "--tag")
	d.parser = p
	return d
}

func TestParseLikeArgparse(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	tests := []struct {
		args  []string
		check func(*demo) bool
	}{
		{[]string{"x", "--yes", "y", "--repo=z"}, func(d *demo) bool {
			return d.name == "x" && slices.Equal(d.rest, []string{"y"}) && d.repo == "z" && d.yes && d.count == 1
		}},
		{[]string{"x", "--rep", "v"}, func(d *demo) bool { return d.repo == "v" }},
		{[]string{"x", "--", "--yes"}, func(d *demo) bool { return slices.Equal(d.rest, []string{"--yes"}) && !d.yes }},
		{[]string{"x", "-rv"}, func(d *demo) bool { return d.repo == "v" }},
		{[]string{"x", "--count", "-3"}, func(d *demo) bool { return d.count == -3 }},
		{[]string{"--tag", "a", "x", "--tag=b"}, func(d *demo) bool { return slices.Equal(d.tags, []string{"a", "b"}) }},
		{[]string{"x", "--mode", "b"}, func(d *demo) bool { return d.mode == "b" }},
	}
	for _, test := range tests {
		d := newDemo()
		code, ok := d.parser.Run(test.args)
		if !ok || code != 0 || !test.check(d) || d.stderr.Len() > 0 {
			t.Errorf("%q: ok %v code %d, %+v, stderr %q", test.args, ok, code, d, d.stderr.String())
		}
	}
}

func TestUsageErrorsLikeArgparse(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	tests := []struct {
		args    []string
		message string
	}{
		{nil, "the following arguments are required: name"},
		{[]string{"x", "--count", "q"}, "argument --count: invalid int value: 'q'"},
		{[]string{"x", "--re", "v"}, "ambiguous option: --re could match --repo, --remote"},
		{[]string{"x", "--mode", "c"}, "argument --mode: invalid choice: 'c' (choose from 'a', 'b')"},
		{[]string{"x", "--repo"}, "argument --repo/-r: expected one argument"},
		{[]string{"x", "--repo", "-q"}, "argument --repo/-r: expected one argument"},
		{[]string{"x", "--nope"}, "unrecognized arguments: --nope"},
	}
	for _, test := range tests {
		d := newDemo()
		code, ok := d.parser.Run(test.args)
		want := demoUsage + "demo: error: " + test.message + "\n"
		if ok || code != ExitUsage || d.stderr.String() != want || d.stdout.Len() > 0 {
			t.Errorf("%q: ok %v code %d\nstderr %q\nwant   %q", test.args, ok, code, d.stderr.String(), want)
		}
	}
}

func TestHelpLikeArgparse(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	want := demoUsage + "\nA demo.\n\npositional arguments:\n  name             the name\n  rest             more\n\n" +
		"options:\n  -h, --help       show this help message and exit\n  --repo, -r REPO  the repository\n" +
		"  --yes            really\n  --count COUNT    how many\n  --mode {a,b}     the mode\n" +
		"  --remote REMOTE  remote\n  --tag TAG        tags\n"
	for _, args := range [][]string{{"-h"}, {"x", "--help"}, {"--he"}} {
		d := newDemo()
		code, ok := d.parser.Run(args)
		if ok || code != 0 || d.stdout.String() != want || d.stderr.Len() > 0 {
			t.Errorf("%q: ok %v code %d\nstdout %q\nwant   %q", args, ok, code, d.stdout.String(), want)
		}
	}
}

type tool struct {
	json, yes, q   bool
	lane           string
	parser         *Parser
	start, list    *Parser
	stdout, stderr bytes.Buffer
}

func newTool() *tool {
	x := &tool{}
	p := New("tool", "")
	p.Stdout, p.Stderr = &x.stdout, &x.stderr
	p.Flag(&x.json, "JSON output", "--json")
	x.start = p.Command("start", "start one")
	x.start.Arg(&x.lane, "lane", One, "")
	x.start.Flag(&x.yes, "", "-y", "--yes")
	x.start.Flag(&x.q, "", "-q")
	x.list = p.Command("list", "list them")
	x.parser = p
	return x
}

func TestSubcommandsLikeArgparse(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	const top = "usage: tool [-h] [--json] {start,list} ...\n"
	const start = "usage: tool start [-h] [-y] [-q] lane\n"
	errorsWanted := []struct {
		args []string
		want string
	}{
		{nil, top + "tool: error: the following arguments are required: command\n"},
		{[]string{"nope"}, top + "tool: error: argument command: invalid choice: 'nope' (choose from 'start', 'list')\n"},
		{[]string{"start"}, start + "tool start: error: the following arguments are required: lane\n"},
		{[]string{"start", "a", "--json"}, top + "tool: error: unrecognized arguments: --json\n"},
	}
	for _, test := range errorsWanted {
		x := newTool()
		code, ok := x.parser.Run(test.args)
		if ok || code != ExitUsage || x.stderr.String() != test.want {
			t.Errorf("%q: ok %v code %d\nstderr %q\nwant   %q", test.args, ok, code, x.stderr.String(), test.want)
		}
	}
	x := newTool()
	if code, ok := x.parser.Run([]string{"--json", "start", "a", "-yq"}); !ok || code != 0 {
		t.Fatalf("refused: %q", x.stderr.String())
	}
	if !x.json || x.parser.Chosen() != x.start || x.lane != "a" || !x.yes || !x.q {
		t.Fatalf("parsed %+v", x)
	}

	helps := []struct {
		args []string
		want string
	}{
		{[]string{"-h"}, top + "\npositional arguments:\n  {start,list}\n    start       start one\n" +
			"    list        list them\n\noptions:\n  -h, --help    show this help message and exit\n" +
			"  --json        JSON output\n"},
		{[]string{"start", "-h"}, start + "\npositional arguments:\n  lane\n\noptions:\n" +
			"  -h, --help  show this help message and exit\n  -y, --yes\n  -q\n"},
	}
	for _, test := range helps {
		x := newTool()
		code, ok := x.parser.Run(test.args)
		if ok || code != 0 || x.stdout.String() != test.want {
			t.Errorf("%q: ok %v code %d\nstdout %q\nwant   %q", test.args, ok, code, x.stdout.String(), test.want)
		}
	}
}

func TestColumnsFollowsCOLUMNS(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
	}{{"100", 100}, {"0", 80}, {"wide", 80}} {
		t.Setenv("COLUMNS", test.value)
		if got := Columns(); got != test.want { // stdout is no terminal under go test
			t.Errorf("COLUMNS=%s: %d, want %d", test.value, got, test.want)
		}
	}
}

// A -h inside a cluster of short flags is the help, --help with a value is an error, and an int option's choices are
// checked after the conversion (Python 3.14's argparse on the same declarations, COLUMNS=80).
func TestHelpClustersAndIntChoicesLikeArgparse(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	const usage = "usage: flags [-h] [-y] [-q] [-r R] [--n {1,2}]\n"
	const help = usage + "\noptions:\n  -h, --help  show this help message and exit\n  -y, --yes\n  -q\n  -r R\n" +
		"  --n {1,2}\n"
	type flags struct {
		yes, q         bool
		r              string
		n              int
		parser         *Parser
		stdout, stderr bytes.Buffer
	}
	build := func() *flags {
		f := &flags{}
		p := New("flags", "")
		p.Stdout, p.Stderr = &f.stdout, &f.stderr
		p.Flag(&f.yes, "", "-y", "--yes")
		p.Flag(&f.q, "", "-q")
		p.String(&f.r, "", "-r")
		p.Int(&f.n, "", "--n").Choices("1", "2")
		f.parser = p
		return f
	}
	tests := []struct {
		args           []string
		code           int
		stdout, stderr string
	}{
		{[]string{"-yh"}, 0, help, ""},
		{[]string{"-hy"}, 0, help, ""},
		{[]string{"-hfoo"}, 0, help, ""},
		{[]string{"--help=foo"}, ExitUsage, "", usage + "flags: error: argument -h/--help: ignored explicit argument 'foo'\n"},
		{[]string{"--he=foo"}, ExitUsage, "", usage + "flags: error: argument -h/--help: ignored explicit argument 'foo'\n"},
		{[]string{"--n", "q"}, ExitUsage, "", usage + "flags: error: argument --n: invalid int value: 'q'\n"},
		{[]string{"--n", "3"}, ExitUsage, "", usage + "flags: error: argument --n: invalid choice: '3' (choose from '1', '2')\n"},
	}
	for _, test := range tests {
		f := build()
		code, _ := f.parser.Run(test.args)
		if code != test.code || f.stdout.String() != test.stdout || f.stderr.String() != test.stderr {
			t.Errorf("%q: code %d\nstdout %q\nwant   %q\nstderr %q\nwant   %q", test.args, code, f.stdout.String(),
				test.stdout, f.stderr.String(), test.stderr)
		}
	}
	f := build()
	if code, ok := f.parser.Run([]string{"--n", "01", "-rh"}); !ok || code != 0 || f.n != 1 || f.r != "h" {
		t.Errorf("--n 01 -rh: ok %v code %d, n %d r %q, stderr %q", ok, code, f.n, f.r, f.stderr.String())
	}
}

// The positionals before a subcommand keep their values, the subcommand's prog names them, a subcommand's -h prints
// its help before the top parser's required options are checked, and "--" does not hide the subcommand.
func TestSubcommandAfterPositionalsLikeArgparse(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	type nested struct {
		repo, token, lane string
		parser, start     *Parser
		stdout, stderr    bytes.Buffer
	}
	build := func() *nested {
		n := &nested{}
		p := New("tool", "")
		p.Stdout, p.Stderr = &n.stdout, &n.stderr
		p.Arg(&n.repo, "repo", One, "")
		p.String(&n.token, "", "--token").Required()
		n.start = p.Command("start", "start one")
		n.start.Arg(&n.lane, "lane", One, "")
		n.parser = p
		return n
	}
	const top = "usage: tool [-h] --token TOKEN repo {start} ...\n"
	const start = "usage: tool repo start [-h] lane\n"
	tests := []struct {
		args           []string
		code           int
		stdout, stderr string
	}{
		{[]string{"r", "start", "--help"}, 0, start + "\npositional arguments:\n  lane\n\noptions:\n" +
			"  -h, --help  show this help message and exit\n", ""},
		{[]string{"r", "start", "a"}, ExitUsage, "", top + "tool: error: the following arguments are required: --token\n"},
		{[]string{"--token", "t", "r", "start"}, ExitUsage, "",
			start + "tool repo start: error: the following arguments are required: lane\n"},
	}
	for _, test := range tests {
		n := build()
		code, _ := n.parser.Run(test.args)
		if code != test.code || n.stdout.String() != test.stdout || n.stderr.String() != test.stderr {
			t.Errorf("%q: code %d\nstdout %q\nwant   %q\nstderr %q\nwant   %q", test.args, code, n.stdout.String(),
				test.stdout, n.stderr.String(), test.stderr)
		}
	}
	for _, args := range [][]string{{"r", "--token", "t", "start", "a"}, {"--token", "t", "--", "r", "start", "a"}} {
		n := build()
		code, ok := n.parser.Run(args)
		if !ok || code != 0 || n.repo != "r" || n.token != "t" || n.parser.Chosen() != n.start || n.lane != "a" {
			t.Errorf("%q: ok %v code %d, repo %q token %q lane %q, stderr %q", args, ok, code, n.repo, n.token, n.lane,
				n.stderr.String())
		}
	}
}
