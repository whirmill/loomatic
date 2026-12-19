package gitff

// description is the help's description: git-ff-default's docstring after its first paragraph, printed as written.
const description = "  git-ff-default [--timeout S] [--force] [PATH...]      (PATH defaults to the current directory)\n" +
	"\n" +
	"Each PATH maps to its repository's primary checkout (a linked worktree maps to the\n" +
	"main one; repositories are deduplicated). There it fetches origin (no prompts)\n" +
	"and fast-forwards only when the checkout has the default branch checked\n" +
	"out (origin/HEAD, else the remote's HEAD) and `git merge --ff-only` succeeds:\n" +
	"unrelated local changes are fine, a conflicting one makes git refuse. It never\n" +
	"stashes, resets, forces, switches branches or updates a branch that is not\n" +
	"checked out.\n" +
	"\n" +
	"It also leaves a primary checkout alone while something else uses it, before\n" +
	"any network call:\n" +
	"- a live lane or herdr-service record whose cwd is inside it (records\n" +
	"  under ${XDG_STATE_HOME:-~/.local/state}; remote lanes are not counted);\n" +
	"- a Herdr pane whose cwd is inside it (`herdr pane list` on this machine);\n" +
	"- a Rex block whose working directory is inside it, when a Rex CLI resolves\n" +
	"  (~/.local/bin/rex, else $REX_BIN_DIR/rex): `rex --autostart=false ls --json`\n" +
	"  lists the sessions, `rex --autostart=false block ls -s SID --json\n" +
	"  --short=false` the blocks of each (Rex 1.0.1 refuses -A with --json), and\n" +
	"  `rex --autostart=false block call -b B pwd` reads each terminal block's last\n" +
	"  reported directory. It never starts a Rex server. A\n" +
	"  Rex that does not answer (no server, a timeout, unreadable output) holds\n" +
	"  nothing it has not already shown: the line ends with `; note: Rex did not\n" +
	"  answer (<why>), its blocks not counted`. The shim's exit 127 (no Rex\n" +
	"  installed) is no Rex at all, without a note.\n" +
	"The caller never counts: neither its cwd nor its own pane ($HERDR_PANE_ID) or\n" +
	"block ($REX_BLOCK), nor a lane record of that pane, so `lane start` run\n" +
	"from the primary checkout still fast-forwards it. Such a checkout prints\n" +
	"`skipped (in use by <who>)`; --force, for an explicit caller who knows, skips\n" +
	"this check. When Herdr does not answer, the records count as live.\n" +
	"\n" +
	"--timeout S is the whole run's time budget (default 45 s, or\n" +
	"$GIT_FF_DEFAULT_TIMEOUT_S): every git call, and the Herdr and Rex listings, gets\n" +
	"what is left of it, so this run ends before its callers' own bounds (lane\n" +
	"start 60 s, forge-task finish 90 s per machine) and names the step that ran\n" +
	"out. A repository reached after the budget is spent is skipped with that reason.\n" +
	"\n" +
	"One line per repository on stdout, `<path>: <outcome>`, for example\n" +
	"  ~/Sources/o/r: main fast-forwarded 3 commits (origin/main)\n" +
	"  ~/Sources/o/r: main up to date (origin/main)\n" +
	"  ~/Sources/o/r: skipped (on branch feat/x, default main)\n" +
	"  ~/Sources/o/r: skipped (in use by lane review-x, pane w1:p3 (svc-web); --force updates anyway)\n" +
	"  ~/Sources/o/r: skipped (in use by rex block block:00000000-0000-7000-8000-000000000001 (api); --force updates anyway)\n" +
	"Exit 0 whatever each repository's outcome (skips, fetch failures); 2 on usage errors.\n" +
	""
