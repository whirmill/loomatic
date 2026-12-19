package cli

import (
	"strings"
	"testing"
)

// argparse 3.14: help=SUPPRESS leaves an option out of the usage and help; add_parser without help leaves a
// subcommand out of the help's list (still a choice); RawDescriptionHelpFormatter keeps the description and epilog
// as written; parse_known_args returns what it does not recognize.
func TestHiddenRawAndKnown(t *testing.T) {
	top := New("tool", "first line\n  indented line")
	top.RawDescription = true
	top.Epilog = "keep\n\n  this   spacing"
	top.CommandDest, top.CommandMetavar = "action", "{start}"
	start := top.Command("start", "start it")
	var name, guard string
	start.Arg(&name, "name", One, "")
	start.String(&guard, "", "--lane-guard").Suppress()
	top.CommandWithoutHelp("run")
	help := top.FormatHelp()
	want := "usage: tool [-h] {start} ...\n\nfirst line\n  indented line\n\npositional arguments:\n  {start}\n" +
		"    start     start it\n\noptions:\n  -h, --help  show this help message and exit\n\nkeep\n\n  this   spacing\n"
	if help != want {
		t.Errorf("help:\n%q\nwant\n%q", help, want)
	}
	if usage := start.FormatUsage(); usage != "usage: tool start [-h] name\n" {
		t.Errorf("start usage %q", usage)
	}
	extras, err := top.ParseKnown([]string{"start", "x", "--lane-guard=lane", "--other"})
	if err != nil || name != "x" || guard != "lane" || strings.Join(extras, " ") != "--other" {
		t.Errorf("ParseKnown: %v %q %q %q", err, name, guard, extras)
	}
	if err := top.Parse([]string{"run"}); err != nil || top.Chosen().Name() != "run" {
		t.Errorf("hidden command: %v", err)
	}
}
