package dispatch

// test_mux_provider_contract.py's test_seams_align_with_dispatch_tools_and_record_dirs.

import (
	"reflect"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestSeamsAlignWithDispatchToolsAndRecordDirs(t *testing.T) {
	var names []string
	for tool := range shared.Seams {
		names = append(names, tool)
	}
	if len(shared.Seams) != 3 || shared.Seams["lane"] == nil || shared.Seams["loomux-job"] == nil ||
		shared.Seams["loomux-service"] == nil {
		t.Fatal(names)
	}
	for tool, backends := range shared.Seams {
		if _, ok := tools[tool]; !ok && tool != "lane" { // lane: Deps.Lane, both backends in one engine
			t.Fatalf("seam tool %s has no dispatch entry", tool)
		}
		if len(backends) != len(shared.BackendNames) {
			t.Fatal(tool, backends)
		}
		for backend, parts := range recordDirs[tool] {
			if !reflect.DeepEqual(backends[backend].Records, parts) {
				t.Fatalf("%s %s: seam %v, dispatch %v", tool, backend, backends[backend].Records, parts)
			}
		}
	}
}
