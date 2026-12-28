package discordbot

// watch: a long-running, verified watcher of one channel or thread (#615), and ack, its companion reaction swap.
//
// The cursor is the id of the newest message the watcher has dealt with: emitted, or filtered out. It never moves
// past a match that was not printed. Pages are read with after=<cursor> (100 at a time, again at once while a page is
// full), so nothing between two polls is skipped. A cursor file (--cursor-file) keeps it across runs: written
// atomically after the output is printed, so a crash between the two re-emits that match on the next run
// (at-least-once: callers dedupe by id), never skips it. Every payload is checked (an array of message objects,
// numeric string ids); a malformed one, a 401 or a 403 ends the watcher at once with its own exit code, transient
// failures (network, 5xx, an exhausted rate limit) after watchMaxFailures polls in a row.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// WatchError ends watch with its own exit code (ExitAuth ... ExitCursor) and message.
type WatchError struct {
	Code    int
	Message string
}

func (e *WatchError) Error() string { return e.Message }

func watchError(code int, format string, args ...any) error {
	return &WatchError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// watchID is a Discord id as watch accepts it: ASCII digits only (a snowflake is at most 20 digits).
var watchID = regexp.MustCompile(`^[0-9]{1,20}$`)

// userID is a user id given on the command line (--owner, --from): a snowflake, never a name.
var userID = regexp.MustCompile(`^[0-9]{15,21}$`)

// compareIDs orders two ids of digits by value without converting them to a number (no float64: two ids past 2^53
// would compare equal): fewer digits first, then lexicographically.
func compareIDs(x, y string) int {
	x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
	if len(x) != len(y) {
		return len(x) - len(y)
	}
	return strings.Compare(x, y)
}

// watchMessage is one checked message: what watch filters on and prints.
type watchMessage struct {
	id, channelID, timestamp, content string
	authorID, authorName              string
	authorBot                         bool
	users, roles                      []string
	everyone                          bool
	reply                             bool   // a reply (type 19, or no type; a reference of the default type)
	referencedID                      string // "": none
	referencedAuthor                  string // "": the referenced message is absent or deleted
	attachments                       []string
}

// malformed is a payload watch cannot trust: exit ExitMalformed (never its content, which is untrusted).
func malformed(format string, args ...any) error {
	return watchError(ExitMalformed, "malformed payload: "+format, args...)
}

func kindOf(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case string:
		return "a string"
	case jsonvalue.Number:
		return "a number"
	case []any:
		return "an array"
	case object:
		return "an object"
	}
	return fmt.Sprintf("%T", value)
}

// field reads an optional member of o: missing and null are both absent.
func field(o object, key string) (any, bool) {
	value, ok := o.Get(key)
	return value, ok && value != nil
}

func idField(o object, key, where string, required bool) (string, error) {
	value, ok := field(o, key)
	if !ok {
		if required {
			return "", malformed("%s has no %s", where, key)
		}
		return "", nil
	}
	text, isString := value.(string)
	if !isString {
		return "", malformed("%s.%s is %s, not a string id", where, key, kindOf(value))
	}
	if !watchID.MatchString(text) {
		return "", malformed("%s.%s is not a numeric id", where, key)
	}
	return text, nil
}

func stringField(o object, key, where string) (string, error) {
	value, ok := field(o, key)
	if !ok {
		return "", nil
	}
	text, isString := value.(string)
	if !isString {
		return "", malformed("%s.%s is %s, not a string", where, key, kindOf(value))
	}
	return text, nil
}

func boolField(o object, key, where string) (bool, error) {
	value, ok := field(o, key)
	if !ok {
		return false, nil
	}
	flag, isBool := value.(bool)
	if !isBool {
		return false, malformed("%s.%s is %s, not a boolean", where, key, kindOf(value))
	}
	return flag, nil
}

func objectField(o object, key, where string) (object, error) {
	value, ok := field(o, key)
	if !ok {
		return nil, nil
	}
	found, isObject := value.(object)
	if !isObject || found == nil {
		return nil, malformed("%s.%s is %s, not an object", where, key, kindOf(value))
	}
	return found, nil
}

func arrayField(o object, key, where string) ([]any, error) {
	value, ok := field(o, key)
	if !ok {
		return nil, nil
	}
	items, isArray := value.([]any)
	if !isArray {
		return nil, malformed("%s.%s is %s, not an array", where, key, kindOf(value))
	}
	return items, nil
}

// asArray is a payload that must be a JSON array (Discord's message list; never an object read as its keys).
func asArray(value any, what string) ([]any, error) {
	items, ok := value.([]any)
	if !ok {
		return nil, malformed("expected an array of %s, got %s", what, kindOf(value))
	}
	return items, nil
}

// checkMessage reads one element of a message page; anything off is malformed (the element's index names it).
func checkMessage(value any, index int, channelID string) (*watchMessage, error) {
	where := fmt.Sprintf("message %d of the page", index)
	o, ok := value.(object)
	if !ok || o == nil {
		return nil, malformed("%s is %s, not an object", where, kindOf(value))
	}
	m := &watchMessage{}
	var err error
	if m.id, err = idField(o, "id", where, true); err != nil {
		return nil, err
	}
	where = "message " + m.id
	if m.channelID, err = idField(o, "channel_id", where, false); err != nil {
		return nil, err
	}
	if m.channelID == "" {
		m.channelID = channelID
	} else if m.channelID != channelID {
		return nil, malformed("%s belongs to channel %s, not %s", where, m.channelID, channelID)
	}
	if m.timestamp, err = stringField(o, "timestamp", where); err != nil {
		return nil, err
	}
	if m.content, err = stringField(o, "content", where); err != nil {
		return nil, err
	}
	author, err := objectField(o, "author", where)
	if err != nil {
		return nil, err
	}
	if author == nil {
		return nil, malformed("%s has no author", where)
	}
	if m.authorID, err = idField(author, "id", where+".author", true); err != nil {
		return nil, err
	}
	if m.authorName, err = stringField(author, "username", where+".author"); err != nil {
		return nil, err
	}
	if m.authorBot, err = boolField(author, "bot", where+".author"); err != nil {
		return nil, err
	}
	if m.everyone, err = boolField(o, "mention_everyone", where); err != nil {
		return nil, err
	}
	users, err := arrayField(o, "mentions", where)
	if err != nil {
		return nil, err
	}
	for position, entry := range users {
		mentioned, isObject := entry.(object)
		if !isObject || mentioned == nil {
			return nil, malformed("%s.mentions[%d] is %s, not an object", where, position, kindOf(entry))
		}
		id, err := idField(mentioned, "id", fmt.Sprintf("%s.mentions[%d]", where, position), true)
		if err != nil {
			return nil, err
		}
		m.users = append(m.users, id)
	}
	roles, err := arrayField(o, "mention_roles", where)
	if err != nil {
		return nil, err
	}
	for position, entry := range roles {
		id, isString := entry.(string)
		if !isString || !watchID.MatchString(id) {
			return nil, malformed("%s.mention_roles[%d] is not a string id", where, position)
		}
		m.roles = append(m.roles, id)
	}
	attachments, err := arrayField(o, "attachments", where)
	if err != nil {
		return nil, err
	}
	for position, entry := range attachments {
		attachment, isObject := entry.(object)
		if !isObject || attachment == nil {
			return nil, malformed("%s.attachments[%d] is %s, not an object", where, position, kindOf(entry))
		}
		name, err := stringField(attachment, "filename", fmt.Sprintf("%s.attachments[%d]", where, position))
		if err != nil {
			return nil, err
		}
		m.attachments = append(m.attachments, name)
	}
	reference, err := objectField(o, "message_reference", where)
	if err != nil {
		return nil, err
	}
	// Only a reply (message type 19) replies: a pin notice (6), a thread starter (21) or a crosspost (0) also
	// carries a message_reference. Without a type (a minimal payload) the reference decides. The reference is
	// checked, and its message id printed, whatever the type.
	replyType := true
	if kind, hasKind := field(o, "type"); hasKind {
		number, isNumber := kind.(jsonvalue.Number)
		if !isNumber {
			return nil, malformed("%s.type is %s, not a number", where, kindOf(kind))
		}
		replyType = string(number) == "19"
	}
	if reference != nil {
		kind, hasKind := field(reference, "type")
		if hasKind {
			number, isNumber := kind.(jsonvalue.Number)
			if !isNumber {
				return nil, malformed("%s.message_reference.type is %s, not a number", where, kindOf(kind))
			}
			m.reply = replyType && string(number) == "0" // 1 is a forward
		} else {
			m.reply = replyType
		}
		if m.referencedID, err = idField(reference, "message_id", where+".message_reference", false); err != nil {
			return nil, err
		}
	}
	referenced, err := objectField(o, "referenced_message", where)
	if err != nil {
		return nil, err
	}
	if referenced != nil {
		refAuthor, err := objectField(referenced, "author", where+".referenced_message")
		if err != nil {
			return nil, err
		}
		if refAuthor == nil {
			return nil, malformed("%s.referenced_message has no author", where)
		}
		if m.referencedAuthor, err = idField(refAuthor, "id", where+".referenced_message.author", true); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// checkPage is a page of messages: an array of message objects, sorted by id (oldest first), duplicates dropped.
func checkPage(value any, channelID string) ([]*watchMessage, error) {
	items, err := asArray(value, "messages")
	if err != nil {
		return nil, err
	}
	page := make([]*watchMessage, 0, len(items))
	for index, entry := range items {
		m, err := checkMessage(entry, index, channelID)
		if err != nil {
			return nil, err
		}
		page = append(page, m)
	}
	slices.SortStableFunc(page, func(x, y *watchMessage) int { return compareIDs(x.id, y.id) })
	return slices.CompactFunc(page, func(x, y *watchMessage) bool { return x.id == y.id }), nil
}

// watchFilter is what makes a message a match.
type watchFilter struct {
	botID, roleID     string // roleID: the bot's managed role in this server ("": none)
	mentions, replies bool
	from, owners      map[string]bool
	note              func(string)
}

// match: never the bot's own messages; then the --from allow-list (by id); then, when --mentions-bot or
// --replies-to-bot is given, at least one of them. @everyone and @here never count as a mention of the bot.
func (f *watchFilter) match(m *watchMessage) bool {
	if m.authorID == f.botID {
		return false
	}
	if len(f.from) > 0 && !f.from[m.authorID] {
		return false
	}
	if !f.mentions && !f.replies {
		return true
	}
	if f.mentions && (slices.Contains(m.users, f.botID) || (f.roleID != "" && slices.Contains(m.roles, f.roleID))) {
		return true
	}
	if f.replies && m.reply {
		if m.referencedAuthor == f.botID {
			return true
		}
		if m.referencedAuthor == "" {
			f.note(fmt.Sprintf("watch: message %s replies to a message Discord did not return (deleted): not "+
				"counted as a reply to the bot", m.id))
		}
	}
	return false
}

// record is the printed object: a stable schema, the author's identity by id only (executive: the author is one of
// the --owner ids; an identity fact that grants nothing: the content stays untrusted).
func (f *watchFilter) record(m *watchMessage) object {
	strs := func(values []string) []any {
		out := make([]any, len(values))
		for index, value := range values {
			out[index] = value
		}
		return out
	}
	var referenced any
	if m.referencedID != "" {
		referenced = m.referencedID
	}
	return newObject("id", m.id, "channel_id", m.channelID, "timestamp", m.timestamp,
		"author", newObject("id", m.authorID, "username", m.authorName, "bot", m.authorBot),
		"mentions", newObject("users", strs(m.users), "roles", strs(m.roles)),
		"referenced_message_id", referenced, "content", m.content, "attachments", strs(m.attachments),
		"executive", f.owners[m.authorID])
}

// Cursor file ------------------------------------------------------------------

// cursorFile is a watch's persistent cursor: a one-line JSON object {"channel_id": ..., "after": ...}, replaced
// atomically, and its lock (the path with .lock appended, held while the watcher runs; left in place).
type cursorFile struct {
	path string
	lock *os.File
}

// lockCursor takes the cursor file's lock or refuses: one watcher per cursor file.
func lockCursor(path string) (*cursorFile, error) {
	lockPath := path + ".lock"
	file, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, watchError(ExitCursor, "cannot open the cursor lock %s: %v", lockPath, describeOSError(err))
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		holder, _ := io.ReadAll(io.LimitReader(file, 32))
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			pid := strings.TrimSpace(string(holder))
			if _, numeric := strconv.Atoi(pid); numeric != nil {
				pid = "unknown"
			}
			return nil, watchError(ExitCursor, "another watcher (pid %s) holds %s: one watcher per cursor file",
				pid, lockPath)
		}
		return nil, watchError(ExitCursor, "cannot lock %s: %v", lockPath, err)
	}
	if err := file.Truncate(0); err == nil {
		file.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return &cursorFile{path: path, lock: file}, nil
}

func (c *cursorFile) close() { c.lock.Close() }

// read returns the file's channel and cursor ("" and "" when there is no file yet).
func (c *cursorFile) read() (string, string, error) {
	data, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", watchError(ExitCursor, "cannot read the cursor file %s: %v", c.path, describeOSError(err))
	}
	refuse := func() (string, string, error) {
		return "", "", watchError(ExitCursor, "%s is not a loomcord watch cursor file (want {\"channel_id\": ..., "+
			"\"after\": ...}); move it away or name another --cursor-file", c.path)
	}
	value, err := jsonvalue.Decode(data)
	o, isObject := value.(object)
	if err != nil || !isObject || o == nil {
		return refuse()
	}
	channel, channelOK := get(o, "channel_id").(string)
	after, afterOK := get(o, "after").(string)
	if !channelOK || !afterOK || !watchID.MatchString(channel) || !watchID.MatchString(after) {
		return refuse()
	}
	return channel, after, nil
}

// write replaces the file atomically (a temporary file in the same directory, synced, then renamed over it).
func (c *cursorFile) write(channelID, after string) error {
	failed := func(err error) error {
		return watchError(ExitCursor, "cannot write the cursor file %s: %v", c.path, describeOSError(err))
	}
	temp, err := os.CreateTemp(filepath.Dir(c.path), "."+filepath.Base(c.path)+".tmp-*")
	if err != nil {
		return failed(err)
	}
	defer os.Remove(temp.Name()) // gone after the rename; removes a leftover on failure
	line := oneLine(newObject("channel_id", channelID, "after", after)) + "\n"
	if _, err := temp.WriteString(line); err != nil {
		temp.Close()
		return failed(err)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return failed(err)
	}
	if err := temp.Close(); err != nil {
		return failed(err)
	}
	if err := os.Rename(temp.Name(), c.path); err != nil {
		return failed(err)
	}
	return nil
}

func describeOSError(err error) string {
	var pathError *os.PathError
	if errors.As(err, &pathError) {
		return pathError.Err.Error()
	}
	return err.Error()
}

// The command -------------------------------------------------------------------

// watchMaxFailures is how many polls in a row may fail transiently (a network error, 5xx after the client's retries,
// an exhausted rate limit) before watch exits ExitTransient.
const watchMaxFailures = 5

// watchPage is how many messages one poll asks for; a full page is followed at once by the next.
const watchPage = 100

// classify maps a request's error to watch's exit codes: 401 ExitAuth, 403 ExitPermission, a non-JSON answer
// ExitMalformed; transient reports a network error, 5xx or exhausted rate limit (retried a bounded number of times).
func classify(err error) (out error, transient bool) {
	var discord *DiscordError
	if !errors.As(err, &discord) {
		return err, false
	}
	switch {
	case discord.Malformed:
		return watchError(ExitMalformed, "malformed payload: %s", discord.Message), false
	case discord.Status == 401:
		return watchError(ExitAuth, "%s; never re-arm: the token must be set or rotated", discord.Message), false
	case discord.Status == 403:
		return watchError(ExitPermission, "%s; never re-arm: grant the permission or intent first",
			discord.Message), false
	case discord.Status == 429, discord.Status >= 500, discord.Status == 0 && strings.HasPrefix(discord.Message,
		"network error"):
		return err, true
	}
	return err, false
}

// fail is a request error as watch exits on it at once (transient ones included: only polls are retried).
func fail(err error) error {
	out, transient := classify(err)
	if transient {
		return watchError(ExitTransient, "%s", out.Error())
	}
	return out
}

type watchOptions struct {
	interval, maxInterval, heartbeat float64
}

func (a *App) watchOptions() (watchOptions, *watchFilter, error) {
	var options watchOptions
	durations := []struct {
		flag, text string
		target     *float64
	}{{"--interval", a.args.Interval, &options.interval}, {"--max-interval", a.args.MaxInterval, &options.maxInterval},
		{"--heartbeat", a.args.Heartbeat, &options.heartbeat}}
	for _, d := range durations {
		seconds, err := parseDuration(d.text)
		if err != nil {
			return options, nil, err
		}
		*d.target = seconds
	}
	if options.interval < 2 {
		return options, nil, usageError("--interval is at least 2s")
	}
	if options.maxInterval < options.interval {
		return options, nil, usageError("--max-interval is at least --interval")
	}
	if options.heartbeat < 1 {
		return options, nil, usageError("--heartbeat is at least 1s")
	}
	if a.args.After != "" && !watchID.MatchString(a.args.After) {
		return options, nil, usageError(fmt.Sprintf("--after takes a message id, not %s", repr(a.args.After)))
	}
	filter := &watchFilter{mentions: a.args.MentionsBot, replies: a.args.RepliesToBot, from: map[string]bool{},
		owners: map[string]bool{}}
	for _, list := range []struct {
		flag   string
		values []string
		set    map[string]bool
	}{{"--from", a.args.WatchFrom, filter.from}, {"--owner", a.args.Owners, filter.owners}} {
		for _, value := range list.values {
			if !userID.MatchString(value) {
				return options, nil, usageError(fmt.Sprintf("%s takes a user id, not %s (watch never matches names)",
					list.flag, repr(value)))
			}
			list.set[value] = true
		}
	}
	return options, filter, nil
}

// cmdWatch watches one channel or thread: --once prints the first match as one JSON object and exits 0;
// otherwise it prints one JSON object per line per match until it fails or is interrupted.
func (a *App) cmdWatch() (err error) {
	defer func() { // a lookup's malformed answer (the shared client raises *Unexpected) is malformed here too
		if recovered := recover(); recovered != nil {
			unexpected, ok := recovered.(*Unexpected)
			if !ok {
				panic(recovered)
			}
			err = watchError(ExitMalformed, "malformed payload: %s", unexpected.Error())
		}
	}()
	options, filter, err := a.watchOptions()
	if err != nil {
		return err
	}
	note := a.client.onNote
	filter.note = note
	var cursorStore *cursorFile
	storedChannel, storedAfter := "", ""
	if a.args.CursorFile != "" {
		if cursorStore, err = lockCursor(a.args.CursorFile); err != nil {
			return err
		}
		defer cursorStore.close()
		if storedChannel, storedAfter, err = cursorStore.read(); err != nil {
			return err
		}
	}
	me, err := a.client.getMe()
	if err != nil {
		return fail(err)
	}
	if filter.botID, err = idField(me, "id", "the bot's user", true); err != nil {
		return err
	}
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return fail(err)
	}
	channelID, err := idField(channel, "id", "the channel", true)
	if err != nil {
		return err
	}
	guildID, err := idField(channel, "guild_id", "the channel", false)
	if err != nil {
		return err
	}
	if storedChannel != "" && storedChannel != channelID {
		return watchError(ExitCursor, "%s was written for channel %s, not %s: one cursor file per channel",
			a.args.CursorFile, storedChannel, channelID)
	}
	if filter.mentions && guildID != "" {
		if filter.roleID, err = a.managedRole(guildID, filter.botID); err != nil {
			return err
		}
		if filter.roleID == "" {
			note("watch: the bot has no managed role in this server: only mentions of the bot's user match")
		}
	}
	cursor, write := a.args.After, a.args.After != ""
	if cursor == "" {
		cursor = storedAfter
	}
	if cursor == "" { // a first run: from the newest message now
		if cursor, err = a.newestID(channelID); err != nil {
			return err
		}
		write = true
	}
	save := func(after string) error {
		if cursorStore == nil {
			return nil
		}
		return cursorStore.write(channelID, after)
	}
	if write {
		if err := save(cursor); err != nil {
			return err
		}
	}
	saved := cursor
	mode := "continuous (JSON lines)"
	if a.args.Once {
		mode = "--once"
	}
	note(fmt.Sprintf("watch: %s after %s, %s, every %ss up to %ss", channelLabel(channel), cursor, mode,
		formatSeconds(options.interval), formatSeconds(options.maxInterval)))
	interval := options.interval
	lastBeat := a.client.clock()
	polls, matches, failures := 0, 0, 0
	for {
		if now := a.client.clock(); now-lastBeat >= options.heartbeat {
			lastBeat = now
			note(fmt.Sprintf("watch: heartbeat: channel %s, cursor %s, %d polls, %d matches, %d failed polls in a row",
				channelID, cursor, polls, matches, failures))
		}
		value, err := a.client.request("GET", "/channels/"+channelID+"/messages",
			Query{{"limit", watchPage}, {"after", cursor}}, nil, "", nil)
		polls++
		if err != nil {
			out, transient := classify(err)
			if !transient {
				return out
			}
			failures++
			if failures >= watchMaxFailures {
				return watchError(ExitTransient, "%s; %d polls in a row failed", out.Error(), failures)
			}
			note(fmt.Sprintf("watch: poll failed (%d of %d in a row): %s; retrying in %ss", failures,
				watchMaxFailures, out.Error(), formatSeconds(options.maxInterval)))
			if err := a.client.sleep(options.maxInterval); err != nil {
				return err
			}
			continue
		}
		failures = 0
		page, err := checkPage(value, channelID)
		if err != nil {
			return err
		}
		fresh := page[:0:0]
		for _, m := range page {
			if compareIDs(m.id, cursor) > 0 {
				fresh = append(fresh, m)
			}
		}
		for _, m := range fresh {
			if !filter.match(m) {
				cursor = m.id // filtered out: dealt with
				continue
			}
			if err := a.printRecord(filter.record(m)); err != nil {
				return err
			}
			matches++
			cursor = m.id
			if err := save(cursor); err != nil {
				return err
			}
			saved = cursor
			if err := a.ack(channelID, m.id); err != nil {
				return err
			}
			if a.args.Once {
				return nil
			}
		}
		if saved != cursor {
			if err := save(cursor); err != nil {
				return err
			}
			saved = cursor
		}
		if len(page) >= watchPage && len(fresh) > 0 {
			continue // a full page: more may follow at once
		}
		if len(fresh) > 0 { // traffic: back to --interval
			interval = options.interval
		}
		if err := a.client.sleep(interval); err != nil {
			return err
		}
		if len(fresh) == 0 { // quiet: x1.5 up to --max-interval
			interval = min(interval*1.5, options.maxInterval)
		}
	}
}

// formatSeconds is a duration in seconds without a needless fraction (10, 22.5).
func formatSeconds(seconds float64) string { return strconv.FormatFloat(seconds, 'f', -1, 64) }

// printRecord writes one match as one JSON line and flushes it, before the cursor moves past it.
func (a *App) printRecord(record object) error {
	if _, err := fmt.Fprintln(a.out, oneLine(record)); err != nil {
		return discordError("cannot write the match to stdout: " + err.Error())
	}
	if flusher, ok := a.out.(interface{ Flush() error }); ok {
		if err := flusher.Flush(); err != nil {
			return discordError("cannot flush stdout: " + err.Error())
		}
	}
	return nil
}

// ack adds --ack's reaction to a match, after it is printed and the cursor written; a failure exits ExitAck.
func (a *App) ack(channelID, messageID string) error {
	if a.args.Ack == "" {
		return nil
	}
	requestPath := reactionPath(channelID, messageID, a.args.Ack)
	if a.args.DryRun {
		a.client.onNote(fmt.Sprintf("dry run: would react %s to %s (PUT %s)", a.args.Ack, messageID, requestPath))
		return nil
	}
	if _, err := a.client.request("PUT", requestPath, nil, nil, "", nil); err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return watchError(ExitAck, "the match %s is printed and the cursor is past it, but --ack %s failed: %s",
			messageID, a.args.Ack, err.Error())
	}
	return nil
}

// managedRole is the id of the bot's managed role in a server ("" when it has none): one GET of the roles.
func (a *App) managedRole(guildID, botID string) (string, error) {
	value, err := a.client.request("GET", "/guilds/"+guildID+"/roles", nil, nil, "", nil)
	if err != nil {
		return "", fail(err)
	}
	roles, err := asArray(value, "roles")
	if err != nil {
		return "", err
	}
	for index, entry := range roles {
		role, ok := entry.(object)
		if !ok || role == nil {
			return "", malformed("role %d is %s, not an object", index, kindOf(entry))
		}
		where := fmt.Sprintf("role %d", index)
		id, err := idField(role, "id", where, true)
		if err != nil {
			return "", err
		}
		tags, err := objectField(role, "tags", where)
		if err != nil {
			return "", err
		}
		if tags == nil {
			continue
		}
		owner, err := idField(tags, "bot_id", where+".tags", false)
		if err != nil {
			return "", err
		}
		if owner == botID {
			return id, nil
		}
	}
	return "", nil
}

// newestID is the channel's newest message id now, or the channel's own id when it has none (every message in it is
// newer than the channel).
func (a *App) newestID(channelID string) (string, error) {
	value, err := a.client.request("GET", "/channels/"+channelID+"/messages", Query{{"limit", 1}}, nil, "", nil)
	if err != nil {
		return "", fail(err)
	}
	page, err := checkPage(value, channelID)
	if err != nil {
		return "", err
	}
	if len(page) == 0 {
		return channelID, nil
	}
	return page[len(page)-1].id, nil
}

// reactionPath is the bot's own reaction on a message (unicode emoji or name:id).
func reactionPath(channelID, messageID, emoji string) string {
	return "/channels/" + channelID + "/messages/" + messageID + "/reactions/" +
		quoteEmoji(strings.TrimPrefix(strings.Trim(emoji, "<>:"), "a:")) + "/@me"
}

// cmdAck marks a message: the bot's --emoji reaction (👀: seen, working on it); with --done it swaps that for
// --done-emoji (✅): adds it first, then removes the first, so a failure never leaves the message unmarked.
func (a *App) cmdAck() error {
	if !snowflake.MatchString(a.args.Message) {
		return usageError(fmt.Sprintf("ack takes a message id, not %s", repr(a.args.Message)))
	}
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	channelID, label, message := itemStr(channel, "id"), channelLabel(channel), a.args.Message
	seen, done := a.args.AckEmoji, a.args.DoneEmoji
	if !a.args.Done {
		plan := &Plan{Description: fmt.Sprintf("react %s to %s in %s", seen, message, label), Method: "PUT",
			Path: reactionPath(channelID, message, seen)}
		result, err := a.apply(plan)
		return a.done(plan, result, err)
	}
	description := fmt.Sprintf("swap the bot's %s for %s on %s in %s", seen, done, message, label)
	plans := []*Plan{
		{Description: fmt.Sprintf("react %s to %s", done, message), Method: "PUT",
			Path: reactionPath(channelID, message, done)},
		{Description: fmt.Sprintf("remove the bot's %s from %s", seen, message), Method: "DELETE",
			Path: reactionPath(channelID, message, seen)},
	}
	ran, err := a.applyAll(description, plans, []string{"add " + done, "remove the bot's " + seen})
	if err != nil || !ran {
		return err
	}
	a.emit(newObject("ok", true, "channel_id", channelID, "message_id", message, "added", done, "removed", seen),
		"ok: "+description)
	return nil
}
