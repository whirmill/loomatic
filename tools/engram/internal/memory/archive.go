package memory

// Backup, restore and migration (the Python's engram_app/archive.py), over SQLite's online backup API.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"modernc.org/sqlite"
)

// backupConn is the driver connection's online backup (modernc.org/sqlite's conn.NewBackup).
type backupConn interface {
	NewBackup(dstURI string) (*sqlite.Backup, error)
}

// sqliteBackup copies the database source (opened read-only) into target, as sqlite3's Connection.backup does.
// The target goes to the driver as a percent-encoded file: URI: a plain path would be cut at its first "?" (the
// rest read as parameters) and the copy written to that truncated path instead.
func sqliteBackup(source, target string) error {
	targetURI, err := fileURI(target)
	if err != nil {
		return err
	}
	db, conn, err := openSQLite(source, true, 5*time.Second)
	if err != nil {
		return err
	}
	defer db.Close()
	defer conn.Close()
	err = conn.Raw(func(driverConn any) error {
		raw, ok := driverConn.(backupConn)
		if !ok {
			return errors.New("the SQLite driver has no online backup")
		}
		backup, err := raw.NewBackup(targetURI)
		if err != nil {
			return err
		}
		for {
			more, err := backup.Step(-1)
			if err != nil {
				backup.Finish()
				return err
			}
			if !more {
				break
			}
		}
		return backup.Finish()
	})
	return sqliteError(err)
}

// quickCheck is PRAGMA quick_check's first row ("ok" for a sound database).
func quickCheck(database string, readOnly bool) (string, error) {
	db, conn, err := openSQLite(database, readOnly, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer db.Close()
	defer conn.Close()
	var answer any
	if err := conn.QueryRowContext(context.Background(), "PRAGMA quick_check").Scan(&answer); err != nil {
		return "", sqliteError(err)
	}
	return str(answer), nil
}

// createExclusive makes an empty 0600 file that must not exist (and is never a symlink).
func createExclusive(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	return file.Close()
}

func randomHex(n int) string {
	data := make([]byte, n)
	rand.Read(data)
	return hex.EncodeToString(data)
}

// backup copies the store's database (consistently, online) to backups/<key>/<stamp>-<uuid>.sqlite with a metadata
// file.
func (a *app) backup(root string, store *Store) (object, error) {
	if err := checkStore(store, false); err != nil {
		return nil, err
	}
	source := filepath.Join(store.Dir, "data/engram.db")
	if !exists(source) {
		return nil, valueError("No database to back up")
	}
	directory := filepath.Join(root, "backups", store.Key)
	if err := plain(directory); err != nil {
		return nil, err
	}
	if err := mkdir(directory, 0o700); err != nil {
		return nil, err
	}
	name := a.now().UTC().Format("20060102T150405Z-") + randomHex(16)
	target := filepath.Join(directory, name+".sqlite")
	if err := createExclusive(target); err != nil {
		return nil, err
	}
	if err := sqliteBackup(source, target); err != nil {
		return nil, err
	}
	check, err := quickCheck(target, false)
	if err != nil {
		return nil, err
	}
	if check != "ok" {
		return nil, valueError("Backup integrity check failed")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return nil, err
	}
	metadata := newObject("core_version", Version, "project", store.Project, "scope", store.Scope, "sha256", digest(data))
	if err := atomicJSON(filepath.Join(directory, name+".json"), metadata); err != nil {
		return nil, err
	}
	out := newObject("backup_id", name, "scope", store.Scope, "path", target)
	for _, key := range metadata.Keys() {
		value, _ := metadata.Get(key)
		out.Set(key, value)
	}
	return out, nil
}

var backupID = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[a-f0-9]{32}$`)

// restore copies a backup of this store into its empty data directory: never over existing data or sidecars, never a
// backup of another store, version or content.
func (a *app) restore(root string, store *Store, name string) (object, error) {
	if !backupID.MatchString(name) {
		return nil, valueError("Use the backup_id returned by backup, not an arbitrary file path")
	}
	directory := filepath.Join(root, "backups", store.Key)
	path := filepath.Join(directory, name+".sqlite")
	if err := plain(path); err != nil {
		return nil, err
	}
	data, err := readJSON(filepath.Join(directory, name+".json"))
	if err != nil {
		return nil, err
	}
	metadata, ok := data.(object)
	mismatch := !ok || !isStr(get(metadata, "core_version"), Version) || !isStr(get(metadata, "project"), store.Project) ||
		!isStr(get(metadata, "scope"), store.Scope)
	if !mismatch {
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		mismatch = !isStr(get(metadata, "sha256"), digest(content))
	}
	if mismatch {
		return nil, valueError("Backup scope/version/hash mismatch")
	}
	if err := checkStore(store, false); err != nil {
		return nil, err
	}
	destination := filepath.Join(store.Dir, "data/engram.db")
	for _, candidate := range []string{destination, destination + "-wal", destination + "-shm", destination + "-journal"} {
		if exists(candidate) {
			return nil, valueError("Restore only supports an empty destination; existing data/sidecars are never overwritten")
		}
	}
	check, err := quickCheck(path, true)
	if err != nil {
		return nil, err
	}
	if check != "ok" {
		return nil, valueError("Backup integrity check failed")
	}
	db, conn, err := openSQLite(path, true, 5*time.Second)
	if err != nil {
		return nil, err
	}
	var found any
	err = conn.QueryRowContext(context.Background(), "SELECT 1 FROM observations WHERE project IS NULL OR project != ? "+
		"OR scope != ? LIMIT 1", store.Project, store.Scope).Scan(&found)
	conn.Close()
	db.Close()
	if err == nil {
		return nil, valueError("Backup contains foreign observations")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, sqliteError(err)
	}
	if err := checkStore(store, true); err != nil {
		return nil, err
	}
	if err := createExclusive(destination); err != nil {
		return nil, err
	}
	if err := sqliteBackup(path, destination); err != nil {
		return nil, err
	}
	return newObject("restored", name, "scope", store.Scope, "path", destination), nil
}

// migrate moves a path-keyed project store to the origin key; a plan without --confirm.
func (a *app) migrate(root string, repo *Repo, lock *os.File, confirm bool) (object, error) {
	if repo.Origin == "" {
		return newObject("migrated", false, "reason", "no network origin remote: the path-keyed store is this repository's identity"), nil
	}
	if current := storeInfo(root, repo, "project", false).Origin; current != "" && current != repo.Origin {
		return newObject("migrated", false, "reason", "the project store is on its former origin key "+current+
			": loomem rekey --from "+current+" --to "+repo.Origin+" --confirm moves it", "origin", repo.Origin), nil
	}
	old := storeInfo(root, repo, "project", true)
	key := originKey(repo)
	target := &Store{Key: key, Dir: filepath.Join(root, "projects", key), Scope: "project", Project: "repo-" + key, Origin: repo.Origin}
	if exists(target.Dir) {
		return newObject("migrated", false, "reason", "already on the origin identity", "origin", repo.Origin), nil
	}
	if !exists(old.Dir) {
		return newObject("migrated", false, "reason", "no path-keyed store to migrate", "origin", repo.Origin), nil
	}
	rows, err := a.records(root, old, lock)
	if err != nil {
		return nil, err
	}
	count := len(rows)
	plan := newObject("origin", repo.Origin, "from", old.Project, "to", target.Project, "notes", count)
	if !confirm {
		return merge(newObject("dry_run", true), plan).Set("next", "loomem migrate --confirm"), nil
	}
	var saved object
	if exists(filepath.Join(old.Dir, "data/engram.db")) {
		if saved, err = a.backup(root, old); err != nil {
			return nil, err
		}
	}
	raw, err := os.MkdirTemp(filepath.Join(old.Dir, "work"), "migrate-")
	if err != nil {
		return nil, err
	}
	err = func() error {
		defer os.RemoveAll(raw)
		path := filepath.Join(raw, "export.json")
		if _, _, err := a.runCore(root, old, []string{"export", path, "--project", old.Project}, lock, "", false); err != nil {
			return err
		}
		data, err := readJSON(path)
		if err != nil {
			return err
		}
		if o, ok := data.(object); ok {
			for _, key := range o.Keys() {
				section, _ := o.Get(key)
				list, _ := section.([]any)
				for _, item := range list {
					if row, ok := item.(object); ok && isStr(get(row, "project"), old.Project) {
						row.Set("project", target.Project)
					}
				}
			}
		}
		if err := atomicJSON(path, data); err != nil {
			return err
		}
		if err := checkStore(target, true); err != nil {
			return err
		}
		_, _, err = a.runCore(root, target, []string{"import", path}, lock, "", false)
		return err
	}()
	if err != nil {
		return nil, err
	}
	moved, err := a.records(root, target, lock)
	if err != nil {
		return nil, err
	}
	if len(moved) != count {
		return nil, valueError("Migration copied %d of %d notes; both stores kept, nothing renamed", len(moved), count)
	}
	kept := filepath.Join(filepath.Dir(old.Dir), old.Key+".migrated-"+a.now().UTC().Format("20060102T150405Z"))
	if err := os.Rename(old.Dir, kept); err != nil {
		return nil, err
	}
	var backupIDValue any
	if saved != nil {
		backupIDValue = get(saved, "backup_id")
	}
	return merge(newObject("migrated", true), plan).Set("backup_id", backupIDValue).Set("legacy_kept", kept), nil
}

// merge is {**into, **from}: from's keys set on into, in order.
func merge(into, from object) object {
	for _, key := range from.Keys() {
		value, _ := from.Get(key)
		into.Set(key, value)
	}
	return into
}
