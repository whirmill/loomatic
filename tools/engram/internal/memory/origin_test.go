package memory

// normalize_remote: the cases of tests/repo/origin_normalization_test.go's expectedOrigins, plus edge forms, recorded
// from the former Python engram_app.base (Python 3.14, before its removal, #306). That test checks this table holds
// each URL ("" where the Python gave None) with the same result as loomux's and forge-task's. Since #428 normalizeRemote
// is the root clones package's and also runs the table lane and forge-task run (clonestest.Origins); legacyOrigin, the
// frozen pre-#428 key, holds the same table, plus the forms where the two give another key: storeInfo finds a store
// already under such a key.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/clones/clonestest"
)

func TestNormalizeRemoteMatchesThePythonMirror(t *testing.T) {
	for _, entry := range [][2]string{
		{"git@github.com:Owner/Repo.git", "github.com/owner/repo"},
		{"ssh://git@github.com:22/owner/repo", "github.com/owner/repo"},
		{"https://github.com/owner/repo/", "github.com/owner/repo"},
		{"https://user@gitlab.example.com/group/sub/repo.git", "gitlab.example.com/group/sub/repo"},
		{"/local/path", ""}, {"file:///x", ""}, {"", ""}, {"git@github.com:a/../b.git", ""},
		{" git@github.com:o/r.git ", "github.com/o/r"}, {"HTTPS://GitHub.com/O/R.git//", "github.com/o/r"},
		{"github.com/o", "github.com/o"}, {"git@host:o/r/", "host/o/r"}} {
		if got := normalizeRemote(entry[0]); got != entry[1] {
			t.Errorf("normalizeRemote(%q) = %q, want %q", entry[0], got, entry[1])
		}
	}
}

func TestNormalizeRemoteMatchesLaneAndForgeTask(t *testing.T) {
	for _, entry := range clonestest.Origins {
		if got := normalizeRemote(entry[0]); got != entry[1] {
			t.Errorf("normalizeRemote(%q) = %q, want %q", entry[0], got, entry[1])
		}
	}
}

func TestLegacyOriginMatchesThePythonMirror(t *testing.T) {
	for _, entry := range [][2]string{
		{"git@github.com:Owner/Repo.git", "github.com/owner/repo"},
		{"ssh://git@github.com:22/owner/repo", "github.com/owner/repo"},
		{"https://github.com/owner/repo/", "github.com/owner/repo"},
		{"https://user@gitlab.example.com/group/sub/repo.git", "gitlab.example.com/group/sub/repo"},
		{"/local/path", ""}, {"file:///x", ""}, {"", ""}, {"git@github.com:a/../b.git", ""},
		{" git@github.com:o/r.git ", "github.com/o/r"}, {"HTTPS://GitHub.com/O/R.git//", "github.com/o/r"},
		{"github.com/o", "github.com/o"}, {"git@host:o/r/", "host/o/r"}} {
		if got := legacyOrigin(entry[0]); got != entry[1] {
			t.Errorf("legacyOrigin(%q) = %q, want %q", entry[0], got, entry[1])
		}
	}
}

// Every form the differential of #428 found where the normalization gives another key than Engram's former one (over
// Engram's fixtures, every unit's table and these edges): each such key is kept for a store that already has it.
func TestLegacyOriginDiffersFromTheNormalizationOnlyHere(t *testing.T) {
	for _, entry := range [][3]string{ // URL, legacyOrigin, normalizeRemote
		{"git@github.com:42/repo.git", "github.com/repo", "github.com/42/repo"},
		{"git@gitlab.com:2024/group/repo.git", "gitlab.com/group/repo", "gitlab.com/2024/group/repo"},
		{"host:22/a/b", "host/a/b", "host/22/a/b"},
		{"ftp://github.com/a/b", "github.com/a/b", ""}, {"ftps://host/a/b", "host/a/b", ""},
		{"keybase://private/user/repo", "private/user/repo", ""}, {"s3://bucket/a/b", "bucket/a/b", ""},
		{"persistent-https://host/a/b", "host/a/b", ""}, {"ext://github.com/a/b", "github.com/a/b", ""},
		{"git+https://host/a/b", "host/a/b", ""},
		{"git@-host:owner/repo", "-host/owner/repo", ""}, {"_host/a/b", "_host/a/b", ""},
		{"-oProxyCommand=id@github.com:owner/repo.git", "github.com/owner/repo", ""},
		{"https://-token@github.com/owner/repo", "github.com/owner/repo", ""},
		{"user:s3cret@github.com:a/b.git", "github.com/a/b", ""}, {"https://host:a/b", "host/a/b", ""},
		{"ssh://git@host:\u0662\u0662/a/b", "host/a/b", ""}, {"\x1cgit@host:a/b\x1c", "host/a/b", ""},
		{"git@host:a/b.g\u0130t", "host/a/b", "host/a/b.git"},
		// The other way: a "." segment, which both now refuse.
		{"git@host:a/./b", "", ""}, {"host/./b", "", ""},
		// The rows both keep alike.
		{"git@github.com:Example/Repo.git", "github.com/example/repo", "github.com/example/repo"},
		{"https://user@gitlab.com/group/sub/repo.git", "gitlab.com/group/sub/repo", "gitlab.com/group/sub/repo"}} {
		if got := legacyOrigin(entry[0]); got != entry[1] {
			t.Errorf("legacyOrigin(%q) = %q, want %q", entry[0], got, entry[1])
		}
		if got := normalizeRemote(entry[0]); got != entry[2] {
			t.Errorf("normalizeRemote(%q) = %q, want %q", entry[0], got, entry[2])
		}
	}
}

// A store under the pre-#428 key keeps serving its repository while none is under the current key; a new repository,
// or one that has the current key's store, gets the current key; the path-keyed rule is unchanged. A remote the
// normalization refuses never gets its pre-#428 key: that key may be another repository's origin (its store).
func TestStoreInfoKeepsAStoreUnderThePre428Key(t *testing.T) {
	for _, c := range []struct {
		label, url string
		stores     []string // "new", "old", "path"
		want       string   // the store's origin, "" for the path-keyed one
	}{
		{"numeric owner, only the old store", "git@github.com:42/repo.git", []string{"old"}, "github.com/repo"},
		{"numeric owner, old and path stores", "git@github.com:42/repo.git", []string{"old", "path"}, "github.com/repo"},
		{"numeric owner, both origin stores", "git@github.com:42/repo.git", []string{"old", "new"}, "github.com/42/repo"},
		{"numeric owner, no store", "git@github.com:42/repo.git", nil, "github.com/42/repo"},
		{"numeric owner, only the path store", "git@github.com:42/repo.git", []string{"path"}, ""},
		{"helper scheme, only the old store", "keybase://private/user/repo", []string{"old"}, ""},
		{"helper scheme, old and path stores", "keybase://private/user/repo", []string{"old", "path"}, ""},
		{"helper scheme, no store", "keybase://private/user/repo", nil, ""},
		{"ftp scheme, another repository's store at its old key", "ftp://github.com/owner/repo", []string{"old"}, ""},
		{"dash user, another repository's store at its old key", "https://-token@github.com/owner/repo", []string{"old"}, ""},
		{"option host, another repository's store at its old key", "-oProxyCommand=id@github.com:owner/repo.git",
			[]string{"old", "path"}, ""},
		{"same key", "git@github.com:o/r.git", []string{"old"}, "github.com/o/r"},
	} {
		root := t.TempDir()
		repo := &Repo{ID: digestString("/src/" + c.label), Origin: normalizeRemote(c.url), LegacyOrigin: legacyOrigin(c.url)}
		for _, store := range c.stores {
			key := map[string]string{"new": digestString("origin:" + repo.Origin),
				"old": digestString("origin:" + repo.LegacyOrigin), "path": repo.ID}[store]
			if err := os.MkdirAll(filepath.Join(root, "projects", key), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		got := storeInfo(root, repo, "project", false)
		wantKey := repo.ID
		if c.want != "" {
			wantKey = digestString("origin:" + c.want)
		}
		if got.Origin != c.want || got.Key != wantKey || got.Dir != filepath.Join(root, "projects", wantKey) {
			t.Errorf("%s: %+v, want origin %q key %s", c.label, got, c.want, wantKey)
		}
		if path := storeInfo(root, repo, "project", true); path.Key != repo.ID || path.Origin != "" {
			t.Errorf("%s: the path-keyed store asked for: %+v", c.label, path)
		}
	}
}

func TestRekeyFromNamesAStoreUnderAPre428Key(t *testing.T) {
	for _, value := range []string{"_host/a/b", "git@-host:owner/repo"} {
		if got, err := parseOrigin(value, "--from"); err != nil || got != legacyOrigin(value) || got == "" {
			t.Errorf("--from %q: %q %v", value, got, err)
		}
		if _, err := parseOrigin(value, "--to"); err == nil {
			t.Errorf("--to %q is no current origin", value)
		}
	}
	if got, err := parseOrigin("github.com/repo", "--from"); err != nil || got != "github.com/repo" {
		t.Errorf("--from github.com/repo: %q %v", got, err)
	}
}

// migrate never moves a path-keyed store past one still served under the pre-#428 key: it names the rekey instead.
func TestMigrateLeavesAStoreUnderThePre428Key(t *testing.T) {
	root := t.TempDir()
	url := "git@github.com:42/repo.git"
	repo := &Repo{ID: digestString("/src/numeric"), Origin: normalizeRemote(url), LegacyOrigin: legacyOrigin(url)}
	for _, key := range []string{digestString("origin:github.com/repo"), repo.ID} {
		if err := os.MkdirAll(filepath.Join(root, "projects", key), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	a := newApp(Deps{Environ: []string{}, seams: &seams{records: func(string, *Store, *os.File) ([]object, error) {
		return nil, nil
	}}})
	got, err := a.migrate(root, repo, nil, false)
	if err != nil || got.Value("migrated") != false ||
		got.Str("reason") != "the project store is on its former origin key github.com/repo: loomem rekey --from "+
			"github.com/repo --to github.com/42/repo --confirm moves it" {
		t.Fatalf("%v %v", got, err)
	}
	if exists(filepath.Join(root, "projects", digestString("origin:github.com/42/repo"))) {
		t.Fatal("migrate made a store under the new key")
	}
}

// formerStore makes a store under origin's key, as an install before #428 left it.
func formerStore(t *testing.T, root, origin string) {
	t.Helper()
	key := digestString("origin:" + origin)
	store := &Store{Key: key, Dir: filepath.Join(root, "projects", key), Scope: "project", Project: "repo-" + key, Origin: origin}
	if err := checkStore(store, true); err != nil {
		t.Fatal(err)
	}
}

// A store served under the pre-#428 key is reported, with its rekey, by status, the doctor (JSON and text) and migrate;
// a refused remote is never served another repository's store at its pre-#428 key, and nothing is reported for it.
func TestAStoreUnderThePre428KeyIsReportedWithItsRekey(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	mac := s.machines["mac"]
	notice := "the project store is on its former origin key github.com/app: loomem rekey --from github.com/app " +
		"--to github.com/42/app --confirm moves it"
	s.git(mac.repo, "remote", "set-url", "origin", "git@github.com:42/app.git")
	formerStore(t, mac.root, "github.com/app")
	if status := s.ok("mac", "status"); status["identity"] != "origin github.com/app" || status["notice"] != notice {
		t.Fatalf("status: %v %v", status["identity"], status["notice"])
	}
	if doctor := s.ok("mac", "doctor", "--json"); doctor["notice"] != notice {
		t.Fatalf("doctor: %v", doctor["notice"])
	}
	result, err := s.appOf("mac").doctor(mac.root, s.repoOf("mac"), "both", 30)
	if err != nil || !strings.Contains(report(result), "\nNote: "+notice+".\n") {
		t.Fatalf("doctor report: %v %q", err, report(result))
	}
	if migrate := s.ok("mac", "migrate"); migrate["migrated"] != false || migrate["reason"] != notice {
		t.Fatalf("migrate: %v", migrate)
	}

	s.git(mac.repo, "remote", "set-url", "origin", "git@github.com:Acme/App.git")
	formerStore(t, mac.root, "github.com/acme/app")
	for _, command := range []string{"status", "doctor"} {
		args := []string{command}
		if command == "doctor" {
			args = append(args, "--json")
		}
		if value, found := s.ok("mac", args...)["notice"]; found {
			t.Errorf("%s on its current key: notice %v", command, value)
		}
	}

	s.git(mac.repo, "remote", "set-url", "origin", "ftp://github.com/acme/app") // github.com/acme/app's pre-#428 key
	status := s.ok("mac", "status")
	if _, found := status["notice"]; status["identity"] != "local path" || found {
		t.Fatalf("refused remote: %v %v", status["identity"], status["notice"])
	}
	if migrate := s.ok("mac", "migrate"); migrate["reason"] != "no network origin remote: the path-keyed store is this repository's identity" {
		t.Fatalf("refused remote migrate: %v", migrate)
	}
}

// A background sync started without the repository (throttleKey's nil repo) stamps the key of the store it covers:
// the pre-#428 one while that store serves the repository, never another repository's for a refused remote.
func TestThrottleKeyFindsAStoreUnderThePre428Key(t *testing.T) {
	s := newSyncKit(t)
	s.install("mac", "sync")
	mac := s.machines["mac"]
	a := s.appOf("mac")
	for _, c := range []struct{ url, former, want string }{
		{"git@github.com:42/app.git", "", "github.com/42/app"},
		{"git@github.com:42/app.git", "github.com/app", "github.com/app"},
		{"ftp://github.com/acme/app", "github.com/acme/app", PersonalSync},
	} {
		s.git(mac.repo, "remote", "set-url", "origin", c.url)
		if c.former != "" {
			formerStore(t, mac.root, c.former)
		}
		if got, err := a.throttleKey(mac.root, mac.repo, nil); err != nil || got != c.want {
			t.Errorf("%s (former %q): %q %v, want %q", c.url, c.former, got, err, c.want)
		}
	}
}
