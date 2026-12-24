package enums_test

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSafetyRewardPenaltyApprovePerm_RegisteredAndDefaultRoles(t *testing.T) {
	const code = "safety_reward_penalty_approve"
	assert.Equal(t, code, string(enums.PermSafetyRewardPenaltyApprove))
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
	assert.Equal(t, "Approve inspection rewards, bonuses and violation penalties", found.Label)

	defaults := enums.DefaultRolePermissions()
	for _, role := range []enums.UserRoleEnum{
		enums.UserRoleAdmin,
		enums.UserRoleManager,
	} {
		assert.Containsf(t, defaults[role], code, "role %s must hold %s", role, code)
	}
	for _, role := range []enums.UserRoleEnum{
		enums.UserRoleDispatcher,
		enums.UserRoleAccounting,
		enums.UserRoleFleet,
		enums.UserRoleSafety,
		enums.UserRoleHr,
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

func TestSafetyRewardPenaltyApprovePerm_ExactMatchOnly(t *testing.T) {
	const code = "safety_reward_penalty_approve"

	for _, mod := range enums.ModulePermissionCodes() {
		assert.Falsef(t, middleware.HasPermission([]string{mod}, code), "module %q must not imply %q", mod, code)
	}
	assert.False(t, middleware.HasPermission([]string{"tasks.tasks.update"}, code))
	assert.True(t, middleware.HasPermission([]string{code}, code))
}
