package lane

// The constants of mux_lane/config.py: the documented LANE_* settings (docs/orchestration.md, "Lane settings") read
// from the environment, the rest module constants (shared.Constant*: only the test kit changes one). The Python read
// them once, at import; loadConfig reads them once per Main (and per in-process test).

import (
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	FilePollMS      = 5_000 // without the event bus only
	ErrorTail       = 6     // error markers count only on the last few screen lines
	ScreenTail      = 12
	SettleMS        = 300_000
	CloseWaitMin    = 10
	SubmitMS        = 60_000
	StartReadyS     = 15
	PruneAtClose    = 20
	PruneBoundS     = 2.0
	ResultTextMax   = 1_000_000
	TrustReadyMS    = 90_000
	CheckpointExit  = 4
	CheckpointPat   = "^CHECKPOINT"
	ReplacedExit    = 5 // a wait replaced by a newer send or wait on its lane: not an event
	ResultLines     = 200
	PutMax          = 1_000_000
	MaxDepthDefault = 1
)

// The settings and test constants loadConfig reads.
var (
	FileBackstopS       float64 // LANE_FILE_BACKSTOP_S (60)
	IdleGraceS          float64 // LANE_IDLE_GRACE_S (300)
	JobMinS             float64
	JobNoticeS          float64 // LANE_JOB_NOTICE_S (1200)
	HarnessGraceS       float64
	CallS               float64 // LANE_CALL_S, else LOOMUX_CALL_S (60)
	LockTimeoutS        float64
	CodexQueueTimeoutS  float64
	PruneDays           float64 // LANE_PRUNE_DAYS (14)
	FreshMainS          float64
	CheckpointBackstopS float64
	WatchPollS          float64
	WatchTickS          float64
	MineBackstopS       float64
	// ResumeMS is the unconfirmed send's resume guard (ResumeHold, the wait's pre-wait for work): RESUME_S (20) of
	// the test seam, in milliseconds; 20 s before the first loadConfig.
	ResumeMS = 20_000
)

// loadConfig reads the settings (a value that is not a number is Python's import-time ValueError).
func loadConfig() error {
	var err error
	read := func(suffix string, fallback float64) float64 {
		value, failure := shared.LaneEnvFloat(suffix, fallback)
		if failure != nil && err == nil {
			err = fmt.Errorf("ValueError: %v", failure)
		}
		return value
	}
	FileBackstopS = read("FILE_BACKSTOP_S", 60)
	IdleGraceS = read("IDLE_GRACE_S", 300)
	JobMinS = shared.ConstantFloat("mux_lane.config.JOB_MIN_S", 30.0)
	JobNoticeS = read("JOB_NOTICE_S", 1200)
	HarnessGraceS = shared.ConstantFloat("mux_lane.config.HARNESS_GRACE_S", 60.0)
	CallS = 60
	if raw := shared.CallSEnv(nil); raw != "" {
		value, failure := shared.PyFloat(raw)
		if failure != nil && err == nil {
			err = fmt.Errorf("ValueError: %v", failure)
		}
		CallS = value
	}
	LockTimeoutS = shared.ConstantFloat("mux_lane.config.LOCK_TIMEOUT_S", 10.0)
	CodexQueueTimeoutS = shared.ConstantFloat("mux_lane.config.CODEX_QUEUE_TIMEOUT_S", 30.0)
	PruneDays = read("PRUNE_DAYS", 14)
	FreshMainS = shared.ConstantFloat("mux_lane.config.FRESH_MAIN_S", 60.0)
	CheckpointBackstopS = shared.ConstantFloat("mux_lane.config.CHECKPOINT_BACKSTOP_S", 15.0)
	WatchPollS = shared.ConstantFloat("mux_lane.config.WATCH_POLL_S", 5.0)
	WatchTickS = shared.ConstantFloat("mux_lane.config.WATCH_TICK_S", 10.0)
	MineBackstopS = shared.ConstantFloat("mux_lane.config.MINE_BACKSTOP_S", 30.0)
	ResumeMS = int(math.Round(shared.ConstantFloat("mux_lane.config.RESUME_S", 20.0) * 1000))
	loadBackendConfig()
	return err
}

// Shells are the shells a job or a runner's login shell may be.
var Shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true}

// ErrorLine is a harness error at the bottom of a settled lane's screen, by the harness's own markers only
// (config.ERROR_LINE: Python's re.match, case-insensitive). The safeguard refusals ("Claude's safeguards flagged this
// message and stopped the reply", "Safeguards flagged this message", "This model's safeguards flagged this message.
// ...") are strings of the claude 2.1.358 binary: a content refusal, never a quota event (no quota.go detector).
var ErrorLine = regexp.MustCompile(`(?i)^(?:■\s*\S` +
	`|⚠\x{fe0f}?\s*(?:[\w-]+ )?quota (?:reached|exceeded)\b` +
	`|(?:⎿\s*)?(?:API Error\b` +
	`|(?:Claude )?(?:usage|\d+-hour|weekly|opus) limit (?:reached|hit)\b` +
	`|You've hit your (?:usage |weekly )?limit\b` +
	`|Invalid API key\b|Please run /login\b|Not logged in\b` +
	`|There's an issue with the selected model\b` +
	`|(?:(?:Claude|This model)'s )?safeguards flagged this message\b` +
	`|.*\bmodel\b.*\b(?:is not supported|does not exist)\b))`)

var (
	ResultLine = regexp.MustCompile("^[\\s>*_`#-]*RESULT:")
	DoneLine   = regexp.MustCompile("(?i)^[\\s>*_`#-]*RESULT:[\\s*_`]*done\\b")
)

// SettledUntil is anything but working: a Codex lane read from its screen may stay `unknown`.
var SettledUntil = []string{"idle", "done", "blocked", "unknown"}

// KnownSettled is what a close takes as settled without --force.
var KnownSettled = []string{"idle", "done", "blocked"}

// TrustDialog is a harness's workspace-trust dialog by its lines (spaces collapsed): from the last header to the
// footer.
type TrustDialog struct {
	Header, Question, Yes, Footer *regexp.Regexp // Header, Yes, Footer anchored (re.match); Question searched
	Cursor                        string         // the selected option's marker
}

// Find is this dialog on screen: (cursor row, "Yes" row) among its lines, ok false when it is not.
func (d TrustDialog) Find(lines []string) (int, int, bool) {
	last := -1
	for index, line := range lines {
		if d.Header.MatchString(line) {
			last = index
		}
	}
	if last < 0 {
		return 0, 0, false
	}
	footer := -1
	for index := last; index < len(lines); index++ {
		if d.Footer.MatchString(lines[index]) {
			footer = index
			break
		}
	}
	if footer < 0 {
		return 0, 0, false
	}
	dialog := lines[last:footer]
	var cursors, yes []int
	asked := false
	for index, line := range dialog {
		if strings.HasPrefix(line, d.Cursor) {
			cursors = append(cursors, index)
		}
		if d.Yes.MatchString(line) {
			yes = append(yes, index)
		}
		if d.Question.MatchString(line) {
			asked = true
		}
	}
	if !asked || len(cursors) != 1 || len(yes) != 1 {
		return 0, 0, false
	}
	return cursors[0], yes[0], true
}

// The workspace-trust dialogs of Claude Code (2.1.332), Antigravity (agy 1.5.25) and Codex (0.174.0).
var (
	ClaudeTrust = TrustDialog{regexp.MustCompile(`^Accessing workspace:`),
		regexp.MustCompile(`Is this a project you created or one you trust\?`),
		regexp.MustCompile(`^(?:❯\s*)?Yes, I trust this folder$`), regexp.MustCompile(`^Enter to confirm\b`), "❯"}
	AgyTrust = TrustDialog{regexp.MustCompile(`^Accessing workspace:`),
		regexp.MustCompile(`^Do you trust the contents of this project\?`),
		regexp.MustCompile(`^(?:>\s*)?Yes, I trust this folder$`),
		regexp.MustCompile(`^(?:↑/↓\s*)?Navigate · enter Confirm\b`), ">"}
	CodexTrust = TrustDialog{regexp.MustCompile(`^Folder access$`), regexp.MustCompile(`^Trust this folder\?`),
		regexp.MustCompile(`^(?:›\s*)?1\. Trust and continue$`),
		regexp.MustCompile(`^enter continue · esc back\b`), "›"}
)

// The name patterns (Python's fullmatch).
var (
	LaneName   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	PutName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	BranchName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
)

// The patterns as Python's messages print them.
const (
	LaneNamePattern   = "[a-z][a-z0-9_-]{0,31}"
	PutNamePattern    = "[A-Za-z0-9][A-Za-z0-9._-]{0,127}"
	BranchNamePattern = "[A-Za-z0-9][A-Za-z0-9._/-]{0,199}"
)

// CheckpointKinds are a checkpoint's kinds, the default first. A decision (#470) carries the owner's own words, quoted
// by an advisor lane, and a message (#504) the owner's request to send the coordinator one, quoted: with an alert, the
// only kinds an advise-class lane records (AdviseKinds), and a decision and a message only there (AdvisorOnlyKinds).
var CheckpointKinds = []string{"summary", "question", "alert", "decision", "message"}

// Decision is the checkpoint kind of an owner's decision an advisor relays.
const Decision = "decision"

// Message is the checkpoint kind of a message an advisor sends the coordinator on the owner's explicit request, their
// request quoted (#504): no decision, no authority.
const Message = "message"

// AdviseKinds are the checkpoint kinds an advise-class lane records: only a decision, a message the owner asked for or
// an alert goes to the coordinator from an advisor (nothing before a decision: no summary of a preference, a draft or
// progress).
var AdviseKinds = []string{Decision, Message, "alert"}

// AdvisorOnlyKinds are the checkpoint kinds only an advise-class lane records.
var AdvisorOnlyKinds = []string{Decision, Message}

const AsyncRefusal = "refused: this runs as `... &` inside a compound shell command (SIGINT and SIGQUIT are ignored, " +
	"as a shell starts an asynchronous list), so its outcome would wake nobody: the harness wakes on " +
	"the exit of the command it runs, not of a job inside it. Run one command per lane, never " +
	"`a & b & wait`: in Claude Code one run_in_background command each. Nothing was sent. " +
	"(LANE_ASYNC_OK=1 skips this check for a harness that ignores both " +
	"signals itself.)"

// Roles are the built-in role names, the protected ones (#649): each is bound to its class (BoundClasses), at table
// load and on the wire, one way (a role of another name may take any class). Without a table they are the only roles;
// every other role is a [roles.<name>] of the machine's table with its class (#415), and every [roles.<name>],
// theirs included, declares it. RetiredRoles are names a table may no longer route, with the issue.
var (
	Roles        = []string{"coordinator", "review", "advisor"}
	RetiredRoles = map[string]string{"test-author": "#155", "harness-verify": "#155"}
)

// The role classes the code keys its behavior on (#415), verbs since #649: a role is routing-table data, its class
// what it does.
const (
	ClassCoordinate = "coordinate" // a coordinator lane: explicit-only start without a route, nesting
	ClassWrite      = "write"      // writes in its worktree; its routes' vendors are what a review must cover
	ClassRead       = "read"       // read-only work
	ClassReview     = "review"     // a review: its chain only, named authors, their vendor skipped, coverage
	ClassAdvise     = "advise"     // an advisor (#470): read-only, no authority, no review; explicit-only start, never placed
)

// LegacyCoordinatorClass is class coordinate's spelling before #649: a table naming it is refused with the fix, a live
// record naming it has no class, and only a report names it, as the legacy value it is (LegacyClass).
const LegacyCoordinatorClass = "coordinator"

// The protected role names (contracts, hooks and tests use them): role coordinator is class coordinate, role review
// class review, role advisor class advise.
const (
	CoordinatorRole = "coordinator"
	ReviewRole      = "review"
	AdvisorRole     = "advisor"
)

var (
	// RoleClasses are the classes a role declares, `class = "<class>"`.
	RoleClasses = []string{ClassCoordinate, ClassWrite, ClassRead, ClassReview, ClassAdvise}
	// BoundClasses are the protected roles' classes: what a role of that name must declare, and the class of one
	// recorded without a role_class (a lane recorded before classes).
	BoundClasses = map[string]string{CoordinatorRole: ClassCoordinate, ReviewRole: ClassReview, AdvisorRole: ClassAdvise}
	// RoleName is a role's name.
	RoleName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// RoleNamePattern is RoleName as messages print it.
const RoleNamePattern = "[a-z][a-z0-9-]*"

// ExplicitOnly is whether a role of class starts on explicit --kind, --model and --effort when the table does not
// route it (a coordinator lane, an advisor lane): never on another role's route.
func ExplicitOnly(class string) bool { return class == ClassCoordinate || class == ClassAdvise }

// AdviseRecord is whether a start record is an advisor lane's (class advise).
func AdviseRecord(record *jsonvalue.Object) bool { return RecordClass(record) == ClassAdvise }

// ReportsToUser is a start record's reports_to: an owner-facing coordinator lane (lane start --owner-facing, #470). It
// answers to the owner in its own pane; the root that started it advises, accepts nothing and arms no wait on it.
const ReportsToUser = "user"

// OwnerFacing is whether a start record is an owner-facing coordinator lane's.
func OwnerFacing(record *jsonvalue.Object) bool {
	return record != nil && record.Value("reports_to") == ReportsToUser
}

// roleAboutField is a start record's and a forwarded start's role about: the caller's table's text at that start (#643).
// It describes the role to the lane and authorizes nothing.
const roleAboutField = "role_about"

// roleAboutMax bounds it, in runes.
const roleAboutMax = 300

// roleAbout is a role's about as a record, an envelope and a brief carry it: one printable line, at most roleAboutMax
// runes, so that no text of it can add a field or a rule to a brief.
func roleAbout(text string) string { return strings.TrimSpace(cut(oneLine(text), roleAboutMax)) }

// RecordClass is a live lane record's role class (#649: strict): its role_class when it is a class and its role may
// take it, else, when it names none, its protected role's (a lane recorded before classes); "" for a record without a
// role, with an unknown role and no class, or whose role_class is anything else (LegacyClass says which). Only what
// it returns grants a class's behavior.
func RecordClass(record *jsonvalue.Object) string {
	class, _ := recordClass(record)
	return class
}

// recordClass is RecordClass and the role_class it refused (nil when it refused none).
func recordClass(record *jsonvalue.Object) (string, any) {
	if record == nil {
		return "", nil
	}
	role, hasRole := record.Value("role").(string)
	given, named := record.Get("role_class")
	if !named || given == nil {
		return BoundClasses[role], nil
	}
	class, isText := given.(string)
	bound, protected := BoundClasses[role]
	if !isText || !contains(RoleClasses, class) || !hasRole || !RoleName.MatchString(role) ||
		protected && class != bound {
		return "", given
	}
	return class, nil
}

// LegacyClass is how a report names a live record's role_class that RecordClass refused: the legacy spelling of
// coordinate (#649) told apart from any other value; "" when it refused none. It is reporting only and grants nothing.
func LegacyClass(record *jsonvalue.Object) string {
	_, refused := recordClass(record)
	switch {
	case refused == nil:
		return ""
	case refused == LegacyCoordinatorClass:
		return fmt.Sprintf("role_class %s is the spelling before #649 of %s: it grants no class here (close the lane "+
			"and start it again)", jsonvalue.Quote(LegacyCoordinatorClass), ClassCoordinate)
	}
	return fmt.Sprintf("role_class %s is no class of role %s: it grants no class here", jsonvalue.Repr(refused),
		jsonvalue.Repr(record.Value("role")))
}

// MaxDepth is LANE_MAX_DEPTH, read at each start; ok false when it is not a whole number >= 0.
func MaxDepth() (int, bool) {
	value := strings.TrimSpace(shared.LaneEnv("MAX_DEPTH", "", nil))
	if value == "" {
		value = fmt.Sprint(MaxDepthDefault)
	}
	number := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, false
		}
		number = min(number*10+int(r-'0'), 1<<30) // deeper than any tree: as good as unbounded
	}
	return number, true
}

// Access is each harness's full-access arguments.
var Access = map[string][]string{
	"agy":    {"--dangerously-skip-permissions"},
	"claude": {"--permission-mode", "bypassPermissions", "--no-chrome"},
	"codex":  {"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust"},
	"pi":     {},
}

// LaneEnvByKind is what a lane's pane exports before its root starts, by kind (in order).
var LaneEnvByKind = map[string][][2]string{
	"claude": {{"ENABLE_CLAUDEAI_MCP_SERVERS", "false"}, {"CLAUDE_CODE_DISABLE_ARTIFACT", "1"}},
}

// LaneArgs is a lane harness's own arguments after its full access, by kind: a Pi lane connects to no MCP server and
// carries no MCP tool (#642).
var LaneArgs = map[string][]string{
	"pi": {"--no-mcp"},
}

// PiExcludedTools are the tools a Pi lane has no use for, for Pi's --exclude-tools: schema and prompt lines leave its
// requests (#642). Excluded there, no extension registers or reactivates one, whatever the load order.
//   - ask_user_question: nobody watches a lane's pane, and its questions go to its coordinator; an owner-facing lane and
//     an advisor ask the owner.
//   - edit: a review or advise lane changes no file. Its class says so, not its brief's writer flag, which comes later.
//   - lane_wait: only a coordinator lane has lanes.
//   - worktrunk: a lane's worktree is given.
func PiExcludedTools(class string, ownerFacing bool) []string {
	var excluded []string
	if !ownerFacing && class != ClassAdvise {
		excluded = append(excluded, "ask_user_question")
	}
	if class == ClassReview || class == ClassAdvise {
		excluded = append(excluded, "edit")
	}
	if class != ClassCoordinate {
		excluded = append(excluded, "lane_wait")
	}
	return append(excluded, "worktrunk")
}

// ForwardInterface is the forwarding interface's number (forwarding.go, forwarded.go): 5, the highest this machine
// implements (a var only so a test's engine of another version can speak another, in its own process, as the Python
// tests patch the module constant). One constant per wire-visible change; every message is sent at the highest its
// content needs, never at ForwardInterface() because it is the newest (#650). 3 (#407): a start is retry-safe (the
// caller's pending pointer and start nonce, the target's `created: false`, its origin fetch and base refusal), so a
// start and a pending start's resolution need it on both sides; `lane locate` and `lane clone`. 4 (#407): a start's
// base bundle (BundleInterface) and the branch's holders on other machines (start.holders, HoldersInterface: its
// target refuses a branch another machine holds), the placement probe and an env-files. 5 (#650): a start carrying a
// panel seat (PanelSeatInterface). 6 (#649): a start carrying a role, whose class is a verb (ClassInterface).
var ForwardInterface = func() int { return ClassInterface }

// ForwardInterfaceFloor is the oldest interface a target still serves, for every command but a start: a machine one
// version behind keeps answering for the lanes it already runs (docs/orchestration.md, Cutover).
const ForwardInterfaceFloor = 2

// StartInterfaceFloor is the oldest interface a target serves a start at (the retry-safe start, a pending start's
// resolution, locate and clone): a start without a base bundle is sent at it, so a machine on 3 still takes it.
const StartInterfaceFloor = 3

// BundleInterface is the interface a start carrying a base bundle needs on both machines: a target on 3 would ignore
// the bundle, so it refuses the start instead (it serves only its own interface and older), and a target on 4
// refuses a bundle sent at an older one.
const BundleInterface = 4

// HoldersInterface is the interface a start carrying holders of its branch (start.holders, #407) needs on both
// machines: a target on 3 would ignore them and admit a second writer of the branch, so the start is sent at it and a
// target on 3 refuses it. A start whose holders are none is sent at StartInterfaceFloor like any other.
const HoldersInterface = 4

// EnvFilesInterface is the interface an env-files (wt-env's, #411) is sent at and needs on the target: a target
// older than it has no env-files, one newer serves it at it.
const EnvFilesInterface = 4

// ProbeInterface is the interface placement's probe (`locate --probe`, #407) is sent at: a target older than it
// refuses the unknown --probe and says its interface (olderTarget).
const ProbeInterface = 4

// PanelSeatInterface is the interface a start carrying a panel seat (#650: start.panel_seat and its taken route's
// panel_primary) is sent at and needs on the target: a target on 4 refuses it before it reads the envelope (it serves
// its own interface and older), never ignores the seat, and a target on 5 refuses a seat sent at an older interface as
// forged (no caller below 5 ever sends one).
const PanelSeatInterface = 5

// ClassInterface is the interface a start carrying a role (#649: start.role and its role_class, a verb) is sent at
// and needs on both machines. A target below it would read class coordinate as unknown, or write the old spelling, so
// it refuses the start before it reads the envelope (it serves its own interface and older); a target on it reads the
// envelope and refuses a role sent at an older interface before anything is done (ForwardedMain), and a class without
// a role at any interface. The caller never sends it again at an older one: a start
// without a role keeps StartInterfaceFloor, and every other command its own floor.
const ClassInterface = 6

// startInterface is the interface a start carrying no base bundle, no holders and no seat, and the commands of
// interface 3, are sent at.
func startInterface() int { return min(ForwardInterface(), StartInterfaceFloor) }
