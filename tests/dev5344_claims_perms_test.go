package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-5344 — tasks.claims.view / tasks.claims.manage: grantable leaves of the
// tasks module (the incident details and the claim record use them).

func TestDEV5344_ClaimsPerms_AreCatalogLeaves(t *testing.T) {
	assert.Equal(t, "tasks.claims.view", string(enums.PermTaskClaimsView))
	assert.Equal(t, "tasks.claims.manage", string(enums.PermTaskClaimsManage))
	for _, code := range []string{string(enums.PermTaskClaimsView), string(enums.PermTaskClaimsManage), "tasks.claims"} {
		assert.Truef(t, enums.IsValidPermissionCode(code), "%s must be a valid code", code)
	}
	all := enums.AllUserPermissions()
	assert.Contains(t, all, string(enums.PermTaskClaimsView))
	assert.Contains(t, all, string(enums.PermTaskClaimsManage))
}

// The admin role keeps every permission: it holds both through the tasks module.
func TestDEV5344_ClaimsPerms_AdminHoldsThem(t *testing.T) {
	admin := enums.DefaultRolePermissions()[enums.UserRoleAdmin]
	assert.True(t, middleware.HasPermission(admin, string(enums.PermTaskClaimsView)))
	assert.True(t, middleware.HasPermission(admin, string(enums.PermTaskClaimsManage)))
}

// view does not imply manage; a sibling never grants the other.
func TestDEV5344_ClaimsPerms_ViewIsNotManage(t *testing.T) {
	assert.False(t, middleware.HasPermission([]string{string(enums.PermTaskClaimsView)}, string(enums.PermTaskClaimsManage)))
	assert.True(t, middleware.HasPermission([]string{"tasks.claims"}, string(enums.PermTaskClaimsManage)))
}
