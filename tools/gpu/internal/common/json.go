package common

import (
	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/gpu/internal/pyjson"
)

func jsonOptions(indent int) jsonout.Options { return jsonout.Options{Indent: indent} }

// Dumps is json.dumps(value) with its defaults (", " and ": ", ASCII-escaped).
func Dumps(value any) string { return DumpsWith(value, jsonout.Options{}) }

// DumpsWith is json.dumps(value, ...) with options.
func DumpsWith(value any, options jsonout.Options) string {
	text, err := pyjson.Dumps(value, options)
	if err != nil {
		panic(err)
	}
	return text
}
