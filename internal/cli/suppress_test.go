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
