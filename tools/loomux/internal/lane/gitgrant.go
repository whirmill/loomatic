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
var gitGrantHelp = "a destructive git form the lane may run, refused in a lane otherwise (repeatable): " +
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
