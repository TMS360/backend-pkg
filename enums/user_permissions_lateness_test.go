package enums_test

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-5166: the two lateness codes are flat custom codes. Dispatcher may mark,
// only management may approve, and no module implies either.
func TestLatenessExcuse_RegisteredAndDefaults(t *testing.T) {
	mark := string(enums.PermLatenessExcuse)
	approve := string(enums.PermLatenessExcuseApprove)
	assert.Equal(t, "lateness_excuse", mark)
	assert.Equal(t, "lateness_excuse_approve", approve)
	for _, code := range []string{mark, approve} {
		assert.True(t, enums.IsValidPermissionCode(code), code)
		assert.True(t, enums.IsCustomPermissionCode(code), code)
		for _, m := range enums.ModulePermissionCodes() {
			assert.Falsef(t, middleware.HasPermission([]string{m}, code), "module %q must not imply %q", m, code)
		}
	}

	defaults := enums.DefaultRolePermissions()
	assert.Contains(t, defaults[enums.UserRoleAdmin], mark)
	assert.Contains(t, defaults[enums.UserRoleAdmin], approve)
	assert.Contains(t, defaults[enums.UserRoleManager], mark)
	assert.Contains(t, defaults[enums.UserRoleManager], approve)
	assert.Contains(t, defaults[enums.UserRoleDispatcher], mark)
	assert.NotContains(t, defaults[enums.UserRoleDispatcher], approve)
	// PM 2026-12-09: Track & Trace may not mark, though it copies dispatcher.
	assert.NotContains(t, defaults[enums.UserRoleTrackAndTrace], mark)
	assert.NotContains(t, defaults[enums.UserRoleTrackAndTrace], approve)
}
