package discordbot

// Members, webhooks and invites (the Python's moderation module).

import (
	"fmt"
	"math"
	"regexp"
	"time"
)

// isoformat is datetime.isoformat() of an aware UTC time (microseconds only when not zero).
func isoformat(t time.Time) string {
	t = t.UTC()
	if micro := t.Nanosecond() / 1000; micro != 0 {
		return t.Format("2006-01-02T15:04:05") + fmt.Sprintf(".%06d+00:00", micro)
	}
	return t.Format("2006-01-02T15:04:05") + "+00:00"
}

func (a *App) memberIn(guild object) (object, error) {
	return a.client.member(itemStr(guild, "id"), a.args.Member)
}

func (a *App) cmdTimeout() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	member, err := a.memberIn(g)
	if err != nil {
		return err
	}
	var until any
	what := "end the timeout of"
	if !a.args.Clear {
		seconds, err := parseDuration(a.args.TimeoutDuration)
		if err != nil {
			return err
		}
		if seconds > 28*86400 {
			return usageError("Discord allows a timeout of at most 28 days")
		}
		// timedelta(seconds=...) keeps whole microseconds, rounded half to even.
		stamp := isoformat(a.now().Truncate(time.Microsecond).Add(
			time.Duration(math.RoundToEven(seconds*1e6)) * time.Microsecond))
		until = stamp
		what = fmt.Sprintf("time out for %s (until %s UTC)", a.args.TimeoutDuration, pySlice(stamp, 16))
	}
	user := item(member, "user")
	plan := &Plan{Description: fmt.Sprintf("%s %s in %s", what, userLabel(user), itemStr(g, "name")), Method: "PATCH",
		Path: "/guilds/" + itemStr(g, "id") + "/members/" + itemStr(user, "id"),
		Body: newObject("communication_disabled_until", until), Destructive: true}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

func (a *App) cmdKick() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	member, err := a.memberIn(g)
	if err != nil {
		return err
	}
	user := item(member, "user")
	plan := &Plan{Description: fmt.Sprintf("KICK %s (%s) from %s", userLabel(user), itemStr(user, "id"),
		itemStr(g, "name")), Method: "DELETE", Path: "/guilds/" + itemStr(g, "id") + "/members/" + itemStr(user, "id"),
		Destructive: true}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

func (a *App) cmdBan() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	member, err := a.memberIn(g)
	if err != nil {
		return err
	}
	seconds := int64(0)
	if a.args.DeleteMessages != "" {
		value, err := parseDuration(a.args.DeleteMessages)
		if err != nil {
			return err
		}
		seconds = int64(value)
	}
	if seconds > 604800 {
		return usageError("--delete-messages is at most 7d")
	}
	user := item(member, "user")
	description := fmt.Sprintf("BAN %s (%s) from %s", userLabel(user), itemStr(user, "id"), itemStr(g, "name"))
	if seconds != 0 {
		description += fmt.Sprintf(", deleting their last %s of messages", a.args.DeleteMessages)
	}
	plan := &Plan{Description: description, Method: "PUT",
		Path: "/guilds/" + itemStr(g, "id") + "/bans/" + itemStr(user, "id"),
		Body: newObject("delete_message_seconds", seconds), Destructive: true}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

func (a *App) cmdUnban() error {
	g, err := a.client.scopedGuild(a.args.Guild)
	if err != nil {
		return err
	}
	if !snowflake.MatchString(a.args.User) {
		return usageError("unban takes the user id (a banned user is not a member)")
	}
	plan := &Plan{Description: fmt.Sprintf("unban user %s in %s", a.args.User, itemStr(g, "name")), Method: "DELETE",
		Path: "/guilds/" + itemStr(g, "id") + "/bans/" + a.args.User}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

var reservedWebhookName = regexp.MustCompile(`(?i)clyde|discord`)

func (a *App) cmdWebhookCreate() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	name := strip(a.args.Name)
	if length := len([]rune(name)); length < 1 || length > 80 || reservedWebhookName.MatchString(name) {
		return usageError("a webhook name is 1-80 characters and cannot contain 'clyde' or 'discord'")
	}
	label := channelLabel(channel)
	plan := &Plan{Description: fmt.Sprintf("create webhook %s in %s (its URL is a secret: anyone with it can post there)",
		repr(name), label), Method: "POST", Path: "/channels/" + itemStr(channel, "id") + "/webhooks",
		Body: newObject("name", name)}
	result, err := a.apply(plan)
	if err != nil || result == nil {
		return err
	}
	hook := hideWebhookSecret(result, a.args.ShowURL)
	lines := []string{fmt.Sprintf("created webhook %s %s in %s", itemStr(hook, "id"), repr(get(hook, "name")), label)}
	if hookURL := get(hook, "url"); truthy(hookURL) {
		lines = append(lines, "url: "+str(hookURL))
	} else {
		lines = append(lines, "url hidden; discord-bot webhooks --show-url prints it")
	}
	a.emit(hook, lines...)
	return nil
}

func (a *App) cmdWebhookDelete() error {
	hook, err := a.webhook(a.args.Webhook)
	if err != nil {
		return err
	}
	plan := &Plan{Description: fmt.Sprintf("DELETE webhook %s (%s) of channel %s; anything posting through its URL "+
		"stops working", repr(get(hook, "name")), itemStr(hook, "id"), str(get(hook, "channel_id"))), Method: "DELETE",
		Path: "/webhooks/" + itemStr(hook, "id"), Destructive: true}
	result, err := a.apply(plan)
	return a.done(plan, result, err)
}

func (a *App) cmdInvite() error {
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	maxAge, err := parseDuration(a.args.MaxAge)
	if err != nil {
		return err
	}
	body := newObject("max_age", int64(maxAge), "max_uses", a.args.MaxUses, "temporary", a.args.Temporary,
		"unique", true)
	uses := fmt.Sprint(a.args.MaxUses)
	if a.args.MaxUses == 0 {
		uses = "unlimited"
	}
	plan := &Plan{Description: fmt.Sprintf("create an invite to %s (expires in %s, max uses %s)", channelLabel(channel),
		a.args.MaxAge, uses), Method: "POST", Path: "/channels/" + itemStr(channel, "id") + "/invites", Body: body}
	result, err := a.apply(plan)
	if err != nil || result == nil {
		return err
	}
	a.emit(result, "https://discord.gg/"+itemStr(result, "code"))
	return nil
}
