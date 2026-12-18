package discordbot

// Permission names and channel overwrites (the Python's permissions module). Permission sets are Python ints, so
// math/big: a number given on the command line has no width limit there.

import (
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
)

var permissions = map[string]uint{
	"create_instant_invite": 0, "kick_members": 1, "ban_members": 2, "administrator": 3,
	"manage_channels": 4, "manage_guild": 5, "add_reactions": 6, "view_audit_log": 7,
	"priority_speaker": 8, "stream": 9, "view_channel": 10, "send_messages": 11,
	"send_tts_messages": 12, "manage_messages": 13, "embed_links": 14, "attach_files": 15,
	"read_message_history": 16, "mention_everyone": 17, "use_external_emojis": 18,
	"view_guild_insights": 19, "connect": 20, "speak": 21, "mute_members": 22,
	"deafen_members": 23, "move_members": 24, "use_vad": 25, "change_nickname": 26,
	"manage_nicknames": 27, "manage_roles": 28, "manage_webhooks": 29,
	"manage_guild_expressions": 30, "use_application_commands": 31, "request_to_speak": 32,
	"manage_events": 33, "manage_threads": 34, "create_public_threads": 35,
	"create_private_threads": 36, "use_external_stickers": 37, "send_messages_in_threads": 38,
	"use_embedded_activities": 39, "moderate_members": 40,
}

var permissionSeparators = regexp.MustCompile(`[,\s]+`)

func parsePermissions(text string) (*big.Int, error) {
	bits := new(big.Int)
	if text == "" {
		return bits, nil
	}
	for _, entry := range permissionSeparators.Split(strip(text), -1) {
		if entry == "" {
			continue
		}
		if isDigits(entry) {
			number, _ := parseDecimal(entry)
			bits.Or(bits, number)
		} else if bit, ok := permissions[strings.ToLower(entry)]; ok {
			bits.SetBit(bits, int(bit), 1)
		} else {
			known := make([]string, 0, len(permissions))
			for name := range permissions {
				known = append(known, name)
			}
			slices.Sort(known)
			return nil, usageError(fmt.Sprintf("unknown permission %s; known: %s", repr(entry),
				strings.Join(known, ", ")))
		}
	}
	return bits, nil
}

func permissionNames(bits *big.Int) string {
	type named struct {
		name string
		bit  uint
	}
	ordered := make([]named, 0, len(permissions))
	for name, bit := range permissions {
		ordered = append(ordered, named{name, bit})
	}
	slices.SortFunc(ordered, func(a, b named) int { return int(a.bit) - int(b.bit) })
	var found []string
	for _, entry := range ordered {
		if bits.Bit(int(entry.bit)) == 1 {
			found = append(found, entry.name)
		}
	}
	if len(found) == 0 {
		return "none"
	}
	return strings.Join(found, ", ")
}

// overwriteKey is one overwrite as overwrite_set compares it: (id, type, allow, deny).
func overwriteKey(o any) string {
	return fmt.Sprintf("%s|%s|%s|%s", itemStr(o, "id"), pyIntBig(getOr(o, "type", 0)), pyIntBig(getOr(o, "allow", 0)),
		pyIntBig(getOr(o, "deny", 0)))
}

func overwriteSet(overwrites any) map[string]bool {
	set := map[string]bool{}
	for _, o := range orList(overwrites) {
		set[overwriteKey(o)] = true
	}
	return set
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if !b[key] {
			return false
		}
	}
	return true
}

// permsSynced is whether a channel's overwrites equal its category's; known is false at the top (Python's None),
// where nothing is inherited.
func permsSynced(channel, parent any) (synced, known bool) {
	if parent == nil {
		return false, false
	}
	return sameSet(overwriteSet(get(channel, "permission_overwrites")),
		overwriteSet(get(parent, "permission_overwrites"))), true
}

// syncedValue is permsSynced as JSON (null at the top).
func syncedValue(channel, parent any) any {
	synced, known := permsSynced(channel, parent)
	if !known {
		return nil
	}
	return synced
}

// overwriteDiff is what replacing overwrites before with after changes, per role or member; 'no change' when equal.
func overwriteDiff(before, after any, names map[string]string) string {
	old, updated := map[string]any{}, map[string]any{}
	ids := map[string]bool{}
	for _, o := range orList(before) {
		old[itemStr(o, "id")] = o
		ids[itemStr(o, "id")] = true
	}
	for _, o := range orList(after) {
		updated[itemStr(o, "id")] = o
		ids[itemStr(o, "id")] = true
	}
	rules := func(o any) string {
		if !truthy(o) {
			return "nothing"
		}
		var parts []string
		for _, verb := range []string{"allow", "deny"} {
			if bits := pyIntBig(getOr(o, verb, 0)); bits.Sign() != 0 {
				parts = append(parts, verb+" "+permissionNames(bits))
			}
		}
		if len(parts) == 0 {
			return "nothing"
		}
		return strings.Join(parts, "; ")
	}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	slices.Sort(sorted)
	var changes []string
	for _, id := range sorted {
		before, after := old[id], updated[id]
		oldKey, newKey := "", ""
		if before != nil {
			oldKey = overwriteKey(before)
		}
		if after != nil {
			newKey = overwriteKey(after)
		}
		if oldKey == newKey {
			continue
		}
		source := before
		if !truthy(source) {
			source = after
		}
		if !truthy(source) {
			source = newObject()
		}
		kind := pyIntBig(getOr(source, "type", 0))
		who, ok := names[id]
		if !ok {
			label := "role"
			if kind.Sign() != 0 {
				label = "member"
			}
			who = label + " " + id
		}
		changes = append(changes, fmt.Sprintf("%s: %s -> %s", who, rules(before), rules(after)))
	}
	if len(changes) == 0 {
		return "no change"
	}
	return strings.Join(changes, " | ")
}
