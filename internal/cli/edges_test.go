package cli

import (
	"errors"
	"strings"
	"testing"
)

// argparse's edge cases: "--" right after a value-taking option is no value, --=x matches every long option, and a
// value is converted (int, Func) and its choices checked before an exclusive group's conflict.
func buildEdges() (*Parser, func() string) {
	var file, rest, upper string
	var asJSON, a bool
	var b int
	p := New("edges", "")
	f := p.String(&file, "", "-f")
	p.Flag(&asJSON, "", "--json")
	x := p.Arg(&rest, "x", Optional, "")
	fa := p.Flag(&a, "", "--a")
	fb := p.Int(&b, "", "--b")
	fc := Func(p, &upper, func(text string) (string, error) {
		if text == "bad" {
			return "", errors.New("bad value 'bad'")
		}
		return strings.ToUpper(text), nil
	}, "", "--c").Choices("X", "Y")
	p.Exclusive(fa, fb, fc)
	return p, func() string {
		return pyStr(file, f.Given()) + "|" + pyStr(asJSON, true) + "|" + pyStr(rest, x.Given()) + "|" +
			pyStr(a, true) + "|" + pyStr(b, fb.Given()) + "|" + pyStr(upper, fc.Given())
	}
}

// A parser whose only long option is --help: --=foo is --help with a value.
func buildShortOnly() (*Parser, func() string) {
	var file string
	p := New("short", "")
	f := p.String(&file, "", "-f")
	return p, func() string { return pyStr(file, f.Given()) }
}

func TestEdgeCasesLikeArgparse(t *testing.T) {
	checkRecorded(t, edgesRecorded, buildEdges)
	checkRecorded(t, shortOnlyRecorded, buildShortOnly)
}

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations (--c: type= upper case, refusing "bad"
// with an ArgumentTypeError).
var edgesRecorded = []recorded{
	{[]string{"-f", "--", "--json"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument -f: expected one argument\n"},
	{[]string{"-f", "--", "x"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument -f: expected one argument\n"},
	{[]string{"--json", "-f", "--"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument -f: expected one argument\n"},
	{[]string{"-f", "--"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument -f: expected one argument\n"},
	{[]string{"-f", "v", "--", "--json"}, 0, "=v|False|--json|False|None|None", ""},
	{[]string{"-f--"}, 0, "=--|False|None|False|None|None", ""},
	{[]string{"--=foo"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: ambiguous option: --=foo could match --help, --json, --a, --b, --c\n"},
	{[]string{"--a", "--b", "bad"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument --b: invalid int value: 'bad'\n"},
	{[]string{"--a", "--c", "bad"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument --c: bad value 'bad'\n"},
	{[]string{"--a", "--c", "z"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument --c: invalid choice: 'Z' (choose from 'X', 'Y')\n"},
	{[]string{"--a", "--c", "x"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument --c: not allowed with argument --a\n"},
	{[]string{"--b", "1", "--a"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument --a: not allowed with argument --b\n"},
	{[]string{"--c", "x"}, 0, "=None|False|None|False|None|X", ""},
	{[]string{"--c", "Y"}, 0, "=None|False|None|False|None|Y", ""},
	{[]string{"--c", "bad"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument --c: bad value 'bad'\n"},
	{[]string{"--c", "z"}, 2, "", "usage: edges [-h] [-f F] [--json] [--a | --b B | --c {X,Y}] [x]\nedges: error: argument --c: invalid choice: 'Z' (choose from 'X', 'Y')\n"},
}

var shortOnlyRecorded = []recorded{
	{[]string{"--=foo"}, 2, "", "usage: short [-h] [-f F]\nshort: error: argument -h/--help: ignored explicit argument 'foo'\n"},
	{[]string{"-f", "--", "x"}, 2, "", "usage: short [-h] [-f F]\nshort: error: argument -f: expected one argument\n"},
	{[]string{"-f", "x"}, 0, "=x", ""},
}
