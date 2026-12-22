package memory

// Sharing memory through the private Git repository (the Python's engram_app/sync.py).

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	SyncInterval = 60 * time.Second // background syncs of one project (or the personal store) start at most this often
	SyncLockWait = 30 * time.Second // a sync waits this long for another one to finish
	SyncTimeout  = 60 * time.Second // one git network call
	ChunkLimit   = 16_000_000       // bytes of one decompressed incoming personal chunk
)

var syncRemote = regexp.MustCompile(`^(?:git@[` + wordClass + `.-]+:[` + wordClass + `./-]+|(?:ssh|https|file)://[` +
	wordClass + `.@:/-]+)$`)

// syncGit is git in the sync clone: noninteractive SSH, no inherited GIT_* state; a timeout is exit 124.
func (a *app) syncGit(clone string, args ...string) (result, error) {
	if a.seams.syncGit != nil {
		return a.seams.syncGit(clone, args...)
	}
	return a.realSyncGit(clone, args...)
}

func (a *app) realSyncGit(clone string, args ...string) (result, error) {
	env := append(withoutGit(a.environ), "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=10")
	done, err := a.run(env, "", "", SyncTimeout, "git", append([]string{"-C", clone}, args...)...)
	if err != nil {
		return result{}, err
	}
	if done.timedOut {
		return result{code: 124, stderr: "timed out"}, nil
	}
	done.stdout, done.stderr = universalNewlines(done.stdout), universalNewlines(done.stderr)
	return done, nil
}

// syncConfig is sync.json, validated; nil when sync is not set up.
func syncConfig(root string) (object, error) {
	path := filepath.Join(root, "sync.json")
	if !exists(path) {
		return nil, nil
	}
	data, err := readJSON(path)
	if err != nil {
		return nil, err
	}
	config, ok := data.(object)
	if !ok || !pyEq(get(config, "format"), 1) || !syncRemote.MatchString(str(get(config, "remote"))) {
		return nil, valueError("Invalid sync.json; run `loomem sync --setup <url> --confirm` again")
	}
	return config, nil
}

// syncSetup clones the private memory repository once and records it.
func (a *app) syncSetup(root, remote string, confirm bool) (object, error) {
	if !syncRemote.MatchString(remote) {
		return nil, valueError("Use an SSH or HTTPS Git URL for the private memory repository")
	}
	if !confirm {
		return nil, valueError("This mutation requires --confirm and existing explicit user authority")
	}
	clone := filepath.Join(root, "sync")
	if err := plain(clone); err != nil {
		return nil, err
	}
	if exists(clone) {
		current, err := a.syncGit(clone, "remote", "get-url", "origin")
		if err != nil {
			return nil, err
		}
		if strip(current.stdout) != remote {
			return nil, valueError("%s already tracks another remote; remove it deliberately first", clone)
		}
	} else {
		cloned, err := a.syncGit(root, "clone", "--quiet", remote, clone)
		if err != nil {
			return nil, err
		}
		if cloned.code != 0 {
			return nil, valueError("Cannot clone the memory repository (access, network or URL); nothing configured")
		}
		head, err := a.syncGit(clone, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return nil, err
		}
		if strip(head.stdout) == "" {
			if _, err := a.syncGit(clone, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
				return nil, err
			}
		}
	}
	// Background commits have no harness or person to sign them: only this data clone is unsigned.
	if _, err := a.syncGit(clone, "config", "commit.gpgsign", "false"); err != nil {
		return nil, err
	}
	if err := atomicJSON(filepath.Join(root, "sync.json"), newObject("format", 1, "remote", remote)); err != nil {
		return nil, err
	}
	return newObject("configured", true, "remote", remote, "clone", clone), nil
}

// identity names agent-memory as author and committer when the machine has no Git identity (the sync repository's
// commit identity, unchanged by the loomem rename: it names no command).
func (a *app) identity(clone string) ([]string, error) {
	email, err := a.syncGit(clone, "config", "user.email")
	if err != nil {
		return nil, err
	}
	if strip(email.stdout) != "" {
		return nil, nil
	}
	host := a.hostname()
	if host == "" {
		host = "localhost"
	}
	return []string{"-c", "user.name=agent-memory", "-c", "user.email=agent-memory@" + host}, nil
}

// unionManifest resolves a rebase conflict in an Engram manifest: the union of both chunk lists.
func (a *app) unionManifest(clone, path string) (bool, error) {
	var versions []object
	for _, stage := range []string{":2:", ":3:"} {
		shown, err := a.syncGit(clone, "show", stage+path)
		if err != nil {
			return false, err
		}
		if shown.code != 0 {
			return false, nil
		}
		value, err := decodeJSON([]byte(shown.stdout))
		if err != nil {
			return false, nil
		}
		version, ok := value.(object)
		if !ok {
			panic(pyErrorf("AttributeError", "'%s' object has no attribute 'get'", typeName(value)))
		}
		versions = append(versions, version)
	}
	type chunk struct {
		key, created string
		id           any
		value        object
	}
	var chunks []chunk
	seen := map[string]bool{}
	for _, version := range versions {
		list, _ := get(version, "chunks").([]any)
		for _, item := range list {
			entry, ok := item.(object)
			if !ok || !truthy(get(entry, "id")) {
				continue
			}
			key := dumps(get(entry, "id"))
			if seen[key] {
				continue
			}
			seen[key] = true
			chunks = append(chunks, chunk{key, str(get(entry, "created_at")), get(entry, "id"), entry})
		}
	}
	sort.SliceStable(chunks, func(i, j int) bool {
		if chunks[i].created != chunks[j].created {
			return chunks[i].created < chunks[j].created
		}
		return str(chunks[i].id) < str(chunks[j].id)
	})
	merged := versions[0].Copy()
	list := make([]any, len(chunks))
	for index, c := range chunks {
		list[index] = c.value
	}
	merged.Set("chunks", list)
	text, err := dumpsIndentASCII(merged)
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(clone, path), []byte(text+"\n"), 0o666); err != nil {
		return false, err
	}
	added, err := a.syncGit(clone, "add", path)
	return err == nil && added.code == 0, err
}

func typeName(value any) string {
	switch value.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case []any:
		return "list"
	case object:
		return "dict"
	}
	if isNumber(value) {
		if _, ok := asInt(value); ok {
			return "int"
		}
		return "float"
	}
	return fmt.Sprintf("%T", value)
}

// pull rebases on the remote, unioning manifest conflicts: "ok", "offline" or "conflict".
func (a *app) pull(clone string) (string, error) {
	heads, err := a.syncGit(clone, "ls-remote", "--heads", "origin")
	if err != nil {
		return "", err
	}
	if strip(heads.stdout) == "" {
		remote, err := a.syncGit(clone, "ls-remote", "origin")
		if err != nil {
			return "", err
		}
		if remote.code == 0 {
			return "ok", nil
		}
		return "offline", nil
	}
	ident, err := a.identity(clone)
	if err != nil {
		return "", err
	}
	done, err := a.syncGit(clone, append(ident, "pull", "--rebase", "--quiet", "origin", "main")...)
	if err != nil {
		return "", err
	}
	for range 20 {
		if done.code == 0 {
			return "ok", nil
		}
		diff, err := a.syncGit(clone, "diff", "--name-only", "--diff-filter=U")
		if err != nil {
			return "", err
		}
		conflicted := strings.FieldsFunc(diff.stdout, isSpace)
		if len(conflicted) == 0 {
			if strings.Contains(lower(done.stderr), "rebase") {
				return "conflict", nil
			}
			return "offline", nil
		}
		resolved := true
		for _, name := range conflicted {
			if !strings.HasSuffix(name, "/.engram/manifest.json") {
				resolved = false
				break
			}
			ok, err := a.unionManifest(clone, name)
			if err != nil {
				return "", err
			}
			if !ok {
				resolved = false
				break
			}
		}
		if !resolved {
			if _, err := a.syncGit(clone, "rebase", "--abort"); err != nil {
				return "", err
			}
			return "conflict", nil
		}
		if ident, err = a.identity(clone); err != nil {
			return "", err
		}
		if done, err = a.syncGit(clone, append(ident, "-c", "core.editor=true", "rebase", "--continue")...); err != nil {
			return "", err
		}
	}
	if _, err := a.syncGit(clone, "rebase", "--abort"); err != nil {
		return "", err
	}
	return "conflict", nil
}

// abortStaleRebase aborts a rebase an interrupted sync left (the sync lock is held, so it is stale).
func (a *app) abortStaleRebase(clone string) (bool, error) {
	if !exists(filepath.Join(clone, ".git/rebase-merge")) && !exists(filepath.Join(clone, ".git/rebase-apply")) {
		return false, nil
	}
	_, err := a.syncGit(clone, "rebase", "--abort")
	return err == nil, err
}

// syncLock takes the one sync of this machine, waiting up to wait; nil file (and no error) when another one still
// runs after it.
func (a *app) syncLock(root string, wait time.Duration) (*os.File, error) {
	file, err := lockFile(filepath.Join(root, "sync.lock"))
	if err != nil {
		return nil, err
	}
	ok, err := tryLock(file, wait, 200*time.Millisecond)
	if err != nil || !ok {
		file.Close()
		return nil, err
	}
	return file, nil
}

var throttleJunk = regexp.MustCompile(`[^a-z0-9._-]+`)

// throttlePath is the background-sync stamp of one project origin, or of the personal store alone.
func throttlePath(root, key string) string {
	return filepath.Join(root, "sync-throttle", throttleJunk.ReplaceAllString(lower(key), "_")+".stamp")
}

// throttleKey is what a sync started from cwd covers: the project's origin store, or only the personal store.
func (a *app) throttleKey(root, cwd string, repo *Repo) (string, error) {
	if repo == nil {
		common, _, err := a.git(cwd, false, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return "", err
		}
		origin, _, err := a.git(cwd, true, "config", "--get", "remote.origin.url")
		if err != nil {
			return "", err
		}
		resolved := resolve(common, a.cwd)
		repo = &Repo{ID: digestString(resolved), Origin: normalizeRemote(origin), LegacyOrigin: legacyOrigin(origin)}
	}
	if origin := storeInfo(root, repo, "project", false).Origin; origin != "" {
		return origin, nil
	}
	return PersonalSync, nil
}

// sync pulls, imports new chunks, exports new memories as chunks, commits and pushes this project and the personal
// store (project: an origin's store to sync instead of the repository's, rekey's target).
func (a *app) sync(root string, repo *Repo, project *Store) (object, error) {
	if a.seams.sync != nil {
		return a.seams.sync(root, repo, project)
	}
	config, err := syncConfig(root)
	if err != nil {
		return nil, err
	}
	if config == nil {
		return newObject("synced", false, "reason", "not configured: loomem sync --setup <url> --confirm"), nil
	}
	info := project
	if info == nil {
		info = storeInfo(root, repo, "project", false)
	}
	reason := ""
	if info.Origin == "" {
		reason = "no network origin remote: this repository's memory stays on this machine"
		if repo != nil && repo.Origin != "" {
			reason = "path-keyed store: run loomem migrate --confirm first"
		}
		info = nil
	}
	clone := filepath.Join(root, "sync")
	folder := ""
	if info != nil {
		folder = filepath.Join(clone, "projects", info.Origin)
		if err := plain(folder); err != nil {
			return nil, err
		}
	}
	now := isoformat(a.now(), false)
	var origin any
	if info != nil {
		origin = info.Origin
	}
	state := newObject("time", now, "origin", origin)
	personal := newObject("time", now, "origin", PersonalSync)
	wait := SyncLockWait
	if a.seams.syncLockWait > 0 {
		wait = a.seams.syncLockWait
	}
	lock, err := a.syncLock(root, wait)
	if err != nil {
		return nil, err
	}
	if lock == nil {
		key := PersonalSync
		if info != nil {
			key = info.Origin
		}
		stamp := throttlePath(root, key)
		if err := plain(stamp); err != nil {
			return nil, err
		}
		if err := os.Remove(stamp); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return newObject("synced", false, "reason", "another sync is still running; the next recall, save or checkpoint retries"), nil
	}
	defer lock.Close()
	err = catch(func() error {
		return a.syncLocked(root, info, storeInfo(root, repo, "personal", false), clone, folder, state, personal)
	})
	if err != nil {
		message := clipError(err)
		items := []object{personal}
		if info != nil {
			items = []object{state, personal}
		}
		for _, item := range items {
			if !truthy(get(item, "error")) {
				item.Set("error", message)
			}
			writeSyncState(root, item)
		}
		return nil, err
	}
	view := newObject("synced", syncOK(personal))
	for _, key := range []string{"exported", "error"} {
		if value, ok := personal.Get(key); ok {
			view.Set(key, value)
		}
	}
	if info == nil {
		out := newObject("synced", false, "reason", reason, "personal", view)
		for _, key := range []string{"time", "pull", "push"} {
			out.Set(key, get(personal, key))
		}
		return out, nil
	}
	out := newObject("synced", syncOK(state))
	for _, key := range state.Keys() {
		value, _ := state.Get(key)
		out.Set(key, value)
	}
	return out.Set("personal", view), nil
}

// personalChunksOK checks every chunk of the personal folder holds only this store's project and scope before the
// core imports any of it.
func personalChunksOK(folder string, store *Store) error {
	manifest, err := readJSON(filepath.Join(folder, ".engram/manifest.json"))
	if err != nil {
		return err
	}
	var chunks []any
	isList := false
	if o, ok := manifest.(object); ok {
		chunks, isList = get(o, "chunks").([]any)
	}
	if !isList {
		return valueError("Invalid personal sync manifest; nothing imported")
	}
	for _, item := range chunks {
		var name string
		isName := false
		if entry, ok := item.(object); ok {
			name, isName = get(entry, "id").(string)
		}
		if !isName || !chunkID.MatchString(name) {
			return valueError("Invalid personal chunk id in the manifest; nothing imported")
		}
		path := filepath.Join(folder, ".engram/chunks", name+".jsonl.gz")
		if err := plain(path); err != nil {
			return err
		}
		values, err := readChunk(path)
		if err != nil {
			return valueError("Unreadable or oversized personal chunk %s; nothing imported", name)
		}
		for _, value := range values {
			if foreign(value, store) {
				return valueError("Personal chunk %s holds foreign records; nothing imported", name)
			}
		}
	}
	return nil
}

var chunkID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// readChunk is a gzip JSON-lines chunk, at most ChunkLimit bytes decompressed.
func readChunk(path string) ([]any, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stream, err := gzip.NewReader(file)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, ChunkLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > ChunkLimit {
		return nil, errors.New("oversized")
	}
	if !utf8.Valid(data) {
		return nil, errors.New("invalid UTF-8")
	}
	var values []any
	for _, line := range splitlines(string(data)) {
		if strip(line) == "" {
			continue
		}
		value, err := decodeJSON([]byte(line))
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, nil
}

// personalStoreOK checks the personal store holds only personal rows, so exporting all of it exports nothing else.
func (a *app) personalStoreOK(root string, store *Store, lock *os.File) error {
	raw, err := os.MkdirTemp(filepath.Join(store.Dir, "work"), "sync-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(raw)
	path := filepath.Join(raw, "all.json")
	if _, _, err := a.runCore(root, store, []string{"export", path, "--all"}, lock, "", false); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() > ChunkLimit {
		return valueError("Personal store export exceeds the 16 MB limit; nothing exported")
	}
	payload, err := readJSON(path)
	if err != nil {
		return err
	}
	if foreign(payload, store) {
		return valueError("Foreign records in the personal store; nothing exported")
	}
	return nil
}

// syncPersonal imports, then exports, the personal store's chunks in their own folder; true when a chunk was created.
func (a *app) syncPersonal(root string, store *Store, folder string, lock *os.File) (bool, error) {
	if err := plain(folder); err != nil {
		return false, err
	}
	manifest := filepath.Join(folder, ".engram/manifest.json")
	if !exists(store.Dir) && !exists(manifest) {
		return false, nil
	}
	if err := checkStore(store, true); err != nil {
		return false, err
	}
	if err := mkdirParents(folder, 0o777); err != nil {
		return false, err
	}
	if exists(manifest) {
		if err := personalChunksOK(folder, store); err != nil {
			return false, err
		}
		if _, _, err := a.runCore(root, store, []string{"sync", "--import"}, lock, folder, false); err != nil {
			return false, err
		}
	}
	if !exists(filepath.Join(store.Dir, "data/engram.db")) {
		return false, nil
	}
	if err := a.personalStoreOK(root, store, lock); err != nil {
		return false, err
	}
	output, _, err := a.runCore(root, store, []string{"sync", "--all"}, lock, folder, false)
	return strings.Contains(output, "Created chunk"), err
}

func (a *app) syncLocked(root string, info, personalStore *Store, clone, folder string, state, personal object) error {
	recovered, err := a.abortStaleRebase(clone)
	if err != nil {
		return err
	}
	if recovered {
		state.Set("recovered", "aborted a stale rebase")
	}
	pulled, err := a.pull(clone)
	if err != nil {
		return err
	}
	state.Set("pull", pulled)
	type change struct{ label, relative string }
	var changed []change
	var pending []byte
	lock, err := a.locked(root, LockWait)
	if err != nil {
		return err
	}
	err = func() error {
		defer lock.Close()
		if info != nil {
			if pending, err = a.rekeyPending(root, info.Origin); err != nil {
				return err
			}
			if err := mkdirParents(folder, 0o777); err != nil {
				return err
			}
			if exists(filepath.Join(folder, ".engram/manifest.json")) {
				if _, _, err := a.runCore(root, info, []string{"sync", "--import"}, lock, folder, false); err != nil {
					return err
				}
			}
			exported, _, err := a.runCore(root, info, []string{"sync", "--project", info.Project}, lock, folder, false)
			if err != nil {
				return err
			}
			state.Set("exported", strings.Contains(exported, "Created chunk"))
			relative, _ := filepath.Rel(clone, folder)
			changed = append(changed, change{info.Origin, relative})
		}
		exported, err := a.syncPersonal(root, personalStore, filepath.Join(clone, PersonalSync), lock)
		if err != nil {
			if !isValueFamily(err) {
				return err
			}
			personal.Set("error", clipRunes(err.Error(), 300))
		} else {
			personal.Set("exported", exported)
		}
		changed = append(changed, change{PersonalSync, PersonalSync})
		return nil
	}()
	if err != nil {
		return err
	}
	var labels []string
	for _, c := range changed {
		status, err := a.syncGit(clone, "status", "--porcelain", "--", c.relative)
		if err != nil {
			return err
		}
		if strip(status.stdout) != "" {
			labels = append(labels, c.label)
		}
	}
	if len(labels) > 0 {
		var relatives []string
		for _, c := range changed {
			if slices.Contains(labels, c.label) {
				relatives = append(relatives, c.relative)
			}
		}
		if _, err := a.syncGit(clone, append([]string{"add", "--"}, relatives...)...); err != nil {
			return err
		}
		ident, err := a.identity(clone)
		if err != nil {
			return err
		}
		committed, err := a.syncGit(clone, append(ident, "commit", "--quiet", "-m",
			"memory: "+strings.Join(labels, " + ")+" from "+a.hostname())...)
		if err != nil {
			return err
		}
		if committed.code != 0 {
			lines := splitlines(strip(committed.stderr))
			last := "no output"
			if len(lines) > 0 {
				last = lines[len(lines)-1]
			}
			state.Set("error", "git commit in the sync clone failed: "+clipRunes(last, 200))
			if !truthy(get(personal, "error")) {
				personal.Set("error", get(state, "error"))
			}
		}
	}
	state.Set("push", "nothing")
	head, err := a.syncGit(clone, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if head.code == 0 {
		for range 3 {
			ahead, err := a.syncGit(clone, "rev-list", "--count", "origin/main..HEAD")
			if err != nil {
				return err
			}
			if ahead.code == 0 && strip(ahead.stdout) == "0" {
				break
			}
			pushed, err := a.syncGit(clone, "push", "--quiet", "origin", "HEAD:main")
			if err != nil {
				return err
			}
			if pushed.code == 0 {
				state.Set("push", "ok")
				if _, err := a.syncGit(clone, "fetch", "--quiet", "origin"); err != nil {
					return err
				}
				break
			}
			state.Set("push", "rejected")
			again, err := a.pull(clone)
			if err != nil {
				return err
			}
			if again != "ok" {
				state.Set("push", "offline or conflict")
				break
			}
		}
	}
	for _, key := range []string{"pull", "push", "recovered"} {
		if value, ok := state.Get(key); ok {
			personal.Set(key, value)
		}
	}
	if info != nil && pending != nil && syncPushed(state) {
		lock, err := a.locked(root, LockWait)
		if err != nil {
			return err
		}
		err = a.clearRekeyPending(root, info.Origin, pending)
		lock.Close()
		if err != nil {
			return err
		}
	}
	if info != nil {
		if err := writeSyncState(root, state); err != nil {
			return err
		}
	}
	return writeSyncState(root, personal)
}

// startBackgroundSync starts `sync --background` detached when sync is set up and was not started for this
// project (or, from a repository whose memory stays local, the personal store) in the last minute
// (PI_ENGRAM_SYNC=manual turns this off). Any failure is silent.
func (a *app) startBackgroundSync(root, cwd string, repo *Repo) {
	if !exists(filepath.Join(root, "sync.json")) || lookup(a.environ, "PI_ENGRAM_SYNC", "") == "manual" {
		return
	}
	legacy := filepath.Join(root, "sync-started")
	if plain(legacy) != nil {
		return
	}
	if isFile(legacy) {
		if os.Remove(legacy) != nil {
			return
		}
	}
	key, err := a.throttleKey(root, cwd, repo)
	if err != nil {
		return
	}
	stamp := throttlePath(root, key)
	if plain(stamp) != nil {
		return
	}
	if info, err := os.Stat(stamp); err == nil && a.now().Sub(info.ModTime()) < SyncInterval {
		return
	}
	if mkdir(filepath.Dir(stamp), 0o700) != nil {
		return
	}
	if touch(stamp, a.now()) != nil {
		return
	}
	command := exec.Command(a.executable, append(slices.Clone(a.executableArgs), "sync", "--background")...)
	command.Dir, command.Env = cwd, a.environ
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if a.seams.spawn != nil {
		a.seams.spawn(command)
		return
	}
	if command.Start() == nil {
		go command.Wait()
	}
}

// touch is Path.touch(): created when missing, its times set to now.
func touch(path string, now time.Time) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	file.Close()
	return os.Chtimes(path, now, now)
}
