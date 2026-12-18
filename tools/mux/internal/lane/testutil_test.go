package lane

import (
	"testing"

	"github.com/whirmill/loomatic/tools/mux/internal/pyjson"
)

// mustObject is a JSON object literal.
func mustObject(text string) *pyjson.Object {
	object := pyjson.LoadsObject(text)
	if object == nil {
		panic("not a JSON object: " + text)
	}
	return object
}

var _ = testing.Verbose
