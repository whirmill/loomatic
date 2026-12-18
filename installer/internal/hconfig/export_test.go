package hconfig

// The frozen hook fixtures (hookfixtures_test.go) for the external hconfig_test suites, which also drive the
// installer (app imports hconfig, so those suites cannot be package hconfig).

var (
	LaneGuardFixture        = laneGuard
	DualLaneSetFixture      = dualLaneSet
	LaneGuardCommandFixture = laneGuardCommand
	LaneGuardHooksFixture   = laneGuardHooks
	DualLaneCommandFixture  = dualLaneCommand
)
