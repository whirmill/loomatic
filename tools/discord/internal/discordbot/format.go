package discordbot

// Text for people: labels, messages, names, sizes (the Python's format module).

import (
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

func userLabel(user any) string {
	globalName, username := get(user, "global_name"), get(user, "username")
	name := "?"
	switch {
	case truthy(globalName):
		name = str(globalName)
	case truthy(username):
		name = str(username)
	}
	if truthy(globalName) && truthy(username) {
		return fmt.Sprintf("%s (@%s)", name, str(username))
	}
	return name
}

func channelLabel(channel any) string {
	return fmt.Sprintf("#%s (%s)", str(getOr(channel, "name", "?")), itemStr(channel, "id"))
}

// pySlice is text[:n] on characters.
func pySlice(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n])
}

func formatMessage(message any) string {
	stamp := strings.ReplaceAll(pySlice(orStr(message, "timestamp"), 16), "T", " ")
	var extra []string
	if attachments := get(message, "attachments"); truthy(attachments) {
		extra = append(extra, fmt.Sprintf("+%d attachment(s)", pyLen(attachments)))
	}
	if embeds := get(message, "embeds"); truthy(embeds) {
		extra = append(extra, fmt.Sprintf("+%d embed(s)", pyLen(embeds)))
	}
	reference := get(message, "message_reference")
	if !truthy(reference) {
		reference = newObject()
	}
	if reply := get(reference, "message_id"); truthy(reply) {
		extra = append(extra, "reply to "+str(reply))
	}
	suffix := ""
	if len(extra) > 0 {
		suffix = " [" + strings.Join(extra, "; ") + "]"
	}
	content := getOr(message, "content", "")
	kind := getOr(message, "type", 0)
	if !pyEq(kind, 0) && !pyEq(kind, 19) && !truthy(content) { // a system message (pin, join, thread...) has no text
		label := fmt.Sprintf("system message type %s", str(kind))
		if number, ok := asInt(kind); ok && isNumber(kind) {
			if known, found := systemMessages[number]; found {
				label = known
			}
		}
		content = "(" + label + ")"
	}
	author := get(message, "author")
	if !truthy(author) {
		author = newObject()
	}
	return fmt.Sprintf("%s  %s  %s: %s%s", itemStr(message, "id"), stamp, userLabel(author), str(content), suffix)
}

// pyLen is len() of a list, dict or string.
func pyLen(value any) int {
	switch v := value.(type) {
	case string:
		return utf8.RuneCountInString(v)
	case object:
		return v.Len()
	}
	return len(list(value))
}

// hideWebhookSecret: a webhook's token (and the URL that embeds it) lets anyone post: hidden unless asked.
func hideWebhookSecret(hook any, show bool) object {
	h := asObject(hook)
	if show {
		if truthy(get(h, "token")) && !truthy(get(h, "url")) {
			return h.Copy().Set("url", fmt.Sprintf("https://discord.com/api/webhooks/%s/%s", itemStr(h, "id"),
				itemStr(h, "token")))
		}
		return h
	}
	hidden := newObject()
	for _, key := range h.Keys() {
		if key != "token" && key != "url" {
			value, _ := h.Get(key)
			hidden.Set(key, value)
		}
	}
	if truthy(get(h, "token")) || truthy(get(h, "url")) {
		hidden.Set("token", "(hidden; --show-url)")
	}
	return hidden
}

func webhookLine(hook object, channelNames map[string]any) string {
	kindValue := getOr(hook, "type", 1)
	kind := str(get(hook, "type"))
	if number, ok := asInt(kindValue); ok && isNumber(kindValue) {
		if known, found := map[int64]string{1: "incoming", 2: "follower", 3: "application"}[number]; found {
			kind = known
		}
	}
	channelID := get(hook, "channel_id")
	key := ""
	if truthy(channelID) {
		key = str(channelID)
	}
	where, found := channelNames[key]
	if !found {
		where = channelID
	}
	user := get(hook, "user")
	if !truthy(user) {
		user = newObject()
	}
	line := fmt.Sprintf("%s  %s  #%s  %s", itemStr(hook, "id"), str(get(hook, "name")), str(where), kind)
	if by := get(user, "username"); truthy(by) {
		line += "  by " + str(by)
	}
	if hookURL := get(hook, "url"); truthy(hookURL) {
		line += "\n  url: " + itemStr(hook, "url")
	}
	return line
}

// hideAttachmentURLs: attachment URLs are signed (anyone holding one can fetch the file): dropped unless --show-url.
// Covers each message's attachments and those of a replied-to message.
func hideAttachmentURLs(messages []any, show bool) []any {
	if show {
		return messages
	}
	var hide func(message any) object
	hide = func(message any) object {
		out := asObject(message).Copy()
		if attachments := get(out, "attachments"); truthy(attachments) {
			stripped := []any{}
			for _, attachment := range list(attachments) {
				kept := newObject()
				for _, key := range asObject(attachment).Keys() {
					if key != "url" && key != "proxy_url" {
						value, _ := asObject(attachment).Get(key)
						kept.Set(key, value)
					}
				}
				stripped = append(stripped, kept)
			}
			out.Set("attachments", stripped)
		}
		if referenced, ok := get(out, "referenced_message").(object); ok && referenced != nil {
			out.Set("referenced_message", hide(referenced))
		}
		return out
	}
	out := make([]any, len(messages))
	for index, message := range messages {
		out[index] = hide(message)
	}
	return out
}

var (
	separators = regexp.MustCompile(`[/\\]`)
	controls   = regexp.MustCompile("[\x00-\x1f\x7f]")
)

// safeFilename is a basename only: no path separators, control characters or leading dots; at most maxFilename
// characters.
func safeFilename(name, fallback string) string {
	parts := separators.Split(name, -1)
	name = parts[len(parts)-1]
	name = controls.ReplaceAllString(name, "")
	name = strings.TrimRightFunc(strings.TrimLeftFunc(name, func(r rune) bool { return isPySpace(r) || r == '.' }),
		isPySpace)
	if name == "" {
		name = fallback
	}
	runes := []rune(name)
	if len(runes) > maxFilename {
		stem, suffix, dotted := rpartition(name, ".")
		if dotted && stem != "" {
			suffix = string([]rune(suffix)[:min(16, utf8.RuneCountInString(suffix))])
		} else {
			suffix = ""
		}
		if suffix != "" {
			cut := strings.TrimRightFunc(string(runes[:maxFilename-utf8.RuneCountInString(suffix)-1]), isPySpace)
			return cut + "." + suffix
		}
		return string(runes[:maxFilename])
	}
	return name
}

// rpartition is str.rpartition(separator) as (head, tail, found).
func rpartition(text, separator string) (string, string, bool) {
	index := strings.LastIndex(text, separator)
	if index < 0 {
		return "", text, false
	}
	return text[:index], text[index+len(separator):], true
}

// uniqueFilename is name, or 'stem (2).ext', 'stem (3).ext'... when taken (compared case-insensitively).
func uniqueFilename(name string, taken map[string]bool) string {
	stem, suffix, dotted := rpartition(name, ".")
	if !(dotted && stem != "") {
		stem, suffix = name, ""
	}
	candidate := name
	for n := 1; taken[casefold(candidate)]; {
		n++
		if suffix != "" {
			candidate = fmt.Sprintf("%s (%d).%s", stem, n, suffix)
		} else {
			candidate = fmt.Sprintf("%s (%d)", stem, n)
		}
	}
	taken[casefold(candidate)] = true
	return candidate
}

var sizePattern = regexp.MustCompile(`^\s*(\d+)\s*([kmg]?)i?b?\s*$`)

// parseSize reads --max-bytes: bytes or e.g. 500k, 25m (argparse's type=; the error is its message). A size past
// int64 is math.MaxInt64: no file is that large, so it limits nothing, as the Python's unbounded int.
func parseSize(text string) (int64, error) {
	match := sizePattern.FindStringSubmatch(strings.ToLower(text))
	bad := fmt.Errorf("bad size %s; use bytes or e.g. 500k, 25m", repr(text))
	if match == nil {
		return 0, bad
	}
	number, err := strconv.ParseInt(match[1], 10, 64)
	if errors.Is(err, strconv.ErrRange) {
		number, err = math.MaxInt64, nil
	}
	if err != nil || number <= 0 {
		return 0, bad
	}
	unit := map[string]int64{"": 1, "k": 1 << 10, "m": 1 << 20, "g": 1 << 30}[match[2]]
	if number > math.MaxInt64/unit {
		return math.MaxInt64, nil
	}
	return number * unit, nil
}

var durationPattern = regexp.MustCompile(`^\s*(\d+(?:\.\d+)?)\s*([smhd]?)\s*$`)

func parseDuration(text string) (float64, error) {
	match := durationPattern.FindStringSubmatch(text)
	if match == nil {
		return 0, usageError(fmt.Sprintf("bad duration %s; use e.g. 90, 30s, 10m, 2h, 1d", repr(text)))
	}
	number, _ := strconv.ParseFloat(match[1], 64)
	return number * map[string]float64{"": 1, "s": 1, "m": 60, "h": 3600, "d": 86400}[match[2]], nil
}

// normalized is a wanted order as Discord will show it: voice and stage always after the text-like channels.
func normalized(order []string, kinds map[string]any) []string {
	out := slices.Clone(order)
	slices.SortStableFunc(out, func(a, b string) int {
		x, y := voiceTypes.has(kinds[a]), voiceTypes.has(kinds[b])
		switch {
		case x == y:
			return 0
		case !x:
			return -1
		}
		return 1
	})
	return out
}

// textSource is where a command's message text comes from: its words, --file, and whether --attach exists.
type textSource struct {
	words     []string
	file      string
	hasAttach bool
}

// messageText is the text from the arguments or --file; "" when none is given and it is not required (attachments
// only).
func messageText(source textSource, stdin func() (string, error), required bool) (string, error) {
	var text string
	switch {
	case source.file != "":
		var data []byte
		var err error
		universal := source.file != "-" // Path.read_text translates newlines; POSIX stdin keeps them
		if universal {
			data, err = os.ReadFile(source.file)
		} else {
			var read string
			read, err = stdin()
			data = []byte(read)
		}
		if err != nil {
			return "", usageError(fmt.Sprintf("--file %s: %s", source.file, osErrorText(err)))
		}
		if !utf8.Valid(data) {
			message := fmt.Sprintf("--file %s is not UTF-8 text: --file reads the message text", source.file)
			if source.hasAttach {
				message += "; to attach a file use --attach"
			}
			return "", usageError(message)
		}
		text = string(data)
		if universal {
			text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
		}
	case len(source.words) > 0:
		text = strings.Join(source.words, " ")
	case !required:
		return "", nil
	default:
		message := "give the message text or --file PATH (- for stdin)"
		if source.hasAttach {
			message += " or --attach FILE"
		}
		return "", usageError(message)
	}
	text = strings.TrimRight(text, "\n")
	if strings.TrimFunc(text, isPySpace) == "" {
		if !required {
			return "", nil
		}
		return "", usageError("the message is empty")
	}
	if count := utf8.RuneCountInString(text); count > messageLimit {
		return "", usageError(fmt.Sprintf("the message is %d characters; Discord allows %d", count, messageLimit))
	}
	return text, nil
}
