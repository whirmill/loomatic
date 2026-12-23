package forgetask

// The other machines after a merge: fast-forward and post-merge command (the former Python's forge/machines.py,
// removed by #307).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/clones"
	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	postMergeLog       = "~/.cache/forge-task/post-merge-%s.log"
	postMergePending   = 75    // EX_TEMPFAIL: synced what it could, steps left for an interactive run
	postMergeTransport = 30    // seconds, including the bounded checkout probes on the target
	skipReadBytes      = 65536 // of the machine's record: enough for a JSON object of a few keys
)

// decodeError is the UnicodeDecodeError of ssh output that is not UTF-8 (strict decoding).
type decodeError struct{}

func (decodeError) Error() string { return "'utf-8' codec can't decode the output" }

// ssh runs script in a login zsh on target (its own PATH; shell "sh -c": a plain POSIX shell), batch mode and
// bounded, on a connection of its own; a Stop when it cannot connect. replace decodes its output with U+FFFD for bytes
// that are not UTF-8 (else they are a decodeError); line endings are kept as sent.
func (a *app) ssh(target, script string, timeout float64, shell string, replace bool) (*result, error) {
	if shell == "" {
		shell = "zsh -lc"
	}
	argv := []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "ServerAliveInterval=10",
		"-o", "ServerAliveCountMax=2", "-o", "ControlMaster=no", "-o", "ControlPath=none", target,
		shell + " " + shellQuote(script)}
	ctx, cancel := context.WithTimeout(a.ctx, seconds(timeout))
	defer cancel()
	command, err := a.prepare(ctx, "", a.environ, argv)
	if err != nil {
		if err.Error() == "embedded null byte" {
			return nil, stopf("cannot run ssh: embedded null byte")
		}
		return nil, stopf("ssh is not available: %s", pyOSError(err))
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = time.Second
	runErr := command.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, stopf("timed out after %s s", fmtG(timeout))
	}
	if command.ProcessState == nil {
		return nil, stopf("ssh is not available: %s", pyOSError(runErr))
	}
	out, errText := stdout.String(), stderr.String()
	if replace {
		out, errText = strings.ToValidUTF8(out, "�"), strings.ToValidUTF8(errText, "�")
	} else if !utf8.ValidString(out) || !utf8.ValidString(errText) {
		return nil, decodeError{}
	}
	res := &result{exitCode(command.ProcessState), out, errText}
	if res.code == 255 {
		detail := cut(squash(res.stderr), 200)
		if detail == "" {
			detail = "ssh exit 255"
		}
		return nil, stopf("unreachable: %s", detail)
	}
	return res, nil
}

func postMergeState(code int) string {
	switch code {
	case 0:
		return "ok"
	case postMergePending:
		return fmt.Sprintf("pending (exit %d: steps left for an interactive run, see the log)", code)
	}
	return fmt.Sprintf("failed (exit %d)", code)
}

func postMergeSummary(code int, log, last string) string {
	last = cut(pyStrip(last), 200)
	if last == "" {
		last = "no output"
	}
	return fmt.Sprintf("post-merge %s: %s; log %s", postMergeState(code), last, log)
}

// home is os.path.expanduser("~").
func (a *app) home() string {
	if home := a.getenv("HOME"); home != "" {
		return home
	}
	home, _ := os.UserHomeDir()
	return home
}

func signalGroup(pid int, signal syscall.Signal) { _ = syscall.Kill(-pid, signal) }

// stopGroup sends SIGTERM to the command's process group, SIGKILL after the grace; what happened.
func (a *app) stopGroup(pid int, exited <-chan struct{}) string {
	grace := seconds(a.postMergeGrace)
	signalGroup(pid, syscall.SIGTERM)
	select {
	case <-exited:
		return "was stopped (SIGTERM)"
	case <-time.After(grace):
	}
	signalGroup(pid, syscall.SIGKILL)
	select {
	case <-exited:
	case <-time.After(grace):
		return fmt.Sprintf("did not exit %s s after SIGKILL either (pid %d)", fmtG(a.postMergeGrace), pid)
	}
	return fmt.Sprintf("was killed (SIGKILL, it ignored SIGTERM for %s s)", fmtG(a.postMergeGrace))
}

// postMergeHere runs the [post_merge] command in this machine's default checkout, bounded and never fatal.
func (a *app) postMergeHere(repo *Repo, path, merged string) string {
	command, timeout := repo.PostMerge.Command, repo.PostMerge.Timeout
	log := filepath.Join(a.home(), fmt.Sprintf(".cache/forge-task/post-merge-%s.log", cut(merged, 12)))
	if err := os.MkdirAll(filepath.Dir(log), 0o777); err != nil {
		return "PostMerge here: skipped (" + pyOSError(err) + ")"
	}
	out, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return "PostMerge here: skipped (" + pyOSError(err) + ")"
	}
	// [post_merge] is the repository's own command string (.agents/forge.toml), a shell command by design.
	// nosemgrep: subprocess-shell-true-go
	shell, err := a.prepare(context.Background(), path, a.environ, []string{"/bin/sh", "-c", command})
	if err != nil {
		out.Close()
		return "PostMerge here: skipped (" + pyOSError(err) + ")"
	}
	shell.Stdout, shell.Stderr = out, out
	shell.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := shell.Start(); err != nil {
		out.Close()
		return "PostMerge here: skipped (" + pyOSError(err) + ")"
	}
	exited := make(chan struct{})
	go func() { _ = shell.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(seconds(timeout)):
		what := a.stopGroup(shell.Process.Pid, exited)
		out.Close()
		return fmt.Sprintf("PostMerge here: timed out after %s s and %s; log %s", fmtG(timeout), what, log)
	case <-a.ctx.Done():
		// Interrupted (Ctrl-C): its own session never sees the terminal's SIGINT, so stop its group here; Main
		// then exits 130.
		what := a.stopGroup(shell.Process.Pid, exited)
		out.Close()
		return fmt.Sprintf("PostMerge here: interrupted and %s; log %s", what, log)
	}
	out.Close()
	data, err := os.ReadFile(log)
	if err != nil {
		return "PostMerge here: skipped (" + pyOSError(err) + ")"
	}
	last := ""
	for _, line := range pySplitLines(strings.ToValidUTF8(string(data), "�")) {
		if pyStrip(line) != "" {
			last = line
		}
	}
	return "PostMerge here: " + postMergeSummary(exitCode(shell.ProcessState), log, last)
}

var shaPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// machinePostMerge runs the [post_merge] command on target, in the first of its checkouts at the merge, through the
// target's own forge-task (`forge-task __post-merge-watchdog --protocol 1 PAYLOAD`, watchdog.go): only that command
// line and the bounded payload go over SSH. A target without forge-task (exit 127) or with one that lacks the
// subcommand (exit 2) is reported, not synced: its line names the explicit install that brings the watchdog (#311
// cutover: the legacy Python watchdog is gone).
func (a *app) machinePostMerge(target string, paths []string, merged string, postMerge PostMerge) string {
	command, timeout, grace := postMerge.Command, postMerge.Timeout, a.postMergeGrace
	if !shaPattern.MatchString(merged) || !(timeout > 0 && timeout <= 3600 && grace > 0 && grace <= 3600) {
		return "post-merge skipped (invalid merge commit, timeout or grace)"
	}
	log := fmt.Sprintf(postMergeLog, cut(merged, 12))
	payload, err := jsonout.Marshal([]any{merged, paths, command, jsonout.Float(timeout), jsonout.Float(grace)},
		jsonout.Options{})
	if err != nil {
		return fmt.Sprintf("post-merge unconfirmed (SSH failed or timed out; log %s)", log)
	}
	if len(payload) > watchdogPayloadMax {
		return fmt.Sprintf("post-merge skipped (supervisor input over %d bytes)", watchdogPayloadMax)
	}
	budget := timeout + 2*grace + postMergeTransport
	script := "command -v forge-task >/dev/null || exit 127; exec forge-task " +
		shellJoin([]string{watchdogCommand, "--protocol", watchdogProtocol, string(payload)})
	res, err := a.sshCall(target, script, budget)
	if err != nil {
		return fmt.Sprintf("post-merge unconfirmed (SSH failed or timed out; log %s)", log)
	}
	if _, isStatus := statusLine(res.stdout); !isStatus && (res.code == 127 || res.code == 2) {
		why := "forge-task not installed there"
		if res.code == 2 {
			why = "forge-task there has no watchdog"
		}
		return "post-merge not run (" + why + ": an explicit install of the git component there installs it)"
	}
	return postMergeOutcome(res, log, timeout, grace)
}

// postMergeSkipped is whether a machine's post-merge line says it was skipped.
func postMergeSkipped(ran string) bool {
	return strings.HasPrefix(ran, "post-merge skipped")
}

// statusLine is the watchdog's status, from the last line of stdout (after any login shell output).
func statusLine(stdout string) (string, bool) {
	stdout = pyRStrip(stdout)
	return strings.CutPrefix(stdout[strings.LastIndex(stdout, "\n")+1:], "forge-task-post-merge ")
}

// postMergeOutcome is a machine's post-merge line from the watchdog's answer.
func postMergeOutcome(res *result, log string, timeout, grace float64) string {
	status, isStatus := statusLine(res.stdout)
	if isStatus && status == "protocol-unsupported" {
		return fmt.Sprintf("post-merge skipped (target forge-task does not speak watchdog protocol %s; update Loomatic "+
			"there)", watchdogProtocol)
	}
	if res.code != 0 || !isStatus {
		return fmt.Sprintf("post-merge unconfirmed (no supervisor status; log %s)", log)
	}
	logNote := "log " + log
	if strings.HasSuffix(status, " log-warning") {
		logNote += " (status footer may be incomplete)"
	}
	status = strings.TrimSuffix(status, " log-warning")
	if exits := regexp.MustCompile(`^exit (-?[0-9]{1,3})$`).FindStringSubmatch(status); exits != nil {
		code, _ := strconv.Atoi(exits[1])
		return fmt.Sprintf("post-merge %s; %s", postMergeState(code), logNote)
	}
	timeouts := map[string]string{
		"timeout-term":             "was stopped (SIGTERM)",
		"timeout-kill":             fmt.Sprintf("was killed (SIGKILL after %s s of SIGTERM grace)", fmtG(grace)),
		"timeout-unconfirmed":      fmt.Sprintf("was not confirmed stopped %s s after SIGKILL", fmtG(grace)),
		"timeout-observation-lost": "was not confirmed stopped (process observation lost)",
	}
	if what, ok := timeouts[status]; ok {
		return fmt.Sprintf("post-merge timed out after %s s and %s; %s", fmtG(timeout), what, logNote)
	}
	skipped := map[string]string{
		"invalid": "invalid supervisor input", "python": "target needs Python 3.11+",
		"no-checkout": "no checkout there is at the merge", "checkout-probe": "could not verify checkout HEAD",
		"observation-unavailable": "process observation via ps unavailable", "log": "could not open log",
	}
	if why, ok := skipped[status]; ok {
		return fmt.Sprintf("post-merge skipped (%s)", why)
	}
	unconfirmed := map[string]string{"observation-lost": "process observation lost", "supervisor-error": "supervisor error"}
	if why, ok := unconfirmed[status]; ok {
		return fmt.Sprintf("post-merge unconfirmed (%s; %s)", why, logNote)
	}
	return fmt.Sprintf("post-merge unconfirmed (unknown supervisor status; log %s)", log)
}

// sshCall is ssh with the defaults (zsh -lc, strict decoding); a seam for the post-merge tests.
func (a *app) sshCall(target, script string, timeout float64) (*result, error) {
	if a.sshHook != nil {
		return a.sshHook(target, script, timeout)
	}
	return a.ssh(target, script, timeout, "", false)
}

// parseSkip is the [post_merge.skip] table of a policy; nil when absent.
func parseSkip(postMerge object) (*MachineSkip, error) {
	table, ok := postMerge.Get("skip")
	if !ok {
		return nil, nil
	}
	where := configPath + ": [post_merge.skip]"
	if !hasExactly(table, "file", "key", "values") {
		return nil, stopf("%s needs exactly file, key and values (got %s)", where, tableKeys(table))
	}
	fileValue, keyValue := get(table, "file"), get(table, "key")
	file, isText := fileValue.(string)
	valid := isText && strings.HasPrefix(file, "~/") && strings.Trim(file[2:], "/") != "" &&
		!containsString(strings.Split(file, "/"), "..") && !strings.ContainsAny(file, "\x00\n\r")
	if !valid {
		return nil, stopf("%s: file must be a path under the home, as ~/PATH (got %s)", where, repr(fileValue))
	}
	key, isKey := keyValue.(string)
	if !isKey || key == "" {
		return nil, stopf("%s: key must be the record's key", where)
	}
	values, ok := nonEmptyStrings(get(table, "values"), true)
	if !ok {
		return nil, stopf("%s: values must be a non-empty list of distinct strings", where)
	}
	return &MachineSkip{file, key, values}, nil
}

func containsString(values []string, value string) bool {
	for _, entry := range values {
		if entry == value {
			return true
		}
	}
	return false
}

// skippedByRecord is why target's own record skips it, or "" (no such file, larger than skipReadBytes, not UTF-8
// JSON, not an object, another value). Read with a plain sh, at most one byte past the bound.
func (a *app) skippedByRecord(target string, skip *MachineSkip) (string, error) {
	script := fmt.Sprintf(`head -c %d -- "$HOME"/%s 2>/dev/null; true`, skipReadBytes+1, shellQuote(skip.File[2:]))
	res, err := a.ssh(target, script, a.machineLocate, "sh -c", true)
	if err != nil {
		return "", err
	}
	if len(res.stdout) > skipReadBytes || strings.ContainsRune(res.stdout, '�') {
		return "", nil
	}
	data, decodeErr := jsonvalue.Decode([]byte(res.stdout))
	if decodeErr != nil {
		return "", nil
	}
	record, ok := data.(object)
	if !ok {
		return "", nil
	}
	value, isText := get(record, skip.Key).(string)
	if isText && containsString(skip.Values, value) {
		return fmt.Sprintf("skipped (%s names %s %s)", skip.File, skip.Key, value), nil
	}
	return "", nil
}

// locateScript is the zsh command that lists a machine's primary checkouts that may be origin's, each with its
// origin URL (matched here, by normalized origin): under $SOURCES_ROOT at clones.Depth(origin), level by level, every
// visible directory on the way that is no checkout (its own zsh options, so no globdots or word splitting of the
// user's), then localPath. The "#root" line is the root, ~ for $HOME. An origin without a depth (fewer than owner
// and repo, or deeper than clones.MaxDepth) has no walk: only localPath.
func locateScript(origin, localPath string) string {
	walk := ``
	if depth, err := clones.Depth(origin); err == nil {
		walk = `dirs=("$root"); repeat ` + strconv.Itoa(depth-1) + `; do next=(); for p in $dirs; do ` +
			`for c in "$p"/*(N/); do [[ -e $c/.git || -L $c/.git ]] || next+=("$c"); done; done; dirs=($next); done; ` +
			`for p in $dirs; do found+=("$p"/*(N/)); done; `
	}
	return `() { emulate -L zsh; local root=${SOURCES_ROOT:-$HOME/Sources} p c; local -a dirs next found; ` +
		`print -r -- "#root"$'\t'"${root/#$HOME/~}"; ` + walk + `found+=(` + shellQuote(localPath) + `); ` +
		`for p in $found; do [[ -d $p/.git && ! -L $p/.git ]] && ` +
		`print -r -- "$p"$'\t'"$(git -C "$p" config --get remote.origin.url)"; done; }; true`
}

// machineFastForward runs git-ff-default on target's checkouts of origin: its lines, or why it was skipped; then the
// [post_merge] command when there is one. With the checkouts it synced (none when it or its post-merge command was
// skipped). The checkouts are found on that machine, under its own $SOURCES_ROOT (~/Sources when unset) at the
// origin's depth (clones.Depth: */* for host/owner/repo, */*/* for host/group/subgroup/repo; on the way never a
// checkout, a hidden directory or a link, as clones.Locate walks) and at this checkout's path when that exists there,
// primary checkouts matched by normalized origin, never by name.
func (a *app) machineFastForward(target, origin, localPath, merged string, postMerge *PostMerge,
	skip *MachineSkip) (string, []string, error) {
	if skip != nil {
		reason, err := a.skippedByRecord(target, skip)
		if err != nil {
			return "", nil, err
		}
		if reason != "" {
			return reason, nil, nil
		}
	}
	found, err := a.ssh(target, locateScript(origin, localPath), a.machineLocate, "", false)
	if err != nil {
		return "", nil, err
	}
	var paths []string
	root := "~/Sources"
	for _, line := range pySplitLines(found.stdout) {
		path, url, _ := strings.Cut(line, "\t")
		if path == "#root" {
			if url != "" {
				root = url
			}
		} else if path != "" && !containsString(paths, path) && normalizeRemote(url) == origin {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return fmt.Sprintf("skipped (no checkout of %s under %s or at %s)", origin, root, localPath), nil, nil
	}
	res, err := a.ssh(target, "command -v git-ff-default >/dev/null || { print -r -- 'git-ff-default not installed'; "+
		"exit 127; }; git-ff-default "+shellJoin(paths), a.machineFF, "", false)
	if err != nil {
		return "", nil, err
	}
	var kept []string
	for _, line := range pySplitLines(res.stdout) {
		if pyStrip(line) != "" {
			kept = append(kept, pyStrip(line))
		}
	}
	text := cut(strings.Join(kept, "; "), 400)
	if res.code == 127 && strings.Contains(res.stdout, "not installed") {
		return "skipped (git-ff-default not installed there)", nil, nil
	}
	if res.code != 0 {
		detail := text
		if detail == "" {
			detail = cutLast(squash(res.stderr), 200)
		}
		if detail == "" {
			detail = "no output"
		}
		return fmt.Sprintf("skipped (git-ff-default exit %d: %s)", res.code, detail), nil, nil
	}
	if text == "" {
		text = "git-ff-default printed nothing"
	}
	if postMerge != nil && merged != "" {
		ran := a.machinePostMerge(target, paths, merged, *postMerge)
		text += "; " + ran
		if postMergeSkipped(ran) {
			return text, nil, nil
		}
	}
	return text, paths, nil
}

// fastForwardMachines is syncMachines' lines.
func (a *app) fastForwardMachines(repo *Repo, path, merged string) ([]string, error) {
	lines, _, err := a.syncMachines(repo, path, merged)
	return lines, err
}

// syncMachines brings the same repository's checkouts on each enabled saved machine to the merge: the `Machine`
// lines and each machine's outcome. No saved machine: nothing to report. Never fatal; machines run in parallel.
func (a *app) syncMachines(repo *Repo, path, merged string) ([]string, []Synced, error) {
	listing := a.savedMachines(nil)
	if len(listing.Machines) == 0 {
		var lines []string
		for _, source := range listing.ErrorOrder {
			lines = append(lines, fmt.Sprintf("Machines skipped (%s)", listing.Errors[source]))
		}
		return lines, nil, nil
	}
	var lines []string
	for _, source := range listing.ErrorOrder {
		lines = append(lines, fmt.Sprintf("Machines  %ss not listed (%s)", machineKind[source], listing.Errors[source]))
	}
	raw, err := a.run(path, false, "git", "config", "--get", "remote."+repo.Remote+".url")
	if err != nil {
		return nil, nil, err
	}
	origin := normalizeRemote(pyStrip(raw.stdout))
	one := func(machine SavedMachine) (string, []string) {
		if !machine.Enabled {
			name := "Herdr"
			if machine.Source == "rex" {
				name = "Rex"
			}
			return fmt.Sprintf("skipped (disabled in %s)", name), nil
		}
		if machine.Skipped != "" || machine.Target == "" {
			return fmt.Sprintf("skipped (%s)", machine.Skipped), nil
		}
		if origin == "" {
			return fmt.Sprintf("skipped (%s is not a network remote, so no checkout there can be matched)", repo.Remote), nil
		}
		line, checkouts, err := a.machineFastForward(machine.Target, origin, path, merged, repo.PostMerge, repo.MachineSkip)
		var stop *Stop
		if errors.As(err, &stop) {
			return fmt.Sprintf("skipped (%s)", stop.Message), nil
		}
		if err != nil {
			raise("UnicodeDecodeError", "%s", err)
		}
		return line, checkouts
	}
	results := make([]string, len(listing.Machines))
	checkouts := make([][]string, len(listing.Machines))
	panics := make([]any, len(listing.Machines))
	parallel(len(listing.Machines), 8, func(index int) {
		defer func() { panics[index] = recover() }()
		results[index], checkouts[index] = one(listing.Machines[index])
	})
	for _, recovered := range panics {
		if recovered != nil {
			panic(recovered)
		}
	}
	synced := make([]Synced, len(listing.Machines))
	for index, machine := range listing.Machines {
		lines = append(lines, fmt.Sprintf("Machine  %s: %s", machine.Name(), results[index]))
		synced[index] = Synced{Name: machine.Name(), Checkouts: checkouts[index]}
		if len(checkouts[index]) == 0 {
			synced[index].Skipped = skipReason(results[index])
		}
	}
	return lines, synced, nil
}

// skipReason is why a machine's line skipped it: the loop's reason, or the post-merge command's.
func skipReason(line string) string {
	if strings.HasPrefix(line, "skipped (") && strings.HasSuffix(line, ")") {
		return line[len("skipped (") : len(line)-1]
	}
	const marker = "; post-merge skipped ("
	if index := strings.LastIndex(line, marker); index >= 0 {
		ran := line[index+len(marker):]
		return "the post-merge command was skipped: " + ran[:len(ran)-min(1, len(ran))]
	}
	return line
}
