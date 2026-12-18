package cli

import "testing"

// Mutually exclusive groups, as channel-move declares them: the usage shows each group's members as
// "[--a A | --b B]" parts, and a second member is refused.
func buildGroups() (*Parser, func() string) {
	var channel, guild, category, before, after string
	var asJSON, top, first, last, syncPerms bool
	p := New("discord-bot channel-move", "")
	p.Flag(&asJSON, "", "--json")
	p.String(&guild, "", "--guild").Metavar("NAME|ID")
	p.Arg(&channel, "channel", One, "a channel")
	c := p.String(&category, "into this category", "--category").Metavar("NAME|ID")
	p.Exclusive(c, p.Flag(&top, "to the top", "--top"))
	b := p.String(&before, "", "--before").Metavar("CHANNEL")
	a := p.String(&after, "", "--after").Metavar("CHANNEL")
	p.Exclusive(b, a, p.Flag(&first, "", "--first"), p.Flag(&last, "", "--last"))
	p.Flag(&syncPerms, "", "--sync-perms")
	return p, func() string {
		return channel + "|" + pyStr(category, c.Given()) + "|" + pyStr(top, true) + "|" + pyStr(before, b.Given()) +
			"|" + pyStr(after, a.Given()) + "|" + pyStr(first, true) + "|" + pyStr(last, true)
	}
}

func TestExclusiveGroupsLikeArgparse(t *testing.T) { checkRecorded(t, groupsRecorded, buildGroups) }

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations.
var groupsRecorded = []recorded{
	{[]string{"#a", "--top", "--first"}, 0, "=#a|None|True|None|None|True|False", ""},
	{[]string{"#a", "--top", "--category", "x"}, 2, "", "usage: discord-bot channel-move [-h] [--json] [--guild NAME|ID]\n                                [--category NAME|ID | --top]\n                                [--before CHANNEL | --after CHANNEL |\n                                --first | --last] [--sync-perms]\n                                channel\ndiscord-bot channel-move: error: argument --category: not allowed with argument --top\n"},
	{[]string{"#a", "--category", "x", "--top"}, 2, "", "usage: discord-bot channel-move [-h] [--json] [--guild NAME|ID]\n                                [--category NAME|ID | --top]\n                                [--before CHANNEL | --after CHANNEL |\n                                --first | --last] [--sync-perms]\n                                channel\ndiscord-bot channel-move: error: argument --top: not allowed with argument --category\n"},
	{[]string{"#a", "--before", "#b", "--after", "#c"}, 2, "", "usage: discord-bot channel-move [-h] [--json] [--guild NAME|ID]\n                                [--category NAME|ID | --top]\n                                [--before CHANNEL | --after CHANNEL |\n                                --first | --last] [--sync-perms]\n                                channel\ndiscord-bot channel-move: error: argument --after: not allowed with argument --before\n"},
	{[]string{"#a", "--last", "--first"}, 2, "", "usage: discord-bot channel-move [-h] [--json] [--guild NAME|ID]\n                                [--category NAME|ID | --top]\n                                [--before CHANNEL | --after CHANNEL |\n                                --first | --last] [--sync-perms]\n                                channel\ndiscord-bot channel-move: error: argument --first: not allowed with argument --last\n"},
	{[]string{"#a", "--first", "--first"}, 0, "=#a|None|False|None|None|True|False", ""},
	{[]string{"#a", "--top", "--top"}, 0, "=#a|None|True|None|None|False|False", ""},
	{[]string{"#a", "--categ", "x"}, 0, "=#a|x|False|None|None|False|False", ""},
	{[]string{"#a"}, 0, "=#a|None|False|None|None|False|False", ""},
	{[]string{"-h"}, 0, "usage: discord-bot channel-move [-h] [--json] [--guild NAME|ID]\n                                [--category NAME|ID | --top]\n                                [--before CHANNEL | --after CHANNEL |\n                                --first | --last] [--sync-perms]\n                                channel\n\npositional arguments:\n  channel             a channel\n\noptions:\n  -h, --help          show this help message and exit\n  --json\n  --guild NAME|ID\n  --category NAME|ID  into this category\n  --top               to the top\n  --before CHANNEL\n  --after CHANNEL\n  --first\n  --last\n  --sync-perms\n", ""},
}
