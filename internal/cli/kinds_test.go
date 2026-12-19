package cli

import (
	"errors"
	"strconv"
	"testing"
)

// The option kinds argparse has beyond store, store_true, int and append: type= (Func), BooleanOptionalAction and
// version.
func buildKinds() (*Parser, func() string) {
	var name string
	var hoist, mentionable bool
	maxBytes := 0
	p := New("kinds", "Option kinds.")
	p.Arg(&name, "name", One, "")
	h := p.BooleanOptional(&hoist, "show separately", "--hoist")
	m := p.BooleanOptional(&mentionable, "", "--mentionable")
	size := Func(p, &maxBytes, func(text string) (int, error) {
		number, err := strconv.Atoi(text)
		if err != nil || number < 0 {
			return 0, errors.New("bad size '" + text + "'; use bytes")
		}
		return number, nil
	}, "largest file", "--max-bytes").Metavar("N")
	p.Version("kinds 1.4.0")
	return p, func() string {
		return name + "|" + pyStr(hoist, h.Given()) + "|" + pyStr(mentionable, m.Given()) + "|" +
			pyStr(maxBytes, size.Given())
	}
}

func TestOptionKindsLikeArgparse(t *testing.T) { checkRecorded(t, kindsRecorded, buildKinds) }

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations.
var kindsRecorded = []recorded{
	{[]string{"x", "--hoist"}, 0, "=x|True|None|None", ""},
	{[]string{"x", "--no-hoist"}, 0, "=x|False|None|None", ""},
	{[]string{"--hoist", "--no-hoist", "x"}, 0, "=x|False|None|None", ""},
	{[]string{"x"}, 0, "=x|None|None|None", ""},
	{[]string{"x", "--no-h"}, 0, "=x|False|None|None", ""},
	{[]string{"x", "--max-bytes", "q"}, 2, "", "usage: kinds [-h] [--hoist | --no-hoist] [--mentionable | --no-mentionable]\n             [--max-bytes N] [--version]\n             name\nkinds: error: argument --max-bytes: bad size 'q'; use bytes\n"},
	{[]string{"x", "--max-bytes", "5"}, 0, "=x|None|None|5", ""},
	{[]string{"x", "--max-bytes"}, 2, "", "usage: kinds [-h] [--hoist | --no-hoist] [--mentionable | --no-mentionable]\n             [--max-bytes N] [--version]\n             name\nkinds: error: argument --max-bytes: expected one argument\n"},
	{[]string{"x", "--hoist=1"}, 2, "", "usage: kinds [-h] [--hoist | --no-hoist] [--mentionable | --no-mentionable]\n             [--max-bytes N] [--version]\n             name\nkinds: error: argument --hoist/--no-hoist: ignored explicit argument '1'\n"},
	{[]string{"--version"}, 0, "kinds 1.4.0\n", ""},
	{[]string{"x", "--vers"}, 0, "kinds 1.4.0\n", ""},
	{[]string{"-h"}, 0, "usage: kinds [-h] [--hoist | --no-hoist] [--mentionable | --no-mentionable]\n             [--max-bytes N] [--version]\n             name\n\nOption kinds.\n\npositional arguments:\n  name\n\noptions:\n  -h, --help            show this help message and exit\n  --hoist, --no-hoist   show separately\n  --mentionable, --no-mentionable\n  --max-bytes N         largest file\n  --version             show program's version number and exit\n", ""},
}
