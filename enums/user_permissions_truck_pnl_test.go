package enums_test

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// AC1, AC5, AC5b — DEV-5462: truck_pnl_view is a flat custom code held by
// default by admin, accounting and manager. Auditor, the built-in `other`
// role, dispatcher, fleet, safety, hr and track_and_trace do not get it, and
// no module code implies it — which is the whole point: the dotted
// accounting.pay_statements.view the two queries used to ask for is satisfied
// by the bare `accounting` module that those roles hold.
func TestTruckPnlViewPerm_RegisteredAndSeededToMoneyRoles(t *testing.T) {
	const code = "truck_pnl_view"
	assert.Equal(t, code, string(enums.PermTruckPnlView))

	defaults := enums.DefaultRolePermissions()
	assert.True(t, enums.IsValidPermissionCode(code))
	assert.True(t, enums.IsCustomPermissionCode(code))

	for _, role := range []enums.UserRoleEnum{enums.UserRoleAdmin, enums.UserRoleAccounting, enums.UserRoleManager} {
		assert.Containsf(t, defaults[role], code, "role %s", role)
	}
	for _, role := range []enums.UserRoleEnum{
		enums.UserRoleAuditor, enums.UserRoleOther, enums.UserRoleDispatcher,
		enums.UserRoleFleet, enums.UserRoleSafety, enums.UserRoleHr, enums.UserRoleTrackAndTrace,
	} {
		assert.NotContainsf(t, defaults[role], code, "role %s", role)
	}

	for _, m := range enums.ModulePermissionCodes() {
		assert.Falsef(t, middleware.HasPermission([]string{m}, code), "module %q must not imply %q", m, code)
	}
}

// AC1, AC2, AC7 — DEV-5462: the right is exact-match. Holding pay statements
// (or the whole accounting module) does not grant it, and holding it alone —
// a personal grant — is enough, without pay statements.
func TestTruckPnlViewPerm_ExactMatchOnly(t *testing.T) {
	const code = "truck_pnl_view"

	assert.False(t, middleware.HasPermission([]string{"accounting.pay_statements.view"}, code))
	assert.False(t, middleware.HasPermission([]string{"accounting"}, code))
	assert.True(t, middleware.HasPermission([]string{code}, code))

	// The dispatcher's statement work is untouched by the new right.
	assert.True(t, middleware.HasPermission([]string{"accounting.pay_statements.view"}, "accounting.pay_statements.view"))
}
