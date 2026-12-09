package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-4377 — "case: approve" (Management on an incident case) is a flat right.
// Every office role holds the whole `tasks` module, so a dotted tasks.* code
// would be granted to all of them.

func TestDEV4377_CaseApprove_IsFlatCustomCode(t *testing.T) {
	code := string(enums.PermCaseApprove)
	assert.Equal(t, "case_approve", code)
	assert.True(t, enums.IsCustomPermissionCode(code), "must be tickable per role in Settings › Roles")
	assert.True(t, enums.IsValidPermissionCode(code))

	var label string
	for _, c := range enums.CustomPermissionCatalog {
		if c.Code == code {
			label = c.Label
		}
	}
	assert.Equal(t, "Approve, send back and reopen incident cases", label)

	for _, held := range [][]string{{"tasks"}, {"tasks.tasks"}, {"tasks.incidents.resolve"}, enums.ModulePermissionCodes()} {
		assert.Falsef(t, middleware.HasPermission(held, code), "%v must not cover %s", held, code)
	}
}

// Admin, manager and accounting (Management, PM 2026-12-09) hold it by default;
// no other built-in role.
func TestDEV4377_CaseApprove_DefaultHolders(t *testing.T) {
	holders := map[enums.UserRoleEnum]bool{enums.UserRoleAdmin: true, enums.UserRoleManager: true, enums.UserRoleAccounting: true}
	for role, codes := range enums.DefaultRolePermissions() {
		assert.Equalf(t, holders[role], middleware.HasPermission(codes, string(enums.PermCaseApprove)),
			"default holder of case_approve: %s", role)
	}
}
