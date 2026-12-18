package cli

import (
	"strings"
	"testing"
)

// An Extend option (nargs="+", action="extend") beside a one-value option and a "*" positional.
func buildExtend() (*Parser, func() string) {
	var prefill, pos []string
	one := ""
	p := New("extend", "Extend.")
	p.Extend(&prefill, "prompts to prefill", "-p", "--prefill").Metavar("FILE")
	o := p.String(&one, "", "--one")
	p.Args(&pos, "pos", Any, "")
	return p, func() string {
		list := func(values []string) string {
			items := make([]string, len(values))
			for index, value := range values {
				items[index] = "'" + value + "'"
			}
			return "[" + strings.Join(items, ", ") + "]"
		}
		return list(prefill) + "|" + pyStr(one, o.Given()) + "|" + list(pos)
	}
}

func TestExtendLikeArgparse(t *testing.T) { checkRecorded(t, extendRecorded, buildExtend) }

// Recorded from Python 3.15's argparse (COLUMNS=80) on the same declarations.
var extendRecorded = []recorded{
	{[]string{"--prefill", "a", "b", "--one", "x", "c"}, 0, "=['a', 'b']|x|['c']", ""},
	{[]string{"--prefill"}, 2, "", "usage: extend [-h] [-p FILE [FILE ...]] [--one ONE] [pos ...]\nextend: error: argument -p/--prefill: expected at least one argument\n"},
	{[]string{"--prefill", "--", "a"}, 2, "", "usage: extend [-h] [-p FILE [FILE ...]] [--one ONE] [pos ...]\nextend: error: argument -p/--prefill: expected at least one argument\n"},
	{[]string{"--prefill=a", "b"}, 0, "=['a']|None|['b']", ""},
	{[]string{"--prefill", "a", "--", "b"}, 0, "=['a']|None|['b']", ""},
	{[]string{"--pre", "a", "--prefill", "b"}, 0, "=['a', 'b']|None|[]", ""},
	{[]string{"-p", "a", "b"}, 0, "=['a', 'b']|None|[]", ""},
	{[]string{"-pa", "b"}, 0, "=['a']|None|['b']", ""},
	{[]string{"c", "--prefill", "a"}, 0, "=['a']|None|['c']", ""},
	{[]string{"-h"}, 0, "usage: extend [-h] [-p FILE [FILE ...]] [--one ONE] [pos ...]\n\nExtend.\n\npositional arguments:\n  pos\n\noptions:\n  -h, --help            show this help message and exit\n  -p, --prefill FILE [FILE ...]\n                        prompts to prefill\n  --one ONE\n", ""},
}
