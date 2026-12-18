package discordbot

// Roles (the Python's roles module).

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
	"unicode"
)

// pyHexInt is int(text, 16): spaces around, a sign, an optional 0x prefix, single underscores between digits.
func pyHexInt(text string) *big.Int {
	body := strings.TrimFunc(text, isPySpace)
	negative := false
	if strings.HasPrefix(body, "-") || strings.HasPrefix(body, "+") {
		negative, body = body[0] == '-', body[1:]
	}
	if len(body) > 2 && (body[:2] == "0x" || body[:2] == "0X") {
		body = body[2:]
		if strings.HasPrefix(body, "_") {
			body = body[1:]
		}
	}
	valid := body != "" && !strings.HasPrefix(body, "_") && !strings.HasSuffix(body, "_") &&
		!strings.Contains(body, "__")
	digits := strings.ReplaceAll(body, "_", "")
	for _, r := range digits {
		if !unicode.Is(unicode.ASCII_Hex_Digit, r) {
			valid = false
		}
	}
	number, ok := new(big.Int).SetString(digits, 16)
	if !valid || !ok {
		raise("ValueError", "invalid literal for int() with base 16: %s", repr(text))
	}
	if negative {
		number.Neg(number)
	}
	return number
}

// hex06 is Python's format(value, "06x"): the sign counts in the width.
func hex06(value *big.Int) string {
	digits := new(big.Int).Abs(value).Text(16)
	if value.Sign() < 0 {
		return "-" + strings.Repeat("0", max(0, 5-len(digits))) + digits
	}
	return strings.Repeat("0", max(0, 6-len(digits))) + digits
}

func (a *App) cmdRoleCreate() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	perms, err := parsePermissions(a.args.Permissions)
	if err != nil {
		return err
	}
	body := newObject("name", a.args.Name, "permissions", perms.String(), "hoist", a.args.HoistFlag,
		"mentionable", a.args.MentionFlag)
	if a.args.Color != "" {
		body.Set("color", rawNumber(pyHexInt(strings.TrimPrefix(a.args.Color, "#"))))
	}
	plan := &Plan{Description: fmt.Sprintf("create role %s in %s with permissions %s", a.args.Name, itemStr(g, "name"),
		permissionNames(perms)), Method: "POST", Path: "/guilds/" + itemStr(g, "id") + "/roles", Body: body,
		Destructive: perms.Sign() != 0}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

func (a *App) cmdRoleEdit() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	role, err := a.client.role(itemStr(g, "id"), a.args.Role)
	if err != nil {
		return err
	}
	args := a.args
	if args.Given("position") || args.Above != "" || args.Below != "" {
		for _, dest := range []string{"name", "color", "permissions", "grant", "revoke", "hoist", "mentionable"} {
			if args.Given(dest) {
				return usageError("move a role on its own (Discord moves roles with a separate request)")
			}
		}
		plan, err := a.roleMovePlan(g, role)
		if err != nil {
			return err
		}
		if plan == nil {
			a.emit(newObject("ok", true, "changed", false),
				fmt.Sprintf("nothing to change: role %s is already there", itemStr(role, "name")))
			return nil
		}
		result, err := a.apply(plan)
		return a.done(plan, result, err)
	}
	body := newObject()
	var changes []string
	if args.Given("name") && !pyEq(args.Name, item(role, "name")) {
		body.Set("name", args.Name)
		changes = append(changes, fmt.Sprintf("name %s -> %s", itemStr(role, "name"), args.Name))
	}
	if args.Given("color") {
		color := pyHexInt(strings.TrimPrefix(args.Color, "#"))
		body.Set("color", rawNumber(color))
		current := getOr(role, "color", 0)
		if !isIntValue(current) {
			raise("TypeError", "unsupported format string passed to %s.__format__", typeName(current))
		}
		changes = append(changes, fmt.Sprintf("color #%s -> #%s", hex06(pyIntBig(current)), hex06(color)))
	}
	for _, flag := range []struct {
		name  string
		value bool
	}{{"hoist", args.Hoist}, {"mentionable", args.Mentionable}} {
		if args.Given(flag.name) && !pyEq(flag.value, get(role, flag.name)) {
			body.Set(flag.name, flag.value)
			changes = append(changes, fmt.Sprintf("%s %s -> %s", flag.name, str(get(role, flag.name)), str(flag.value)))
		}
	}
	before := pyIntBig(getOr(role, "permissions", "0"))
	if args.Given("permissions") || args.Grant != "" || args.Revoke != "" {
		after := before
		if args.Given("permissions") {
			if after, err = parsePermissions(args.Permissions); err != nil {
				return err
			}
		}
		grant, err := parsePermissions(args.Grant)
		if err != nil {
			return err
		}
		revoke, err := parsePermissions(args.Revoke)
		if err != nil {
			return err
		}
		after = new(big.Int).AndNot(new(big.Int).Or(after, grant), revoke)
		if after.Cmp(before) != 0 {
			body.Set("permissions", after.String())
			changes = append(changes, fmt.Sprintf("permissions %s -> %s", permissionNames(before), permissionNames(after)))
		}
	}
	if len(changes) == 0 {
		return usageError(fmt.Sprintf("nothing to change on role %s; give --name, --color, --permissions, "+
			"--grant, --revoke, --[no-]hoist, --[no-]mentionable or --position", itemStr(role, "name")))
	}
	plan := &Plan{Description: fmt.Sprintf("edit role %s (%s) in %s: %s", itemStr(role, "name"), itemStr(role, "id"),
		itemStr(g, "name"), strings.Join(changes, "; ")), Method: "PATCH",
		Path: "/guilds/" + itemStr(g, "id") + "/roles/" + itemStr(role, "id"), Body: body,
		Destructive: body.Has("permissions")}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

// roleMovePlan renumbers the whole role list with the role at its new place. A request with only the moved role
// lets ties decide (Discord keeps the role where it was when another role holds that position), so every role whose
// position changes is sent: 1..n from the bottom, @everyone staying 0. --above/--below name the neighbour; --position
// N puts the role at N (1 = just above @everyone). nil: nothing to change.
func (a *App) roleMovePlan(g, role object) (*Plan, error) {
	guildID := itemStr(g, "id")
	value, err := a.client.request("GET", "/guilds/"+guildID+"/roles", nil, nil, "", nil)
	if err != nil {
		return nil, err
	}
	var stack []object
	for _, r := range objects(value) {
		if !pyEq(item(r, "id"), item(g, "id")) {
			stack = append(stack, r)
		}
	}
	slices.SortStableFunc(stack, func(x, y object) int {
		if order := pyCompare(getOr(x, "position", 0), getOr(y, "position", 0)); order != 0 {
			return order
		}
		return pyIntBig(item(y, "id")).Cmp(pyIntBig(item(x, "id"))) // -int(id)
	})
	if pyEq(item(role, "id"), item(g, "id")) {
		return nil, usageError("@everyone always stays at the bottom")
	}
	var others []object
	for _, r := range stack {
		if !pyEq(item(r, "id"), item(role, "id")) {
			others = append(others, r)
		}
	}
	var index int
	if a.args.Above != "" || a.args.Below != "" {
		ref := a.args.Above
		if ref == "" {
			ref = a.args.Below
		}
		anchor, err := a.client.role(guildID, ref)
		if err != nil {
			return nil, err
		}
		if pyEq(item(anchor, "id"), item(role, "id")) {
			return nil, usageError("a role cannot go above or below itself")
		}
		if pyEq(item(anchor, "id"), item(g, "id")) {
			index = 0
		} else {
			index = slices.IndexFunc(others, func(r object) bool { return pyEq(item(r, "id"), item(anchor, "id")) })
			if index < 0 {
				raise("StopIteration", "")
			}
			if a.args.Above != "" {
				index++
			}
		}
	} else {
		index = min(max(a.args.Position, 1), len(others)+1) - 1
	}
	order := append(append(append([]object{}, others[:index]...), role), others[index:]...)
	var entries []any
	for position, r := range order {
		if !pyEq(get(r, "position"), position+1) {
			entries = append(entries, newObject("id", item(r, "id"), "position", position+1))
		}
	}
	if len(entries) == 0 {
		return nil, nil
	}
	below := "@everyone"
	if index > 0 {
		below = itemStr(order[index-1], "name")
	}
	above := "nothing (the top)"
	if index+1 < len(order) {
		above = itemStr(order[index+1], "name")
	}
	return &Plan{Description: fmt.Sprintf("move role %s (%s) in %s from position %s to %d, above %s and below %s "+
		"(%d roles renumbered)", itemStr(role, "name"), itemStr(role, "id"), itemStr(g, "name"),
		str(get(role, "position")), index+1, below, above, len(entries)), Method: "PATCH",
		Path: "/guilds/" + guildID + "/roles", Body: entries, Destructive: true}, nil
}

func (a *App) cmdRoleDelete() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	role, err := a.client.role(itemStr(g, "id"), a.args.Role)
	if err != nil {
		return err
	}
	plan := &Plan{Description: fmt.Sprintf("DELETE role %s (%s) in %s", itemStr(role, "name"), itemStr(role, "id"),
		itemStr(g, "name")), Method: "DELETE", Path: "/guilds/" + itemStr(g, "id") + "/roles/" + itemStr(role, "id"),
		Destructive: true}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

func (a *App) cmdRoleAssign() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	member, err := a.memberIn(g)
	if err != nil {
		return err
	}
	role, err := a.client.role(itemStr(g, "id"), a.args.Role)
	if err != nil {
		return err
	}
	verb, preposition, method := "remove", "from", "DELETE"
	if a.args.Command == "role-add" {
		verb, preposition, method = "give", "to", "PUT"
	}
	user := item(member, "user")
	plan := &Plan{Description: fmt.Sprintf("%s role %s %s %s in %s", verb, itemStr(role, "name"), preposition,
		userLabel(user), itemStr(g, "name")), Method: method,
		Path:        "/guilds/" + itemStr(g, "id") + "/members/" + itemStr(user, "id") + "/roles/" + itemStr(role, "id"),
		Destructive: true}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}
