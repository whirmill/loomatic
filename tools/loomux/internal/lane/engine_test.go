package lane

// tools/mux/tests/lane/test_lane_engine.py: classification (Judge), the Tracker, own jobs and origin branches.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gitIn runs git with no global or system configuration.
func gitIn(t *testing.T, args ...string) {
	t.Helper()
	command := exec.Command("git", args...)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t",
		"GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func originRepos(t *testing.T) (string, string, string) {
	base := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	upstream := filepath.Join(base, "upstream")
	gitIn(t, "init", "-q", upstream)
	gitIn(t, "-C", upstream, "commit", "-q", "--allow-empty", "-m", "i")
	repo := filepath.Join(base, "repo")
	gitIn(t, "clone", "-q", upstream, repo)
	return base, upstream, repo
}

func TestAFetchDecidesAndADeletedBranchIsNoBase(t *testing.T) {
	osTest(t, "it starts a real child process (gitIn)")
	base, upstream, repo := originRepos(t)
	check := func(repo, branch string, found bool, note string) {
		t.Helper()
		if gotFound, gotNote := OriginBranch(repo, branch); gotFound != found || gotNote != note {
			t.Errorf("OriginBranch(%s) = %v %q, want %v %q", branch, gotFound, gotNote, found, note)
		}
	}
	check(repo, "feat/none", false, "")
	gitIn(t, "-C", upstream, "branch", "feat/a")
	check(repo, "feat/a", true, "")
	gitIn(t, "-C", upstream, "branch", "-D", "feat/a") // merged and deleted: origin/feat/a is stale here
	check(repo, "feat/a", false, "")
	lone := filepath.Join(base, "lone")
	gitIn(t, "init", "-q", lone)
	check(lone, "feat/a", false, "")
}

func TestADeletedBranchIsNoBaseInAnyLocale(t *testing.T) {
	osTest(t, "it starts a real child process (originRepos)")
	_, _, repo := originRepos(t)
	t.Setenv("LANG", "fr_FR.UTF-8")
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	t.Setenv("LANGUAGE", "fr")
	if found, note := OriginBranch(repo, "feat/none"); found || note != "" {
		t.Errorf("got %v %q", found, note)
	}
}

func TestAnUnreachableOriginFallsBackToTheFetchedRef(t *testing.T) {
	osTest(t, "it starts a real child process (gitIn)")
	base, _, repo := originRepos(t)
	gitIn(t, "-C", repo, "update-ref", "refs/remotes/origin/feat/o", "HEAD")
	gitIn(t, "-C", repo, "remote", "set-url", "origin", filepath.Join(base, "gone"))
	found, note := OriginBranch(repo, "feat/o")
	if !found || !strings.Contains(note, "fetch of origin/feat/o failed (") ||
		!strings.HasSuffix(note, "; using the origin/feat/o already fetched") {
		t.Errorf("got %v %q", found, note)
	}
	found, note = OriginBranch(repo, "feat/q")
	if found || !strings.HasSuffix(note, "; no origin/feat/q known") {
		t.Errorf("got %v %q", found, note)
	}
}

// engineSetup is the engine with LANE_IDLE_GRACE_S=300 on the former Herdr-only launcher's backend.
func engineSetup(t *testing.T) {
	t.Helper()
	t.Setenv("LANE_IDLE_GRACE_S", "300")
	resetCtx()
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
	LauncherBackend = "herdr"
	t.Cleanup(resetCtx)
}

// observation is engine.Look(state, error, **fields).
type observation func(*Observation)

func look(state, failure string, fields ...observation) Observation {
	value := NewObservation(state)
	value.Error = failure
	value.GraceS = IdleGraceS
	for _, field := range fields {
		field(&value)
	}
	return value
}

func float(value float64) *float64 { return &value }

func TestEveryOutcomeAndItsPrecedence(t *testing.T) {
	engineSetup(t)
	job := &Job{42, "zsh", "npm", 1500}
	harnessError := []string{"● done here", "■ stream error: unexpected status 401 Unauthorized", "› Ask Codex"}
	hasFile := func(o *Observation) { o.HasFile = true }
	result := func(o *Observation) { o.Result = "RESULT: done" }
	screen := func(lines []string) observation {
		return func(o *Observation) { o.Screen = func() []string { return lines } }
	}
	withJob := func(o *Observation) { o.Job = func() *Job { return job } }
	quiet := func(s float64) observation { return func(o *Observation) { o.QuietS = float(s) } }
	listening := func(o *Observation) { o.Listening = true }
	pending := func(o *Observation) { o.Pending = true }
	reported := func(kind string) observation {
		return func(o *Observation) { o.Reported = map[string]bool{kind: true} }
	}
	cases := []struct {
		look Observation
		kind Outcome
		ends bool
	}{
		{look("idle", "", hasFile, result, func(o *Observation) { o.Checkpoints = []any{"x"} }), OutcomeResult, true},
		{look("idle", "", hasFile, result, func(o *Observation) { o.Delivered = true }), OutcomeResult, false},
		{look("blocked", "", func(o *Observation) { o.Checkpoints = []any{"pick A"} }), OutcomeCheckpoint, true},
		{look("blocked", ""), OutcomeBlocked, true},
		{look("", "agent_not_found"), OutcomeGone, true},
		{look("", "herdr_unresponsive"), OutcomeError, false},
		{look("working", "", hasFile), OutcomeWorking, false},
		{look("unknown", "", hasFile), OutcomeWorking, false},
		{look("idle", "", hasFile, func(o *Observation) { o.Owed = false }, quiet(9e9)), OutcomeIdle, false},
		{look("idle", "", hasFile, screen(harnessError)), OutcomeFailed, true},
		{look("done", "", screen(harnessError), withJob), OutcomeFailed, true},
		{look("idle", "", hasFile, quiet(9e9), withJob), OutcomeIdleOnJob, false},
		{look("idle", "", withJob), OutcomeIdleOnJob, false},
		{look("done", ""), OutcomeSettled, true},
		{look("idle", "", hasFile, quiet(299)), OutcomeIdle, false},
		{look("idle", "", hasFile, quiet(300)), OutcomeQuiet, true},
		{look("idle", "", hasFile, quiet(300), reported("quiet")), OutcomeQuiet, false},
		{look("idle", "", reported("settled")), OutcomeSettled, false},
		{look("idle", "", screen(harnessError), reported("failed")), OutcomeFailed, false},
		// an advisor lane a wait or watch follows, owing no consultation's result (#533): a result, a checkpoint, a
		// dialog or its end still end it; failed, idle on a job, settled and quiet are no outcome
		{look("idle", "", listening, hasFile, result), OutcomeResult, true},
		{look("idle", "", listening, hasFile, func(o *Observation) { o.Checkpoints = []any{"a decision"} }), OutcomeCheckpoint, true},
		{look("blocked", "", listening, hasFile), OutcomeBlocked, true},
		{look("", "agent_not_found", listening, hasFile), OutcomeGone, true},
		{look("idle", "", listening, hasFile, screen(harnessError)), OutcomeIdle, false},
		{look("idle", "", listening, hasFile, quiet(9e9), withJob), OutcomeIdle, false},
		{look("done", "", listening), OutcomeIdle, false},
		{look("idle", "", listening, hasFile, quiet(9e9)), OutcomeIdle, false},
		// a consultation pending: judged as any lane
		{look("idle", "", listening, pending, hasFile, quiet(300)), OutcomeQuiet, true},
		{look("idle", "", listening, pending, hasFile, screen(harnessError)), OutcomeFailed, true},
	}
	seen := map[Outcome]bool{}
	for index, test := range cases {
		verdict := Judge(test.look)
		if verdict.Kind != test.kind || verdict.Ends != test.ends {
			t.Errorf("case %d: (%s, %v), want (%s, %v)", index, verdict.Kind, verdict.Ends, test.kind, test.ends)
		}
		seen[test.kind] = true
	}
	for _, outcome := range Outcomes {
		if !seen[outcome] {
			t.Errorf("outcome %s has no case", outcome)
		}
	}
	if len(seen) != len(Outcomes) {
		t.Errorf("cases cover %d outcomes, the engine has %d", len(seen), len(Outcomes))
	}
	notice := func(o *Observation) {
		o.HasFile, o.Job, o.Notice, o.NoticeS = true, func() *Job { return job }, true, 1200
	}
	idle := func(s float64) observation { return func(o *Observation) { o.IdleS = float(s) } }
	for _, test := range []struct {
		look Observation
		ends bool
	}{
		{look("idle", "", notice, idle(1199)), false},
		{look("idle", "", notice, idle(1200)), true},
		{look("idle", "", notice, idle(1200), reported("idle-on-job")), false},
		{look("idle", "", notice, idle(9e9), func(o *Observation) { o.Notice = false }), false},
	} {
		if verdict := Judge(test.look); verdict.Kind != OutcomeIdleOnJob || verdict.Ends != test.ends {
			t.Errorf("job notice: (%s, %v), want ends %v", verdict.Kind, verdict.Ends, test.ends)
		}
	}
	words := []string{"⎿  Error: connect ECONNREFUSED 127.0.0.1:5432", "● 403 Forbidden for anonymous users"}
	if verdict := Judge(look("idle", "", screen(words))); verdict.Kind != OutcomeSettled || !verdict.Ends {
		t.Errorf("the lane's own words: %+v", verdict)
	}
	verdict := Judge(look("idle", "", hasFile, quiet(301), screen([]string{"● Waiting", ">"})))
	if verdict.Detail != ">" {
		t.Errorf("quiet detail %q", verdict.Detail)
	}
}

func TestATrackerReportsOnceUntilTheLaneWorksAgain(t *testing.T) {
	engineSetup(t)
	screen, job := trackerScreen, trackerJob
	t.Cleanup(func() { trackerScreen, trackerJob = screen, job })
	trackerScreen = func(string) []string { return []string{"● Waiting for the build", ">"} }
	trackerJob = func(string, string, float64) *Job { return nil }
	origin := time.Unix(1_000_000, 0)
	at := func(s float64) *time.Time { moment := origin.Add(seconds(s)); return &moment }
	marker := mustObject(`{"time": 1.0, "reported": ["quiet"]}`)
	tracker, err := NewTracker("lane-t", "/nonexistent/result.md", marker, TrackerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tracker.See("idle", "", "w1:p1", at(100), "", nil)
	if verdict := tracker.Judge(at(500)); verdict.Kind != OutcomeQuiet || verdict.Ends {
		t.Errorf("reported for this send already: %+v", verdict)
	}
	tracker.See("working", "", "", at(501), "", nil)
	if len(tracker.Reported) != 0 {
		t.Errorf("a new stretch of work is news again: %v", tracker.Reported)
	}
	tracker.See("idle", "", "", at(502), "", nil)
	if verdict, due := tracker.Judge(at(600)), tracker.Due(); verdict.Kind != OutcomeIdle || due == nil || !due.Equal(*at(802)) {
		t.Errorf("idle, due at 802: %+v %v", verdict, due)
	}
	verdict := tracker.Judge(at(802))
	if verdict.Kind != OutcomeQuiet || !verdict.Ends || verdict.Detail != ">" || !tracker.Reported["quiet"] ||
		len(tracker.Reported) != 1 {
		t.Errorf("quiet at 802: %+v %v", verdict, tracker.Reported)
	}
	trackerJob = func(string, string, float64) *Job { return &Job{7, "zsh", "gh", 60} }
	seeded, err := NewTracker("lane-t", "/nonexistent/result.md", mustObject(`{"time": 1.0}`),
		TrackerOptions{QuietS: float(290)})
	if err != nil {
		t.Fatal(err)
	}
	seeded.See("idle", "", "", at(1000), "", nil)
	if quiet := seeded.QuietS(*at(1000)); quiet == nil || *quiet != 290 {
		t.Errorf("a coordinator's seed carries the clock on: %v", quiet)
	}
	if verdict := seeded.Judge(at(1011)); verdict.Kind != OutcomeIdleOnJob {
		t.Errorf("an own job: %+v", verdict)
	}
	if quiet := seeded.QuietS(time.Now().Add(time.Second)); quiet == nil || *quiet >= 5 {
		t.Errorf("an own job restarts the grace: %v", quiet)
	}
}

func TestALongLivedStrayShellIsTheLanesJobAndHarnessHelpersAreNot(t *testing.T) {
	engineSetup(t)
	listing := strings.Join([]string{
		"  100     1  1-02:00:00 -zsh", "  200   100  1-01:59:58 /opt/bin/claude", "  300   200  1-01:59:50 /bin/zsh",
		"  301   300  1-01:59:50 node", "  150   100    05:00:00 zsh", "  400   200    03:00:00 /bin/zsh",
		"  401   400    03:00:00 npm", "  402   401    03:00:00 node", "  500   200       00:10 sh",
		"  999     1  2-00:00:00 zsh"}, "\n")
	job := JobIn(listing, 100)
	if job == nil || *job != (Job{400, "zsh", "node", 10_800}) || job.String() != "pid 400 (zsh, node)" {
		t.Errorf("job %+v", job)
	}
	if got := JobIn(strings.Replace(listing, "  400   200", "  400   999", 1), 100); got != nil {
		t.Errorf("not below it: %+v", got)
	}
	var helpers []string
	for _, line := range strings.Split(listing, "\n") {
		if !strings.HasPrefix(strings.Fields(line)[0], "40") {
			helpers = append(helpers, line)
		}
	}
	if got := JobIn(strings.Join(helpers, "\n"), 100); got != nil {
		t.Errorf("helpers, typed commands and young shells only: %+v", got)
	}
}

func TestAgesAndOddRows(t *testing.T) {
	engineSetup(t)
	for etime, want := range map[string]float64{"1-02:03:04": 93_784, "05:06": 306} {
		if got, ok := ElapsedS(etime); !ok || got != want {
			t.Errorf("ElapsedS(%s) = %v", etime, got)
		}
	}
	if _, ok := ElapsedS("soon"); ok {
		t.Error("soon is no age")
	}
	listing := "garbage\n  100 1 10:00 zsh\n  200 100 09:00 claude\n  300 200 bad bash\n  310 200 01:00 bash"
	if job := JobIn(listing, 100); job == nil || *job != (Job{310, "bash", "", 60}) {
		t.Errorf("job %+v", job)
	}
	if OwnJob("", 1, nil) != nil || OwnJob("w1:p1", 0, nil) != nil {
		t.Error("no pane, or no send: no task to wait on")
	}
}
