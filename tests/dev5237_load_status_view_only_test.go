package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

const dev5237LoadStatusView = "settings.load_status.view"

var dev5237LoadStatusChanges = []string{"settings.load_status.create", "settings.load_status.edit", "settings.load_status.delete"}

func TestDEV5237_DispatcherAndTrackAndTraceOnlyViewTheLoadStatusList(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	for _, role := range []enums.UserRoleEnum{enums.UserRoleDispatcher, enums.UserRoleTrackAndTrace} {
		codes := defaults[role]
		assert.NotContainsf(t, codes, "settings.load_status", "%s still holds the whole load status right", role)
		assert.Truef(t, middleware.HasPermission(codes, dev5237LoadStatusView), "%s cannot see the load status list", role)
		for _, code := range dev5237LoadStatusChanges {
			assert.Falsef(t, middleware.HasPermission(codes, code), "%s still passes %s", role, code)
		}
	}
}

func TestDEV5237_OtherOfficeRolesStillChangeTheLoadStatusList(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	for _, role := range []enums.UserRoleEnum{
		enums.UserRoleAdmin, enums.UserRoleManager, enums.UserRoleAccounting, enums.UserRoleFleet,
		enums.UserRoleSafety, enums.UserRoleHr, enums.UserRoleAuditor, enums.UserRoleOther,
	} {
		codes := defaults[role]
		assert.Truef(t, middleware.HasPermission(codes, dev5237LoadStatusView), "%s cannot see the load status list", role)
		for _, code := range dev5237LoadStatusChanges {
			assert.Truef(t, middleware.HasPermission(codes, code), "%s lost %s", role, code)
		}
	}
}

func TestDEV5237_TheViewOnlyShapeSurvivesARoleEditorSave(t *testing.T) {
	rolled := enums.RollupPermissions(enums.ExpandPermissions(enums.DefaultRolePermissions()[enums.UserRoleDispatcher]))
	assert.True(t, middleware.HasPermission(rolled, dev5237LoadStatusView))
	for _, code := range dev5237LoadStatusChanges {
		assert.False(t, middleware.HasPermission(rolled, code), "a role-editor save gives back %s", code)
	}
}

func TestDEV5237_TickingEditBackOnInTheRoleEditorLetsTheDispatcherEditAgain(t *testing.T) {
	ticked := append(enums.ExpandPermissions(enums.DefaultRolePermissions()[enums.UserRoleDispatcher]), dev5237LoadStatusChanges...)
	rolled := enums.RollupPermissions(ticked)
	for _, code := range dev5237LoadStatusChanges {
		assert.True(t, middleware.HasPermission(rolled, code), "re-ticked %s is lost on save", code)
	}
}
