package discordbot

// What every command shares: output, dry run and confirmation (the Python's base module).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/discord/internal/pyjson"
)

// App runs one command.
type App struct {
	ctx    context.Context
	args   *Args
	client *Client
	out    io.Writer
	stdin  io.Reader
	fetch  Fetch
	now    func() time.Time
}

// readStdin is stdin.read().
func (a *App) readStdin() (string, error) {
	data, err := io.ReadAll(a.stdin)
	return string(data), err
}

// oneLine is json.dumps(value, ensure_ascii=False).
func oneLine(value any) string {
	text, err := pyjson.Dumps(value, jsonout.Options{UTF8: true})
	if err != nil {
		raise("TypeError", "%v", err)
	}
	return text
}

// emit prints data as JSON with --json, else the human lines.
func (a *App) emit(data any, human ...string) {
	if a.args.JSON {
		text, err := pyjson.Dumps(data, jsonout.Options{Indent: 2, UTF8: true})
		if err != nil {
			raise("TypeError", "%v", err)
		}
		fmt.Fprintln(a.out, text)
		return
	}
	for _, line := range human {
		fmt.Fprintln(a.out, line)
	}
}

// merged is {**first, **second}: second's keys after first's (a repeated key keeps first's place, second's value).
func merged(first, second object) object {
	out := first.Copy()
	for _, key := range second.Keys() {
		value, _ := second.Get(key)
		out.Set(key, value)
	}
	return out
}

// apply runs a plan: --dry-run prints it (and returns nil); a destructive plan without --yes is refused; otherwise
// it is sent and Discord's answer returned.
func (a *App) apply(plan *Plan) (any, error) {
	describe := func() []string {
		lines := []string{"  " + plan.Method + " " + plan.Path}
		if plan.Body != nil {
			lines = append(lines, "  body: "+oneLine(plan.Body))
		}
		return lines
	}
	if a.args.DryRun {
		lines := append([]string{"dry run: would " + plan.Description}, describe()...)
		for _, file := range plan.Files {
			lines = append(lines, fmt.Sprintf("  attach: %s  %d bytes  %s", file.Filename, len(file.Data),
				file.ContentType))
		}
		a.emit(merged(newObject("dry_run", true), plan.asDict()), lines...)
		return nil, nil
	}
	if plan.Destructive && !a.args.Yes {
		lines := append([]string{"refused: this would " + plan.Description}, describe()...)
		a.emit(merged(newObject("refused", true, "needs", "--yes"), plan.asDict()),
			append(lines, "  re-run with --yes to apply")...)
		return nil, errConfirmationRequired
	}
	reason := plan.Reason
	if reason == "" {
		reason = a.args.Reason
	}
	result, err := a.client.request(plan.Method, plan.Path, nil, plan.Body, reason, plan.Files)
	var discord *DiscordError
	if errors.As(err, &discord) && plan.ThreadHint != "" && strings.HasPrefix(discord.Message, "HTTP 403") {
		return nil, discordError(discord.Message + "; for threads the bot needs " + plan.ThreadHint)
	}
	return result, err
}

// done prints a plan's result ("ok: ..."; nothing after a dry run).
func (a *App) done(plan *Plan, result any, err error) error {
	if err != nil {
		return err
	}
	if result == nil && a.args.DryRun {
		return nil
	}
	if result == nil {
		result = merged(newObject("ok", true), plan.asDict())
	}
	a.emit(result, "ok: "+plan.Description)
	return nil
}

// applyAll runs several requests behind one confirmation: --dry-run and a refusal print them all; they run in
// order. It returns whether they ran (false after a dry run).
func (a *App) applyAll(description string, plans []*Plan, lines []string) (bool, error) {
	destructive := false
	requests := make([]any, len(plans))
	for index, plan := range plans {
		destructive = destructive || plan.Destructive
		requests[index] = plan.asDict()
	}
	changes := make([]any, len(lines))
	for index, line := range lines {
		changes[index] = line
	}
	data := newObject("description", description, "changes", changes, "destructive", destructive,
		"requests", requests)
	var human []string
	for _, line := range lines {
		human = append(human, "  "+line)
	}
	human = append(human, fmt.Sprintf("requests (%d):", len(plans)))
	for _, plan := range plans {
		line := fmt.Sprintf("  %s %s: %s", plan.Method, plan.Path, plan.Description)
		if _, isDict := plan.Body.(object); isDict {
			line += "  body: " + oneLine(plan.Body)
		}
		human = append(human, line)
	}
	if a.args.DryRun {
		a.emit(merged(newObject("dry_run", true), data), append([]string{"dry run: would " + description}, human...)...)
		return false, nil
	}
	if destructive && !a.args.Yes {
		out := append([]string{"refused: this would " + description}, human...)
		a.emit(merged(newObject("refused", true, "needs", "--yes"), data), append(out, "  re-run with --yes to apply")...)
		return false, errConfirmationRequired
	}
	for index, plan := range plans {
		reason := plan.Reason
		if reason == "" {
			reason = a.args.Reason
		}
		if _, err := a.client.request(plan.Method, plan.Path, nil, plan.Body, reason, nil); err != nil {
			var discord *DiscordError
			if index == 0 || !errors.As(err, &discord) {
				return false, err
			}
			return false, discordError(fmt.Sprintf("%s; %d of %d requests were already applied (the last one: %s); "+
				"rerun to finish: what is already in place is skipped", discord.Message, index, len(plans),
				plans[index-1].Description))
		}
	}
	return true, nil
}

// roleNames is {role id: @name} of a guild, @everyone included.
func (a *App) roleNames(guildID string) (map[string]string, error) {
	value, err := a.client.request("GET", "/guilds/"+guildID+"/roles", nil, nil, "", nil)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range orList(value) {
		out[itemStr(r, "id")] = "@" + strings.TrimPrefix(itemStr(r, "name"), "@")
	}
	out[guildID] = "@everyone"
	return out, nil
}

// changePlans: Discord changes the parent of only one channel per bulk request (error 40009), so each channel that
// changes category gets its own request, then one request sets every position.
func (a *App) changePlans(guildID string, change layoutChange) []*Plan {
	requestPath := "/guilds/" + guildID + "/channels"
	name := func(value any) string {
		if found, ok := change.names[parentKey(value)]; ok {
			return str(found)
		}
		return str(value)
	}
	var plans []*Plan
	var places []any
	for _, e := range change.positions {
		if e.Has("parent_id") {
			description := fmt.Sprintf("move #%s into %s", name(item(e, "id")), name(item(e, "parent_id")))
			if truthy(get(e, "lock_permissions")) {
				description += " with its permissions synced"
			}
			plans = append(plans, &Plan{Description: description, Method: "PATCH", Path: requestPath,
				Body: []any{e}, Destructive: true})
		}
		if e.Has("position") {
			places = append(places, newObject("id", item(e, "id"), "position", item(e, "position")))
		}
	}
	if len(places) > 0 && (len(places) > 1 || len(plans) == 0) {
		plans = append(plans, &Plan{Description: fmt.Sprintf("set the place of %d channels", len(places)),
			Method: "PATCH", Path: requestPath, Body: places, Destructive: true})
	}
	for _, pair := range change.syncs {
		channel, parent := pair[0], pair[1]
		plans = append(plans, &Plan{
			Description: fmt.Sprintf("sync the permissions of %s with category %s", channelLabel(channel),
				str(get(parent, "name"))),
			Method: "PATCH", Path: "/channels/" + itemStr(channel, "id"),
			Body:        newObject("permission_overwrites", getOr(parent, "permission_overwrites", []any{})),
			Destructive: true})
	}
	return plans
}
