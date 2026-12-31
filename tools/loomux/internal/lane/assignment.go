package lane

// What a coordinator hands a lane: briefs, files, capabilities; reading its screen (assignment.py).

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// ReadLane is `lane read`: the lane's recent screen.
func ReadLane(lane string, lines int) error {
	UseLaneRecord(lane)
	text, failure, err := ScreenText(lane, lines)
	if err != nil {
		return err
	}
	if text == nil {
		return Fail("cannot read lane %s (%s): %s status shows whether its pane is gone", lane, failure, Tool)
	}
	out := *text
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	fmt.Fprint(stdout, out)
	return nil
}

// resultStamp is a new result file's time (a seam: the Python tests patch assignment.time.strftime).
var resultStamp = func() string { return time.Now().Format("20060102-150405") }

// NewResultFile is a new task's result file in the lane's directory, its name reserved under .meta/reserved.
func NewResultFile(lane string) (string, error) {
	if !LaneName.MatchString(lane) {
		return "", Fail("a new result file needs the lane's name, not a pane ID")
	}
	directory := LaneDir(lane)
	reserved, err := ReservedDir(lane)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(reserved, 0o777); err != nil {
		return "", err
	}
	stamp := resultStamp()
	for seq := 1; ; seq++ {
		path := filepath.Join(directory, fmt.Sprintf("result-%s-%d.md", stamp, seq))
		if lexists(path) {
			continue
		}
		fd, err := syscall.Open(filepath.Join(reserved, filepath.Base(path)),
			syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0o600)
		if err == syscall.EEXIST {
			continue
		}
		if err != nil {
			return "", &os.PathError{Op: "open", Path: filepath.Join(reserved, filepath.Base(path)), Err: err}
		}
		syscall.Close(fd)
		if !lexists(path) {
			return path, nil
		}
	}
}

// ReserveResult reserves a kept result file's name again: a restart (lane reroute) keeps its brief while its lane
// directory, and the reservations in it, are new, so a brief allocated in the same second would get the same name
// and its `send --brief` be refused as already sent. (The Python engine has the same gap; its slower processes hide
// it.) A name outside the lane's directory is not one NewResultFile gave out: it is left alone.
func ReserveResult(lane, path string) {
	if reserving != nil {
		reserving()
	}
	if path == "" || filepath.Dir(path) != LaneDir(lane) {
		return
	}
	reserved, err := ReservedDir(lane)
	if err != nil || os.MkdirAll(reserved, 0o777) != nil {
		return
	}
	fd, err := syscall.Open(filepath.Join(reserved, filepath.Base(path)), syscall.O_WRONLY|syscall.O_CREAT|syscall.O_CLOEXEC, 0o600)
	if err == nil {
		syscall.Close(fd)
	}
}

// reserving, when set, runs as ReserveResult begins (the tests' probe of the records lock it runs under).
var reserving func()

// lexists is os.path.lexists.
func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// Assigning is one `lane send`'s assignment record on the target's machine.
type Assigning struct {
	Target    string
	Directory string
	Where     Instance
	Prior     *jsonvalue.Object
	Rotating  bool
	Snapshot  *jsonvalue.Object
	Before    *jsonvalue.Object
}

// Begin writes the snapshot, before the submission.
func (a *Assigning) Begin(resultPath string, checkpoints *jsonvalue.Object, sent *float64) (*jsonvalue.Object, error) {
	var path any
	if resultPath != "" {
		path = resultPath
	}
	before, snapshot, err := Begin(a.Directory, a.Where, a.Target, a.Rotating, path, checkpoints, sent)
	if err != nil {
		return nil, err
	}
	a.Before, a.Snapshot = before, snapshot
	return snapshot, nil
}

// Submitted is after the submission: what happened, for the log.
func (a *Assigning) Submitted(failure *string, shown string) (string, error) {
	if a.Snapshot == nil {
		return "no snapshot", nil
	}
	if failure != nil && shown == "" {
		kept, err := RestoreAssignment(a.Directory, a.Where, a.Before, a.Snapshot)
		if err != nil {
			return "", err
		}
		if kept {
			return "not sent: the prior assignment restored", nil
		}
		return "not sent: a later send's record kept", nil
	}
	_, err := SubmittedRecord(a.Directory, a.Where, a.Snapshot, optional(shown),
		!jsonvalue.Eq(a.Snapshot.Value("send_id"), a.Before.Value("send_id")))
	if err != nil {
		return "", err
	}
	if shown == "" {
		shown = "submitted"
	}
	return fmt.Sprintf("%s: send %s", shown, jsonvalue.Str(a.Snapshot.Value("send_id"))), nil
}

// PaneIdentity is the pane's server and instance for its start record ({} when the provider cannot tell).
func PaneIdentity(p Identifies, pane string) *jsonvalue.Object {
	where, err := InstanceOf(p, pane)
	if err != nil || where == nil {
		return jsonvalue.NewObject()
	}
	return jsonvalue.NewObject("server", where.Server, "instance", where.Instance)
}

// SendTarget is where target's assignment record lives and the pane instance it is keyed to; nil when the pane is
// gone or no agent has the name; the provider's error when it cannot tell.
func SendTarget(target string, record *jsonvalue.Object) (string, *Instance, error) {
	p, err := CurrentBackend()
	if err != nil {
		return "", nil, err
	}
	pane := record.Value("pane_id")
	if record.Len() == 0 {
		if LaneName.MatchString(target) {
			pane = nil
			if found := p.NamedAgent(target); found != "" {
				pane = found
			}
		} else {
			pane = target
		}
	}
	paneID, ok := pane.(string)
	if !ok || paneID == "" {
		return "", nil, nil
	}
	server, _ := record.Value("server").(string)
	instance, _ := record.Value("instance").(string)
	if server != "" && instance != "" {
		meta, err := LaneMeta(target)
		if err != nil {
			return "", nil, err
		}
		return meta, &Instance{p.Name(), server, paneID, instance}, nil
	}
	where, err := InstanceOf(p, paneID)
	if err != nil {
		return "", nil, err
	}
	if where == nil && record.Len() > 0 && LaneName.MatchString(target) {
		if moved := p.NamedAgent(target); moved != "" && moved != paneID {
			if where, err = InstanceOf(p, moved); err != nil {
				return "", nil, err
			}
		}
	}
	if where == nil {
		return "", nil, nil
	}
	if record.Len() > 0 {
		meta, err := LaneMeta(target)
		return meta, where, err
	}
	return PaneMeta(*where), where, nil
}

// AssigningFor is assignment.assigning: this send's assignment record (nil when its target has no pane instance).
func AssigningFor(target string, record *jsonvalue.Object, brief string, newResult bool, directory string,
	where *Instance) (*Assigning, error) {
	if where == nil {
		var err error
		directory, where, err = SendTarget(target, record)
		if err != nil || where == nil {
			return nil, err
		}
	}
	prior := CurrentAssignment(directory, *where)
	return &Assigning{Target: target, Directory: directory, Where: *where, Prior: prior,
		Rotating: newResult || brief != ""}, nil
}

// AssignmentRefusal is why this send is refused ("" when it is not).
func AssignmentRefusal(plan *Assigning, brief string) string {
	if brief == "" {
		return ""
	}
	if plan.Prior != nil && jsonvalue.Eq(brief, plan.Prior.Value("result_path")) {
		return fmt.Sprintf("--brief: the brief was sent already (send %s, result %s): send an addendum without "+
			"--brief, or `%s brief` a new task", jsonvalue.Str(plan.Prior.Value("send_id")), brief, Tool)
	}
	if lexists(brief) {
		return Used(brief)
	}
	return ""
}

// Used is the refusal of a result path already used.
func Used(path string) string {
	return fmt.Sprintf("%s is already used (the file is there: its content would read as this send's result): "+
		"`%s brief` a new task, or send --new-result", path, Tool)
}

// Kickoff is the prompt that hands a lane its brief, with the note a restart adds.
func Kickoff(record *jsonvalue.Object) string {
	who := "your coordinator"
	if record.Truthy("coordinator") {
		who = "coordinator pane " + jsonvalue.Str(record.Value("coordinator"))
	}
	if OwnerFacing(record) { // no coordinator above it (#470)
		who = "started by the pane that prompts you, which advises; you answer to the owner"
		if record.Truthy("coordinator") {
			who = "started by pane " + jsonvalue.Str(record.Value("coordinator")) + ", which advises; you answer to the owner"
		}
	} else {
		who = "for " + who
	}
	text := fmt.Sprintf("You are a delegated root %s. Read and follow %s. Write your whole result to %s; its last "+
		"line is `RESULT: done` or `RESULT: BLOCKED <reason>`.", who, jsonvalue.Str(record.Value("brief")),
		jsonvalue.Str(record.Value("brief_result")))
	if AdviseRecord(record) { // the brief opens an advisor; a question to answer is a consultation (#533)
		text = fmt.Sprintf("You are an advisor %s. Read and follow %s: it opens your lane. Write %s only if it asks "+
			"you something (its last line `RESULT: done` or `RESULT: BLOCKED <reason>`); a question that expects your "+
			"answer comes later with its own result file.", who, jsonvalue.Str(record.Value("brief")),
			jsonvalue.Str(record.Value("brief_result")))
	}
	if note, ok := record.Value("brief_note").(string); ok {
		text += note
	}
	return text
}

// BriefArgs are `lane brief`'s arguments.
type BriefArgs struct {
	Lane, Task, Branch, Forge, Result string
	Writes, Skill, Check, Service     []string
	GitGrant                          []string // the destructive git forms granted (gitgrant.go, #478)
	ReadOnly                          bool
}

var sectionCache = map[string]*regexp.Regexp{}

// readText is Path.read_text(encoding="utf-8-sig"): the BOM dropped; an error for undecodable bytes.
func readText(path string) (string, error) {
	data, err := readFile(path)
	if err != nil {
		return "", err
	}
	text := strings.TrimPrefix(string(data), "\uFEFF")
	if !utf8Valid(text) {
		return "", fmt.Errorf("'utf-8' codec can't decode bytes: invalid continuation byte")
	}
	return text, nil
}

// Brief is `lane brief`.
func Brief(args BriefArgs) error {
	record := UseLaneRecord(args.Lane)
	if !record.Truthy("pane_id") {
		return Fail("%s: no start record here (%s start creates it)", args.Lane, Tool)
	}
	raw, err := readText(expandUser(args.Task))
	if err != nil {
		return Fail("cannot read %s: %s", args.Task, osErrorText(err))
	}
	task := pyStrip(raw)
	var missing []string
	for _, name := range []string{"Objective", "Acceptance"} {
		pattern, ok := sectionCache[name]
		if !ok {
			pattern = regexp.MustCompile(`(?im)^#+[ \t\n\r\f\v]*` + name + `\b`)
			sectionCache[name] = pattern
		}
		if !pattern.MatchString(task) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return Fail("%s has no section headed %s (`## Objective`, `## Acceptance`)", args.Task,
			strings.Join(missing, " or "))
	}
	advisor := AdviseRecord(record)
	if advisor && len(args.Writes) > 0 {
		return Fail("%s is an advisor lane (class %s): it changes nothing but its result files and checkpoints, so "+
			"its brief is --read-only, never --writes; nothing was written", args.Lane, ClassAdvise)
	}
	cwd := record.Str("cwd")
	branch := args.Branch
	if branch == "" {
		branch = record.Str("branch")
	}
	if branch == "" && cwd != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		output, _ := exec.CommandContext(ctx, "git", "-C", cwd, "branch", "--show-current").Output()
		cancel()
		branch = strings.TrimSpace(string(output))
	}
	if len(args.Writes) > 0 && branch == "" {
		return Fail("a writer's brief names its branch: pass --branch")
	}
	result := args.Result
	if result == "" {
		if result, err = NewResultFile(args.Lane); err != nil {
			return err
		}
	}
	forge := args.Forge
	if forge == "" {
		forge = "none: no commit, push, issue, PR or merge"
		if len(args.Writes) > 0 {
			forge = "commit locally only; no push, issue, PR or merge"
		}
	}
	remote := record.Truthy("coordinator_machine")
	coordinator := "the pane that prompts you"
	if record.Truthy("coordinator") {
		coordinator = "pane " + jsonvalue.Str(record.Value("coordinator"))
	}
	if remote {
		coordinator += ", on another machine: reach it only through your result file and checkpoints"
	}
	ownership := "read-only: change nothing but your result file and checkpoints"
	if len(args.Writes) > 0 {
		ownership = "writer"
	}
	if advisor {
		ownership = "advisor: read-only"
	}
	machine := ""
	if remote {
		machine = record.Str("machine_label")
	}
	role, about := "", ""
	if name := record.Str("role"); name != "" {
		role = fmt.Sprintf("%s (%s)", name, orDefault(RecordClass(record), "unknown class"))
		about = roleAbout(record.Str(roleAboutField))
	}
	starter := "Coordinator"
	if OwnerFacing(record) {
		starter, coordinator = "Started by", coordinator+", which advises"
	}
	seat, seatNote := "", ""
	if panel := PanelSeatOf(record); panel != nil {
		seat = strings.TrimPrefix(SeatText(panel, RouteOf(record)), "panel seat ")
		if sameVendorSeat(panel) {
			seatNote = sameVendorSeatNote
		}
	}
	fields := [][2]string{{starter, coordinator}, {"Machine", machine}, {"Role", role}, {"Role about", about},
		{"Panel seat", seat}, {"NOTE", seatNote},
		{"Working directory", cwd}, {"Branch", branch}, {"Ownership", ownership},
		{"You may write", strings.Join(args.Writes, "; ")}, {"Forge and Git authority", forge}, gitGrantField(args.GitGrant),
		{"Load these skills", strings.Join(args.Skill, ", ")},
		{"Checks to run", strings.Join(args.Check, "; ")},
		{"Shared or rate-limited services", strings.Join(args.Service, "; ")}}
	var text strings.Builder
	fmt.Fprintf(&text, "# Assignment: lane %s\n\n", args.Lane)
	for _, field := range fields {
		if field[1] != "" {
			fmt.Fprintf(&text, "- %s: %s\n", field[0], field[1])
		}
	}
	rules := StandingRules
	if advisor {
		rules = AdvisorRules
	} else if OwnerFacing(record) {
		rules = OwnerFacingStandingRules
	}
	text.WriteString("\n" + task + "\n\n## Standing rules\n\n" +
		strings.ReplaceAll(ToolWords(rules), "{result}", result) + "\n")
	switch {
	case OwnerFacing(record):
		text.WriteString(OwnerFacingRule + "\n" + ToolWords(OwnerFacingCoordinatorRule) + "\n")
	case record.Value("orchestrate") == true:
		text.WriteString(ToolWords(CoordinatorRule) + "\n")
	}
	path, _, err := PutLocal(args.Lane, "brief-"+time.Now().Format("20060102-150405")+".md", []byte(text.String()))
	if err != nil {
		return err
	}
	record, err = UpdateRecord(StatePath(args.Lane, ".lane"), func(data *jsonvalue.Object) bool {
		data.Set("brief", path).Set("brief_result", result).Set("brief_writer", len(args.Writes) > 0)
		setGitGrant(data, args.GitGrant)
		data.Delete("brief_note")
		return true
	}, false, nil)
	if err != nil {
		return err
	}
	if record == nil {
		return Fail("%s: its start record is gone (closed meanwhile?); the brief stays at %s", args.Lane, path)
	}
	where := ""
	if remote && record.Truthy("machine_label") {
		where = " on " + jsonvalue.Str(record.Value("machine_label"))
	}
	next := " --timeout-min <n> (Claude Code: its own run_in_background command; Pi: lane_wait with brief)"
	if OwnerFacing(record) {
		next = noWaitFor(true, false)
	} else if rewoken(args.Lane) {
		next = rewokenSend
	}
	fmt.Fprintf(stdout, "brief: %s%s\nresult: %s%s\nprompt: %s\nnext: %s send %s --brief%s\n", path, where, result, where,
		Kickoff(record), Tool, args.Lane, next)
	return nil
}

// Put is `lane put`: copy a file into the lane's directory.
func Put(lane, source, name string) error {
	if UseLaneRecord(lane).Len() == 0 {
		return Fail("%s: no start record here (%s start creates it)", lane, Tool)
	}
	data, err := os.ReadFile(expandUser(source))
	if err != nil {
		return Fail("cannot read %s: %s", source, osErrorText(err))
	}
	if name == "" {
		name = filepath.Base(source)
	}
	if !PutName.MatchString(name) {
		return Fail("put: the file name %s must match %s (no directories)", jsonvalue.Quote(name), PutNamePattern)
	}
	if len(data) > PutMax {
		return Fail("put: %d bytes is above the %d-byte bound", len(data), PutMax)
	}
	target, replaced, err := PutLocal(lane, name, data)
	if err != nil {
		return err
	}
	record := UseLaneRecord(lane)
	where := ""
	if record.Truthy("coordinator_machine") && record.Truthy("machine_label") {
		where = " on " + jsonvalue.Str(record.Value("machine_label"))
	}
	suffix := ""
	if replaced {
		suffix = " (replaced the earlier copy)"
	}
	fmt.Fprintf(stdout, "%s%s%s\n", target, where, suffix)
	return nil
}
