package forgetask

// The repository's forge policy (.agents/forge.toml; the Python's forge/policy.py).

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/whirmill/loomatic/tools/forge/internal/pyjson"
)

// parseTOML is tomllib.loads: tables as ordered objects (keys in the document's order), arrays as []any, integers as
// int64, floats as float64, date-times as time.Time.
func parseTOML(text string) (object, error) {
	var data map[string]any
	meta, err := toml.Decode(text, &data)
	if err != nil {
		return nil, err
	}
	order := map[string][]string{}
	seen := map[string]bool{}
	for _, key := range meta.Keys() {
		parent := strings.Join(key[:len(key)-1], "\x00")
		path := strings.Join(key, "\x00")
		if !seen[path] {
			seen[path] = true
			order[parent] = append(order[parent], key[len(key)-1])
		}
	}
	return tomlTable(data, "", order), nil
}

func tomlTable(table map[string]any, path string, order map[string][]string) object {
	out := pyjson.NewObject()
	var keys []string
	for _, key := range order[path] {
		if _, ok := table[key]; ok && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	var rest []string
	for key := range table {
		if !slices.Contains(keys, key) {
			rest = append(rest, key)
		}
	}
	slices.Sort(rest)
	for _, key := range append(keys, rest...) {
		child := key
		if path != "" {
			child = path + "\x00" + key
		}
		out.Set(key, tomlValue(table[key], child, order))
	}
	return out
}

func tomlValue(value any, path string, order map[string][]string) any {
	switch v := value.(type) {
	case map[string]any:
		return tomlTable(v, path, order)
	case []map[string]any:
		out := make([]any, len(v))
		for index, entry := range v {
			out[index] = tomlTable(entry, path, order)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for index, entry := range v {
			out[index] = tomlValue(entry, path, order)
		}
		return out
	}
	return value // a date-time stays a time.Time: never a str, as tomllib's date, time and datetime are not
}

func parseConfig(text, where string) (object, error) {
	data, err := parseTOML(text)
	if err != nil {
		return nil, stopf("%s on %s is not valid TOML: %s", configPath, where, err)
	}
	return data, nil
}

// configAt is the config in a commit, or nil when the commit has no such file.
func (a *app) configAt(commit string) (object, error) {
	exists, err := a.run("", false, "git", "cat-file", "-e", commit+":"+configPath)
	if err != nil {
		return nil, err
	}
	if exists.code != 0 {
		return nil, nil
	}
	text, err := a.git("", "show", commit+":"+configPath)
	if err != nil {
		return nil, err
	}
	return parseConfig(text, cut(commit, 12))
}

var symref = regexp.MustCompile(`(?m)^ref: refs/heads/(\S+)\tHEAD$`)

// defaultConfig fetches the remote's default branch: (branch, ref, sha, config or nil).
func (a *app) defaultConfig(remote string) (string, string, string, object, error) {
	head, err := a.run("", false, "git", "ls-remote", "--symref", remote, "HEAD")
	if err != nil {
		return "", "", "", nil, err
	}
	match := symref.FindStringSubmatch(head.stdout)
	if head.code != 0 || match == nil {
		detail := head.stderr
		if detail == "" {
			detail = "no HEAD"
		}
		return "", "", "", nil, stopf("cannot read the default branch of %s, where the repository policy lives (%s); "+
			"the worktree's %s is never used instead", remote, pyStrip(detail), configPath)
	}
	branch := match[1]
	ref := "refs/remotes/" + remote + "/" + branch
	if _, err := a.git("", "fetch", "--quiet", remote, "+refs/heads/"+branch+":"+ref); err != nil {
		return "", "", "", nil, err
	}
	sha, err := a.git("", "rev-parse", ref)
	if err != nil {
		return "", "", "", nil, err
	}
	data, err := a.configAt(sha)
	return branch, ref, sha, data, err
}

// changedKeys are the top-level keys (and a table's keys, as table.key) whose values differ between a and b.
func changedKeys(a, b object) []string {
	var keys []string
	for _, key := range sortedUnion(a, b) {
		x, y := get(a, key), get(b, key)
		xTable, xIs := x.(object)
		yTable, yIs := y.(object)
		if xIs && (yIs || y == nil) || yIs && x == nil {
			if !xIs || !truthy(x) {
				xTable = pyjson.NewObject()
			}
			if !yIs || !truthy(y) {
				yTable = pyjson.NewObject()
			}
			for _, sub := range sortedUnion(xTable, yTable) {
				if !pyEq(get(xTable, sub), get(yTable, sub)) {
					keys = append(keys, key+"."+sub)
				}
			}
		} else if !pyEq(x, y) {
			keys = append(keys, key)
		}
	}
	return keys
}

func sortedUnion(a, b object) []string {
	keys := append(slices.Clone(a.Keys()), b.Keys()...)
	slices.Sort(keys)
	return slices.Compact(keys)
}

var githubSlug = regexp.MustCompile(`github\.com[:/]([^/]+/[^/]+?)(?:\.git)?/?$`)

// makeRepo is the policy of data, or a Stop naming the first malformed key.
func (a *app) makeRepo(data object, slug, top, baseRef, source string) (*Repo, error) {
	remote := configString(getOr(data, "remote", "origin"))
	if slug == "" {
		if value := get(data, "repo"); truthy(value) {
			slug = configString(value)
		}
	}
	if slug == "" {
		url, err := a.git("", "remote", "get-url", remote)
		if err != nil {
			return nil, err
		}
		match := githubSlug.FindStringSubmatch(strings.TrimSuffix(url, "\n"))
		if match == nil {
			return nil, stopf("cannot tell the GitHub repository from remote %s (%s); pass --repo", remote, url)
		}
		slug = match[1]
	}
	if data.Has("mirror") {
		return nil, stopf("%s: [[mirror]] is no longer supported (forge-task pushes no mirror); remove it", configPath)
	}
	status := newOrdered()
	var statusValues []any
	for _, pair := range defaultStatus {
		status.set(pair[0], pair[1])
		statusValues = append(statusValues, pair[1])
	}
	var bad []string
	values := map[string]any{"start": "In progress", "merged": "Done"}
	if table, ok := data.Get("status"); ok {
		mapping, isTable := table.(object)
		if !isTable {
			raise("TypeError", "'%s' object is not a mapping", typeName(table))
		}
		for _, key := range mapping.Keys() {
			value, _ := mapping.Get(key)
			values[key] = value
			text, _ := value.(string)
			status.set(key, text)
		}
	}
	for _, key := range status.keys {
		if text, ok := values[key].(string); !ok || text == "" {
			bad = append(bad, key)
		}
	}
	_ = statusValues
	slices.Sort(bad)
	if len(bad) > 0 {
		return nil, stopf("%s: [status] values must be Project Status names (%s)", configPath, strings.Join(bad, ", "))
	}
	var required []string
	if value, ok := data.Get("required_checks"); ok {
		names, valid := nonEmptyStrings(value, false)
		if !valid {
			return nil, stopf("%s: required_checks must be a non-empty list of check names", configPath)
		}
		required = names
	}
	repo := &Repo{Slug: slug, Remote: remote, Top: top, Status: status, RequiredChecks: required, BaseRef: baseRef,
		Source: source}
	if postMerge := get(data, "post_merge"); postMerge != nil {
		var command, timeout any
		table, isTable := postMerge.(object)
		if isTable {
			command, timeout = get(table, "command"), getOr(table, "timeout", int64(900))
		}
		text, isText := command.(string)
		seconds, isNumber := asNumber(timeout)
		if !(isText && pyStrip(text) != "" && isNumber && seconds > 0 && seconds <= 3600) {
			return nil, stopf("%s: [post_merge] needs a command and a timeout of at most 3600 s", configPath)
		}
		packages, err := parsePackages(table)
		if err != nil {
			return nil, err
		}
		skip, err := parseSkip(table)
		if err != nil {
			return nil, err
		}
		repo.PostMerge, repo.Packages, repo.MachineSkip = &PostMerge{text, seconds}, packages, skip
	}
	mergeMethod, project := get(data, "merge_method"), get(data, "project")
	if mergeMethod != nil {
		text, ok := mergeMethod.(string)
		if !ok || !slices.Contains(methods, text) {
			return nil, stopf("%s: merge_method must be one of %s (got %s)", configPath, strings.Join(methods, ", "),
				repr(mergeMethod))
		}
		repo.MergeMethod = text
	}
	if project != nil {
		text, ok := project.(string)
		if !ok || text == "" {
			return nil, stopf("%s: project must be a Project title (got %s)", configPath, repr(project))
		}
		repo.Project = text
	}
	if mergeAuthor := get(data, "merge_author"); mergeAuthor != nil {
		if text, ok := mergeAuthor.(string); !ok || text != "git" {
			return nil, stopf("%s: merge_author must be \"git\" (got %s)", configPath, repr(mergeAuthor))
		}
		repo.MergeAuthor = "git"
	}
	defaultBranch := strings.TrimPrefix(baseRef, "refs/remotes/"+remote+"/")
	if develop := get(data, "develop"); develop != nil {
		text, ok := develop.(string)
		if !ok || text == "" || text == defaultBranch || strings.HasPrefix(text, "-") ||
			strings.IndexFunc(text, isPySpace) >= 0 {
			return nil, stopf("%s: develop must be a branch name other than the default branch %s "+
				"(no whitespace, no leading -; got %s)", configPath, defaultBranch, repr(develop))
		}
		repo.Develop = text
	}
	// [tests] (independent test authoring) was retired: an old table is ignored, with a warning to remove it.
	if data.Has("tests") {
		repo.Warning = fmt.Sprintf("%s on %s: [tests] is retired and ignored; remove it", configPath, source)
	}
	repo.MergeQueue = truthy(getOr(data, "merge_queue", false))
	jobs, err := parseExpectedJobs(data)
	if err != nil {
		return nil, err
	}
	repo.ExpectedJobs = jobs
	return repo, nil
}

// configString is a policy value the Python passes on as a str (a remote or repository name).
func configString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	raise("TypeError", "expected str, bytes or os.PathLike object, not %s", typeName(value))
	return ""
}

// nonEmptyStrings is value as a non-empty list of non-empty strings (distinct ones with distinct).
func nonEmptyStrings(value any, distinct bool) ([]string, bool) {
	entries, ok := value.([]any)
	if !ok || len(entries) == 0 {
		return nil, false
	}
	out := make([]string, len(entries))
	for index, entry := range entries {
		text, ok := entry.(string)
		if !ok || text == "" {
			return nil, false
		}
		out[index] = text
	}
	if distinct {
		seen := map[string]bool{}
		for _, text := range out {
			if seen[text] {
				return nil, false
			}
			seen[text] = true
		}
	}
	return out, true
}

// loadRepo is the policy on the owning remote's default branch; the worktree's copy is only compared.
func (a *app) loadRepo(slug string) (*Repo, error) {
	top, err := a.git("", "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	remote := "origin"
	var branch, ref, sha string
	var data object
	agreed := false
	for range 2 {
		if branch, ref, sha, data, err = a.defaultConfig(remote); err != nil {
			return nil, err
		}
		named := "origin"
		if data != nil {
			named = configString(getOr(data, "remote", "origin"))
		}
		if named == remote {
			agreed = true
			break
		}
		remote = named
	}
	if !agreed {
		return nil, stopf("%s on the default branches of origin and %s name different owning remotes", configPath,
			remote)
	}
	where := fmt.Sprintf("%s/%s@%s", remote, branch, cut(sha, 12))
	source := where
	if data == nil {
		source = fmt.Sprintf("defaults (no %s on %s)", configPath, where)
		data = pyjson.NewObject()
	}
	repo, err := a.makeRepo(data, slug, top, ref, source)
	if err != nil {
		return nil, err
	}
	var changed []string
	local := pyjson.NewObject()
	path := filepath.Join(top, configPath)
	readable := true
	if info, statErr := os.Stat(path); statErr == nil && info.Mode().IsRegular() {
		text, readErr := os.ReadFile(path)
		if readErr != nil {
			raise("OSError", "%s", pyOSError(readErr))
		}
		if local, err = parseTOML(string(text)); err != nil {
			readable = false
		}
	}
	if readable {
		changed = changedKeys(local, data)
	} else {
		changed = []string{"(unreadable)"}
	}
	if len(changed) > 0 {
		differs := fmt.Sprintf("this worktree's %s differs from %s/%s in %s; using %s/%s", configPath, remote, branch,
			strings.Join(changed, ", "), remote, branch)
		if repo.Warning != "" {
			repo.Warning += "; " + differs
		} else {
			repo.Warning = differs
		}
	}
	return repo, nil
}

// headConfig is the policy of a PR that changes it, read from its verified head (bootstrap only).
func (a *app) headConfig(repo *Repo, pr any, head, slug string) (*Repo, error) {
	have := func() (bool, error) {
		out, err := a.run("", false, "git", "cat-file", "-e", head+"^{commit}")
		return err == nil && out.code == 0, err
	}
	ok, err := have()
	if err != nil {
		return nil, err
	}
	if !ok {
		if _, err := a.run("", false, "git", "fetch", "--quiet", repo.Remote, "refs/heads/"+itemStr(pr, "headRefName")); err != nil {
			return nil, err
		}
		if ok, err = have(); err != nil {
			return nil, err
		}
	}
	if !ok {
		return nil, stopf("cannot read the head %s from %s to take its %s", cut(head, 12), repo.Remote, configPath)
	}
	base, err := a.git("", "merge-base", repo.BaseRef, head)
	if err != nil {
		return nil, err
	}
	diff, err := a.run("", false, "git", "diff", "--quiet", base, head, "--", configPath)
	if err != nil {
		return nil, err
	}
	if diff.code == 0 {
		return nil, stopf("--config-from-head: PR #%s does not change %s, so it is finished with the default "+
			"branch's policy (%s); rerun without the flag", str(item(pr, "number")), configPath, repo.Source)
	}
	if diff.code != 1 {
		return nil, stopf("cannot compare %s between %s and %s", configPath, cut(base, 12), cut(head, 12))
	}
	data, err := a.configAt(head)
	if err != nil {
		return nil, err
	}
	source := fmt.Sprintf("%s@%s (PR head, --config-from-head)", itemStr(pr, "headRefName"), cut(head, 12))
	if data == nil {
		source = fmt.Sprintf("defaults (the PR head %s removes %s; --config-from-head)", cut(head, 12), configPath)
		data = pyjson.NewObject()
	}
	updated, err := a.makeRepo(data, slug, repo.Top, repo.BaseRef, source)
	if err != nil {
		return nil, err
	}
	if updated.Slug != repo.Slug || updated.Remote != repo.Remote {
		return nil, stopf("--config-from-head: the PR head names %s via %s, not %s via %s; finish it with the default "+
			"branch's policy", updated.Slug, updated.Remote, repo.Slug, repo.Remote)
	}
	return updated, nil
}

// announce prints the policy's warning (stderr) and its Config line (stdout).
func (a *app) announce(repo *Repo) {
	if repo.Warning != "" {
		fmt.Fprintf(a.stderr, "forge-task %s: warning: %s\n", a.command, repo.Warning)
	}
	fmt.Fprintf(a.stdout, "Config   %s\n", repo.Source)
}
