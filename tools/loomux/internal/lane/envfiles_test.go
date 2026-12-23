package lane

// `lane env-files` (#411, delivery 2), wt-env push and status's transport, on the Herdr forwarding fixture: box2 (its
// own home, so its own ~/Sources) reached through the ssh and zsh fakes. A sentinel value is planted in every file
// sent; it must reach no command line, output, log or state, only the clone's file there and a push's backup there.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/envfiles"
)

const envSentinel = "l4ne-ENV-SENTINEL-31c8"

// envFiles runs `lane env-files --machine box2` with request on stdin.
func (f *forward) envFiles(request *envfiles.Request, extra ...string) laneRun {
	f.t.Helper()
	payload, err := json.Marshal(request)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, file := range request.Files {
		if len(file.Data) > 0 { // how the bytes travel in the envelope: never anywhere either
			envEncoded[f.t] = append(envEncoded[f.t], base64.StdEncoding.EncodeToString(file.Data))
		}
	}
	return runInput(f.t, f.laneBin, []string{"env-files", "--machine=box2"},
		f.env(append([]string{"SOURCES_ROOT=", "GIT_ALLOW_PROTOCOL=file"}, extra...)...), string(payload))
}

// peerClone is box2's clone of example-repo with its env files ignored and an apps/web directory.
func (f *forward) peerClone() string {
	clone := gitRepo(f.t, f.peerHome+"/Sources/example-user/example-repo", exampleOrigin)
	os.WriteFile(clone+"/.gitignore", []byte(".env\n.env.*\n*.env\n"), 0o644)
	os.MkdirAll(clone+"/apps/web", 0o755)
	return clone
}

// envEncoded are the base64 forms of the bytes a test sent (the envelope's), by test.
var envEncoded = map[*testing.T][]string{}

// sentinelOnlyIn fails unless every file under the fixture holding the sentinel is one of allowed, and no file holds
// a sent file's base64 form (the envelope's); the forwarded commands' scratch directories there are gone.
func (f *forward) sentinelOnlyIn(allowed ...string) {
	f.t.Helper()
	filepath.WalkDir(f.base, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil
		}
		data, _ := os.ReadFile(name)
		if bytes.Contains(data, []byte(envSentinel)) && !slices.Contains(allowed, name) {
			f.t.Errorf("the sentinel value is in %s", name)
		}
		for _, encoded := range envEncoded[f.t] {
			if bytes.Contains(data, []byte(encoded)) {
				f.t.Errorf("a sent file's encoded bytes are in %s", name)
			}
		}
		return nil
	})
	if entries, _ := os.ReadDir(filepath.Join(filepath.Dir(f.peer), "lane", ".forwarded")); len(entries) != 0 {
		f.t.Errorf("a forwarded command's scratch is left there: %v", entries)
	}
}

func envAnswer(t *testing.T, run laneRun) *envfiles.Response {
	t.Helper()
	response := &envfiles.Response{}
	if err := json.Unmarshal([]byte(run.stdout), response); err != nil {
		t.Fatalf("no answer: %v %+v", err, run)
	}
	return response
}

func envOutcomes(response *envfiles.Response) map[string]envfiles.Outcome {
	found := map[string]envfiles.Outcome{}
	for _, file := range response.Files {
		found[file.Path] = file
	}
	return found
}

func pushRequest(overwrite bool, files map[string]string) *envfiles.Request {
	request := &envfiles.Request{Op: envfiles.OpPush, Origin: "github.com/example-user/example-repo", Overwrite: overwrite}
	for rel, text := range files {
		request.Files = append(request.Files, envfiles.Outgoing{Path: rel, Data: []byte(text)})
	}
	return request
}

// A push crosses the forwarding channel on stdin only, reaches the clone of the same origin there (found by the
// clone locator, whatever its directory's name), writes byte for byte at 0600 and refuses a template, a production
// file and an escaping path there; the value reaches no command line, output, log or state.
func TestEnvFilesPushWritesThereThroughTheForwardingChannelOnly(t *testing.T) {
	f := newForward(t)
	clone := f.peerClone()
	gitRepo(t, f.peerHome+"/Sources/example-user/other", "git@github.com:example-user/other.git")
	files := map[string]string{
		".env":            "API_TOKEN=" + envSentinel + "\r\nexport DEBUG=1",
		"apps/web/.env":   "WEB=" + envSentinel + "\n",
		".env.example":    "T=" + envSentinel + "\n",
		".env.production": "P=" + envSentinel + "\n",
		"../escape.env":   "E=" + envSentinel + "\n",
	}
	done := f.envFiles(pushRequest(false, files))
	answer := envAnswer(t, done)
	outcomes := envOutcomes(answer)
	if done.code != 1 || answer.Clone != clone || outcomes[".env"].State != envfiles.Written ||
		outcomes["apps/web/.env"].State != envfiles.Written {
		t.Fatal(done, answer)
	}
	for _, rel := range []string{".env.example", ".env.production", "../escape.env"} {
		if outcomes[rel].State != envfiles.Refused {
			t.Errorf("%s: %+v", rel, outcomes[rel])
		}
	}
	for _, rel := range []string{".env", "apps/web/.env"} {
		data, err := os.ReadFile(clone + "/" + rel)
		info, _ := os.Stat(clone + "/" + rel)
		if err != nil || string(data) != files[rel] || info.Mode().Perm() != 0o600 {
			t.Errorf("%s there: %q %v", rel, data, err)
		}
	}
	for _, rel := range []string{".env.example", ".env.production"} {
		if exists(clone + "/" + rel) {
			t.Errorf("%s was written there", rel)
		}
	}
	if exists(filepath.Dir(clone) + "/escape.env") {
		t.Error("written outside the clone there")
	}
	if !strings.Contains(fileText(f.calls), "ssh me@box: zsh -lc 'lane forwarded --interface "+strconv.Itoa(ForwardInterface())+"'") {
		t.Fatal("not over the forwarding channel", fileText(f.calls))
	}
	for _, argv := range f.sshArgvs() {
		if strings.Contains(strings.Join(argv, " "), envSentinel) {
			t.Fatal("the value is on the SSH command line", argv)
		}
	}
	if strings.Contains(done.stdout+done.stderr, envSentinel) {
		t.Fatal("the value is in the output", done)
	}
	for _, encoded := range envEncoded[t] {
		if strings.Contains(done.stdout+done.stderr, encoded) {
			t.Fatal("the encoded bytes are in the output", done)
		}
	}
	f.sentinelOnlyIn(clone+"/.env", clone+"/apps/web/.env")
}

// Acceptance (#443): wt-env push's transport reaches a GitLab subgroup's clone there, at its origin's depth under
// that machine's sources root (its group directory named otherwise), never a shallower clone of the same origin.
func TestEnvFilesPushReachesASubgroupCloneThere(t *testing.T) {
	f := newForward(t)
	const url = "git@gitlab.com:group/sub/project.git"
	clone := gitRepo(t, f.peerHome+"/Sources/group-dir/sub/project", url)
	os.WriteFile(clone+"/.gitignore", []byte(".env\n"), 0o644)
	shallow := gitRepo(t, f.peerHome+"/Sources/group/project", url)
	request := &envfiles.Request{Op: envfiles.OpPush, Origin: "gitlab.com/group/sub/project",
		Files: []envfiles.Outgoing{{Path: ".env", Data: []byte("TOKEN=" + envSentinel + "\n")}}}
	done := f.envFiles(request)
	answer := envAnswer(t, done)
	if done.code != 0 || answer.Clone != clone || envOutcomes(answer)[".env"].State != envfiles.Written ||
		fileText(clone+"/.env") != "TOKEN="+envSentinel+"\n" || exists(shallow+"/.env") {
		t.Fatal(done, answer)
	}
	f.sentinelOnlyIn(clone + "/.env")
}

// A differing file there is kept without --overwrite (exit 1, key names listed); with it, the earlier bytes are kept
// in that machine's backups (0600) and the value is only there and in the clone.
func TestEnvFilesPushOverwritesThereOnlyWithOverwriteKeepingABackup(t *testing.T) {
	f := newForward(t)
	clone := f.peerClone()
	original := "API_TOKEN=old-" + envSentinel + "\nTHERE_ONLY=1\n"
	os.WriteFile(clone+"/.env", []byte(original), 0o600)
	newer := map[string]string{".env": "API_TOKEN=new-" + envSentinel + "\nHERE_ONLY=1\n"}
	kept := f.envFiles(pushRequest(false, newer))
	outcome := envOutcomes(envAnswer(t, kept))[".env"]
	if kept.code != 1 || outcome.State != envfiles.Differs || !slices.Equal(outcome.Changed, []string{"API_TOKEN"}) ||
		!slices.Equal(outcome.OnlyHere, []string{"HERE_ONLY"}) || !slices.Equal(outcome.OnlyThere, []string{"THERE_ONLY"}) {
		t.Fatal(kept)
	}
	if fileText(clone+"/.env") != original {
		t.Fatal("overwritten without --overwrite")
	}
	replaced := f.envFiles(pushRequest(true, newer))
	outcome = envOutcomes(envAnswer(t, replaced))[".env"]
	backups := f.peerHome + "/.local/state/loomatic/wt-env/backups/github.com%2Fexample-user%2Fexample-repo/"
	if replaced.code != 0 || outcome.State != envfiles.Replaced || !strings.HasPrefix(outcome.Backup, backups) {
		t.Fatal(replaced, outcome)
	}
	info, err := os.Stat(outcome.Backup)
	if fileText(clone+"/.env") != newer[".env"] || fileText(outcome.Backup) != original || err != nil ||
		info.Mode().Perm() != 0o600 {
		t.Fatal("replaced there, the earlier bytes kept at 0600", outcome.Backup, err)
	}
	f.sentinelOnlyIn(clone+"/.env", outcome.Backup)
}

// A status compares there with the one-time key it carries: states and key names come back, never a value or a
// digest; a missing clone, several clones and a worker lane's push are refused, nothing written.
func TestEnvFilesStatusAndRefusals(t *testing.T) {
	f := newForward(t)
	clone := f.peerClone()
	os.WriteFile(clone+"/.env", []byte("API_TOKEN="+envSentinel+"\n"), 0o600)
	os.WriteFile(clone+"/app.env", []byte("MODE=there\n"), 0o600)
	key := []byte("0123456789abcdef0123456789abcdef")
	status := f.envFiles(&envfiles.Request{Op: envfiles.OpStatus, Origin: "github.com/example-user/example-repo",
		Key: key, Files: []envfiles.Outgoing{envfiles.Probe(key, ".env", []byte("API_TOKEN="+envSentinel+"\n")),
			envfiles.Probe(key, ".env.local", []byte("LOCAL="+envSentinel+"\n"))}})
	outcomes := envOutcomes(envAnswer(t, status))
	if status.code != 0 || outcomes[".env"].State != envfiles.Same ||
		outcomes[".env.local"].State != envfiles.MissingThere || outcomes["app.env"].State != envfiles.MissingHere ||
		!slices.Equal(outcomes["app.env"].Keys, []string{"MODE"}) {
		t.Fatal(status)
	}
	if strings.Contains(status.stdout+status.stderr, envSentinel) || regexp.MustCompile(`[0-9a-f]{32,}`).MatchString(status.stdout) {
		t.Fatal("a value or a digest came back", status)
	}
	f.sentinelOnlyIn(clone + "/.env")

	missing := f.envFiles(&envfiles.Request{Op: envfiles.OpPush, Origin: "github.com/example-user/missing",
		Files: []envfiles.Outgoing{{Path: ".env", Data: []byte("A=1\n")}}})
	if missing.code != 1 || !strings.Contains(missing.stderr, "no clone of github.com/example-user/missing under "+
		f.peerHome+"/Sources on box2") {
		t.Fatal(missing)
	}
	gitRepo(t, f.peerHome+"/Sources/fork/example-repo", exampleOrigin)
	several := f.envFiles(pushRequest(false, map[string]string{".env.local": "A=1\n"}))
	if several.code != 1 || !strings.Contains(several.stderr, "2 clones of github.com/example-user/example-repo on box2") ||
		exists(clone+"/.env.local") {
		t.Fatal(several)
	}
	calls := len(f.lines())
	worker := f.envFiles(pushRequest(false, map[string]string{".env.local": "A=1\n"}), "LOOMATIC_LANE=worker")
	if worker.code == 0 || !strings.Contains(worker.stderr, "refused inside lane worker") ||
		!strings.Contains(worker.stderr, "sends .env files to saved machines") || len(f.lines()) != calls {
		t.Fatal("a worker lane's push", worker)
	}
	if usage := runInput(t, f.laneBin, []string{"env-files"}, f.env(), ""); usage.code != 2 {
		t.Fatal(usage)
	}
}

// A target whose lane predates env-files is named for the sync; nothing was done there.
func TestEnvFilesNamesATargetWithoutTheCommand(t *testing.T) {
	f := newForward(t)
	writeScript(t, f.bin+"/older-lane", "#!/bin/sh\ncat > /dev/null\nprintf '\\036lane-forwarded %s\\n' '"+
		`{"interface": 3, "error": "envelope", "message": "invalid envelope: \"env-files\" is not a forwarded command; nothing was done here", "created": false}`+
		"'\nexit 2\n")
	f.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "older-lane"}, func() {
		older := f.envFiles(pushRequest(false, map[string]string{".env": "A=1\n"}))
		if older.code != 1 || !strings.Contains(older.stderr, "the lane on box2 has no `lane env-files`: sync the mux component there") {
			t.Fatal(older)
		}
	})
}

// envFilesThere runs `lane forwarded --interface iface` as box2 with a crafted env-files envelope (payload omitted
// when nil).
func (f *forward) envFilesThere(iface int, argv []string, payload any) laneRun {
	f.t.Helper()
	envelope := map[string]any{"interface": iface, "nonce": strings.Repeat("cd", 16), "argv": argv, "backend": "herdr",
		"caller": map[string]any{"machine": "mac", "pane": "w9:p1", "target": "box2"}, "files": []any{},
		"cursors": map[string]any{}, "expect": map[string]any{}, "held": false}
	if payload != nil {
		envelope["payload"] = payload
	}
	line, _ := json.Marshal(envelope)
	var out laneRun
	f.withConstants(map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box2"}, func() {
		var kept []string
		for _, entry := range f.env("XDG_STATE_HOME="+filepath.Dir(f.peer), "XDG_CONFIG_HOME="+f.base+"/peer-config",
			"HOME="+f.peerHome, "FAKE_ON_PEER=1", "SOURCES_ROOT=", "GIT_ALLOW_PROTOCOL=file") {
			if !strings.HasPrefix(entry, "HERDR_PANE_ID=") && !strings.HasPrefix(entry, "HERDR_SOCKET_PATH=") {
				kept = append(kept, entry)
			}
		}
		out = runInput(f.t, f.laneBin, []string{"forwarded", "--interface", strconv.Itoa(iface)}, kept, string(line)+"\n")
	})
	return out
}

// env-files needs the current forwarding interface on both machines (review finding 4): an older caller is named for
// the sync, whether through its own lane or a crafted envelope, and nothing is written there.
func TestEnvFilesNeedsTheCurrentInterfaceOnBothMachines(t *testing.T) {
	f := newForward(t)
	clone := f.peerClone()
	old := ForwardInterfaceFloor
	request := map[string]any{"op": "push", "origin": "github.com/example-user/example-repo",
		"files": []any{map[string]any{"path": ".env.local", "b64": base64.StdEncoding.EncodeToString([]byte("A=1\n"))}}}
	crafted := f.envFilesThere(old, []string{"env-files"}, request)
	if crafted.code == 0 || !strings.Contains(crafted.stdout+crafted.stderr, "speaks forwarding interface "+strconv.Itoa(ForwardInterface())+", the caller "+
		strconv.Itoa(old)) || exists(clone+"/.env.local") {
		t.Fatal("an older caller's env-files was served", crafted)
	}
	payload, _ := json.Marshal(pushRequest(false, map[string]string{".env.local": "A=1\n"}))
	viaLane := runInput(t, f.bin+"/other-lane", []string{"env-files", "--machine=box2"},
		f.env("FAKE_INTERFACE="+strconv.Itoa(old), "SOURCES_ROOT=", "GIT_ALLOW_PROTOCOL=file"), string(payload))
	if viaLane.code == 0 || !strings.Contains(viaLane.stdout+viaLane.stderr, "speaks forwarding interface "+strconv.Itoa(ForwardInterface())+", this machine "+
		strconv.Itoa(old)) || exists(clone+"/.env.local") {
		t.Fatal("an older lane's env-files was served", viaLane)
	}
	if served := f.envFilesThere(ForwardInterface(), []string{"env-files"}, request); served.code != 0 ||
		!exists(clone+"/.env.local") {
		t.Fatal("the current interface's env-files", served)
	}
}

// A crafted env-files envelope is refused there before anything is read or written: one hopping on to a third
// machine, one without its request, one whose origin is not normalized.
func TestEnvFilesRefusesACraftedEnvelopeThere(t *testing.T) {
	f := newForward(t)
	clone := f.peerClone()
	request := func(origin string) map[string]any {
		return map[string]any{"op": "push", "origin": origin, "files": []any{map[string]any{"path": ".env.local",
			"b64": base64.StdEncoding.EncodeToString([]byte("A=1\n"))}}}
	}
	for _, test := range []struct {
		argv    []string
		payload any
		words   string
	}{
		{[]string{"env-files", "--machine=box3"}, request("github.com/example-user/example-repo"), "--machine box3 is refused here"},
		{[]string{"env-files"}, nil, "the env-files envelope carries no wt-env request"},
		{[]string{"env-files"}, request("https://github.com/example-user/example-repo.git"), "names no normalized origin"},
		{[]string{"env-files"}, request("../example-repo"), "names no normalized origin"},
	} {
		out := f.envFilesThere(ForwardInterface(), test.argv, test.payload)
		if out.code == 0 || !strings.Contains(out.stdout+out.stderr, test.words) || exists(clone+"/.env.local") {
			t.Errorf("%v: %+v", test.argv, out)
		}
	}
}
