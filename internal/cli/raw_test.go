package cli

import "testing"

// A RawDescription parser keeps its description and epilog as written (argparse's RawDescriptionHelpFormatter), and an
// IntArg positional converts its value while it is consumed (type=int): an invalid one is reported before a missing
// required option.
func buildRawInt() (*Parser, func() string) {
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
	checkRecorded(t, rawIntRecorded, buildRawInt)
}

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations.
var rawIntRecorded = []recorded{
	{[]string{"-h"}, 0, "usage: task [-h] {show} ...\n\nTop line.\n\n  indented   keeps  its spacing\nand a very long line that argparse would otherwise wrap at the terminal width of eighty columns\n\npositional arguments:\n  {show}\n    show      show one\n\noptions:\n  -h, --help  show this help message and exit\n\nEpilog:\n  kept as written\n", ""},
	{[]string{"show", "-h"}, 0, "usage: task show [-h] --head HEAD number\n\nshow N\n    as written\n\npositional arguments:\n  number\n\noptions:\n  -h, --help   show this help message and exit\n  --head HEAD\n", ""},
	{[]string{"show", "7", "--head", "x"}, 0, "=show|7|x", ""},
	{[]string{"show", "x"}, 2, "", "usage: task show [-h] --head HEAD number\ntask show: error: argument number: invalid int value: 'x'\n"},
	{[]string{"show", "x", "--head", "y"}, 2, "", "usage: task show [-h] --head HEAD number\ntask show: error: argument number: invalid int value: 'x'\n"},
	{[]string{"show", " 8 ", "--head", "y"}, 0, "=show|8|y", ""},
	{[]string{"show", "--head", "y"}, 2, "", "usage: task show [-h] --head HEAD number\ntask show: error: the following arguments are required: number\n"},
	{[]string{"show", "-1", "--head", "y"}, 0, "=show|-1|y", ""},
}

// An IntArg's choices are checked on the converted value (type=int, choices=[1, 2]), before a missing required option,
// and its errors name its dest, not its {choices};
// a RawDescription's surplus blank lines collapse and the help ends with one newline (the formatter's
// _long_break_matcher and its strip).
func buildRawChoices() (*Parser, func() string) {
	var head string
	var number int
	p := New("pick", "Top line.\n\n\n\nafter blank lines\n")
	p.RawDescription = true
	p.Epilog = "Epilog:\n  kept\n\n"
	p.IntArg(&number, "n", "").Choices("1", "2")
	p.String(&head, "", "--head").Required()
	return p, func() string { return pyStr(number, true) + "|" + head }
}

func TestIntPositionalChoicesAndRawTrailingNewlinesLikeArgparse(t *testing.T) {
	checkRecorded(t, rawChoicesRecorded, buildRawChoices)
}

// Recorded from Python 3.14's argparse (COLUMNS=80): ArgumentParser(prog="pick", description=..., epilog=...,
// formatter_class=RawDescriptionHelpFormatter), add_argument("n", type=int, choices=[1, 2]),
// add_argument("--head", required=True).
var rawChoicesRecorded = []recorded{
	{[]string{"-h"}, 0, "usage: pick [-h] --head HEAD {1,2}\n\nTop line.\n\nafter blank lines\n\npositional arguments:\n  {1,2}\n\noptions:\n  -h, --help   show this help message and exit\n  --head HEAD\n\nEpilog:\n  kept\n", ""},
	{[]string{"2", "--head", "x"}, 0, "=2|x", ""},
	{[]string{" 1 ", "--head", "x"}, 0, "=1|x", ""},
	{[]string{"02", "--head", "x"}, 0, "=2|x", ""},
	{[]string{"3", "--head", "x"}, 2, "", "usage: pick [-h] --head HEAD {1,2}\npick: error: argument n: invalid choice: '3' (choose from '1', '2')\n"},
	{[]string{"3"}, 2, "", "usage: pick [-h] --head HEAD {1,2}\npick: error: argument n: invalid choice: '3' (choose from '1', '2')\n"},
	{[]string{"x", "--head", "y"}, 2, "", "usage: pick [-h] --head HEAD {1,2}\npick: error: argument n: invalid int value: 'x'\n"},
	{[]string{"--head", "x"}, 2, "", "usage: pick [-h] --head HEAD {1,2}\npick: error: the following arguments are required: n\n"},
}

// A string positional with choices and no metavar is named by its dest in errors too.
func buildChoiceName() (*Parser, func() string) {
	var mode string
	p := New("mode", "")
	p.Arg(&mode, "mode", One, "").Choices("a", "b")
	return p, func() string { return mode }
}

func TestAPositionalWithChoicesIsNamedByItsDestInErrors(t *testing.T) {
	checkRecorded(t, choiceNameRecorded, buildChoiceName)
}

// Recorded from Python 3.14's argparse: ArgumentParser(prog="mode"), add_argument("mode", choices=["a", "b"]).
var choiceNameRecorded = []recorded{
	{[]string{"a"}, 0, "=a", ""},
	{[]string{"z"}, 2, "", "usage: mode [-h] {a,b}\nmode: error: argument mode: invalid choice: 'z' (choose from 'a', 'b')\n"},
	{[]string{}, 2, "", "usage: mode [-h] {a,b}\nmode: error: the following arguments are required: mode\n"},
}
