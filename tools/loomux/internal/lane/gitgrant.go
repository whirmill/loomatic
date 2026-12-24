package lane

// The brief's destructive git grant (#478): `lane brief --git-grant <form>` (repeatable, shared.GitForms) names in the
// brief the forms the lane may run and records them in its start record (shared.GitGrantKey, an empty list when none),
// where the lane guard (bgguard's lane check) reads them. A new brief replaces the grant; a restart or reroute does not
// carry it (the restarted lane is refused until its coordinator briefs it again: the guard fails closed).

import (
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// gitGrantHelp is `--git-grant`'s help.
var gitGrantHelp = "a destructive git form the lane may run, refused in a lane otherwise (repeatable; a root, or the " +
	"coordinator lane that started it, grants): " +
	strings.Join(shared.GitForms, ", ")

// gitGrantField is the brief's line for the grant ("" for none: the line is left out).
func gitGrantField(forms []string) [2]string {
	return [2]string{"Destructive git granted", strings.Join(gitGrantForms(forms), ", ")}
}

// gitGrantForms is forms once each, in GitForms order.
func gitGrantForms(forms []string) []string {
	var out []string
	for _, form := range shared.GitForms {
		for _, given := range forms {
			if given == form {
				out = append(out, form)
				break
			}
		}
	}
	return out
}

// setGitGrant records the grant in the lane's start record.
func setGitGrant(data *jsonvalue.Object, forms []string) {
	items := []any{}
	for _, form := range gitGrantForms(forms) {
		items = append(items, form)
	}
	data.Set(shared.GitGrantKey, items)
}

// GrantAuthority refuses a brief that grants destructive git (forms) unless its caller may grant (#478 review B1): a
// root coordinator, or a coordinator lane for a lane it started (the target's record names it as its parent). A worker
// lane, a lane granting itself and a coordinator lane granting a lane it did not start are refused, before anything is
// written or forwarded. record is the target's start record here or, when pointer, its pointer (nil: none); a brief
// without a grant needs no authority. A child is one this incarnation of the coordinator lane started: IsChild for a
// record here (its parent, its coordinator pane, not started for another machine), the parent and the coordinator pane
// for a pointer; so a coordinator lane restarted under the same name in another pane grants none of its predecessor's.
func GrantAuthority(target string, record *jsonvalue.Object, pointer bool, forms []string) error {
	if len(forms) == 0 {
		return nil
	}
	caller := CallerLane(nil)
	if _, marked := shared.LaneCaller(nil); caller == "" && marked {
		caller = UnnamedLane // any lane marker (LOOMATIC_LANE_GENERATION, a service's, ...): a lane, never a root
	}
	if caller == "" {
		return nil // a root coordinator
	}
	refuse := func(why string) error {
		return Fail("refused inside lane %s: --git-grant %s; only a root coordinator, or a coordinator lane for a lane "+
			"it started, grants destructive git. Ask your coordinator for it in your result file (RESULT: BLOCKED "+
			"<question>) or with %s checkpoint --kind question; nothing was written", caller, why, Tool)
	}
	if caller == target {
		return refuse("a lane cannot grant itself")
	}
	sub, why := CoordinatorLane(caller)
	if sub == nil {
		return refuse("it is no coordinator lane (" + why + ")")
	}
	child := record != nil && IsChild(sub.Name, sub.Pane, record)
	if pointer {
		child = record != nil && parentName(record) == sub.Name && jsonvalue.Eq(record.Value("coordinator"), sub.Pane)
	}
	if !child {
		return refuse(target + " is not a lane it started")
	}
	return nil
}

// parentName is the coordinator lane a start record or pointer names as its parent: its "parent" (a name, or an
// object with one); "" for none.
func parentName(record *jsonvalue.Object) string {
	if record == nil {
		return ""
	}
	switch parent := record.Value("parent").(type) {
	case string:
		return parent
	case *jsonvalue.Object:
		name, _ := parent.Value("name").(string)
		return name
	}
	return ""
}
