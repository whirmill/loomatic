package cli

import "testing"

// A RawDescription parser keeps its description and epilog as written (argparse's RawDescriptionHelpFormatter), and an
// IntArg positional converts its value while it is consumed (type=int): an invalid one is reported before a missing
// required option.
func buildRaw() (*Parser, func() string) {
	var head string
	var number int
	p := New("task", "Top line.\n\n  indented   keeps  its spacing\nand a very long line that argparse would otherwise "+
		"wrap at the terminal width of eighty columns")
	p.RawDescription = true
	p.Epilog = "Epilog:\n  kept as written"
	show := p.Command("show", "show one")
	show.RawDescription = true
	show.Description = "show N\n    as written"
	show.IntArg(&number, "number", "")
	show.String(&head, "", "--head").Required()
	return p, func() string { return p.Chosen().Name() + "|" + pyStr(number, true) + "|" + head }
}

func TestRawDescriptionAndIntPositionalLikeArgparse(t *testing.T) {
	checkRecorded(t, rawRecorded, buildRaw)
}

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations.
var rawRecorded = []recorded{
	{[]string{"-h"}, 0, "usage: task [-h] {show} ...\n\nTop line.\n\n  indented   keeps  its spacing\nand a very long line that argparse would otherwise wrap at the terminal width of eighty columns\n\npositional arguments:\n  {show}\n    show      show one\n\noptions:\n  -h, --help  show this help message and exit\n\nEpilog:\n  kept as written\n", ""},
	{[]string{"show", "-h"}, 0, "usage: task show [-h] --head HEAD number\n\nshow N\n    as written\n\npositional arguments:\n  number\n\noptions:\n  -h, --help   show this help message and exit\n  --head HEAD\n", ""},
	{[]string{"show", "7", "--head", "x"}, 0, "=show|7|x", ""},
	{[]string{"show", "x"}, 2, "", "usage: task show [-h] --head HEAD number\ntask show: error: argument number: invalid int value: 'x'\n"},
	{[]string{"show", "x", "--head", "y"}, 2, "", "usage: task show [-h] --head HEAD number\ntask show: error: argument number: invalid int value: 'x'\n"},
	{[]string{"show", " 8 ", "--head", "y"}, 0, "=show|8|y", ""},
	{[]string{"show", "--head", "y"}, 2, "", "usage: task show [-h] --head HEAD number\ntask show: error: the following arguments are required: number\n"},
	{[]string{"show", "-1", "--head", "y"}, 0, "=show|-1|y", ""},
}
