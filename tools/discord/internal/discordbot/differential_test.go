package discordbot

// A black-box differential check: the Python CLI (tools/discord/lib/discord_cli, through its main with a transport
// that sends to the fake) and this port run the same command lines against twin fakes; exit code, stdout, stderr and
// the requests Discord received must be the same. It skips where python3 or the Python package is absent
// (DISCORD_BOT_PYTHON names another interpreter).

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

const pythonDriver = `
import json, os, sys, urllib.error, urllib.parse, urllib.request
sys.dont_write_bytecode = True
lib, base = sys.argv[1], sys.argv[2]
sys.path.insert(0, lib)
from discord_cli import cli

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None

opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())

def send(method, url, headers, data):
    # The fake answers for discord.com and the CDN on one loopback server: the host goes in the Host header.
    parts = urllib.parse.urlsplit(url)
    target = base + parts.path + ("?" + parts.query if parts.query else "")
    request = urllib.request.Request(target, data=data, headers={**headers, "Host": parts.netloc}, method=method)
    try:
        with opener.open(request, timeout=30) as response:
            return response.status, {k.lower(): v for k, v in response.headers.items()}, response.read()
    except urllib.error.HTTPError as error:
        return error.code, {k.lower(): v for k, v in error.headers.items()}, error.read()

def fetch(url, headers):
    status, response_headers, body = send("GET", url, headers, None)
    return status, response_headers, [body] if status < 400 and body else []

now = [0.0]
def sleep(seconds):
    now[0] += seconds

sys.exit(cli.main(json.loads(os.environ["DIFF_ARGS"]), transport=send, fetch=fetch, sleep=sleep,
                  clock=lambda: now[0]))
`

// withoutToken is environ without DISCORD_BOT_TOKEN (a caller's real one never reaches a test), then extra.
func withoutToken(environ []string, extra ...string) []string {
	var out []string
	for _, entry := range environ {
		if !strings.HasPrefix(entry, TokenEnv+"=") {
			out = append(out, entry)
		}
	}
	return append(out, extra...)
}

type diffCase struct {
	name    string
	args    []string
	setup   func(s *suite)
	noToken bool
	stdin   string
}

// diffRequest is what the fake saw of one request.
type diffRequest struct {
	Method, Path string
	Query        map[string]string
	Body         any
	Files        []string
	Reason       string
}

func requestsOf(f *fake) []diffRequest {
	var out []diffRequest
	for _, c := range f.all() {
		var files []string
		for _, p := range c.Parts {
			files = append(files, p.Name+"="+p.Filename+":"+p.ContentType+":"+string(p.Data))
		}
		out = append(out, diffRequest{c.Method, c.Path, c.Query, c.Body, files, c.Headers.Get("X-Audit-Log-Reason")})
	}
	for _, c := range f.cdnCalls {
		out = append(out, diffRequest{Method: "CDN " + c.Method, Path: c.URL, Reason: c.Headers.Get("Authorization")})
	}
	return out
}

func diffCases(home string) []diffCase {
	layout := func(s *suite) { s.layoutGuild(0) }
	roles := func(s *suite) {
		s.fake.route("GET", "/guilds/"+alpha+"/roles", ok([]any{m{"id": alpha, "name": "@everyone", "position": 0, "permissions": "0"},
			m{"id": "600000000000000005", "name": "neutral", "position": 1, "permissions": "0", "color": 0},
			m{"id": "600000000000000004", "name": "late", "position": 2, "permissions": "8192"},
			m{"id": "600000000000000001", "name": "mods", "position": 3, "permissions": "8192", "color": 255, "hoist": false}}))
	}
	threads := func(s *suite) {
		s.fake.route("GET", "/guilds/"+alpha+"/threads/active", ok(m{"threads": []any{m{"id": threadID,
			"name": "daily-standup", "type": 11, "parent_id": ops, "guild_id": alpha, "message_count": 4,
			"thread_metadata": m{"archived": false}}}}))
		for _, guild := range []string{beta, gamma} {
			s.fake.route("GET", "/guilds/"+guild+"/threads/active", ok(m{"threads": []any{}}))
		}
	}
	messages := func(s *suite) {
		s.fake.route("GET", "/channels/"+ops+"/messages", ok([]any{
			m{"id": messageTwo, "type": 0, "content": "ünïcode « quotes » and \"more\"", "timestamp": "2026-11-27T10:00:00.123+00:00",
				"author":      m{"id": user, "username": "mallory", "global_name": "Mallory"},
				"attachments": []any{attachmentFixture(1, "a.png", 3, "", "")}, "embeds": []any{m{"x": 1.5}},
				"message_reference": m{"message_id": messageOne}, "flags": 0, "score": 1e21, "ratio": 0.1},
			m{"id": messageOne, "type": 6, "content": "", "author": m{"id": bot, "username": "bot"}}}))
	}
	webhooks := func(s *suite) {
		hook := m{"id": webhookID, "type": 1, "name": "ci", "channel_id": ops, "guild_id": alpha, "token": "HOOK-TOKEN",
			"url": "https://discord.com/api/webhooks/" + webhookID + "/HOOK-TOKEN", "user": m{"id": bot, "username": "bot"}}
		s.fake.route("GET", "/guilds/"+alpha+"/webhooks", ok([]any{hook}))
		s.fake.route("GET", "/channels/"+ops+"/webhooks", ok([]any{hook}))
	}
	attachments := func(s *suite) {
		s.fake.route("GET", "/channels/"+ops+"/messages/"+messageOne, ok(m{"id": messageOne, "attachments": []any{
			attachmentFixture(1, "shot.png", 3, "", ""), attachmentFixture(2, "../shot.png", 5, "", ""),
			attachmentFixture(3, "big.zip", 900, "application/zip", ""), attachmentFixture(4, "x.png", 3, "", "evil.example")}}))
		s.fake.cdn(attachmentFixture(1, "", 0, "", "")["url"].(string), response{status: 200, chunks: [][]byte{[]byte("abc")}})
		s.fake.cdn(attachmentFixture(2, "", 0, "", "")["url"].(string), response{status: 200, chunks: [][]byte{[]byte("12345")}})
	}
	layoutFile := filepath.Join(home, "layout.json")
	out := filepath.Join(home, "out")
	return []diffCase{
		{name: "help", args: []string{"--help"}},
		{name: "subcommand help", args: []string{"channel-move", "--help"}},
		{name: "version", args: []string{"--version"}},
		{name: "no command", args: nil},
		{name: "unknown command", args: []string{"nope"}},
		{name: "missing positional", args: []string{"read"}},
		{name: "missing required option", args: []string{"wait", "#ops"}},
		{name: "exclusive options", args: []string{"read", "#ops", "--after", "1", "--before", "2"}},
		{name: "exclusive group of four", args: []string{"channel-move", "#a", "--first", "--after", "#b"}},
		{name: "unrecognized after a filled *", args: []string{"send", "#ops", "a", "--json", "b"}},
		{name: "ambiguous abbreviation", args: []string{"send", "#ops", "hi", "--re", "x"}},
		{name: "bad size", args: []string{"send", "#ops", "--max-bytes", "5q"}},
		{name: "bad choice", args: []string{"thread-create", "#ops", "x", "--auto-archive", "5"}},
		// Once internal/cli's argparse fixes landed (stage 0 review): an int converted before its choices, -h in a
		// cluster, --help=value.
		{name: "int choice not a number", args: []string{"read", "#ops", "--limit", "x"}},
		{name: "int choice with a leading zero", args: []string{"read", "#ops", "--limit", "05"}, setup: messages},
		{name: "int choice not a number (minutes)", args: []string{"thread-create", "#ops", "n", "--auto-archive", "x"}},
		{name: "help with a value", args: []string{"--help=foo"}},
		{name: "help in a cluster", args: []string{"guilds", "-hx"}},
		// The PR #314 review's fixes: "--" is no option value, a size past int64.
		{name: "double dash after an option", args: []string{"read", "--guild", "--", "#ops"}},
		{name: "double dash after an option, nothing after", args: []string{"send", "#ops", "hi", "--reply-to", "--"}},
		{name: "size past int64", args: []string{"send", "#ops", "hi", "--max-bytes", "99999999999999999999", "--dry-run"}},
		{name: "size wrapping int64", args: []string{"send", "#ops", "hi", "--max-bytes", "17179869184g", "--dry-run"}},
		{name: "missing token", args: []string{"guilds"}, noToken: true},
		{name: "guilds", args: []string{"guilds"}},
		{name: "guilds json flag last", args: []string{"guilds", "--json"}},
		{name: "channels tree", args: []string{"channels", "--guild", "Gamma"}, setup: layout},
		{name: "channels json", args: []string{"--json", "channels", "--guild", "gamma"}, setup: layout},
		{name: "ambiguous name", args: []string{"read", "#general"}},
		{name: "unknown name", args: []string{"read", "#gen"}},
		{name: "read", args: []string{"read", "#ops", "--limit", "5"}, setup: messages},
		{name: "read json", args: []string{"read", "#ops", "--json"}, setup: messages},
		{name: "read json show-url", args: []string{"--json", "read", "#ops", "--show-url", "--after", messageOne}, setup: messages},
		{name: "wait timeout", args: []string{"wait", "#ops", "--after", messageOne, "--timeout", "7s"}},
		{name: "wait match", args: []string{"--json", "wait", "#ops", "--after", messageOne, "--from", "@mallory"}, setup: messages},
		{name: "send dry run", args: []string{"send", "#ops", "hello", "wörld", "--dry-run"}},
		{name: "send dry run json reply", args: []string{"send", "#ops", "hi", "--reply-to", messageOne, "--json", "--dry-run"}},
		{name: "send", args: []string{"send", "#ops", "--file", "-"}, stdin: "from stdin\r\nline two\n"},
		{name: "send too long", args: []string{"send", "#ops", strings.Repeat("é", 2001)}},
		{name: "edit json", args: []string{"--json", "edit", "#ops", messageOne, "new", "text"}},
		{name: "react", args: []string{"react", "#ops", messageOne, "<a:party:123456789012345678>"}},
		{name: "pin with reason", args: []string{"pin", "#ops", messageOne, "--reason", "keep: à jour"}},
		{name: "typing", args: []string{"typing", "#ops"}},
		{name: "refused delete", args: []string{"channel-delete", "#ops"}},
		{name: "refused delete json", args: []string{"--json", "channel-delete", "#ops"}},
		{name: "dry-run delete json", args: []string{"--dry-run", "--json", "channel-delete", "#ops"}},
		{name: "message bulk delete", args: []string{"message-delete", "#ops", messageOne, messageTwo, messageOne, "--yes"}},
		{name: "kick refused", args: []string{"kick", "mallory", "--guild", "Alpha"}},
		{name: "ban dry run", args: []string{"--dry-run", "ban", "<@" + user + ">", "--guild", "Alpha", "--delete-messages", "1d"}},
		{name: "roles", args: []string{"roles", "--guild", "Alpha"}, setup: roles},
		{name: "roles with a non-finite number", args: []string{"roles", "--guild", "Alpha"}, setup: func(s *suite) {
			s.fake.route("GET", "/guilds/"+alpha+"/roles", response{status: 200,
				body: []byte(`[{"id": "` + alpha + `", "name": "@everyone", "position": 0, "permissions": 1e400}]`)})
		}},
		{name: "role edit refused", args: []string{"role-edit", "mods", "--guild", "Alpha", "--color", "#5865f2",
			"--no-hoist", "--grant", "kick_members"}, setup: roles},
		{name: "role move", args: []string{"role-edit", "neutral", "--guild", "Alpha", "--above", "late", "--json"}, setup: roles},
		{name: "role bad color", args: []string{"role-create", "x", "--guild", "Alpha", "--color", "zz"}},
		{name: "unknown permission", args: []string{"role-create", "x", "--guild", "Alpha", "--permissions", "fly"}},
		{name: "channel perms refused", args: []string{"channel-perms", "#ops", "@everyone", "--deny", "send_messages,view_channel"}},
		{name: "channel perms show", args: []string{"channel-perms", "archive", "--guild", "Gamma", "--show"}, setup: layout},
		{name: "channel perms show json", args: []string{"--json", "channel-perms", "#rules", "--guild", "Gamma", "--show"}, setup: layout},
		{name: "channel move", args: []string{"channel-move", "#digest", "--category", "archive"}, setup: layout},
		{name: "channel move refused", args: []string{"channel-move", "#rules", "--category", "archive", "--first", "--sync-perms"}, setup: layout},
		{name: "channel move dry run json", args: []string{"--dry-run", "--json", "channel-move", "archive", "--first"}, setup: layout},
		{name: "channel move nothing", args: []string{"channel-move", "#room", "--first"}, setup: layout},
		{name: "layout", args: []string{"layout", "--guild", "Gamma"}, setup: layout},
		{name: "layout apply refused", args: []string{"layout-apply", layoutFile}, setup: func(s *suite) {
			ids := s.layoutGuild(0)
			os.WriteFile(layoutFile, []byte(`{"guild": {"id": "`+gamma+`"}, "top": [], "categories": [
				{"id": "`+ids["archive"]+`", "sync_permissions": true, "channels": [{"id": "`+ids["rules"]+`"}, "#old"]},
				"info", {"name": "ops", "channels": [{"name": "room"}]}]}`), 0o600)
		}},
		{name: "layout apply bad", args: []string{"layout-apply", layoutFile, "--guild", "Gamma"}, setup: func(s *suite) {
			s.layoutGuild(0)
			os.WriteFile(layoutFile, []byte(`{"categories": [{"channels": [{"type": "text"}]}]}`), 0o600)
		}},
		{name: "layout apply missing file", args: []string{"layout-apply", filepath.Join(home, "nope.json")}},
		{name: "threads", args: []string{"threads"}, setup: threads},
		{name: "threads json", args: []string{"--json", "threads", "#ops"}, setup: threads},
		{name: "thread create dry run", args: []string{"--dry-run", "thread-create", "#ops", "it's here", "--private"}},
		{name: "webhooks", args: []string{"webhooks", "--guild", "Alpha"}, setup: webhooks},
		{name: "webhooks json show url", args: []string{"--json", "webhooks", "#ops", "--show-url"}, setup: webhooks},
		{name: "webhook reserved name", args: []string{"webhook-create", "#ops", "Discord bot"}},
		{name: "invite dry run", args: []string{"invite", "#ops", "--max-age", "0", "--dry-run"}},
		{name: "attachments dry run json", args: []string{"--json", "--dry-run", "attachments", "#ops", messageOne,
			"--out", out, "--max-bytes", "500"}, setup: attachments},
		{name: "attachments", args: []string{"attachments", "#ops", messageOne, "--out", out, "--type", "image/*",
			"--max-bytes", "1k"}, setup: attachments},
		{name: "attachments caret class", args: []string{"--json", "--dry-run", "attachments", "#ops", messageOne,
			"--out", out, "--type", "[^i]*", "--type", "[!i]*"}, setup: attachments},
		{name: "attachments bad id", args: []string{"attachments", "#ops", "123", "--out", out}},
		{name: "rate limited", args: []string{"guilds"}, setup: func(s *suite) {
			s.fake.route("GET", "/users/@me/guilds", response{status: 429, body: m{"retry_after": 120}})
		}},
		{name: "api error", args: []string{"guilds"}, setup: func(s *suite) {
			s.fake.route("GET", "/users/@me/guilds", response{status: 403, body: m{"message": "Missing Access", "code": 50001,
				"errors": m{"name": m{"_errors": []any{m{"code": "X", "message": "ü"}}}}}})
		}},
		{name: "server error then not json", args: []string{"guilds"}, setup: func(s *suite) {
			s.fake.route("GET", "/users/@me/guilds", response{status: 502}, response{status: 200, body: []byte("<html>")})
		}},
	}
}

func TestDifferentialAgainstPython(t *testing.T) {
	python := os.Getenv("DISCORD_BOT_PYTHON")
	if python == "" {
		found, err := exec.LookPath("python3")
		if err != nil {
			t.Skip("python3 is absent: no differential check")
		}
		python = found
	}
	lib, err := filepath.Abs(filepath.Join("..", "..", "lib"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(lib, "discord_cli", "cli.py")); err != nil {
		t.Skip("the Python discord_cli package is absent: no differential check")
	}
	t.Setenv("COLUMNS", "80")
	driver := filepath.Join(t.TempDir(), "driver.py")
	if err := os.WriteFile(driver, []byte(pythonDriver), 0o600); err != nil {
		t.Fatal(err)
	}
	home := gokit.Home(t)
	for _, c := range diffCases(home) {
		t.Run(c.name, func(t *testing.T) {
			run := func(side string) (int, string, string, []diffRequest) {
				os.RemoveAll(filepath.Join(home, "out"))
				s := &suite{t: t, fake: newFake(t, nil), clock: &clock{}, home: home}
				if c.setup != nil {
					c.setup(s)
				}
				if side == "go" {
					options := runOptions{noToken: c.noToken, stdin: c.stdin}
					status, stdout, stderr := s.runWith(options, c.args...)
					return status, stdout, stderr, requestsOf(s.fake)
				}
				args, _ := json.Marshal(append([]string{}, c.args...))
				extra := []string{"HOME=" + home, "COLUMNS=80", "DIFF_ARGS=" + string(args)}
				if !c.noToken {
					extra = append(extra, TokenEnv+"="+token)
				}
				command := exec.Command(python, "-I", "-X", "utf8", driver, lib, s.fake.plain.URL)
				command.Env = withoutToken(gokit.Env(t), extra...) // never a caller's token
				command.Stdin = strings.NewReader(c.stdin)
				var stdout, stderr bytes.Buffer
				command.Stdout, command.Stderr = &stdout, &stderr
				err := command.Run()
				status := 0
				if exit, isExit := err.(*exec.ExitError); isExit {
					status = exit.ExitCode()
				} else if err != nil {
					t.Fatalf("python: %v", err)
				}
				return status, stdout.String(), stderr.String(), requestsOf(s.fake)
			}
			pyCode, pyOut, pyErr, pyRequests := run("python")
			goCode, goOut, goErr, goRequests := run("go")
			if pyCode != goCode || pyOut != goOut || pyErr != goErr {
				t.Errorf("%q differs\npython exit %d\nstdout %q\nstderr %q\ngo     exit %d\nstdout %q\nstderr %q", c.args,
					pyCode, pyOut, pyErr, goCode, goOut, goErr)
			}
			if !reflect.DeepEqual(pyRequests, goRequests) {
				t.Errorf("%q: requests differ\npython %+v\ngo     %+v", c.args, pyRequests, goRequests)
			}
		})
	}
}
