package discordbot

// Channels, layout and permissions (the Python's channels module).

import (
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/discord/internal/pyjson"
)

func (a *App) cmdChannelCreate() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	body := newObject("name", a.args.Name, "type", createTypes[a.args.CreateType])
	if a.args.Topic != "" {
		body.Set("topic", a.args.Topic)
	}
	if a.args.Category != "" {
		channels, err := a.client.channels(itemStr(g, "id"))
		if err != nil {
			return err
		}
		var categories []object
		for _, c := range channels {
			if pyEq(get(c, "type"), 4) && (pyEq(item(c, "id"), a.args.Category) ||
				casefold(itemStr(c, "name")) == casefold(a.args.Category)) {
				categories = append(categories, c)
			}
		}
		if len(categories) != 1 {
			return usageError(fmt.Sprintf("category %s matches %d categories in %s", repr(a.args.Category),
				len(categories), itemStr(g, "name")))
		}
		body.Set("parent_id", item(categories[0], "id"))
	}
	plan := &Plan{Description: fmt.Sprintf("create %s channel #%s in %s", a.args.CreateType, a.args.Name,
		itemStr(g, "name")), Method: "POST", Path: "/guilds/" + itemStr(g, "id") + "/channels", Body: body}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

func (a *App) cmdChannelRename() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	plan := &Plan{Description: fmt.Sprintf("rename %s to #%s", channelLabel(channel), a.args.Name), Method: "PATCH",
		Path: "/channels/" + itemStr(channel, "id"), Body: newObject("name", a.args.Name)}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

// placeable is a channel or category (no thread) of kinds, in guildID's server when one is given.
func (a *App) placeable(ref, guildID string, kinds types) (object, error) {
	channel, err := a.client.channel(ref, guildID, kinds, false)
	var usage *UsageError
	if errors.As(err, &usage) && kinds.equal(categoryTypes) && strings.HasPrefix(usage.Message, "no channel") {
		return nil, usageError(strings.Replace(usage.Message, "no channel", "no category", 1))
	}
	if err != nil {
		return nil, err
	}
	if !kinds.has(get(channel, "type")) {
		what := "a channel or category (not a thread)"
		if kinds.equal(categoryTypes) {
			what = "a category"
		}
		kind := "type " + str(get(channel, "type"))
		if name := channelType(channel); name != nil {
			kind = name.(string)
		}
		return nil, usageError(fmt.Sprintf("%s is a %s, not %s", channelLabel(channel), kind, what))
	}
	if guildID != "" && !pyEq(get(channel, "guild_id"), guildID) {
		return nil, usageError(channelLabel(channel) + " is in another server")
	}
	return channel, nil
}

// guildIDOf is `a.guild and client.guild(a.guild)["id"]`.
func (a *App) guildIDOf() (string, error) {
	if a.args.Guild == "" {
		return "", nil
	}
	g, err := a.client.guild(a.args.Guild)
	if err != nil {
		return "", err
	}
	return itemStr(g, "id"), nil
}

func boolIndex(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (a *App) cmdChannelMove() error {
	args := a.args
	scope, err := a.guildIDOf()
	if err != nil {
		return err
	}
	channel, err := a.placeable(args.Channel, scope, placeableTypes)
	if err != nil {
		return err
	}
	guildID, id := itemStr(channel, "guild_id"), itemStr(channel, "id")
	channels, err := a.client.channels(guildID)
	if err != nil {
		return err
	}
	byID := map[string]object{}
	for _, c := range channels {
		byID[itemStr(c, "id")] = c
	}
	categories, tree := currentLayout(channels)
	parentOf := tree.parentOf()
	var anchor object
	if ref := args.Before; ref != "" || args.After != "" {
		if ref == "" {
			ref = args.After
		}
		if anchor, err = a.placeable(ref, guildID, placeableTypes); err != nil {
			return err
		}
	}
	if anchor != nil && itemStr(anchor, "id") == id {
		return usageError("a channel cannot go before or after itself")
	}
	label := channelLabel(channel)
	var change layoutChange
	var description string
	if pyEq(get(channel, "type"), 4) {
		if args.Category != "" || args.Top || args.SyncPerms {
			return usageError("a category moves only among categories: use --before/--after another category, " +
				"--first or --last")
		}
		var order []string
		for _, c := range categories {
			if c != id {
				order = append(order, c)
			}
		}
		var index int
		switch {
		case anchor != nil:
			if !pyEq(get(anchor, "type"), 4) {
				return usageError(channelLabel(anchor) + " is not a category")
			}
			index = slices.Index(order, itemStr(anchor, "id"))
			if index < 0 {
				raise("ValueError", "%s is not in list", repr(itemStr(anchor, "id")))
			}
			index += boolIndex(args.After != "")
		case args.First || args.Last:
			if !args.First {
				index = len(order)
			}
		default:
			return usageError("say where: --before/--after another category, --first or --last")
		}
		order = slices.Insert(order, index, id)
		change = newLayoutChange(channels, order, newChildren(), map[string]bool{}, nil, nil)
		description = fmt.Sprintf("move category %s to place %d of %d in the server", str(get(channel, "name")),
			index+1, len(order))
	} else {
		here := parentOf[id]
		if anchor != nil && pyEq(get(anchor, "type"), 4) {
			return usageError(channelLabel(anchor) + " is a category; to put a channel in it use --category")
		}
		var target string
		switch {
		case args.Category != "":
			category, err := a.placeable(args.Category, guildID, categoryTypes)
			if err != nil {
				return err
			}
			target = itemStr(category, "id")
		case args.Top:
			target = top
		case anchor != nil:
			target = parentOf[itemStr(anchor, "id")]
		default:
			target = here
		}
		where := "the top (no category)"
		if target != top {
			where = str(get(byID[target], "name"))
		}
		if anchor != nil && parentOf[itemStr(anchor, "id")] != target {
			return usageError(fmt.Sprintf("%s is not in %s", channelLabel(anchor), where))
		}
		if args.SyncPerms && target == top {
			return usageError("--sync-perms needs a category: channels at the top inherit nothing")
		}
		current, _ := tree.get(target)
		var siblings []string
		for _, c := range current {
			if c != id {
				siblings = append(siblings, c)
			}
		}
		if target != top && target != here && len(siblings)+1 > categoryLimit {
			return usageError(fmt.Sprintf("%s already has %d channels; Discord allows %d", where, len(siblings),
				categoryLimit))
		}
		hereIDs, _ := tree.get(here)
		var index int
		switch {
		case anchor != nil:
			index = slices.Index(siblings, itemStr(anchor, "id"))
			if index < 0 {
				raise("ValueError", "%s is not in list", repr(itemStr(anchor, "id")))
			}
			index += boolIndex(args.After != "")
		case args.First:
			index = 0
		case args.Last || target != here:
			index = len(siblings)
		case args.SyncPerms:
			index = slices.Index(hereIDs, id)
		default:
			return usageError("nothing to change: give --category, --top, --before, --after, --first, --last " +
				"or --sync-perms")
		}
		siblings = slices.Insert(siblings, index, id)
		wanted := newChildren()
		wanted.set(target, siblings)
		if target != here {
			var rest []string
			for _, c := range hereIDs {
				if c != id {
					rest = append(rest, c)
				}
			}
			wanted.set(here, rest)
		}
		sync := map[string]bool{}
		if args.SyncPerms && target != top {
			sync[target] = true
		}
		change = newLayoutChange(channels, categories, wanted, sync, map[string]bool{id: true}, nil)
		moving := target != here || !slices.Equal(siblings, hereIDs)
		if moving {
			description = "move " + label
			if target != here {
				from := "the top"
				if here != top {
					from = str(get(byID[here], "name"))
				}
				description += " from " + from
			}
			description += fmt.Sprintf(" to %s, place %d of %d", where, index+1, len(siblings))
		} else {
			description = fmt.Sprintf("sync the permissions of %s with %s", label, where)
		}
		if args.SyncPerms {
			names, err := a.roleNames(guildID)
			if err != nil {
				return err
			}
			diff := overwriteDiff(get(channel, "permission_overwrites"), get(byID[target], "permission_overwrites"), names)
			if moving {
				description += "; permissions become the category's: " + diff
			} else {
				description += ": " + diff
			}
		}
	}
	plans := a.changePlans(guildID, change)
	if len(plans) == 0 {
		a.emit(newObject("ok", true, "changed", false, "description", description),
			fmt.Sprintf("nothing to change: %s is already there", label))
		return nil
	}
	for _, plan := range plans {
		plan.Destructive = args.SyncPerms
	}
	ran, err := a.applyAll(description, plans, change.lines)
	if err != nil || !ran {
		return err
	}
	a.emit(newObject("ok", true, "changed", true, "description", description, "changes", stringList(change.lines)),
		"ok: "+description)
	return nil
}

func stringList(lines []string) []any {
	out := make([]any, len(lines))
	for index, line := range lines {
		out[index] = line
	}
	return out
}

// cmdLayout prints the guild's layout as JSON: the file layout-apply reads (edit the order, then apply it).
func (a *App) cmdLayout() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	channels, err := a.client.channels(itemStr(g, "id"))
	if err != nil {
		return err
	}
	byID := map[string]object{}
	for _, c := range channels {
		byID[itemStr(c, "id")] = c
	}
	categories, tree := currentLayout(channels)
	entry := func(id, parent string) object {
		channel := byID[id]
		var parentChannel any
		if parent != top {
			parentChannel = byID[parent]
		}
		return newObject("id", id, "name", get(channel, "name"), "type", channelTypeValue(channel),
			"synced", syncedValue(channel, parentChannel))
	}
	topIDs, _ := tree.get(top)
	topEntries := []any{}
	for _, id := range topIDs {
		topEntries = append(topEntries, entry(id, top))
	}
	categoryEntries := []any{}
	for _, parent := range categories {
		ids, _ := tree.get(parent)
		children := []any{}
		for _, id := range ids {
			children = append(children, entry(id, parent))
		}
		categoryEntries = append(categoryEntries, newObject("id", parent, "name", get(byID[parent], "name"),
			"sync_permissions", false, "channels", children))
	}
	layout := newObject("guild", newObject("id", item(g, "id"), "name", item(g, "name")), "top", topEntries,
		"categories", categoryEntries)
	text, err := pyjson.Dumps(layout, jsonout.Options{Indent: 2, UTF8: true})
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, text)
	return nil
}

// osErrorString is str(OSError) as Python prints it: "[Errno 2] No such file or directory: 'path'".
func osErrorString(err error, name string) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("[Errno %d] %s: %s", int(errno), osErrorText(err), repr(name))
	}
	return osErrorText(err)
}

// readLayout reads the layout file (- for stdin) as JSON.
func (a *App) readLayout() (any, error) {
	var data []byte
	if a.args.File == "-" {
		text, err := a.readStdin()
		if err != nil {
			return nil, usageError(fmt.Sprintf("cannot read the layout %s: %s", a.args.File, err))
		}
		data = []byte(text)
	} else {
		name := pathText(expandUser(a.args.File))
		var err error
		if data, err = os.ReadFile(name); err != nil {
			var pathError *fs.PathError
			if errors.As(err, &pathError) {
				return nil, usageError(fmt.Sprintf("cannot read the layout %s: %s", a.args.File,
					osErrorString(pathError.Err, name)))
			}
			return nil, usageError(fmt.Sprintf("cannot read the layout %s: %s", a.args.File, err))
		}
	}
	layout, err := pyjson.Decode(data)
	if err != nil {
		return nil, usageError(fmt.Sprintf("cannot read the layout %s: %s", a.args.File, err))
	}
	return layout, nil
}

func (a *App) cmdLayoutApply() error {
	args := a.args
	layout, err := a.readLayout()
	if err != nil {
		return err
	}
	file, isObject := layout.(object)
	if isObject {
		_, categoriesList := get(file, "categories").([]any)
		_, topList := getOr(file, "top", []any{}).([]any)
		isObject = categoriesList && topList
	}
	if !isObject {
		return usageError("a layout is an object with a 'categories' list (and an optional 'top' list); " +
			"start from: discord-bot layout --guild <server> > layout.json")
	}
	guildEntry := get(file, "guild")
	if !truthy(guildEntry) {
		guildEntry = newObject()
	}
	fileGuild := orStr(guildEntry, "id")
	var g object
	switch {
	case args.Guild != "":
		g, err = a.client.guild(args.Guild)
	case fileGuild != "":
		g, err = a.client.guild(fileGuild)
	default:
		g, err = a.client.scopedGuild("")
	}
	if err != nil {
		return err
	}
	guildID := itemStr(g, "id")
	if fileGuild != "" && fileGuild != guildID {
		return usageError(fmt.Sprintf("the layout is for server %s, not %s (%s)", fileGuild, itemStr(g, "name"), guildID))
	}
	channels, err := a.client.channels(guildID)
	if err != nil {
		return err
	}
	byID := map[string]object{}
	for _, c := range channels {
		byID[itemStr(c, "id")] = c
	}
	seen := map[string]bool{}
	resolve := func(ref any, category bool) (string, error) {
		kinds := placeableTypes.without(4)
		if category {
			kinds = categoryTypes
		}
		var id string
		entry, isDict := ref.(object)
		text, isString := ref.(string)
		switch {
		case isDict && truthy(get(entry, "id")):
			id = itemStr(entry, "id")
			channel, ok := byID[id]
			if !ok {
				shown := orStr(entry, "name")
				if shown == "" {
					shown = id
				}
				return "", usageError(fmt.Sprintf("%s (%s) is not a channel of %s", shown, id, itemStr(g, "name")))
			}
			if !kinds.has(get(channel, "type")) {
				listed := "channel"
				if category {
					listed = "category"
				}
				actual := "thread"
				if name := channelType(channel); name != nil {
					actual = name.(string)
				}
				return "", usageError(fmt.Sprintf("%s is listed as a %s but is a %s", channelLabel(channel), listed, actual))
			}
		case isString && text != "" || isDict && truthy(get(entry, "name")):
			if isDict {
				name := item(entry, "name")
				if _, ok := name.(string); !ok {
					raise("TypeError", "can only concatenate str (not \"%s\") to str", typeName(name))
				}
				text = "#" + name.(string)
			}
			channel, err := a.placeable(text, guildID, kinds)
			if err != nil {
				return "", err
			}
			id = itemStr(channel, "id")
		default:
			return "", usageError("a layout entry needs an id or a name: " + pySlice(oneLine(ref), 80))
		}
		if seen[id] {
			return "", usageError(channelLabel(byID[id]) + " is listed twice")
		}
		seen[id] = true
		return id, nil
	}
	var topIDs []string
	for _, ref := range list(getOr(file, "top", []any{})) {
		id, err := resolve(ref, false)
		if err != nil {
			return err
		}
		topIDs = append(topIDs, id)
	}
	var categories []string
	wanted := newChildren()
	wanted.set(top, topIDs)
	sync := map[string]bool{}
	for _, entry := range list(item(file, "categories")) {
		_, isDict := entry.(object)
		_, isString := entry.(string)
		if !isDict && !isString {
			text, _ := pyjson.Dumps(entry, jsonout.Options{})
			return usageError("a category entry is an object or a name: " + pySlice(text, 80))
		}
		category, err := resolve(entry, true)
		if err != nil {
			return err
		}
		categories = append(categories, category)
		var listed any = []any{}
		if isDict {
			listed = getOr(entry, "channels", []any{})
		}
		refs, isList := listed.([]any)
		if !isList {
			return usageError(fmt.Sprintf("the channels of %s must be a list", str(get(byID[category], "name"))))
		}
		var ids []string
		for _, ref := range refs {
			id, err := resolve(ref, false)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		wanted.set(category, ids)
		if isDict && get(entry, "sync_permissions") == true {
			sync[category] = true
		}
	}
	nowCategories, nowChildren := currentLayout(channels)
	var kept []string
	for _, c := range nowCategories {
		if !seen[c] {
			kept = append(kept, c)
		}
	}
	categories = append(categories, kept...)
	for _, parent := range nowChildren.keys {
		var rest []string
		for _, c := range nowChildren.ids[parent] {
			if !seen[c] {
				rest = append(rest, c)
			}
		}
		if len(rest) > 0 {
			ids, _ := wanted.get(parent)
			wanted.set(parent, append(slices.Clone(ids), rest...))
			kept = append(kept, rest...)
		}
	}
	var full []string
	for _, parent := range wanted.keys {
		if parent != top && len(wanted.ids[parent]) > categoryLimit {
			full = append(full, fmt.Sprintf("%s (%d)", str(get(byID[parent], "name")), len(wanted.ids[parent])))
		}
	}
	if len(full) > 0 {
		return usageError("over Discord's limit of 50 channels per category: " + strings.Join(full, ", "))
	}
	var roleNames map[string]string
	if len(sync) > 0 {
		if roleNames, err = a.roleNames(guildID); err != nil {
			return err
		}
	}
	change := newLayoutChange(channels, categories, wanted, sync, nil, roleNames)
	if len(kept) > 0 {
		names := make([]string, len(kept))
		for index, c := range kept {
			names[index] = str(getOr(byID[c], "name", c))
		}
		change.lines = append(change.lines, "not in the file, kept after the listed ones: "+strings.Join(names, ", "))
	}
	plans := a.changePlans(guildID, change)
	description := fmt.Sprintf("rearrange the channels of %s as in %s", itemStr(g, "name"), args.File)
	if len(plans) == 0 {
		lines := []string{fmt.Sprintf("nothing to change: %s already matches %s", itemStr(g, "name"), args.File)}
		for _, line := range change.lines {
			lines = append(lines, "  "+line)
		}
		a.emit(newObject("ok", true, "changed", false, "changes", stringList(change.lines)), lines...)
		return nil
	}
	ran, err := a.applyAll(description, plans, change.lines)
	if err != nil || !ran {
		return err
	}
	lines := []string{"ok: " + description}
	for _, line := range change.lines {
		lines = append(lines, "  "+line)
	}
	a.emit(newObject("ok", true, "changed", true, "description", description, "changes", stringList(change.lines)),
		lines...)
	return nil
}

func (a *App) cmdChannelDelete() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	plan := &Plan{Description: fmt.Sprintf("DELETE channel %s and all its messages", channelLabel(channel)),
		Method: "DELETE", Path: "/channels/" + itemStr(channel, "id"), Destructive: true}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

// showPerms reads a channel's or category's overwrites, per role or member, and whether it is synced.
func (a *App) showPerms() error {
	args := a.args
	if args.Target != "" || args.Allow != "" || args.Deny != "" || args.Inherit != "" || args.Clear {
		return usageError("--show only reads: drop the target and --allow/--deny/--inherit/--clear")
	}
	scope, err := a.guildIDOf()
	if err != nil {
		return err
	}
	channel, err := a.placeable(args.Channel, scope, placeableTypes)
	if err != nil {
		return err
	}
	guildID := itemStr(channel, "guild_id")
	roles, err := a.roleNames(guildID)
	if err != nil {
		return err
	}
	channels, err := a.client.channels(guildID)
	if err != nil {
		return err
	}
	var parent object
	for _, c := range channels {
		if pyEq(item(c, "id"), get(channel, "parent_id")) {
			parent = c
			break
		}
	}
	var parentValue any
	if parent != nil {
		parentValue = parent
	}
	synced, known := permsSynced(channel, parentValue)
	overwrites := slices.Clone(list(getOr(channel, "permission_overwrites", []any{})))
	slices.SortStableFunc(overwrites, func(x, y any) int {
		xOther, yOther := itemStr(x, "id") != guildID, itemStr(y, "id") != guildID
		if xOther != yOther {
			if !xOther {
				return -1
			}
			return 1
		}
		if order := pyIntBig(getOr(x, "type", 0)).Cmp(pyIntBig(getOr(y, "type", 0))); order != 0 {
			return order
		}
		return strings.Compare(itemStr(x, "id"), itemStr(y, "id"))
	})
	rows := []any{}
	var lines []string
	for _, o := range overwrites {
		id := itemStr(o, "id")
		var kind, name string
		if pyIntBig(getOr(o, "type", 0)).Sign() == 0 {
			kind = "role"
			if name = roles[id]; name == "" {
				if _, ok := roles[id]; !ok {
					name = "role " + id
				}
			}
		} else {
			kind = "member"
			member, err := a.client.request("GET", "/guilds/"+guildID+"/members/"+id, nil, nil, "", nil)
			var discord *DiscordError
			switch {
			case err == nil:
				name = "member " + userLabel(item(member, "user"))
			case errors.As(err, &discord):
				name = fmt.Sprintf("member %s (not in the server)", id)
			default:
				return err
			}
		}
		allow, deny := pyIntBig(getOr(o, "allow", 0)), pyIntBig(getOr(o, "deny", 0))
		row := newObject("id", item(o, "id"), "type", kind, "name", name, "allow", permissionNames(allow),
			"deny", permissionNames(deny), "allow_bits", allow.String(), "deny_bits", deny.String())
		rows = append(rows, row)
		lines = append(lines, fmt.Sprintf("  %s: allow %s | deny %s", name, permissionNames(allow), permissionNames(deny)))
	}
	where := "at the top (nothing inherited)"
	var category, syncedValue any
	if parent != nil {
		state := "own permissions (differ from the category)"
		if synced {
			state = "synced with it"
		}
		where = fmt.Sprintf("in %s, %s", str(get(parent, "name")), state)
		category = newObject("id", item(parent, "id"), "name", get(parent, "name"))
	}
	if known {
		syncedValue = synced
	}
	if len(rows) == 0 {
		lines = append(lines, "  no overwrites: the server's role permissions apply")
	}
	a.emit(newObject("channel", newObject("id", item(channel, "id"), "name", get(channel, "name"),
		"type", channelTypeValue(channel)), "category", category, "synced", syncedValue, "overwrites", rows),
		append([]string{channelLabel(channel) + " " + where}, lines...)...)
	return nil
}

func (a *App) cmdChannelPerms() error {
	args := a.args
	if args.Show {
		return a.showPerms()
	}
	if args.Target == "" {
		return usageError("name the role, member or @everyone to change, or use --show to read")
	}
	channel, err := a.client.channel(args.Channel, args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	guildID := itemStr(channel, "guild_id")
	var targetID any
	var kind int
	var label string
	if folded := casefold(args.Target); folded == "@everyone" || folded == "everyone" {
		targetID, kind, label = item(channel, "guild_id"), 0, "@everyone"
	} else {
		role, err := a.client.role(guildID, args.Target)
		var usage *UsageError
		switch {
		case err == nil:
			targetID, kind, label = item(role, "id"), 0, "role "+itemStr(role, "name")
		case errors.As(err, &usage) && strings.HasPrefix(usage.Message, "no role"):
			member, err := a.client.member(guildID, args.Target)
			if err != nil {
				return err
			}
			user := item(member, "user")
			targetID, kind, label = item(user, "id"), 1, "member "+userLabel(user)
		default:
			return err // an ambiguous role name stays an error, never a member guess
		}
	}
	allow, deny := new(big.Int), new(big.Int)
	for _, o := range list(getOr(channel, "permission_overwrites", []any{})) {
		if pyEq(item(o, "id"), targetID) {
			allow, deny = pyIntBig(item(o, "allow")), pyIntBig(item(o, "deny"))
			break
		}
	}
	channelText := channelLabel(channel)
	requestPath := "/channels/" + itemStr(channel, "id") + "/permissions/" + str(targetID)
	if args.Clear {
		plan := &Plan{Description: fmt.Sprintf("remove the permission overwrite for %s on %s (was allow: %s; deny: %s)",
			label, channelText, permissionNames(allow), permissionNames(deny)), Method: "DELETE", Path: requestPath,
			Destructive: true}
		result, err := a.apply(plan)
		return a.done(plan, result, err)
	}
	addAllow, err := parsePermissions(args.Allow)
	if err != nil {
		return err
	}
	addDeny, err := parsePermissions(args.Deny)
	if err != nil {
		return err
	}
	inherit, err := parsePermissions(args.Inherit)
	if err != nil {
		return err
	}
	if addAllow.Sign() == 0 && addDeny.Sign() == 0 && inherit.Sign() == 0 {
		return usageError("give --allow, --deny, --inherit or --clear")
	}
	newAllow := new(big.Int).AndNot(new(big.Int).AndNot(new(big.Int).Or(allow, addAllow), addDeny), inherit)
	newDeny := new(big.Int).AndNot(new(big.Int).AndNot(new(big.Int).Or(deny, addDeny), addAllow), inherit)
	plan := &Plan{Description: fmt.Sprintf("set permissions for %s on %s: allow %s -> %s; deny %s -> %s", label,
		channelText, permissionNames(allow), permissionNames(newAllow), permissionNames(deny), permissionNames(newDeny)),
		Method: "PUT", Path: requestPath,
		Body:        newObject("type", kind, "allow", newAllow.String(), "deny", newDeny.String()),
		Destructive: true}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}
