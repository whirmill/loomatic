package discordbot

// Layout: channels tree, channel-move, layout, layout-apply (the former Python suite test_discord_cli.py, one test each).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// layoutGuild makes Gamma: #random at the top; Info (welcome synced, rules own perms); Ops (alerts, digest, voice
// room); Archive (old synced, older own perms, plus extra filler channels). It returns the ids by name.
func (s *suite) layoutGuild(extra int) map[string]string {
	ids := map[string]string{}
	for n, name := range []string{"info", "ops", "archive", "welcome", "rules", "alerts", "digest", "room", "old", "older"} {
		ids[name] = fmt.Sprintf("5000000000000000%02d", n+10)
	}
	readOnly := func() []any { return []any{m{"id": gamma, "type": 0, "allow": "0", "deny": "2048"}} }
	ch := func(name string, kind, position int, parent string, overwrites []any) m {
		var parentID any
		if parent != "" {
			parentID = ids[parent]
		}
		id := ids[name]
		if id == "" {
			id = name
		}
		return m{"id": id, "name": name, "type": kind, "position": position, "guild_id": gamma, "parent_id": parentID,
			"permission_overwrites": overwrites}
	}
	randomChannel := channelsFixture()[gamma][0].(m)
	randomChannel["position"], randomChannel["parent_id"] = 0, nil
	channels := []any{randomChannel,
		ch("info", 4, 0, "", readOnly()), ch("ops", 4, 1, "", []any{}), ch("archive", 4, 2, "", readOnly()),
		ch("welcome", 0, 0, "info", readOnly()), ch("rules", 0, 1, "info", []any{}),
		ch("alerts", 0, 0, "ops", []any{}), ch("digest", 0, 1, "ops", []any{}), ch("room", 2, 0, "ops", []any{}),
		ch("old", 0, 0, "archive", readOnly()), ch("older", 0, 1, "archive", []any{})}
	for n := range extra {
		filler := ch(fmt.Sprintf("6000000000000000%02d", n), 0, 2+n, "archive", readOnly())
		filler["name"] = fmt.Sprintf("filler-%d", n)
		channels = append(channels, filler)
	}
	s.fake.route("GET", "/guilds/"+gamma+"/channels", ok(channels))
	for _, c := range channels {
		s.fake.route("GET", "/channels/"+c.(m)["id"].(string), ok(c))
	}
	s.fake.route("GET", "/guilds/"+gamma+"/roles", ok([]any{m{"id": gamma, "name": "@everyone"}}))
	return ids
}

// bulkBody is every bulk channel request merged by id (a parent change goes alone, then one request places all).
func (s *suite) bulkBody() map[string]map[string]any {
	s.t.Helper()
	merged := map[string]map[string]any{}
	found := false
	for _, c := range s.fake.all() {
		if c.Method != "PATCH" || c.Path != "/guilds/"+gamma+"/channels" {
			continue
		}
		found = true
		if parentChanges(c.Body) > 1 { // Discord refuses more than one parent change per request (the fake answers 400)
			s.t.Errorf("more than one parent change: %v", c.Body)
		}
		for _, entry := range c.Body.([]any) {
			e := entry.(map[string]any)
			id := e["id"].(string)
			if merged[id] == nil {
				merged[id] = map[string]any{}
			}
			for k, v := range e {
				merged[id][k] = v
			}
		}
	}
	if !found {
		s.t.Fatalf("no bulk channel request")
	}
	return merged
}

func positions(body map[string]map[string]any, ids map[string]string, names ...string) []any {
	var out []any
	for _, name := range names {
		out = append(out, body[ids[name]]["position"])
	}
	return out
}

func TestChannelsPrintsTheTreeAndMarksChannelsWithTheirOwnPermissions(t *testing.T) {
	s := newSuite(t)
	ids := s.layoutGuild(0)
	status, stdout, _ := s.run("channels", "--guild", "Gamma")
	code(t, status, 0, stdout)
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(stdout, "\n"), "\n") {
		lines = append(lines, strings.TrimSpace(line))
	}
	var names []string
	for _, line := range lines[1:] {
		names = append(names, strings.Fields(line)[0])
	}
	equal(t, names, []string{"#random", "info", "#welcome", "#rules", "ops", "#alerts", "#digest", "#room", "archive",
		"#old", "#older"})
	lineOf := func(prefix string) string {
		for _, line := range lines {
			if strings.HasPrefix(line, prefix) {
				return line
			}
		}
		return ""
	}
	contains(t, lineOf("#rules"), "(own permissions)")
	lacks(t, lineOf("#welcome"), "own permissions")
	lacks(t, lineOf("#random"), "own permissions")
	_, stdout, _ = s.run("--json", "channels", "--guild", "Gamma")
	data := map[string]map[string]any{}
	for _, entry := range jsonValue(t, stdout).([]any) {
		data[entry.(map[string]any)["name"].(string)] = entry.(map[string]any)
	}
	equal(t, []any{data["rules"]["parent_id"], data["rules"]["synced"]}, []any{ids["info"], false})
	equal(t, []any{data["random"]["synced"], data["info"]["type"]}, []any{nil, "category"})
}

func TestChannelPermsShowReadsOverwritesAndSyncState(t *testing.T) {
	s := newSuite(t)
	ids := s.layoutGuild(0)
	older := m{"id": ids["older"], "name": "older", "type": 0, "position": 1, "guild_id": gamma, "parent_id": ids["archive"],
		"permission_overwrites": []any{m{"id": user, "type": 1, "allow": "1024", "deny": "0"},
			m{"id": gamma, "type": 0, "allow": "0", "deny": "2048"}}}
	s.fake.route("GET", "/channels/"+ids["older"], ok(older))
	s.fake.route("GET", "/guilds/"+gamma+"/members/"+user, ok(m{"user": m{"id": user, "username": "mallory"}}))
	status, stdout, _ := s.run("channel-perms", ids["older"], "--show")
	code(t, status, 0, stdout)
	contains(t, stdout, "#older")
	contains(t, stdout, "in archive, own permissions (differ from the category)") // the member rule is extra
	_, synced, _ := s.run("channel-perms", ids["old"], "--show")
	contains(t, synced, "in archive, synced with it")
	everyone, member := strings.Index(stdout, "@everyone: allow none | deny send_messages"),
		strings.Index(stdout, "member mallory: allow view_channel")
	if everyone < 0 || member < 0 || everyone > member {
		t.Errorf("@everyone first, then the member:\n%s", stdout)
	}
	_, stdout, _ = s.run("--json", "channel-perms", "#rules", "--guild", "Gamma", "--show")
	data := jsonValue(t, stdout).(map[string]any)
	equal(t, []any{data["synced"], data["category"].(map[string]any)["name"], data["overwrites"]},
		[]any{false, "info", []any{}})
	_, stdout, _ = s.run("channel-perms", "archive", "--guild", "Gamma", "--show") // a category by name
	contains(t, stdout, "at the top (nothing inherited)")
	contains(t, stdout, "@everyone: allow none | deny send_messages")
	for _, c := range []struct {
		args    []string
		message string
	}{{[]string{"#rules", "@everyone", "--show"}, "--show only reads"}, {[]string{"#rules"}, "or use --show"}} {
		status, _, stderr := s.run(append(append([]string{"channel-perms"}, c.args...), "--guild", "Gamma")...)
		code(t, status, 2, c.args...)
		contains(t, stderr, c.message)
	}
	equal(t, s.fake.mutations(), []string(nil))
}

func TestChannelMoveChangesCategoryAndPlaceAndSyncsPermissionsOnlyWithYes(t *testing.T) {
	s := newSuite(t)
	ids := s.layoutGuild(0)
	status, stdout, _ := s.run("channel-move", "#digest", "--category", "archive")
	code(t, status, 0, stdout) // a move without --sync-perms keeps the channel's permissions: no --yes
	body := s.bulkBody()
	equal(t, body[ids["digest"]], map[string]any{"id": ids["digest"], "position": 2.0, "parent_id": ids["archive"]})
	equal(t, positions(body, ids, "old", "older", "alerts", "room"), []any{0.0, 1.0, 0.0, 1.0})
	if _, has := body[ids["welcome"]]; has {
		t.Errorf("untouched categories are not renumbered")
	}
	equal(t, len(s.fake.mutations()), 2) // the parent change alone, then the places

	s.fake.clear()
	status, stdout, _ = s.run("channel-move", "#rules", "--category", "archive", "--first", "--sync-perms")
	code(t, status, 4, stdout)
	contains(t, stdout, "refused: this would move #rules")
	contains(t, stdout, "permissions become the category's: @everyone: nothing -> deny send_messages")
	equal(t, s.fake.mutations(), []string(nil))
	status, stdout, _ = s.run("--yes", "channel-move", "#rules", "--category", "archive", "--first", "--sync-perms")
	code(t, status, 0, stdout)
	body = s.bulkBody()
	equal(t, body[ids["rules"]], map[string]any{"id": ids["rules"], "position": 0.0, "parent_id": ids["archive"],
		"lock_permissions": true})
	if _, has := body[ids["older"]]["lock_permissions"]; has {
		t.Errorf("only the moved channel is synced")
	}
	equal(t, s.fake.mutations(), []string{"PATCH /guilds/" + gamma + "/channels", "PATCH /guilds/" + gamma + "/channels"})

	// Syncing in place uses the channel's own request; moving to the top clears the parent.
	s.fake.clear()
	_, stdout, _ = s.run("channel-move", "#older", "--sync-perms")
	contains(t, stdout, "sync the permissions of #older")
	contains(t, stdout, ": @everyone: nothing -> deny send_messages")
	status, _, _ = s.run("--yes", "channel-move", "#older", "--sync-perms")
	code(t, status, 0)
	equal(t, s.fake.mutations(), []string{"PATCH /channels/" + ids["older"]})
	equal(t, s.fake.last().Body.(map[string]any)["permission_overwrites"].([]any)[0].(map[string]any)["deny"], "2048")
	s.fake.clear()
	status, _, _ = s.run("channel-move", "#alerts", "--top", "--first")
	code(t, status, 0)
	equal(t, s.bulkBody()[ids["alerts"]], map[string]any{"id": ids["alerts"], "position": 0.0, "parent_id": nil})
}

func TestChannelMoveOrdersSiblingsAndCategories(t *testing.T) {
	s := newSuite(t)
	ids := s.layoutGuild(0)
	status, _, _ := s.run("channel-move", "#alerts", "--after", "#digest")
	code(t, status, 0)
	body := s.bulkBody()
	equal(t, positions(body, ids, "digest", "alerts", "room"), []any{0.0, 1.0, 2.0})
	if _, has := body[ids["alerts"]]["parent_id"]; has {
		t.Errorf("a reorder carries no parent_id")
	}
	s.fake.clear()
	// --before another category's channel moves it there.
	status, _, _ = s.run("channel-move", "#welcome", "--before", "#old")
	code(t, status, 0)
	equal(t, s.bulkBody()[ids["welcome"]], map[string]any{"id": ids["welcome"], "position": 0.0, "parent_id": ids["archive"]})
	s.fake.clear()
	status, stdout, _ := s.run("--json", "channel-move", "archive", "--first")
	code(t, status, 0, stdout)
	equal(t, positions(s.bulkBody(), ids, "archive", "info", "ops"), []any{0.0, 1.0, 2.0})
	s.fake.clear()
	// Voice channels always sort after text ones: putting the voice room first changes nothing.
	status, stdout, _ = s.run("channel-move", "#room", "--first")
	code(t, status, 0, stdout)
	contains(t, stdout, "nothing to change")
	equal(t, s.fake.mutations(), []string(nil))
}

func TestChannelMoveRefusesUnclearOrImpossibleMoves(t *testing.T) {
	s := newSuite(t)
	s.layoutGuild(48) // Archive: old, older and 48 fillers = 50
	for _, c := range []struct {
		args    []string
		message string
	}{
		{[]string{"archive", "--category", "info"}, "a category moves only among categories"},
		{[]string{"#digest", "--category", "info", "--after", "#old"}, "is not in info"},
		{[]string{"#digest", "--top", "--sync-perms"}, "--sync-perms needs a category"},
		{[]string{"#digest"}, "nothing to change"},
		{[]string{"#digest", "--after", "#digest"}, "before or after itself"},
		{[]string{"#digest", "--before", "info"}, "is a category"},
		{[]string{"#digest", "--category", "#alerts"}, "no category #alerts"},
		{[]string{"#digest", "--category", "500000000000000015"}, "is a text, not a category"},
		{[]string{"#digest", "--category", "archive"}, "Discord allows 50"},
	} {
		status, _, stderr := s.run(append(append([]string{"channel-move"}, c.args...), "--guild", "Gamma")...)
		code(t, status, 2, stderr)
		contains(t, stderr, c.message, c.args)
	}
	equal(t, s.fake.mutations(), []string(nil))
}

func TestLayoutRoundTripsAndLayoutApplyRearrangesWithOneConfirmation(t *testing.T) {
	s := newSuite(t)
	ids := s.layoutGuild(0)
	status, stdout, _ := s.run("layout", "--guild", "Gamma")
	code(t, status, 0, stdout)
	var layout map[string]any
	if err := json.Unmarshal([]byte(stdout), &layout); err != nil {
		t.Fatal(err)
	}
	categories := layout["categories"].([]any)
	var names []string
	for _, c := range categories {
		names = append(names, c.(map[string]any)["name"].(string))
	}
	equal(t, names, []string{"info", "ops", "archive"})
	names = nil
	for _, c := range categories[1].(map[string]any)["channels"].([]any) {
		names = append(names, c.(map[string]any)["name"].(string))
	}
	equal(t, names, []string{"alerts", "digest", "room"})
	path := filepath.Join(s.home, "layout.json")
	write := func(value any) {
		data, _ := json.Marshal(value)
		os.WriteFile(path, data, 0o600)
	}
	write(layout)
	status, stdout, _ = s.run("layout-apply", path) // the guild comes from the file
	code(t, status, 0, stdout)
	contains(t, stdout, "nothing to change")
	equal(t, s.fake.mutations(), []string(nil))

	// Archive first and synced; rules moves into it; #random and the Ops channels are left out (kept).
	info, archive := categories[0].(map[string]any), categories[2].(map[string]any)
	moved := info["channels"].([]any)
	delete(info, "channels")
	archive["sync_permissions"] = true
	archive["channels"] = append([]any{moved[1], moved[0]}, archive["channels"].([]any)...)
	layout["categories"] = []any{archive, info, m{"name": "ops"}}
	layout["top"] = []any{}
	write(layout)
	status, stdout, _ = s.run("layout-apply", path)
	code(t, status, 4, stdout)
	contains(t, stdout, "refused: this would rearrange the channels of Gamma")
	contains(t, stdout, "categories: archive > info > ops")
	contains(t, stdout, "archive: #rules (from info, permissions synced), #welcome (from info, permissions synced), #old, #older")
	contains(t, stdout, "permissions of #welcome become archive's: no change")
	contains(t, stdout, "permissions of #older become archive's: @everyone: nothing -> deny send_messages")
	contains(t, stdout, "permissions of #rules become archive's: @everyone: nothing -> deny send_messages")
	contains(t, stdout, "not in the file, kept after the listed ones: random, alerts, digest, room")
	equal(t, s.fake.mutations(), []string(nil))
	status, stdout, _ = s.run("--dry-run", "layout-apply", path)
	code(t, status, 0, stdout)
	contains(t, stdout, "requests (4):")
	contains(t, stdout, "move #rules into archive with its permissions synced")
	contains(t, stdout, "set the place of")
	equal(t, s.fake.mutations(), []string(nil))

	status, stdout, _ = s.run("--yes", "--reason", "reorg", "layout-apply", path)
	code(t, status, 0, stdout)
	// Discord changes one parent per request: each move alone, then one request places everything.
	bulk := "PATCH /guilds/" + gamma + "/channels"
	equal(t, s.fake.mutations(), []string{bulk, bulk, bulk, "PATCH /channels/" + ids["older"]})
	body := s.bulkBody()
	equal(t, positions(body, ids, "archive", "info", "ops"), []any{0.0, 1.0, 2.0})
	equal(t, body[ids["rules"]], map[string]any{"id": ids["rules"], "position": 0.0, "parent_id": ids["archive"],
		"lock_permissions": true})
	if _, has := body[ids["alerts"]]; has {
		t.Errorf("Ops did not change")
	}
	for _, c := range s.fake.all() {
		if c.Method == "PATCH" {
			equal(t, c.Headers.Get("X-Audit-Log-Reason"), "reorg")
		}
	}

	// A failure after the first request says what was already applied.
	s.fake.clear()
	s.fake.route("PATCH", "/channels/"+ids["older"], response{status: 403, body: m{"message": "Missing Permissions", "code": 50013}})
	status, _, stderr := s.run("--yes", "layout-apply", path)
	code(t, status, 1)
	contains(t, stderr, "3 of 4 requests were already applied")
}

func TestLayoutApplyRefusesBadFiles(t *testing.T) {
	s := newSuite(t)
	ids := s.layoutGuild(0)
	_, stdout, _ := s.run("layout", "--guild", "Gamma")
	var layout map[string]any
	if err := json.Unmarshal([]byte(stdout), &layout); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.home, "bad.json")
	otherGuild := map[string]any{}
	for k, v := range layout {
		otherGuild[k] = v
	}
	otherGuild["guild"] = m{"id": alpha}
	for _, c := range []struct {
		data    any
		flags   []string
		message string
	}{
		{otherGuild, []string{"--guild", "Gamma"}, "the layout is for server"},
		{m{"categories": []any{m{"id": ids["info"], "channels": []any{m{"id": ids["rules"]}, m{"id": ids["rules"]}}}}}, nil, "listed twice"},
		{m{"categories": []any{m{"id": ids["rules"]}}}, nil, "listed as a category"},
		{m{"categories": []any{m{"id": ids["info"], "channels": []any{m{"id": ops}}}}}, nil, "is not a channel of Gamma"},
		{m{"categories": []any{m{"id": ids["info"], "channels": []any{m{"type": "text"}}}}}, nil, "needs an id or a name"},
		{m{"top": "x", "categories": []any{}}, nil, "a layout is an object"},
	} {
		data, _ := json.Marshal(c.data)
		os.WriteFile(path, data, 0o600)
		flags := c.flags
		if flags == nil {
			flags = []string{"--guild", "Gamma"}
		}
		status, _, stderr := s.run(append([]string{"layout-apply", path}, flags...)...)
		code(t, status, 2, stderr)
		contains(t, stderr, c.message)
	}
	os.WriteFile(path, []byte("{not json"), 0o600)
	status, _, _ := s.run("layout-apply", path, "--guild", "Gamma")
	code(t, status, 2)
	equal(t, s.fake.mutations(), []string(nil))
}
