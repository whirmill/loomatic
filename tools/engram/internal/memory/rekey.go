package memory

// Copying a project's store to another origin key, for a renamed or moved repository (the Python's
// engram_app/rekey.py). The source is only read; the import runs in a staged copy of the target, checked complete and
// only then promoted under the root lock, so the target is never left half-written.

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	staging = ".rekey-"       // rekey's workspace under projects/
	aside   = "data.replaced" // a target store's data set aside between the two renames of a promotion
)

// databaseFiles are seeded from the backup, not copied.
var databaseFiles = []string{"engram.db", "engram.db-wal", "engram.db-shm", "engram.db-journal"}

// originStore is the project store of a normalized origin.
func originStore(root, origin string) *Store {
	key := digestString("origin:" + origin)
	return &Store{Key: key, Dir: filepath.Join(root, "projects", key), Scope: "project", Project: "repo-" + key, Origin: origin}
}

func parseOrigin(value, option string) (string, error) {
	origin := normalizeRemote(value)
	if origin == "" && option == "--from" {
		origin = legacyOrigin(value) // a store under a pre-#428 key the normalization no longer gives still moves
	}
	if origin == "" {
		return "", valueError("%s must be a network origin: a remote URL or host/owner/repo", option)
	}
	return origin, nil
}

// exportPayload is the store's scoped core export (soft-deleted rows included); an empty object when it is empty.
func (a *app) exportPayload(root string, store *Store, lock *os.File, path string) (object, error) {
	if !exists(filepath.Join(store.Dir, "data/engram.db")) {
		return newObject(), nil
	}
	_, ok, err := a.runCore(root, store, []string{"export", path, "--project", store.Project}, lock, "", true)
	if err != nil {
		return nil, err
	}
	if !ok {
		return newObject(), nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > ChunkLimit {
		return nil, valueError("Scoped export exceeds the 16 MB limit; nothing copied")
	}
	data, err := readJSON(path)
	if err != nil {
		return nil, err
	}
	payload, ok := data.(object)
	if ok {
		if observations := get(payload, "observations"); truthy(observations) {
			_, ok = observations.([]any)
		}
	}
	if !ok {
		return nil, valueError("Unsupported core export format; nothing copied")
	}
	if foreign(payload, store) {
		return nil, valueError("Foreign records in an isolated store; nothing copied")
	}
	return payload, nil
}

// observations is `payload.get("observations") or []` as rows.
func observations(payload object) []object {
	list, _ := get(payload, "observations").([]any)
	rows := make([]object, 0, len(list))
	for _, item := range list {
		rows = append(rows, item.(object))
	}
	return rows
}

// noteIdentity is a note across stores: its sync id, else its content.
func noteIdentity(row object) string {
	if id := get(row, "sync_id"); truthy(id) {
		return str(id)
	}
	return dumps([]any{get(row, "type"), get(row, "topic_key"), get(row, "title"), get(row, "content")})
}

// revision is int(row.get("revision_count") or 0).
func revision(row object) int64 {
	value := get(row, "revision_count")
	if !truthy(value) {
		return 0
	}
	if number, ok := asInt(value); ok {
		return number
	}
	if isNumber(value) {
		return int64(asFloat(value))
	}
	if text, ok := value.(string); ok {
		if number, ok := pyInt(strings.TrimFunc(text, isSpace)); ok {
			return int64(number)
		}
		panic(pyErrorf("ValueError", "invalid literal for int() with base 10"))
	}
	panic(pyErrorf("TypeError", "int() argument must be a string or a number"))
}

// missingRows are the rows present lacks, or holds at an older revision.
func missingRows(rows, present []object) []object {
	revisions := map[string]int64{}
	for _, row := range present {
		revisions[noteIdentity(row)] = revision(row)
	}
	var out []object
	for _, row := range rows {
		held, ok := revisions[noteIdentity(row)]
		if !ok || revision(row) > held {
			out = append(out, row)
		}
	}
	return out
}

// topicCollisions are topics active on both sides under different notes.
func topicCollisions(rows, present []object) []any {
	held := map[string]map[string]bool{}
	for _, row := range present {
		if topic := get(row, "topic_key"); truthy(topic) && !truthy(get(row, "deleted_at")) {
			if held[str(topic)] == nil {
				held[str(topic)] = map[string]bool{}
			}
			held[str(topic)][noteIdentity(row)] = true
		}
	}
	found := map[string]bool{}
	for _, row := range rows {
		topic := get(row, "topic_key")
		if !truthy(topic) || truthy(get(row, "deleted_at")) {
			continue
		}
		if identities, ok := held[str(topic)]; ok && !identities[noteIdentity(row)] {
			found[str(topic)] = true
		}
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	out := []any{}
	for _, name := range names {
		out = append(out, name)
	}
	return out
}

// clearStaging removes the workspaces an interrupted rekey left (under the root lock).
func clearStaging(root string) error {
	stale, _ := filepath.Glob(filepath.Join(root, "projects", staging+"*"))
	for _, path := range stale {
		if err := plain(path); err != nil {
			return err
		}
		if !isDir(path) {
			return pyErrorf("NotADirectoryError", "not a directory")
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

// recover puts back the data a rekey interrupted between its two renames left aside; true when it did.
func recoverAside(store *Store) (bool, error) {
	setAside, data := filepath.Join(store.Dir, aside), filepath.Join(store.Dir, "data")
	for _, path := range []string{setAside, data} {
		if err := plain(path); err != nil {
			return false, err
		}
	}
	if !exists(setAside) {
		return false, nil
	}
	if exists(data) {
		return false, valueError("An interrupted rekey left %s/ beside data/ in a store (%s); compare them with its "+
			"backups by hand and remove one before rekeying again", aside, store.Dir)
	}
	return true, os.Rename(setAside, data)
}

// copyFile is shutil.copy2: the content, the mode and the times.
func copyFile(source, target string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chmod(target, info.Mode().Perm()); err != nil {
		return err
	}
	return os.Chtimes(target, info.ModTime(), info.ModTime())
}

// copyTree is shutil.copytree with copy2.
func copyTree(source, target string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if err := os.Mkdir(target, info.Mode().Perm()); err != nil {
		return err
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from, to := filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name())
		if entry.IsDir() {
			err = copyTree(from, to)
		} else {
			err = copyFile(from, to)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// seed starts the staged store as a copy of the target's data: its database from the backup just taken under the
// lock, the data directory's other files as they are.
func seed(stage, store *Store, saved object) error {
	source, target := filepath.Join(store.Dir, "data"), filepath.Join(stage.Dir, "data")
	if exists(source) {
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if containsString(databaseFiles, name) {
				continue
			}
			item := filepath.Join(source, name)
			if err := plain(item); err != nil {
				return err
			}
			if isDir(item) {
				err = copyTree(item, filepath.Join(target, name))
			} else {
				err = copyFile(item, filepath.Join(target, name))
			}
			if err != nil {
				return err
			}
		}
	}
	if saved != nil {
		return sqliteBackup(get(saved, "path").(string), filepath.Join(target, "engram.db"))
	}
	return nil
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// promote makes the staged, verified store the target: one rename for a new store; for an existing one its data
// directory swapped for the staged one (rolled back if the second rename fails), its home kept.
func (a *app) promote(stage, store *Store, existed bool, workspace string) error {
	rename := os.Rename
	if a.seams.rename != nil {
		rename = a.seams.rename
	}
	if !existed {
		if exists(store.Dir) {
			return valueError("The --to store appeared during the rekey; nothing promoted")
		}
		return rename(stage.Dir, store.Dir)
	}
	data, setAside := filepath.Join(store.Dir, "data"), filepath.Join(store.Dir, aside)
	if exists(data) {
		if err := rename(data, setAside); err != nil {
			return err
		}
	}
	if err := rename(filepath.Join(stage.Dir, "data"), data); err != nil {
		if exists(setAside) && !exists(data) {
			os.Rename(setAside, data)
		}
		return err
	}
	if exists(setAside) {
		return rename(setAside, filepath.Join(workspace, "replaced"))
	}
	return nil
}

// rekey copies the store of origin source to origin target: a plan without confirm, a no-op once done.
func (a *app) rekey(root, source, target string, lock *os.File, confirm bool) (object, error) {
	from, err := parseOrigin(source, "--from")
	if err != nil {
		return nil, err
	}
	to, err := parseOrigin(target, "--to")
	if err != nil {
		return nil, err
	}
	old, store := originStore(root, from), originStore(root, to)
	if old.Origin == store.Origin {
		return nil, valueError("--from and --to name the same origin")
	}
	plan := newObject("from", old.Origin, "to", store.Origin, "from_project", old.Project, "to_project", store.Project)
	if err := clearStaging(root); err != nil {
		return nil, err
	}
	recovered, err := recoverAside(store)
	if err != nil {
		return nil, err
	}
	if recovered {
		plan.Set("recovered", "put back the notes an interrupted rekey left in "+aside+"/ of the --to store")
	}
	if !exists(old.Dir) {
		return merge(newObject("rekeyed", false), plan).Set("reason", "no store for --from on this machine (a "+
			"path-keyed store: loomem migrate --confirm in its checkout first; notes from another machine: sync "+
			"there first)"), nil
	}
	if _, err := recoverAside(old); err != nil {
		return nil, err
	}
	if err := checkStore(old, false); err != nil {
		return nil, err
	}
	existed := exists(store.Dir)
	if existed {
		if err := checkStore(store, false); err != nil {
			return nil, err
		}
	}
	workspace, err := os.MkdirTemp(filepath.Join(root, "projects"), staging)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workspace)
	return a.copyStore(root, old, store, plan, existed, workspace, lock, confirm)
}

func (a *app) copyStore(root string, old, store *Store, plan object, existed bool, workspace string, lock *os.File,
	confirm bool) (object, error) {
	work := filepath.Join(workspace, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		return nil, err
	}
	payload, err := a.exportPayload(root, old, lock, filepath.Join(work, "from.json"))
	if err != nil {
		return nil, err
	}
	rows := observations(payload)
	var present []object
	if existed {
		current, err := a.exportPayload(root, store, lock, filepath.Join(work, "to.json"))
		if err != nil {
			return nil, err
		}
		present = observations(current)
	}
	todo := missingRows(rows, present)
	notes := 0
	for _, row := range rows {
		if !truthy(get(row, "deleted_at")) {
			notes++
		}
	}
	collisions := topicCollisions(todo, present)
	plan.Set("notes", notes).Set("rows", len(rows)).Set("to_copy", len(todo)).Set("target_existed", existed).
		Set("topic_collisions", collisions)
	if len(rows) == 0 {
		return merge(newObject("rekeyed", false), plan).Set("reason", "the --from store holds no notes"), nil
	}
	if len(todo) == 0 {
		return merge(newObject("rekeyed", false), plan).Set("reason", "already rekeyed: every note and revision of "+
			"--from is under --to"), nil
	}
	if len(collisions) > 0 {
		plan.Set("warning", strings.Join([]string{str(len(collisions)), " topic(s) are active in both stores under different notes " +
			"(listed in topic_collisions): --to will hold both, and a save to such a topic is refused as ambiguous " +
			"until one note is gone"}, ""))
	}
	if !confirm {
		return merge(newObject("dry_run", true), plan).Set("next", "loomem rekey --from "+old.Origin+" --to "+
			store.Origin+" --confirm"), nil
	}
	var saved object
	if exists(filepath.Join(store.Dir, "data/engram.db")) {
		if saved, err = a.backup(root, store); err != nil {
			return nil, err
		}
	}
	promoting := false
	err = catch(func() error {
		stage := *store
		stage.Dir = filepath.Join(workspace, "store")
		if err := checkStore(&stage, true); err != nil {
			return err
		}
		if err := seed(&stage, store, saved); err != nil {
			return err
		}
		for _, section := range []string{"sessions", "observations", "prompts"} {
			list, _ := get(payload, section).([]any)
			for _, item := range list {
				item.(object).Set("project", store.Project)
			}
		}
		path := filepath.Join(work, "import.json")
		if err := atomicJSON(path, payload); err != nil {
			return err
		}
		if _, _, err := a.runCore(root, &stage, []string{"import", path}, lock, "", false); err != nil {
			return err
		}
		after, err := a.exportPayload(root, &stage, lock, filepath.Join(work, "after.json"))
		if err != nil {
			return err
		}
		left, lost := missingRows(rows, observations(after)), missingRows(present, observations(after))
		if len(left) > 0 || len(lost) > 0 {
			message := "the import copied " + str(len(rows)-len(left)) + " of " + str(len(rows)) + " rows"
			if len(lost) > 0 {
				message += " and lost or downgraded " + str(len(lost)) + " rows of --to"
			}
			return &ValueError{Message: message}
		}
		promoting = true
		return a.promote(&stage, store, existed, workspace)
	})
	if err != nil {
		message := "Rekey failed (" + clipError(err) + "); the --from store is unchanged"
		if !promoting {
			message += ", nothing was promoted to --to"
		}
		if saved != nil {
			message += "; the --to store was backed up first (" + str(get(saved, "backup_id")) + ")"
		}
		return nil, &ValueError{Message: message}
	}
	var backupIDValue any
	if saved != nil {
		backupIDValue = get(saved, "backup_id")
	}
	return merge(newObject("rekeyed", true), plan).Set("backup_id", backupIDValue), nil
}
