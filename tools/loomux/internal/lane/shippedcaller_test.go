package lane

// #495, the review of #502: ShippedCaller is the caller a forwarded status judges as, only when every cursor its
// envelope ships names that one valid caller; any other envelope judges as the default caller ("").

import (
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestShippedCallerIsTheOneValidCallerEveryShippedCursorNames(t *testing.T) {
	cursor := func(who any) *jsonvalue.Object { return jsonvalue.NewObject("who", who) }
	const rex = "block:01a2a8a7-938b-7a77-9c4c-8eb3224f51f9"
	for _, test := range []struct {
		name     string
		envelope *Envelope // nil: no command forwarded here
		want     string
	}{
		{"no forwarded command", nil, ""},
		{"a local forward", &Envelope{Local: true, Cursors: jsonvalue.NewObject("fix-x", cursor("w9:p1"))}, ""},
		{"nil cursors", &Envelope{}, ""},
		{"no cursors", &Envelope{Cursors: jsonvalue.NewObject()}, ""},
		{"a cursor that is no object", &Envelope{Cursors: jsonvalue.NewObject("fix-x", "w9:p1")}, ""},
		{"a cursor without who", &Envelope{Cursors: jsonvalue.NewObject("fix-x", jsonvalue.NewObject())}, ""},
		{"a who that is no string", &Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor(7))}, ""},
		{"a null who", &Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor(nil))}, ""},
		{"an empty who", &Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor(""))}, ""},
		{"an invalid who", &Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor("../bad"))}, ""},
		{"two callers", &Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor("w9:p1"), "fix-y", cursor(rex))}, ""},
		{"a valid who after an invalid one",
			&Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor("../bad"), "fix-y", cursor("w9:p1"))}, ""},
		{"one Herdr pane", &Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor("w9:p1"))}, "w9:p1"},
		{"two lanes of one Herdr pane",
			&Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor("w9:p1"), "fix-y", cursor("w9:p1"))}, "w9:p1"},
		{"two lanes of one Rex block", &Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor(rex), "fix-y", cursor(rex))},
			rex},
		{"an older caller's default", &Envelope{Cursors: jsonvalue.NewObject("fix-x", cursor(DefaultCaller))},
			DefaultCaller},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := Forwarded
			t.Cleanup(func() { Forwarded = before })
			Forwarded = test.envelope
			if got := ShippedCaller(); got != test.want {
				t.Errorf("ShippedCaller() = %q, want %q", got, test.want)
			}
		})
	}
}
