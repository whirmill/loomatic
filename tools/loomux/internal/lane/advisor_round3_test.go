package lane

// #470 PR 1, the third review (rev475 round 3): a remote advisor lane's told cursor, kept here with its pointer, goes
// with the pointer; a new advisor lane of the same name there then starts from nothing, so its first decision is told.

import (
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestADroppedPointerTakesItsAdvisorsToldCursorWithIt(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		who := e.fake.Own
		farLane(t, e, "adv-r") // an advisor lane on box2, its pointer here
		e.startRecord("adv-r")
		// three of its checkpoints told here (taken: kept with the pointer)
		row := jsonvalue.NewObject("target", "adv-r", "who", who, "send_id", nil, "sent", nil, "kind", "checkpoint",
			"fields", jsonvalue.NewObject(), "told", 3)
		(&Pending{Answer: &Answer{Trailer: jsonvalue.NewObject("deliveries", []any{row})}, Lanes: []string{"adv-r"},
			Who: who}).Take()
		if told := AdviseTold("adv-r", who); told != 3 {
			t.Fatalf("not kept: %d", told)
		}
		if !DropPointer("adv-r", nil) { // closed there
			t.Fatal("no pointer dropped")
		}
		// a new advisor lane of that name on box2: the envelope ships no count, so its machine tells its first decision
		farLane(t, e, "adv-r")
		e.startRecord("adv-r")
		shipped := cursorOf("adv-r", who)
		if told := AdviseTold("adv-r", who); told != 0 || shipped.Has("told") {
			t.Fatalf("the closed lane's count stayed: %d, shipped %v", told, shipped)
		}
		saved := Forwarded
		t.Cleanup(func() { Forwarded = saved })
		Forwarded = &Envelope{Cursors: jsonvalue.NewObject("adv-r", shipped)}
		if spec := AdviseSpec("adv-r", who); !jsonvalue.Eq(spec.Value("log"), 0) {
			t.Errorf("its machine would skip its first decisions: %v", spec)
		}
	})
}
