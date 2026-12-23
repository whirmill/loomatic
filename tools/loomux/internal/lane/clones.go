package lane

// A repository's clone on a saved machine (#407): `lane locate` finds it by normalized origin, `lane clone` makes a
// missing one, both over the forwarding channel; and this machine's [placement] table, checked before any start.

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/clones"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/internal/placement"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// CloneTimeoutMin is `lane clone`'s default bound, the clone and its LFS and submodule fetches together.
const CloneTimeoutMin = 30.0

// PlacementConfig is this machine's [placement] table (placement.Off() without one). An invalid one is refused
// before anything is done, naming the key: what (a start, a reroute) is what was not done.
func PlacementConfig(what string) (*placement.Config, error) {
	config, err := placement.Load(shared.ConfigFile(nil, "config.toml"))
	if err == nil && config.Enabled() {
		err = placement.SavedConflict(savedLabels()) // a saved machine labeled local: this one and that one at once
	}
	if err != nil {
		return nil, Fail("%s; %s (fix or remove the [placement] table: docs/orchestration.md#placement)", err, what)
	}
	return config, nil
}

// savedLabels are the labels of `loomux hosts`' saved machines, of each backend whose listing answers (local
// commands, no SSH).
func savedLabels() []string {
	var labels []string
	for _, backend := range shared.BackendNames {
		listing := provider.New(backend, "lane").ListHosts(hostsTimeout, shared.ProcessEnv())
		if listing.Status != "listed" {
			continue
		}
		for _, host := range listing.Hosts {
			labels = append(labels, host.Name)
		}
	}
	return labels
}

// CloneLocation is where a repository's clones are on a machine: its sources root and every primary checkout under
// it whose normalized origin is Origin.
type CloneLocation struct {
	Machine, Origin, Root string
	Paths                 []string
}

// Path is the one clone ("" for none or several).
func (c *CloneLocation) Path() string {
	if len(c.Paths) == 1 {
		return c.Paths[0]
	}
	return ""
}

func (c *CloneLocation) object() *jsonvalue.Object {
	return jsonvalue.NewObject("machine", c.Machine, "origin", c.Origin, "root", c.Root, "paths", stringsAny(c.Paths))
}

// localClones is origin's clones on this machine.
func localClones(origin string) (*CloneLocation, error) {
	root, err := clones.SourcesRoot(os.Getenv)
	if err != nil {
		return nil, Fail("%s", err)
	}
	found, err := clones.Locate(root, origin)
	if err != nil {
		return nil, Fail("cannot list the clones under %s: %s", root, errText(err))
	}
	machine := ThisMachine()
	if Forwarded != nil {
		machine = orDefault(Forwarded.Caller.Str("target"), machine)
	}
	return &CloneLocation{machine, origin, root, found}, nil
}

// LocateClone is origin's (normalized) clones on machine, a saved machine's label ("" for this one): there, by
// that machine's own sources root, over the forwarding channel. It never guesses from a directory's name.
func LocateClone(machine, origin string) (*CloneLocation, error) {
	if clones.Normalize(origin) != origin || origin == "" {
		return nil, Fail("%s is not a normalized origin (host/owner/repo)", jsonvalue.Quote(clones.Redact(origin)))
	}
	if machine == "" {
		return localClones(origin)
	}
	target, err := Resolve(machine)
	if err != nil {
		return nil, err
	}
	command := NewCommand("locate", "--json", "--", origin) // "--": an origin is never read as an option there
	command.Interface = startInterface()
	answer, err := Call(target, command, CallOptions{Timeout: ShortS()})
	if err != nil {
		return nil, err
	}
	if err := olderTarget(target, answer, "locate"); err != nil {
		return nil, err
	}
	found, ok := answer.Trailer.Value("clones").(*jsonvalue.Object)
	if !ok {
		return nil, FailCode(max(answer.Code, 1), "%s locate on %s failed (exit %d): %s", Tool, target.Label,
			answer.Code, orDefault(LastError(answer), "no answer"))
	}
	location := &CloneLocation{Machine: target.Label, Origin: origin, Root: found.Str("root")}
	items, _ := jsonvalue.List(found.Value("paths"))
	for _, item := range items {
		if path, ok := item.(string); ok {
			location.Paths = append(location.Paths, path)
		}
	}
	return location, nil
}

// olderTarget is the refusal of a target whose lane predates the command (it names no such forwarded command).
func olderTarget(target Target, answer *Answer, command string) error {
	if answer.Refused() == "envelope" && strings.Contains(jsonvalue.Str(answer.Trailer.Value("message")),
		"is not a forwarded command") {
		return notRun(Fail("the lane on %s has no `%s %s`: sync the mux component there (installer/sync install --yes "+
			"--skip-dependency-install); nothing was done there", target.Label, Tool, command))
	}
	return nil
}

// originArgument is what `locate` and `clone` name: a remote URL in any form, host/owner/repo, or the path of a
// checkout here (its origin): the normalized origin, a clone URL when the argument is one, the checkout when a
// path names one.
func originArgument(text string) (origin, url, checkout string, err error) {
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, ".") || strings.HasPrefix(text, "~") {
		path := expandUser(text)
		checkout = PrimaryCheckout(path)
		if checkout == "" {
			return "", "", "", Fail("%s is no Git checkout here", text)
		}
		url = GitOrigin(checkout)
		if origin = clones.Normalize(url); origin == "" {
			return "", "", "", Fail("%s has no network origin (remote.origin.url %s): a clone elsewhere is matched by "+
				"it", checkout, orDefault(jsonvalue.Quote(clones.Redact(url)), "unset"))
		}
		return origin, url, checkout, nil
	}
	if origin = clones.Normalize(text); origin == "" {
		return "", "", "", Fail("%s is no network origin: give a remote URL (git@host:owner/repo.git, "+
			"https://host/owner/repo), host/owner/repo or the path of a checkout here", jsonvalue.Quote(clones.Redact(text)))
	}
	if clones.CloneURL(text) {
		url = strings.TrimSpace(text)
	}
	return origin, url, "", nil
}

// LocateMain is `lane locate <origin> [--machine M] [--json [--probe]]`: exit 0 with the one clone, 1 with none or
// several. probe: this machine's health and the one clone's .env file names too (placement's question, #407; names
// only, never a byte of a file).
func LocateMain(text, machine string, asJSON, probe bool) (int, error) {
	if probe && (!asJSON || machine != "") {
		return 0, argError("--probe answers with --json, on the machine it runs on (no --machine)")
	}
	origin, _, _, err := originArgument(text)
	if err != nil {
		return 0, err
	}
	if Forwarded != nil && machine != "" {
		return 0, Fail("a locate forwarded from %s runs on this machine: --machine %s is refused here",
			Forwarded.Machine(), machine)
	}
	location, err := LocateClone(machine, origin)
	if err != nil {
		return 0, err
	}
	var probed *jsonvalue.Object
	if probe {
		probed = probeObject(location)
	}
	if Forwarded != nil && ForwardResult != nil {
		ForwardResult.Set("clones", location.object())
		if probed != nil {
			ForwardResult.Set("probe", probed)
		}
	}
	code := 0
	if location.Path() == "" {
		code = 1
	}
	if asJSON {
		object := location.object()
		if probed != nil {
			object.Set("probe", probed)
		}
		fmt.Fprintln(stdout, jsonvalue.Dump(object))
		return code, nil
	}
	for _, path := range location.Paths {
		fmt.Fprintln(stdout, path)
	}
	switch len(location.Paths) {
	case 0:
		fmt.Fprintf(stderr, "%s locate: no clone of %s under %s on %s (%s clone %s --machine %s makes one)\n", Tool,
			origin, location.Root, location.Machine, Tool, origin, orDefault(machine, "M"))
	case 1:
	default:
		fmt.Fprintf(stderr, "%s locate: %d clones of %s on %s: none is the one\n", Tool, len(location.Paths), origin,
			location.Machine)
	}
	return code, nil
}

// StartCwdOrigin is the normalized origin of a start's --cwd here (#407, a base bundle's question): the directory
// resolved as the start resolves it (LoginCheck: ~, then against this process's working directory, symlinks
// followed), and its origin read as ReceiveBaseBundle reads it, so no spelling of --cwd (relative, host/owner/repo
// shaped, through a link) names another repository than the one the start would use. Always a path, never an origin;
// the sources root is not consulted. The resolved path and the origin.
func StartCwdOrigin(cwd string) (string, string, error) {
	path := expandUser(cwd)
	if !isDir(path) {
		return "", "", Fail("%s is not a directory on this machine", cwd)
	}
	path = realpath(absPath(path))
	if PrimaryCheckout(path) == "" {
		return "", "", Fail("%s is no Git checkout here", cwd)
	}
	url := GitOrigin(path)
	origin := clones.Normalize(url)
	if origin == "" {
		return "", "", Fail("%s has no network origin (remote.origin.url %s): a clone elsewhere is matched by it", cwd,
			orDefault(jsonvalue.Quote(clones.Redact(url)), "unset"))
	}
	return path, origin, nil
}

// LocateStartCwd is `lane locate --start-cwd <cwd> [--json]`, the coordinator's question before a base bundle
// leaves (bundleTargetWhy): the repository a start's --cwd is in here, by StartCwdOrigin, in the trailer's "checkout"
// ({machine, path, origin}). Exit 0, or 1 with the reason. Only here: --machine is refused.
func LocateStartCwd(cwd, machine string, asJSON bool) (int, error) {
	if machine != "" {
		return 0, Fail("locate --start-cwd answers for this machine: --machine %s is refused", machine)
	}
	path, origin, err := StartCwdOrigin(cwd)
	if err != nil {
		return 0, err
	}
	answer := jsonvalue.NewObject("machine", ThisMachine(), "path", path, "origin", origin)
	if Forwarded != nil {
		answer.Set("machine", orDefault(Forwarded.Caller.Str("target"), ThisMachine()))
		if ForwardResult != nil {
			ForwardResult.Set("checkout", answer)
		}
	}
	if asJSON {
		fmt.Fprintln(stdout, jsonvalue.Dump(answer))
	} else {
		fmt.Fprintf(stdout, "%s %s\n", path, origin)
	}
	return 0, nil
}

// CloneArgs are `lane clone`'s arguments.
type CloneArgs struct {
	Origin, Machine string
	TimeoutMin      float64
	JSON            bool
	Remotes         []string // NAME=URL, sent by the coordinator only
}

// CloneMain is `lane clone <origin> --machine M`: on the coordinator, the clone URL and the forge remotes taken from
// this machine's clone of origin, then forwarded; on the target (forwarded), the clone made there.
func CloneMain(args CloneArgs) (int, error) {
	// NaN and Inf pass `<= 0`; a bound past time.Duration's range would wrap around to an instant timeout.
	if math.IsNaN(args.TimeoutMin) || math.IsInf(args.TimeoutMin, 0) || args.TimeoutMin <= 0 ||
		args.TimeoutMin*float64(time.Minute) >= math.MaxInt64/2 {
		return 0, argError("--timeout-min must be a positive number of minutes")
	}
	if Forwarded != nil {
		if args.Machine != "" {
			return 0, Fail("a clone forwarded from %s runs on this machine: --machine %s is refused here; nothing was "+
				"done", Forwarded.Machine(), args.Machine)
		}
		return cloneHere(args)
	}
	if args.Machine == "" {
		return 0, argError("--machine is required: lane clone makes a clone on a saved machine")
	}
	if len(args.Remotes) > 0 {
		return 0, argError("--with-remote is sent by the coordinator only: the remotes come from this machine's clone")
	}
	if _, err := StartRole(nil, "clones repositories on saved machines"); err != nil {
		return 0, err
	}
	origin, url, checkout, err := originArgument(args.Origin)
	if err != nil {
		return 0, err
	}
	credentials := func() (int, error) { // never sent over SSH nor printed
		return 0, Fail("the clone URL of %s carries credentials (a user or password in it): give a URL without them "+
			"(%s clone git@host:owner/repo.git --machine %s); nothing was done", origin, Tool, args.Machine)
	}
	// a URL given that Git does not clone from as written (an uppercase scheme) is refused, never replaced by this
	// machine's clone's
	if checkout == "" && url == "" && strings.Contains(args.Origin, "://") {
		if clones.HasCredentials(args.Origin) {
			return credentials()
		}
		return 0, Fail("%s is no clone URL Git reads as written: spell its scheme in lowercase (https://, ssh://, "+
			"git://); nothing was done", jsonvalue.Quote(clones.Redact(args.Origin)))
	}
	several := 0
	if checkout == "" {
		here, err := localClones(origin)
		if err != nil {
			return 0, err
		}
		// the forge remotes come from this machine's one clone; its URL only when none was given
		if checkout = here.Path(); checkout != "" && url == "" {
			url = GitOrigin(checkout)
		}
		several = len(here.Paths)
	}
	if clones.HasCredentials(url) {
		return credentials()
	}
	if url == "" && several > 1 {
		return 0, Fail("%d clones of %s here (%s): none is the one to take its clone URL from: give the URL or the "+
			"path of one; nothing was done", several, origin, Tool+" locate "+origin)
	}
	if !clones.CloneURL(url) || clones.Normalize(url) != origin {
		return 0, Fail("no clone of %s here to take its clone URL from: give the URL (%s clone git@host:owner/repo.git "+
			"--machine %s); nothing was done", origin, Tool, args.Machine)
	}
	argv := []string{"clone", "--timeout-min", jsonvalue.FormatG(args.TimeoutMin)}
	if args.JSON {
		argv = append(argv, "--json")
	}
	if checkout != "" {
		remotes, err := clones.Remotes(checkout)
		if err != nil {
			return 0, Fail("cannot read the remotes of %s: %s; nothing was done", checkout, errText(err))
		}
		var named []string
		for _, remote := range remotes {
			// a remote with several URLs travels once, by its first (its fetch URL)
			if clones.ForgeRemote(remote, origin) && !slices.Contains(named, remote.Name) {
				named = append(named, remote.Name)
				argv = append(argv, "--with-remote", remote.Name+"="+remote.URL)
			}
		}
	}
	argv = append(argv, "--", url) // "--": a URL is never read as an option there
	target, err := Resolve(args.Machine)
	if err != nil {
		return 0, err
	}
	command := NewCommand(argv...)
	command.Interface = startInterface()
	command.Held = true // the clone there stops, and leaves nothing, once this call ends (an interrupt, a drop)
	answer, err := Call(target, command, CallOptions{Timeout: args.TimeoutMin*60 + ShortS(), Relay: true})
	if err != nil {
		return 0, err
	}
	if err := olderTarget(target, answer, "clone"); err != nil {
		return 0, err
	}
	return answer.Code, nil
}

// cloneEnv is the environment of the clone's Git commands: no prompt (no terminal holds this command), LFS objects
// fetched once by `git lfs pull`, SSH in batch mode unless the user set Git's SSH command.
func cloneEnv() []string {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1")
	if os.Getenv("GIT_SSH_COMMAND") == "" && os.Getenv("GIT_SSH") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	return env
}

// cloneRun is the Git command of a clone running now, in a session of its own so a stop or a timeout kills its whole
// group (the ssh, git-remote-https or index-pack it runs); stopped once a stop came: no Git command starts after it.
var cloneRun struct {
	sync.Mutex
	pid     int
	stopped bool
}

// stopClone kills the running Git command's group and starts no other one.
func stopClone() {
	cloneRun.Lock()
	defer cloneRun.Unlock()
	cloneRun.stopped = true
	if cloneRun.pid > 0 {
		syscall.Kill(-cloneRun.pid, syscall.SIGKILL)
	}
}

// cloneGit runs one Git command of the clone, bounded by the time left; its failure names the command.
func cloneGit(deadline time.Time, args ...string) (string, error) {
	left := time.Until(deadline)
	if left <= 0 {
		return "", fmt.Errorf("git %s: no time left of --timeout-min", args[0])
	}
	command := exec.Command("git", args...)
	command.Env = cloneEnv()
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	command.WaitDelay = 5 * time.Second // a detached helper (an SSH control master) that keeps its output never holds it
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	cloneRun.Lock()
	err := errors.New("stopped")
	if !cloneRun.stopped {
		if err = command.Start(); err == nil {
			cloneRun.pid = command.Process.Pid
		}
	}
	cloneRun.Unlock()
	if err != nil {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), errText(err))
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	timedOut := false
	select {
	case err = <-done:
	case <-time.After(left):
		syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		err = <-done
		timedOut = true
	}
	cloneRun.Lock()
	cloneRun.pid = 0
	cloneRun.Unlock()
	if timedOut {
		return out.String(), fmt.Errorf("git %s: timed out (--timeout-min)", strings.Join(args, " "))
	}
	if command.ProcessState == nil { // never waited for (exec.ErrWaitDelay alone leaves its exit status)
		return out.String(), fmt.Errorf("git %s: %s", strings.Join(args, " "), errText(err))
	}
	code := provider.ExitCode(command.ProcessState)
	if code != 0 {
		return out.String(), fmt.Errorf("git %s exited %d: %s", strings.Join(args, " "), code,
			orDefault(tail(collapseSpaces(errOut.String()), 300), "no output"))
	}
	return out.String(), nil
}

// usesLFS is whether the clone's tracked .gitattributes files route any path through the LFS filter: a line's
// attribute filter=lfs itself, never a comment, an unset or negated one; a .gitattributes that is no regular file (a
// symbolic link, which Git does not follow either) is skipped, never read.
func usesLFS(deadline time.Time, path string) (bool, error) {
	listed, err := cloneGit(deadline, "-C", path, "ls-files", "-z", "--", ":(glob)**/.gitattributes")
	if err != nil {
		return false, err
	}
	for _, name := range strings.Split(listed, "\x00") {
		if name == "" {
			continue
		}
		file := filepath.Join(path, name)
		info, err := os.Lstat(file)
		if errors.Is(err, os.ErrNotExist) { // tracked but not checked out (a sparse checkout)
			continue
		}
		if err != nil {
			return false, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return false, err
		}
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) > 1 && !strings.HasPrefix(fields[0], "#") && slices.Contains(fields[1:], "filter=lfs") {
				return true, nil
			}
		}
	}
	return false, nil
}

// cloneClaim is the directory a clone claimed: removed once if the clone fails or stops before it is made, kept after.
type cloneClaim struct {
	sync.Mutex
	path          string
	settled, kept bool
	err           error
}

// keep is the clone made: the directory stays whatever happens next. False when a stop removed it first: the stop
// owns the process from then on.
func (c *cloneClaim) keep() bool {
	c.Lock()
	defer c.Unlock()
	if !c.settled {
		c.settled, c.kept = true, true
	}
	return c.kept
}

// remove removes the claimed directory unless it was kept (once; a Git process killed a moment ago may still be
// writing in it, so it is tried a few times): whether it was kept, and why it stays when it could not be removed.
func (c *cloneClaim) remove() (bool, error) {
	c.Lock()
	defer c.Unlock()
	if !c.settled {
		c.settled = true
		for attempt := 0; attempt < 10; attempt++ {
			if c.err = os.RemoveAll(c.path); c.err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	return c.kept, c.err
}

// left is what a failed or stopped clone left: nothing, or the directory it could not remove.
func (c *cloneClaim) left() string {
	if _, err := c.remove(); err != nil {
		return fmt.Sprintf("%s could not be removed (%s): remove it by hand", c.path, osErrorText(err))
	}
	return "nothing was kept"
}

// cloneStage is a seam: the tests' stop that lands between the clone and its keep ("cloned").
var cloneStage = func(stage string) {}

// cloneHere is the target's side of `lane clone`: never over an existing directory or beside an existing clone of
// the same origin, the forge remotes the coordinator sent, the origin verified, then LFS objects and submodules.
func cloneHere(args CloneArgs) (int, error) {
	url := strings.TrimSpace(args.Origin)
	origin := clones.Normalize(url)
	if origin == "" || !clones.CloneURL(url) || clones.HasCredentials(url) {
		return 0, Fail("the clone URL of %s is no network URL without credentials; nothing was done",
			orDefault(origin, "the clone"))
	}
	var remotes []clones.Remote
	for _, item := range args.Remotes {
		name, remoteURL, found := strings.Cut(item, "=")
		// A remote name never holds ':', '/' or '@': such a "name" is a URL whose credentials hold '=' (never sent so by
		// a coordinator), so the whole item is redacted.
		if !found || strings.ContainsAny(name, ":/@") {
			return 0, Fail("--with-remote %s is no NAME=URL; nothing was done", jsonvalue.Quote(clones.Redact(item)))
		}
		remote := clones.Remote{Name: name, URL: remoteURL}
		if !clones.ForgeRemote(remote, origin) {
			return 0, Fail("--with-remote %s is no forge remote of %s (a network URL on %s); nothing was done",
				jsonvalue.Quote(name+"="+clones.Redact(remoteURL)), origin, clones.Host(origin))
		}
		if slices.ContainsFunc(remotes, func(other clones.Remote) bool { return other.Name == name }) {
			return 0, Fail("--with-remote %s is given twice; nothing was done", jsonvalue.Quote(name))
		}
		remotes = append(remotes, remote)
	}
	existing, err := localClones(origin)
	if err != nil {
		return 0, err
	}
	report := jsonvalue.NewObject("machine", existing.Machine, "origin", origin, "root", existing.Root, "created", false)
	finish := func(code int, path, text string) (int, error) {
		report.Set("path", strOrNone(path))
		if ForwardResult != nil {
			ForwardResult.Set("clone", report)
		}
		if args.JSON {
			fmt.Fprintln(stdout, jsonvalue.Dump(report))
		} else if text != "" {
			fmt.Fprintln(stdout, text)
		}
		return code, nil
	}
	if len(existing.Paths) > 0 {
		report.Set("paths", stringsAny(existing.Paths))
		return finish(0, existing.Paths[0], fmt.Sprintf("%s clone: %s already has a clone on %s: %s; nothing was done",
			Tool, origin, existing.Machine, strings.Join(existing.Paths, ", ")))
	}
	destination, err := clones.Destination(existing.Root, origin)
	if err != nil {
		return 0, Fail("%s; nothing was done", err)
	}
	// The claim and its cleanup are made under stopMu: a stop either came first (nothing is made, the stop owns the
	// process) or finds the cleanup in AtStop.
	stopMu.Lock()
	if Stopping {
		stopMu.Unlock()
		awaitStop()
		return 0, nil
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o777); err != nil {
		stopMu.Unlock()
		return 0, Fail("cannot make %s: %s; nothing was done", filepath.Dir(destination), osErrorText(err))
	}
	if err := os.Mkdir(destination, 0o777); err != nil { // the claim: an existing path is never overwritten
		stopMu.Unlock()
		if errors.Is(err, os.ErrExist) {
			return 0, Fail("%s exists on %s and is no clone of %s (its origin: %s): it is never overwritten or "+
				"moved; nothing was done", destination, existing.Machine, origin, describeOrigin(destination))
		}
		return 0, Fail("cannot make %s: %s; nothing was done", destination, osErrorText(err))
	}
	// the directory this command made a moment ago: a failed or stopped clone (an interrupt, the caller gone) removes
	// it, its Git processes killed first; a stop after the clone keeps it
	claim := &cloneClaim{path: destination}
	AtStop = append(AtStop, func() {
		stopClone()
		if kept, err := claim.remove(); err != nil {
			fmt.Fprintf(stderr, "%s clone: stopped; %s could not be removed (%s): remove it by hand\n", Tool, destination,
				osErrorText(err))
		} else if !kept {
			fmt.Fprintf(stderr, "%s clone: stopped; %s removed, nothing was kept\n", Tool, destination)
		} else {
			fmt.Fprintf(stderr, "%s clone: stopped; the clone %s stays, finish it by hand\n", Tool, destination)
		}
	})
	stopMu.Unlock()
	deadline := time.Now().Add(time.Duration(args.TimeoutMin * float64(time.Minute)))
	if _, err := cloneGit(deadline, "clone", "--quiet", "--", url, destination); err != nil {
		return 0, Fail("%s; %s", err, claim.left())
	}
	cloneStage("cloned")
	if !claim.keep() { // a stop removed it meanwhile: nothing more touches it, the stop handler ends the process
		awaitStop()
		return 0, nil
	}
	report.Set("created", true)
	if got := clones.Normalize(clones.OriginURL(destination)); got != origin {
		return finish(1, destination, fmt.Sprintf("%s clone: %s was cloned into %s, but its origin reads as %s: "+
			"check it before using it", Tool, url, destination, orDefault(got, "no network origin")))
	}
	var lines []string
	added := []any{}
	failed := func(step string, err error) (int, error) {
		report.Set("remotes", added)
		report.Set("failed", step)
		lines = append(lines, fmt.Sprintf("%s clone: %s failed: %s; the clone stays, finish it by hand", Tool, step,
			errText(err)))
		return finish(1, destination, strings.Join(lines, "\n"))
	}
	lines = append(lines, fmt.Sprintf("%s clone: cloned %s into %s on %s", Tool, url, destination, existing.Machine))
	for _, remote := range remotes {
		if _, err := cloneGit(deadline, "-C", destination, "remote", "add", "--", remote.Name, remote.URL); err != nil {
			return failed("remote "+remote.Name, err)
		}
		added = append(added, remote.Name)
		lines = append(lines, fmt.Sprintf("  remote %s %s", remote.Name, remote.URL))
	}
	report.Set("remotes", added)
	lfs, err := usesLFS(deadline, destination)
	if err != nil {
		return failed("the LFS check", err)
	}
	report.Set("lfs", lfs)
	if lfs {
		if _, err := cloneGit(deadline, "-C", destination, "lfs", "pull"); err != nil {
			return failed("git lfs pull (is git-lfs installed there?)", err)
		}
		lines = append(lines, "  git lfs pull")
	}
	submodules := exists(filepath.Join(destination, ".gitmodules"))
	report.Set("submodules", submodules)
	if submodules {
		if _, err := cloneGit(deadline, "-C", destination, "submodule", "update", "--init", "--recursive"); err != nil {
			return failed("the submodules", err)
		}
		lines = append(lines, "  git submodule update --init --recursive")
	}
	return finish(0, destination, strings.Join(lines, "\n"))
}

// describeOrigin is what an existing path's origin is, for a refusal.
func describeOrigin(path string) string {
	if !clones.IsPrimary(path) {
		return "not a primary Git checkout"
	}
	if url := clones.OriginURL(path); url != "" {
		return clones.Redact(url)
	}
	return "none"
}
