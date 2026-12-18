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
