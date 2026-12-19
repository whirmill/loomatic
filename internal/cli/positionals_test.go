package cli

import "testing"

// Positionals consumed as argparse consumes them: each run of arguments between options fills what it can (a "*"
// filled before an option takes nothing after it), a negative number or an unknown option-like argument with a space
// is a value, and a subcommand's copy of a top option (default suppressed) shares its target.
func buildPositionals() (*Parser, func() string) {
	var asJSON, show bool
	var channel, file, target string
	var text, messages []string
	p := New("pos", "")
	p.CommandMetavar = "COMMAND"
	p.Flag(&asJSON, "", "--json")
	say := p.Command("say", "")
	say.Flag(&asJSON, "", "--json")
	say.Arg(&channel, "channel", One, "")
	say.Args(&text, "text", Any, "")
	say.String(&file, "", "--file")
	del := p.Command("del", "")
	del.Flag(&asJSON, "", "--json")
	del.Arg(&channel, "channel", One, "")
	del.Args(&messages, "messages", Some, "")
	perms := p.Command("perms", "")
	perms.Arg(&channel, "channel", One, "")
	t := perms.Arg(&target, "target", Optional, "")
	perms.Flag(&show, "", "--show")
	return p, func() string {
		var rest string
		switch p.Chosen() {
		case say:
			rest = pyJSON(append([]string{}, text...), true)
		case del:
			rest = pyJSON(messages, true)
		default:
			rest = pyJSON(target, t.Given())
		}
		return p.Chosen().Name() + "|" + pyStr(asJSON, true) + "|" + channel + "|" + rest
	}
}

func TestPositionalsConsumedLikeArgparse(t *testing.T) {
	checkRecorded(t, positionalsRecorded, buildPositionals)
}

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations.
var positionalsRecorded = []recorded{
	{[]string{"say", "#c", "a", "--json", "b"}, 2, "", "usage: pos [-h] [--json] COMMAND ...\npos: error: unrecognized arguments: b\n"},
	{[]string{"say", "#c", "--json", "a", "b"}, 0, "=say|True|#c|[\"a\", \"b\"]", ""},
	{[]string{"--json", "say", "#c", "a", "b"}, 0, "=say|True|#c|[\"a\", \"b\"]", ""},
	{[]string{"say", "#c", "-1 x"}, 0, "=say|False|#c|[\"-1 x\"]", ""},
	{[]string{"say", "#c", "- item one"}, 0, "=say|False|#c|[\"- item one\"]", ""},
	{[]string{"say", "#c", "-5"}, 0, "=say|False|#c|[\"-5\"]", ""},
	{[]string{"say", "#c", "-5x"}, 0, "=say|False|#c|[\"-5x\"]", ""},
	{[]string{"say", "#c", "--x y"}, 0, "=say|False|#c|[\"--x y\"]", ""},
	{[]string{"say", "#c", "--x"}, 2, "", "usage: pos [-h] [--json] COMMAND ...\npos: error: unrecognized arguments: --x\n"},
	{[]string{"say", "#c", "--", "--json"}, 0, "=say|False|#c|[\"--json\"]", ""},
	{[]string{"del", "#c", "1", "--json", "2"}, 2, "", "usage: pos [-h] [--json] COMMAND ...\npos: error: unrecognized arguments: 2\n"},
	{[]string{"del", "#c", "--json", "1", "2"}, 0, "=del|True|#c|[\"1\", \"2\"]", ""},
	{[]string{"perms", "#c", "--show", "role"}, 0, "=perms|False|#c|\"role\"", ""},
	{[]string{"perms", "--show", "#c"}, 0, "=perms|False|#c|null", ""},
	{[]string{"perms", "#c", "r", "x"}, 2, "", "usage: pos [-h] [--json] COMMAND ...\npos: error: unrecognized arguments: x\n"},
	{[]string{"say", "--file", "-", "#c"}, 0, "=say|False|#c|[]", ""},
	{[]string{"del", "#c"}, 2, "", "usage: pos del [-h] [--json] channel messages [messages ...]\npos del: error: the following arguments are required: messages\n"},
	{[]string{"perms"}, 2, "", "usage: pos perms [-h] [--show] channel [target]\npos perms: error: the following arguments are required: channel\n"},
}
