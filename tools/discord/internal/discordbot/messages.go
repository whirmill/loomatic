package discordbot

// Messages and threads (the Python's messages module).

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"slices"
	"strings"
	"syscall"
)

// checkedFile is an --attach file checked before any request: its path and size.
type checkedFile struct {
	path string
	size int64
}

// checkAttachments checks --attach files before any request: at most maxAttachments, each a regular readable file
// within an explicit --max-bytes (maxBytes < 0: none given).
func checkAttachments(paths []string, maxBytes int64) ([]checkedFile, error) {
	if len(paths) > maxAttachments {
		return nil, usageError(fmt.Sprintf("%d attachments; Discord allows %d per message", len(paths), maxAttachments))
	}
	var found []checkedFile
	for _, text := range paths {
		name := pathText(expandUser(text))
		info, err := os.Stat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, usageError(fmt.Sprintf("--attach %s: no such file", text))
		}
		if err != nil {
			return nil, usageError(fmt.Sprintf("--attach %s: %s", text, osErrorText(err)))
		}
		if !info.Mode().IsRegular() {
			return nil, usageError(fmt.Sprintf("--attach %s: not a regular file", text))
		}
		if syscall.Access(name, 4) != nil { // os.access(path, os.R_OK)
			return nil, usageError(fmt.Sprintf("--attach %s: not readable", text))
		}
		if maxBytes >= 0 && info.Size() > maxBytes {
			return nil, usageError(fmt.Sprintf("--attach %s: %d bytes, over --max-bytes %d", text, info.Size(), maxBytes))
		}
		found = append(found, checkedFile{name, info.Size()})
	}
	return found, nil
}

// readUploads reads the checked files, each once and within limit bytes (source says whose limit); the name Discord
// shows is the basename.
func readUploads(found []checkedFile, limit int64, source string) ([]Upload, error) {
	var uploads []Upload
	for _, file := range found {
		handle, err := os.Open(file.path)
		if err != nil {
			return nil, usageError(fmt.Sprintf("--attach %s: %s", file.path, osErrorText(err)))
		}
		data, err := io.ReadAll(io.LimitReader(handle, limit+1)) // a file that grew since the check still cannot pass
		handle.Close()
		if err != nil {
			return nil, usageError(fmt.Sprintf("--attach %s: %s", file.path, osErrorText(err)))
		}
		if size := max(file.size, int64(len(data))); size > limit {
			return nil, usageError(fmt.Sprintf("--attach %s: %d bytes, over %s", file.path, size, source))
		}
		uploads = append(uploads, newUpload(baseName(file.path), data))
	}
	return uploads, nil
}

// webhook finds a webhook by id, or by exact name among the --guild's webhooks (never guessed).
func (a *App) webhook(ref string) (object, error) {
	if snowflake.MatchString(strip(ref)) {
		value, err := a.client.request("GET", "/webhooks/"+strip(ref), nil, nil, "", nil)
		if err != nil {
			return nil, err
		}
		return asObject(value), nil
	}
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return nil, err
	}
	value, err := a.client.request("GET", "/guilds/"+itemStr(g, "id")+"/webhooks", nil, nil, "", nil)
	if err != nil {
		return nil, err
	}
	var hooks []object
	for _, h := range objects(value) {
		if casefold(orStr(h, "name")) == casefold(strip(ref)) {
			hooks = append(hooks, h)
		}
	}
	if len(hooks) != 1 {
		message := fmt.Sprintf("webhook %s matches %d webhooks in %s", repr(ref), len(hooks), itemStr(g, "name"))
		if len(hooks) > 0 {
			listed := make([]string, len(hooks))
			for index, h := range hooks {
				listed[index] = fmt.Sprintf("%s (%s)", itemStr(h, "name"), itemStr(h, "id"))
			}
			message += "; use the id: " + strings.Join(listed, ", ")
		}
		return nil, usageError(message)
	}
	return hooks[0], nil
}

// uploadLimit is the largest file Discord takes in this channel's server (by its boost tier), and why.
func (a *App) uploadLimit(channel object) (int64, string, error) {
	if a.args.Given("send_max_bytes") {
		return a.args.SendMaxBytes, fmt.Sprintf("--max-bytes %d", a.args.SendMaxBytes), nil
	}
	var tier any = 0
	name := "a server without boosts"
	if guildID := get(channel, "guild_id"); truthy(guildID) {
		value, err := a.client.request("GET", "/guilds/"+str(guildID), nil, nil, "", nil)
		if err != nil {
			return 0, "", err
		}
		if !truthy(value) {
			value = newObject()
		}
		if tier = get(value, "premium_tier"); !truthy(tier) {
			tier = 0
		}
		name = orStr(value, "name")
		if name == "" {
			name = itemStr(channel, "guild_id")
		}
	}
	limit := int64(100 << 20) // max(UPLOAD_LIMITS.values())
	if number, ok := asInt(tier); ok && isNumber(tier) {
		if known, found := uploadLimits[number]; found {
			limit = known
		}
	}
	return limit, fmt.Sprintf("%d MiB, the per-file upload limit of %s (boost tier %s; --max-bytes to override)",
		limit/(1<<20), name, str(tier)), nil
}

func (a *App) textSource(hasAttach bool) textSource {
	return textSource{words: a.args.Text, file: a.args.File, hasAttach: hasAttach}
}

func (a *App) cmdSend() error {
	// Text and files are checked before any request; the server's size limit right after its lookups.
	maxBytes := int64(-1)
	if a.args.Given("send_max_bytes") {
		maxBytes = a.args.SendMaxBytes
	}
	found, err := checkAttachments(a.args.Attach, maxBytes)
	if err != nil {
		return err
	}
	text, err := messageText(a.textSource(true), a.readStdin, len(found) == 0)
	if err != nil {
		return err
	}
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	var uploads []Upload
	if len(found) > 0 {
		limit, source, err := a.uploadLimit(channel)
		if err != nil {
			return err
		}
		if uploads, err = readUploads(found, limit, source); err != nil {
			return err
		}
	}
	body := newObject()
	if text != "" {
		body.Set("content", text)
	}
	body.Set("allowed_mentions", newObject("parse", []any{"users", "roles"}, "replied_user", true))
	if a.args.ReplyTo != "" {
		body.Set("message_reference", newObject("message_id", a.args.ReplyTo, "fail_if_not_exists", false))
	}
	withFiles := ""
	if len(uploads) > 0 {
		plural := ""
		if len(uploads) > 1 {
			plural = "s"
		}
		withFiles = fmt.Sprintf(" with %d attachment%s", len(uploads), plural)
	}
	description := fmt.Sprintf("send a message%s to %s", withFiles, channelLabel(channel))
	if a.args.ReplyTo != "" {
		description += " in reply to " + a.args.ReplyTo
	}
	hint := ""
	if threadTypes.has(get(channel, "type")) {
		hint = "Send Messages in Threads"
		if len(uploads) > 0 {
			hint += " and Attach Files"
		}
		hint += " (an archived or locked thread also refuses)"
	}
	result, err := a.apply(&Plan{Description: description, Method: "POST",
		Path: "/channels/" + itemStr(channel, "id") + "/messages", Body: body, ThreadHint: hint, Files: uploads})
	if err != nil || result == nil {
		return err
	}
	// Signed attachment URLs (the new files', a replied-to message's) only with --show-url.
	shown := hideAttachmentURLs([]any{result}, a.args.ShowURL)[0]
	var attached []string
	for _, attachment := range orList(get(shown, "attachments")) {
		attached = append(attached, fmt.Sprintf("%s (%s bytes)", str(get(attachment, "filename")),
			str(get(attachment, "size"))))
	}
	line := fmt.Sprintf("sent %s to %s", itemStr(shown, "id"), channelLabel(channel))
	if len(attached) > 0 {
		line += " with " + strings.Join(attached, ", ")
	}
	a.emit(shown, line)
	return nil
}

func (a *App) cmdThreadCreate() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	name := strip(a.args.Name)
	if length := len([]rune(name)); length < 1 || length > 100 {
		return usageError("a thread name is 1-100 characters")
	}
	label := channelLabel(channel)
	if threadTypes.has(get(channel, "type")) {
		return usageError(label + " is already a thread; name its parent channel")
	}
	if a.args.Private && a.args.Message != "" {
		return usageError("a thread started on a message is public; drop --private or --message")
	}
	body := newObject("name", name)
	if a.args.AutoArchive != 0 {
		body.Set("auto_archive_duration", a.args.AutoArchive)
	}
	var plan *Plan
	if a.args.Message != "" {
		plan = &Plan{Description: fmt.Sprintf("start thread %s on message %s in %s", repr(name), a.args.Message, label),
			Method: "POST", Path: "/channels/" + itemStr(channel, "id") + "/messages/" + a.args.Message + "/threads",
			Body: body, ThreadHint: "Create Public Threads (and Read Message History) in that channel"}
	} else {
		if pyEq(get(channel, "type"), 15) || pyEq(get(channel, "type"), 16) {
			return usageError(label + " is a forum: a post needs a first message; " +
				"start the thread from a message (--message) in a text channel instead")
		}
		kind, visibility, hint := 11, "public", "Create Public Threads"
		if a.args.Private {
			kind, visibility, hint = 12, "private", "Create Private Threads"
		}
		body.Set("type", kind)
		plan = &Plan{Description: fmt.Sprintf("create %s thread %s in %s", visibility, repr(name), label),
			Method: "POST", Path: "/channels/" + itemStr(channel, "id") + "/threads", Body: body,
			ThreadHint: hint + " in that channel"}
	}
	result, err := a.apply(plan)
	if err != nil || result == nil {
		return err
	}
	same := ""
	if a.args.Message != "" {
		same = " (Discord gives a thread started on a message that message's id)"
	}
	a.emit(result, fmt.Sprintf("created thread %s %s in %s%s; post with: discord send %s '...'", itemStr(result, "id"),
		repr(get(result, "name")), label, same, itemStr(result, "id")))
	return nil
}

func (a *App) cmdEdit() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	text, err := messageText(a.textSource(false), a.readStdin, true)
	if err != nil {
		return err
	}
	plan := &Plan{Description: fmt.Sprintf("edit message %s in %s", a.args.Message, channelLabel(channel)),
		Method: "PATCH", Path: "/channels/" + itemStr(channel, "id") + "/messages/" + a.args.Message,
		Body: newObject("content", text)}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

// quoteEmoji is urllib.parse.quote(emoji, safe=":").
func quoteEmoji(text string) string {
	var out strings.Builder
	for _, b := range []byte(text) {
		if b == ':' || b == '_' || b == '.' || b == '-' || b == '~' || (b >= '0' && b <= '9') ||
			(b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
			out.WriteByte(b)
		} else {
			fmt.Fprintf(&out, "%%%02X", b)
		}
	}
	return out.String()
}

// cmdReact: react adds the bot's reaction, unreact removes it (only the bot's own).
func (a *App) cmdReact() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	emoji := quoteEmoji(strings.TrimPrefix(strings.Trim(a.args.Emoji, "<>:"), "a:"))
	requestPath := "/channels/" + itemStr(channel, "id") + "/messages/" + a.args.Message + "/reactions/" + emoji + "/@me"
	label := channelLabel(channel)
	plan := &Plan{Description: fmt.Sprintf("react %s to %s in %s", a.args.Emoji, a.args.Message, label),
		Method: "PUT", Path: requestPath}
	if a.args.Command == "unreact" {
		plan = &Plan{Description: fmt.Sprintf("remove the bot's %s from %s in %s", a.args.Emoji, a.args.Message, label),
			Method: "DELETE", Path: requestPath}
	}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

// pyRound is Python's round() to an int (halves to even).
func pyRound(value float64) int64 { return int64(math.RoundToEven(value)) }

// cmdTyping shows the bot typing: once (Discord shows it about 10 s), or with --for refreshed every few seconds
// until the duration ends or the bot posts in the channel (then Discord has already cleared it).
func (a *App) cmdTyping() error {
	seconds := 0.0
	if a.args.Duration != "" {
		var err error
		if seconds, err = parseDuration(a.args.Duration); err != nil {
			return err
		}
	}
	if seconds > typingMax {
		return usageError(fmt.Sprintf("--for is at most %.0fm", typingMax/60))
	}
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	label := channelLabel(channel)
	description := "show the bot typing in " + label
	if seconds != 0 {
		description += fmt.Sprintf(" for up to %s s", formatFixed0(seconds))
	}
	hint := ""
	if threadTypes.has(get(channel, "type")) {
		hint = "Send Messages in Threads (an archived or locked thread also refuses)"
	}
	channelID := itemStr(channel, "id")
	plan := &Plan{Description: description, Method: "POST", Path: "/channels/" + channelID + "/typing", ThreadHint: hint}
	if _, err := a.apply(plan); err != nil { // a dry run only prints it
		return err
	}
	if a.args.DryRun {
		return nil
	}
	if seconds == 0 {
		a.emit(newObject("channel_id", item(channel, "id"), "typing", true),
			fmt.Sprintf("typing in %s (Discord shows it about 10 s, or until the bot posts)", label))
		return nil
	}
	me, err := a.client.getMe()
	if err != nil {
		return err
	}
	ownID := item(me, "id")
	// Messages after this cursor are new; an empty channel starts from now.
	cursor := orStr(channel, "last_message_id")
	if cursor == "" {
		cursor = fmt.Sprint((a.now().UnixMilli() - discordEpochMS) << 22)
	}
	start := a.client.clock()
	deadline := start + seconds
	var posted any
	for {
		pause := math.Min(typingRefresh, deadline-a.client.clock())
		if pause <= 0 {
			break
		}
		if err := a.client.sleep(pause); err != nil {
			return err
		}
		value, err := a.client.request("GET", "/channels/"+channelID+"/messages",
			Query{{"limit", 100}, {"after", cursor}}, nil, "", nil)
		if err != nil {
			return err
		}
		batch := orList(value)
		var mine []any
		for _, m := range batch {
			author := get(m, "author")
			if !truthy(author) {
				author = newObject()
			}
			if pyEq(get(author, "id"), ownID) {
				mine = append(mine, m)
			}
		}
		if len(mine) > 0 {
			posted = item(sortByID(mine)[0], "id")
			break
		}
		if len(batch) > 0 {
			newest := slices.MaxFunc(slices.Clone(batch), func(x, y any) int {
				return pyIntBig(item(x, "id")).Cmp(pyIntBig(item(y, "id")))
			})
			cursor = itemStr(newest, "id")
		}
		if a.client.clock() >= deadline {
			break
		}
		if _, err := a.apply(plan); err != nil {
			return err
		}
	}
	elapsed := pyRound(a.client.clock() - start)
	ended, tail := "timeout", "--for ended"
	if posted != nil {
		ended, tail = "posted", "the bot posted "+str(posted)
	}
	a.emit(newObject("channel_id", item(channel, "id"), "seconds", elapsed, "ended", ended, "message_id", posted),
		fmt.Sprintf("stopped typing in %s after %d s: %s", label, elapsed, tail))
	return nil
}

func (a *App) cmdPin() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	verb, method := "pin", "PUT"
	if a.args.Command != "pin" {
		verb, method = "unpin", "DELETE"
	}
	plan := &Plan{Description: fmt.Sprintf("%s message %s in %s", verb, a.args.Message, channelLabel(channel)),
		Method: method, Path: "/channels/" + itemStr(channel, "id") + "/messages/pins/" + a.args.Message,
		Reason: a.args.Reason}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

func (a *App) cmdMessageDelete() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	var ids []string
	seen := map[string]bool{}
	for _, id := range a.args.Messages {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	label := channelLabel(channel)
	var plan *Plan
	if len(ids) == 1 {
		plan = &Plan{Description: fmt.Sprintf("DELETE message %s in %s", ids[0], label), Method: "DELETE",
			Path: "/channels/" + itemStr(channel, "id") + "/messages/" + ids[0], Destructive: true}
	} else {
		if len(ids) > 100 {
			return usageError("bulk delete takes at most 100 messages")
		}
		messages := make([]any, len(ids))
		for index, id := range ids {
			messages[index] = id
		}
		plan = &Plan{Description: fmt.Sprintf("DELETE %d messages in %s: %s", len(ids), label, strings.Join(ids, ", ")),
			Method: "POST", Path: "/channels/" + itemStr(channel, "id") + "/messages/bulk-delete",
			Body: newObject("messages", messages), Destructive: true}
	}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}
