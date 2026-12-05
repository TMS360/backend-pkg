package enums_test

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-4918: rate_check_watched_view is a flat custom code held by admin and
// manager by default. A dispatcher, who holds the shipments module, must not
// get it through the module.
func TestRateCheckWatchedView_RegisteredAndManagementDefault(t *testing.T) {
	code := string(enums.PermRateCheckWatchedView)
	assert.Equal(t, "rate_check_watched_view", code)
	assert.True(t, enums.IsValidPermissionCode(code), "must validate so custom roles can grant it")
	assert.True(t, enums.IsCustomPermissionCode(code))

	defaults := enums.DefaultRolePermissions()
	assert.Contains(t, defaults[enums.UserRoleAdmin], code)
	assert.Contains(t, defaults[enums.UserRoleManager], code)
	assert.NotContains(t, defaults[enums.UserRoleDispatcher], code)

	for _, m := range enums.ModulePermissionCodes() {
		assert.Falsef(t, middleware.HasPermission([]string{m}, code), "module %q must not imply %q", m, code)
	}
}
