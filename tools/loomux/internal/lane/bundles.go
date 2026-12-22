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
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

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

var commitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// BaseBundle is a forwarded start's base in a bundle: the bundle, the commit, the --base it was named by and the
// coordinator clone's origin.
type BaseBundle struct {
	Data                []byte
	Commit, Ref, Origin string
	Commits             int
}

// originKey is the origin a clone's remote.origin.url names: host/owner/repo for a network remote, else the URL as is.
func originKey(url string) string {
	return orDefault(shared.NormalizeRemote(url), strings.TrimSpace(url))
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
// base that names no commit here, or a commit an origin ref here already contains. Refused, with nothing sent: a
// shallow clone, unpushed submodule or Git LFS changes, a commit no origin commit precedes, a bundle above BundleMax.
func MakeBaseBundle(repo, branch, base string) (*BaseBundle, error) {
	if base == "" || strings.HasPrefix(base, "origin/") || worktreeNames(branch, &base) != nil {
		return nil, nil
	}
	origin := GitOrigin(repo)
	if origin == "" {
		return nil, nil
	}
	commit := commitOf(repo, base)
	if commit == "" {
		return nil, nil
	}
	held, err := gitOK(repo, "for-each-ref", "--count=1", "--format=%(refname)", "--contains", commit,
		"refs/remotes/origin/")
	if err != nil {
		return nil, bundleRefusal(base, commit, err.Error())
	}
	if strings.TrimSpace(held) != "" {
		return nil, nil
	}
	if shallow, err := gitOK(repo, "rev-parse", "--is-shallow-repository"); err != nil {
		return nil, bundleRefusal(base, commit, err.Error())
	} else if strings.TrimSpace(shallow) == "true" {
		return nil, bundleRefusal(base, commit, "this clone is shallow")
	}
	unpushed := []string{commit, "--not", "--remotes=origin"}
	counted, err := gitOK(repo, append([]string{"rev-list", "--count"}, unpushed...)...)
	if err != nil {
		return nil, bundleRefusal(base, commit, err.Error())
	}
	count, _ := strconv.Atoi(strings.TrimSpace(counted))
	if why, err := unpushedContent(repo, commit, unpushed); err != nil {
		return nil, bundleRefusal(base, commit, err.Error())
	} else if why != "" {
		return nil, bundleRefusal(base, commit, why)
	}
	ref := bundleTmpRefs + tokenHex(8)
	if _, err := gitOK(repo, "update-ref", ref, commit, ""); err != nil {
		return nil, bundleRefusal(base, commit, err.Error())
	}
	defer runText([]string{"git", "-C", repo, "update-ref", "-d", ref, commit}, seconds(bundleGitS), nil)
	scratch, err := os.CreateTemp("", "lane-base-*.bundle")
	if err != nil {
		return nil, bundleRefusal(base, commit, osErrorText(err))
	}
	scratch.Close()
	defer os.Remove(scratch.Name())
	if _, err := gitOK(repo, "bundle", "create", "--quiet", scratch.Name(), ref, "--not", "--remotes=origin"); err != nil {
		return nil, bundleRefusal(base, commit, err.Error())
	}
	data, err := os.ReadFile(scratch.Name())
	if err != nil {
		return nil, bundleRefusal(base, commit, osErrorText(err))
	}
	head, err := ReadBundleHead(data)
	if err != nil {
		return nil, bundleRefusal(base, commit, err.Error())
	}
	if len(head.Prerequisites) == 0 {
		return nil, bundleRefusal(base, commit, "no commit of origin precedes it here (a bundle of the whole history "+
			"would prove no relation to the clone there)")
	}
	if bound := shared.ConstantInt("mux_lane.bundles.BUNDLE_MAX", BundleMax); len(data) > bound {
		return nil, bundleRefusal(base, commit, fmt.Sprintf("its bundle is %d bytes, above the %d-byte bound",
			len(data), bound))
	}
	return &BaseBundle{Data: data, Commit: commit, Ref: base, Origin: originKey(origin), Commits: count}, nil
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
// here, and the private ref goes on any refusal; release removes it once the worktree's branch holds the commit (or
// the start failed). No bundle: nothing to do.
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
	if args.WtBranch == "" || args.Base == nil || *args.Base != commit {
		return none, refuse("a base bundle comes only with --wt-branch and --base naming its commit")
	}
	if here := originKey(GitOrigin(repo)); here != origin {
		return none, refuse("its bundle comes from a clone of %s, and %s has origin %s: run lane start from a "+
			"checkout of this repository", jsonvalue.Quote(origin), repo, jsonvalue.Quote(orDefault(here, "none")))
	}
	path := envelope.Paths[index]
	data, err := os.ReadFile(path)
	if err != nil {
		return none, refuse("%s", osErrorText(err))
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
	if commitOf(repo, commit) == commit {
		return none, nil // already here (a pushed commit fetched since, or a start retried)
	}
	if shallow, err := gitOK(repo, "rev-parse", "--is-shallow-repository"); err != nil {
		return none, refuse("%s", err.Error())
	} else if strings.TrimSpace(shallow) == "true" {
		return none, refuse("%s is a shallow clone", repo)
	}
	verify := func() (bool, string) {
		code, _, errOut, err := runText([]string{"git", "-C", repo, "bundle", "verify", path},
			seconds(bundleGitS), append(os.Environ(), "LC_ALL=C"))
		if err != nil {
			return false, osErrorText(err)
		}
		return code == 0, orDefault(tail(collapseSpaces(errOut), 300), fmt.Sprintf("exit %d", code))
	}
	valid, why := verify()
	if !valid && strings.Contains(why, "lacks these prerequisite commits") && GitOrigin(repo) != "" {
		// This clone's origin refs may lag the coordinator's: one fetch of origin, then verify again.
		fetchEnv := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
		runGroup([]string{"git", "-C", repo, "fetch", "--quiet", "--no-tags", "origin"}, seconds(originFetchS),
			fetchEnv, false)
		valid, why = verify()
	}
	if !valid {
		return none, refuse("its bundle fails verification here (%s)", why)
	}
	ref := BundleRefs + nonce
	release := func() {
		runText([]string{"git", "-C", repo, "update-ref", "-d", ref}, seconds(bundleGitS), nil)
	}
	if _, err := gitOK(repo, "fetch", "--quiet", "--no-tags", "--no-prune", "--no-write-fetch-head", path,
		head.Refs[0][1]+":"+ref); err != nil {
		release()
		return none, refuse("%s", err.Error())
	}
	if commitOf(repo, ref) != commit {
		release()
		return none, refuse("its bundle's ref is not that commit here")
	}
	fmt.Fprintf(stdout, "base %s (%s) received in a bundle into %s\n", named, cut(commit, 12), ref)
	return release, nil
}
