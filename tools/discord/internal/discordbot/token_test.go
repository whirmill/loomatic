package discordbot

// Token handling, confirmation and dry run, send (the former Python suite test_discord_cli.py, one test each).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingTokenExitsWithAHintAndSendsNothing(t *testing.T) {
	s := newSuite(t)
	status, _, stderr := s.runWith(runOptions{noToken: true}, "guilds")
	code(t, status, 2, stderr)
	contains(t, stderr, "DISCORD_BOT_TOKEN is not set")
	contains(t, stderr, "~/.config/zsh/secrets.zsh")
	contains(t, stderr, "ZSH_SECRETS_CONFIG_LOADED") // both remedies: add the line, or open a new shell
	contains(t, stderr, "open a new shell")
	equal(t, len(s.fake.all()), 0, "requests")
	status, stdout, _ := s.runWith(runOptions{noToken: true}, "--help") // help needs no token
	code(t, status, 0)
	contains(t, stdout, "--dry-run")
}

func TestTokenIsSentOnlyInTheHeaderAndMaskedInEveryError(t *testing.T) {
	s := newSuite(t)
	status, stdout, stderr := s.run("guilds")
	code(t, status, 0, stderr)
	first := s.fake.all()[0]
	equal(t, first.Headers.Get("Authorization"), "Bot "+token)
	if !regexpMatch(`^DiscordBot \(https://[^ ,]+, \d+\.\d+\.\d+\)$`, first.Headers.Get("User-Agent")) {
		t.Errorf("User-Agent %q", first.Headers.Get("User-Agent"))
	}
	lacks(t, stdout, token)
	// An API error that echoes the token, and a transport failure carrying it.
	s.fake.route("GET", "/users/@me/guilds", response{status: 401, body: m{"message": "bad token " + token, "code": 0}})
	status, stdout, stderr = s.run("guilds")
	code(t, status, 1)
	lacks(t, stdout+stderr, token)
	contains(t, stderr, "***")
	contains(t, stderr, "token invalid or revoked")

	boom := func(context.Context, string, string, map[string]string, []byte) (int, map[string]string, []byte, error) {
		return 0, nil, nil, fmt.Errorf("socket closed while sending Authorization: Bot %s", token)
	}
	var out, errOut bytes.Buffer
	status = Main([]string{"guilds"}, Deps{Environ: func(name string) (string, bool) {
		value, found := map[string]string{"HOME": s.home, TokenEnv: token}[name]
		return value, found
	}, Transport: boom, Fetch: HTTPFetch(s.fake.client), Sleep: s.clock.sleep, Clock: s.clock.time,
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut})
	code(t, status, 1)
	lacks(t, out.String()+errOut.String(), token)
	lacks(t, errOut.String(), "goroutine") // no stack trace
	contains(t, errOut.String(), "unexpected")
}

func TestTokenFallsBackToALiteralLineOfSecretsZsh(t *testing.T) {
	s := newSuite(t)
	fileToken := "MTIz.from-the-file.SECRET-99"
	s.writeSecrets("[[ -n \"${ZSH_SECRETS_CONFIG_LOADED:-}\" ]] && return\n" +
		"export DISCORD_BOT_TOKEN=\"\"\nexport OTHER='x'\n  export DISCORD_BOT_TOKEN='" + fileToken + "'  # bot\n")
	status, stdout, stderr := s.runWith(runOptions{noToken: true}, "guilds")
	code(t, status, 0, stderr)
	equal(t, s.fake.all()[0].Headers.Get("Authorization"), "Bot "+fileToken)
	lacks(t, stdout+stderr, fileToken)
	// The environment wins over the file.
	s.fake.clear()
	status, _, _ = s.run("guilds")
	code(t, status, 0)
	equal(t, s.fake.all()[0].Headers.Get("Authorization"), "Bot "+token)
	// A token read from the file is masked like one from the environment.
	s.fake.route("GET", "/users/@me/guilds", response{status: 401, body: m{"message": "bad token " + fileToken, "code": 0}})
	status, stdout, stderr = s.runWith(runOptions{noToken: true}, "guilds")
	code(t, status, 1)
	lacks(t, stdout+stderr, fileToken)
	contains(t, stderr, "***")
	// Non-literal values are never used (nor run); the last export line decides, as in the shell.
	for _, value := range []string{`"$(cat ~/.token)"`, `"${DISCORD_TOKEN}"`, `'$(pass discord)'`, "\"`cat t`\"", "$TOKEN",
		"'" + fileToken + "'\nexport DISCORD_BOT_TOKEN=\"$(security find-generic-password)\""} {
		s.writeSecrets("export DISCORD_BOT_TOKEN=" + value + "\n")
		s.fake.clear()
		status, _, stderr := s.runWith(runOptions{noToken: true}, "guilds")
		code(t, status, 2, value)
		contains(t, stderr, "is not set", value)
		equal(t, len(s.fake.all()), 0, value)
	}
	s.writeSecrets("export DISCORD_BOT_TOKEN=\"" + fileToken + "\"\n")
	s.fake.route("GET", "/users/@me/guilds", ok(guildsFixture()))
	status, _, _ = s.runWith(runOptions{noToken: true}, "guilds")
	code(t, status, 0)
}

func TestDestructiveCommandsRefuseWithoutYesAndPrintTheChange(t *testing.T) {
	s := newSuite(t)
	for _, args := range [][]string{{"channel-delete", "#ops"}, {"kick", "mallory", "--guild", "Alpha"},
		{"ban", "mallory", "--guild", "Alpha"}, {"message-delete", "#ops", messageOne, messageTwo},
		{"channel-perms", "#ops", "@everyone", "--deny", "send_messages"},
		{"timeout", "mallory", "--guild", "Alpha", "--duration", "1h"}} {
		s.fake.clear()
		status, stdout, _ := s.run(args...)
		code(t, status, 4, stdout)
		contains(t, stdout, "refused: this would", args)
		contains(t, stdout, "re-run with --yes", args)
		equal(t, s.fake.mutations(), []string(nil), args)
	}
	_, stdout, _ := s.run("channel-delete", "#ops")
	contains(t, stdout, "DELETE channel #ops ("+ops+")")
	_, stdout, _ = s.run("channel-perms", "#ops", "@everyone", "--deny", "send_messages")
	contains(t, stdout, "deny none -> send_messages")
	// With --yes the change happens, with its audit-log reason.
	s.fake.clear()
	status, stdout, _ := s.run("channel-delete", "#ops", "--yes", "--reason", "cleanup après test")
	code(t, status, 0, stdout)
	equal(t, s.fake.mutations(), []string{"DELETE /channels/" + ops})
	equal(t, unquote(s.fake.last().Headers.Get("X-Audit-Log-Reason")), "cleanup après test")
	s.fake.clear()
	status, _, _ = s.run("--yes", "kick", "mallory", "--guild", "Alpha") // global flag before the command
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string{"DELETE /guilds/" + alpha + "/members/" + user})
}

func TestDryRunSendsNoChange(t *testing.T) {
	s := newSuite(t)
	status, stdout, _ := s.run("send", "#ops", "hello", "there", "--dry-run")
	code(t, status, 0)
	contains(t, stdout, "dry run: would send a message to #ops ("+ops+")")
	contains(t, stdout, `"content": "hello there"`)
	status, stdout, _ = s.run("--dry-run", "--json", "channel-delete", "#ops") // no --yes needed to preview
	code(t, status, 0)
	plan := jsonValue(t, stdout).(map[string]any)
	equal(t, plan["method"], "DELETE")
	equal(t, plan["dry_run"], true)
	equal(t, s.fake.mutations(), []string(nil))
	lacks(t, stdout, token)
}

func TestSendRepliesAndRefusesOversizedMessages(t *testing.T) {
	s := newSuite(t)
	status, stdout, _ := s.runWith(runOptions{stdin: "from stdin\n"}, "send", "#ops", "--file", "-", "--reply-to", messageX9)
	code(t, status, 0, stdout)
	body := s.fake.last().Body.(map[string]any)
	equal(t, body["content"], "from stdin")
	equal(t, body["message_reference"].(map[string]any)["message_id"], messageX9)
	lacks(t, fmt.Sprint(body["allowed_mentions"].(map[string]any)["parse"]), "everyone")
	s.fake.clear()
	status, _, stderr := s.run("send", "#ops", strings.Repeat("x", 2001))
	code(t, status, 2)
	contains(t, stderr, "Discord allows 2000")
	equal(t, s.fake.mutations(), []string(nil))
	// --file still reads the text from a file; a binary file there points to --attach.
	notes := filepath.Join(s.home, "notes.md")
	os.WriteFile(notes, []byte("from a file\n"), 0o600)
	status, _, _ = s.run("send", "#ops", "--file", notes)
	code(t, status, 0)
	equal(t, s.fake.last().Body.(map[string]any)["content"], "from a file")
	equal(t, len(s.fake.last().Parts), 0)
	pdf := filepath.Join(s.home, "doc.pdf")
	os.WriteFile(pdf, []byte("%PDF-1.7\xff\xfe\x00"), 0o600)
	status, _, stderr = s.run("send", "#ops", "--file", pdf)
	code(t, status, 2)
	contains(t, stderr, "is not UTF-8 text: --file reads the message text; to attach a file use --attach")
	status, _, _ = s.run("send", "#ops", "--file", filepath.Join(s.home, "missing.md"))
	code(t, status, 2)
	status, _, stderr = s.run("send", "#ops")
	code(t, status, 2)
	contains(t, stderr, "or --attach FILE")
}

func TestReactAndUnreactTouchOnlyTheBotsOwnReaction(t *testing.T) {
	s := newSuite(t)
	path := "/channels/" + ops + "/messages/" + messageX9 + "/reactions/%F0%9F%91%80/@me"
	status, stdout, _ := s.run("react", "#ops", messageX9, "👀")
	code(t, status, 0)
	equal(t, s.rawMutations(), []string{"PUT " + path})
	contains(t, stdout, "ok: react 👀 to "+messageX9+" in #ops ("+ops+")")
	status, stdout, _ = s.run("unreact", "#ops", messageX9, "👀")
	code(t, status, 0)
	mutations := s.rawMutations()
	equal(t, mutations[len(mutations)-1], "DELETE "+path)
	contains(t, stdout, "ok: remove the bot's 👀 from "+messageX9+" in #ops ("+ops+")")
	status, _, _ = s.run("unreact", "#ops", messageX9, "<:party:123456789012345678>")
	code(t, status, 0)
	mutations = s.rawMutations()
	equal(t, mutations[len(mutations)-1], "DELETE /channels/"+ops+"/messages/"+messageX9+
		"/reactions/party:123456789012345678/@me")
	s.fake.clear()
	status, stdout, _ = s.run("--dry-run", "unreact", "#ops", messageX9, "👀")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string(nil))
	contains(t, stdout, "  DELETE "+path)
}

// rawMutations are the mutations with each path as sent (percent-encoding kept).
func (s *suite) rawMutations() []string {
	var out []string
	for _, c := range s.fake.all() {
		if c.Method != "GET" {
			raw := strings.TrimPrefix(strings.SplitN(strings.TrimPrefix(c.URL, "https://discord.com"), "?", 2)[0], "/api/v10")
			out = append(out, c.Method+" "+raw)
		}
	}
	return out
}

func TestTypingOnceAndDryRun(t *testing.T) {
	s := newSuite(t)
	status, stdout, _ := s.run("typing", "#ops")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string{"POST /channels/" + ops + "/typing"})
	contains(t, stdout, "typing in #ops ("+ops+")")
	equal(t, len(s.clock.sleeps), 0)
	s.fake.clear()
	status, stdout, _ = s.run("--dry-run", "typing", "#ops", "--for", "5m")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string(nil))
	contains(t, stdout, "dry run: would show the bot typing in #ops ("+ops+") for up to 300 s")
	s.fake.clear()
	status, _, stderr := s.run("typing", "#ops", "--for", "16m")
	code(t, status, 2)
	contains(t, stderr, "--for is at most 15m")
	equal(t, len(s.fake.all()), 0, "a bad duration is refused before any request")
}

func opsWithLastMessage() m {
	channel := channelsFixture()[alpha][0].(m)
	channel["last_message_id"] = messageOne
	return channel
}

func TestTypingForRefreshesUntilTheDurationEnds(t *testing.T) {
	s := newSuite(t)
	s.fake.route("GET", "/channels/"+ops, ok(opsWithLastMessage()))
	other := m{"id": messageTwo, "author": m{"id": user, "username": "mallory"}}
	s.fake.route("GET", "/channels/"+ops+"/messages", ok([]any{other}), ok([]any{}))
	status, stdout, _ := s.run("--json", "typing", ops, "--for", "30s")
	code(t, status, 0, stdout)
	equal(t, jsonValue(t, stdout), jsonValue(t, `{"channel_id": "`+ops+`", "seconds": 30, "ended": "timeout", "message_id": null}`))
	equal(t, s.clock.sleeps, []float64{8, 8, 8, 6})
	equal(t, s.fake.mutations(), []string{"POST /channels/" + ops + "/typing", "POST /channels/" + ops + "/typing",
		"POST /channels/" + ops + "/typing", "POST /channels/" + ops + "/typing"}) // none at the deadline
	var polls []string
	for _, c := range s.fake.all() {
		if c.Path == "/channels/"+ops+"/messages" {
			polls = append(polls, c.Query["after"])
		}
	}
	equal(t, polls, []string{messageOne, messageTwo, messageTwo, messageTwo}) // others' messages move on
}

func TestTypingForStopsWhenTheBotPosts(t *testing.T) {
	s := newSuite(t)
	s.fake.route("GET", "/channels/"+ops, ok(opsWithLastMessage()))
	mine := m{"id": "400000000000000003", "author": m{"id": bot, "username": "bot"}}
	s.fake.route("GET", "/channels/"+ops+"/messages", ok([]any{}), ok([]any{mine}))
	status, stdout, _ := s.run("typing", ops, "--for", "10m")
	code(t, status, 0, stdout)
	contains(t, stdout, "stopped typing in #ops ("+ops+") after 16 s: the bot posted 400000000000000003")
	equal(t, s.fake.mutations(), []string{"POST /channels/" + ops + "/typing", "POST /channels/" + ops + "/typing"})
}

func TestJSONOutputIsMachineReadable(t *testing.T) {
	s := newSuite(t)
	status, stdout, _ := s.run("guilds", "--json")
	code(t, status, 0)
	var guilds []map[string]any
	if err := json.Unmarshal([]byte(stdout), &guilds); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range guilds {
		names = append(names, g["name"].(string))
	}
	equal(t, names, []string{"Alpha", "Beta", "Gamma"})
	// The command's source names it as managed by loomatic, as the Python launcher's header did.
	source, err := os.ReadFile(filepath.Join("..", "..", "cmd", "discord-bot", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(source), "Managed by loomatic")
}

// Without HOME the token file is the account home's; with no account home either there is no token, never a
// .config/zsh/secrets.zsh relative to the working directory.
func TestTokenFileNeedsAHome(t *testing.T) {
	work := t.TempDir()
	secrets := filepath.Join(work, filepath.FromSlash(SecretsFile))
	os.MkdirAll(filepath.Dir(secrets), 0o700)
	os.WriteFile(secrets, []byte("export DISCORD_BOT_TOKEN='MTIz.relative.SECRET'\n"), 0o600)
	t.Chdir(work)
	previous := accountHome
	t.Cleanup(func() { accountHome = previous })
	accountHome = func() (string, error) { return "", errors.New("user: unknown userid 4242") }
	equal(t, TokenFromSecrets(""), "", "no home: the working directory's file is not read")
	accountHome = func() (string, error) { return work, nil }
	equal(t, TokenFromSecrets(""), "MTIz.relative.SECRET", "the account home's file")
}
