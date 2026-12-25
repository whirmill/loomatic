package forgetask

// The fakes forge-task's tests run it against, each one this test binary started under the fake's name (a symlink in
// the fixture's bin directory, FORGE_TASK_FAKES=1): gh (a GitHub of one repository o/r, its state a JSON file), wt,
// ssh (runs the command here, with the target's home and PATH), loomux (`loomux hosts --json` composed from the
// fixture's Herdr rows and Rex hosts, as loomux composes it), loomux-job (each backend's answer from a spec) and
// git-ff-default (a
// fast-forward of each checkout, printing git-ff-default's lines). The Python suite ran the repository's Python mux,
// mux-job and git-ff-default; these fakes keep forge's tests within forge's own boundary (mux's suites cover mux).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

const (
	fakesVariable = "FORGE_TASK_FAKES"
	runMain       = "FORGE_TASK_TEST_RUN_MAIN"
)

var fakeNames = []string{"gh", "wt", "ssh", "loomux", "mux", "mux-job", "loomux-job", "git-ff-default"}

func TestMain(m *testing.M) {
	if os.Getenv(fakesVariable) == "1" {
		name := filepath.Base(os.Args[0])
		if slices.Contains(fakeNames, name) {
			os.Exit(runFake(name, os.Args[1:]))
		}
		if name == "forge-task" {
			os.Exit(Main(os.Args[1:], Deps{}))
		}
	}
	if os.Getenv(runMain) == "1" {
		os.Exit(Main(os.Args[1:], Deps{}))
	}
	// The watchdog's launcher re-executes this binary as the watchdog or its anchor, whatever name started it: never
	// the test suite again.
	if len(os.Args) > 1 && os.Args[1] == watchdogCommand {
		os.Exit(Main(os.Args[1:], Deps{}))
	}
	os.Exit(gokit.Main(m))
}

func runFake(name string, args []string) int {
	switch name {
	case "gh":
		return fakeGH(args)
	case "wt":
		return fakeWT(args)
	case "ssh":
		return fakeSSH(args)
	case "loomux", "mux": // mux, #310's former name, only to show it is never run
		return fakeMux(name, args)
	case "mux-job", "loomux-job":
		return fakeMuxJob()
	}
	return fakeFFDefault(args)
}

func logCall(call []string) {
	data, _ := json.Marshal(call)
	file, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		file.Write(append(data, '\n'))
		file.Close()
	}
}

func out(value any) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	os.Stdout.Write(buffer.Bytes())
}

func fail(code int, format string, args ...any) int {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	return code
}

type jsonMap = map[string]any

func readJSON(path string, into any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(into)
}

func writeJSON(path string, value any) {
	data, _ := json.Marshal(value)
	_ = os.WriteFile(path, data, 0o600)
}

func gitOut(args ...string) (string, error) {
	output, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(output)), err
}

const ghHint = `hint: if you need to wait for the checks of this pull request to finish before continuing, use this instead of polling:
    gh event listen --resource o/r#9 --event checks
  - It prints the first event as a JSON line on stdout and exits; run it again to wait for the next one.
  - Add ` + "`--timeout`" + ` to stop waiting after a while, for example ` + "`--timeout 30m`" + `; it then exits with status 8.
  - It misses changes made before it starts, so read the checks once it is running.
  - See ` + "`gh event listen --help`" + ` for other event types.
  - Event subscriptions are in preview and may not be enabled for your account.
`

// fakeGH is the Python suite's FAKE_GH.
func fakeGH(args []string) int {
	logCall(args)
	path := os.Getenv("FAKE_STATE")
	var state jsonMap
	if err := readJSON(path, &state); err != nil {
		return fail(1, "fake gh: %v", err)
	}
	opt := func(name string) (string, bool) {
		if index := slices.Index(args, name); index >= 0 && index+1 < len(args) {
			return args[index+1], true
		}
		return "", false
	}
	save := func() { writeJSON(path, state) }
	const base = "https://github.com/o/r"
	issues, _ := state["issues"].(jsonMap)
	prs, _ := state["prs"].(jsonMap)
	statuses, _ := state["status"].(jsonMap)
	next := func() int {
		number, _ := strconv.Atoi(fmt.Sprint(state["next"]))
		state["next"] = number + 1
		return number
	}
	command := strings.Join(args[:min(2, len(args))], " ")
	switch {
	case command == "repo view":
		out(state["repo"])
	case command == "api graphql":
		query, _ := opt("-f")
		query = strings.TrimPrefix(query, "query=")
		vars := map[string]string{}
		for index := slices.Index(args, "-f") + 3; index < len(args); index += 2 {
			key, value, _ := strings.Cut(args[index], "=")
			vars[key] = value
		}
		switch {
		case strings.Contains(query, "mergeQueueEntry"):
			var entry any
			if state["queued"] == true {
				entry = jsonMap{"state": "QUEUED", "position": 1}
			}
			out(jsonMap{"data": jsonMap{"repository": jsonMap{"pullRequest": jsonMap{"mergeQueueEntry": entry}}}})
		case strings.Contains(query, "addProjectV2ItemById"):
			id := "ITEM_" + vars["content"]
			if _, ok := statuses[id]; !ok {
				statuses[id] = nil
			}
			save()
			out(jsonMap{"data": jsonMap{"addProjectV2ItemById": jsonMap{"item": jsonMap{"id": id}}}})
		case strings.Contains(query, "pageInfo"):
			// The Project's items, two per page (the cursor is the next index): each issue item ITEM_I_N of the
			// state's status map, then the state's extra_items as they are (a PR, another repository's issue).
			// items_fail: GraphQL fails; items_null_cursor: more items with a null endCursor; items_endless: always
			// one more page.
			if state["items_fail"] == true {
				return fail(1, "gh: Something went wrong while executing your query (HTTP 502)")
			}
			if state["items_null_cursor"] == true {
				out(jsonMap{"data": jsonMap{"node": jsonMap{"items": jsonMap{"nodes": []any{},
					"pageInfo": jsonMap{"hasNextPage": true, "endCursor": nil}}}}})
				return 0
			}
			if state["items_endless"] == true {
				page, _ := strconv.Atoi(vars["cursor"])
				out(jsonMap{"data": jsonMap{"node": jsonMap{"items": jsonMap{"nodes": []any{},
					"pageInfo": jsonMap{"hasNextPage": true, "endCursor": strconv.Itoa(page + 1)}}}}})
				return 0
			}
			names := map[string]any{}
			for _, option := range project()["field"].(jsonMap)["options"].([]any) {
				names[option.(jsonMap)["id"].(string)] = option.(jsonMap)["name"]
			}
			onBoard := jsonMap{}
			for key := range statuses {
				onBoard[strings.TrimPrefix(key, "ITEM_I_")] = true
			}
			nodes := []any{}
			for _, number := range sortedKeys(onBoard) {
				issue, _ := issues[number].(jsonMap)
				state := "CLOSED"
				if issue != nil {
					state = issue["state"].(string)
				}
				var field any
				if value := statuses["ITEM_I_"+number]; value != nil {
					field = jsonMap{"name": names[value.(string)]}
				}
				n, _ := strconv.Atoi(number)
				nodes = append(nodes, jsonMap{"content": jsonMap{"number": n, "state": state,
					"repository": jsonMap{"nameWithOwner": "o/r"}}, "fieldValueByName": field})
			}
			if extra, ok := state["extra_items"].([]any); ok {
				nodes = append(nodes, extra...)
			}
			start, _ := strconv.Atoi(vars["cursor"])
			end := min(start+2, len(nodes))
			out(jsonMap{"data": jsonMap{"node": jsonMap{"items": jsonMap{"nodes": nodes[start:end],
				"pageInfo": jsonMap{"hasNextPage": end < len(nodes), "endCursor": strconv.Itoa(end)}}}}})
		case strings.Contains(query, "projectItems"):
			names := map[string]any{}
			for _, project := range state["projects"].([]any) {
				for _, option := range project.(jsonMap)["field"].(jsonMap)["options"].([]any) {
					names[option.(jsonMap)["id"].(string)] = option.(jsonMap)["name"]
				}
			}
			id := "ITEM_I_" + vars["number"]
			nodes := []any{}
			if value, ok := statuses[id]; ok {
				var field any
				if value != nil {
					field = jsonMap{"name": names[value.(string)]}
				}
				nodes = append(nodes, jsonMap{"id": id, "project": jsonMap{"id": "PVT_1"}, "fieldValueByName": field})
			}
			out(jsonMap{"data": jsonMap{"repository": jsonMap{"issue": jsonMap{"projectItems": jsonMap{"nodes": nodes}}}}})
		case strings.Contains(query, "updateProjectV2ItemFieldValue"):
			statuses[vars["item"]] = vars["option"]
			save()
			out(jsonMap{"data": jsonMap{"updateProjectV2ItemFieldValue": jsonMap{"projectV2Item": jsonMap{"id": vars["item"]}}}})
		default:
			out(jsonMap{"data": jsonMap{"repository": jsonMap{"projectsV2": jsonMap{"nodes": state["projects"]}}}})
		}
	case command == "issue view":
		issue, ok := issues[args[2]]
		if !ok {
			return fail(1, "fake gh: KeyError %s", args[2])
		}
		out(issue)
	case command == "issue list":
		found := []any{}
		for _, number := range sortedKeys(issues) {
			issue := issues[number].(jsonMap)
			if issue["state"] == "OPEN" {
				found = append(found, jsonMap{"number": issue["number"], "title": issue["title"]})
			}
		}
		// GitHub's search reads a title as query syntax: a scope, quotes or a qualifier in it find nothing.
		if query, _ := opt("--search"); regexp.MustCompile(`[()"]|(^|\s)-\w|\b(label|is):`).MatchString(query) {
			found = []any{}
		}
		limit := 30
		if text, ok := opt("--limit"); ok {
			limit, _ = strconv.Atoi(text)
		}
		out(found[:min(limit, len(found))])
	case command == "api --paginate" && strings.Contains(args[2], "/actions/runs"):
		if state["runs_error"] == true {
			return fail(1, "HTTP 502: Bad Gateway")
		}
		runs, _ := state["runs"].([]any)
		key, list := "workflow_runs", []any{}
		if match := regexp.MustCompile(`/actions/runs/(\d+)/jobs`).FindStringSubmatch(args[2]); match != nil {
			key = "jobs"
			for _, run := range runs {
				if fmt.Sprint(run.(jsonMap)["id"]) == match[1] {
					list = run.(jsonMap)["jobs"].([]any)
				}
			}
		} else {
			for _, run := range runs {
				row := jsonMap{}
				for k, v := range run.(jsonMap) {
					if k != "jobs" {
						row[k] = v
					}
				}
				list = append(list, row)
			}
		}
		total := any(len(list))
		if value, ok := state["runs_total"]; ok && key == "workflow_runs" && value != nil {
			total = value
		}
		for start := 0; start < max(len(list), 1); start += 2 {
			out(jsonMap{"total_count": total, key: list[start:min(start+2, len(list))]})
		}
	case command == "api --paginate":
		var titles []string
		if milestones, ok := state["milestones"].([]any); ok {
			for _, title := range milestones {
				titles = append(titles, title.(string))
			}
		}
		fmt.Println(strings.Join(titles, "\n"))
	case command == "issue create":
		number := next()
		title, _ := opt("--title")
		bodyFile, _ := opt("--body-file")
		body, _ := os.ReadFile(bodyFile)
		var milestone any
		if value, ok := opt("--milestone"); ok {
			milestone = jsonMap{"title": value}
		}
		issues[strconv.Itoa(number)] = jsonMap{"id": fmt.Sprintf("I_%d", number), "number": number, "title": title,
			"url": fmt.Sprintf("%s/issues/%d", base, number), "state": "OPEN", "body": string(body), "milestone": milestone}
		save()
		fmt.Printf("%s/issues/%d\n", base, number)
	case command == "issue edit":
		milestone, _ := opt("--milestone")
		issues[args[2]].(jsonMap)["milestone"] = jsonMap{"title": milestone}
		save()
	case command == "issue comment":
		body, _ := opt("--body")
		state["comments"] = append(state["comments"].([]any), []any{args[2], body})
		save()
	case command == "issue close":
		issues[args[2]].(jsonMap)["state"] = "CLOSED"
		save()
	case command == "pr list":
		head, _ := opt("--head")
		baseRef, hasBase := opt("--base")
		found := []any{}
		for _, number := range sortedKeys(prs) {
			pr := prs[number].(jsonMap)
			if pr["headRefName"] == head && pr["state"] == "OPEN" && (!hasBase || pr["baseRefName"] == baseRef) {
				found = append(found, pr)
			}
		}
		out(found)
	case command == "pr create":
		number := next()
		bodyFile, _ := opt("--body-file")
		data, _ := os.ReadFile(bodyFile)
		body := string(data)
		head, _ := opt("--head")
		baseRef, _ := opt("--base")
		title, _ := opt("--title")
		sha, _ := gitOut("--git-dir", state["bare"].(string), "rev-parse", "refs/heads/"+head)
		closing := []any{}
		for _, match := range regexp.MustCompile(`Closes #(\d+)`).FindAllStringSubmatch(body, -1) {
			issue, _ := strconv.Atoi(match[1])
			closing = append(closing, jsonMap{"id": "I_" + match[1], "number": issue,
				"repository": jsonMap{"name": "r", "owner": jsonMap{"login": "o"}}})
		}
		prs[strconv.Itoa(number)] = jsonMap{"number": number, "url": fmt.Sprintf("%s/pull/%d", base, number),
			"state": "OPEN", "isDraft": slices.Contains(args, "--draft"), "headRefOid": sha, "headRefName": head,
			"baseRefName": baseRef, "body": body, "title": title, "mergeCommit": nil, "closingIssuesReferences": closing,
			"reviewDecision": "", "mergeable": "MERGEABLE"}
		save()
		fmt.Printf("%s/pull/%d\n", base, number)
	case command == "pr view":
		out(prs[args[2]])
	case command == "pr ready":
		prs[args[2]].(jsonMap)["isDraft"] = false
		save()
	case command == "pr checks":
		checks := state["checks"]
		if checks == "garbage" {
			fmt.Println("not json")
			return fail(1, "%sboom", ghHint)
		}
		if checks == nil {
			return fail(1, "no checks reported on the 'x' branch")
		}
		out(checks)
		code := 0
		for _, check := range checks.([]any) {
			switch bucket := check.(jsonMap)["bucket"]; {
			case bucket == "pending":
				code = 8
			case bucket != "pass" && code == 0:
				code = 1
			}
		}
		return code
	case command == "pr merge":
		pr := prs[args[2]].(jsonMap)
		if head, _ := opt("--match-head-commit"); head != pr["headRefOid"] {
			return fail(1, "head moved")
		}
		if state["merge_result"] == "QUEUED" {
			state["queued"] = true
		}
		if state["merge_result"] == "MERGED" {
			bare := state["bare"].(string)
			tree, _ := gitOut("--git-dir", bare, "rev-parse", pr["headRefOid"].(string)+"^{tree}")
			baseRef := "refs/heads/" + pr["baseRefName"].(string)
			commit, err := gitOut("--git-dir", bare, "commit-tree", tree, "-p", baseRef, "-p", pr["headRefOid"].(string),
				"-m", "Merge")
			if err != nil {
				return fail(1, "fake gh: commit-tree: %v", err)
			}
			if _, err := gitOut("--git-dir", bare, "update-ref", baseRef, commit); err != nil {
				return fail(1, "fake gh: update-ref: %v", err)
			}
			pr["state"], pr["mergeCommit"] = "MERGED", jsonMap{"oid": commit}
			// GitHub closes the linked issues only on a merge into the default branch.
			if state["autoclose"] == true && pr["baseRefName"] == state["repo"].(jsonMap)["defaultBranchRef"].(jsonMap)["name"] {
				for _, issue := range pr["closingIssuesReferences"].([]any) {
					issues[fmt.Sprint(issue.(jsonMap)["number"])].(jsonMap)["state"] = "CLOSED"
				}
			}
		}
		save()
	default:
		return fail(2, "fake gh: unsupported %s", strings.Join(args, " "))
	}
	return 0
}

func sortedKeys(values jsonMap) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int {
		x, _ := strconv.Atoi(a)
		y, _ := strconv.Atoi(b)
		return x - y
	})
	return keys
}

// fakeWT is the Python suite's FAKE_WT: `wt -C <cwd> remove [--foreground] [--no-delete-branch] <branch>`.
func fakeWT(args []string) int {
	logCall(append([]string{"wt"}, args...))
	cwd, rest := args[1], args[2:]
	branch := rest[len(rest)-1]
	listing := exec.Command("git", "worktree", "list", "--porcelain")
	listing.Dir = cwd
	output, _ := listing.Output()
	path := ""
	for _, block := range strings.Split(string(output), "\n\n") {
		if strings.Contains(block, "branch refs/heads/"+branch) {
			path = strings.TrimPrefix(strings.SplitN(block, "\n", 2)[0], "worktree ")
		}
	}
	remove := exec.Command("git", "worktree", "remove", path)
	remove.Dir, remove.Stderr = cwd, os.Stderr
	if err := remove.Run(); err != nil {
		return 1
	}
	if !slices.Contains(rest, "--no-delete-branch") {
		del := exec.Command("git", "branch", "-d", branch)
		del.Dir = cwd
		_ = del.Run()
	}
	return 0
}

// fakeSSH is the Python suite's FAKE_SSH: ssh <options> <target> <command> runs the command here with the target's
// HOME, PATH and env; an unknown target is unreachable; the target's "absent" paths are rewritten (another disk).
func fakeSSH(args []string) int {
	logCall(append([]string{"ssh"}, args...))
	target, command := args[len(args)-2], args[len(args)-1]
	var hosts map[string]struct {
		Home   string            `json:"home"`
		Path   string            `json:"path"`
		Env    map[string]string `json:"env"`
		Absent []string          `json:"absent"`
	}
	_ = readJSON(os.Getenv("FAKE_SSH_HOSTS"), &hosts)
	host, ok := hosts[target]
	if !ok {
		return fail(255, "ssh: connect to host %s port 22: Connection refused", target)
	}
	var env []string
	for _, entry := range os.Environ() {
		if key, _, _ := strings.Cut(entry, "="); key != "HOME" && key != "PATH" && key != "SOURCES_ROOT" {
			env = append(env, entry)
		}
	}
	env = append(env, "HOME="+host.Home, "PATH="+host.Path)
	for key, value := range host.Env {
		env = append(env, key+"="+value)
	}
	for _, absent := range host.Absent {
		command = strings.ReplaceAll(command, absent, "/nonexistent-on-"+target[strings.LastIndex(target, "@")+1:])
	}
	argv := shellSplit(command)
	var shell *exec.Cmd
	switch {
	case len(argv) == 3 && argv[0] == "sh" && argv[1] == "-c": // a plain POSIX shell (a machine's record)
		shell = exec.Command("sh", "-c", argv[2])
	case len(argv) == 3 && argv[0] == "zsh" && argv[1] == "-lc":
		// Keep the fixture PATH: macOS /etc/zprofile runs path_helper even with a temporary HOME.
		shell = exec.Command("zsh", "-flc", argv[2])
	default:
		return fail(98, "fake ssh: expected a zsh login command")
	}
	shell.Env, shell.Stdout, shell.Stderr = env, os.Stdout, os.Stderr
	if err := shell.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return exitCode(exit.ProcessState)
		}
		return fail(1, "fake ssh: %v", err)
	}
	return 0
}

// shellSplit is shlex.split for the words forge-task builds (single and double quotes, backslashes).
func shellSplit(text string) []string {
	var words []string
	var word strings.Builder
	inWord := false
	for index := 0; index < len(text); index++ {
		char := text[index]
		switch {
		case char == '\'':
			end := strings.IndexByte(text[index+1:], '\'')
			word.WriteString(text[index+1 : index+1+end])
			index += end + 1
			inWord = true
		case char == '"':
			index++
			for ; index < len(text) && text[index] != '"'; index++ {
				if text[index] == '\\' && index+1 < len(text) && strings.ContainsRune("\\\"$`\n", rune(text[index+1])) {
					index++
				}
				word.WriteByte(text[index])
			}
			inWord = true
		case char == '\\' && index+1 < len(text):
			index++
			word.WriteByte(text[index])
			inWord = true
		case char == ' ' || char == '\t' || char == '\n':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteByte(char)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	return words
}

// fakeMux is `loomux hosts --json --timeout=S`: the registry document loomux composes from `herdr machine list --json`
// (FAKE_MACHINES) and `rex hosts --json` (FAKE_REX_HOSTS), both listed (none when the file is absent), the backend
// LOOMUX_BACKEND (null unless rex or herdr), Rex hosts first and never merged (mux_rex.rex_hosts_of,
// mux_herdr.herdr_hosts_of).
func fakeMux(name string, args []string) int {
	logCall(append([]string{name}, args...))
	if len(args) < 2 || args[0] != "hosts" || args[1] != "--json" {
		return fail(2, "fake %s: unsupported %s", name, strings.Join(args, " "))
	}
	hosts := []any{}
	var rex []jsonMap
	_ = readJSON(os.Getenv("FAKE_REX_HOSTS"), &rex)
	for _, row := range rex {
		if row["this_machine"] == true || row["label"] == nil {
			continue
		}
		var endpoints []string
		if list, ok := row["endpoints"].([]any); ok {
			for _, endpoint := range list {
				if text, ok := endpoint.(string); ok {
					endpoints = append(endpoints, text)
				}
			}
		}
		var target, unusable any
		for _, endpoint := range endpoints {
			if found := rexSSHTarget(endpoint); found != "" {
				target = found
				break
			}
		}
		if target == nil {
			shown := strings.Join(endpoints, ", ")
			if shown == "" {
				shown = "none"
			}
			unusable = "no ssh:// endpoint to drive it over SSH (endpoints: " + shown + ")"
		}
		enabled := row["disabled"] != true
		if value, ok := row["enabled"].(bool); ok {
			enabled = value
		}
		hosts = append(hosts, jsonMap{"backend": "rex", "name": row["label"], "id": row["id"], "enabled": enabled,
			"ssh_target": target, "unusable": unusable})
	}
	var herdr []jsonMap
	_ = readJSON(os.Getenv("FAKE_MACHINES"), &herdr)
	for _, row := range herdr {
		target, _ := row["target"].(string)
		if target == "" {
			continue
		}
		name := row["label"]
		if name == nil || name == "" {
			name = row["id"]
		}
		enabled := true
		if value, ok := row["enabled"].(bool); ok {
			enabled = value
		}
		hosts = append(hosts, jsonMap{"backend": "herdr", "name": name, "id": row["id"], "enabled": enabled,
			"ssh_target": target, "unusable": nil})
	}
	var backend any
	if value := os.Getenv("LOOMUX_BACKEND"); value == "rex" || value == "herdr" {
		backend = value
	}
	out(jsonMap{"schema": 1, "backend": backend, "listings": jsonMap{
		"rex":   jsonMap{"command": "rex hosts", "status": "listed", "error": nil},
		"herdr": jsonMap{"command": "herdr machine list", "status": "listed", "error": nil}}, "hosts": hosts})
	return 0
}

// rexSSHTarget is the SSH target of an ssh:// endpoint (user@host, or the URL when it names a port); "" for another
// endpoint or an option-like host.
func rexSSHTarget(endpoint string) string {
	rest, ok := strings.CutPrefix(endpoint, "ssh://")
	if !ok || rest == "" {
		return ""
	}
	host := rest[strings.LastIndex(rest, "@")+1:]
	if strings.HasPrefix(host, "-") || strings.HasPrefix(rest, "-") {
		return ""
	}
	if strings.Contains(host, ":") {
		return endpoint
	}
	return rest
}

// fakeMuxJob is `loomux-job status --json`: each backend's answer from FAKE_MUX_JOB_SPEC ({backend: {code, stdout,
// stderr}}); without a spec, no backend's tool is installed (exit 127).
func fakeMuxJob() int {
	var spec map[string]struct {
		Code   int    `json:"code"`
		Stdout string `json:"stdout"`
		Stderr string `json:"stderr"`
	}
	if err := readJSON(os.Getenv("FAKE_MUX_JOB_SPEC"), &spec); err != nil {
		return 127
	}
	answer, ok := spec[os.Getenv("LOOMUX_BACKEND")]
	if !ok {
		return 127
	}
	os.Stdout.WriteString(answer.Stdout)
	os.Stderr.WriteString(answer.Stderr)
	return answer.Code
}

// fakeFFDefault is git-ff-default PATH...: each checkout on its default branch fast-forwarded to origin's, with
// git-ff-default's lines ("~/Sources/o/r: main fast-forwarded 2 commits (origin/main)").
func fakeFFDefault(args []string) int {
	home := os.Getenv("HOME")
	for _, path := range args {
		show := path
		if home != "" && home != "/" && (path == home || strings.HasPrefix(path, home+"/")) {
			show = "~" + path[len(home):]
		}
		git := func(args ...string) (string, error) { return gitOut(append([]string{"-C", path}, args...)...) }
		if _, err := git("fetch", "-q", "origin"); err != nil {
			fmt.Printf("%s: skipped (fetch failed)\n", show)
			continue
		}
		head, _ := git("symbolic-ref", "--short", "refs/remotes/origin/HEAD")
		branch := strings.TrimPrefix(head, "origin/")
		current, _ := git("rev-parse", "--abbrev-ref", "HEAD")
		if current != branch {
			fmt.Printf("%s: skipped (on branch %s, default %s)\n", show, current, branch)
			continue
		}
		behind, _ := git("rev-list", "--count", "HEAD.."+head)
		if behind == "0" {
			fmt.Printf("%s: %s up to date (%s)\n", show, branch, head)
			continue
		}
		if _, err := git("merge", "-q", "--ff-only", head); err != nil {
			fmt.Printf("%s: skipped (not a fast-forward)\n", show)
			continue
		}
		plural := "s"
		if behind == "1" {
			plural = ""
		}
		fmt.Printf("%s: %s fast-forwarded %s commit%s (%s)\n", show, branch, behind, plural, head)
	}
	return 0
}

// fixture is the Python suite's ForgeTaskTests: a bare origin, its main clone with the policy, a feat/x worktree one
// pushed commit ahead, the fakes and a fake GitHub state with issue 7 and draft PR 9.
type fixture struct {
	t                  *testing.T
	base, bin          string
	origin, main, feat string
	log, statePath     string
	env                []string
	initial, head      string
}

// commitDate pins every commit's date, so a fixture's SHAs are the same each time it is built (the differential
// builds two).
const commitDate = "2026-12-18T12:00:00+00:00"

const config = "repo = \"o/r\"\nmerge_method = \"merge\"\n"

func newFixture(t *testing.T) *fixture {
	t.Helper()
	base := neutralDir(t)
	f := &fixture{t: t, base: base, bin: filepath.Join(base, "bin"), origin: filepath.Join(base, "origin.git"),
		main: filepath.Join(base, "main"), feat: filepath.Join(base, "feat"), log: filepath.Join(base, "calls.log"),
		statePath: filepath.Join(base, "state.json")}
	must(t, os.MkdirAll(f.bin, 0o755))
	self, err := os.Executable()
	must(t, err)
	for _, name := range []string{"gh", "wt", "ssh", "loomux", "loomux-job"} {
		must(t, os.Symlink(self, filepath.Join(f.bin, name)))
	}
	front := []string{f.bin}
	must(t, os.MkdirAll(filepath.Join(base, "tmp"), 0o755))
	f.env = []string{"PATH=" + gokit.SystemPath(front...), "HOME=" + base, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_AUTHOR_DATE=" + commitDate, "GIT_COMMITTER_DATE=" + commitDate,
		"FAKE_LOG=" + f.log, "FAKE_STATE=" + f.statePath, "FORGE_TASK_POLL_SECONDS=0",
		"FAKE_MACHINES=" + filepath.Join(base, "machines.json"), "FAKE_REX_HOSTS=" + filepath.Join(base, "rex-hosts.json"),
		"FAKE_SSH_HOSTS=" + filepath.Join(base, "ssh-hosts.json"),
		"FAKE_MUX_JOB_SPEC=" + filepath.Join(base, "mux-job.json"), fakesVariable + "=1", "TMPDIR=" + filepath.Join(base, "tmp"),
		// This machine's backend orders the saved machines: these Herdr fixtures pin it.
		"LOOMUX_BACKEND=herdr"}
	f.git(base, "init", "-q", "--bare", "-b", "main", f.origin)
	f.git(base, "clone", "-q", f.origin, f.main)
	f.write(filepath.Join(f.main, ".agents/forge.toml"), config)
	f.git(f.main, "add", ".")
	f.git(f.main, "commit", "-qm", "init")
	f.git(f.main, "push", "-q", "origin", "main")
	f.initial = f.git(f.main, "rev-parse", "HEAD")
	f.git(f.main, "worktree", "add", "-q", "-b", "feat/x", f.feat)
	f.write(filepath.Join(f.feat, "change.txt"), "change\n")
	f.git(f.feat, "add", "change.txt")
	f.git(f.feat, "commit", "-qm", "change")
	f.git(f.feat, "push", "-q", "origin", "feat/x")
	f.head = f.git(f.feat, "rev-parse", "HEAD")
	f.save(jsonMap{
		"repo": jsonMap{"defaultBranchRef": jsonMap{"name": "main"}, "deleteBranchOnMerge": false,
			"mergeCommitAllowed": true, "squashMergeAllowed": true, "rebaseMergeAllowed": true},
		"projects": []any{project()}, "status": jsonMap{}, "comments": []any{}, "next": 20, "bare": f.origin,
		"autoclose": true, "merge_result": "MERGED",
		"checks": []any{jsonMap{"name": "gate", "state": "SUCCESS", "bucket": "pass"}},
		"issues": jsonMap{"7": jsonMap{"id": "I_7", "number": 7, "title": "Task", "url": "https://github.com/o/r/issues/7",
			"state": "OPEN", "body": "## Acceptance\n\n- [x] done\n"}},
		"prs": jsonMap{"9": jsonMap{"number": 9, "url": "https://github.com/o/r/pull/9", "state": "OPEN", "isDraft": true,
			"headRefOid": f.head, "headRefName": "feat/x", "baseRefName": "main", "mergeCommit": nil,
			"closingIssuesReferences": []any{jsonMap{"id": "I_7", "number": 7,
				"repository": jsonMap{"name": "r", "owner": jsonMap{"login": "o"}}}},
			"reviewDecision": "", "mergeable": "MERGEABLE"}},
	})
	return f
}

// neutralDir is a new temporary directory whose path does not name the test (t.TempDir's does, and the output these
// tests read holds the fixture's paths), removed when the test ends.
func neutralDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "forge-")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	dir, err = filepath.EvalSymlinks(dir)
	must(t, err)
	return dir
}

func project() jsonMap {
	options := []any{}
	for _, pair := range [][2]string{{"opt_back", "Backlog"}, {"opt_prog", "In progress"}, {"opt_rev", "Review"},
		{"opt_rel", "Ready to release"}, {"opt_done", "Done"}} {
		options = append(options, jsonMap{"id": pair[0], "name": pair[1]})
	}
	return jsonMap{"id": "PVT_1", "title": "Work", "field": jsonMap{"id": "F_1", "options": options}}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) write(path, text string) {
	f.t.Helper()
	must(f.t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(f.t, os.WriteFile(path, []byte(text), 0o644))
}

func (f *fixture) git(cwd string, args ...string) string {
	f.t.Helper()
	command := exec.Command("git", args...)
	command.Dir, command.Env = cwd, f.env
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		f.t.Fatalf("git %v in %s: %v: %s", args, cwd, err, stderr.String())
	}
	return strings.TrimSpace(string(output))
}

func (f *fixture) setenv(key, value string) { f.env = gokit.With(f.env, key+"="+value) }

func (f *fixture) save(state jsonMap) { writeJSON(f.statePath, state) }

func (f *fixture) state() jsonMap {
	f.t.Helper()
	var state jsonMap
	must(f.t, readJSON(f.statePath, &state))
	return state
}

func (f *fixture) update(changes jsonMap) {
	state := f.state()
	for key, value := range changes {
		state[key] = value
	}
	f.save(state)
}

// pr is PR 9 of a state; issue its issue N.
func pr(state jsonMap) jsonMap              { return state["prs"].(jsonMap)["9"].(jsonMap) }
func issue(state jsonMap, n string) jsonMap { return state["issues"].(jsonMap)[n].(jsonMap) }

// edit changes the state through fn and saves it.
func (f *fixture) edit(fn func(state jsonMap)) {
	state := f.state()
	fn(state)
	f.save(state)
}

type run struct {
	code           int
	stdout, stderr string
}

// runTool runs forge-task in cwd (default: the feature worktree) in this process, with the fixture's environment.
func (f *fixture) runTool(args ...string) run {
	return f.runIn(f.feat, args...)
}

func (f *fixture) runIn(cwd string, args ...string) run {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(args, Deps{Environ: f.env, Dir: cwd, Stdout: &stdout, Stderr: &stderr, Sleep: func(time.Duration) {}})
	return run{code, stdout.String(), stderr.String()}
}

func (f *fixture) finish(extra ...string) run {
	return f.finishAt(f.head, extra...)
}

func (f *fixture) finishAt(head string, extra ...string) run {
	f.inStep()
	return f.runTool(append([]string{"finish", "9", "--head", head}, extra...)...)
}

// inStep puts issue 7 on the Project, In progress, unless a test placed it, when PR 9 targets the default branch: finish
// audits the Project there first (#520), and the fixture's issue is otherwise on no board.
func (f *fixture) inStep() {
	f.edit(func(state jsonMap) {
		statuses := state["status"].(jsonMap)
		if _, placed := statuses["ITEM_I_7"]; !placed && pr(state)["baseRefName"] == "main" {
			statuses["ITEM_I_7"] = "opt_prog"
		}
	})
}

func (f *fixture) calls() [][]string {
	data, err := os.ReadFile(f.log)
	if err != nil {
		return nil
	}
	var calls [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var call []string
		_ = json.Unmarshal([]byte(line), &call)
		calls = append(calls, call)
	}
	return calls
}

func (f *fixture) called(prefix ...string) bool {
	for _, call := range f.calls() {
		if len(call) >= len(prefix) && slices.Equal(call[:len(prefix)], prefix) {
			return true
		}
	}
	return false
}

func (f *fixture) callsWith(prefix ...string) [][]string {
	var found [][]string
	for _, call := range f.calls() {
		if len(call) >= len(prefix) && slices.Equal(call[:len(prefix)], prefix) {
			found = append(found, call)
		}
	}
	return found
}

func (f *fixture) anyCall(match func(call []string) bool) bool {
	return slices.ContainsFunc(f.calls(), match)
}

func joined(call []string) string { return strings.Join(call, " ") }

func (f *fixture) bodyFile(text string) string {
	if text == "" {
		text = "## Outcome\n\nDo it.\n"
	}
	path := filepath.Join(f.base, "body.md")
	f.write(path, text)
	return path
}

// config changes the forge config as a pushed commit on main (the policy) or, onHead, on the task branch (the PR
// head); text replaces the whole file.
func (f *fixture) config(extra string, onHead bool, text string) {
	f.t.Helper()
	if text == "" {
		if strings.HasPrefix(extra, "[") {
			text = config + extra
		} else {
			text = extra + config
		}
	}
	if !onHead {
		f.write(filepath.Join(f.main, ".agents/forge.toml"), text)
		f.git(f.main, "commit", "-qam", "config")
		f.git(f.main, "push", "-q", "origin", "main")
		return
	}
	f.write(filepath.Join(f.feat, ".agents/forge.toml"), text)
	f.git(f.feat, "commit", "-qam", "config")
	f.git(f.feat, "push", "-q", "origin", "feat/x")
	f.setHead(f.git(f.feat, "rev-parse", "HEAD"))
}

func (f *fixture) setHead(head string) {
	f.head = head
	f.edit(func(state jsonMap) { pr(state)["headRefOid"] = head })
}

// postMerge appends a [post_merge] policy on origin's default branch.
func (f *fixture) postMerge(command string, timeout int) {
	f.t.Helper()
	path := filepath.Join(f.main, ".agents/forge.toml")
	data, err := os.ReadFile(path)
	must(f.t, err)
	quoted, _ := json.Marshal(command)
	f.write(path, string(data)+fmt.Sprintf("[post_merge]\ncommand = %s\ntimeout = %d\n", quoted, timeout))
	f.git(f.main, "commit", "-qam", "post-merge policy")
	f.git(f.main, "push", "-q", "origin", "main")
}

type machineSpec struct {
	label   string
	clone   string // under the machine's home; "" for none
	hasTool bool
}

// machines saves Herdr machines (m-down is unreachable, m-off disabled) whose homes may hold a clone of the
// repository; sourcesRoot: label -> its SOURCES_ROOT, relative to its home. It returns the fixture's base.
func (f *fixture) machines(specs []machineSpec, sourcesRoot map[string]string) string {
	f.t.Helper()
	return f.machinesOf("git@github.com:o/r.git", specs, sourcesRoot)
}

// machinesOf is machines with url as the network origin (matched by name) that resolves to the bare origin: a GitLab
// subgroup's, for one.
func (f *fixture) machinesOf(url string, specs []machineSpec, sourcesRoot map[string]string) string {
	f.t.Helper()
	f.write(filepath.Join(f.base, ".gitconfig"), fmt.Sprintf("[url %q]\n\tinsteadOf = %s\n", f.origin, url))
	f.git(f.main, "remote", "set-url", "origin", url)
	ffBin, plainBin := filepath.Join(f.base, "remote-bin"), filepath.Join(f.base, "plain-bin")
	must(f.t, os.MkdirAll(ffBin, 0o755))
	must(f.t, os.MkdirAll(plainBin, 0o755))
	if _, err := os.Lstat(filepath.Join(ffBin, "git-ff-default")); err != nil {
		self, _ := os.Executable()
		must(f.t, os.Symlink(self, filepath.Join(ffBin, "git-ff-default")))
		// A full Loomatic machine: the git component installs forge-task beside git-ff-default.
		must(f.t, os.Symlink(self, filepath.Join(ffBin, "forge-task")))
	}
	var front []string
	hosts := jsonMap{}
	rows := []any{}
	for _, spec := range specs {
		home := filepath.Join(f.base, "home-"+spec.label)
		must(f.t, os.MkdirAll(filepath.Join(home, "Sources"), 0o755))
		gitconfig, _ := os.ReadFile(filepath.Join(f.base, ".gitconfig"))
		f.write(filepath.Join(home, ".gitconfig"), string(gitconfig))
		if spec.clone != "" {
			f.git(f.base, "clone", "-q", url, filepath.Join(home, spec.clone))
		}
		if spec.label != "m-down" {
			bin := plainBin
			if spec.hasTool {
				bin = ffBin
			}
			host := jsonMap{"home": home, "path": gokit.SystemPath(append([]string{bin}, front...)...),
				"absent": []string{f.main}}
			if root, ok := sourcesRoot[spec.label]; ok {
				host["env"] = jsonMap{"SOURCES_ROOT": filepath.Join(home, root)}
			}
			hosts["user@"+spec.label] = host
		}
		rows = append(rows, jsonMap{"id": spec.label, "label": spec.label, "target": "user@" + spec.label,
			"enabled": spec.label != "m-off"})
	}
	writeJSON(filepath.Join(f.base, "ssh-hosts.json"), hosts)
	writeJSON(filepath.Join(f.base, "machines.json"), rows)
	return f.base
}

func (f *fixture) exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func (f *fixture) read(path string) string {
	f.t.Helper()
	data, err := os.ReadFile(path)
	must(f.t, err)
	return string(data)
}

// mergedOID is PR 9's merge commit.
func (f *fixture) mergedOID() string {
	return pr(f.state())["mergeCommit"].(jsonMap)["oid"].(string)
}

// expect helpers

func contains(t *testing.T, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Errorf("missing %q in:\n%s", want, text)
	}
}

func notContains(t *testing.T, text, unwanted string) {
	t.Helper()
	if strings.Contains(text, unwanted) {
		t.Errorf("unexpected %q in:\n%s", unwanted, text)
	}
}

func code(t *testing.T, got run, want int) {
	t.Helper()
	if got.code != want {
		t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", got.code, want, got.stdout, got.stderr)
	}
}

func equal(t *testing.T, got, want any, what ...any) {
	t.Helper()
	if !jsonEqual(got, want) {
		t.Errorf("%v: got %#v, want %#v", what, got, want)
	}
}

// jsonEqual compares a and b by their JSON (a struct must export the fields compared: an unexported one would read as
// equal, so a struct without exported fields is refused).
func jsonEqual(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	if errA != nil || errB != nil || (string(x) == "{}" && fmt.Sprint(a) != "map[]") {
		return reflect.DeepEqual(a, b)
	}
	var left, right any
	_ = json.Unmarshal(x, &left)
	_ = json.Unmarshal(y, &right)
	l, _ := json.Marshal(left)
	r, _ := json.Marshal(right)
	return bytes.Equal(l, r)
}

func truth(t *testing.T, condition bool, what ...any) {
	t.Helper()
	if !condition {
		t.Error(what...)
	}
}
