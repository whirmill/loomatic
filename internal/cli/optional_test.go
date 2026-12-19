package cli

import "testing"

// An option whose value may be left out (argparse's nargs="?" with const): verify's --changed [REF].
func buildOptional() (*Parser, func() string) {
	var changed, short string
	var noRetry bool
	p := New("sync.py verify", "Desc.")
	c := p.OptionalValue(&changed, "origin/main", "only the changes", "--changed").Metavar("REF")
	p.Flag(&noRetry, "no retry", "--no-retry")
	s := p.OptionalValue(&short, "K", "", "-c")
	return p, func() string {
		return pyStr(changed, c.Given()) + "|" + pyStr(noRetry, true) + "|" + pyStr(short, s.Given())
	}
}

func TestOptionalValueLikeArgparse(t *testing.T) { checkRecorded(t, optionalRecorded, buildOptional) }

// Recorded from Python's argparse (COLUMNS=80) on the same declarations.
var optionalRecorded = []recorded{
	{[]string{}, 0, "=None|False|None", ""},
	{[]string{"--changed"}, 0, "=origin/main|False|None", ""},
	{[]string{"--changed", "x"}, 0, "=x|False|None", ""},
	{[]string{"--changed=y"}, 0, "=y|False|None", ""},
	{[]string{"--changed", "--no-retry"}, 0, "=origin/main|True|None", ""},
	{[]string{"--chan", "w"}, 0, "=w|False|None", ""},
	{[]string{"-c"}, 0, "=None|False|K", ""},
	{[]string{"-cv"}, 0, "=None|False|v", ""},
	{[]string{"-c", "v"}, 0, "=None|False|v", ""},
	{[]string{"-h"}, 0, "usage: sync.py verify [-h] [--changed [REF]] [--no-retry] [-c [C]]\n\nDesc.\n\noptions:\n  -h, --help       show this help message and exit\n  --changed [REF]  only the changes\n  --no-retry       no retry\n  -c [C]\n", ""},
}
