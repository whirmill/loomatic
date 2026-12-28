package discordbot

// loomcord watch and ack (#615), on the fake Discord and the fake clock: no request leaves the machine.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

const (
	owner, stranger    = "300000000000000007", "300000000000000009"
	botRole, otherRole = "600000000000000001", "600000000000000002"
	opsMessages        = "/channels/" + ops + "/messages"
	unauthorized       = `{"message": "401: Unauthorized", "code": 0}`
	watchStart         = "400000000000000000"
	eyes, tick         = "👀", "✅" // the fake sees request paths decoded
)

// msg is a message of #ops by author; extra fields are merged in.
func msg(id, author string, extra m) m {
	out := m{"id": id, "channel_id": ops, "author": m{"id": author, "username": "user-" + author[len(author)-2:]},
		"content": "text of " + id, "timestamp": "2026-12-28T10:00:00+00:00", "mentions": []any{},
		"mention_roles": []any{}, "attachments": []any{}}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func mentioning(ids ...string) m {
	users := []any{}
	for _, id := range ids {
		users = append(users, m{"id": id, "username": "u"})
	}
	return m{"mentions": users}
}

func msgID(n int) string { return fmt.Sprintf("4000000000000%05d", n) }

// history is a channel's messages served as Discord does: after=X gives the oldest `limit` messages newer than X,
// without after the newest `limit`; either way newest first. After stopAfter polls (when set) it answers 401.
type history struct {
	mu        sync.Mutex
	messages  []m
	polls     int
	stopAfter int
}

func (h *history) add(messages ...m) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.messages = append(h.messages, messages...)
}

func bigID(id string) *big.Int {
	value, _ := new(big.Int).SetString(id, 10)
	return value
}

func (h *history) serve(c call) response {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.polls++
	if h.stopAfter > 0 && h.polls > h.stopAfter {
		return response{status: 401, body: []byte(unauthorized)}
	}
	limit, err := strconv.Atoi(c.Query["limit"])
	if err != nil {
		limit = 50
	}
	sorted := slices.Clone(h.messages)
	slices.SortFunc(sorted, func(x, y m) int { return bigID(x["id"].(string)).Cmp(bigID(y["id"].(string))) })
	var page []m
	if after, ok := c.Query["after"]; ok {
		for _, message := range sorted {
			if bigID(message["id"].(string)).Cmp(bigID(after)) > 0 && len(page) < limit {
				page = append(page, message)
			}
		}
	} else {
		page = sorted[max(0, len(sorted)-limit):]
	}
	out := []any{}
	for index := len(page) - 1; index >= 0; index-- {
		out = append(out, page[index])
	}
	return ok(out)
}

func (s *suite) history(messages ...m) *history {
	h := &history{messages: messages}
	s.fake.handle("GET", opsMessages, h.serve)
	return h
}

func (s *suite) cursorPath() string { return filepath.Join(s.home, "watch.cursor") }

func (s *suite) cursor() string {
	s.t.Helper()
	data, err := os.ReadFile(s.cursorPath())
	if err != nil {
		return "missing: " + err.Error()
	}
	return string(data)
}

func cursorLine(channel, after string) string {
	return `{"channel_id": "` + channel + `", "after": "` + after + `"}` + "\n"
}

// lines are stdout's JSON lines, parsed.
func lines(t *testing.T, stdout string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(stdout, "\n"), "\n") {
		if line == "" {
			continue
		}
		value, isObject := jsonValue(t, line).(map[string]any)
		if !isObject {
			t.Fatalf("not a JSON object line: %s", line)
		}
		out = append(out, value)
	}
	return out
}

func ids(records []map[string]any) []string {
	out := []string{}
	for _, record := range records {
		out = append(out, record["id"].(string))
	}
	return out
}

// polls are the after= of each message poll (the start's limit=1 read has none).
func (s *suite) polls() []string {
	var out []string
	for _, c := range s.fake.all() {
		if c.Method == "GET" && c.Path == opsMessages {
			if after, ok := c.Query["after"]; ok {
				out = append(out, after)
			} else {
				out = append(out, "limit="+c.Query["limit"])
			}
		}
	}
	return out
}

// --once prints the first match as one JSON object of the stable schema and stops: a second match in the same page
// stays for the next run, which neither replays the first nor skips the second (the cursor file).
func TestWatchOncePrintsOneObjectAndTheCursorFileResumesWithoutSkipOrReplay(t *testing.T) {
	s := newSuite(t)
	s.fake.route("GET", "/guilds/"+alpha+"/roles", ok([]any{m{"id": alpha, "name": "@everyone"}}))
	first := msg(msgID(2), user, mentioning(bot))
	first["attachments"] = []any{m{"id": "1", "filename": "shot.png", "url": "https://cdn.discordapp.com/x?ex=1"}}
	first["message_reference"] = m{"message_id": msgID(1)}
	first["referenced_message"] = msg(msgID(1), stranger, nil)
	h := s.history(msg(msgID(1), stranger, nil), first, msg(msgID(3), stranger, nil), msg(msgID(4), user, mentioning(bot)))
	h.stopAfter = 10 // a bound: a watcher that kept going ends with 401 (exit 5)
	args := []string{"watch", ops, "--once", "--mentions-bot", "--cursor-file", s.cursorPath(), "--owner", user}
	status, stdout, stderr := s.run(append(args, "--after", watchStart)...)
	code(t, status, 0, stdout, stderr)
	if strings.Count(stdout, "\n") != 1 {
		t.Fatalf("--once printed %q, want one line", stdout)
	}
	equal(t, jsonValue(t, stdout), jsonValue(t, `{"id": "`+msgID(2)+`", "channel_id": "`+ops+`",
		"timestamp": "2026-12-28T10:00:00+00:00", "author": {"id": "`+user+`", "username": "user-02", "bot": false},
		"mentions": {"users": ["`+bot+`"], "roles": []}, "referenced_message_id": "`+msgID(1)+`",
		"content": "text of `+msgID(2)+`", "attachments": ["shot.png"], "executive": true}`))
	equal(t, s.cursor(), cursorLine(ops, msgID(2)), "the cursor stops at the printed match")
	contains(t, stderr, "watch: #ops ("+ops+") after "+watchStart+", --once")
	lacks(t, stderr, "text of", "stderr carries no message content")

	s.fake.clear()
	status, stdout, stderr = s.run(args...)
	code(t, status, 0, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(4)}, "the next run: the second match, the first not again")
	equal(t, s.polls(), []string{msgID(2)})
	equal(t, s.cursor(), cursorLine(ops, msgID(4)))
}

// The crash window: a run that dies after printing a match but before writing the cursor prints it again on the next
// run (at-least-once; callers dedupe by id), never loses it.
func TestWatchACrashBetweenPrintAndCursorReEmitsTheMatch(t *testing.T) {
	s := newSuite(t)
	s.history(msg(msgID(1), user, nil)).stopAfter = 5
	args := []string{"watch", ops, "--once", "--cursor-file", s.cursorPath()}
	var printed bytes.Buffer
	crash := writerFunc(func(p []byte) (int, error) {
		printed.Write(p)
		panic("crash")
	})
	func() {
		defer func() {
			if recover() != "crash" {
				t.Error("the run did not crash at the print")
			}
		}()
		s.runWith(runOptions{stdout: crash}, append(args, "--after", watchStart)...)
	}()
	equal(t, ids(lines(t, printed.String())), []string{msgID(1)})
	equal(t, s.cursor(), cursorLine(ops, watchStart), "not yet past the printed match")
	status, stdout, stderr := s.run(args...)
	code(t, status, 0, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(1)}, "printed again: at-least-once")
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

// On a match: print, then write the cursor, then --ack; a failed ack exits 9 with the match already printed and the
// cursor already past it.
func TestWatchPrintsThenWritesTheCursorThenAcks(t *testing.T) {
	s := newSuite(t)
	s.history(msg(msgID(1), user, nil))
	var atPrint, atAck string
	var printed bytes.Buffer
	out := writerFunc(func(p []byte) (int, error) { atPrint = s.cursor(); return printed.Write(p) })
	reaction := opsMessages + "/" + msgID(1) + "/reactions/" + eyes + "/@me"
	s.fake.handle("PUT", reaction, func(call) response { atAck = s.cursor(); return response{status: 204} })
	status, _, stderr := s.runWith(runOptions{stdout: out}, "watch", ops, "--once", "--cursor-file", s.cursorPath(),
		"--after", watchStart, "--ack", eyes)
	code(t, status, 0, stderr)
	equal(t, ids(lines(t, printed.String())), []string{msgID(1)})
	equal(t, atPrint, cursorLine(ops, watchStart), "the cursor is written after the print")
	equal(t, atAck, cursorLine(ops, msgID(1)), "the ack comes after the cursor write")
	equal(t, s.fake.mutations(), []string{"PUT " + reaction})

	s = newSuite(t)
	s.history(msg(msgID(1), user, nil))
	s.fake.route("PUT", reaction, response{status: 403, body: m{"message": "Missing Permissions", "code": 50013}})
	status, stdout, stderr := s.run("watch", ops, "--once", "--cursor-file", s.cursorPath(), "--after", watchStart,
		"--ack", eyes)
	code(t, status, 9, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(1)}, "the match is on stdout")
	equal(t, s.cursor(), cursorLine(ops, msgID(1)), "and the cursor past it")
	contains(t, stderr, "--ack "+eyes+" failed: HTTP 403")
}

// Filters: mentions of the bot's user or its managed role (one roles read at start), not @everyone or another role;
// replies to the bot's messages, not to others' or to a deleted one (said on stderr); never the bot's own messages.
func TestWatchMatchesMentionsRoleMentionsAndRepliesToTheBotOnly(t *testing.T) {
	s := newSuite(t)
	s.fake.route("GET", "/guilds/"+alpha+"/roles", ok([]any{m{"id": alpha, "name": "@everyone"},
		m{"id": otherRole, "name": "staff", "tags": m{}},
		m{"id": botRole, "name": "bot", "managed": true, "tags": m{"bot_id": bot}}}))
	botMessage := msg(msgID(1), bot, mentioning(bot))
	h := s.history(
		botMessage, // the bot's own, mentioning itself: ignored
		msg(msgID(2), user, m{"mention_everyone": true, "content": "@everyone hi"}),
		msg(msgID(3), user, mentioning(bot)),                      // match
		msg(msgID(4), user, m{"mention_roles": []any{botRole}}),   // match
		msg(msgID(5), user, m{"mention_roles": []any{otherRole}}), // another role
		msg(msgID(6), user, m{"message_reference": m{"message_id": msgID(1)}, // match: a reply to the bot
			"referenced_message": botMessage}),
		msg(msgID(7), user, m{"message_reference": m{"message_id": "400000000000000099"}, "referenced_message": nil}),
		msg(msgID(8), user, m{"message_reference": m{"message_id": msgID(2)},
			"referenced_message": msg(msgID(2), user, nil)}), // a reply to someone else
		msg(msgID(9), user, m{"message_reference": m{"type": 1, "message_id": msgID(1)}, // a forward
			"referenced_message": botMessage}),
		msg(msgID(10), stranger, mentioning(user)),
	)
	h.stopAfter = 1
	status, stdout, stderr := s.run("watch", ops, "--mentions-bot", "--replies-to-bot", "--after", watchStart)
	code(t, status, 5, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(3), msgID(4), msgID(6)})
	contains(t, stderr, "message "+msgID(7)+" replies to a message Discord did not return (deleted)")

	// --mentions-bot alone: the reply to the bot does not match; without a managed role only user mentions do.
	s = newSuite(t)
	s.fake.route("GET", "/guilds/"+alpha+"/roles", ok([]any{m{"id": alpha, "name": "@everyone"}}))
	h = s.history(h.messages...)
	h.stopAfter = 1
	status, stdout, stderr = s.run("watch", ops, "--mentions-bot", "--after", watchStart)
	code(t, status, 5, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(3)})
	contains(t, stderr, "no managed role")
}

// Only a reply (type 19) counts as one: a pin notice (6), a thread starter (21) or a crosspost (0) carrying a reference
// to the bot's message never matches --replies-to-bot, nor says "deleted".
func TestWatchCountsOnlyReplyTypeMessagesAsReplies(t *testing.T) {
	s := newSuite(t)
	botMessage := msg(msgID(1), bot, nil)
	reference := m{"message_id": msgID(1), "channel_id": ops}
	h := s.history(
		msg(msgID(2), user, m{"type": 6, "message_reference": reference}),                                    // a pin notice
		msg(msgID(3), user, m{"type": 21, "message_reference": reference, "referenced_message": botMessage}), // a thread starter
		msg(msgID(4), user, m{"type": 0, "message_reference": reference, "referenced_message": botMessage}),  // a crosspost
		msg(msgID(5), user, m{"type": 19, "message_reference": reference, "referenced_message": botMessage}), // a reply
	)
	h.stopAfter = 1
	status, stdout, stderr := s.run("watch", ops, "--replies-to-bot", "--after", watchStart)
	code(t, status, 5, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(5)})
	lacks(t, stderr, "Discord did not return (deleted)", "a pin notice is not a reply to a deleted message")

	// Whatever the type, the reference is checked and its message id printed: a forward (a type-0 message with a
	// type-1 reference) keeps its referenced_message_id; a malformed reference on a pin notice exits 7.
	s = newSuite(t)
	h = s.history(msg(msgID(2), user, m{"type": 0, "message_reference": m{"type": 1, "message_id": msgID(1)}}))
	h.stopAfter = 1
	status, stdout, stderr = s.run("watch", ops, "--after", watchStart)
	code(t, status, 5, stdout, stderr)
	records := lines(t, stdout)
	if equal(t, ids(records), []string{msgID(2)}); len(records) == 1 {
		equal(t, records[0]["referenced_message_id"], msgID(1), "a forward keeps its referenced_message_id")
	}
	s = newSuite(t)
	s.fake.route("GET", opsMessages, ok([]any{msg(msgID(2), user, m{"type": 6,
		"message_reference": m{"message_id": "not-an-id"}})}), response{status: 401, body: []byte(unauthorized)})
	status, stdout, stderr = s.run("watch", ops, "--after", watchStart)
	code(t, status, 7, stdout, stderr)
	contains(t, stderr, "message_reference.message_id is not a numeric id")
}

// Without a mention filter every message matches but the bot's own; --from keeps only the listed authors (by id).
func TestWatchIgnoresTheBotsOwnMessagesAndFiltersAuthorsByID(t *testing.T) {
	s := newSuite(t)
	h := s.history(msg(msgID(1), bot, nil), msg(msgID(2), user, nil), msg(msgID(3), stranger, nil),
		msg(msgID(4), owner, m{"author": m{"id": owner, "username": user}}))
	h.stopAfter = 1
	status, stdout, stderr := s.run("watch", ops, "--after", watchStart)
	code(t, status, 5, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(2), msgID(3), msgID(4)})

	s = newSuite(t)
	h = s.history(h.messages...)
	h.stopAfter = 1
	status, stdout, stderr = s.run("watch", ops, "--after", watchStart, "--from", user, "--from", owner)
	code(t, status, 5, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(2), msgID(4)}, "the author whose username is an id is kept by id")

	status, _, stderr = s.run("watch", ops, "--from", "mallory")
	code(t, status, 2, stderr)
	contains(t, stderr, "--from takes a user id")
}

// executive is "the author's id is an --owner", never the username or display name.
func TestWatchExecutiveComesFromTheAuthorIDOnly(t *testing.T) {
	s := newSuite(t)
	h := s.history(
		msg(msgID(1), owner, m{"author": m{"id": owner, "username": "someone", "global_name": "Someone"}}),
		msg(msgID(2), stranger, m{"author": m{"id": stranger, "username": owner, "global_name": owner}}),
	)
	h.stopAfter = 1
	status, stdout, stderr := s.run("watch", ops, "--after", watchStart, "--owner", owner)
	code(t, status, 5, stdout, stderr)
	records := lines(t, stdout)
	if equal(t, ids(records), []string{msgID(1), msgID(2)}); len(records) != 2 {
		t.FailNow()
	}
	equal(t, records[0]["executive"], true)
	equal(t, records[1]["executive"], false, "a username equal to an owner id grants nothing")

	status, _, stderr = s.run("watch", ops, "--owner", "@owner")
	code(t, status, 2, stderr)
}

// Ids past 2^53 (where float64 rounds) and of different lengths come out in order: by length, then by digits.
func TestWatchOrdersSnowflakesPast2To53WithoutFloats(t *testing.T) {
	s := newSuite(t)
	page := []any{msg("9007199254740993", user, nil), msg("100000000000000000", user, nil),
		msg("9007199254740992", user, nil), msg("99999999999999999", user, nil), msg("9007199254740992", user, nil)}
	s.fake.route("GET", opsMessages, ok(page), response{status: 401, body: []byte(unauthorized)})
	status, stdout, stderr := s.run("watch", ops, "--after", "1")
	code(t, status, 5, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{"9007199254740992", "9007199254740993", "99999999999999999",
		"100000000000000000"}, "ascending, a duplicate once")
	equal(t, s.polls(), []string{"1", "100000000000000000"})
}

// A full page is followed at once by the next (after= its newest), never a gap: the match on the second page is found
// without a sleep between the pages.
func TestWatchPagesPastAFullPageWithoutAGap(t *testing.T) {
	s := newSuite(t)
	var messages []m
	for n := 1; n <= 120; n++ {
		messages = append(messages, msg(msgID(n), stranger, nil))
	}
	s.history(append(messages, msg(msgID(121), user, nil))...)
	status, stdout, stderr := s.run("watch", ops, "--once", "--from", user, "--cursor-file", s.cursorPath(),
		"--after", watchStart)
	code(t, status, 0, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(121)})
	equal(t, s.polls(), []string{watchStart, msgID(100)})
	equal(t, len(s.clock.sleeps), 0, "no sleep between a full page and the next")
	equal(t, s.cursor(), cursorLine(ops, msgID(121)))
}

// Quiet polls back off x1.5 from --interval to --max-interval; a poll with messages returns to --interval.
func TestWatchPollsAtTheIntervalAndBacksOffWhenQuiet(t *testing.T) {
	s := newSuite(t)
	quiet := ok([]any{})
	s.fake.route("GET", opsMessages, quiet, quiet, quiet, quiet, quiet, ok([]any{msg(msgID(1), stranger, nil)}),
		quiet, response{status: 401, body: []byte(unauthorized)})
	status, _, stderr := s.run("watch", ops, "--after", watchStart, "--from", user)
	code(t, status, 5, stderr)
	equal(t, s.clock.sleeps, []float64{10, 15, 22.5, 30, 30, 10, 10})
}

// Payloads are checked: an object where an array belongs, a non-object element, a non-numeric or non-string id, a
// malformed field or a body that is not JSON exits 7 at once, the cursor where it was and nothing printed.
func TestWatchRefusesMalformedPayloadsLoudly(t *testing.T) {
	cases := []struct {
		name string
		body any
		want string
	}{
		{"an object", msg(msgID(1), user, nil), "expected an array of messages, got an object"},
		{"a string element", []any{"hello"}, "message 0 of the page is a string, not an object"},
		{"a null element", []any{msg(msgID(1), user, nil), nil}, "message 1 of the page is null, not an object"},
		{"a non-numeric id", []any{msg("abc", user, nil)}, "message 0 of the page.id is not a numeric id"},
		{"a number id", []any{m{"id": 400000000000000001, "author": m{"id": user}}}, "is a number, not a string id"},
		{"mentions not an array", []any{msg(msgID(1), user, m{"mentions": m{"id": bot}})}, "mentions is an object"},
		{"no author", []any{m{"id": msgID(1), "content": "x"}}, "has no author"},
		{"a string type", []any{msg(msgID(1), user, m{"type": "19"})}, "type is a string, not a number"},
		{"not JSON", []byte("<html>busy</html>"), "response is not JSON"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newSuite(t)
			s.fake.route("GET", opsMessages, ok(c.body), response{status: 401, body: []byte(unauthorized)})
			status, stdout, stderr := s.run("watch", ops, "--cursor-file", s.cursorPath(), "--after", watchStart)
			code(t, status, 7, stdout, stderr)
			contains(t, stderr, "malformed payload")
			contains(t, stderr, c.want)
			equal(t, stdout, "")
			equal(t, s.cursor(), cursorLine(ops, watchStart))
			equal(t, len(s.polls()), 1, "no retry on a malformed payload")
		})
	}
	s := newSuite(t)
	s.fake.route("GET", "/guilds/"+alpha+"/roles", ok(m{"id": botRole}))
	status, _, stderr := s.run("watch", ops, "--mentions-bot", "--after", watchStart)
	code(t, status, 7, stderr)
	contains(t, stderr, "expected an array of roles, got an object")
}

// 401 and 403 exit 5 and 6 at once (at start or on a poll), never printing the token; network errors, 5xx and
// exhausted rate limits are retried for watchMaxFailures polls in a row, then exit 8; another HTTP error exits 1.
func TestWatchFailsLoudlyWithDistinctExitCodes(t *testing.T) {
	s := newSuite(t)
	s.fake.route("GET", opsMessages, response{status: 401, body: []byte(unauthorized)})
	status, stdout, stderr := s.run("watch", ops, "--after", watchStart)
	code(t, status, 5, stdout, stderr)
	contains(t, stderr, "HTTP 401")
	contains(t, stderr, "never re-arm")
	lacks(t, stderr, token)
	equal(t, len(s.polls()), 1)

	s = newSuite(t)
	s.fake.route("GET", "/users/@me", response{status: 401, body: []byte(unauthorized)})
	status, _, stderr = s.run("watch", ops, "--after", watchStart)
	code(t, status, 5, stderr)
	equal(t, len(s.polls()), 0)

	s = newSuite(t)
	s.fake.route("GET", opsMessages, response{status: 403, body: m{"message": "Missing Access", "code": 50001}})
	status, _, stderr = s.run("watch", ops, "--after", watchStart)
	code(t, status, 6, stderr)
	contains(t, stderr, "HTTP 403")

	s = newSuite(t)
	s.fake.route("GET", opsMessages, response{status: 404, body: m{"message": "Unknown Channel", "code": 10003}})
	status, _, stderr = s.run("watch", ops, "--after", watchStart)
	code(t, status, 1, stderr)

	s = newSuite(t)
	s.fake.route("GET", opsMessages, response{status: 502})
	status, _, stderr = s.run("watch", ops, "--after", watchStart)
	code(t, status, 8, stderr)
	equal(t, len(s.polls()), 5*4, "5 polls, each tried 4 times by the client")
	contains(t, stderr, "poll failed (4 of 5 in a row)")
	contains(t, stderr, "5 polls in a row failed")

	s = newSuite(t)
	s.fake.route("GET", opsMessages, response{status: 429, body: m{"retry_after": 3600}})
	status, _, stderr = s.run("watch", ops, "--after", watchStart)
	code(t, status, 8, stderr)
	contains(t, stderr, "rate limited")

	s = newSuite(t) // the tolerance counts failures in a row: a good poll resets it
	failing := response{status: 500}
	answers := []response{}
	for range 4 * 4 {
		answers = append(answers, failing)
	}
	s.fake.route("GET", opsMessages, append(answers, ok([]any{}), failing, failing, failing, failing,
		ok([]any{msg(msgID(1), user, nil)}))...)
	status, stdout, stderr = s.run("watch", ops, "--once", "--after", watchStart)
	code(t, status, 0, stdout, stderr)
	equal(t, ids(lines(t, stdout)), []string{msgID(1)})

	s = newSuite(t)
	down := func(next Transport) Transport {
		return func(ctx context.Context, method, url string, headers map[string]string, body []byte) (int,
			map[string]string, []byte, error) {
			if strings.Contains(url, opsMessages) {
				return 0, nil, nil, discordError("network error: connection refused")
			}
			return next(ctx, method, url, headers, body)
		}
	}
	status, _, stderr = s.runWith(runOptions{transport: down}, "watch", ops, "--after", watchStart)
	code(t, status, 8, stderr)
	contains(t, stderr, "network error: connection refused; 5 polls in a row failed")
}

// A heartbeat on stderr every --heartbeat (ids and counts, no message content), in both modes.
func TestWatchHeartbeatsOnStderr(t *testing.T) {
	s := newSuite(t)
	quiet := ok([]any{})
	answers := []response{}
	for range 10 {
		answers = append(answers, quiet)
	}
	s.fake.route("GET", opsMessages, append(answers, response{status: 401, body: []byte(unauthorized)})...)
	status, _, stderr := s.run("watch", ops, "--after", watchStart, "--heartbeat", "1m")
	code(t, status, 5, stderr)
	// Polls at 0, 10, 25, 47.5, 77.5, 107.5, 137.5, 167.5, 197.5, 227.5, 257.5 s: beats at 77.5, 137.5, 197.5, 257.5.
	equal(t, strings.Count(stderr, "watch: heartbeat: channel "+ops+", cursor "+watchStart), 4, stderr)

	s = newSuite(t)
	s.fake.route("GET", opsMessages, quiet, quiet, quiet, quiet, quiet, ok([]any{msg(msgID(1), user, nil)}))
	status, _, stderr = s.run("watch", ops, "--once", "--after", watchStart, "--heartbeat", "1m")
	code(t, status, 0, stderr)
	contains(t, stderr, "watch: heartbeat: channel "+ops)
	lacks(t, stderr, "text of")
}

// The first run without a cursor or --after starts at the newest message (an empty channel: after its own id),
// written to the cursor file at once; an explicit --after wins over the file's and is written.
func TestWatchStartsAtTheNewestMessageAndAnExplicitAfterWins(t *testing.T) {
	s := newSuite(t)
	h := s.history(msg(msgID(1), user, nil), msg(msgID(2), user, nil))
	h.stopAfter = 1 // the limit=1 read; the first poll answers 401
	status, stdout, stderr := s.run("watch", ops, "--cursor-file", s.cursorPath())
	code(t, status, 5, stdout, stderr)
	equal(t, s.cursor(), cursorLine(ops, msgID(2)), "written before the first poll")
	equal(t, s.polls(), []string{"limit=1", msgID(2)})
	equal(t, stdout, "", "nothing old is printed")

	s.fake.clear()
	h.polls = 1 // the next poll answers 401
	status, _, stderr = s.run("watch", ops, "--cursor-file", s.cursorPath(), "--after", msgID(1))
	code(t, status, 5, stderr)
	equal(t, s.polls(), []string{msgID(1)})
	equal(t, s.cursor(), cursorLine(ops, msgID(1)), "--after wins and is written")

	s = newSuite(t)
	h = s.history()
	h.stopAfter = 1
	status, _, stderr = s.run("watch", ops, "--cursor-file", s.cursorPath())
	code(t, status, 5, stderr)
	equal(t, s.cursor(), cursorLine(ops, ops), "an empty channel: after the channel's own id")
}

// One watcher per cursor file (a lock), one channel per cursor file, and no file that is not a cursor: exit 10 before
// any request, the file untouched.
func TestWatchRefusesALockedForeignOrMalformedCursorFile(t *testing.T) {
	s := newSuite(t)
	lock, err := os.OpenFile(s.cursorPath()+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	lock.WriteString("4242\n")
	status, stdout, stderr := s.run("watch", ops, "--cursor-file", s.cursorPath(), "--after", watchStart)
	code(t, status, 10, stdout, stderr)
	contains(t, stderr, "another watcher (pid 4242) holds "+s.cursorPath()+".lock")
	equal(t, len(s.fake.all()), 0, "no request")
	lock.Close()

	other := cursorLine(generalA, msgID(1))
	if err := os.WriteFile(s.cursorPath(), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	status, _, stderr = s.run("watch", ops, "--cursor-file", s.cursorPath(), "--after", watchStart)
	code(t, status, 10, stderr)
	contains(t, stderr, "was written for channel "+generalA+", not "+ops)
	equal(t, s.cursor(), other)
	equal(t, len(s.polls()), 0)

	for _, text := range []string{"garbage", `["` + ops + `"]`, `{"channel_id": "` + ops + `", "after": 4}`, ""} {
		if err := os.WriteFile(s.cursorPath(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		status, _, stderr = s.run("watch", ops, "--cursor-file", s.cursorPath())
		code(t, status, 10, stderr)
		contains(t, stderr, "is not a loomcord watch cursor file")
		equal(t, s.cursor(), text)
	}
}

// ack adds the bot's 👀; --done adds ✅, then removes the bot's 👀; --dry-run sends nothing.
func TestAckMarksAndSwapsTheBotsReaction(t *testing.T) {
	s := newSuite(t)
	prefix := opsMessages + "/" + msgID(1) + "/reactions/"
	status, stdout, stderr := s.run("ack", ops, msgID(1))
	code(t, status, 0, stdout, stderr)
	equal(t, s.fake.mutations(), []string{"PUT " + prefix + eyes + "/@me"})

	s.fake.clear()
	status, stdout, stderr = s.run("--json", "ack", ops, msgID(1), "--done")
	code(t, status, 0, stdout, stderr)
	equal(t, s.fake.mutations(), []string{"PUT " + prefix + tick + "/@me", "DELETE " + prefix + eyes + "/@me"})
	equal(t, jsonValue(t, stdout).(map[string]any)["added"], "✅")

	s.fake.clear()
	status, _, _ = s.run("--dry-run", "ack", ops, msgID(1), "--done")
	code(t, status, 0)
	equal(t, len(s.fake.mutations()), 0)

	status, _, stderr = s.run("ack", ops, "latest")
	code(t, status, 2, stderr)
}

// A failed write of stdout never moves the cursor.
func TestWatchKeepsTheCursorWhenStdoutFails(t *testing.T) {
	s := newSuite(t)
	s.history(msg(msgID(1), user, nil)).stopAfter = 3
	broken := writerFunc(func([]byte) (int, error) { return 0, errors.New("broken pipe") })
	status, _, stderr := s.runWith(runOptions{stdout: broken}, "watch", ops, "--cursor-file", s.cursorPath(),
		"--after", watchStart)
	code(t, status, 1, stderr)
	contains(t, stderr, "cannot write the match to stdout")
	equal(t, s.cursor(), cursorLine(ops, watchStart))
}
