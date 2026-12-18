package memory

import (
	"strconv"

	"github.com/whirmill/loomatic/internal/cli"
)

// Types are the note types a save accepts.
var Types = []string{"decision", "discovery", "pattern", "config", "preference", "bugfix"}

// Description is the CLI's help text (the Python module's docstring, argparse rewraps it).
const Description = "Engram memory for Pi in every Git repository (opt-out). Git, macOS/Linux; no server, cloud or " +
	"model calls.\n\nA repository with an `origin` remote keys its store by that remote (the same on every machine); " +
	"without one, by its local Git directory. `sync` shares project memory and the personal store between machines " +
	"through Engram's own append-only chunks in a private Git repository (`sync --setup <url> --confirm` once per " +
	"machine; projects under `projects/<origin>/`, personal memory under `personal/`); recall, save and checkpoint " +
	"start it in the background at most once a minute per project (PI_ENGRAM_SYNC=manual: only on request)."

// arguments are a parsed command line (argparse's Namespace).
type arguments struct {
	command                                  string
	source, scope, query, ref, topic, kind   string
	limit, staleDays                         int
	confirm, background, asJSON, checkpoints bool
	topicGiven, refGiven, setupGiven         bool
	title, evidence, textFile, ifHash        string
	textFileGiven, ifHashGiven               bool
	topicPrefix, titleContains, listType     string
	replaceRefs, ifHashes                    []string
	supersedeRefs, supersedeHashes           []string
	from, to, setup, backupID                string
}

func (a *app) parse(argv []string) (*arguments, int, bool) {
	args := &arguments{source: "startup", kind: "discovery", limit: 5, staleDays: StaleDays}
	scopes := map[string]*string{}
	scopeOf := func(command, fallback string) *string {
		value := fallback
		scopes[command] = &value
		return &value
	}
	p := cli.New(a.prog, Description)
	p.Stdout, p.Stderr = a.stdout, a.stderr
	given := map[string]func() bool{}
	for _, name := range []string{"install", "status", "checkpoint"} {
		p.CommandWithoutHelp(name)
	}
	recall := p.Command("recall", "the digest a session start injects")
	recall.String(&args.source, "why the session starts: a resume or fork adds a checkpoint excerpt, a compaction shows "+
		"the checkpoint by reference only", "--source").Choices("startup", "resume", "clear", "compact", "fork")
	for _, name := range []string{"enable", "disable"} {
		p.CommandWithoutHelp(name).Flag(&args.confirm, "", "--confirm")
	}
	limits := make([]string, 20)
	for index := range limits {
		limits[index] = strconv.Itoa(index + 1)
	}
	search := p.CommandWithoutHelp("search")
	search.Arg(&args.query, "query", cli.One, "")
	search.Int(&args.limit, "", "--limit").Choices(limits...)
	search.String(scopeOf("search", "both"), "", "--scope").Choices("project", "personal", "both")
	p.CommandWithoutHelp("context").String(scopeOf("context", "both"), "", "--scope").Choices("project", "personal", "both")
	read := p.CommandWithoutHelp("read")
	read.Description = "Read one note in full by ref or, the stable handle, by topic key: a replacement gives a note a new ref."
	ref := read.Arg(&args.ref, "ref", cli.Optional, "project:ID or personal:ID; see search output")
	topic := read.String(&args.topic, "the note's topic key instead of a ref", "--topic")
	read.String(scopeOf("read", "project"), "with --topic", "--scope").Choices("project", "personal")
	given["ref"], given["topic"] = ref.Given, topic.Given
	list := p.CommandWithoutHelp("list")
	list.Description = "List the active notes of one scope (read-only), newest first, without bodies: ref, topic, type, " +
		"title, updated_at and hash. Filters combine."
	list.String(scopeOf("list", "project"), "", "--scope").Choices("project", "personal")
	list.String(&args.topicPrefix, "topics starting with P", "--topic-prefix").Metavar("P")
	list.String(&args.listType, "only notes of this type", "--type").Choices(Types...)
	list.String(&args.titleContains, "case-insensitive text in the title", "--title-contains").Metavar("S")
	list.Flag(&args.checkpoints, "also list sessions/* checkpoints", "--include-checkpoints")
	save := p.CommandWithoutHelp("save")
	save.Description = "Save one curated note. The note body is read from stdin (pipe it) or from --text-file; " +
		"--evidence is only its source."
	save.Epilog = "Limits: body 4000 UTF-8 bytes, --evidence 1000, --title and --topic 120. Example: printf '%s\\n' " +
		"'Decision and rationale' | agent-memory save --topic area/subject --title 'Short title' --evidence 'Issue #12' " +
		"--confirm"
	save.String(scopeOf("save", "project"), "", "--scope").Choices("project", "personal")
	save.String(&args.title, "short title (max 120 bytes)", "--title").Required()
	save.String(&args.kind, "", "--type").Choices(Types...)
	save.String(&args.topic, "stable lowercase key, e.g. tools/package-manager", "--topic").Required()
	save.String(&args.evidence, "where the note comes from (max 1000 bytes); not the note body", "--evidence").Required()
	textFile := save.String(&args.textFile, "read the note body from PATH ('-' for stdin) instead of piped stdin",
		"--text-file").Metavar("PATH")
	given["textFile"] = textFile.Given
	save.Append(&args.replaceRefs, "the ref of a fresh read of the topic (repeat for each note a topic holds)",
		"--replace-ref").Metavar("REF")
	save.Append(&args.ifHashes, "that read's hash, one per --replace-ref", "--if-hash").Metavar("HASH")
	save.Append(&args.supersedeRefs, "a note of another topic (same scope, or project into a personal save) this note "+
		"absorbs: deleted once this note is saved (repeat for each)", "--supersede-ref").Metavar("REF")
	save.Append(&args.supersedeHashes, "that note's hash from a fresh read, one per --supersede-ref",
		"--supersede-hash").Metavar("HASH")
	save.Flag(&args.confirm, "", "--confirm")
	remove := p.CommandWithoutHelp("delete")
	remove.Description = "Permanently delete one note, only at the user's explicit request; otherwise replace it (save " +
		"--replace-ref). The deletion syncs to the other machines."
	remove.Arg(&args.ref, "ref", cli.One, "project:ID or personal:ID from a fresh read")
	ifHash := remove.String(&args.ifHash, "that read's hash (required)", "--if-hash").Metavar("HASH")
	given["ifHash"] = ifHash.Given
	remove.Flag(&args.confirm, "", "--confirm")
	doctor := p.Command("doctor", "read-only report: dead cited paths and commits, stale topics, near-duplicate titles")
	doctor.String(scopeOf("doctor", "both"), "", "--scope").Choices("project", "personal", "both")
	doctor.Int(&args.staleDays, "report topics not updated for DAYS days (default "+strconv.Itoa(StaleDays)+")",
		"--stale-days").Metavar("DAYS")
	doctor.Flag(&args.asJSON, "the report as JSON instead of text", "--json")
	p.Command("migrate", "move a path-keyed project store to the origin key (a plan without --confirm)").
		Flag(&args.confirm, "", "--confirm")
	rekey := p.Command("rekey", "copy a project's store to another origin key (a plan without --confirm)")
	rekey.Description = "Copy the store of origin --from (notes, revisions, topics) to origin --to, for a renamed or " +
		"moved repository. The --from store is only read and keeps working for the archive; a second run is a no-op. " +
		"With sync set up, the copy is synced at once; other machines import it at their next sync from a checkout " +
		"whose origin is --to; a failed sync exits 2 (the copy is then local only: rerun with --confirm to push it). " +
		"Origins: a remote URL or host/owner/repo."
	rekey.String(&args.from, "", "--from").Required().Metavar("ORIGIN")
	rekey.String(&args.to, "", "--to").Required().Metavar("ORIGIN")
	rekey.Flag(&args.confirm, "", "--confirm")
	sync := p.Command("sync", "share project and personal memory with other machines through the private memory repository")
	setup := sync.String(&args.setup, "clone the private memory repository once (with --confirm)", "--setup").Metavar("URL")
	given["setup"] = setup.Given
	sync.Flag(&args.confirm, "", "--confirm")
	sync.Flag(&args.background, "", "--background").Suppress()
	for _, name := range []string{"backup", "restore", "export-obsidian"} {
		item := p.CommandWithoutHelp(name)
		item.String(scopeOf(name, "project"), "", "--scope").Choices("project", "personal")
		if name == "restore" {
			item.Arg(&args.backupID, "backup_id", cli.One, "")
			item.Flag(&args.confirm, "", "--confirm")
		}
	}
	code, ok := p.Run(argv)
	if !ok {
		return nil, code, false
	}
	args.command = p.Chosen().Name()
	args.scope = "project"
	if scope, ok := scopes[args.command]; ok {
		args.scope = *scope
	}
	args.refGiven = given["ref"]()
	args.topicGiven = given["topic"]()
	args.textFileGiven = given["textFile"]()
	args.ifHashGiven = given["ifHash"]()
	args.setupGiven = given["setup"]()
	return args, 0, true
}
