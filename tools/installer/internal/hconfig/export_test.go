package hconfig

// The frozen hook fixtures (hookfixtures_test.go) for the external hconfig_test suites, which also drive the
// installer (app imports hconfig, so those suites cannot be package hconfig).

var (
	LaneGuardFixture        = laneGuard
	DualLaneSetFixture      = dualLaneSet
	LaneGuardCommandFixture = laneGuardCommand
	LaneGuardHooksFixture   = laneGuardHooks
	DualLaneCommandFixture  = dualLaneCommand
	// The notifier's and the lane session hook's commands before the loomux switchover (#310).
	PreLoomuxNotifyCommandFixture      = preLoomuxNotifyCommand
	PreLoomuxLaneSessionCommandFixture = preLoomuxLaneSessionCommand
	BeforeLoomuxFixture                = beforeLoomux
	// The notifier's commands before the owner-facing lanes' gate (#490).
	PreOwnerFacingFixture = preOwnerFacing
	// The notifier's commands before the advisor lanes' gate (#545).
	PreAdvisorNotifyFixture = preAdvisorNotify
)
