package memory

// tools/engram/tests/test_pi_engram_memory.py (MemoryPackageTests), part 3: identity, refusals and guards.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// test_git_identity_is_not_overridden_and_worktrees_share
func TestGitIdentityIsNotOverriddenAndWorktreesShare(t *testing.T) {
	p := newPkg(t)
	a := newApp(Deps{Environ: p.with("GIT_DIR="+filepath.Join(p.b, ".git"), "GIT_CONFIG_COUNT=99")})
	repo, err := a.repository(p.a, false)
	if err != nil {
		t.Fatal(err)
	}
	if repo.CommonDir != filepath.Join(p.a, ".git") || repo.Commit != nil {
		t.Fatalf("repo: %+v", repo)
	}
	p.seams = &seams{git: func(cwd string, optional bool, args ...string) (string, bool, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "--git-common-dir") && !strings.Contains(joined, "--show-toplevel"):
			return filepath.Join(p.a, ".git"), true, nil
		case strings.Contains(joined, "--show-toplevel") && !strings.Contains(joined, "--git-common-dir"):
			return cwd, true, nil
		case strings.Contains(joined, "worktree"):
			return "worktree " + p.a + "\x00\x00worktree " + p.b + "\x00\x00", true, nil
		}
		return "fixture", true, nil
	}}
	if p.repository(p.a, false).ID != p.repository(p.b, false).ID {
		t.Fatal("worktrees of one repository have two identities")
	}
}

// test_storage_and_registry_mismatch_fail_closed
func TestStorageAndRegistryMismatchFailClosed(t *testing.T) {
	p := newPkg(t)
	write(t, filepath.Join(p.root, "engram.db"), "unrelated")
	p.invoke(p.a, "", false, "enable", "--confirm")
	if data, _ := os.ReadFile(filepath.Join(p.root, "engram.db")); string(data) != "unrelated" {
		t.Fatal("an unrecognized home was written")
	}
	inside := filepath.Join(p.a, "new-memory")
	p.invokeEnv(p.with("PI_ENGRAM_HOME="+inside), p.a, "", false, "enable", "--confirm")
	if exists(inside) {
		t.Fatal("a home inside a worktree was created")
	}
	os.RemoveAll(p.root)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	data, err := registry(p.root)
	if err != nil {
		t.Fatal(err)
	}
	get(data, "repositories").(object).Set("foreign", newObject("common_dir", filepath.Join(p.b, ".git"), "enabled", true))
	if err := atomicJSON(filepath.Join(p.root, "repositories.json"), data); err != nil {
		t.Fatal(err)
	}
	p.invoke(p.a, "", false, "search", "anything")
}

// test_foreign_git_metadata_and_bare_storage_refused_even_for_install
func TestForeignGitMetadataAndBareStorageRefusedEvenForInstall(t *testing.T) {
	p := newPkg(t)
	bare := filepath.Join(p.base, "bare.git")
	p.git(p.base, "init", "--bare", "-q", bare)
	for _, parent := range []string{filepath.Join(p.b, ".git"), bare} {
		target := filepath.Join(parent, "private-memory")
		downloads := 0
		for _, command := range []struct{ cwd, args string }{{p.base, "install"}, {p.a, "enable --confirm"}} {
			var stderr bytes.Buffer
			code := Main(strings.Fields(command.args), Deps{Environ: p.with("PI_ENGRAM_HOME=" + target), Cwd: command.cwd,
				Stdout: &bytes.Buffer{}, Stderr: &stderr, Download: func(string, int64) ([]byte, error) {
					downloads++
					return nil, errors.New("no downloads")
				}})
			if code != 1 || !strings.Contains(stderr.String(), "outside every Git") {
				t.Fatalf("%s %s: exit %d %s", parent, command.args, code, stderr.String())
			}
		}
		if downloads != 0 || exists(target) {
			t.Fatalf("%s: downloads %d, created %v", parent, downloads, exists(target))
		}
	}
}

// test_symlink_tamper_and_core_version_drift
func TestSymlinkTamperAndCoreVersionDrift(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	link := filepath.Join(p.root, "personal")
	if err := os.Symlink(filepath.Join(p.base, "absent"), link); err != nil {
		t.Fatal(err)
	}
	p.invoke(p.a, "", false, "read", "personal:1")
	os.Remove(link)
	p.save(p.a, "project fact", "project-only marker", "project", true)
	marker := filepath.Join(p.storeDir(p.a, "project"), "store.json")
	data, _ := readJSON(marker)
	data.(object).Set("core_version", "99.0.0")
	atomicJSON(marker, data)
	p.invoke(p.a, "", false, "context")
	binary, _, err := p.app().verifiedBinary(p.root)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(binary, []byte("changed"), 0o700)
	p.invoke(p.a, "", false, "install")
}

// test_secret_gate_and_confirmation
func TestSecretGateAndConfirmation(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	for _, text := range []string{"token=synthetic", "https://user:pass@host", "<private>text</private>", "ghp_" + strings.Repeat("A", 36)} {
		rejected := p.invoke(p.a, text, false, "save", "--title", "fixture", "--topic", "fixture/topic", "--evidence", "fixture", "--confirm")
		if strings.Contains(errorOf(rejected), text) {
			t.Fatalf("the secret was echoed: %v", rejected)
		}
	}
	p.invoke(p.a, "allowed text", false, "save", "--title", "fixture", "--topic", "fixture/topic", "--evidence", "fixture")
	p.invoke(p.a, "", false, "search", "--", "--all")
	if exists(filepath.Join(p.root, "personal")) {
		t.Fatal("the personal store was created")
	}
}

// test_redact_forms_and_linear_time: every credential form stays masked; a long run of scheme or JWT characters is
// linear.
func TestRedactFormsAndLinearTime(t *testing.T) {
	a := newApp(Deps{Environ: []string{}})
	for _, test := range []struct{ text, want string }{
		{"see https://user:pass@host/x", "see [redacted]host/x"},
		{"Postgres+SSL://fixture:p%40ss%3Aw@db:5432", "[redacted]db:5432"},
		{"git.ssh-x://u:p:q@h", "[redacted]h"},
		{"redis://u:pw@[::1]:6379", "[redacted][::1]:6379"},
		{"1+http://u:p@h", "1+[redacted]h"}, // the scheme starts at its first letter
		{"jwt-eyJhbGc.eyJzdWI.c2ln and eyJa.eyJb.c", "jwt-[redacted] and [redacted]"},
		{"x eyJ-eyJ-eyJa.eyJb.c", "x [redacted]"},
		{"https://example.com/a:b@c a://u@h eyJa.b.c", ""}, // no credential, unchanged
	} {
		want := test.want
		if want == "" {
			want = test.text
		}
		if got := a.redact(test.text); got != want {
			t.Errorf("redact(%q) = %q, want %q", test.text, got, want)
		}
	}
	size := 200_000
	for _, adversarial := range []string{strings.Repeat("y", size), strings.Repeat("a1+.-", size/5),
		strings.Repeat("ab://cd:ef ", size/11), strings.Repeat("a:b@c:", size/6), "a://u:" + strings.Repeat("p:", size/2),
		strings.Repeat("eyJ-", size/4), strings.Repeat("eyJa.eyJb-", size/10)} {
		start := time.Now()
		a.redact(adversarial)
		a.rejectSecrets(adversarial) // the timing matters, not the verdict
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("%q...: %v", adversarial[:20], elapsed)
		}
	}
}

// test_root_lock_excludes_other_processes_and_no_retry
func TestRootLockExcludesOtherProcessesAndNoRetry(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	a := p.app()
	held, err := a.locked(p.root, 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.locked(p.root, 300*time.Millisecond); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("a second lock: %v", err)
	}
	held.Close()
	self, _ := os.Executable()
	holder := exec.Command(self)
	holder.Env = p.with(holdLock + "=" + filepath.Join(p.root, "operation.lock"))
	stdout, _ := holder.StdoutPipe()
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 5)
	if _, err := stdout.Read(line); err != nil || string(line) != "held\n" {
		t.Fatalf("holder: %q %v", line, err)
	}
	if p.invoke(p.a, "", true, "recall")["enabled"] != true { // waits instead of failing
		t.Fatal("recall under a held lock")
	}
	holder.Wait()
	// A core run that times out is a "may be unknown" refusal, never retried.
	calls := filepath.Join(p.base, "calls")
	p.installScript(p.root, []byte("#!/bin/sh\necho run >> '"+calls+"'\nexec sleep 30\n"))
	info := storeInfo(p.root, p.repository(p.a, false), "project", false)
	a.seams.coreTimeout = 300 * time.Millisecond
	lock, _ := a.locked(p.root, LockWait)
	defer lock.Close()
	if _, _, err := a.runCore(p.root, info, []string{"save"}, lock, "", false); err == nil || !strings.Contains(err.Error(), "outcome may be unknown") {
		t.Fatalf("timeout: %v", err)
	}
	if data, _ := os.ReadFile(calls); string(data) != "run\n" {
		t.Fatalf("runs %q: a write is never retried", data)
	}
}

// test_foreign_export_rows_are_never_disclosed
func TestForeignExportRowsAreNeverDisclosed(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "project fact", "project-only marker", "project", true)
	sqlExec(t, filepath.Join(p.storeDir(p.a, "project"), "data/engram.db"), "UPDATE observations SET scope='personal'")
	p.invoke(p.a, "", false, "read", "project:1")
}

// test_first_save_into_existing_empty_store: engram.db exists (sync or checkpoint setup) but the project has no rows.
func TestFirstSaveIntoExistingEmptyStore(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "project fact", "project-only marker", "project", true)
	data := filepath.Join(p.storeDir(p.a, "project"), "data")
	sqlExec(t, filepath.Join(data, "engram.db"), "DELETE FROM observations")
	first := p.invoke(p.a, "", true, "search", "marker")["sources"].([]any)[0].(m)
	if len(first) != 2 || first["scope"] != "project" || first["empty"] != true {
		t.Fatalf("empty store: %v", first)
	}
	p.save(p.a, "project fact", "project-only marker", "project", true)
	if !strings.Contains(p.invoke(p.a, "", true, "search", "marker")["sources"].([]any)[0].(m)["preview"].(string), "project-only marker") {
		t.Fatal("saved into the empty store")
	}
	// Any other core failure stays fatal, an "unknown project" naming another project included.
	sqlExec(t, filepath.Join(data, "engram.db"), "DELETE FROM observations")
	write(t, filepath.Join(data, "other-project"), "")
	if !strings.Contains(errorOf(p.invoke(p.a, "", false, "search", "marker")), "Engram failed") {
		t.Fatal("another project's refusal was taken as empty")
	}
}

// tarball is a .tar.gz of (name, body) members.
func tarball(t *testing.T, members ...[2]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	zipped := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(zipped)
	for _, member := range members {
		archive.WriteHeader(&tar.Header{Name: member[0], Size: int64(len(member[1])), Mode: 0o644, Typeflag: tar.TypeReg})
		archive.Write([]byte(member[1]))
	}
	archive.Close()
	zipped.Close()
	return buffer.Bytes()
}

// test_release_installer_integrity_and_selective_extraction
func TestReleaseInstallerIntegrityAndSelectiveExtraction(t *testing.T) {
	p := newPkg(t)
	if err := initialize(p.root); err != nil {
		t.Fatal(err)
	}
	data := tarball(t, [2]string{"engram", "fixture-binary"}, [2]string{"../../escape", "unused"})
	a := newApp(Deps{Environ: p.env, seams: &seams{archiveSpec: func() (string, string) { return "fixture", digest(data) }},
		Download: func(string, int64) ([]byte, error) { return data, nil }})
	info, err := a.install(p.root)
	if err != nil {
		t.Fatal(err)
	}
	if get(info, "binary_sha256") != digest([]byte("fixture-binary")) {
		t.Fatalf("receipt: %v", info)
	}
	if _, err := a.install(p.root); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(p.base, "escape")) {
		t.Fatal("a member outside the archive was written")
	}
	other := filepath.Join(p.base, "other-home")
	initialize(other)
	bad := newApp(Deps{Environ: p.env, Download: func(string, int64) ([]byte, error) { return []byte("bad archive"), nil }})
	if _, err := bad.install(other); err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("bad archive: %v", err)
	}
}

// test_root_orphan_is_not_adopted
func TestRootOrphanIsNotAdopted(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	info := storeInfo(p.root, p.repository(p.a, false), "project", false)
	orphan := filepath.Join(p.base, "orphan/engram.db")
	write(t, orphan, "")
	ran := false
	a := p.app()
	a.seams.orphan = orphan
	lock, _ := a.locked(p.root, LockWait)
	defer lock.Close()
	// The core is never started: the orphan check comes first.
	if _, _, err := a.runCore(p.root, info, []string{"save"}, lock, "", false); err == nil || !strings.Contains(err.Error(), "orphan") {
		t.Fatalf("orphan: %v (ran %v)", err, ran)
	}
	if exists(filepath.Join(info.Dir, "data/engram.db")) {
		t.Fatal("the core ran")
	}
}
