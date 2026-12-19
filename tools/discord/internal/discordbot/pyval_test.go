package discordbot

import (
	"math"
	"testing"

	"github.com/whirmill/loomatic/tools/discord/internal/pyjson"
)

// int() of a non-finite float raises as Python's does (OverflowError for infinity, ValueError for NaN), an
// *Unexpected Main reports, never a raw Go panic.
func TestIntOfANonFiniteFloatRaisesLikePython(t *testing.T) {
	cases := []struct {
		value any
		want  Unexpected
	}{
		{pyjson.Number("1e400"), Unexpected{"OverflowError", "cannot convert float infinity to integer"}},
		{pyjson.Number("-1e400"), Unexpected{"OverflowError", "cannot convert float infinity to integer"}},
		{math.Inf(1), Unexpected{"OverflowError", "cannot convert float infinity to integer"}},
		{math.NaN(), Unexpected{"ValueError", "cannot convert float NaN to integer"}},
	}
	for _, c := range cases {
		func() {
			defer func() {
				raised, _ := recover().(*Unexpected)
				equal(t, raised, &c.want, c.value)
			}()
			pyIntBig(c.value)
		}()
	}
	equal(t, pyIntBig(pyjson.Number("-2.9")).String(), "-2")
}

// A role whose permissions are 1e400 in the API's JSON: exit 1 with Python's OverflowError line, no Go stack trace.
func TestANonFiniteNumberFromTheAPIIsAnUnexpectedError(t *testing.T) {
	s := newSuite(t)
	s.fake.route("GET", "/guilds/"+alpha+"/roles", response{status: 200,
		body: []byte(`[{"id": "` + alpha + `", "name": "@everyone", "position": 0, "permissions": 1e400}]`)})
	status, stdout, stderr := s.run("roles", "--guild", "Alpha")
	code(t, status, 1, stdout, stderr)
	contains(t, stderr, "OverflowError: cannot convert float infinity to integer")
	lacks(t, stderr, "goroutine")
}
