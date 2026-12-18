package discordbot

// Name resolution, rate limits, wait, webhooks, roles, threads and system messages
// (the former Python suite test_discord_cli.py, one test each).

import (
	"strings"
	"testing"
)

func (s *suite) paths() []string {
	var out []string
	for _, c := range s.fake.all() {
		out = append(out, c.Path)
	}
	return out
}

func TestAnAmbiguousChannelNameNeedsGuildAndIsNeverGuessed(t *testing.T) {
	s := newSuite(t)
	status, _, stderr := s.run("read", "#general")
	code(t, status, 2)
	contains(t, stderr, "matches 2 channels; pass --guild")
	contains(t, stderr, "in Alpha ("+generalA+")")
	contains(t, stderr, "in Beta ("+generalB+")")
	lacks(t, strings.Join(s.paths(), " "), "/messages")
	s.fake.route("GET", "/channels/"+generalB+"/messages", ok([]any{}))
	status, _, _ = s.run("read", "#general", "--guild", "beta")
	code(t, status, 0)
	equal(t, s.fake.last().Path, "/channels/"+generalB+"/messages")
	// An id or <#id> needs no name lookup; an unknown name is an error.
	s.fake.route("GET", "/channels/"+random+"/messages", ok([]any{}))
	status, _, _ = s.run("read", "<#"+random+">")
	code(t, status, 0)
	status, _, stderr = s.run("read", "#nope")
	code(t, status, 2)
	contains(t, stderr, "no channel #nope")
	_, _, stderr = s.run("read", "#gen")
	contains(t, stderr, "similar: #general in Alpha") // a part of a name: suggested only
	// A guild-scoped command with 3 servers needs --guild.
	status, _, stderr = s.run("roles")
	code(t, status, 2)
	contains(t, stderr, "pass --guild")
}

func TestAnEmojiPrefixedNameResolvesOnlyWhenItIsTheSingleMatch(t *testing.T) {
	chat, chatThread := "200000000000000005", "700000000000000009"
	channels := channelsFixture()
	channels[gamma] = append(channels[gamma], m{"id": chat, "name": "💬chat", "type": 0, "guild_id": gamma})
	channels[alpha] = append(channels[alpha], m{"id": "200000000000000006", "name": "📣 news", "type": 0, "guild_id": alpha})
	s := newSuite(t)
	s.fake = newFake(t, channels)
	for _, guild := range []string{alpha, beta, gamma} {
		s.fake.route("GET", "/guilds/"+guild+"/threads/active", ok(m{"threads": []any{}}))
	}
	s.fake.route("GET", "/channels/"+chat+"/messages", ok([]any{}))
	status, _, stderr := s.run("read", "#chat")
	code(t, status, 0, stderr)
	contains(t, stderr, "resolved #chat to #💬chat ("+chat+") in Gamma")
	equal(t, s.fake.last().Path, "/channels/"+chat+"/messages")
	// An exact name wins without a note; an emoji-prefixed name typed in full matches too.
	s.fake.route("GET", "/channels/"+ops+"/messages", ok([]any{}))
	status, _, stderr = s.run("read", "#ops")
	equal(t, []any{status, stderr}, []any{0, ""})
	status, _, _ = s.run("read", "#💬chat")
	code(t, status, 0)
	// Several stripped matches (here a channel and an active thread) are an error listing them, never a pick.
	s.fake.route("GET", "/guilds/"+alpha+"/threads/active", ok(m{"threads": []any{
		m{"id": chatThread, "name": "🧵chat", "type": 11, "parent_id": ops, "guild_id": alpha}}}))
	s.fake.clear()
	status, _, stderr = s.run("send", "#chat", "hi")
	code(t, status, 2)
	contains(t, stderr, "matches 2 names once emoji and symbols are ignored")
	contains(t, stderr, "#💬chat in Gamma ("+chat+")")
	contains(t, stderr, "#🧵chat in Alpha ("+chatThread+")")
	equal(t, s.fake.mutations(), []string(nil))
	// --guild narrows it to one; the thread fallback resolves the same way.
	s.fake.route("GET", "/channels/"+chatThread+"/messages", ok([]any{}))
	status, _, stderr = s.run("read", "#chat", "--guild", "Alpha")
	code(t, status, 0, stderr)
	contains(t, stderr, "resolved #chat to #🧵chat ("+chatThread+") in Alpha")
	s.fake.route("GET", "/channels/200000000000000006/messages", ok([]any{}))
	status, _, _ = s.run("read", "#news") // "📣 news": symbols and spaces stripped
	code(t, status, 0)
}

func Test429IsRetriedAfterRetryAfterAndGivesUpWhenBounded(t *testing.T) {
	s := newSuite(t)
	s.fake.route("GET", "/users/@me/guilds", response{status: 429, body: m{"retry_after": 1.5, "global": false}},
		ok(guildsFixture()))
	status, stdout, _ := s.run("guilds")
	code(t, status, 0, stdout)
	equal(t, s.clock.sleeps, []float64{1.5})
	contains(t, stdout, "Alpha")
	s.fake.route("GET", "/users/@me/guilds", response{status: 429, headers: map[string]string{"retry-after": "2"}, body: []byte{}})
	s.clock.sleeps = nil
	status, _, stderr := s.run("guilds")
	code(t, status, 1)
	contains(t, stderr, "rate limited")
	equal(t, s.clock.sleeps, []float64{2, 2, 2, 2, 2}) // MAX_RATE_LIMIT_RETRIES
	s.fake.route("GET", "/users/@me/guilds", response{status: 429, body: m{"retry_after": 3600}})
	s.clock.sleeps = nil
	status, _, _ = s.run("guilds")
	code(t, status, 1)
	equal(t, len(s.clock.sleeps), 0) // never sleeps an hour
}

func TestAnExhaustedBucketWaitsForItsResetBeforeTheNextRequest(t *testing.T) {
	s := newSuite(t)
	exhausted := map[string]string{"x-ratelimit-bucket": "abc", "x-ratelimit-remaining": "0", "x-ratelimit-reset-after": "2.5"}
	s.fake.route("GET", "/channels/"+ops+"/messages", response{status: 200, headers: exhausted, body: []any{}})
	status, _, _ := s.run("--json", "wait", "#ops", "--after", messageOne, "--timeout", "3s")
	code(t, status, 3)
	// Backoff sleeps 2 s, then the next poll waits the bucket out to its reset at 2.5 s.
	equal(t, s.clock.sleeps[:2], []float64{2, 0.5})
}

func TestWaitBacksOffAndTimesOut(t *testing.T) {
	s := newSuite(t)
	s.fake.route("GET", "/channels/"+ops+"/messages", ok([]any{}))
	status, stdout, stderr := s.run("wait", "#ops", "--after", messageOne, "--timeout", "20s")
	code(t, status, 3)
	contains(t, stderr, "no matching message")
	equal(t, stdout, "")
	equal(t, s.clock.sleeps, []float64{2, 3, 4.5, 6.75, 3.75})
	if s.clock.now > 20 {
		t.Errorf("waited %v s past the timeout", s.clock.now)
	}
	var polls []call
	for _, c := range s.fake.all() {
		if c.Path == "/channels/"+ops+"/messages" {
			polls = append(polls, c)
		}
	}
	equal(t, len(polls), 6)
	for _, p := range polls {
		equal(t, p.Query["after"], messageOne)
	}
}

func TestWaitSkipsItsOwnAndOtherAuthorsAndEndsAtTheFirstMatch(t *testing.T) {
	s := newSuite(t)
	own := m{"id": messageTwo, "author": m{"id": bot, "username": "bot"}, "content": "question?"}
	other := m{"id": "400000000000000003", "author": m{"id": "300000000000000009", "username": "bob"}, "content": "not me"}
	reply := m{"id": "400000000000000004", "author": m{"id": user, "username": "mallory", "global_name": "Mallory"},
		"content": "the answer", "timestamp": "2026-11-27T10:00:00+00:00"}
	s.fake.route("GET", "/channels/"+ops+"/messages", ok([]any{own}), ok([]any{other}), ok([]any{reply}))
	status, stdout, _ := s.run("wait", "#ops", "--after", messageOne, "--from", "Mallory")
	code(t, status, 0, stdout)
	contains(t, stdout, "the answer")
	lacks(t, stdout, "not me")
	var polls []string
	for _, c := range s.fake.all() {
		if c.Path == "/channels/"+ops+"/messages" {
			polls = append(polls, c.Query["after"])
		}
	}
	equal(t, polls, []string{messageOne, messageTwo, "400000000000000003"}) // the cursor advances
}

func TestWebhooksHideTheirURLUnlessAskedAndDeleteNeedsYes(t *testing.T) {
	s := newSuite(t)
	hookToken := "WEBHOOK-SECRET-token-77"
	hook := m{"id": webhookID, "type": 1, "name": "ci", "channel_id": ops, "guild_id": alpha, "token": hookToken,
		"url": "https://discord.com/api/webhooks/" + webhookID + "/" + hookToken, "user": m{"id": bot, "username": "bot"}}
	s.fake.route("GET", "/guilds/"+alpha+"/webhooks", ok([]any{hook}))
	s.fake.route("GET", "/channels/"+ops+"/webhooks", ok([]any{hook}))
	s.fake.route("GET", "/webhooks/"+webhookID, ok(hook))
	s.fake.route("POST", "/channels/"+ops+"/webhooks", ok(hook))
	for _, args := range [][]string{{"webhooks", "--guild", "Alpha"}, {"--json", "webhooks", "#ops"},
		{"webhook-create", "#ops", "ci"}, {"--json", "webhook-create", "#ops", "ci"}} {
		status, stdout, stderr := s.run(args...)
		code(t, status, 0, stderr)
		lacks(t, stdout+stderr, hookToken, args)
		contains(t, stdout, webhookID, args)
	}
	_, stdout, _ := s.run("webhooks", "#ops", "--show-url")
	contains(t, stdout, "url: https://discord.com/api/webhooks/"+webhookID+"/"+hookToken)
	_, stdout, _ = s.run("webhook-create", "#ops", "ci", "--show-url")
	contains(t, stdout, hookToken)
	// Create sends only the name; a reserved name is refused before any request.
	var posts []any
	for _, c := range s.fake.all() {
		if c.Method == "POST" {
			posts = append(posts, c.Body)
		}
	}
	equal(t, posts[len(posts)-1], jsonValue(t, `{"name": "ci"}`))
	s.fake.clear()
	status, _, _ := s.run("webhook-create", "#ops", "my discord hook")
	code(t, status, 2)
	equal(t, s.fake.mutations(), []string(nil))
	status, _, _ = s.run("--dry-run", "webhook-create", "#ops", "ci")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string(nil))
	// Delete by name within --guild, refused without --yes.
	status, stdout, _ = s.run("webhook-delete", "ci", "--guild", "Alpha")
	code(t, status, 4)
	contains(t, stdout, "DELETE webhook 'ci' ("+webhookID+")")
	lacks(t, stdout, hookToken)
	equal(t, s.fake.mutations(), []string(nil))
	status, _, _ = s.run("webhook-delete", webhookID, "--yes")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string{"DELETE /webhooks/" + webhookID})
}

func TestRolesAreCreatedEditedAssignedAndDeletedWithTheirGates(t *testing.T) {
	s := newSuite(t)
	role := m{"id": "600000000000000001", "name": "mods", "permissions": "8192", "color": 0, "hoist": false,
		"mentionable": false, "position": 3}
	s.fake.route("GET", "/guilds/"+alpha+"/roles", ok([]any{role}))
	// A role without permissions is created at once; granting permissions needs --yes.
	status, _, _ := s.run("role-create", "helpers", "--guild", "Alpha")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string{"POST /guilds/" + alpha + "/roles"})
	s.fake.clear()
	status, _, _ = s.run("role-create", "admins", "--guild", "Alpha", "--permissions", "administrator")
	code(t, status, 4)
	equal(t, s.fake.mutations(), []string(nil))
	// Cosmetic edits apply directly; a permission change shows before -> after and needs --yes.
	status, _, _ = s.run("role-edit", "mods", "--guild", "Alpha", "--name", "moderators", "--hoist")
	code(t, status, 0)
	equal(t, s.fake.last().Body, jsonValue(t, `{"name": "moderators", "hoist": true}`))
	s.fake.clear()
	status, stdout, _ := s.run("role-edit", "mods", "--guild", "Alpha", "--grant", "kick_members", "--revoke", "manage_messages")
	code(t, status, 4)
	contains(t, stdout, "permissions manage_messages -> kick_members")
	equal(t, s.fake.mutations(), []string(nil))
	status, _, _ = s.run("role-edit", "mods", "--guild", "Alpha", "--grant", "kick_members", "--yes")
	code(t, status, 0)
	equal(t, s.fake.last().Body, jsonValue(t, `{"permissions": "8194"}`))
	status, _, _ = s.run("role-edit", "mods", "--guild", "Alpha", "--position", "5", "--name", "x")
	code(t, status, 2)
	status, _, _ = s.run("role-edit", "mods", "--guild", "Alpha") // nothing to change
	code(t, status, 2)
	// A move renumbers every role whose place changes (a lone entry lets Discord's ties decide).
	moved := m{}
	for k, v := range role {
		moved[k] = v
	}
	moved["position"] = 4
	stack := []any{m{"id": alpha, "name": "@everyone", "position": 0, "permissions": "0"},
		m{"id": "600000000000000005", "name": "neutral", "position": 1, "permissions": "0"},
		m{"id": "600000000000000004", "name": "late", "position": 2, "permissions": "0"},
		m{"id": "600000000000000003", "name": "pax", "position": 3, "permissions": "0"}, moved}
	s.fake.route("GET", "/guilds/"+alpha+"/roles", ok(stack))
	s.fake.clear()
	status, stdout, _ = s.run("role-edit", "neutral", "--guild", "Alpha", "--above", "late")
	code(t, status, 4)
	contains(t, stdout, "from position 1 to 2, above late and below pax (2 roles renumbered)")
	status, _, _ = s.run("role-edit", "neutral", "--guild", "Alpha", "--above", "late", "--yes")
	code(t, status, 0)
	equal(t, s.fake.last().Body, jsonValue(t, `[{"id": "600000000000000004", "position": 1},
		{"id": "600000000000000005", "position": 2}]`))
	status, _, _ = s.run("role-edit", "neutral", "--guild", "Alpha", "--position", "9", "--yes")
	code(t, status, 0)
	equal(t, s.fake.last().Body, jsonValue(t, `[{"id": "600000000000000004", "position": 1},
		{"id": "600000000000000003", "position": 2}, {"id": "600000000000000001", "position": 3},
		{"id": "600000000000000005", "position": 4}]`))
	s.fake.clear()
	status, stdout, _ = s.run("role-edit", "pax", "--guild", "Alpha", "--below", "mods", "--yes")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string(nil))
	contains(t, stdout, "already there")
	status, _, stderr := s.run("role-edit", "pax", "--above", "pax", "--guild", "Alpha", "--yes")
	code(t, status, 2)
	contains(t, stderr, "above or below itself")
	status, _, _ = s.run("role-edit", "pax", "--above", "late", "--position", "2", "--guild", "Alpha") // exclusive
	code(t, status, 2)
	s.fake.route("GET", "/guilds/"+alpha+"/roles", ok([]any{role}))
	// Assigning, removing and deleting need --yes.
	s.fake.clear()
	for _, args := range [][]string{{"role-add", "mallory", "mods"}, {"role-remove", "mallory", "mods"}, {"role-delete", "mods"}} {
		status, _, _ = s.run(append(args, "--guild", "Alpha")...)
		code(t, status, 4)
	}
	equal(t, s.fake.mutations(), []string(nil))
	status, _, _ = s.run("role-add", "mallory", "mods", "--guild", "Alpha", "--yes")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string{"PUT /guilds/" + alpha + "/members/" + user + "/roles/600000000000000001"})
}

func TestThreadsAreListedCreatedAndUsableAsTargets(t *testing.T) {
	s := newSuite(t)
	thread := m{"id": threadID, "name": "daily-standup", "type": 11, "parent_id": ops, "guild_id": alpha,
		"message_count": 4, "thread_metadata": m{"archived": false}}
	other := m{}
	for k, v := range thread {
		other[k] = v
	}
	other["id"], other["name"], other["parent_id"] = otherThread, "elsewhere", generalA
	s.fake.route("GET", "/guilds/"+alpha+"/threads/active", ok(m{"threads": []any{thread, other}, "members": []any{}}))
	for _, guild := range []string{beta, gamma} {
		s.fake.route("GET", "/guilds/"+guild+"/threads/active", ok(m{"threads": []any{}, "members": []any{}}))
	}
	s.fake.route("GET", "/channels/"+threadID, ok(thread))
	// threads of one channel: only its own, with the parent's name.
	status, stdout, _ := s.run("--json", "threads", "#ops")
	code(t, status, 0, stdout)
	var pairs []string
	for _, entry := range jsonValue(t, stdout).([]any) {
		pairs = append(pairs, entry.(map[string]any)["id"].(string)+" "+entry.(map[string]any)["parent"].(string))
	}
	equal(t, pairs, []string{threadID + " ops"})
	_, stdout, _ = s.run("threads")
	contains(t, stdout, threadID+"  daily-standup  in #ops  public thread  4 msgs")
	contains(t, stdout, "elsewhere")
	// Started on a message, and as a public thread in a channel; --dry-run sends nothing.
	s.fake.route("POST", "/channels/"+ops+"/messages/"+messageOne+"/threads", response{status: 201, body: thread})
	status, stdout, _ = s.run("thread-create", "#ops", "daily-standup", "--message", messageOne, "--auto-archive", "1440")
	code(t, status, 0, stdout)
	contains(t, stdout, "created thread "+threadID)
	equal(t, s.fake.last().Body, jsonValue(t, `{"name": "daily-standup", "auto_archive_duration": 1440}`))
	s.fake.route("POST", "/channels/"+ops+"/threads", response{status: 201, body: thread})
	_, stdout, _ = s.run("--json", "thread-create", "#ops", "notes")
	equal(t, jsonValue(t, stdout).(map[string]any)["id"], threadID)
	equal(t, s.fake.last().Body, jsonValue(t, `{"name": "notes", "type": 11}`))
	s.fake.clear()
	status, _, _ = s.run("--dry-run", "thread-create", "#ops", "notes", "--message", messageOne)
	code(t, status, 0)
	status, _, _ = s.run("thread-create", "#ops", "x", "--private", "--message", messageOne)
	code(t, status, 2)
	equal(t, s.fake.mutations(), []string(nil))
	// A thread id, or an active thread's name, is a target like a channel.
	s.fake.route("GET", "/channels/"+threadID+"/messages", ok([]any{}))
	status, _, _ = s.run("send", threadID, "in the thread")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string{"POST /channels/" + threadID + "/messages"})
	status, _, _ = s.run("read", "#daily-standup")
	code(t, status, 0)
	equal(t, s.fake.last().Path, "/channels/"+threadID+"/messages")
	status, _, _ = s.run("thread-create", threadID, "nested") // a thread in a thread
	code(t, status, 2)
	// A 403 names the thread permission.
	s.fake.route("POST", "/channels/"+threadID+"/messages", response{status: 403, body: m{"message": "Missing Permissions", "code": 50013}})
	status, _, stderr := s.run("send", threadID, "again")
	code(t, status, 1)
	contains(t, stderr, "Send Messages in Threads")
}

func TestSystemMessagesAreLabelled(t *testing.T) {
	pin := func(kind int) object {
		return newObject("id", "400000000000000005", "type", kind, "content", "", "author",
			newObject("id", bot, "username", "bot"), "message_reference", newObject("message_id", "400000000000000004"))
	}
	contains(t, formatMessage(pin(6)), "bot: (pinned a message) [reply to 400000000000000004]")
	contains(t, formatMessage(pin(99)), "(system message type 99)")
	contains(t, formatMessage(pin(21)), "(thread starter message)")
}
