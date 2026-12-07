package enums_test

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-5169: the gross carry-over codes are flat custom codes held by admin and
// accounting. Manager and auditor hold the accounting module and must not get
// them through it.
func TestGrossCarryoverPerms_RegisteredAndAccountingDefault(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	for _, perm := range []enums.UserPermissionEnum{enums.PermGrossCarryoverView, enums.PermGrossCarryoverEdit} {
		code := string(perm)
		assert.True(t, enums.IsValidPermissionCode(code), code)
		assert.True(t, enums.IsCustomPermissionCode(code), code)
		assert.Contains(t, defaults[enums.UserRoleAdmin], code)
		assert.Contains(t, defaults[enums.UserRoleAccounting], code)
		assert.NotContains(t, defaults[enums.UserRoleManager], code)
		assert.NotContains(t, defaults[enums.UserRoleAuditor], code)
		for _, m := range enums.ModulePermissionCodes() {
			assert.Falsef(t, middleware.HasPermission([]string{m}, code), "module %q must not imply %q", m, code)
		}
	}
	assert.Equal(t, "gross_carryover_view", string(enums.PermGrossCarryoverView))
	assert.Equal(t, "gross_carryover_edit", string(enums.PermGrossCarryoverEdit))
}
