package lane

// #532: an advisor lane (class advise) that settles with checkpoints its coordinator was not told, and no wait or
// watch of that coordinator on it, is told once per untold set: no repeat for the same ones, a new notice once a
// checkpoint is added, none once a wait or watch delivered them or while one of that coordinator follows the lane.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// advisorScene is a guard scene with advisor lane adv-a in pane w1:p5 (idle), started by coordinator pane w1:p1:
// its checkpoint log's path.
func advisorScene(t *testing.T, extra map[string]any) (*guardScene, string) {
	s := newGuardScene(t)
	record := map[string]any{"pane_id": "w1:p5", "role": "advisor", "role_class": ClassAdvise}
	for key, value := range extra {
		record[key] = value
	}
	s.coordinate(map[string]string{"adv-a": "idle"}, map[string]map[string]any{"adv-a": record})
	return s, filepath.Join(s.lanes, "adv-a", ".meta", "checkpoints")
}

// tellCoordinator is a wait or watch of w1:p1 delivering adv-a's first log checkpoints (its told cursor).
func (s *guardScene) tellCoordinator(log int) {
	writeJSONFile(s.t, filepath.Join(s.lanes, "adv-a", ".meta", ToldPrefix+"w1:p1"), map[string]any{"caller": "w1:p1",
		"log": log})
}

func TestAnAdvisorsUntoldCheckpointsAreToldOncePerUntoldSet(t *testing.T) {
	s, log := advisorScene(t, nil)
	if told := s.fire("w1:p5", "idle", ""); len(told) != 0 {
		t.Fatal("no checkpoint yet:", told)
	}
	kindCheckpoint(t, log, "w1:p5", Decision, `the owner: "ship it"`)
	told := s.fire("w1:p5", "idle", "")
	if len(told) != 1 || told[0].title != "Advisor lane adv-a has 1 checkpoint(s) its coordinator was not told" ||
		!strings.HasPrefix(told[0].body, "Coordinator pane w1:p1 was not told 1 decision(s) of advisor lane adv-a, and "+
			"no lane wait or watch of that pane follows it.") ||
		!strings.Contains(told[0].body, "lane watch --mine or lane wait adv-a") {
		t.Fatal(told)
	}
	for _, status := range []string{"idle", "done"} {
		if again := s.fire("w1:p5", status, ""); len(again) != 0 {
			t.Fatal("the same untold set again:", status, again)
		}
	}
	kindCheckpoint(t, log, "w1:p5", "alert", "the build broke")
	if told := s.fire("w1:p5", "done", ""); len(told) != 1 ||
		told[0].title != "Advisor lane adv-a has 2 checkpoint(s) its coordinator was not told" ||
		!strings.Contains(told[0].body, "was not told 1 decision(s), 1 alert(s) of advisor lane adv-a") {
		t.Fatal("a checkpoint added:", told)
	}
	s.tellCoordinator(2)
	if told := s.fire("w1:p5", "idle", ""); len(told) != 0 {
		t.Fatal("delivered:", told)
	}
	kindCheckpoint(t, log, "w1:p5", Message, `the owner asked: "tell it to pause"`)
	if told := s.fire("w1:p5", "idle", ""); len(told) != 1 ||
		!strings.HasPrefix(told[0].title, "Advisor lane adv-a has 1 checkpoint(s)") ||
		!strings.Contains(told[0].body, "was not told 1 message(s) of") {
		t.Fatal("added after a delivery:", told)
	}
	claims, _ := filepath.Glob(filepath.Join(s.lanes, "adv-a", ".meta", AdviceNoticePrefix+"*"))
	if len(claims) != 1 || filepath.Base(claims[0]) != AdviceNoticePrefix+"w1:p1-3" {
		t.Error("claims kept:", claims)
	}
}

func TestAnAdvisorStillWorkingOrBlockedIsNotToldItsUntoldCheckpoints(t *testing.T) {
	s, log := advisorScene(t, nil)
	kindCheckpoint(t, log, "w1:p5", Decision, `the owner: "ship it"`)
	s.setAgent("w1:p5", "working")
	if told := s.fire("w1:p5", "idle", ""); len(told) != 0 {
		t.Fatal("working again after the settle:", told)
	}
	s.setAgent("w1:p5", "blocked")
	if told := s.fire("w1:p5", "blocked", ""); len(told) != 1 || !strings.HasPrefix(told[0].title, "Lane adv-a is blocked") {
		t.Fatal("blocked: only the blocked notice:", told)
	}
	s.setAgent("w1:p5", "idle")
	if told := s.fire("w1:p5", "idle", ""); len(told) != 1 || !strings.HasPrefix(told[0].title, "Advisor lane adv-a") {
		t.Fatal("settled:", told)
	}
}

func TestOnlyALocalAdvisorLaneWithACoordinatorIsToldItsUntoldCheckpoints(t *testing.T) {
	for name, extra := range map[string]map[string]any{
		"another class":                    {"role": "engineer", "role_class": ClassWrite},
		"a coordinator on another machine": {"coordinator_machine": "box2"},
		"an owner-facing lane":             {"reports_to": ReportsToUser},
	} {
		t.Run(name, func(t *testing.T) {
			s, log := advisorScene(t, extra)
			kindCheckpoint(t, log, "w1:p5", "alert", "the build broke")
			if told := s.fire("w1:p5", "idle", ""); len(told) != 0 {
				t.Fatal(told)
			}
		})
	}
	t.Run("no coordinator", func(t *testing.T) {
		s, log := advisorScene(t, nil)
		s.record("adv-a", ".lane", map[string]any{"pane_id": "w1:p5", "role": "advisor", "role_class": ClassAdvise})
		kindCheckpoint(t, log, "w1:p5", "alert", "the build broke")
		if told := s.fire("w1:p5", "idle", ""); len(told) != 0 {
			t.Fatal(told)
		}
	})
}

func TestOnlyAWaitOrWatchOfItsCoordinatorSilencesAnAdvisorsUntoldCheckpoints(t *testing.T) {
	osTest(t, "a wait's marker names a real child process (sleeper)")
	for _, marker := range []string{WaitPrefix + "w1:p1.pid", WatchPrefix + "w1:p1.pid", "pid", "watch"} {
		t.Run(marker, func(t *testing.T) {
			s, log := advisorScene(t, nil)
			kindCheckpoint(t, log, "w1:p5", Decision, `the owner: "ship it"`)
			path := filepath.Join(s.lanes, "adv-a", ".meta", marker)
			writeJSONFile(t, path, map[string]any{"pid": s.sleeper("lane", "wait", "adv-a"), "lane": "adv-a"})
			if told := s.fire("w1:p5", "idle", ""); len(told) != 0 {
				t.Fatal("followed:", told)
			}
			os.Remove(path)
			if told := s.fire("w1:p5", "idle", ""); len(told) != 1 {
				t.Fatal("no longer followed:", told)
			}
		})
	}
	t.Run("settling", func(t *testing.T) {
		s, log := advisorScene(t, nil)
		kindCheckpoint(t, log, "w1:p5", Decision, `the owner: "ship it"`)
		path := filepath.Join(s.lanes, "adv-a", ".meta", WaitPrefix+"w1:p1.pid")
		pid := s.sleeper("lane", "wait", "adv-a")
		writeJSONFile(t, path, map[string]any{"pid": pid, "lane": "adv-a"})
		writeJSONFile(t, SettlingMarker(path), map[string]any{"pid": pid})
		if told := s.fire("w1:p5", "idle", ""); len(told) != 1 {
			t.Fatal("a settling wait of its coordinator delivers an outcome it already judged:", told)
		}
	})
	t.Run("another caller's", func(t *testing.T) {
		s, log := advisorScene(t, nil)
		kindCheckpoint(t, log, "w1:p5", Decision, `the owner: "ship it"`)
		writeJSONFile(t, filepath.Join(s.lanes, "adv-a", ".meta", WaitPrefix+"w1:p2.pid"),
			map[string]any{"pid": s.sleeper("lane", "wait", "adv-a"), "lane": "adv-a"})
		told := s.fire("w1:p5", "idle", "")
		if len(told) != 1 || !strings.HasPrefix(told[0].body, fmt.Sprintf("Coordinator pane %s was not told", "w1:p1")) {
			t.Fatal(told)
		}
	})
}

// Review of #536: the untold set is judged again after the settle, so a checkpoint recorded during it is told.
func TestACheckpointRecordedDuringTheSettleIsStillTold(t *testing.T) {
	s, log := advisorScene(t, nil)
	saved := laneSettle
	t.Cleanup(func() { laneSettle = saved })
	laneSettle = func() { kindCheckpoint(t, log, "w1:p5", Decision, `the owner: "ship it"`) }
	told := s.fire("w1:p5", "idle", "")
	if len(told) != 1 || told[0].title != "Advisor lane adv-a has 1 checkpoint(s) its coordinator was not told" {
		t.Fatal("recorded during the settle:", told)
	}
	laneSettle = func() {}
	if again := s.fire("w1:p5", "idle", ""); len(again) != 0 {
		t.Fatal("the same untold set again:", again)
	}
}

// A claim of a later set refuses an older count, and only whole positive counts of this coordinator's claims count: a
// claim of coordinator "w1:p1-" (its name a prefix of the other's plus "-") is neither read nor removed.
func TestAnAdviceClaimReadsOnlyItsCoordinatorsLaterClaims(t *testing.T) {
	s, _ := advisorScene(t, nil)
	meta := filepath.Join(s.lanes, "adv-a", ".meta")
	other := filepath.Join(meta, AdviceNoticePrefix+"w1:p1--5")
	os.WriteFile(other, []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(meta, AdviceNoticePrefix+"w1:p1-2"), []byte("{}"), 0o644)
	if claimed, err := claimAdvice("adv-a", "w1:p1", 1); claimed || err != nil {
		t.Fatal("an older count after a later claim:", claimed, err)
	}
	if claimed, err := claimAdvice("adv-a", "w1:p1", 3); !claimed || err != nil {
		t.Fatal(claimed, err)
	}
	if !exists(other) || exists(filepath.Join(meta, AdviceNoticePrefix+"w1:p1-2")) {
		t.Error("claims after the claim of 3:", other, exists(other))
	}
}

// Concurrent hooks claim under the records lock (as Announce does): while another process holds it, no claim is made.
func TestAnAdviceClaimWaitsForTheRecordsLock(t *testing.T) {
	osTest(t, "another process holds the state lock (holdLockElsewhere)")
	s, _ := advisorScene(t, nil)
	setConstants(t, map[string]any{"mux_lane.config.LOCK_TIMEOUT_S": 0.2})
	holder := holdLockElsewhere(t, s.lanes)
	claim := filepath.Join(s.lanes, "adv-a", ".meta", AdviceNoticePrefix+"w1:p1-1")
	if claimed, err := claimAdvice("adv-a", "w1:p1", 1); claimed || !isKind(err, lockBusyErr) || exists(claim) {
		t.Fatal("claimed while the lock is held:", claimed, err)
	}
	holder.release()
	if claimed, err := claimAdvice("adv-a", "w1:p1", 1); !claimed || err != nil || !exists(claim) {
		t.Fatal(claimed, err)
	}
}
