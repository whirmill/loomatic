// Package fakecore is the Engram core the tests run instead of the real one: the Python suites' FIXTURE_CORE and
// SYNC_CORE (tools/engram/tests), ported. A test installs a shell script as the core binary that re-executes the
// test binary with ENGRAM_FAKE_CORE naming the variant; the test package's TestMain hands such a run to Main.
//
// "fixture" speaks save, import, delete, export, search, context and obsidian-export over its SQLite file (stamps
// fixture-NNN; data/fail-delete makes delete fail, data/skip-import makes import report success and write nothing,
// data/other-project makes an empty export name another project).
// "sync" speaks the save/export/import/sync subset agent-memory's sync uses, as core 3.4.0 does: chunks of sessions,
// observations, prompts and mutations, a manifest, tombstones exported once by chunk presence, the export rule by
// sync id or by a second-precision time later than the newest chunk. "failing-import" writes the first row of an
// import, then exits 3; "partial-import" writes only the first row and reports success.
package fakecore

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// Variable names the variant a run is.
const Variable = "ENGRAM_FAKE_CORE"

// Script is the core binary a test installs: it runs executable (the test binary) as the variant.
func Script(executable, variant string) []byte {
	return []byte("#!/bin/sh\n" + Variable + "=" + variant + " exec '" + strings.ReplaceAll(executable, "'", `'\''`) + "' \"$@\"\n")
}

type core struct {
	args   []string
	db     *sql.DB
	data   string
	stdout io.Writer
	stderr io.Writer
}

func (c *core) option(name, fallback string) string {
	for index, arg := range c.args {
		if arg == name && index+1 < len(c.args) {
			return c.args[index+1]
		}
	}
	return fallback
}

func (c *core) has(name string) bool {
	for _, arg := range c.args {
		if arg == name {
			return true
		}
	}
	return false
}

func (c *core) afterDashes() []string {
	for index, arg := range c.args {
		if arg == "--" {
			return c.args[index+1:]
		}
	}
	return nil
}

func (c *core) exec(query string, args ...any) {
	if _, err := c.db.Exec(query, args...); err != nil {
		panic(err)
	}
}

// rows runs a query and returns its rows as ordered objects of their columns.
func (c *core) rows(query string, args ...any) []*jsonvalue.Object {
	result, err := c.db.Query(query, args...)
	if err != nil {
		panic(err)
	}
	defer result.Close()
	columns, _ := result.Columns()
	var out []*jsonvalue.Object
	for result.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := result.Scan(pointers...); err != nil {
			panic(err)
		}
		row := jsonvalue.NewObject()
		for index, name := range columns {
			value := values[index]
			if data, ok := value.([]byte); ok {
				value = string(data)
			}
			row.Set(name, value)
		}
		out = append(out, row)
	}
	return out
}

func (c *core) scalar(query string, args ...any) any {
	var value any
	err := c.db.QueryRow(query, args...).Scan(&value)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		panic(err)
	}
	return value
}

func randomHex(n int) string {
	data := make([]byte, n)
	rand.Read(data)
	return hex.EncodeToString(data)[:n]
}

func get(row *jsonvalue.Object, key string) any {
	value, _ := row.Get(key)
	return value
}

// number is a JSON or SQLite number as an int64.
func number(value any) int64 {
	switch v := value.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case jsonvalue.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func text(value any) any {
	if n, ok := value.(jsonvalue.Number); ok {
		if v, isInt := n.Int64(); isInt && n.IsInt() {
			return v
		}
		return n.Float64()
	}
	return value
}

func dumps(value any, indent int) string {
	out, err := jsonvalue.Dumps(value, jsonout.Options{Indent: indent})
	if err != nil {
		panic(err)
	}
	return out
}

func load(path string) *jsonvalue.Object {
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	value, err := jsonvalue.Decode(data)
	if err != nil {
		panic(err)
	}
	return value.(*jsonvalue.Object)
}

func list(value any) []any {
	items, _ := value.([]any)
	return items
}

// Main runs one core command (the variant from ENGRAM_FAKE_CORE) and returns its exit status.
func Main(args []string) (code int) {
	return Run(os.Getenv(Variable), args, os.Stdout, os.Stderr)
}

// Run is Main with the variant and streams given.
func Run(variant string, args []string, stdout, stderr io.Writer) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if exit, ok := recovered.(exitCode); ok {
				code = int(exit)
				return
			}
			fmt.Fprintf(stderr, "Traceback (most recent call last):\nRuntimeError: %v\n", recovered)
			code = 1
		}
	}()
	for key, want := range map[string]string{"ENGRAM_CLOUD_AUTOSYNC": "0", "ENGRAM_NO_UPDATE_CHECK": "1"} {
		if os.Getenv(key) != want {
			panic("AssertionError: " + key)
		}
	}
	for _, key := range []string{"ENGRAM_URL", "OPENAI_API_KEY"} {
		if _, set := os.LookupEnv(key); set {
			panic("AssertionError: " + key + " forwarded")
		}
	}
	if len(args) == 0 {
		panic("no command")
	}
	data := os.Getenv("ENGRAM_DATA_DIR")
	// A file: URI, percent-encoded: the driver would cut a plain path at "?" (Python's sqlite3.connect takes it literally).
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(data, "engram.db")}).String())
	if err != nil {
		panic(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	c := &core{args: args, db: db, data: data, stdout: stdout, stderr: stderr}
	if variant == "fixture" {
		c.fixture()
	} else {
		c.sync(variant)
	}
	return 0
}

type exitCode int

func (c *core) exit(code int) { panic(exitCode(code)) }

// fixture is the Python suites' FIXTURE_CORE.
func (c *core) fixture() {
	c.exec("CREATE TABLE IF NOT EXISTS observations (id INTEGER PRIMARY KEY, project TEXT, scope TEXT, type TEXT, " +
		"title TEXT, content TEXT, topic_key TEXT, revision_count INTEGER, updated_at TEXT, deleted_at TEXT, sync_id TEXT)")
	c.exec("CREATE TABLE IF NOT EXISTS user_prompts (id INTEGER)")
	stamp := func() string {
		return fmt.Sprintf("fixture-%03d", number(c.scalar("SELECT count(*) FROM observations")))
	}
	project, scope := c.option("--project", ""), c.option("--scope", "project")
	switch c.args[0] {
	case "save":
		pair := c.afterDashes()
		title, content, topic := pair[0], pair[1], c.option("--topic", "")
		old := c.scalar("SELECT id FROM observations WHERE topic_key=? AND project=? AND scope=? AND deleted_at IS NULL",
			topic, project, scope)
		if old != nil {
			c.exec("UPDATE observations SET title=?, content=?, revision_count=revision_count+1 WHERE id=?", title, content, old)
		} else {
			c.exec("INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,updated_at,sync_id) "+
				"VALUES(?,?,?,?,?,?,1,?,?)", project, scope, c.option("--type", ""), title, content, topic, stamp(),
				"obs-"+randomHex(16))
		}
		fmt.Fprintln(c.stdout, "Memory saved")
	case "import":
		if _, err := os.Stat(filepath.Join(c.data, "skip-import")); err == nil {
			fmt.Fprintln(c.stdout, "Imported") // a core that reports success but wrote nothing
			return
		}
		for _, item := range list(get(load(c.args[1]), "observations")) {
			row := item.(*jsonvalue.Object)
			c.exec("INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,updated_at,sync_id) "+
				"VALUES(?,?,?,?,?,?,?,?,?)", text(get(row, "project")), text(get(row, "scope")), text(get(row, "type")),
				text(get(row, "title")), text(get(row, "content")), text(get(row, "topic_key")),
				text(get(row, "revision_count")), stamp(), text(get(row, "sync_id")))
		}
		fmt.Fprintln(c.stdout, "Imported")
	case "delete":
		if _, err := os.Stat(filepath.Join(c.data, "fail-delete")); err == nil {
			c.exit(5) // a run killed between the import and the delete
		}
		if c.has("--hard") {
			c.exec("DELETE FROM observations WHERE id=?", c.args[1])
		} else {
			c.exec("UPDATE observations SET deleted_at='x' WHERE id=?", c.args[1])
		}
		fmt.Fprintln(c.stdout, "Observation deleted")
	case "export":
		rows := c.rows("SELECT * FROM observations WHERE project=?", project)
		if len(rows) == 0 { // the real core rejects a scoped export of a project with no rows
			named := project
			if _, err := os.Stat(filepath.Join(c.data, "other-project")); err == nil {
				named = "someone-else"
			}
			fmt.Fprintf(c.stderr, "engram: unknown project: %s\n", named)
			c.exit(1)
		}
		items := make([]any, len(rows))
		for index, row := range rows {
			items[index] = row
		}
		if err := os.WriteFile(c.args[1], []byte(dumps(jsonvalue.NewObject("observations", items), 0)), 0o644); err != nil {
			panic(err)
		}
		fmt.Fprintln(c.stdout, "Exported")
	case "search", "context":
		query := ""
		if c.args[0] == "search" {
			query = c.args[1]
		}
		for _, row := range c.rows("SELECT * FROM observations WHERE project=? AND scope=?", project, scope) {
			title, content, topic := fmt.Sprint(get(row, "title")), fmt.Sprint(get(row, "content")), get(row, "topic_key")
			topicText, _ := topic.(string)
			if query == "" || strings.Contains(content, query) || strings.Contains(title, query) || strings.Contains(topicText, query) {
				fmt.Fprintf(c.stdout, "#%v %s: %s\n", get(row, "id"), title, clipRunes(content, 300))
			}
		}
	case "obsidian-export":
		vault := c.option("--vault", "")
		os.Mkdir(vault, 0o755)
		if err := os.WriteFile(filepath.Join(vault, "fixture.md"), []byte("fixture export"), 0o644); err != nil {
			panic(err)
		}
		fmt.Fprintln(c.stdout, "exported")
	default:
		panic(c.args[0])
	}
}

func clipRunes(value string, n int) string {
	count := 0
	for index := range value {
		if count == n {
			return value[:index]
		}
		count++
	}
	return value
}

func now() string { return time.Now().UTC().Format("2006-01-02 15:04:05") }

func norm(value any) string {
	textValue := fmt.Sprint(value)
	if value == nil {
		textValue = "None"
	}
	return strings.TrimRight(strings.ReplaceAll(textValue, "T", " "), "Z")
}

// upsert imports a row by its sync id, keeping a revision that is not older.
func (c *core) upsert(row *jsonvalue.Object) {
	var id, revision any
	err := c.db.QueryRow("SELECT id, revision_count FROM observations WHERE sync_id=?", text(get(row, "sync_id"))).Scan(&id, &revision)
	found := err == nil
	if found && number(revision) >= number(get(row, "revision_count")) {
		return
	}
	if found {
		c.exec("UPDATE observations SET title=?,content=?,revision_count=?,topic_key=?,updated_at=?,deleted_at=? WHERE id=?",
			text(get(row, "title")), text(get(row, "content")), text(get(row, "revision_count")), text(get(row, "topic_key")),
			text(get(row, "updated_at")), text(get(row, "deleted_at")), id)
		return
	}
	c.exec("INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,created_at,updated_at,"+
		"deleted_at,sync_id) VALUES(?,?,?,?,?,?,?,?,?,?,?)", text(get(row, "project")), text(get(row, "scope")),
		text(get(row, "type")), text(get(row, "title")), text(get(row, "content")), text(get(row, "topic_key")),
		text(get(row, "revision_count")), text(get(row, "created_at")), text(get(row, "updated_at")),
		text(get(row, "deleted_at")), text(get(row, "sync_id")))
}

func (c *core) apply(mutation *jsonvalue.Object) {
	if fmt.Sprint(get(mutation, "entity")) != "observation" || fmt.Sprint(get(mutation, "op")) != "delete" {
		return
	}
	payload, _ := jsonvalue.Decode([]byte(get(mutation, "payload").(string)))
	if hard, _ := get(payload.(*jsonvalue.Object), "hard_delete").(bool); hard {
		c.exec("DELETE FROM observations WHERE sync_id=?", text(get(mutation, "entity_key")))
		return
	}
	c.exec("UPDATE observations SET deleted_at=? WHERE sync_id=? AND deleted_at IS NULL", text(get(mutation, "occurred_at")),
		text(get(mutation, "entity_key")))
}

func readChunk(id string) *jsonvalue.Object {
	data, err := os.ReadFile(filepath.Join(".engram/chunks", id+".jsonl.gz"))
	if err != nil {
		panic(err)
	}
	stream, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		panic(err)
	}
	raw, err := io.ReadAll(stream)
	if err != nil {
		panic(err)
	}
	value, err := jsonvalue.Decode(raw)
	if err != nil {
		panic(err)
	}
	return value.(*jsonvalue.Object)
}

// sync is the Python suites' SYNC_CORE (and its failing and partial import variants).
func (c *core) sync(variant string) {
	c.exec("CREATE TABLE IF NOT EXISTS observations (id INTEGER PRIMARY KEY, project TEXT, scope TEXT, type TEXT, " +
		"title TEXT, content TEXT, topic_key TEXT, revision_count INTEGER, created_at TEXT, updated_at TEXT, " +
		"deleted_at TEXT, sync_id TEXT)")
	c.exec("CREATE TABLE IF NOT EXISTS tombstones (sync_id TEXT, project TEXT, deleted_at TEXT)")
	c.exec("CREATE TABLE IF NOT EXISTS imported (chunk TEXT)")
	switch {
	case c.args[0] == "save":
		project, scope := c.option("--project", ""), c.option("--scope", "project")
		pair := c.afterDashes()
		title, content, topic := pair[0], pair[1], c.option("--topic", "")
		old := c.scalar("SELECT id FROM observations WHERE topic_key=? AND project=? AND scope=? AND deleted_at IS NULL "+
			"ORDER BY updated_at DESC, id DESC", topic, project, scope)
		if old != nil {
			c.exec("UPDATE observations SET title=?, content=?, revision_count=revision_count+1, updated_at=? WHERE id=?",
				title, content, now(), old)
			fmt.Fprintf(c.stdout, "Memory saved: #%d\n", number(old))
		} else {
			c.exec("INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,created_at,updated_at,"+
				"sync_id) VALUES(?,?,?,?,?,?,1,?,?,?)", project, scope, c.option("--type", ""), title, content, topic,
				now(), now(), "obs-"+randomHex(16))
			fmt.Fprintf(c.stdout, "Memory saved: #%d\n", number(c.scalar("SELECT max(id) FROM observations")))
		}
	case c.args[0] == "delete":
		rows := c.rows("SELECT * FROM observations WHERE id=?", c.args[1])
		if len(rows) == 0 {
			fmt.Fprintln(c.stderr, "engram: observation not found")
			c.exit(1)
		}
		row := rows[0]
		if c.has("--hard") {
			c.exec("DELETE FROM observations WHERE id=?", get(row, "id"))
			c.exec("INSERT INTO tombstones VALUES(?,?,?)", get(row, "sync_id"), get(row, "project"), now())
		} else {
			c.exec("UPDATE observations SET deleted_at=?,updated_at=? WHERE id=?", now(), now(), get(row, "id"))
		}
		fmt.Fprintf(c.stdout, "Observation #%d deleted\n", number(get(row, "id")))
	case c.args[0] == "export":
		var items []any
		for _, row := range c.rows("SELECT * FROM observations") {
			if c.has("--all") || fmt.Sprint(get(row, "project")) == c.option("--project", "") {
				items = append(items, row)
			}
		}
		if items == nil {
			items = []any{}
		}
		document := jsonvalue.NewObject("version", 1, "observations", items, "sessions", []any{}, "prompts", []any{})
		if err := os.WriteFile(c.args[1], []byte(dumps(document, 0)), 0o644); err != nil {
			panic(err)
		}
		fmt.Fprintln(c.stdout, "Exported")
	case c.args[0] == "import":
		rows := list(get(load(c.args[1]), "observations"))
		switch variant {
		case "failing-import":
			c.upsert(rows[0].(*jsonvalue.Object))
			c.exit(3)
		case "partial-import":
			c.upsert(rows[0].(*jsonvalue.Object))
		default:
			for _, item := range rows {
				c.upsert(item.(*jsonvalue.Object))
			}
		}
		fmt.Fprintln(c.stdout, "Imported")
	case c.args[0] == "sync" && c.has("--import"):
		manifest := load(".engram/manifest.json")
		for _, item := range list(get(manifest, "chunks")) {
			id := fmt.Sprint(get(item.(*jsonvalue.Object), "id"))
			if c.scalar("SELECT 1 FROM imported WHERE chunk=?", id) != nil {
				continue
			}
			data := readChunk(id)
			for _, row := range list(get(data, "observations")) {
				c.upsert(row.(*jsonvalue.Object))
			}
			for _, mutation := range list(get(data, "mutations")) {
				c.apply(mutation.(*jsonvalue.Object))
			}
			c.exec("INSERT INTO imported VALUES(?)", id)
		}
		fmt.Fprintln(c.stdout, "Imported chunks")
	case c.args[0] == "sync":
		c.export()
	default:
		panic(c.args[0])
	}
}

// export writes a chunk of what no chunk holds yet (core 3.4.0's rule) and lists it in the manifest.
func (c *core) export() {
	project := c.option("--project", "")
	all := c.has("--all")
	path := ".engram/manifest.json"
	manifest := jsonvalue.NewObject("version", 2, "chunks", []any{})
	if _, err := os.Stat(path); err == nil {
		manifest = load(path)
	}
	held, deleted := map[string]bool{}, map[string]bool{}
	cutoff := ""
	for _, item := range list(get(manifest, "chunks")) {
		entry := item.(*jsonvalue.Object)
		data := readChunk(fmt.Sprint(get(entry, "id")))
		for _, row := range list(get(data, "observations")) {
			held[fmt.Sprint(get(row.(*jsonvalue.Object), "sync_id"))] = true
		}
		for _, mutation := range list(get(data, "mutations")) {
			deleted[fmt.Sprint(get(mutation.(*jsonvalue.Object), "entity_key"))] = true
		}
		if created := norm(get(entry, "created_at")); created > cutoff {
			cutoff = created
		}
	}
	var rows []any
	for _, row := range c.rows("SELECT * FROM observations") {
		mine := all || (fmt.Sprint(get(row, "project")) == project && fmt.Sprint(get(row, "scope")) == "project")
		fresh := cutoff == "" || !held[fmt.Sprint(get(row, "sync_id"))] || norm(get(row, "created_at")) > cutoff ||
			norm(get(row, "updated_at")) > cutoff
		if mine && fresh {
			rows = append(rows, row)
		}
	}
	var mutations []any
	for _, tomb := range c.rows("SELECT * FROM tombstones") {
		id := fmt.Sprint(get(tomb, "sync_id"))
		if (all || fmt.Sprint(get(tomb, "project")) == project) && !deleted[id] {
			payload := dumps(jsonvalue.NewObject("sync_id", get(tomb, "sync_id"), "project", get(tomb, "project"),
				"deleted", true, "hard_delete", true), 0)
			mutations = append(mutations, jsonvalue.NewObject("entity", "observation", "entity_key", get(tomb, "sync_id"),
				"op", "delete", "project", get(tomb, "project"), "occurred_at", get(tomb, "deleted_at"), "payload", payload))
		}
	}
	if len(rows) == 0 && len(mutations) == 0 {
		fmt.Fprintln(c.stdout, "Nothing new to sync")
		return
	}
	if rows == nil {
		rows = []any{}
	}
	if mutations == nil {
		mutations = []any{}
	}
	chunk := randomHex(8)
	if err := os.MkdirAll(".engram/chunks", 0o755); err != nil {
		panic(err)
	}
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	writer.Write([]byte(dumps(jsonvalue.NewObject("sessions", nil, "observations", rows, "prompts", nil, "mutations", mutations), 0)))
	writer.Close()
	if err := os.WriteFile(filepath.Join(".engram/chunks", chunk+".jsonl.gz"), buffer.Bytes(), 0o644); err != nil {
		panic(err)
	}
	host, _ := os.Hostname()
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	manifest.Set("chunks", append(list(get(manifest, "chunks")), jsonvalue.NewObject("id", chunk, "created_by", host,
		"created_at", stamp, "memories", len(rows))))
	if err := os.WriteFile(path, []byte(dumps(manifest, 2)), 0o644); err != nil {
		panic(err)
	}
	c.exec("INSERT INTO imported VALUES(?)", chunk)
	fmt.Fprintln(c.stdout, "Created chunk "+chunk)
}

// Install makes root a memory home (as agent-memory's initialize does) whose verified core is script, for the pin
// memory.Pin names: the receipt records the script's hash.
func Install(root string, script []byte, version, platform, sha string) error {
	if _, err := os.Stat(root); err != nil {
		if err := os.MkdirAll(root, 0o700); err != nil {
			return err
		}
		marker := `{"format": 1, "application": "pi-engram-memory"}` + "\n"
		if err := os.WriteFile(filepath.Join(root, "memory.json"), []byte(marker), 0o600); err != nil {
			return err
		}
	}
	for _, name := range []string{"runtime", "projects", "backups"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			return err
		}
	}
	directory := filepath.Join(root, "runtime", version, platform)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(directory, "engram"), script, 0o700); err != nil {
		return err
	}
	sum := sha256.Sum256(script)
	receipt := jsonvalue.NewObject("version", version, "platform", platform, "archive_sha256", sha,
		"binary_sha256", hex.EncodeToString(sum[:]))
	return os.WriteFile(filepath.Join(directory, "receipt.json"), []byte(dumps(receipt, 2)+"\n"), 0o600)
}
