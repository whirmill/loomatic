package wtenv

// wt-env push and status (#411, delivery 2), this machine's side: the real wt-env against a fake `lane` (this test
// binary run as lane) that serves the request it reads on stdin with the real target side, envfiles.Serve, in a
// "peer" clone under its own sources root and home. The forwarding channel itself is lane's
// (tools/loomux/internal/lane/envfiles_test.go). The fake logs its words and the paths it was sent, never a value.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/clones"
	"github.com/whirmill/loomatic/internal/envfiles"
	"github.com/whirmill/loomatic/tests/gokit"
)

// fakeLane is `lane env-files --machine=M`: it logs its words and the request's op and paths to $FAKE_LANE_LOG, finds
// the origin's one clone under $FAKE_PEER_SOURCES and serves the request there with $FAKE_PEER_HOME.
func fakeLane(argv []string) int {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 70
	}
	request := &envfiles.Request{}
	if err := json.Unmarshal(data, request); err != nil {
		fmt.Fprintln(os.Stderr, "lane env-files: no request on stdin")
		return 2
	}
	var paths []string
	for _, file := range request.Files {
		paths = append(paths, file.Path)
	}
	log, err := os.OpenFile(os.Getenv("FAKE_LANE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 70
	}
	fmt.Fprintf(log, "%s\t%s\t%s\n", strings.Join(argv, "\x1f"), request.Op, strings.Join(paths, ","))
	log.Close()
	if answer := os.Getenv("FAKE_LANE_ANSWER"); answer != "" { // a crafted target's answer
		fmt.Println(strings.ReplaceAll(answer, "OP", request.Op))
		return 1
	}
	found, err := clones.Locate(os.Getenv("FAKE_PEER_SOURCES"), request.Origin)
	if err != nil || len(found) != 1 {
		fmt.Fprintf(os.Stderr, "lane env-files: no clone of %s there (%v)\n", request.Origin, err)
		return 1
	}
	git := func(dir string, args ...string) (string, int, error) {
		command := exec.Command("git", args...)
		command.Dir = dir
		out, err := command.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode(), nil
		}
		return string(out), 0, err
	}
	response, err := envfiles.Serve(git, found[0], os.Getenv("FAKE_PEER_HOME"), request,
		time.Date(2026, 12, 22, 18, 30, 0, 0, time.UTC))
	if err != nil {
		fmt.Fprintln(os.Stderr, "lane env-files:", err)
		return 1
	}
	encoded, _ := json.Marshal(response)
	os.Stdout.Write(append(encoded, '\n'))
	if request.Op == envfiles.OpPush && response.Held() {
		return 1
	}
	return 0
}

type peer struct {
	clone, home, log, bin string
}

// withPeer gives the fixture a fake lane on PATH and box2's clone of github.com/acme/widget (the primary's ignore
// rules and an apps/web directory) under the peer's own sources root and home.
func (f *fixture) withPeer() *peer {
	f.t.Helper()
	base := filepath.Dir(f.home)
	p := &peer{clone: filepath.Join(base, "peer-src", "acme", "widget"), home: filepath.Join(base, "peer-home"),
		log: filepath.Join(base, "lane.log"), bin: filepath.Join(base, "bin")}
	for _, dir := range []string{p.home, p.bin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			f.t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(p.bin, "lane")); err != nil {
		f.t.Fatal(err)
	}
	run(f.t, f.env, base, "init", "-q", "-b", "main", p.clone)
	run(f.t, f.env, p.clone, "remote", "add", "origin", "https://github.com/Acme/widget")
	f.write(p.clone, ".gitignore", ".env\n.env.*\n*.env\n!.env.shared\n!.env.example\n")
	f.write(p.clone, "apps/web/README", "web\n")
	f.env = gokit.With(f.env, "PATH="+gokit.SystemPath(p.bin), "SOURCES_ROOT=", "GIT_ALLOW_PROTOCOL=file",
		"FAKE_LANE_LOG="+p.log, "FAKE_PEER_SOURCES="+filepath.Join(base, "peer-src"), "FAKE_PEER_HOME="+p.home)
	return p
}

// sent are the fake lane's calls: its words, the op and the paths.
func (p *peer) calls(t *testing.T) [][3]string {
	t.Helper()
	data, _ := os.ReadFile(p.log)
	var found [][3]string
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if parts := strings.Split(line, "\t"); len(parts) == 3 {
			found = append(found, [3]string{parts[0], parts[1], parts[2]})
		}
	}
	return found
}

// noSentinelUnder fails when a file under root other than allowed holds the sentinel.
func noSentinelUnder(t *testing.T, root string, allowed ...string) {
	t.Helper()
	filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil
		}
		if data, _ := os.ReadFile(name); bytes.Contains(data, []byte(sentinel)) && !slices.Contains(allowed, name) {
			t.Errorf("the sentinel value is in %s", name)
		}
		return nil
	})
}

// Acceptance (#411 d2): push sends only the selected files (never a template, staging or production file), to lane
// on stdin (its words are only `env-files --machine=box2`), and they land byte for byte at 0600 in the clone of the
// same normalized origin there; the value is in no output, log or state here.
func TestPushSendsOnlyTheSelectedFilesThroughLaneStdin(t *testing.T) {
	f := setUp(t)
	p := f.withPeer()
	selected := f.primaryFiles()
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2"), 0)
	for rel, text := range selected {
		name := filepath.Join(p.clone, filepath.FromSlash(rel))
		info, err := os.Stat(name)
		if err != nil || f.read(p.clone, rel) != text || info.Mode().Perm() != 0o600 {
			t.Errorf("%s there: %v", rel, err)
		}
	}
	calls := p.calls(t)
	if len(calls) != 1 || calls[0][0] != "env-files\x1f--machine=box2" || calls[0][1] != envfiles.OpPush ||
		calls[0][2] != ".env,.env.local,app.env,apps/web/.env" {
		t.Fatalf("lane calls %q", calls)
	}
	for _, line := range []string{"leaving out .env.Staging: it names staging or production",
		"leaving out .env.production", "leaving out api.prod.env", "sent .env to box2:" + p.clone + " (3 keys)",
		"sent apps/web/.env to box2:" + p.clone} {
		if !strings.Contains(f.stdout, line) {
			t.Errorf("no %q in:\n%s", line, f.stdout)
		}
	}
	for _, rel := range []string{".env.production", ".env.Staging", "api.prod.env", ".env.sample", ".env.shared",
		".env.tracked", ".env.example"} {
		if exists(filepath.Join(p.clone, rel)) {
			t.Errorf("%s was sent", rel)
		}
	}
	if strings.Contains(f.stdout+f.stderr, sentinel) {
		t.Fatalf("a value was printed:\n%s%s", f.stdout, f.stderr)
	}
	noSentinelUnder(t, f.home)
	noSentinelUnder(t, p.home)
	if data, _ := os.ReadFile(p.log); bytes.Contains(data, []byte(sentinel)) {
		t.Fatal("a value reached lane's words")
	}
}

// Acceptance (#411 d2): a file that differs there is kept unless --overwrite (exit 1, key names only); with it, a
// backup is kept there and the changed key names are listed.
func TestPushKeepsADifferingFileThereUnlessOverwrite(t *testing.T) {
	f := setUp(t)
	p := f.withPeer()
	f.primaryFiles()
	theirs := "DATABASE_URL=postgres://there\nAPI_TOKEN=there-" + sentinel + "\nTHERE_ONLY=1\n"
	f.write(p.clone, ".env", theirs)
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2"), ExitFail)
	if !strings.Contains(f.stdout, ".env: differs in box2:"+p.clone+", not overwritten (--overwrite replaces it, "+
		"keeping a backup there); keys only here: DEBUG; keys only there: THERE_ONLY; changed keys: DATABASE_URL, API_TOKEN") {
		t.Fatalf("stdout: %s", f.stdout)
	}
	if f.read(p.clone, ".env") != theirs || !exists(filepath.Join(p.clone, ".env.local")) {
		t.Fatal("the differing file was overwritten, or the others were not sent")
	}
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2", "--overwrite"), 0)
	backup := filepath.Join(p.home, ".local/state/loomatic/wt-env/backups/github.com%2Facme%2Fwidget/20261222T183000Z/.env")
	if !strings.Contains(f.stdout, "replaced .env in box2:"+p.clone+"; keys only here: DEBUG; keys only there: "+
		"THERE_ONLY; changed keys: DATABASE_URL, API_TOKEN; its earlier bytes are kept there in "+backup) {
		t.Fatalf("stdout: %s", f.stdout)
	}
	if f.read(p.clone, ".env") == theirs || f.read(filepath.Dir(backup), ".env") != theirs {
		t.Fatal("not replaced, or no backup of the earlier bytes")
	}
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2", "--json"), 0)
	if strings.Contains(f.stdout+f.stderr, sentinel) || !strings.Contains(f.stdout, `"state": "same"`) {
		t.Fatalf("stdout: %s", f.stdout)
	}
	jsonOnly(t, f.stdout)
}

// jsonOnly fails unless stdout is one JSON object and nothing else (review finding 3).
func jsonOnly(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(stdout), &value); err != nil {
		t.Fatalf("stdout is not only JSON (%v):\n%s", err, stdout)
	}
	return value
}

// --json prints only JSON on stdout (review finding 3): the files left out (staging, production) and a checkout with
// nothing to send are said on stderr.
func TestPushAndStatusJSONIsOnlyJSON(t *testing.T) {
	f := setUp(t)
	f.withPeer()
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2", "--json"), 0)
	if results := jsonOnly(t, f.stdout)["results"]; results == nil || len(results.([]any)) != 0 {
		t.Fatalf("results: %v", results)
	}
	if !strings.Contains(f.stderr, "nothing to send from "+f.primary) {
		t.Fatalf("stderr: %s", f.stderr)
	}
	f.primaryFiles()
	for _, op := range []string{"push", "status"} {
		f.wtenv(f.tree, op, "--machine", "box2", "--json")
		jsonOnly(t, f.stdout)
		if !strings.Contains(f.stderr, "leaving out .env.production: it names staging or production") {
			t.Fatalf("%s stderr: %s", op, f.stderr)
		}
	}
}

// A file above the bound is refused before lane runs: nothing is sent.
func TestPushRefusesAFileAboveTheBound(t *testing.T) {
	f := setUp(t)
	p := f.withPeer()
	f.write(f.primary, ".env", strings.Repeat("A", envfiles.MaxFile+1))
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2"), ExitFail)
	if !strings.Contains(f.stderr, ".env is above the 1048576-byte bound of a .env file; nothing was sent") ||
		len(p.calls(t)) != 0 {
		t.Fatalf("stderr: %s", f.stderr)
	}
}

// A target's answer is printed with its control characters escaped: a crafted path, clone, backup or reason never
// drives this terminal (review hardening note 1).
func TestPushAndStatusEscapeControlCharactersFromTheTarget(t *testing.T) {
	f := setUp(t)
	f.withPeer()
	f.primaryFiles()
	evil := `\u001b]0;pwn\u0007\u001b[2J` // JSON escapes: the decoded strings hold the control characters
	answer := `{"op": "OP", "origin": "github.com/acme/widget", "clone": "/x` + evil + `", "files": [` +
		`{"path": ".env` + evil + `", "state": "refused", "reason": "r` + evil + `"},` +
		`{"path": "a.env", "state": "replaced", "backup": "/b` + evil + `", "changed_keys": ["K` + evil + `"]}]}`
	f.env = gokit.With(f.env, "FAKE_LANE_ANSWER="+answer)
	for _, op := range []string{"push", "status"} {
		f.wtenv(f.tree, op, "--machine", "box2")
		if strings.ContainsAny(f.stdout+f.stderr, "\x1b\x07") || !strings.Contains(f.stdout, `\x1b]0;pwn\a`) {
			t.Fatalf("%s printed a control character:\n%q", op, f.stdout+f.stderr)
		}
	}
}

// Acceptance (#411 d2): status says per file same, differs (key names), missing there or missing here, compared
// without revealing values: no value, no digest in its output; exit 3 when anything differs, 0 when all is the same.
func TestStatusComparesPerFileWithoutValues(t *testing.T) {
	f := setUp(t)
	p := f.withPeer()
	f.primaryFiles()
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2"), 0)
	f.expect(f.wtenv(f.tree, "status", "--machine", "box2"), 0)
	f.write(p.clone, "app.env", "APP_MODE=there-"+sentinel+"\nTHERE_ONLY=1\n")
	if err := os.Remove(filepath.Join(p.clone, ".env.local")); err != nil {
		t.Fatal(err)
	}
	f.write(p.clone, "there.env", "THERE_KEY="+sentinel+"\n")
	f.write(p.clone, ".env.production", "PROD="+sentinel+"\n")
	f.expect(f.wtenv(f.tree, "status", "--machine", "box2"), ExitDiffers)
	where := "box2:" + p.clone
	for _, line := range []string{".env: same in " + where, "app.env: differs in " + where +
		"; keys only there: THERE_ONLY; changed keys: APP_MODE", ".env.local: missing in " + where,
		"there.env: missing here, present in " + where + "; keys there: THERE_KEY"} {
		if !strings.Contains(f.stdout, line) {
			t.Errorf("no %q in:\n%s", line, f.stdout)
		}
	}
	if strings.Contains(f.stdout, ".env.production") && !strings.Contains(f.stdout, "leaving out .env.production") {
		t.Errorf("a production file was compared:\n%s", f.stdout)
	}
	text := f.stdout + f.stderr
	f.expect(f.wtenv(f.tree, "status", "--machine", "box2", "--json"), ExitDiffers)
	text += f.stdout + f.stderr
	if strings.Contains(text, sentinel) || regexp.MustCompile(`[0-9a-f]{32,}`).MatchString(text) {
		t.Fatalf("a value or a digest was printed:\n%s", text)
	}
	if !strings.Contains(f.stdout, `"state": "missing_here"`) {
		t.Fatalf("json: %s", f.stdout)
	}
	jsonOnly(t, f.stdout)
	calls := p.calls(t)
	if last := calls[len(calls)-1]; last[1] != envfiles.OpStatus || last[2] != ".env,.env.local,app.env,apps/web/.env" {
		t.Fatalf("status call %q", last)
	}
	noSentinelUnder(t, f.home)
}

// push names a repository by origin (its one clone under SOURCES_ROOT here) or by a checkout's path; an unknown origin
// and a URL's credentials are refused before lane is run, the credentials never printed; without lane, nothing is
// sent.
func TestPushNamesARepositoryByOriginOrPathAndRefusesTheRest(t *testing.T) {
	f := setUp(t)
	p := f.withPeer()
	f.primaryFiles()
	base := filepath.Dir(f.home)
	f.env = gokit.With(f.env, "SOURCES_ROOT="+filepath.Join(base))
	f.expect(f.wtenv(base, "push", "--machine", "box2", "git@github.com:acme/widget.git"), 0)
	if !exists(filepath.Join(p.clone, ".env")) {
		t.Fatal("not sent by origin")
	}
	if err := os.Remove(filepath.Join(p.clone, ".env")); err != nil {
		t.Fatal(err)
	}
	f.expect(f.wtenv(base, "push", "--machine", "box2", f.tree), 0)
	if !exists(filepath.Join(p.clone, ".env")) {
		t.Fatal("not sent by a worktree's path (its primary checkout's files)")
	}
	before := len(p.calls(t))
	f.expect(f.wtenv(base, "push", "--machine", "box2", "github.com/acme/none"), ExitFail)
	if !strings.Contains(f.stderr, "0 clones of github.com/acme/none under "+base+" here") {
		t.Fatalf("stderr: %s", f.stderr)
	}
	for _, url := range []string{"https://me:tok3n-SECRET@github.com/acme/none", "https://me:tok3n-SECRET@-host/acme/none"} {
		f.expect(f.wtenv(base, "push", "--machine", "box2", url), ExitFail)
		if strings.Contains(f.stdout+f.stderr, "tok3n-SECRET") {
			t.Fatalf("credentials printed: %s", f.stderr)
		}
	}
	if !strings.Contains(f.stderr, `"https://<redacted>@-host/acme/none" is no network origin`) {
		t.Fatalf("stderr: %s", f.stderr)
	}
	if len(p.calls(t)) != before {
		t.Fatal("lane was run for a refused origin")
	}
	f.env = gokit.With(f.env, "PATH="+gokit.SystemPath())
	if err := os.Remove(filepath.Join(p.clone, ".env")); err != nil {
		t.Fatal(err)
	}
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2"), ExitFail)
	if !strings.Contains(f.stderr, "lane is not on PATH") || exists(filepath.Join(p.clone, ".env")) {
		t.Fatalf("stderr: %s", f.stderr)
	}
	if code := f.wtenv(f.tree, "push"); code != ExitUsage {
		t.Fatalf("push without --machine: exit %d", code)
	}
}

// A machine-local insteadOf (a forge host rewritten to an SSH alias) never changes the origin a push names: the
// target's clone locator reads the raw remote.origin.url too.
func TestPushNamesTheOriginItsCheckoutRecordsNotItsInsteadOfRewrite(t *testing.T) {
	f := setUp(t)
	p := f.withPeer()
	f.primaryFiles()
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[url \"git@github-work:\"]\n\tinsteadOf = git@github.com:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.env = gokit.With(f.env, "GIT_CONFIG_GLOBAL="+global)
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2"), 0)
	if !exists(filepath.Join(p.clone, ".env")) {
		t.Fatalf("not sent: %s", f.stderr)
	}
}

// Acceptance (#443): a push from a GitLab subgroup's checkout lands in its clone there, at the origin's depth under the
// target's sources root (its group directory named otherwise), found by the clone locator.
func TestPushReachesASubgroupCloneThere(t *testing.T) {
	f := setUp(t)
	p := f.withPeer()
	selected := f.primaryFiles()
	const url = "git@gitlab.com:acme/team/widget.git"
	run(t, f.env, f.primary, "remote", "set-url", "origin", url)
	clone := filepath.Join(filepath.Dir(p.clone), "..", "acme-dir", "team", "widget")
	run(t, f.env, filepath.Dir(f.home), "init", "-q", "-b", "main", clone)
	run(t, f.env, clone, "remote", "add", "origin", "https://gitlab.com/acme/team/widget")
	f.write(clone, ".gitignore", ".env\n.env.*\n*.env\n")
	f.write(clone, "apps/web/README", "web\n")
	f.expect(f.wtenv(f.tree, "push", "--machine", "box2"), 0)
	if got := f.read(clone, ".env"); got != selected[".env"] {
		t.Fatalf("not sent to the subgroup clone: %q %s", got, f.stderr)
	}
	if exists(filepath.Join(p.clone, ".env")) {
		t.Fatal("sent to the clone of another origin")
	}
}
