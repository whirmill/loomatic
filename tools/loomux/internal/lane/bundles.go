package lane

// A forwarded start's base by `git bundle` (#407): when origin lacks the --base commit, the coordinator's clone sends
// the commits origin lacks in the start's envelope, and the target's clone takes them into a private ref for the
// worktree. Nothing is pushed, no remote is added and no hook is bypassed: `git bundle` and `git fetch <file>` fire
// no push hook.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/clones"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	// BundleMax is the largest base bundle a start carries (its base64 stays under EnvelopeMax).
	BundleMax = 5_000_000
	// BundleRefs is the target's private namespace of received bases, one ref per start nonce.
	BundleRefs = "refs/loomatic/bundles/"
	// bundleTmpRefs is the coordinator's short-lived ref a bundle is made of (a bundle names refs, never raw ids).
	bundleTmpRefs = "refs/loomatic/tmp/"
	bundleGitS    = 120.0
	bundleHeadMax = 1 << 20
)

// bundleRefMade is a seam: a test's prune while the coordinator's short-lived ref exists.
var bundleRefMade = func(repo, ref string) {}

var commitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// BaseBundle is a forwarded start's base in a bundle: the bundle, the commit, the --base it was named by, the
// coordinator clone's normalized origin (host/owner/repo, internal/clones) and that clone.
type BaseBundle struct {
	Data                      []byte
	Commit, Ref, Origin, Repo string
	Commits                   int
}

// gitInput runs git with stdin input, bounded: exit code, stdout, stderr (err: it could not start or timed out).
func gitInput(argv []string, input []byte, timeout time.Duration) (int, string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Stdin = bytes.NewReader(input)
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	err := command.Run()
	if ctx.Err() != nil {
		return -1, out.String(), errOut.String(), fmt.Errorf("%s timed out after %s s", strings.Join(argv, " "),
			jsonvalue.FormatG(timeout.Seconds()))
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return provider.ExitCode(exit.ProcessState), out.String(), errOut.String(), nil
	}
	if err != nil {
		return -1, "", "", err
	}
	return 0, out.String(), errOut.String(), nil
}

// gitOK runs git in repo: its stdout, or an error naming the command and git's own words.
func gitOK(repo string, args ...string) (string, error) {
	code, out, errOut, err := runText(append([]string{"git", "-C", repo}, args...), seconds(bundleGitS), nil)
	if err != nil {
		return "", fmt.Errorf("git %s: %s", args[0], osErrorText(err))
	}
	if code != 0 {
		return "", fmt.Errorf("git %s failed (exit %d): %s", args[0], code,
			orDefault(tail(collapseSpaces(errOut), 300), "no output"))
	}
	return out, nil
}

// bundleRefusal is a coordinator-side refusal of a start whose base cannot travel: nothing was sent or made.
func bundleRefusal(base, commit, why string) error {
	return Fail("--base %s (%s) is not on origin and cannot travel in a bundle: %s. Push it to origin, or start the "+
		"lane on this machine; nothing was started", base, cut(commit, 12), why)
}

// MakeBaseBundle is the bundle a forwarded --wt-branch start's --base travels in (#407); nil when it needs none: no
// --base or an origin/<ref> one (fetched there), no clone at repo (lane start's working directory) with an origin, a
// base that names no commit here, or a commit an origin ref here already contains. Refused, with nothing sent: an
// origin that is no network remote (the start's repository there is matched by it, bundleTargetWhy), a shallow clone,
// unpushed submodule or Git LFS changes, a commit no origin commit precedes, a bundle above BundleMax. The bundle is
// read from git's stdout, never a file, and never more than the bound.
func MakeBaseBundle(repo, branch, base string) (*BaseBundle, error) {
	bundle, commit, why := baseBundle(repo, branch, base)
	if why != "" {
		return nil, bundleRefusal(base, commit, why)
	}
	return bundle, nil
}

// baseBundle is MakeBaseBundle's bundle, or the commit and why it cannot travel (placement keeps such a start here).
func baseBundle(repo, branch, base string) (*BaseBundle, string, string) {
	if base == "" || strings.HasPrefix(base, "origin/") || worktreeNames(branch, &base) != nil {
		return nil, "", ""
	}
	url := GitOrigin(repo)
	if url == "" {
		return nil, "", ""
	}
	commit := commitOf(repo, base)
	if commit == "" {
		return nil, "", ""
	}
	held, err := gitOK(repo, "for-each-ref", "--count=1", "--format=%(refname)", "--contains", commit,
		"refs/remotes/origin/")
	if err != nil {
		return nil, commit, err.Error()
	}
	if strings.TrimSpace(held) != "" {
		return nil, "", ""
	}
	origin := clones.Normalize(url)
	if origin == "" {
		return nil, commit, fmt.Sprintf("this clone's origin %s is no network remote, so the start's repository "+
			"there cannot be matched to it", jsonvalue.Quote(clones.Redact(url)))
	}
	if shallow, err := gitOK(repo, "rev-parse", "--is-shallow-repository"); err != nil {
		return nil, commit, err.Error()
	} else if strings.TrimSpace(shallow) == "true" {
		return nil, commit, "this clone is shallow"
	}
	unpushed := []string{commit, "--not", "--remotes=origin"}
	counted, err := gitOK(repo, append([]string{"rev-list", "--count"}, unpushed...)...)
	if err != nil {
		return nil, commit, err.Error()
	}
	count, _ := strconv.Atoi(strings.TrimSpace(counted))
	if why, err := unpushedContent(repo, commit, unpushed); err != nil {
		return nil, commit, err.Error()
	} else if why != "" {
		return nil, commit, why
	}
	token := tokenHex(8)
	unlock, err := holdRefLock(token) // held past the ref's removal, so a prune never takes it meanwhile
	if err != nil {
		return nil, commit, errText(err)
	}
	defer unlock()
	ref := bundleTmpRefs + token
	if _, err := gitOK(repo, "update-ref", ref, commit, ""); err != nil {
		return nil, commit, err.Error()
	}
	defer runText([]string{"git", "-C", repo, "update-ref", "-d", ref, commit}, seconds(bundleGitS), nil)
	bundleRefMade(repo, ref)
	bound := shared.ConstantInt("mux_lane.bundles.BUNDLE_MAX", BundleMax)
	data, over, err := streamBundle(repo, ref, bound)
	if err != nil {
		return nil, commit, err.Error()
	}
	head, err := ReadBundleHead(data)
	if err == nil && len(head.Prerequisites) == 0 {
		return nil, commit, "no commit of origin precedes it here (a bundle of the whole history would prove no " +
			"relation to the clone there)"
	}
	if over {
		return nil, commit, fmt.Sprintf("its bundle is above the %d-byte bound", bound)
	}
	if err != nil {
		return nil, commit, err.Error()
	}
	return &BaseBundle{Data: data, Commit: commit, Ref: base, Origin: origin, Repo: repo, Commits: count}, "", ""
}

// bundleTimer runs fire after d unless the stop it returns is called first (time.AfterFunc; a seam: a test fires it
// at the stop itself, the last moment a deadline can).
var bundleTimer = func(d time.Duration, fire func()) (stop func() bool) { return time.AfterFunc(d, fire).Stop }

// streamBundle is the bundle of ref (the commits origin lacks) read from `git bundle create -`'s stdout: never on
// disk, never more than bound+1 bytes in memory (over: git was stopped past bound, data is what was read).
func streamBundle(repo, ref string, bound int) ([]byte, bool, error) {
	command := exec.Command("git", "-C", repo, "bundle", "create", "--quiet", "-", ref, "--not", "--remotes=origin")
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // a stop kills its pack-objects too
	var errOut bytes.Buffer
	command.Stderr = &errOut
	pipe, err := command.StdoutPipe()
	if err != nil {
		return nil, false, fmt.Errorf("git bundle: %s", osErrorText(err))
	}
	if err := command.Start(); err != nil {
		return nil, false, fmt.Errorf("git bundle: %s", osErrorText(err))
	}
	command.WaitDelay = 5 * time.Second // a helper that keeps stderr open never holds the wait
	kill := func() { syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	// The deadline bounds the read (git's whole output, to its end) and is off before git is reaped: a stop is only
	// ever sent to an unreaped process, and a deadline that fires once the read ended times nothing out.
	var deadline sync.Mutex
	reading, timedOut := true, false
	stop := bundleTimer(seconds(bundleGitS), func() {
		deadline.Lock()
		defer deadline.Unlock()
		if reading {
			timedOut = true
			kill()
		}
	})
	data, readErr := io.ReadAll(io.LimitReader(pipe, int64(bound)+1))
	deadline.Lock()
	reading = false
	deadline.Unlock()
	stop()
	over := len(data) > bound
	if over && !timedOut {
		kill()
	}
	command.Wait()
	switch {
	case over:
		return data, true, nil
	case timedOut:
		return nil, false, fmt.Errorf("git bundle timed out after %s s", jsonvalue.FormatG(bundleGitS))
	case readErr != nil:
		return nil, false, fmt.Errorf("git bundle: %s", osErrorText(readErr))
	case command.ProcessState.ExitCode() != 0:
		return nil, false, fmt.Errorf("git bundle failed (exit %d): %s", provider.ExitCode(command.ProcessState),
			orDefault(cut(collapseSpaces(errOut.String()), 300), "no output"))
	}
	return data, false, nil
}

// bundleTargetWhy is whether a base bundle may leave for target (#407), asked before it does: `lane locate --start-cwd
// <cwd>` there names the repository the start's --cwd is in by its normalized origin (StartCwdOrigin: --cwd resolved
// as the start resolves it, however it is spelled, and never read as an origin; the sources root is not walked),
// which must be the origin of the clone the bundle comes from, so no commit of another repository travels; and the
// target must speak BundleInterface, so none that would ignore the bundle gets it (a target on 3 refuses the unknown
// --start-cwd and says its interface). Only that path goes out, no commit.
// It is why the bundle may not leave ("" when it may): ForwardStart refuses the start (bundleRefusal), or a placed
// start counts it as created nothing there.
func bundleTargetWhy(target Target, cwd string, bundle *BaseBundle) string {
	refuse := fmt.Sprintf
	command := NewCommand("locate", "--start-cwd", "--json", "--", cwd) // "--": a path is never read as an option there
	command.Interface = startInterface()
	answer, err := Call(target, command, CallOptions{Timeout: ShortS()})
	if err != nil {
		return refuse("%s could not say which repository --cwd %s is (%s)", target.Label, cwd,
			strings.TrimSuffix(errText(err), "."))
	}
	if err := olderTarget(target, answer, "locate"); err != nil {
		return refuse("%s", strings.TrimSuffix(errText(err), "."))
	}
	if theirs, _ := jsonvalue.Int(answer.Trailer.Value("interface")); theirs < BundleInterface {
		return refuse("%s speaks forwarding interface %d, and a start with a base bundle needs %d on both machines: "+
			"sync the mux component on %s (installer/sync install --yes --skip-dependency-install there)",
			target.Label, theirs, BundleInterface, target.Label)
	}
	found, ok := answer.Trailer.Value("checkout").(*jsonvalue.Object)
	there := ""
	if ok {
		there = found.Str("origin")
	}
	if there == "" {
		return refuse("%s could not say which repository --cwd %s is (%s)", target.Label, cwd,
			orDefault(LastError(answer), fmt.Sprintf("exit %d", answer.Code)))
	}
	if there != bundle.Origin {
		return refuse("--cwd %s on %s is a clone of %s, and this bundle would come from %s, a clone of %s: run "+
			"lane start from a checkout of %s", cwd, target.Label, there, bundle.Repo, bundle.Origin, there)
	}
	return ""
}

// unpushedContent is why the commits origin lacks cannot travel in a bundle ("" when they can): a submodule commit or
// a Git LFS file they change (a bundle carries neither the submodule's objects nor LFS content).
func unpushedContent(repo, commit string, unpushed []string) (string, error) {
	raw, err := gitOK(repo, append([]string{"log", "--format=", "--raw", "--no-abbrev", "--no-renames", "-m"},
		unpushed...)...)
	if err != nil {
		return "", err
	}
	for _, line := range splitLines(raw) {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.HasPrefix(fields[0], ":") &&
			(strings.TrimPrefix(fields[0], ":") == "160000" || fields[1] == "160000") {
			return "its commits change a submodule commit (a bundle carries no submodule objects)", nil
		}
	}
	names, err := gitOK(repo, append([]string{"log", "--format=", "--name-only", "-z", "--no-renames", "-m"},
		unpushed...)...)
	if err != nil {
		return "", err
	}
	var paths []string
	seen := map[string]bool{}
	for _, name := range strings.Split(names, "\x00") {
		name = strings.Trim(name, "\n")
		if name != "" && !seen[name] {
			seen[name] = true
			paths = append(paths, name)
		}
	}
	if len(paths) == 0 {
		return "", nil
	}
	code, out, errOut, err := gitInput([]string{"git", "-C", repo, "check-attr", "-z", "--stdin", "--source", commit,
		"filter"}, []byte(strings.Join(paths, "\x00")+"\x00"), seconds(bundleGitS))
	if err != nil {
		return "", fmt.Errorf("git check-attr: %s", osErrorText(err))
	}
	if code != 0 {
		return "", fmt.Errorf("git check-attr failed (exit %d): %s", code,
			orDefault(tail(collapseSpaces(errOut), 300), "no output"))
	}
	fields := strings.Split(out, "\x00")
	for index := 0; index+2 < len(fields); index += 3 {
		if fields[index+2] == "lfs" {
			return fmt.Sprintf("its commits change %s, a Git LFS file (a bundle carries no LFS content)",
				jsonvalue.Quote(fields[index])), nil
		}
	}
	return "", nil
}

// BundleHead is a bundle's header: the commits it needs (prerequisites) and the refs it carries (id, name).
type BundleHead struct {
	Prerequisites []string
	Refs          [][2]string
}

// ReadBundleHead is the header of a v2 or v3 bundle; an error when data is none.
func ReadBundleHead(data []byte) (*BundleHead, error) {
	reader := bufio.NewReader(bytes.NewReader(data[:min(len(data), bundleHeadMax)]))
	signature, err := reader.ReadString('\n')
	if err != nil || (signature != "# v2 git bundle\n" && signature != "# v3 git bundle\n") {
		return nil, errors.New("not a git bundle")
	}
	head := &BundleHead{}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, errors.New("a git bundle without the end of its header")
		}
		line = strings.TrimSuffix(line, "\n")
		switch {
		case line == "":
			return head, nil
		case strings.HasPrefix(line, "@"): // a v3 capability
		case strings.HasPrefix(line, "-"):
			id, _, _ := strings.Cut(line[1:], " ")
			if !commitID.MatchString(id) {
				return nil, fmt.Errorf("a git bundle with a malformed prerequisite %s", jsonvalue.Quote(line))
			}
			head.Prerequisites = append(head.Prerequisites, id)
		default:
			id, name, ok := strings.Cut(line, " ")
			if !ok || !commitID.MatchString(id) || name == "" {
				return nil, fmt.Errorf("a git bundle with a malformed ref line %s", jsonvalue.Quote(line))
			}
			head.Refs = append(head.Refs, [2]string{id, name})
		}
	}
}

// BundleFile is a base bundle as an envelope file.
func BundleFile(bundle *BaseBundle) *jsonvalue.Object {
	return jsonvalue.NewObject("name", "base.bundle", "b64", base64.StdEncoding.EncodeToString(bundle.Data))
}

// ReceiveBaseBundle takes a forwarded start's base bundle into repo, the clone here, before its --base is checked
// (#407): it verifies the bundle (fetching origin once when the clone lacks a commit it needs), fetches its one ref
// into BundleRefs<start nonce> and checks that ref is the --base commit. Every refusal comes before anything is made
// here, and the private ref goes on any refusal; release (idempotent) removes it once the worktree's branch holds the
// commit (or the start failed), and a ref a killed attempt of this start left. No bundle: nothing to do.
func ReceiveBaseBundle(repo string, envelope *Envelope, args *StartArgs) (func(), error) {
	none := func() {}
	value, given := envelope.Start.Get("base_bundle")
	if !given || value == nil {
		return none, nil
	}
	spec, ok := value.(*jsonvalue.Object)
	if !ok {
		spec = jsonvalue.NewObject()
	}
	index, isIndex := jsonvalue.Int(spec.Value("file"))
	commit, _ := spec.Value("commit").(string)
	origin, _ := spec.Value("origin").(string)
	named := orDefault(textOf(spec.Value("ref")), commit)
	nonce := textOf(envelope.Start.Value("nonce"))
	if !ok || !isIndex || index < 0 || int(index) >= len(envelope.Paths) || !commitID.MatchString(commit) ||
		origin == "" || !noncePattern.MatchString(nonce) {
		return none, Fail("the forwarded start carries a malformed base bundle; nothing was created")
	}
	refuse := func(format string, values ...any) error {
		return Fail("--base %s (%s): %s; nothing was created", named, cut(commit, 12), fmt.Sprintf(format, values...))
	}
	if envelope.Interface < BundleInterface {
		return none, refuse("a base bundle needs forwarding interface %d on both machines, and %s sent it at %d: "+
			"sync the mux component there", BundleInterface, envelope.Machine(), envelope.Interface)
	}
	if args.WtBranch == "" || args.Base == nil || *args.Base != commit {
		return none, refuse("a base bundle comes only with --wt-branch and --base naming its commit")
	}
	if here := clones.Normalize(GitOrigin(repo)); here != origin {
		return none, refuse("its bundle comes from a clone of %s, and %s has origin %s: run lane start from a "+
			"checkout of this repository", jsonvalue.Quote(origin), repo, jsonvalue.Quote(orDefault(here, "none")))
	}
	bound := shared.ConstantInt("mux_lane.bundles.BUNDLE_MAX", BundleMax)
	path := envelope.Paths[index]
	data, err := readBounded(path, bound)
	if err != nil {
		return none, refuse("%s", err.Error())
	}
	head, err := ReadBundleHead(data)
	if err != nil {
		return none, refuse("%s", err.Error())
	}
	if len(head.Refs) != 1 || head.Refs[0][0] != commit {
		return none, refuse("its bundle does not carry that commit")
	}
	if name := head.Refs[0][1]; !strings.HasPrefix(name, "refs/") || strings.ContainsAny(name, ":+*^~?[\\ ") {
		return none, refuse("its bundle names the ref %s", jsonvalue.Quote(name)) // never a refspec of its own
	}
	if len(head.Prerequisites) == 0 {
		return none, refuse("its bundle needs no commit of this clone, so nothing ties it to this repository")
	}
	ref := BundleRefs + nonce
	// Its lock is held until the ref is removed (release), so a prune never removes it while this start uses it.
	unlock, err := holdRefLock(nonce)
	if err != nil {
		return none, refuse("%s", errText(err))
	}
	handed := false
	defer func() {
		if !handed {
			unlock()
		}
	}()
	var once sync.Once
	release := func() {
		once.Do(func() {
			runText([]string{"git", "-C", repo, "update-ref", "-d", ref}, seconds(bundleGitS), nil)
			unlock()
		})
	}
	if commitOf(repo, commit) == commit {
		handed = true
		return release, nil // already here (a pushed commit fetched since, or a start retried: its ref goes too)
	}
	// A branch there at another commit is refused now, before the bundle is unpacked (ForwardedBase's own refusal).
	if err := branchAt(repo, args.WtBranch, named, commit); err != nil {
		return none, err
	}
	// A new branch origin already has takes no other base: refused now too, before the bundle is unpacked
	// (ForwardedBase's own refusal).
	if !showRef(repo, "refs/heads/"+args.WtBranch) {
		if err := onOriginAlready(repo, args.WtBranch, named); err != nil {
			return none, err
		}
	}
	if shallow, err := gitOK(repo, "rev-parse", "--is-shallow-repository"); err != nil {
		return none, refuse("%s", err.Error())
	} else if strings.TrimSpace(shallow) == "true" {
		return none, refuse("%s is a shallow clone", repo)
	}
	// This clone's origin refs may lag the coordinator's: one fetch of origin when a commit the bundle needs is not
	// here (asked of the object store, never of git's wording), or when verification says so in full.
	fetched, failed := false, ""
	fetch := func() {
		fetched = true
		code, _, errOut, timedOut, err := runGroup([]string{"git", "-C", repo, "fetch", "--quiet", "--no-tags",
			"--no-recurse-submodules", "origin"}, seconds(originFetchS),
			append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"), false)
		switch {
		case err != nil:
			failed = osErrorText(err)
		case timedOut:
			failed = fmt.Sprintf("timed out after %s s", jsonvalue.FormatG(originFetchS))
		case code != 0:
			failed = fmt.Sprintf("exit %d: %s", code, orDefault(cut(collapseSpaces(errOut), 300), "no output"))
		}
	}
	verify := func() (bool, string, error) {
		code, _, errOut, err := runText([]string{"git", "-C", repo, "bundle", "verify", path},
			seconds(bundleGitS), append(os.Environ(), "LC_ALL=C"))
		if err != nil {
			return false, "", err
		}
		return code == 0, orDefault(strings.TrimSpace(errOut), fmt.Sprintf("exit %d", code)), nil
	}
	if missing, err := lacksCommits(repo, head.Prerequisites); err != nil {
		return none, refuse("%s", err.Error())
	} else if missing {
		fetch()
	}
	valid, why, err := verify()
	if err == nil && !valid && !fetched && strings.Contains(why, "lacks these prerequisite commits") {
		fetch()
		valid, why, err = verify()
	}
	if err != nil {
		return none, refuse("git bundle verify: %s", osErrorText(err))
	}
	if !valid {
		why = cut(collapseSpaces(why), 300)
		if failed != "" {
			why += "; git fetch origin here failed (" + failed + ")"
		}
		return none, refuse("its bundle fails verification here (%s)", why)
	}
	if _, err := gitOK(repo, "fetch", "--quiet", "--no-tags", "--no-prune", "--no-write-fetch-head",
		"--no-recurse-submodules", path, head.Refs[0][1]+":"+ref); err != nil {
		release()
		return none, refuse("%s", err.Error())
	}
	if commitOf(repo, ref) != commit {
		release()
		return none, refuse("its bundle's ref is not that commit here")
	}
	fmt.Fprintf(stdout, "base %s (%s) received in a bundle into %s\n", named, cut(commit, 12), ref)
	handed = true
	return release, nil
}

// readBounded is the file at path, refused above bound bytes (never more than bound+1 read).
func readBounded(path string, bound int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New(osErrorText(err))
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(bound)+1))
	if err != nil {
		return nil, errors.New(osErrorText(err))
	}
	if len(data) > bound {
		return nil, fmt.Errorf("its bundle is above the %d-byte bound", bound)
	}
	return data, nil
}

// lacksCommits is whether any of ids is no commit in repo's object store (one `git cat-file --batch-check`).
func lacksCommits(repo string, ids []string) (bool, error) {
	code, out, errOut, err := gitInput([]string{"git", "-C", repo, "cat-file", "--batch-check=%(objectname) %(objecttype)"},
		[]byte(strings.Join(ids, "\n")+"\n"), seconds(bundleGitS))
	if err != nil {
		return false, fmt.Errorf("git cat-file: %s", osErrorText(err))
	}
	if code != 0 {
		return false, fmt.Errorf("git cat-file failed (exit %d): %s", code,
			orDefault(cut(collapseSpaces(errOut), 300), "no output"))
	}
	lines := splitLines(out)
	if len(lines) != len(ids) {
		return true, nil
	}
	for index, line := range lines {
		if line != ids[index]+" commit" {
			return true, nil
		}
	}
	return false, nil
}
