package enums_test

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDriverCalendarStatusEditPerm_RegisteredAndDefaultRoles(t *testing.T) {
	const code = "driver_calendar_status_edit"
	assert.Equal(t, code, string(enums.PermDriverCalendarStatusEdit))
	assert.True(t, enums.IsValidPermissionCode(code))
	assert.True(t, enums.IsCustomPermissionCode(code))

	var found *enums.CustomPermissionEntry
	for i := range enums.CustomPermissionCatalog {
		if enums.CustomPermissionCatalog[i].Code == code {
			found = &enums.CustomPermissionCatalog[i]
			break
		}
	}
	require.NotNil(t, found)
	assert.Equal(t, "Set driver status from the calendar", found.Label)

	defaults := enums.DefaultRolePermissions()
	for _, role := range []enums.UserRoleEnum{
		enums.UserRoleAdmin,
		enums.UserRoleManager,
		enums.UserRoleHr,
	} {
		assert.Containsf(t, defaults[role], code, "role %s must hold %s", role, code)
	}
	for _, role := range []enums.UserRoleEnum{
		enums.UserRoleDispatcher,
		enums.UserRoleAccounting,
		enums.UserRoleFleet,
		enums.UserRoleSafety,
		enums.UserRoleAuditor,
		enums.UserRoleTrackAndTrace,
		enums.UserRoleDriver,
		enums.UserRoleOther,
		enums.UserRoleBrokerAdmin,
		enums.UserRoleBrokerUser,
	} {
		assert.NotContainsf(t, defaults[role], code, "role %s must not hold %s by default", role, code)
	}
}

func TestDriverCalendarStatusEditPerm_ExactMatchOnly(t *testing.T) {
	const code = "driver_calendar_status_edit"

	for _, mod := range enums.ModulePermissionCodes() {
		assert.Falsef(t, middleware.HasPermission([]string{mod}, code), "module %q must not imply %q", mod, code)
	}
	assert.False(t, middleware.HasPermission([]string{"shipments.audit.edit"}, code))
	assert.False(t, middleware.HasPermission([]string{"drivers.drivers.edit"}, code))
	assert.True(t, middleware.HasPermission([]string{code}, code))
	assert.True(t, middleware.HasPermission([]string{"shipments.audit.edit"}, "shipments.audit.edit"))
}
