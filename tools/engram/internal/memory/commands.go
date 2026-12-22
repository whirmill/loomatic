package memory

// Running one command (the Python's engram_app/commands.py).

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

var silentOutsideGit = map[string]bool{"install": true, "status": true, "recall": true, "checkpoint": true, "doctor": true, "rekey": true}

func (a *app) execute(args *arguments) (any, error) {
	root, err := a.memoryRoot()
	if err != nil {
		return nil, err
	}
	repo, err := a.repository(a.cwd, args.command == "recall")
	if err != nil {
		if !isValueFamily(err) || !silentOutsideGit[args.command] {
			return nil, err
		}
		repo = nil
	}
	if err := a.checkRoot(root, repo); err != nil {
		return nil, err
	}
	if args.command == "doctor" {
		// Strictly read-only: no initialize, no root lock (it creates operation.lock), no core run.
		result, err := a.doctor(root, repo, args.scope, args.staleDays)
		if err != nil || args.asJSON {
			return result, err
		}
		return report(result), nil
	}
	if args.command == "status" {
		return a.status(root, repo)
	}
	if args.command == "recall" || args.command == "checkpoint" {
		// Silent outside Git, before installation and in repositories explicitly disabled.
		if repo == nil || !exists(root) {
			return newObject("enabled", false), nil
		}
		runtime, err := a.runtimeDir(root)
		if err != nil {
			return nil, err
		}
		if !exists(runtime) {
			return newObject("enabled", false), nil
		}
		on, err := enabled(root, repo)
		if err != nil {
			return nil, err
		}
		if !on {
			return newObject("enabled", false), nil
		}
	}
	var text string
	if args.command == "save" {
		// The body is checked before the authority gate: a missing or oversized note is reported as such.
		file := ""
		if args.textFileGiven {
			file = args.textFile
		}
		if text, err = a.saveText(file); err != nil {
			return nil, err
		}
	}
	switch args.command {
	case "enable", "disable", "save", "restore", "delete":
		if !args.confirm {
			return nil, valueError("This mutation requires --confirm and existing explicit user authority")
		}
	}
	if args.command == "install" {
		if err := initialize(root); err != nil {
			return nil, err
		}
		lock, err := a.locked(root, LockWait)
		if err != nil {
			return nil, err
		}
		defer lock.Close()
		return a.install(root)
	}
	if args.command == "sync" && args.setupGiven && args.setup != "" {
		if err := initialize(root); err != nil {
			return nil, err
		}
		return a.syncSetup(root, args.setup, args.confirm)
	}
	runtime := ""
	if exists(root) {
		if runtime, err = a.runtimeDir(root); err != nil {
			return nil, err
		}
	}
	if !exists(root) || !exists(runtime) {
		return nil, valueError("Engram core not installed; run `loomem install` once")
	}
	if args.command == "rekey" {
		return a.rekeyCommand(args, root, repo)
	}
	if args.command == "sync" {
		on, err := enabled(root, repo)
		if err != nil {
			return nil, err
		}
		if !on {
			return newObject("synced", false, "reason", "memory is disabled for this repository"), nil
		}
		result, err := a.sync(root, repo, nil)
		if err != nil && isValueFamily(err) && args.background {
			return newObject("synced", false), nil
		}
		return result, err
	}
	// Git runs before the root lock is taken, so it never extends the lock's hold.
	var changed []string
	if args.command == "recall" {
		changed = a.changedFiles(repo)
	}
	result, err := a.lockedCommand(args, root, repo, changed, text)
	if err != nil {
		return nil, err
	}
	switch args.command {
	case "recall", "save", "checkpoint", "delete":
		a.startBackgroundSync(root, a.cwd, repo)
	}
	return result, nil
}

func (a *app) status(root string, repo *Repo) (object, error) {
	var binary any
	if runtime, err := a.runtimeDir(root); err != nil {
		return nil, err
	} else if exists(runtime) {
		_, info, err := a.verifiedBinary(root)
		if err != nil {
			return nil, err
		}
		binary = info
	}
	var config object
	if exists(root) {
		var err error
		if config, err = syncConfig(root); err != nil {
			return nil, err
		}
	}
	var store *Store
	if repo != nil && exists(root) {
		store = storeInfo(root, repo, "project", false)
	}
	var state, personalState object
	var err error
	if store != nil && config != nil {
		if state, err = readSyncState(root, store.Origin); err != nil {
			return nil, err
		}
	}
	if config != nil {
		if personalState, err = readSyncState(root, PersonalSync); err != nil {
			return nil, err
		}
	}
	on := false
	if repo != nil && exists(root) {
		if on, err = enabled(root, repo); err != nil {
			return nil, err
		}
	}
	identity := "local path"
	if store != nil && store.Origin != "" {
		identity = "origin " + store.Origin
	}
	var repository, syncView any
	if repo != nil {
		repository = repo.object()
	}
	if config != nil {
		syncView = newObject("remote", get(config, "remote"), "last", nilObject(state), "personal", nilObject(personalState))
	}
	result := newObject("home", root, "core_version", Version, "installed", binary != nil, "binary", binary,
		"repository", repository, "enabled", on, "identity", identity, "sync", syncView,
		"automatic_capture", "compaction-checkpoints", "extension", true, "server", false, "cloud", false)
	if notice := formerKeyNotice(store, repo); notice != "" {
		result.Set("notice", notice)
	}
	return result, nil
}

// nilObject is a possibly nil dict as a JSON value (null).
func nilObject(o object) any {
	if o == nil {
		return nil
	}
	return o
}

// rekeyCommand copies one origin's store to another, then syncs the copy when sync is set up; the push it owes is
// recorded with the promotion and cleared only by a sync that exported it, so a failed or interrupted sync is an
// incomplete outcome (exit 2) and a rerun with --confirm retries it.
func (a *app) rekeyCommand(args *arguments, root string, repo *Repo) (object, error) {
	lock, err := a.locked(root, LockWait)
	if err != nil {
		return nil, err
	}
	configured := false
	result, err := func() (object, error) {
		defer lock.Close() // released before the sync below, and on a panic too
		result, err := a.rekey(root, args.from, args.to, lock, args.confirm)
		configured = exists(filepath.Join(root, "sync.json"))
		if err == nil && truthy(get(result, "rekeyed")) && configured {
			err = a.markRekeyPending(root, str(get(result, "to")), str(get(result, "from")))
		}
		return result, err
	}()
	if err != nil {
		return nil, err
	}
	to := str(get(result, "to"))
	retry := false
	if args.confirm && !truthy(get(result, "rekeyed")) && truthy(get(result, "rows")) && pyEq(get(result, "to_copy"), 0) {
		pending, err := a.rekeyPending(root, to)
		if err != nil {
			return nil, err
		}
		state, err := readSyncState(root, to)
		if err != nil {
			return nil, err
		}
		retry = pending != nil || !syncOK(state)
	}
	if !truthy(get(result, "rekeyed")) && !retry {
		return result, nil
	}
	switchMachines := "point each machine's checkout at " + to + " (git remote set-url origin <url>) and run " +
		"`loomem sync` there; `loomem doctor` in it lists cited paths and commits to review"
	if !configured {
		if truthy(get(result, "rekeyed")) {
			result.Set("next", switchMachines)
		}
		return result, nil
	}
	if repo == nil {
		repo = &Repo{}
	}
	synced, err := a.sync(root, repo, originStore(root, to))
	if err != nil {
		if !suppressed(err) {
			return nil, err
		}
		synced = newObject("synced", false, "error", clipError(err))
	}
	result.Set("sync", synced)
	pending, err := a.rekeyPending(root, to)
	if err != nil {
		return nil, err
	}
	if truthy(get(synced, "synced")) && pending == nil {
		return result.Set("next", switchMachines), nil
	}
	result.Set("incomplete", "sync")
	result.Set("next", "the copy under "+to+" is local to this machine only: push it before switching other machines, "+
		"by running `loomem rekey --from "+str(get(result, "from"))+" --to "+to+" --confirm` again here once the "+
		"sync can run (it then only syncs); then "+switchMachines)
	return result, nil
}

// lockedCommand runs a command that needs the root lock.
func (a *app) lockedCommand(args *arguments, root string, repo *Repo, changed []string, text string) (any, error) {
	lock, err := a.locked(root, LockWait)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if args.command == "enable" || args.command == "disable" {
		return toggle(root, repo, args.command == "enable")
	}
	on, err := enabled(root, repo)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, valueError("Memory is disabled for this repository (`loomem enable --confirm` re-enables it)")
	}
	if args.command == "migrate" {
		return a.migrate(root, repo, lock, args.confirm)
	}
	scope := args.scope
	info := storeInfo(root, repo, scope, false)
	switch args.command {
	case "recall":
		return a.recall(root, repo, lock, args.source, RecallBudget, changed)
	case "checkpoint":
		if a.stdinTTY {
			return nil, valueError("Supply the compaction summary on stdin")
		}
		data, err := readUpTo(a.stdin, 200_000)
		if err != nil {
			return nil, err
		}
		done, err := a.checkpoint(root, info, repo, strings.ToValidUTF8(string(data), ""), lock)
		if err != nil {
			return nil, err
		}
		return merge(newObject("enabled", true), done), nil
	case "save":
		saved, err := a.save(root, info, repo, &saveArgs{scope: scope, title: args.title, kind: args.kind,
			topic: args.topic, evidence: args.evidence, replaceRefs: args.replaceRefs, ifHashes: args.ifHashes,
			supersedeRefs: args.supersedeRefs, supersedeHashes: args.supersedeHashes}, text, lock)
		if err != nil {
			return nil, err
		}
		return merge(newObject("scope", scope), saved), nil
	case "read":
		return a.read(args, root, repo, lock)
	case "list":
		return a.listNotes(root, info, scope, args, lock)
	case "delete":
		return a.deleteNote(args, root, repo, lock)
	case "backup":
		return a.backup(root, info)
	case "restore":
		return a.restore(root, info, args.backupID)
	case "export-obsidian":
		rows, err := a.records(root, info, lock)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return newObject("scope", scope, "empty", true), nil
		}
		vault := filepath.Join(info.Dir, "obsidian")
		output, _, err := a.runCore(root, info, []string{"obsidian-export", "--project", info.Project, "--vault", vault,
			"--graph-config", "skip"}, lock, "", false)
		if err != nil {
			return nil, err
		}
		return newObject("scope", scope, "vault", vault, "result", clipRunes(output, 2000)), nil
	case "search":
		if err := bounded(args.query, "query", 300); err != nil {
			return nil, err
		}
		if strings.HasPrefix(args.query, "-") {
			return nil, valueError("Query must not start with '-' (no native flag injection)")
		}
		if err := a.rejectSecrets(args.query); err != nil {
			return nil, err
		}
	}
	sources := []any{}
	budget := 12000
	selected := []string{scope}
	if scope == "both" {
		selected = []string{"project", "personal"}
	}
	for _, name := range selected {
		item := storeInfo(root, repo, name, false)
		rows, err := a.records(root, item, lock)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			sources = append(sources, newObject("scope", name, "empty", true))
			continue
		}
		command := []string{"context", "--project", item.Project, "--scope", name}
		if args.command == "search" {
			command = []string{"search", args.query, "--project", item.Project, "--scope", name, "--limit", str(args.limit)}
		}
		output, _, err := a.runCore(root, item, command, lock, "", false)
		if err != nil {
			return nil, err
		}
		length := utf8.RuneCountInString(output)
		sources = append(sources, newObject("scope", name, "read_ref_format", name+":ID", "preview", clipRunes(output, budget),
			"truncated", length > budget, "native_snippets_may_be_truncated", true))
		budget = max(0, budget-min(length, budget))
	}
	return newObject("sources", sources, "memory_is_authority", false), nil
}

func (a *app) read(args *arguments, root string, repo *Repo, lock *os.File) (object, error) {
	if args.topicGiven {
		// Topic keys are the stable handle: a replacement gives the note a new ref.
		if args.refGiven {
			return nil, valueError("Pass a ref or --topic, not both")
		}
		info := storeInfo(root, repo, args.scope, false)
		rows, err := a.topicRows(root, info, args.topic, lock)
		if err != nil {
			return nil, err
		}
		switch len(rows) {
		case 0:
			return nil, valueError("No %s note has topic %s", args.scope, args.topic)
		case 1:
			return publicRecord(rows[0], args.scope), nil
		}
		notes := make([]any, len(rows))
		for index, row := range rows {
			notes[index] = publicRecord(row, args.scope)
		}
		return newObject("topic", args.topic, "notes", notes, "several", "an interrupted replacement or saves on two "+
			"machines: replace them all with one save naming every ref and hash"), nil
	}
	match := scopedRef.FindStringSubmatch(args.ref)
	if match == nil {
		return nil, valueError("Use a scoped reference (project:ID or personal:ID) or --topic KEY")
	}
	rows, err := a.records(root, storeInfo(root, repo, match[1], false), lock)
	if err != nil {
		return nil, err
	}
	row := findRow(rows, match[2])
	if row == nil {
		return nil, valueError("No active note %s: refs change when a note is replaced; read it by topic "+
			"(`loomem read --topic KEY`) or search again", args.ref)
	}
	return publicRecord(row, match[1]), nil
}

func (a *app) deleteNote(args *arguments, root string, repo *Repo, lock *os.File) (object, error) {
	match := scopedRef.FindStringSubmatch(args.ref)
	if match == nil {
		return nil, valueError("Use a scoped reference (project:ID or personal:ID)")
	}
	if args.ifHash == "" {
		return nil, valueError("Pass --if-hash with the hash of a fresh read of the note; nothing deleted")
	}
	info := storeInfo(root, repo, match[1], false)
	rows, err := a.records(root, info, lock)
	if err != nil {
		return nil, err
	}
	row := findRow(rows, match[2])
	if row == nil {
		return nil, valueError("No active note %s: refs change when a note is replaced; nothing deleted. Read it "+
			"again (by topic) for its current ref and hash", args.ref)
	}
	if !isStr(get(publicRecord(row, match[1]), "hash"), args.ifHash) {
		return nil, valueError("--if-hash does not match %s: changed since your read; nothing deleted. Read it again", args.ref)
	}
	// A hard delete travels to the other machines as a tombstone.
	if _, _, err := a.runCore(root, info, []string{"delete", str(rowID(row)), "--hard"}, lock, "", false); err != nil {
		return nil, err
	}
	return newObject("deleted", args.ref, "topic", get(row, "topic_key"), "title", get(row, "title")), nil
}

// listNotes is the scope's active notes without bodies, newest first (ties: higher id first), filtered. Read-only:
// a store that does not exist yet lists nothing and is not created.
func (a *app) listNotes(root string, info *Store, scope string, args *arguments, lock *os.File) (object, error) {
	var rows []object
	if exists(info.Dir) {
		var err error
		if rows, err = a.records(root, info, lock); err != nil {
			return nil, err
		}
	}
	needle := casefold(args.titleContains)
	type listed struct {
		updated string
		id      int64
		item    object
	}
	var notes []listed
	for _, row := range rows {
		topic := topicText(row)
		if strings.HasPrefix(topic, CheckpointPrefix) && !args.checkpoints {
			continue
		}
		if (args.topicPrefix != "" && !strings.HasPrefix(topic, args.topicPrefix)) ||
			(args.listType != "" && !isStr(get(row, "type"), args.listType)) ||
			(needle != "" && !strings.Contains(casefold(getStr(row, "title")), needle)) {
			continue
		}
		record := publicRecord(row, scope)
		id, ok := asInt(rowID(row))
		if !ok {
			id = int64(asFloat(rowID(row)))
		}
		updated := getStr(row, "updated_at")
		notes = append(notes, listed{updated, id, newObject("ref", get(record, "ref"), "topic", topic, "type",
			get(row, "type"), "title", get(row, "title"), "updated_at", updated, "hash", get(record, "hash"))})
	}
	sort.SliceStable(notes, func(i, j int) bool {
		if notes[i].updated != notes[j].updated {
			return notes[i].updated > notes[j].updated
		}
		return notes[i].id > notes[j].id
	})
	items := []any{}
	for _, n := range notes {
		items = append(items, n.item)
	}
	return newObject("scope", scope, "notes", items, "count", len(items)), nil
}
