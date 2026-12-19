package lane

// The engine's closed sets (kinds.go): every switch on one covers every member, and a value outside it panics
// (unreachable). tools/mux/tests/check_lane_types.py proved it for the Python statically (basedpyright's exhaustive
// match over the StrEnums, with a probe leaving one member out); Go has no exhaustive switch, so this calls each
// switching function with every member (the members read from kinds.go's declarations, so a new one is never missed)
// and with a value outside the set.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

// declared is the values of kinds.go's constants of the named type.
func declared(t *testing.T, typeName string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "kinds.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var values []string
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			if name, ok := value.Type.(*ast.Ident); ok && name.Name == typeName {
				text, _ := strconv.Unquote(value.Values[0].(*ast.BasicLit).Value)
				values = append(values, text)
			}
		}
	}
	return values
}

func panics(call func()) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	call()
	return false
}

func TestEveryOutcomeIsListedAndAnsweredAndAnOtherOnePanics(t *testing.T) {
	members := declared(t, "Outcome")
	var listed []string
	for _, outcome := range Outcomes {
		listed = append(listed, string(outcome))
	}
	if len(members) == 0 || !slices.Equal(slices.Sorted(slices.Values(members)), slices.Sorted(slices.Values(listed))) {
		t.Fatalf("Outcomes %v, declared %v", listed, members)
	}
	for _, member := range members {
		if panics(func() { OutcomeAnswer(&Tracker{}, Verdict{Kind: Outcome(member)}) }) {
			t.Errorf("OutcomeAnswer does not cover %q", member)
		}
	}
	if !panics(func() { OutcomeAnswer(&Tracker{}, Verdict{Kind: "no-such-outcome"}) }) {
		t.Error("an outcome outside the set did not panic")
	}
}

// Every declared Submitted is in SubmittedAll, and SubmissionConfirmed covers each and the empty one (an unknown string
// reads as empty, SubmittedOf), so a new constant it misses fails here.
func TestEverySubmittedIsListedAndSubmissionConfirmedCoversItAndTheEmptyOne(t *testing.T) {
	members := declared(t, "Submitted")
	var listed []string
	for _, submitted := range SubmittedAll {
		listed = append(listed, string(submitted))
	}
	if len(members) == 0 || !slices.Equal(slices.Sorted(slices.Values(members)), slices.Sorted(slices.Values(listed))) {
		t.Fatalf("SubmittedAll %v, declared %v", listed, members)
	}
	for _, member := range append(members, "") {
		if panics(func() { SubmissionConfirmed(pyjson.NewObject("submitted", member)) }) {
			t.Errorf("SubmissionConfirmed does not cover %q", member)
		}
	}
}
