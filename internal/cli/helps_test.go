package cli

import "testing"

// A subcommands' metavar (COMMAND), a positional's metavar (MSG_ID) and an epilog, in the usage, the help and the
// messages.
func buildHelps() (*Parser, func() string) {
	var asJSON bool
	var channel, user string
	var messages []string
	p := New("tool", "A tool.")
	p.Epilog = "Destructive commands need --yes. Exit codes: 1 error, 2 usage, 3 timeout, 4 needs --yes."
	p.CommandMetavar = "COMMAND"
	p.Flag(&asJSON, "JSON output", "--json")
	del := p.Command("del", "delete messages")
	del.Description = "delete messages"
	del.Arg(&channel, "channel", One, "")
	m := del.Args(&messages, "messages", Some, "").Metavar("MSG_ID")
	unban := p.Command("unban", "lift a ban")
	unban.Description = "lift a ban"
	u := unban.Arg(&user, "user", One, "").Metavar("USER_ID")
	return p, func() string {
		return p.Chosen().Name() + "|" + pyStr(channel, channel != "") + "|" + pyStr(messages, m.Given()) + "|" +
			pyStr(user, u.Given())
	}
}

func TestMetavarsAndEpilogLikeArgparse(t *testing.T) { checkRecorded(t, helpsRecorded, buildHelps) }

// Recorded from Python 3.14's argparse (COLUMNS=80) on the same declarations.
var helpsRecorded = []recorded{
	{[]string{"-h"}, 0, "usage: tool [-h] [--json] COMMAND ...\n\nA tool.\n\npositional arguments:\n  COMMAND\n    del       delete messages\n    unban     lift a ban\n\noptions:\n  -h, --help  show this help message and exit\n  --json      JSON output\n\nDestructive commands need --yes. Exit codes: 1 error, 2 usage, 3 timeout, 4\nneeds --yes.\n", ""},
	{[]string{}, 2, "", "usage: tool [-h] [--json] COMMAND ...\ntool: error: the following arguments are required: COMMAND\n"},
	{[]string{"nope"}, 2, "", "usage: tool [-h] [--json] COMMAND ...\ntool: error: argument COMMAND: invalid choice: 'nope' (choose from 'del', 'unban')\n"},
	{[]string{"del"}, 2, "", "usage: tool del [-h] channel MSG_ID [MSG_ID ...]\ntool del: error: the following arguments are required: channel, MSG_ID\n"},
	{[]string{"del", "-h"}, 0, "usage: tool del [-h] channel MSG_ID [MSG_ID ...]\n\ndelete messages\n\npositional arguments:\n  channel\n  MSG_ID\n\noptions:\n  -h, --help  show this help message and exit\n", ""},
	{[]string{"unban"}, 2, "", "usage: tool unban [-h] USER_ID\ntool unban: error: the following arguments are required: USER_ID\n"},
	{[]string{"del", "#c", "1", "2"}, 0, "=del|#c|['1', '2']|None", ""},
	{[]string{"unban", "9"}, 0, "=unban|None|None|9", ""},
}
