package cli

import "testing"

// A subcommand added without help (add_parser(name)) is a choice but has no help line of its own, and an option with
// help=SUPPRESS is parsed (abbreviated too) but shown neither in the usage nor in the help, as agent-memory's
// `sync --background` is declared.
func buildSuppressed() (*Parser, func() string) {
	var setup string
	var confirm, background bool
	p := New("tool", "A tool.")
	p.CommandWithoutHelp("install")
	sync := p.Command("sync", "share memory")
	sync.String(&setup, "clone once", "--setup").Metavar("URL")
	sync.Flag(&confirm, "", "--confirm")
	sync.Flag(&background, "", "--background").Suppress()
	p.CommandWithoutHelp("status")
	return p, func() string {
		chosen := p.Chosen().Name()
		return chosen + "|" + pyStr(background, chosen == "sync") + "|" + pyStr(confirm, chosen == "sync")
	}
}

func TestSuppressedOptionAndCommandsWithoutHelpLikeArgparse(t *testing.T) {
	checkRecorded(t, suppressedRecorded, buildSuppressed)
}

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations.
var suppressedRecorded = []recorded{
	{[]string{"-h"}, 0, "usage: tool [-h] {install,sync,status} ...\n\nA tool.\n\npositional arguments:\n  {install,sync,status}\n    sync                share memory\n\noptions:\n  -h, --help            show this help message and exit\n", ""},
	{[]string{"sync", "-h"}, 0, "usage: tool sync [-h] [--setup URL] [--confirm]\n\noptions:\n  -h, --help   show this help message and exit\n  --setup URL  clone once\n  --confirm\n", ""},
	{[]string{}, 2, "", "usage: tool [-h] {install,sync,status} ...\ntool: error: the following arguments are required: command\n"},
	{[]string{"sync", "--background", "--confirm"}, 0, "=sync|True|True", ""},
	{[]string{"sync", "--back"}, 0, "=sync|True|False", ""},
	{[]string{"sync", "--setup"}, 2, "", "usage: tool sync [-h] [--setup URL] [--confirm]\ntool sync: error: argument --setup: expected one argument\n"},
	{[]string{"nope"}, 2, "", "usage: tool [-h] {install,sync,status} ...\ntool: error: argument command: invalid choice: 'nope' (choose from 'install', 'sync', 'status')\n"},
	{[]string{"install"}, 0, "=install|None|None", ""},
}

// A suppressed member of a mutually exclusive group is left out of the usage (the group shown at its first visible
// member's place, one visible member alone in brackets) but still parsed and still excluding the others.
func buildSuppressedInGroup() (*Parser, func() string) {
	var a, b string
	var c, z bool
	p := New("tool", "A tool.")
	hidden := p.String(&a, "", "--a").Metavar("A").Suppress()
	p.Flag(&z, "zed", "--z")
	p.Exclusive(hidden, p.String(&b, "the b", "--b").Metavar("B"), p.Flag(&c, "the c", "--c"))
	return p, func() string { return a + "|" + b + "|" + pyStr(c, true) + "|" + pyStr(z, true) }
}

func buildSuppressedSecondInGroup() (*Parser, func() string) {
	var a, b string
	p := New("tool", "A tool.")
	p.Exclusive(p.String(&a, "the a", "--a").Metavar("A"), p.String(&b, "", "--b").Metavar("B").Suppress())
	return p, func() string { return a + "|" + b }
}

func TestSuppressedOptionInAnExclusiveGroupLikeArgparse(t *testing.T) {
	checkRecorded(t, suppressedGroupRecorded, buildSuppressedInGroup)
	checkRecorded(t, suppressedSecondRecorded, buildSuppressedSecondInGroup)
}

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations (an option not given prints as "").
var suppressedGroupRecorded = []recorded{
	{[]string{"-h"}, 0, "usage: tool [-h] [--z] [--b B | --c]\n\nA tool.\n\noptions:\n  -h, --help  show this help message and exit\n  --z         zed\n  --b B       the b\n  --c         the c\n", ""},
	{[]string{"--a", "x"}, 0, "=x||False|False", ""},
	{[]string{"--a", "x", "--b", "y"}, 2, "", "usage: tool [-h] [--z] [--b B | --c]\ntool: error: argument --b: not allowed with argument --a\n"},
	{[]string{"--b", "y", "--c"}, 2, "", "usage: tool [-h] [--z] [--b B | --c]\ntool: error: argument --c: not allowed with argument --b\n"},
	{[]string{"--b"}, 2, "", "usage: tool [-h] [--z] [--b B | --c]\ntool: error: argument --b: expected one argument\n"},
}

var suppressedSecondRecorded = []recorded{
	{[]string{"-h"}, 0, "usage: tool [-h] [--a A]\n\nA tool.\n\noptions:\n  -h, --help  show this help message and exit\n  --a A       the a\n", ""},
	{[]string{"--b", "y"}, 0, "=|y", ""},
	{[]string{"--a", "x", "--b", "y"}, 2, "", "usage: tool [-h] [--a A]\ntool: error: argument --b: not allowed with argument --a\n"},
	{[]string{"--a"}, 2, "", "usage: tool [-h] [--a A]\ntool: error: argument --a: expected one argument\n"},
}
