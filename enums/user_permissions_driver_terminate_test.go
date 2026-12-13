package enums_test

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-5488: terminate and reactivate a driver need drivers.employment.terminate.
// The Drivers page rights (drivers.drivers, its delete included) do not imply
// it; at sign-up only admin, manager and hr hold it.
func TestDriverTerminate_RegisteredOutsideDriversPage(t *testing.T) {
	code := string(enums.PermDriversEmploymentTerminate)
	assert.Equal(t, "drivers.employment.terminate", code)
	assert.True(t, enums.IsValidPermissionCode(code))
	assert.False(t, middleware.HasPermission([]string{"drivers.drivers"}, code))
	assert.False(t, middleware.HasPermission([]string{"drivers.drivers.delete"}, code))
	assert.True(t, middleware.HasPermission([]string{"drivers"}, code), "admin keeps everything")
}

func TestDriverTerminate_DefaultRoles(t *testing.T) {
	code := string(enums.PermDriversEmploymentTerminate)
	allowed := map[enums.UserRoleEnum]bool{
		enums.UserRoleAdmin:   true,
		enums.UserRoleManager: true,
		enums.UserRoleHr:      true,
	}
	for role, perms := range enums.DefaultRolePermissions() {
		assert.Equalf(t, allowed[role], middleware.HasPermission(perms, code), "role %s", role)
	}
}

// Accounting loses only the terminate right: every other drivers leaf stays.
func TestDriverTerminate_AccountingKeepsTheRestOfDrivers(t *testing.T) {
	got := enums.ExpandPermissions(enums.DefaultRolePermissions()[enums.UserRoleAccounting])
	for _, leaf := range enums.ExpandPermissions([]string{enums.DriversModuleCode}) {
		if leaf == string(enums.PermDriversEmploymentTerminate) {
			assert.NotContains(t, got, leaf)
			continue
		}
		assert.Contains(t, got, leaf)
	}
}
