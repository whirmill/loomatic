// Package forgetask is forge-task, the mechanical GitHub steps of the forge-pr-workflow skill (issue and Project
// status, draft PR, verified finish), the port of the former Python forge_task.py (removed by #307) with the same
// commands, flags, output, exit codes and messages: 0 done, 1 with a "needs a human" message on stderr, 2 on bad
// usage. Every command first prints `Config <remote>/<branch>@<sha12>`, the policy read from the owning remote's
// default branch. It never forces, resets, rebases or changes repository settings. Installed once as
// ~/.local/bin/forge-task (the git component), it also holds the hidden remote post-merge watchdog (watchdog.go).
package forgetask

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
)

// Args are the parsed command line (the Python's argparse namespace).
type Args struct {
	Command                                string
	Repo                                   string
	Issue, IssueNumber, PR                 int
	Title, BodyFile, Milestone, Step, Base string
	Comment, Head                          string
	BodyFileGiven, CommentGiven            bool
	Closes, DeleteBranches, AllowNoChecks  bool
	ConfigFromHead                         bool
	ArchiveEnv, DiscardEnv                 bool

	bodyFileOptions []*cli.Option
	commentOption   *cli.Option
}

// Deps are the seams of a run; a zero field is the real one.
type Deps struct {
	Context context.Context
	Environ []string // the environment commands see and settings are read from (nil: the process's)
	Dir     string   // the working directory ("": the process's)
	Stdout  io.Writer
	Stderr  io.Writer
	Sleep   func(time.Duration)
}

func newApp(deps Deps) *app {
	a := &app{ctx: deps.Context, environ: deps.Environ, dir: deps.Dir, stdout: deps.Stdout, stderr: deps.Stderr,
		sleep: deps.Sleep}
	if a.ctx == nil {
		a.ctx = context.Background()
	}
	if a.environ == nil {
		a.environ = os.Environ()
	}
	if a.stdout == nil {
		a.stdout = os.Stdout
	}
	if a.stderr == nil {
		a.stderr = os.Stderr
	}
	if a.sleep == nil { // an interrupt ends the wait at once
		a.sleep = func(delay time.Duration) {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-a.ctx.Done():
			}
		}
	}
	return a
}

// pyFloat is float() of a setting (a ValueError when it is none).
func pyFloat(text string) float64 {
	value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil {
		raise("ValueError", "could not convert string to float: %s", repr(text))
	}
	return value
}

// settings reads the environment's settings as the Python's modules did at import.
func (a *app) settings() {
	poll, ok := lookupEnv(a.environ, "FORGE_TASK_POLL_SECONDS")
	if !ok {
		poll = "2"
	}
	a.pollSeconds = pyFloat(poll)
	or := func(key, fallback string) string {
		if value := a.getenv(key); value != "" {
			return value
		}
		return fallback
	}
	limit := or("FORGE_TASK_OPEN_ISSUES_LIMIT", "1000")
	number, err := strconv.Atoi(strings.TrimSpace(limit))
	if err != nil {
		raise("ValueError", "invalid literal for int() with base 10: %s", repr(limit))
	}
	a.openIssuesLimit = number
	a.machineLocate = pyFloat(or("FORGE_TASK_MACHINE_LOCATE_S", "30"))
	a.machineFF = pyFloat(or("FORGE_TASK_MACHINE_FF_S", "90"))
	a.postMergeGrace = pyFloat(or("FORGE_TASK_POST_MERGE_GRACE_S", "60"))
	a.listTimeout = pyFloat(or("MACHINE_LIST_TIMEOUT_S", "30"))
	a.muxMargin, a.resolveTimeout, a.jobStatusSeconds = 15, 10, 60
}

func helpText(name string) string {
	for _, entry := range helpTexts {
		if entry.name == name {
			return entry.text
		}
	}
	return ""
}

// parser is forge_task.py's argparse parser.
func parser(args *Args) *cli.Parser {
	texts := []string{strings.TrimSpace(usageDoc)}
	for _, entry := range helpTexts {
		texts = append(texts, entry.text)
	}
	p := cli.New("forge-task", strings.Join(texts, "\n\n"))
	p.RawDescription = true
	p.String(&args.Repo, "owner/name of the owning GitHub repository", "-R", "--repo")
	command := func(name, summary string) *cli.Parser {
		sub := p.Command(name, summary)
		sub.RawDescription = true
		sub.Description = helpText(name) + "\n\n" + helpText("config")
		return sub
	}
	var comment *cli.Option
	s := command("start", "create or reuse the issue; Project status `start`")
	s.Int(&args.Issue, "", "--issue")
	s.String(&args.Title, "", "--title")
	startBody := s.String(&args.BodyFile, "", "--body-file")
	t := command("track", "create or reuse an issue for later; Project status `planned`, never `start`")
	t.Int(&args.Issue, "", "--issue")
	t.String(&args.Title, "", "--title")
	trackBody := t.String(&args.BodyFile, "", "--body-file")
	t.String(&args.Milestone, "an open milestone of the repository, by title", "--milestone")
	st := command("status", "move an issue to the Project status of a configured step (never `done`)")
	st.IntArg(&args.IssueNumber, "issue", "")
	st.Arg(&args.Step, "step", cli.One, "a key of [status] in the config: planned, start, ready, integrated, merged or another")
	comment = st.String(&args.Comment, "also comment TEXT on the issue (only when the status changes)", "--comment").
		Metavar("TEXT")
	o := command("open", "open a draft PR for the current branch, linked both ways")
	o.Int(&args.Issue, "", "--issue").Required()
	o.String(&args.Title, "", "--title").Required()
	openBody := o.String(&args.BodyFile, "", "--body-file").Required()
	o.Flag(&args.Closes, "Closes #N instead of Refs #N", "--closes")
	o.String(&args.Base, "the PR's base (default: the configured develop branch, else the default branch)", "--base").
		Metavar("BRANCH")
	au := command("audit", "read-only: the drift between the issues and the linked Project, with repair commands")
	au.Int(&args.PR, "also check that the issues this PR closes are on the Project", "--pr").Metavar("N")
	r := command("ready", "mark the PR ready; its issues to the `ready` status, with a comment")
	r.IntArg(&args.PR, "pr", "")
	f := command("finish", "verified merge, issue `merged` status, fast-forward here and on the saved machines, "+
		"worktree removal")
	f.IntArg(&args.PR, "pr", "")
	f.String(&args.Head, "the reviewed head commit SHA", "--head").Required()
	f.Flag(&args.DeleteBranches, "", "--delete-branches")
	f.Flag(&args.AllowNoChecks, "the user accepted a PR without any checks (ignored with required_checks)",
		"--allow-no-checks")
	f.Flag(&args.ConfigFromHead, "only for a PR that changes "+configPath+": use the policy at --head, not the default "+
		"branch's", "--config-from-head")
	archive := f.Flag(&args.ArchiveEnv, "archive the worktree's diverged .env files (wt-env archive) before removing it",
		"--archive-env")
	discard := f.Flag(&args.DiscardEnv, "remove the worktree even though its .env files differ from the primary "+
		"checkout's (they are lost)", "--discard-env")
	f.Exclusive(archive, discard)
	args.bodyFileOptions = []*cli.Option{startBody, trackBody, openBody}
	args.commentOption = comment
	return p
}

// Main runs forge-task with argv (without the program name) and returns its exit status.
func Main(argv []string, deps Deps) (code int) {
	a := newApp(deps)
	// The hidden remote post-merge watchdog (watchdog.go): never in the help, no repository or policy needed.
	if len(argv) > 0 && argv[0] == watchdogCommand {
		return postMergeWatchdog(argv[1:], a.stdout, a.stderr)
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			unexpected, ok := recovered.(*Unexpected)
			if !ok {
				panic(recovered)
			}
			fmt.Fprintf(a.stderr, "forge-task: unexpected %s: %s\n", unexpected.Kind, unexpected.Message)
			code = 1
		}
	}()
	a.settings()
	args := &Args{}
	p := parser(args)
	p.Stdout, p.Stderr = a.stdout, a.stderr
	if status, ok := p.Run(argv); !ok {
		return status
	}
	args.Command = p.Chosen().Name()
	for _, option := range args.bodyFileOptions {
		args.BodyFileGiven = args.BodyFileGiven || option.Given()
	}
	args.CommentGiven = args.commentOption.Given()
	a.command = args.Command
	lines, err := a.dispatch(args)
	if a.ctx.Err() != nil {
		return 130
	}
	var stop *Stop
	if errors.As(err, &stop) {
		fmt.Fprintf(a.stderr, "forge-task %s: needs a human: %s\n", args.Command, stop.Message)
		return 1
	}
	if err != nil {
		fmt.Fprintf(a.stderr, "forge-task %s: %s\n", args.Command, err)
		return 1
	}
	fmt.Fprintln(a.stdout, strings.Join(lines, "\n"))
	return 0
}

func (a *app) dispatch(args *Args) ([]string, error) {
	repo, err := a.loadRepo(args.Repo)
	if err != nil {
		return nil, err
	}
	if !args.ConfigFromHead {
		a.announce(repo)
	}
	switch args.Command {
	case "start":
		return a.start(repo, args)
	case "track":
		return a.track(repo, args)
	case "status":
		return a.moveStatus(repo, args)
	case "open":
		return a.openPR(repo, args)
	case "ready":
		return a.ready(repo, args)
	case "audit":
		return a.audit(repo, args)
	}
	return a.finish(repo, args)
}
