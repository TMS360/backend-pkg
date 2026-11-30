package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-4440 — "probation: manage" and "acknowledgment: add" are flat rights.
// Every office role, Track & Trace included, holds the whole `tasks` module, so
// a dotted tasks.* code would be granted to all of them.

func TestDEV4440_ProbationRights_AreFlatCustomCodes(t *testing.T) {
	cases := map[enums.UserPermissionEnum]struct{ code, label string }{
		enums.PermProbationManage:   {"probation_manage", "Manage driver probation"},
		enums.PermAcknowledgmentAdd: {"acknowledgment_add", "Add driver acknowledgment"},
	}
	for perm, want := range cases {
		code := string(perm)
		assert.Equal(t, want.code, code)
		assert.True(t, enums.IsCustomPermissionCode(code), "must be tickable per role in Settings › Roles")
		assert.True(t, enums.IsValidPermissionCode(code))

		var label string
		for _, c := range enums.CustomPermissionCatalog {
			if c.Code == code {
				label = c.Label
			}
		}
		assert.Equal(t, want.label, label)

		for _, held := range [][]string{{"tasks"}, {"tasks.tasks"}, {"tasks.incidents.resolve"}, enums.ModulePermissionCodes()} {
			assert.Falsef(t, middleware.HasPermission(held, code), "%v must not cover %s", held, code)
		}
	}
}

// Admin, manager and HR (Management and Driver Relations) hold both by
// default; Track & Trace and every other built-in role does not.
func TestDEV4440_ProbationRights_DefaultHolders(t *testing.T) {
	holders := map[enums.UserRoleEnum]bool{
		enums.UserRoleAdmin: true, enums.UserRoleManager: true, enums.UserRoleHr: true,
	}
	for _, perm := range []enums.UserPermissionEnum{enums.PermProbationManage, enums.PermAcknowledgmentAdd} {
		for role, codes := range enums.DefaultRolePermissions() {
			assert.Equalf(t, holders[role], middleware.HasPermission(codes, string(perm)),
				"default holder of %s: %s", perm, role)
		}
	}
}
