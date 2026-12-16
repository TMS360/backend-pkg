package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-5344 — claims_view / claims_manage: flat rights (PM 2026-12-17), held by
// admin and manager only. No module or dotted code implies them.

func TestDEV5344_ClaimsPerms_AreFlatCatalogCodes(t *testing.T) {
	assert.Equal(t, "claims_view", string(enums.PermClaimsView))
	assert.Equal(t, "claims_manage", string(enums.PermClaimsManage))
	for _, code := range []string{"claims_view", "claims_manage"} {
		assert.Truef(t, enums.IsValidPermissionCode(code), "%s must be a valid code", code)
		assert.Contains(t, enums.AllUserPermissions(), code)
	}
	// The old dotted codes are gone from the catalog.
	assert.False(t, enums.IsValidPermissionCode("tasks.claims"))
	assert.NotContains(t, enums.AllUserPermissions(), "tasks.claims.view")
}

func TestDEV5344_ClaimsPerms_OnlyAdminAndManagerHoldThem(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	for role, perms := range defaults {
		want := role == enums.UserRoleAdmin || role == enums.UserRoleManager
		for _, code := range []enums.UserPermissionEnum{enums.PermClaimsView, enums.PermClaimsManage} {
			assert.Equalf(t, want, middleware.HasPermission(perms, string(code)), "role %s, %s", role, code)
		}
	}
}

func TestDEV5344_ClaimsPerms_NoModuleOrSiblingImpliesThem(t *testing.T) {
	for _, held := range [][]string{{"tasks"}, {"tasks.tasks.view"}, {"drivers.balance.view"}, {"accounting"}, {string(enums.PermClaimsView)}} {
		assert.Falsef(t, middleware.HasPermission(held, string(enums.PermClaimsManage)), "%v", held)
	}
	assert.False(t, middleware.HasPermission([]string{"tasks"}, string(enums.PermClaimsView)))
}
