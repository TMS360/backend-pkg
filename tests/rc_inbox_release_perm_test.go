package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-5296: rc_inbox_release is a flat, tickable right that the customers
// module does not cover.
func TestDEV5296_RcInboxRelease_IsFlatCustomCode(t *testing.T) {
	code := string(enums.PermRcInboxRelease)
	assert.Equal(t, "rc_inbox_release", code)
	assert.True(t, enums.IsCustomPermissionCode(code), "must be tickable per role in Settings › Roles")
	assert.True(t, enums.IsValidPermissionCode(code))

	for _, held := range [][]string{{"customers"}, {"customers.brokers.create"}, enums.ModulePermissionCodes()} {
		assert.Falsef(t, middleware.HasPermission(held, code), "%v must not cover %s", held, code)
	}
}

// Admin and manager hold it by default; no other built-in role.
func TestDEV5296_RcInboxRelease_DefaultHolders(t *testing.T) {
	holders := map[enums.UserRoleEnum]bool{enums.UserRoleAdmin: true, enums.UserRoleManager: true}
	for role, codes := range enums.DefaultRolePermissions() {
		assert.Equalf(t, holders[role], middleware.HasPermission(codes, string(enums.PermRcInboxRelease)),
			"default holder of rc_inbox_release: %s", role)
	}
}
