package discordbot

// The REST client: rate limits, retries and name lookups (the Python's client module).

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// routeKey is the rate-limit route: ids are generic except the major parameter after channels/guilds/webhooks.
func routeKey(method, requestPath string) string {
	parts := strings.Split(strings.Trim(strings.SplitN(requestPath, "?", 2)[0], "/"), "/")
	out := make([]string, len(parts))
	for index, part := range parts {
		major := index > 0 && (parts[index-1] == "channels" || parts[index-1] == "guilds" ||
			parts[index-1] == "webhooks")
		if isDigits(part) && !major {
			part = ":id"
		}
		out[index] = part
	}
	return method + " /" + strings.Join(out, "/")
}

// Plan is a change: what it does, and the request that does it.
type Plan struct {
	Description string
	Method      string
	Path        string
	Body        any // nil: no body
	Destructive bool
	Reason      string // "": none
	ThreadHint  string // the permission a 403 most likely means
	Files       []Upload
}

func (p *Plan) asDict() object {
	var reason any
	if p.Reason != "" {
		reason = p.Reason
	}
	out := newObject("description", p.Description, "method", p.Method, "path", p.Path, "body", p.Body,
		"destructive", p.Destructive, "reason", reason)
	if len(p.Files) > 0 {
		attachments := make([]any, len(p.Files))
		for index, file := range p.Files {
			attachments[index] = file.describe()
		}
		out.Set("attachments", attachments)
	}
	return out
}

// Query is a request's query string: its pairs in order (a nil value is left out).
type Query []queryPair

type queryPair struct {
	key   string
	value any
}

// Client sends the requests of one run.
type Client struct {
	ctx         context.Context
	token       string
	api         string
	transport   Transport
	sleep       func(float64) error
	clock       func() float64
	routeBucket map[string]string
	blocked     map[string]float64
	guildList   []object
	haveGuilds  bool
	channelSets map[string][]object
	me          object
	onNote      func(string)
}

func newClient(ctx context.Context, token, api string, transport Transport, sleep func(float64) error,
	clock func() float64) *Client {
	return &Client{ctx: ctx, token: token, api: api, transport: transport, sleep: sleep, clock: clock,
		routeBucket: map[string]string{}, blocked: map[string]float64{}, channelSets: map[string][]object{},
		onNote: func(string) {}}
}

// quoteReason is urllib.parse.quote(reason[:512], safe=" ").
func quoteReason(reason string) string {
	if runes := []rune(reason); len(runes) > 512 {
		reason = string(runes[:512])
	}
	var out strings.Builder
	for _, b := range []byte(reason) {
		if b == ' ' || b == '_' || b == '.' || b == '-' || b == '~' || (b >= '0' && b <= '9') ||
			(b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
			out.WriteByte(b)
		} else {
			fmt.Fprintf(&out, "%%%02X", b)
		}
	}
	return out.String()
}

// encodeQuery is urllib.parse.urlencode of the pairs whose value is not None.
func encodeQuery(query Query) string {
	var parts []string
	for _, pair := range query {
		if pair.value == nil {
			continue
		}
		parts = append(parts, url.QueryEscape(pair.key)+"="+url.QueryEscape(str(pair.value)))
	}
	return strings.Join(parts, "&")
}

// request sends one API request, waiting out rate limits and retrying server errors; it returns the decoded JSON
// (nil for an empty response).
func (c *Client) request(method, requestPath string, query Query, body any, reason string,
	files []Upload) (any, error) {
	target := c.api + requestPath
	if len(query) > 0 {
		target += "?" + encodeQuery(query)
	}
	headers := map[string]string{"Authorization": "Bot " + c.token, "User-Agent": UserAgent}
	var data []byte
	if len(files) > 0 {
		payload, _ := body.(object)
		if payload == nil {
			payload = newObject()
		}
		contentType, multipart, err := multipartBody(payload, files)
		if err != nil {
			return nil, err
		}
		headers["Content-Type"], data = contentType, multipart
	} else if body != nil {
		text, err := jsonvalue.Dumps(body, jsonout.Options{})
		if err != nil {
			return nil, err
		}
		data = []byte(text)
		headers["Content-Type"] = "application/json"
	}
	if reason != "" {
		headers["X-Audit-Log-Reason"] = quoteReason(reason)
	}
	route := routeKey(method, requestPath)
	limited, server := 0, 0
	for {
		if bucket, ok := c.routeBucket[route]; ok && bucket != "" && c.blocked[bucket] > c.clock() {
			if err := c.sleep(c.blocked[bucket] - c.clock()); err != nil {
				return nil, err
			}
		}
		status, responseHeaders, raw, err := c.transport(c.ctx, method, target, headers, data)
		if err != nil {
			return nil, err
		}
		c.recordBucket(route, responseHeaders)
		if status == 429 {
			limited++
			retry := retryAfter(responseHeaders, raw)
			if limited > maxRateLimitRetries {
				return nil, &DiscordError{Message: fmt.Sprintf("rate limited on %s after %d retries", route,
					maxRateLimitRetries), Status: 429}
			}
			if retry > maxRateLimitWait {
				return nil, &DiscordError{Message: fmt.Sprintf("rate limited on %s for %s s (over %.0f s); try later",
					route, formatFixed0(retry), maxRateLimitWait), Status: 429}
			}
			if err := c.sleep(retry); err != nil {
				return nil, err
			}
			continue
		}
		if status >= 500 && server < maxServerRetries {
			server++
			if err := c.sleep(math.Min(math.Pow(2, float64(server)), 8)); err != nil {
				return nil, err
			}
			continue
		}
		if status >= 400 {
			return nil, &DiscordError{Message: errorText(status, raw), Status: status}
		}
		if len(raw) == 0 {
			return nil, nil
		}
		value, err := jsonvalue.Decode(raw)
		if err != nil {
			return nil, &DiscordError{Message: fmt.Sprintf("HTTP %d: response is not JSON", status), Malformed: true}
		}
		return value, nil
	}
}

// formatFixed0 is Python's f"{value:.0f}" (inf and nan as Python spells them).
func formatFixed0(value float64) string {
	switch {
	case math.IsInf(value, 1):
		return "inf"
	case math.IsInf(value, -1):
		return "-inf"
	case math.IsNaN(value):
		return "nan"
	}
	return strconv.FormatFloat(value, 'f', 0, 64)
}

func (c *Client) recordBucket(route string, headers map[string]string) {
	bucket := headers["x-ratelimit-bucket"]
	if bucket == "" {
		return
	}
	c.routeBucket[route] = bucket
	if headers["x-ratelimit-remaining"] == "0" {
		resetAfter, ok := pyFloat(headersGet(headers, "x-ratelimit-reset-after", "0"))
		if !ok {
			resetAfter = 1
		}
		c.blocked[bucket] = c.clock() + math.Min(resetAfter, maxRateLimitWait)
	}
}

func headersGet(headers map[string]string, key, fallback string) string {
	if value, ok := headers[key]; ok {
		return value
	}
	return fallback
}

// pyFloat is Python's float() of a string (spaces around, underscores between digits, inf and nan).
func pyFloat(text string) (float64, bool) {
	text = strings.TrimFunc(text, isPySpace)
	lower := strings.ToLower(strings.TrimLeft(text, "+-"))
	switch lower {
	case "inf", "infinity", "nan":
		value, err := strconv.ParseFloat(text, 64)
		return value, err == nil
	}
	if strings.ContainsAny(lower, "xp") || strings.HasPrefix(lower, "_") || strings.HasSuffix(lower, "_") ||
		strings.Contains(lower, "__") {
		return 0, false
	}
	value, err := strconv.ParseFloat(strings.ReplaceAll(text, "_", ""), 64)
	if err != nil {
		if numError, ok := err.(*strconv.NumError); ok && numError.Err == strconv.ErrRange {
			return value, true
		}
		return 0, false
	}
	return value, true
}

// retryAfter is the JSON body's retry_after, else the Retry-After header, else 1 second.
func retryAfter(headers map[string]string, raw []byte) float64 {
	if payload, err := jsonvalue.Decode(raw); err == nil {
		if o, ok := payload.(object); ok {
			value, _ := o.Get("retry_after")
			switch v := value.(type) {
			case bool, jsonvalue.Number:
				return asFloat(v)
			case string:
				if number, ok := pyFloat(v); ok {
					return number
				}
			}
		}
	}
	if value, ok := pyFloat(headersGet(headers, "retry-after", "1")); ok {
		return value
	}
	return 1
}

// errorText is an HTTP error's message: Discord's message and code (and the start of its field errors), or the start
// of the body.
func errorText(status int, raw []byte) string {
	var detail string
	var payload object
	decoded, err := jsonvalue.Decode(raw)
	if o, ok := decoded.(object); err == nil && ok {
		payload = o
		detail = fmt.Sprintf("%s (code %s)", str(getOr(o, "message", "")), str(getOr(o, "code", "?")))
		if errs := get(o, "errors"); truthy(errs) {
			text, _ := jsonvalue.Dumps(errs, jsonout.Options{})
			detail += ": " + truncateRunes(text, 300)
		}
	} else {
		cut := raw
		if len(cut) > 200 {
			cut = cut[:200]
		}
		detail = decodeReplace(cut)
	}
	if status == 413 || (payload != nil && pyEq(get(payload, "code"), 40005)) {
		return fmt.Sprintf("HTTP %d: an attachment is over Discord's upload limit for this server (per file: "+
			"20 MiB without boosts, 50 MiB at boost tier 2, 100 MiB at tier 3); send smaller files", status)
	}
	hint := map[int]string{401: " (token invalid or revoked)",
		403: " (the bot lacks a permission or a privileged intent)"}[status]
	return fmt.Sprintf("HTTP %d %s%s", status, detail, hint)
}

func truncateRunes(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}

// decodeReplace is bytes.decode("utf-8", errors="replace"): each maximal invalid subpart becomes U+FFFD.
func decodeReplace(raw []byte) string {
	var out strings.Builder
	for index := 0; index < len(raw); {
		r, size := utf8.DecodeRune(raw[index:])
		if r != utf8.RuneError || size > 1 {
			out.WriteRune(r)
			index += size
			continue
		}
		out.WriteRune(utf8.RuneError)
		index += maximalSubpart(raw[index:])
	}
	return out.String()
}

// maximalSubpart is the length of the invalid sequence at the start of raw that one U+FFFD replaces (Unicode's
// "maximal subpart", as Python's decoder replaces).
func maximalSubpart(raw []byte) int {
	lead := raw[0]
	var need int
	low, high := byte(0x80), byte(0xBF)
	switch {
	case lead >= 0xC2 && lead <= 0xDF:
		need = 1
	case lead == 0xE0:
		need, low = 2, 0xA0
	case lead >= 0xE1 && lead <= 0xEC, lead == 0xEE, lead == 0xEF:
		need = 2
	case lead == 0xED:
		need, high = 2, 0x9F
	case lead == 0xF0:
		need, low = 3, 0x90
	case lead >= 0xF1 && lead <= 0xF3:
		need = 3
	case lead == 0xF4:
		need, high = 3, 0x8F
	default:
		return 1
	}
	length := 1
	for index := 1; index <= need && index < len(raw); index++ {
		if raw[index] < low || raw[index] > high {
			break
		}
		low, high = 0x80, 0xBF
		length++
	}
	return length
}

// isPySpace is Python's str.isspace() for one character.
func isPySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// strip is str.strip().
func strip(text string) string { return strings.TrimFunc(text, isPySpace) }

// Lookups ---------------------------------------------------------------------------

func (c *Client) getMe() (object, error) {
	if c.me == nil {
		value, err := c.request("GET", "/users/@me", nil, nil, "", nil)
		if err != nil {
			return nil, err
		}
		c.me = asObject(value)
	}
	return c.me, nil
}

func (c *Client) guilds() ([]object, error) {
	if !c.haveGuilds {
		value, err := c.request("GET", "/users/@me/guilds", nil, nil, "", nil)
		if err != nil {
			return nil, err
		}
		c.guildList, c.haveGuilds = objects(value), true
	}
	return c.guildList, nil
}

func (c *Client) channels(guildID string) ([]object, error) {
	if found, ok := c.channelSets[guildID]; ok {
		return found, nil
	}
	value, err := c.request("GET", "/guilds/"+guildID+"/channels", nil, nil, "", nil)
	if err != nil {
		return nil, err
	}
	c.channelSets[guildID] = objects(value)
	return c.channelSets[guildID], nil
}

func names(items []object, key string) []string {
	out := make([]string, len(items))
	for index, entry := range items {
		out[index] = itemStr(entry, key)
	}
	return out
}

func (c *Client) guild(ref string) (object, error) {
	ref = strip(ref)
	guilds, err := c.guilds()
	if err != nil {
		return nil, err
	}
	var matches []object
	for _, g := range guilds {
		if pyEq(item(g, "id"), ref) {
			matches = append(matches, g)
		}
	}
	if len(matches) == 0 {
		for _, g := range guilds {
			if casefold(itemStr(g, "name")) == casefold(ref) {
				matches = append(matches, g)
			}
		}
	}
	if len(matches) == 0 {
		list := strings.Join(names(guilds, "name"), ", ")
		if list == "" {
			list = "none"
		}
		return nil, usageError(fmt.Sprintf("no server %s; the bot is in: %s", repr(ref), list))
	}
	if len(matches) > 1 {
		listed := make([]string, len(matches))
		for index, g := range matches {
			listed[index] = fmt.Sprintf("%s (%s)", itemStr(g, "name"), itemStr(g, "id"))
		}
		return nil, usageError(fmt.Sprintf("server name %s matches %d servers; use its id: %s", repr(ref),
			len(matches), strings.Join(listed, ", ")))
	}
	return matches[0], nil
}

// scopedGuild is --guild, or the only server; with several servers the caller must name one.
func (c *Client) scopedGuild(ref string) (object, error) {
	if ref != "" {
		return c.guild(ref)
	}
	guilds, err := c.guilds()
	if err != nil {
		return nil, err
	}
	if len(guilds) == 1 {
		return guilds[0], nil
	}
	return nil, usageError(fmt.Sprintf("the bot is in %d servers; pass --guild <name|id> (%s)", len(guilds),
		strings.Join(names(guilds, "name"), ", ")))
}

var (
	channelMention = regexp.MustCompile(`^<#(\p{Nd}+)>$`)
	memberMention  = regexp.MustCompile(`^<@!?(\p{Nd}+)>$`)
	roleMention    = regexp.MustCompile(`^<@&(\p{Nd}+)>$`)
)

// bareName is a channel name without its leading emoji or symbols (#💬general -> general).
func bareName(name string) string {
	return strings.TrimLeftFunc(casefold(name), func(r rune) bool { return !isWordRune(r) })
}

// channel finds #name or id (or <#id>); a name matching channels in several servers needs --guild. Never guesses.
// Names match channels of channelTypes (those messages live in, by default) and, with threads, active threads.
func (c *Client) channel(ref, guildRef string, channelTypes types, threads bool) (object, error) {
	ref = strip(ref)
	if mention := channelMention.FindStringSubmatch(ref); mention != nil {
		ref = mention[1]
	}
	if snowflake.MatchString(ref) {
		value, err := c.request("GET", "/channels/"+ref, nil, nil, "", nil)
		if err != nil {
			return nil, err
		}
		return asObject(value), nil
	}
	name := casefold(strings.TrimPrefix(ref, "#"))
	var guilds []object
	if guildRef != "" {
		g, err := c.guild(guildRef)
		if err != nil {
			return nil, err
		}
		guilds = []object{g}
	} else {
		var err error
		if guilds, err = c.guilds(); err != nil {
			return nil, err
		}
	}
	find := func(thread bool, same func(string) bool) ([]object, error) {
		var found []object
		for _, g := range guilds {
			if thread && !threads {
				continue
			}
			var items []object
			var err error
			if thread {
				items, err = c.activeThreads(itemStr(g, "id"))
			} else {
				var all []object
				all, err = c.channels(itemStr(g, "id"))
				for _, entry := range all {
					if channelTypes.has(get(entry, "type")) {
						items = append(items, entry)
					}
				}
			}
			if err != nil {
				return nil, err
			}
			for _, entry := range items {
				if same(orStr(entry, "name")) {
					found = append(found, entry.Copy().Set("_guild_name", item(g, "name")))
				}
			}
		}
		return found, nil
	}
	listing := func(matches []object) string {
		out := make([]string, len(matches))
		for index, m := range matches {
			out[index] = fmt.Sprintf("#%s in %s (%s)", itemStr(m, "name"), itemStr(m, "_guild_name"), itemStr(m, "id"))
		}
		return strings.Join(out, ", ")
	}
	exact := func(n string) bool { return casefold(n) == name }
	// 1. an exact (case-insensitive) channel name; 2. an active thread's exact name.
	matches, err := find(false, exact)
	if err != nil {
		return nil, err
	}
	if len(matches) > 1 {
		return nil, usageError(fmt.Sprintf("#%s matches %d channels; pass --guild <name|id>: %s", name, len(matches),
			listing(matches)))
	}
	if len(matches) == 0 {
		if matches, err = find(true, exact); err != nil {
			return nil, err
		}
		if len(matches) > 1 {
			return nil, usageError(fmt.Sprintf("#%s matches %d threads; use the thread id: %s", name, len(matches),
				listing(matches)))
		}
	}
	// 3. names compared without leading emoji or symbols (#general -> #💬general): only a single match.
	bare := bareName(name)
	if len(matches) == 0 && bare != "" {
		same := func(n string) bool { return bareName(n) == bare }
		channelMatches, err := find(false, same)
		if err != nil {
			return nil, err
		}
		threadMatches, err := find(true, same)
		if err != nil {
			return nil, err
		}
		matches = append(channelMatches, threadMatches...)
		if len(matches) > 1 {
			return nil, usageError(fmt.Sprintf("#%s matches %d names once emoji and symbols are ignored; "+
				"use the id or the exact name: %s", name, len(matches), listing(matches)))
		}
		if len(matches) == 1 {
			c.onNote(fmt.Sprintf("resolved #%s to #%s (%s) in %s", name, itemStr(matches[0], "name"),
				itemStr(matches[0], "id"), itemStr(matches[0], "_guild_name")))
		}
	}
	if len(matches) == 0 {
		where := fmt.Sprintf("%d servers", len(guilds))
		if guildRef != "" {
			where = "server " + itemStr(guilds[0], "name")
		}
		var similar []string
		for _, g := range guilds {
			all, err := c.channels(itemStr(g, "id"))
			if err != nil {
				return nil, err
			}
			for _, entry := range all {
				if channelTypes.has(get(entry, "type")) && bare != "" &&
					strings.Contains(bareName(orStr(entry, "name")), bare) {
					similar = append(similar, fmt.Sprintf("#%s in %s (%s)", itemStr(entry, "name"),
						itemStr(g, "name"), itemStr(entry, "id")))
				}
			}
		}
		message := fmt.Sprintf("no channel #%s in %s", name, where)
		if len(similar) > 0 {
			message += "; similar: " + strings.Join(similar[:min(8, len(similar))], ", ")
		}
		return nil, usageError(message)
	}
	return matches[0], nil
}

func (c *Client) activeThreads(guildID string) ([]object, error) {
	key := "threads:" + guildID
	if found, ok := c.channelSets[key]; ok {
		return found, nil
	}
	value, err := c.request("GET", "/guilds/"+guildID+"/threads/active", nil, nil, "", nil)
	if err != nil {
		return nil, err
	}
	if !truthy(value) {
		value = newObject()
	}
	c.channelSets[key] = objects(getOr(value, "threads", []any{}))
	return c.channelSets[key], nil
}

// member finds an id, <@id> or a username / display name / nickname (exact, case-insensitive; never guesses).
func (c *Client) member(guildID, ref string) (object, error) {
	ref = strip(ref)
	if mention := memberMention.FindStringSubmatch(ref); mention != nil {
		ref = mention[1]
	}
	if snowflake.MatchString(ref) {
		value, err := c.request("GET", "/guilds/"+guildID+"/members/"+ref, nil, nil, "", nil)
		if err != nil {
			return nil, err
		}
		return asObject(value), nil
	}
	wanted := casefold(strings.TrimPrefix(ref, "@"))
	value, err := c.request("GET", "/guilds/"+guildID+"/members/search",
		Query{{"query", wanted}, {"limit", 25}}, nil, "", nil)
	if err != nil {
		return nil, err
	}
	var matches []object
	for _, m := range objects(value) {
		user := item(m, "user")
		if wanted == casefold(orStr(m, "nick")) || wanted == casefold(orStr(user, "username")) ||
			wanted == casefold(orStr(user, "global_name")) {
			matches = append(matches, m)
		}
	}
	if len(matches) == 0 {
		return nil, usageError("no member " + repr(ref))
	}
	if len(matches) > 1 {
		listed := make([]string, len(matches))
		for index, m := range matches {
			listed[index] = fmt.Sprintf("%s (%s)", userLabel(item(m, "user")), itemStr(item(m, "user"), "id"))
		}
		return nil, usageError(fmt.Sprintf("%s matches %d members; use the id: %s", repr(ref), len(matches),
			strings.Join(listed, ", ")))
	}
	return matches[0], nil
}

func (c *Client) role(guildID, ref string) (object, error) {
	ref = strip(ref)
	if mention := roleMention.FindStringSubmatch(ref); mention != nil {
		ref = mention[1]
	}
	value, err := c.request("GET", "/guilds/"+guildID+"/roles", nil, nil, "", nil)
	if err != nil {
		return nil, err
	}
	roles := objects(value)
	var matches []object
	for _, r := range roles {
		if pyEq(item(r, "id"), ref) {
			matches = append(matches, r)
		}
	}
	if len(matches) == 0 {
		for _, r := range roles {
			if casefold(itemStr(r, "name")) == casefold(strings.TrimPrefix(ref, "@")) {
				matches = append(matches, r)
			}
		}
	}
	if len(matches) == 0 {
		return nil, usageError("no role " + repr(ref))
	}
	if len(matches) > 1 {
		listed := make([]string, len(matches))
		for index, r := range matches {
			listed[index] = fmt.Sprintf("%s (%s)", itemStr(r, "name"), itemStr(r, "id"))
		}
		return nil, usageError(fmt.Sprintf("role %s matches %d roles; use the id: %s", repr(ref), len(matches),
			strings.Join(listed, ", ")))
	}
	return matches[0], nil
}
