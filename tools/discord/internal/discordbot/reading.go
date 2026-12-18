package discordbot

// Commands that only look (the Python's reading module).

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

func (a *App) cmdGuilds() error {
	guilds, err := a.client.guilds()
	if err != nil {
		return err
	}
	data := make([]any, len(guilds))
	lines := make([]string, len(guilds))
	for index, g := range guilds {
		data[index] = newObject("id", item(g, "id"), "name", item(g, "name"))
		lines[index] = fmt.Sprintf("%s  %s", itemStr(g, "id"), itemStr(g, "name"))
	}
	if len(lines) == 0 {
		lines = []string{"the bot is in no server"}
	}
	a.emit(data, lines...)
	return nil
}

// guildsInScope is [--guild's server] or every server.
func (a *App) guildsInScope() ([]object, error) {
	if a.args.Guild != "" {
		g, err := a.client.guild(a.args.Guild)
		if err != nil {
			return nil, err
		}
		return []object{g}, nil
	}
	return a.client.guilds()
}

func channelType(channel any) any {
	kind := get(channel, "type")
	if number, ok := asInt(kind); ok && isNumber(kind) {
		if name, found := channelTypes[number]; found {
			return name
		}
	}
	return nil
}

// channelTypeText is CHANNEL_TYPES.get(type, str(type)).
func channelTypeText(channel any) string {
	if name := channelType(channel); name != nil {
		return name.(string)
	}
	return str(get(channel, "type"))
}

// channelTypeValue is CHANNEL_TYPES.get(type, type).
func channelTypeValue(channel any) any {
	if name := channelType(channel); name != nil {
		return name
	}
	return get(channel, "type")
}

// cmdChannels prints categories in order, each with its channels as Discord shows them, and marks channels with
// their own permissions.
func (a *App) cmdChannels() error {
	guilds, err := a.guildsInScope()
	if err != nil {
		return err
	}
	data := []any{}
	var lines []string
	for _, g := range guilds {
		channels, err := a.client.channels(itemStr(g, "id"))
		if err != nil {
			return err
		}
		byID := map[string]object{}
		for _, c := range channels {
			byID[itemStr(c, "id")] = c
		}
		categories, tree := currentLayout(channels)
		lines = append(lines, fmt.Sprintf("%s (%s)", itemStr(g, "name"), itemStr(g, "id")))
		for _, parent := range append([]string{top}, categories...) {
			indent := "  "
			var category object
			ids, _ := tree.get(parent)
			if parent != top {
				category = byID[parent]
				data = append(data, newObject("guild_id", item(g, "id"), "guild", item(g, "name"), "id", parent,
					"name", get(category, "name"), "type", "category", "category", nil, "parent_id", nil,
					"position", get(category, "position"), "synced", nil))
				lines = append(lines, fmt.Sprintf("  %s  %s  category, %d channels", str(get(category, "name")), parent,
					len(ids)))
				indent = "    "
			}
			for _, id := range ids {
				channel := byID[id]
				kind := channelTypeText(channel)
				var parentChannel, categoryName, parentID any
				if parent != top {
					parentChannel, categoryName, parentID = category, get(category, "name"), parent
				}
				synced := syncedValue(channel, parentChannel)
				data = append(data, newObject("guild_id", item(g, "id"), "guild", item(g, "name"), "id", id,
					"name", get(channel, "name"), "type", kind, "category", categoryName, "parent_id", parentID,
					"position", get(channel, "position"), "synced", synced))
				line := fmt.Sprintf("%s#%s  %s  %s", indent, str(get(channel, "name")), id, kind)
				if synced == false {
					line += "  (own permissions)"
				}
				lines = append(lines, line)
			}
		}
	}
	a.emit(data, lines...)
	return nil
}

// sortByID sorts messages by int(id).
func sortByID(messages []any) []any {
	out := slices.Clone(messages)
	slices.SortStableFunc(out, func(x, y any) int { return pyIntBig(item(x, "id")).Cmp(pyIntBig(item(y, "id"))) })
	return out
}

func (a *App) cmdRead() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	var after, before any
	if a.args.Given("after") {
		after = a.args.After
	}
	if a.args.Given("before") {
		before = a.args.Before
	}
	value, err := a.client.request("GET", "/channels/"+itemStr(channel, "id")+"/messages",
		Query{{"limit", a.args.ReadLimit}, {"after", after}, {"before", before}}, nil, "", nil)
	if err != nil {
		return err
	}
	messages := hideAttachmentURLs(sortByID(list(value)), a.args.ShowURL)
	lines := make([]string, len(messages))
	for index, m := range messages {
		lines[index] = formatMessage(m)
	}
	if len(lines) == 0 {
		lines = []string{"no messages in " + channelLabel(channel)}
	}
	a.emit(messages, lines...)
	return nil
}

func (a *App) cmdWait() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	timeout, err := parseDuration(a.args.Timeout)
	if err != nil {
		return err
	}
	me, err := a.client.getMe()
	if err != nil {
		return err
	}
	ownID := item(me, "id")
	wanted, filtered := "", false
	if a.args.FromUser != "" {
		filtered = true
		wanted = strip(a.args.FromUser)
		if mention := memberMention.FindStringSubmatch(wanted); mention != nil {
			wanted = mention[1]
		} else {
			wanted = strings.TrimPrefix(wanted, "@")
		}
		wanted = casefold(wanted)
	}
	cursor := a.args.After
	deadline := a.client.clock() + timeout
	interval := 2.0
	for {
		value, err := a.client.request("GET", "/channels/"+itemStr(channel, "id")+"/messages",
			Query{{"limit", 100}, {"after", cursor}}, nil, "", nil)
		if err != nil {
			return err
		}
		batch := sortByID(list(value))
		if len(batch) > 0 {
			cursor = itemStr(batch[len(batch)-1], "id")
		}
		var matches []any
		for _, m := range batch {
			author := get(m, "author")
			if !truthy(author) {
				author = newObject()
			}
			if pyEq(get(author, "id"), ownID) {
				continue
			}
			if filtered {
				author := item(m, "author")
				if wanted != casefold(orStr(author, "id")) && wanted != casefold(orStr(author, "username")) &&
					wanted != casefold(orStr(author, "global_name")) {
					continue
				}
			}
			matches = append(matches, m)
		}
		if len(matches) > 0 {
			matches = hideAttachmentURLs(matches, a.args.ShowURL)
			lines := make([]string, len(matches))
			for index, m := range matches {
				lines[index] = formatMessage(m)
			}
			a.emit(matches, lines...)
			return nil
		}
		remaining := deadline - a.client.clock()
		if remaining <= 0 {
			return &WaitTimeout{fmt.Sprintf("no matching message in %s after %s within %s (last seen %s)",
				channelLabel(channel), a.args.After, a.args.Timeout, cursor)}
		}
		if err := a.client.sleep(math.Min(interval, remaining)); err != nil {
			return err
		}
		interval = math.Min(interval*1.5, 30)
	}
}

func (a *App) cmdMembers() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	guildID := itemStr(g, "id")
	members := []any{}
	after := "0"
	for len(members) < a.args.MembersLimit {
		value, err := a.client.request("GET", "/guilds/"+guildID+"/members",
			Query{{"limit", min(1000, a.args.MembersLimit-len(members))}, {"after", after}}, nil, "", nil)
		if err != nil {
			return err
		}
		if !truthy(value) {
			break
		}
		page := list(value)
		members = append(members, page...)
		after = itemStr(item(page[len(page)-1], "user"), "id")
		if len(page) < 1000 {
			break
		}
	}
	value, err := a.client.request("GET", "/guilds/"+guildID+"/roles", nil, nil, "", nil)
	if err != nil {
		return err
	}
	roles := map[string]any{}
	for _, r := range list(value) {
		roles[itemStr(r, "id")] = item(r, "name")
	}
	lines := make([]string, len(members))
	for index, m := range members {
		user := item(m, "user")
		line := fmt.Sprintf("%s  %s", itemStr(user, "id"), userLabel(user))
		if nick := get(m, "nick"); truthy(nick) {
			line += "  nick " + itemStr(m, "nick")
		}
		if memberRoles := get(m, "roles"); truthy(memberRoles) {
			names := []string{}
			for _, r := range list(getOr(m, "roles", []any{})) {
				name, ok := roles[str(r)]
				if !ok {
					name = r
				}
				names = append(names, str(name))
			}
			line += "  [" + strings.Join(names, ", ") + "]"
		}
		if truthy(get(user, "bot")) {
			line += "  bot"
		}
		lines[index] = line
	}
	a.emit(members, lines...)
	return nil
}

func (a *App) cmdRoles() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	value, err := a.client.request("GET", "/guilds/"+itemStr(g, "id")+"/roles", nil, nil, "", nil)
	if err != nil {
		return err
	}
	roles := slices.Clone(list(value))
	slices.SortStableFunc(roles, func(x, y any) int {
		return pyCompare(getOr(y, "position", 0), getOr(x, "position", 0)) // by -position
	})
	lines := make([]string, len(roles))
	for index, r := range roles {
		lines[index] = fmt.Sprintf("%s  %s  pos %s  perms %s", itemStr(r, "id"), itemStr(r, "name"),
			str(get(r, "position")), permissionNames(pyIntBig(getOr(r, "permissions", "0"))))
	}
	a.emit(roles, lines...)
	return nil
}

func (a *App) cmdThreads() error {
	var threads []object
	if a.args.Channel != "" {
		parent, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
		if err != nil {
			return err
		}
		guildID := itemStr(parent, "guild_id")
		if a.args.Archived {
			value, err := a.client.request("GET", "/channels/"+itemStr(parent, "id")+"/threads/archived/public",
				Query{{"limit", 100}}, nil, "", nil)
			if err != nil {
				return err
			}
			if !truthy(value) {
				value = newObject()
			}
			threads = objects(getOr(value, "threads", []any{}))
		} else {
			active, err := a.client.activeThreads(guildID)
			if err != nil {
				return err
			}
			for _, t := range active {
				if pyEq(get(t, "parent_id"), item(parent, "id")) {
					threads = append(threads, t)
				}
			}
		}
	} else {
		if a.args.Archived {
			return usageError("--archived lists one channel's threads; name the channel")
		}
		guilds, err := a.guildsInScope()
		if err != nil {
			return err
		}
		for _, g := range guilds {
			active, err := a.client.activeThreads(itemStr(g, "id"))
			if err != nil {
				return err
			}
			threads = append(threads, active...)
		}
	}
	parents := map[string]any{}
	seen := map[string]bool{}
	for _, t := range threads { // Python iterates a set of guild ids: its order only decides which name a
		guildID := get(t, "guild_id") // duplicate channel id across guilds keeps (none in practice)
		key := str(guildID)
		if seen[key] {
			continue
		}
		seen[key] = true
		channels, err := a.client.channels(key)
		if err != nil {
			return err
		}
		for _, c := range channels {
			parents[itemStr(c, "id")] = get(c, "name")
		}
	}
	data := make([]any, len(threads))
	lines := make([]string, len(threads))
	for index, t := range threads {
		metadata := get(t, "thread_metadata")
		if !truthy(metadata) {
			metadata = newObject()
		}
		parentName := parents[orStr(t, "parent_id")]
		d := newObject("id", item(t, "id"), "name", get(t, "name"), "type", channelTypeValue(t),
			"parent_id", get(t, "parent_id"), "parent", parentName, "guild_id", get(t, "guild_id"),
			"archived", getOr(metadata, "archived", false), "message_count", get(t, "message_count"),
			"owner_id", get(t, "owner_id"))
		data[index] = d
		where := parentName
		if !truthy(where) {
			where = get(d, "parent_id")
		}
		line := fmt.Sprintf("%s  %s  in #%s  %s", itemStr(d, "id"), str(get(d, "name")), str(where),
			str(get(d, "type")))
		if count := get(d, "message_count"); count != nil {
			line += fmt.Sprintf("  %s msgs", str(count))
		}
		if truthy(get(d, "archived")) {
			line += "  archived"
		}
		lines[index] = line
	}
	if len(lines) == 0 {
		lines = []string{"no threads"}
	}
	a.emit(data, lines...)
	return nil
}

func (a *App) cmdWebhooks() error {
	var value any
	names := map[string]any{}
	if a.args.Channel != "" {
		channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
		if err != nil {
			return err
		}
		if value, err = a.client.request("GET", "/channels/"+itemStr(channel, "id")+"/webhooks", nil, nil, "",
			nil); err != nil {
			return err
		}
		names[itemStr(channel, "id")] = getOr(channel, "name", item(channel, "id"))
	} else {
		g, err := a.client.scopedGuild(a.args.Guild)
		if err != nil {
			return err
		}
		if value, err = a.client.request("GET", "/guilds/"+itemStr(g, "id")+"/webhooks", nil, nil, "", nil); err != nil {
			return err
		}
		channels, err := a.client.channels(itemStr(g, "id"))
		if err != nil {
			return err
		}
		for _, c := range channels {
			names[itemStr(c, "id")] = getOr(c, "name", item(c, "id"))
		}
	}
	hooks := list(value)
	data := make([]any, len(hooks))
	lines := make([]string, len(hooks))
	for index, hook := range hooks {
		hidden := hideWebhookSecret(hook, a.args.ShowURL)
		data[index] = hidden
		lines[index] = webhookLine(hidden, names)
	}
	if len(lines) == 0 {
		lines = []string{"no webhooks"}
	}
	a.emit(data, lines...)
	return nil
}
