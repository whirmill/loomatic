package lane

// The lane guard (guard.py): the generic handler of a multiplexer's pane-state hook (Herdr's laneguard plugin). A
// lane with no armed wait that turns blocked, or settles with a fresh RESULT: line nobody waits for; an advisor lane
// that settles with checkpoints its coordinator was not told and no wait or watch of that coordinator on it; a
// coordinator pane that settles while its lanes need a wait nothing will arm, or that is gone with open lanes; a gone
// service pane, handed to `loomux-service closed`. Hook never fails loudly.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// The guard's states and bounds.
var (
	GuardSettled = []string{"idle", "done"}
	GuardGone    = []string{"pane_exited", "pane_closed"}
)

const (
	SettleDefaultS  = 3.0
	SettleMaxS      = 5.0
	ServiceBin      = "" // the loomux-service to run, a constant only the test kit sets
	ServiceTimeoutS = 20
)

// SettleS is the re-check delay before a lane or coordinator notice: LANE_GUARD_SETTLE_S, else 3, at most 5.
func SettleS(value *string) float64 {
	text := os.Getenv("LANE_GUARD_SETTLE_S")
	if value != nil {
		text = *value
	}
	if text == "" {
		return SettleDefaultS
	}
	number, err := shared.PyFloat(text)
	if err != nil {
		return SettleDefaultS
	}
	return min(max(number, 0), SettleMaxS)
}

var unsafePane = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

func guardSafe(pane string) string { return unsafePane.ReplaceAllString(pane, "_") }

// SpellFile records that this coordinator pane's current idle spell was told.
func SpellFile(pane string) string {
	return filepath.Join(StateDir(), ".laneguard-idle-"+guardSafe(pane))
}

// GoneFile records that this gone coordinator pane's open lanes were told.
func GoneFile(pane string) string {
	return filepath.Join(StateDir(), ".coordinator-gone-"+guardSafe(pane))
}

// guardRow is (lane, record, its coordinator is on another machine).
type guardRow struct {
	lane   string
	record *jsonvalue.Object
	mirror bool
}

func guardRecords() []guardRow {
	var rows []guardRow
	for _, row := range LaneRecords(".lane") {
		if !row.Record.Truthy("machine") {
			rows = append(rows, guardRow{row.Lane, row.Record, row.Record.Truthy("coordinator_machine")})
		}
	}
	return rows
}

// laneFor is the recorded lane this pane belongs to: by its record's pane first, then by the pane's label.
func laneFor(pane, label string) *guardRow {
	rows := guardRecords()
	for index := range rows {
		if jsonvalue.Eq(rows[index].record.Value("pane_id"), pane) {
			return &rows[index]
		}
	}
	if label != "" && LaneName.MatchString(label) {
		for index := range rows {
			if rows[index].lane == label {
				return &rows[index]
			}
		}
	}
	return nil
}

// WaitArmed is whether a pid file here names a live wait on this lane, or its coordinator's live listener follows it
// (listenerOf).
func WaitArmed(lane string) bool {
	var paths []string
	for _, suffix := range []string{".pid", ".watch", ".remote-pid"} {
		paths = append(paths, StatePath(lane, suffix))
	}
	meta, err := LaneMeta(lane)
	if err != nil {
		panic(err)
	}
	paths = append(paths, WaitMarkers(meta, WaitPrefix)...)
	paths = append(paths, WaitMarkers(meta, WatchPrefix)...)
	paths = append(paths, WaitMarkers(meta, StreamPrefix)...)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		value, err := jsonvalue.DecodeString(string(data))
		if err != nil {
			continue
		}
		pid := value
		if object, ok := value.(*jsonvalue.Object); ok {
			pid = object.Value("pid")
		}
		number, ok := jsonvalue.Int(pid)
		if flag, isBool := pid.(bool); isBool {
			number, ok = 0, true
			if flag {
				number = 1
			}
		}
		if !ok || jsonvalue.IsFloat(pid) {
			continue
		}
		command, _ := psCommand(number)
		if WaitsOn(command, lane) {
			return true
		}
	}
	return listenerOf(lane) != nil
}

// guardAssigned is a lane's current assignment record, where it lives and the pane instance it is keyed to.
type guardAssigned struct {
	directory string
	where     Instance
	record    *jsonvalue.Object
}

// assignedOf is lane's current assignment record: keyed to the pane instance its start recorded, else to the one the
// provider names for its recorded pane now; nil when it has none, a stale one or the provider cannot tell.
func assignedOf(p provider.Provider, lane string, start *jsonvalue.Object) (found *guardAssigned) {
	pane, _ := start.Value("pane_id").(string)
	if pane == "" {
		return nil
	}
	defer func() {
		if recover() != nil {
			found = nil
		}
	}()
	server, _ := start.Value("server").(string)
	instance, _ := start.Value("instance").(string)
	var where *Instance
	if server != "" && instance != "" {
		backend := "herdr"
		if start.Truthy("backend") {
			backend = jsonvalue.Str(start.Value("backend"))
		}
		where = &Instance{backend, server, pane, instance}
	} else {
		named, err := InstanceOf(p, pane)
		if err != nil {
			return nil
		}
		where = named
	}
	if where == nil {
		return nil
	}
	directory, err := LaneMeta(lane)
	if err != nil {
		return nil
	}
	record := CurrentAssignment(directory, *where)
	if record == nil {
		return nil
	}
	return &guardAssigned{directory, *where, record}
}

// The told digests a fresh result is judged against.
const (
	toldDelivered = "delivered"
	toldAnnounced = "announced"
)

// freshResult is (RESULT: line, digest, result file) when the lane's current result file ends with a RESULT: line
// whose digest none of told holds; ok false otherwise.
func freshResult(found *guardAssigned, told ...string) (string, string, string, bool) {
	if found == nil || found.record == nil {
		return "", "", "", false
	}
	named, _ := found.record.Value("result_path").(string)
	if named == "" {
		return "", "", "", false
	}
	path := expandUser(named)
	line, digest := ReadResult(path)
	if line == "" || digest == "" || digest == AtSendDigest(found.record) {
		return "", "", "", false
	}
	for _, field := range told {
		if jsonvalue.Eq(found.record.Value(field), digest) {
			return "", "", "", false
		}
	}
	return line, digest, path, true
}

// judgeFresh is freshResult as the guard calls it (a seam: the Python test patches guard.fresh_result).
var judgeFresh = freshResult

// deliveredHere is whether a wait or watch delivered the current result of a lane on another machine to this
// coordinator pane (its cursor kept here holds a result and the send time of the delivery).
func deliveredHere(lane, pane string) (delivered bool) {
	defer func() {
		if recover() != nil {
			delivered = false
		}
	}()
	meta, err := LaneMeta(lane)
	if err != nil {
		return false
	}
	path, err := CursorPath(meta, pane)
	if err != nil {
		return false
	}
	kept := shared.ReadJSON(path)
	_, isText := kept.Value("result").(string)
	sent := kept.Value("sent")
	_, isBool := sent.(bool)
	_, isNumber := jsonvalue.Float(sent)
	return kept != nil && isText && isNumber && !isBool
}

// claimSpell records this idle spell atomically; false when another run of the handler already did.
func claimSpell(pane string, lanes []string) (bool, error) {
	spell := SpellFile(pane)
	handle, err := os.CreateTemp(filepath.Dir(spell), ".laneguard-tmp-")
	if err != nil {
		return false, err
	}
	name := handle.Name()
	defer os.Remove(name)
	_, err = handle.WriteString(jsonvalue.Dump(jsonvalue.NewObject("time", now(), "lanes", stringsAny(lanes))))
	if closeErr := handle.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false, err
	}
	if err := os.Link(name, spell); err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// serviceTool is the loomux-service to hand a gone service pane to ("" for none).
func serviceTool() string {
	for _, candidate := range []string{shared.ConstantString("mux_lane.guard.SERVICE_BIN", ServiceBin),
		shared.LookPath("loomux-service"), filepath.Join(userHome(), ".local/bin/loomux-service")} {
		if candidate != "" && isFile(candidate) {
			return candidate
		}
	}
	return ""
}

// Guard is the handler over one provider (the one whose hook passed the event).
type Guard struct{ Provider provider.Provider }

// answer is the provider call's answer about target; "" when the multiplexer answered with an error code; a call
// that did not run (no code) panics on.
func (g *Guard) answer(call func(string) (string, error), target string) string {
	state, err := call(target)
	if err != nil {
		if _, coded := provider.CodeOf(err); !coded {
			panic(err)
		}
		return ""
	}
	return state
}

func (g *Guard) status(pane string) string { return g.answer(g.Provider.AgentState, pane) }

func (g *Guard) laneStatus(lane string, record *jsonvalue.Object) string {
	if state := g.answer(g.Provider.NamedAgentState, lane); state != "" {
		return state
	}
	if record.Truthy("pane_id") {
		return g.status(jsonvalue.Str(record.Value("pane_id")))
	}
	return ""
}

func (g *Guard) label(pane string) string {
	_, label := g.Provider.Describe(pane)
	return label
}

func (g *Guard) notify(title, body string) { g.Provider.Notify(title, body, "request", false, true) }

// commands is (where it runs, the read command) as the coordinator types them.
func (g *Guard) commands(lane string, record *jsonvalue.Object, mirror bool) (string, string) {
	label, where := "", ""
	if mirror {
		label, _ = record.Value("machine_label").(string)
		if !record.Truthy("machine_label") {
			label = ""
		}
		where = fmt.Sprintf(" on %s (coordinator: %s)", orDefault(label, "this machine"),
			jsonvalue.Str(record.Value("coordinator_machine")))
	}
	return where, g.Provider.AgentReadHint(lane, label)
}

// unreadResult tells the user once about a settled lane whose result nobody waits for (recorded as announced).
func (g *Guard) unreadResult(lane string, record *jsonvalue.Object, mirror bool) {
	held := assignedOf(g.Provider, lane, record)
	line, digest, file, ok := judgeFresh(held, toldDelivered, toldAnnounced)
	if !ok {
		return
	}
	announced, _ := Announce(held.directory, held.where, jsonvalue.Str(held.record.Value("send_id")), digest,
		held.record.Value("sent"))
	if announced == nil {
		return
	}
	where, read := g.commands(lane, record, mirror)
	g.notify(fmt.Sprintf("Lane %s has a result nobody is waiting for", lane),
		fmt.Sprintf("%s%s ends with %s and no %s wait is armed. Read it, then %s status on the coordinator's machine; "+
			"send a follow-up or %s close %s. Pane: %s.", file, where, jsonvalue.Quote(cut(line, 160)), Tool, Tool, Tool,
			lane, read))
}

// laneChanged tells what needs its coordinator when a lane turned blocked, idle or done with no wait armed, after
// the settle re-check.
func (g *Guard) laneChanged(pane, status string) {
	found := laneFor(pane, "")
	if found == nil {
		found = laneFor(pane, g.label(pane))
	}
	if found == nil || OwnerFacing(found.record) { // owner-facing: the owner is in its pane
		return
	}
	// An advisor lane's untold checkpoints (#532) are judged apart: only a wait or watch of its coordinator follows them.
	if WaitArmed(found.lane) && (status == "blocked" || adviceUntold(found).Total == 0) {
		return
	}
	laneSettle()
	armed := WaitArmed(found.lane)
	var untold Untold // judged again after the settle: a checkpoint recorded during it counts, a wait armed silences
	if status != "blocked" {
		untold = adviceUntold(found)
	}
	if armed && untold.Total == 0 {
		return
	}
	now := g.laneStatus(found.lane, found.record)
	if now != "" && ((status == "blocked" && now != "blocked") || (status != "blocked" && !contains(GuardSettled, now))) {
		return
	}
	if status != "blocked" {
		if !armed {
			g.unreadResult(found.lane, found.record, found.mirror)
		}
		g.untoldAdvice(found, untold)
		return
	}
	where, read := g.commands(found.lane, found.record, found.mirror)
	g.notify(fmt.Sprintf("Lane %s is blocked%s", found.lane, where),
		fmt.Sprintf("No %s wait is armed on %s. Read the dialog in full: %s; answer through the coordinator, then "+
			"re-arm: %s wait %s.", Tool, found.lane, read, Tool, found.lane))
}

// AdviceNoticePrefix names, in an advisor lane's .meta directory, the claim of laneguard's notice of its untold
// checkpoints to one coordinator: advice-notice-<coordinator>-<log>, the log's checkpoint count when it was told.
const AdviceNoticePrefix = "advice-notice-"

// adviceUntold is what advisor lane found's coordinator here was not told yet (UntoldAdvice, the count `lane status`
// marks [ADVICE NOT TOLD]) while no wait or watch of that coordinator follows it (CallerWait); none for another lane,
// one whose coordinator is on another machine (that machine keeps its told cursor) or that names none.
func adviceUntold(found *guardRow) Untold {
	coordinator := textOf(found.record.Value("coordinator"))
	if !AdviseRecord(found.record) || found.mirror || coordinator == "" || CallerWait(found.lane, coordinator) != nil {
		return Untold{}
	}
	return UntoldAdvice(found.lane, coordinator)
}

// claimAdvice records that coordinator was told advisor lane's untold checkpoints up to log; false when that set, or
// a later one, was already told (no repeat until a checkpoint is added). It runs under the records lock, as Announce
// does: concurrent hooks that counted different logs claim one after the other, and an older count claimed after a
// later one is refused.
func claimAdvice(lane, coordinator string, log int) (bool, error) {
	meta, err := LaneMeta(lane)
	if err != nil || !callerName.MatchString(coordinator) || log <= 0 {
		return false, err
	}
	prefix := filepath.Join(meta, AdviceNoticePrefix+coordinator+"-")
	// toldOf is a claim's log count, a whole number above 0; ok false for a file of another coordinator's or no claim
	toldOf := func(claim string) (int, bool) {
		told, err := strconv.Atoi(strings.TrimPrefix(claim, prefix))
		if err != nil || told <= 0 {
			return 0, false
		}
		return told, true
	}
	claimed := false
	timeout := lockTimeout()
	err = RecordsLocked(&timeout, true, func() error {
		claims, _ := filepath.Glob(globEscape(prefix) + "*")
		for _, claim := range claims {
			if told, ok := toldOf(claim); ok && told >= log {
				return nil
			}
		}
		handle, err := os.OpenFile(prefix+strconv.Itoa(log), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			if os.IsExist(err) {
				return nil
			}
			return err
		}
		claimed = true
		_, err = handle.WriteString(jsonvalue.Dump(jsonvalue.NewObject("time", now(), "log", log)))
		if closeErr := handle.Close(); err == nil {
			err = closeErr
		}
		for _, claim := range claims {
			if told, ok := toldOf(claim); ok && told < log {
				os.Remove(claim)
			}
		}
		return err
	})
	return claimed, err
}

// laneSettle is the settle re-check's delay before a lane notice (a seam: a test records what happens during it).
var laneSettle = func() { time.Sleep(seconds(SettleS(nil))) }

// untoldAdvice tells the user once per untold set about an advisor lane whose checkpoints its coordinator was not told
// and no wait or watch of that coordinator follows (#532), untold as adviceUntold judged it after the settle: a new
// checkpoint makes a new set.
func (g *Guard) untoldAdvice(found *guardRow, untold Untold) {
	if untold.Total == 0 {
		return
	}
	coordinator := textOf(found.record.Value("coordinator"))
	claimed, err := claimAdvice(found.lane, coordinator, untold.Log)
	if err != nil {
		panic(err)
	}
	if !claimed {
		return
	}
	g.notify(fmt.Sprintf("Advisor lane %s has %d checkpoint(s) its coordinator was not told", found.lane, untold.Total),
		fmt.Sprintf("Coordinator pane %s was not told %s of advisor lane %s, and no %s wait or watch of that pane "+
			"follows it. In that pane: %s watch --mine or %s wait %s (Claude Code: as one background command) hands "+
			"them over; %s checkpoints %s only shows them.", coordinator, strings.Join(untold.Counted(), ", "),
			found.lane, Tool, Tool, Tool, found.lane, Tool, found.lane))
}

// unwaited is one lane a coordinator pane started that needs a wait and has none armed, with why.
type unwaited struct{ lane, why string }

func (g *Guard) unwaitedLanes(pane string) []unwaited {
	var found []unwaited
	rows := append(LaneRecords(".lane"), LaneRecords(".forward")...)
	for _, row := range rows {
		record := row.Record
		if !jsonvalue.Eq(record.Value("coordinator"), pane) || record.Truthy("coordinator_machine") ||
			!LaneName.MatchString(row.Lane) || OwnerFacing(record) || WaitArmed(row.Lane) {
			continue
		}
		if record.Truthy("machine") {
			if deliveredHere(row.Lane, pane) {
				continue
			}
			found = append(found, unwaited{row.Lane, fmt.Sprintf("on %s, state not known here",
				jsonvalue.Str(record.Value("machine")))})
			continue
		}
		now := g.laneStatus(row.Lane, record)
		if now == "working" || now == "blocked" {
			found = append(found, unwaited{row.Lane, now})
		} else if contains(GuardSettled, now) {
			if _, _, _, ok := judgeFresh(assignedOf(g.Provider, row.Lane, record), toldDelivered); ok {
				found = append(found, unwaited{row.Lane, now + ", result unread"})
			}
		}
	}
	return found
}

func (g *Guard) idleCheck(pane string) bool {
	spell := SpellFile(pane)
	if exists(spell) {
		if len(g.unwaitedLanes(pane)) == 0 {
			os.Remove(spell)
		}
		return false
	}
	return len(g.unwaitedLanes(pane)) > 0
}

func (g *Guard) idleNotify(pane string) {
	if state := g.status(pane); state != "" && !contains(GuardSettled, state) {
		return // it works again: its turn may still arm the wait
	}
	lanes := g.unwaitedLanes(pane)
	if len(lanes) == 0 {
		return
	}
	var names, shown []string
	for _, item := range lanes {
		names = append(names, item.lane)
		shown = append(shown, fmt.Sprintf("%s (%s)", item.lane, item.why))
	}
	claimed, err := claimSpell(pane, names)
	if err != nil {
		panic(err)
	}
	if !claimed {
		return
	}
	g.notify(fmt.Sprintf("Coordinator pane %s stopped with %d lane(s) nobody waits on", pane, len(lanes)),
		fmt.Sprintf("Lanes: %s. No %s wait or watch is armed on them, so nothing wakes the coordinator when they end "+
			"or ask. In that pane re-arm: %s watch %s (Claude Code: as one background command); %s status shows them.",
			strings.Join(shown, ", "), Tool, Tool, strings.Join(names, " "), Tool))
}

func (g *Guard) coordinatorIdle(pane string) {
	if g.idleCheck(pane) {
		time.Sleep(seconds(SettleS(nil)))
		g.idleNotify(pane)
	}
}

func (g *Guard) coordinatorGone(pane string) {
	var lanes []string
	for _, row := range append(LaneRecords(".lane"), LaneRecords(".forward")...) {
		if jsonvalue.Eq(row.Record.Value("coordinator"), pane) && !row.Record.Truthy("coordinator_machine") {
			if row.Record.Truthy("machine") {
				lanes = append(lanes, fmt.Sprintf("%s (on %s)", row.Lane, jsonvalue.Str(row.Record.Value("machine"))))
			} else {
				lanes = append(lanes, row.Lane)
			}
		}
	}
	if len(lanes) == 0 {
		return
	}
	seen := GoneFile(pane)
	if exists(seen) {
		return
	}
	if err := shared.ReplaceFile(seen, []byte(strings.Join(lanes, " ")), true, 0o644); err != nil {
		panic(err)
	}
	g.notify(fmt.Sprintf("Coordinator pane %s is gone with %d open lane(s)", pane, len(lanes)),
		fmt.Sprintf("Lanes it started: %s. They keep working and their results stay in their result files. From a new "+
			"coordinator: %s status (it lists these as orphaned), then re-arm (%s wait <lane>) or close each.",
			strings.Join(lanes, ", "), Tool, Tool))
}

// serviceGone hands a pane one of this provider's service records names to `loomux-service closed`.
func (g *Guard) serviceGone(pane string) {
	seam, ok := shared.Seams["loomux-service"][g.Provider.Name()]
	if !ok || len(seam.Records) == 0 {
		return
	}
	key := g.Provider.IDKeys()[0]
	paths := shared.StateGlob(shared.StateDirs(shared.StateHome(nil), seam.Records...), "*.json")
	sort.Strings(paths)
	var data *jsonvalue.Object
	var found string
	for _, path := range paths {
		record := shared.ReadJSON(path)
		if record != nil && jsonvalue.Eq(record.Value(key), pane) && !(record.Truthy("stopped_at") || record.Truthy("gone_at")) {
			data, found = record, path
			break
		}
	}
	if data == nil {
		return
	}
	tool := serviceTool()
	if tool == "" {
		return
	}
	env := append(os.Environ(), shared.SelectEnv+"="+g.Provider.Name())
	func() {
		defer func() { recover() }()
		values, err := g.Provider.ChildEnv()
		if err != nil {
			return
		}
		var first []string
		for _, item := range values {
			if item.Value != "" {
				first = append(first, filepath.Dir(item.Value))
			}
		}
		if path := os.Getenv("PATH"); path != "" {
			first = append(first, path)
		}
		env = append(env, "PATH="+strings.Join(first, string(os.PathListSeparator)))
	}()
	args := []string{"closed", pane}
	if data.Truthy("token") {
		args = append(args, "--name", strings.TrimSuffix(filepath.Base(found), ".json"), "--token",
			jsonvalue.Str(data.Value("token")))
	}
	ctx, cancel := context.WithTimeout(context.Background(), ServiceTimeoutS*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, tool, args...)
	command.Env = env
	command.Run()
}

// Handle is one pane-state event: kind (`pane_agent_status_changed`, `pane_exited`, `pane_closed`; dots or
// underscores), the pane and, for a state change, the agent's new state.
func (g *Guard) Handle(kind, pane, status string) {
	kind = strings.ReplaceAll(kind, ".", "_")
	if pane != "" && contains(GuardGone, kind) {
		g.serviceGone(pane)
		g.coordinatorGone(pane)
		os.Remove(SpellFile(pane))
		return
	}
	if pane == "" || status == "" {
		return
	}
	if !contains(GuardSettled, status) {
		os.Remove(SpellFile(pane))
	}
	if status == "blocked" || contains(GuardSettled, status) {
		func() {
			defer func() { recover() }()
			g.laneChanged(pane, status)
		}()
	}
	if contains(GuardSettled, status) {
		g.coordinatorIdle(pane)
	}
}

// Hook is a pane-state hook's run (the provider's plugin parsed its event): Handle, 0 always, silent on any failure.
func Hook(p provider.Provider, kind any, pane, status any) int {
	defer func() { recover() }()
	kindText, _ := kind.(string)
	paneText, _ := pane.(string)
	statusText, _ := status.(string)
	(&Guard{p}).Handle(kindText, paneText, statusText)
	return 0
}
