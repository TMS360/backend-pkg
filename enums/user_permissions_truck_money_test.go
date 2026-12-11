package enums_test

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-5413: the truck money details codes are flat custom codes held by admin
// and accounting. Fleet edits trucks without them; manager and auditor hold
// the accounting module and must not get them through it.
func TestTruckMoneyDetailsPerms_RegisteredAndAccountingDefault(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	for _, perm := range []enums.UserPermissionEnum{enums.PermTruckMoneyDetailsView, enums.PermTruckMoneyDetailsEdit} {
		code := string(perm)
		assert.True(t, enums.IsValidPermissionCode(code), code)
		assert.True(t, enums.IsCustomPermissionCode(code), code)
		assert.Contains(t, defaults[enums.UserRoleAdmin], code)
		assert.Contains(t, defaults[enums.UserRoleAccounting], code)
		for _, role := range []enums.UserRoleEnum{enums.UserRoleManager, enums.UserRoleAuditor, enums.UserRoleFleet, enums.UserRoleDispatcher} {
			assert.NotContainsf(t, defaults[role], code, "role %s", role)
		}
		for _, m := range enums.ModulePermissionCodes() {
			assert.Falsef(t, middleware.HasPermission([]string{m}, code), "module %q must not imply %q", m, code)
		}
	}
	assert.Equal(t, "truck_money_details_view", string(enums.PermTruckMoneyDetailsView))
	assert.Equal(t, "truck_money_details_edit", string(enums.PermTruckMoneyDetailsEdit))
}
