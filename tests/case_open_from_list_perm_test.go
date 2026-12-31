package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-4907 — "case_open_from_list" (open incident cases from an Explore list
// action) is a flat right. Every office role holds the whole `tasks` module,
// so a dotted tasks.* code would be granted to all of them.

func TestCaseOpenFromList_IsFlatCustomCode(t *testing.T) {
	code := string(enums.PermCaseOpenFromList)
	assert.Equal(t, "case_open_from_list", code)
	assert.True(t, enums.IsCustomPermissionCode(code), "must be tickable per role in Settings › Roles")
	assert.True(t, enums.IsValidPermissionCode(code))

	var label string
	for _, c := range enums.CustomPermissionCatalog {
		if c.Code == code {
			label = c.Label
		}
	}
	assert.Equal(t, "Open cases from Explore list", label)

	for _, held := range [][]string{{"tasks"}, {"tasks.tasks"}, {"tasks.incidents.resolve"}, enums.ModulePermissionCodes()} {
		assert.Falsef(t, middleware.HasPermission(held, code), "%v must not cover %s", held, code)
	}
}

// Admin and manager hold case_open_from_list by default; no other built-in role.
func TestCaseOpenFromList_DefaultHolders(t *testing.T) {
	holders := map[enums.UserRoleEnum]bool{
		enums.UserRoleAdmin:   true,
		enums.UserRoleManager: true,
	}
	for role, codes := range enums.DefaultRolePermissions() {
		assert.Equalf(t, holders[role], middleware.HasPermission(codes, string(enums.PermCaseOpenFromList)),
			"default holder of case_open_from_list: %s", role)
	}
}
