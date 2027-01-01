package enums_test

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-4336: rc_gemini_usage_view is a flat custom permission seeded by default
// to admin, accounting and manager. Dispatcher, driver, track_and_trace and the
// other built-in roles do not hold it, and no module prefix implies it.
func TestRcGeminiUsageViewPerm_RegisteredAndSeededToManagementRoles(t *testing.T) {
	const code = "rc_gemini_usage_view"
	assert.Equal(t, code, string(enums.PermRcGeminiUsageView))

	defaults := enums.DefaultRolePermissions()
	assert.True(t, enums.IsValidPermissionCode(code))
	assert.True(t, enums.IsKnownPermission(code))
	assert.True(t, enums.IsCustomPermissionCode(code))

	for _, role := range []enums.UserRoleEnum{enums.UserRoleAdmin, enums.UserRoleAccounting, enums.UserRoleManager} {
		assert.Containsf(t, defaults[role], code, "role %s", role)
	}
	for _, role := range []enums.UserRoleEnum{
		enums.UserRoleDispatcher, enums.UserRoleDriver, enums.UserRoleTrackAndTrace,
		enums.UserRoleAuditor, enums.UserRoleFleet, enums.UserRoleSafety,
		enums.UserRoleHr, enums.UserRoleOther, enums.UserRoleBrokerAdmin, enums.UserRoleBrokerUser,
	} {
		assert.NotContainsf(t, defaults[role], code, "role %s", role)
	}

	for _, m := range enums.ModulePermissionCodes() {
		assert.Falsef(t, middleware.HasPermission([]string{m}, code), "module %q must not imply %q", m, code)
	}
}

// DEV-4336: holding settings or settings.integration.view does not satisfy
// rc_gemini_usage_view; only an exact grant does.
func TestRcGeminiUsageViewPerm_ExactMatchOnly(t *testing.T) {
	const code = "rc_gemini_usage_view"

	assert.False(t, middleware.HasPermission([]string{"settings.integration.view"}, code))
	assert.False(t, middleware.HasPermission([]string{"settings.integration"}, code))
	assert.False(t, middleware.HasPermission([]string{"settings"}, code))
	assert.True(t, middleware.HasPermission([]string{code}, code))
}
