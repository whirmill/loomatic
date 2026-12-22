package memory

// A repository's store and calls to the core (the Python's engram_app/store.py).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite" // the "sqlite" driver: read-only metadata reads, backups, restores, quick_check
)

// Store is one isolated Engram store (store_info's dict).
type Store struct {
	Key, Dir, Scope, Project string
	Origin                   string // "" is None: a path-keyed or personal store
}

func originKey(repo *Repo) string {
	if repo == nil || repo.Origin == "" {
		return ""
	}
	return digestString("origin:" + repo.Origin)
}

// storeInfo is the store of a scope: a repository with an origin uses the origin key unless only its older
// path-keyed store exists (until `migrate --confirm` moves it); legacy asks for the path-keyed one. A store a
// repository with a current origin has under its pre-#428 origin key (legacyOrigin), while it has none under the
// current one, keeps serving it (until `rekey` moves it; status and the doctor name the command, formerKeyNotice). A
// remote the current normalization refuses never gets the pre-#428 key: its legacyOrigin may be another repository's
// valid origin, whose store it must never bind to.
func storeInfo(root string, repo *Repo, scope string, legacy bool) *Store {
	if scope == "personal" {
		return &Store{Key: "personal", Dir: filepath.Join(root, "personal"), Scope: scope, Project: "pi-personal"}
	}
	key, origin := originKey(repo), ""
	if key != "" {
		origin = repo.Origin
	}
	if !legacy && repo != nil && repo.LegacyOrigin != "" && repo.LegacyOrigin != repo.Origin &&
		key != "" && !exists(filepath.Join(root, "projects", key)) {
		if former := digestString("origin:" + repo.LegacyOrigin); exists(filepath.Join(root, "projects", former)) {
			key, origin = former, repo.LegacyOrigin
		}
	}
	if legacy || key == "" || (!exists(filepath.Join(root, "projects", key)) && exists(filepath.Join(root, "projects", repo.ID))) {
		key = repo.ID
	}
	store := &Store{Key: key, Dir: filepath.Join(root, "projects", key), Scope: scope, Project: "repo-" + key}
	if key != repo.ID {
		store.Origin = origin
	}
	return store
}

// formerKeyNotice names the rekey when the project store serving repo is under another origin key than its current
// origin (its pre-#428 key); "" otherwise.
func formerKeyNotice(store *Store, repo *Repo) string {
	if store == nil || repo == nil || repo.Origin == "" || store.Origin == "" || store.Origin == repo.Origin {
		return ""
	}
	return "the project store is on its former origin key " + store.Origin + ": loomem rekey --from " + store.Origin +
		" --to " + repo.Origin + " --confirm moves it"
}

func (s *Store) expected() object {
	return newObject("format", 1, "core_version", Version, "scope", s.Scope, "project", s.Project)
}

// checkStore refuses a store with a symlink, another identity or core version, or an interrupted rekey's
// data.replaced/; with create it makes the store and its data, home and work directories.
func checkStore(store *Store, create bool) error {
	directory := store.Dir
	if err := plain(directory); err != nil {
		return err
	}
	if exists(directory) {
		var link error
		filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || path == directory {
				return nil
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				link = valueError("Memory paths must not contain symlinks")
				return filepath.SkipAll
			}
			return nil
		})
		if link != nil {
			return link
		}
		marker := filepath.Join(directory, "store.json")
		if !exists(marker) {
			return valueError("Store identity/core version mismatch; back up before any deliberate migration")
		}
		data, err := readJSON(marker)
		if err != nil {
			return err
		}
		if !pyEq(data, store.expected()) {
			return valueError("Store identity/core version mismatch; back up before any deliberate migration")
		}
		if exists(filepath.Join(directory, "data.replaced")) {
			if exists(filepath.Join(directory, "data")) {
				return valueError("An interrupted rekey left data.replaced/ beside data/ in this store (%s); compare them "+
					"with the store's backups by hand and remove one: rekey cannot choose between them", directory)
			}
			return valueError("An interrupted rekey left this store's notes in data.replaced/ (%s); rerun a rekey "+
				"naming this store (--from or --to; a dry run is enough) to put them back", directory)
		}
	} else if create {
		if err := os.Mkdir(directory, 0o700); err != nil {
			return err
		}
		if err := atomicJSON(filepath.Join(directory, "store.json"), store.expected()); err != nil {
			return err
		}
	}
	if create {
		for _, name := range []string{"data", "home", "work"} {
			if err := mkdir(filepath.Join(directory, name), 0o700); err != nil {
				return err
			}
		}
	}
	return nil
}

// coreEnvironment is the core's whole environment: PATH, TMPDIR, LANG and LC_ALL inherited, a home and data
// directory inside the store, no update check, no cloud sync; nothing else (no credential, no foreign endpoint).
func (a *app) coreEnvironment(store *Store) []string {
	var env []string
	for _, key := range []string{"PATH", "TMPDIR", "LANG", "LC_ALL"} {
		if value, ok := lookupSet(a.environ, key); ok {
			env = append(env, key+"="+value)
		}
	}
	home := filepath.Join(store.Dir, "home")
	return append(env, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local/share"), "ENGRAM_DATA_DIR="+filepath.Join(store.Dir, "data"),
		"ENGRAM_PROJECT="+store.Project, "ENGRAM_NO_UPDATE_CHECK=1", "ENGRAM_CLOUD_AUTOSYNC=0")
}

// CoreTimeout bounds one core run.
const CoreTimeout = 30 * time.Second

// orphanDatabase is where Engram's automatic recovery would look for a database to adopt.
const orphanDatabase = "/.engram/engram.db"

// runCore runs the verified core on the store (created if needed) with the root lock passed along; its stdout. With
// unknownOK an "unknown project" refusal of this store's project is "no records" (ok false).
func (a *app) runCore(root string, store *Store, args []string, lock *os.File, cwd string, unknownOK bool) (string, bool, error) {
	if a.seams.runCore != nil {
		return a.seams.runCore(root, store, args, lock, cwd, unknownOK)
	}
	return a.realRunCore(root, store, args, lock, cwd, unknownOK)
}

func (a *app) realRunCore(root string, store *Store, args []string, lock *os.File, cwd string, unknownOK bool) (string, bool, error) {
	binary, _, err := a.verifiedBinary(root)
	if err != nil {
		return "", false, err
	}
	if err := checkStore(store, true); err != nil {
		return "", false, err
	}
	orphan := orphanDatabase
	if a.seams.orphan != "" {
		orphan = a.seams.orphan
	}
	if !exists(filepath.Join(store.Dir, "data/engram.db")) && exists(orphan) {
		return "", false, valueError("Root-level orphan database exists; refusing Engram's automatic recovery")
	}
	if cwd == "" {
		cwd = filepath.Join(store.Dir, "work")
	}
	timeout := CoreTimeout
	if a.seams.coreTimeout > 0 {
		timeout = a.seams.coreTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, binary, args...)
	command.Dir, command.Env = cwd, a.coreEnvironment(store)
	if lock != nil {
		command.ExtraFiles = []*os.File{lock}
	}
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = time.Second
	err = command.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return "", false, valueError("Engram timed out; write outcome may be unknown. Search/read before retrying")
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return "", false, err
		}
		if unknownOK && strip(universalNewlines(stderr.String())) == "engram: unknown project: "+store.Project {
			return "", false, nil
		}
		return "", false, valueError("Engram failed (exit %d); payload/diagnostics suppressed. Do not blindly retry writes",
			returnCode(exit))
	}
	return universalNewlines(stdout.String()), true, nil
}

// returnCode is subprocess's returncode: the exit status, or minus the signal that killed the process.
func returnCode(exit *exec.ExitError) int {
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal())
	}
	return exit.ExitCode()
}

// ExportLimit is the largest scoped export read (16 MB).
const ExportLimit = 16_000_000

// records is the store's active rows from the core's scoped JSON export (the reference read).
func (a *app) records(root string, store *Store, lock *os.File) ([]object, error) {
	if a.seams.records != nil {
		return a.seams.records(root, store, lock)
	}
	if err := checkStore(store, false); err != nil {
		return nil, err
	}
	if !exists(filepath.Join(store.Dir, "data/engram.db")) {
		return nil, nil
	}
	raw, err := os.MkdirTemp(filepath.Join(store.Dir, "work"), "read-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(raw)
	path := filepath.Join(raw, "records.json")
	_, ok, err := a.runCore(root, store, []string{"export", path, "--project", store.Project}, lock, "", true)
	if err != nil || !ok {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > ExportLimit {
		return nil, valueError("Scoped export exceeds the 16 MB read limit; no partial records returned")
	}
	payload, err := readJSON(path)
	if err != nil {
		return nil, err
	}
	var values []any
	isList := false
	if o, ok := payload.(object); ok {
		values, isList = get(o, "observations").([]any)
	}
	if !isList {
		return nil, valueError("Unsupported core export format")
	}
	rows := make([]object, 0, len(values))
	for _, value := range values {
		row, ok := value.(object)
		if !ok || !isStr(get(row, "project"), store.Project) || !isStr(get(row, "scope"), store.Scope) {
			return nil, valueError("Foreign-scope records in isolated store; refusing disclosure")
		}
		rows = append(rows, row)
	}
	active := make([]object, 0, len(rows))
	for _, row := range rows {
		if !truthy(get(row, "deleted_at")) {
			active = append(active, row)
		}
	}
	return active, nil
}

// metadataColumns are what recall reads from the pinned core's SQLite schema (table observations, INTEGER PRIMARY
// KEY id), with the export's semantics; any mismatch or SQLite error falls back to the scoped core export.
var metadataColumns = []string{"id", "project", "scope", "type", "title", "topic_key", "updated_at", "deleted_at"}

// ReadTimeout is how long SQLite waits on a foreign lock before recall falls back.
const ReadTimeout = 2 * time.Second

// metadataSupported is true when observations has the INTEGER PRIMARY KEY id and the columns recall reads.
func (a *app) metadataSupported(db *sql.Conn) (bool, error) {
	if a.seams.metadataSupported != nil {
		return a.seams.metadataSupported(db)
	}
	rows, err := db.QueryContext(context.Background(), "PRAGMA table_info(observations)")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	type column struct {
		kind string
		pk   int64
	}
	columns := map[string]column{}
	for rows.Next() {
		var cid, notNull, pk any
		var name, kind, fallback any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &fallback, &pk); err != nil {
			return false, err
		}
		primary, _ := asInt(pk)
		columns[str(name)] = column{strings.ToUpper(str(kind)), primary}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if id, ok := columns["id"]; !ok || id.kind != "INTEGER" || id.pk != 1 {
		return false, nil
	}
	for _, name := range append(append([]string{}, metadataColumns...), "content") {
		if _, ok := columns[name]; !ok {
			return false, nil
		}
	}
	return true, nil
}

// readOnlySafe is true when a read-only open creates no file: a rollback-journal database, or a WAL database whose
// -wal and -shm files the core already left.
func readOnlySafe(database string) (bool, error) {
	stream, err := os.Open(database)
	if err != nil {
		return false, err
	}
	header := make([]byte, 100)
	count, _ := readFull(stream, header)
	stream.Close()
	if count < 100 || !strings.HasPrefix(string(header), "SQLite format 3\x00") {
		return false, nil
	}
	if header[18] == 2 || header[19] == 2 {
		return isFile(database+"-wal") && isFile(database+"-shm"), nil
	}
	return true, nil
}

func readFull(file *os.File, buffer []byte) (int, error) {
	total := 0
	for total < len(buffer) {
		n, err := file.Read(buffer[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// fileURI is path.as_uri() for an absolute path: every byte but the unreserved ones and "/" percent-encoded. A
// relative path is a ValueError, as as_uri() raises.
func fileURI(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", valueError("relative path can't be expressed as a file URI")
	}
	var out strings.Builder
	out.WriteString("file://")
	for index := 0; index < len(path); index++ {
		c := path[index]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_.-~/", c) >= 0 {
			out.WriteByte(c)
		} else {
			fmt.Fprintf(&out, "%%%02X", c)
		}
	}
	return out.String(), nil
}

// sqliteError marks an error of the SQLite driver as sqlite3's exception kind.
func sqliteError(err error) error {
	if err == nil {
		return nil
	}
	var py *PyError
	if errors.As(err, &py) {
		return err
	}
	text := err.Error()
	switch {
	case strings.Contains(text, "not a database"), strings.Contains(text, "malformed"), strings.Contains(text, "corrupt"):
		return pyError("DatabaseError", err)
	}
	return pyError("OperationalError", err)
}

// openSQLite opens one connection to database: read-only (mode=ro, busy timeout) or read-write.
func openSQLite(database string, readOnly bool, timeout time.Duration) (*sql.DB, *sql.Conn, error) {
	uri, err := fileURI(database)
	if err != nil {
		return nil, nil, err
	}
	dsn := uri + fmt.Sprintf("?_pragma=busy_timeout(%d)", timeout.Milliseconds())
	if readOnly {
		dsn = uri + fmt.Sprintf("?mode=ro&_pragma=busy_timeout(%d)", timeout.Milliseconds())
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, nil, sqliteError(err)
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(context.Background())
	if err != nil {
		db.Close()
		return nil, nil, sqliteError(err)
	}
	return db, conn, nil
}

// handle is one open SQLite connection.
type handle struct {
	db   *sql.DB
	conn *sql.Conn
}

func (h *handle) close() {
	if h != nil {
		h.conn.Close()
		h.db.Close()
	}
}

// metadataRows are the store's rows (metadata columns only) and the open read-only connection, or nil to fall back.
func (a *app) metadataRows(database string, store *Store) (*handle, []object, error) {
	safe, err := readOnlySafe(database)
	if err != nil || !safe {
		return nil, nil, err
	}
	timeout := ReadTimeout
	if a.seams.readTimeout > 0 {
		timeout = a.seams.readTimeout
	}
	db, conn, err := openSQLite(database, true, timeout)
	if err != nil {
		return nil, nil, nil
	}
	h := &handle{db, conn}
	supported, err := a.metadataSupported(conn)
	if err != nil || !supported {
		h.close()
		return nil, nil, nil
	}
	rows, err := conn.QueryContext(context.Background(), "SELECT "+strings.Join(metadataColumns, ", ")+
		" FROM observations WHERE project = ? ORDER BY id", store.Project)
	if err != nil {
		h.close()
		return nil, nil, nil
	}
	var out []object
	for rows.Next() {
		values := make([]any, len(metadataColumns))
		pointers := make([]any, len(values))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			rows.Close()
			h.close()
			return nil, nil, nil
		}
		row := newObject()
		for index, name := range metadataColumns {
			row.Set(name, values[index])
		}
		out = append(out, row)
	}
	if rows.Err() != nil || rows.Close() != nil {
		h.close()
		return nil, nil, nil
	}
	return h, out, nil
}

// Listing is one store's active rows in export order; a row's content is read only when asked for.
type Listing struct {
	Rows     []object
	handle   *handle
	project  string
	fallback func() ([]object, error)
	exported map[string]string
	read     map[string]string
	app      *app
}

// idKey is a row id as a dict key (1 and 1.0 are one key).
func idKey(value any) string {
	if number, ok := asInt(value); ok {
		return fmt.Sprint(number)
	}
	return str(value)
}

// Content is the row's body (read from SQLite once; the export's bodies after a failed read).
func (l *Listing) Content(row object) (string, error) {
	if l.app != nil && l.app.seams.content != nil {
		l.app.seams.content(row)
	}
	if l.handle == nil || row.Has("content") {
		return getStr(row, "content"), nil
	}
	key := idKey(get(row, "id"))
	if _, done := l.read[key]; l.exported == nil && !done {
		var found any
		err := l.handle.conn.QueryRowContext(context.Background(), "SELECT content FROM observations WHERE id = ? AND project = ?",
			sqlValue(get(row, "id")), l.project).Scan(&found)
		switch {
		case err == nil:
			l.read[key] = ""
			if truthy(found) {
				l.read[key] = str(found)
			}
		case errors.Is(err, sql.ErrNoRows):
			l.read[key] = ""
		default:
			if l.fallback == nil {
				return "", valueError("Engram store read failed; payload/diagnostics suppressed")
			}
			rows, err := l.fallback()
			if err != nil {
				return "", err
			}
			l.exported = map[string]string{}
			for _, item := range rows {
				l.exported[idKey(get(item, "id"))] = getStr(item, "content")
			}
		}
	}
	if l.exported != nil {
		return l.exported[key], nil
	}
	return l.read[key], nil
}

// sqlValue is a value as a SQLite parameter.
func sqlValue(value any) any {
	if number, ok := asInt(value); ok {
		return number
	}
	return value
}

// listing is the store's active rows for recall, related notes and the doctor: the rows records returns, in the
// same order, read from SQLite (metadata, then the bodies asked for) without running the core. It falls back to
// records when the schema check or any SQLite call fails; without a lock (the read-only doctor) there is no
// fallback and such a store is an error. The caller closes the listing.
func (a *app) listing(root string, store *Store, lock *os.File) (*Listing, error) {
	if err := checkStore(store, false); err != nil {
		return nil, err
	}
	database := filepath.Join(store.Dir, "data/engram.db")
	if !exists(database) {
		return &Listing{app: a}, nil
	}
	h, rows, err := a.metadataRows(database, store)
	if err != nil {
		return nil, err
	}
	if h == nil {
		if lock == nil {
			return nil, valueError("Engram store cannot be read read-only (core schema mismatch, SQLite error or a WAL " +
				"database without its -wal/-shm files); nothing was read")
		}
		records, err := a.records(root, store, lock)
		if err != nil {
			return nil, err
		}
		return &Listing{Rows: records, app: a}, nil
	}
	for _, row := range rows {
		if !pyEq(get(row, "scope"), store.Scope) {
			h.close()
			return nil, valueError("Foreign-scope records in isolated store; refusing disclosure")
		}
	}
	listing := &Listing{handle: h, project: store.Project, read: map[string]string{}, app: a}
	for _, row := range rows {
		if !truthy(get(row, "deleted_at")) {
			listing.Rows = append(listing.Rows, row)
		}
	}
	if lock != nil {
		listing.fallback = func() ([]object, error) { return a.records(root, store, lock) }
	}
	return listing, nil
}

// Close releases the listing's SQLite connection.
func (l *Listing) Close() {
	if l != nil {
		l.handle.close()
		l.handle = nil
	}
}

// publicRecord is a note as read shows it: its scoped ref, the hash of its fields (what --if-hash checks) and them.
func publicRecord(row object, scope string) object {
	view := newObject()
	for _, key := range []string{"id", "title", "content", "type", "topic_key", "revision_count", "updated_at"} {
		view.Set(key, get(row, key))
	}
	sorted := newObject()
	for _, key := range []string{"content", "id", "revision_count", "title", "topic_key", "type", "updated_at"} {
		sorted.Set(key, get(row, key))
	}
	id, found := row.Get("id")
	if !found {
		panic(pyErrorf("KeyError", "'id'"))
	}
	return newObject("ref", scope+":"+str(id), "hash", digestString(dumps(sorted)), "observation", view)
}
