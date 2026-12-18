package discordbot

// Channel order and layout changes (the Python's layout module). The top (no category, Python's None) is the
// parent "".

import (
	"fmt"
	"slices"
	"strings"
)

// top is the parent of the channels in no category.
const top = ""

// children is {parent: child ids} in insertion order (a Python dict).
type children struct {
	keys []string
	ids  map[string][]string
}

func newChildren() *children { return &children{ids: map[string][]string{}} }

func (c *children) set(parent string, ids []string) {
	if _, ok := c.ids[parent]; !ok {
		c.keys = append(c.keys, parent)
	}
	c.ids[parent] = ids
}

func (c *children) get(parent string) ([]string, bool) {
	ids, ok := c.ids[parent]
	return ids, ok
}

func (c *children) has(parent string) bool {
	_, ok := c.ids[parent]
	return ok
}

// parentOf is {child id: parent}.
func (c *children) parentOf() map[string]string {
	out := map[string]string{}
	for _, parent := range c.keys {
		for _, id := range c.ids[parent] {
			out[id] = parent
		}
	}
	return out
}

// parentKey is a channel's parent_id as a children key ("" for None).
func parentKey(value any) string {
	if value == nil {
		return top
	}
	return str(value)
}

// positionCompare orders by (position, int(id)), Python's position_key.
func positionCompare(a, b object) int {
	if order := pyCompare(getOr(a, "position", 0), getOr(b, "position", 0)); order != 0 {
		return order
	}
	return pyIntBig(item(a, "id")).Cmp(pyIntBig(item(b, "id")))
}

// displayOrder is siblings as Discord shows them: text-like channels first, then voice and stage, each by position.
func displayOrder(channels []object) []object {
	out := slices.Clone(channels)
	slices.SortStableFunc(out, func(a, b object) int {
		x, y := voiceTypes.has(get(a, "type")), voiceTypes.has(get(b, "type"))
		if x != y {
			if !x {
				return -1
			}
			return 1
		}
		return positionCompare(a, b)
	})
	return out
}

// currentLayout is the category ids in order and {parent or top: child ids in display order}; threads excluded.
func currentLayout(channels []object) ([]string, *children) {
	var categoryList, others []object
	for _, c := range channels {
		switch {
		case pyEq(get(c, "type"), 4):
			categoryList = append(categoryList, c)
		case !threadTypes.has(get(c, "type")):
			others = append(others, c)
		}
	}
	slices.SortStableFunc(categoryList, positionCompare)
	tree := newChildren()
	tree.set(top, nil)
	categories := make([]string, len(categoryList))
	for index, c := range categoryList {
		categories[index] = itemStr(c, "id")
		tree.set(categories[index], nil)
	}
	for _, c := range displayOrder(others) {
		parent := parentKey(get(c, "parent_id"))
		if !tree.has(parent) {
			parent = top
		}
		ids, _ := tree.get(parent)
		tree.set(parent, append(ids, itemStr(c, "id")))
	}
	return categories, tree
}

// layoutChange is the requests that turn the current layout into the wanted one, and what they do.
type layoutChange struct {
	positions []object       // entries for PATCH /guilds/{id}/channels (changePlans splits them)
	syncs     [][2]object    // (channel, category) whose overwrites get the category's
	lines     []string       // what changes, for people
	names     map[string]any // id -> channel or category name; top -> "the top"
}

// newLayoutChange diffs a wanted layout against the guild's channels. Every container (the top, or a category) whose
// order or members change gets all its members renumbered 0..n-1, so ties never decide the order. A channel that
// changes category carries parent_id, and lock_permissions when its new category is in sync; a channel that stays in
// a sync category with different overwrites gets the category's overwrites with its own request. only (when not
// nil) limits syncing to those channel ids.
func newLayoutChange(channels []object, categories []string, wanted *children, sync map[string]bool,
	only map[string]bool, roleNames map[string]string) layoutChange {
	byID := map[string]object{}
	kinds := map[string]any{}
	for _, c := range channels {
		id := itemStr(c, "id")
		byID[id] = c
		kinds[id] = getOr(c, "type", 0)
	}
	nowCategories, nowChildren := currentLayout(channels)
	parentNow := nowChildren.parentOf()
	label := map[string]string{top: "(top)"}
	for _, id := range nowCategories {
		label[id] = str(getOr(byID[id], "name", id))
	}
	labelOf := func(parent string) string {
		text, ok := label[parent]
		if !ok {
			raise("KeyError", "%s", repr(parent))
		}
		return text
	}
	var entryOrder []string
	entries := map[string]object{}
	entry := func(id string) object {
		if found, ok := entries[id]; ok {
			return found
		}
		entries[id] = newObject("id", id)
		entryOrder = append(entryOrder, id)
		return entries[id]
	}
	var lines []string
	if !slices.Equal(categories, nowCategories) {
		labels := make([]string, len(categories))
		for index, id := range categories {
			entry(id).Set("position", index)
			labels[index] = labelOf(id)
		}
		lines = append(lines, "categories: "+strings.Join(labels, " > "))
	}
	parentValue := func(parent string) any {
		if parent == top {
			return nil
		}
		return parent
	}
	for _, parent := range wanted.keys {
		ids := normalized(wanted.ids[parent], kinds)
		movedIn := map[string]bool{}
		for _, id := range ids {
			if parentNow[id] != parent {
				movedIn[id] = true
			}
		}
		now, _ := nowChildren.get(parent)
		if slices.Equal(ids, now) && len(movedIn) == 0 {
			continue
		}
		parts := make([]string, len(ids))
		for index, id := range ids {
			e := entry(id)
			e.Set("position", index)
			if movedIn[id] {
				e.Set("parent_id", parentValue(parent))
				if sync[parent] && (only == nil || only[id]) {
					e.Set("lock_permissions", true)
				}
			}
			parts[index] = "#" + str(get(byID[id], "name"))
			if movedIn[id] {
				synced := ""
				if truthy(get(e, "lock_permissions")) {
					synced = ", permissions synced"
				}
				parts[index] += " (from " + labelOf(parentNow[id]) + synced + ")"
			}
		}
		lines = append(lines, labelOf(parent)+": "+strings.Join(parts, ", "))
	}
	var syncs [][2]object
	for _, parent := range wanted.keys {
		if !sync[parent] {
			continue
		}
		for _, id := range wanted.ids[parent] {
			if (only == nil || only[id]) && parentNow[id] == parent {
				if synced, _ := permsSynced(byID[id], byID[parent]); !synced {
					syncs = append(syncs, [2]object{byID[id], byID[parent]})
				}
			}
		}
	}
	var movedSynced [][2]object
	positions := make([]object, len(entryOrder))
	for index, id := range entryOrder {
		e := entries[id]
		positions[index] = e
		if truthy(get(e, "lock_permissions")) {
			movedSynced = append(movedSynced, [2]object{byID[id], byID[str(item(e, "parent_id"))]})
		}
	}
	if roleNames == nil {
		roleNames = map[string]string{}
	}
	for _, pair := range append(movedSynced, syncs...) {
		channel, parent := pair[0], pair[1]
		lines = append(lines, fmt.Sprintf("permissions of #%s become %s's: %s", str(get(channel, "name")),
			str(get(parent, "name")), overwriteDiff(get(channel, "permission_overwrites"),
				get(parent, "permission_overwrites"), roleNames)))
	}
	names := map[string]any{top: "the top"}
	for _, c := range channels {
		names[itemStr(c, "id")] = getOr(c, "name", item(c, "id"))
	}
	return layoutChange{positions, syncs, lines, names}
}
