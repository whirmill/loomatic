package forgetask

// finish's opt-in package-command notice ([post_merge.packages]; the Python's forge/packages.py): when the merged
// diff touches a listed path, finish prints, after the post-merge loop, the explicit install command for each machine
// the loop synced. A machine the loop skipped gets none, with the reason.

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const packagesShown = 5 // changed package paths named in the notice's first line

// Synced is one machine after the post-merge loop: the checkouts it synced, or why the loop skipped it.
type Synced struct {
	Name      string   // "here" or the Machine line's name
	Checkouts []string // where the post-merge command ran; empty when skipped
	Skipped   string   // the loop's reason, when it skipped the machine
}

// parsePackages is the [post_merge.packages] table of a policy; nil when absent.
func parsePackages(postMerge object) (*PackageNotice, error) {
	table, ok := postMerge.Get("packages")
	if !ok {
		return nil, nil
	}
	where := configPath + ": [post_merge.packages]"
	if !hasExactly(table, "paths", "command") {
		return nil, stopf("%s needs exactly paths and command (got %s)", where, tableKeys(table))
	}
	paths, valid := nonEmptyStrings(get(table, "paths"), true)
	if !valid {
		return nil, stopf("%s: paths must be a non-empty list of distinct patterns", where)
	}
	if err := validPatterns(paths, where); err != nil {
		return nil, err
	}
	command, isText := get(table, "command").(string)
	if !isText || pyStrip(command) == "" {
		return nil, stopf("%s: command must be the install command to print", where)
	}
	return &PackageNotice{paths, command}, nil
}

// changedPackages is (listed paths the merge changed, ""), from the merge commit's first parent to it, without
// rename detection; (nil, why) when that diff cannot be read.
func (a *app) changedPackages(notice *PackageNotice, path, merged string) ([]string, string) {
	diff, err := a.run(path, false, "git", "diff", "--name-only", "--no-renames", "-z", merged+"^1", merged)
	if err != nil { // git missing: a notice never fails a finish
		return nil, cut(squash(err.Error()), 200)
	}
	if !utf8.ValidString(diff.stdout) {
		return nil, "'utf-8' codec can't decode the merged diff's paths"
	}
	if diff.code != 0 {
		why := cut(squash(diff.stderr), 200)
		if why == "" {
			why = fmt.Sprintf("git diff exit %d", diff.code)
		}
		return nil, why
	}
	rules := matcher(notice.Paths)
	var changed []string
	for _, changedPath := range nonEmpty(strings.Split(diff.stdout, "\x00")) {
		if matches(rules, changedPath) {
			changed = append(changed, changedPath)
		}
	}
	return changed, ""
}

// packageNotice is the `Packages` lines after the post-merge loop; none without the table or a listed path in the
// merge.
func (a *app) packageNotice(notice *PackageNotice, path, merged string, machines []Synced) []string {
	if notice == nil {
		return nil
	}
	changed, unreadable := a.changedPackages(notice, path, merged)
	var head string
	switch {
	case unreadable != "":
		// Never silent: a diff that cannot be read may hide a package-list change.
		head = fmt.Sprintf("Packages the merged diff %s^1..%s cannot be read (%s); a listed package path may have "+
			"changed", cut(merged, 12), cut(merged, 12), unreadable)
	case len(changed) > 0:
		shown := strings.Join(changed[:min(packagesShown, len(changed))], ", ")
		if len(changed) > packagesShown {
			shown += fmt.Sprintf(" and %d more", len(changed)-packagesShown)
		}
		head = fmt.Sprintf("Packages the merge changes %s ([post_merge.packages] in %s)", shown, configPath)
	default:
		return nil
	}
	lines := []string{fmt.Sprintf("%s: the post-merge sync does not install packages; on each synced machine, in its "+
		"checkout, run `%s`", head, notice.Command)}
	for _, machine := range machines {
		if len(machine.Checkouts) > 0 {
			lines = append(lines, fmt.Sprintf("Packages %s: `%s` in %s", machine.Name, notice.Command,
				strings.Join(machine.Checkouts, " or ")))
		} else {
			lines = append(lines, fmt.Sprintf("Packages %s: none (skipped: %s)", machine.Name, machine.Skipped))
		}
	}
	return lines
}
