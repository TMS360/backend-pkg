package tests

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/TMS360/backend-pkg/client/tmsgraphql"
	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/response"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestDEV5237_DispatcherAndTrackAndTraceStillSetADayStatusOnATruckRow(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	for _, role := range []enums.UserRoleEnum{enums.UserRoleDispatcher, enums.UserRoleTrackAndTrace} {
		assert.NoErrorf(t, dev5237Gate(role, defaults[role], "shipments.audit.edit"), "%s cannot set a day status on the board", role)
		assert.NoErrorf(t, dev5237Gate(role, defaults[role], "shipments.audit.view"), "%s cannot open the board", role)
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

func dev5237Gate(role enums.UserRoleEnum, perms []string, required string) error {
	ctx := consts.WithActor(context.Background(), &consts.Actor{
		ID:     uuid.New(),
		Claims: &consts.UserClaims{Roles: []string{role.String()}},
	})
	ctx = consts.WithUserPerms(ctx, perms)
	_, err := tmsgraphql.HasPermDirective(ctx, nil, func(context.Context) (interface{}, error) { return true, nil }, []string{required})
	return err
}

func TestDEV5237_TheServerRefusesADispatcherChangeAndLetsItRead(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	for _, role := range []enums.UserRoleEnum{enums.UserRoleDispatcher, enums.UserRoleTrackAndTrace} {
		require.NoErrorf(t, dev5237Gate(role, defaults[role], dev5237LoadStatusView), "%s cannot read the list", role)
		for _, code := range dev5237LoadStatusChanges {
			err := dev5237Gate(role, defaults[role], code)
			var pe response.PublicError
			require.Truef(t, errors.As(err, &pe), "%s passes %s", role, code)
			assert.Equal(t, http.StatusForbidden, pe.ErrorStatus())
			// DEV-5462: the refusal names the code the caller is missing.
			assert.Equal(t, "access denied: missing permission: "+code, pe.UserMessage())
		}
	}
}

func TestDEV5237_ManagerPerUserGrantAndSuperAdminStillChangeTheList(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	withGrant := append(append([]string(nil), defaults[enums.UserRoleDispatcher]...), "settings.load_status.edit")
	for _, code := range dev5237LoadStatusChanges {
		assert.NoErrorf(t, dev5237Gate(enums.UserRoleManager, defaults[enums.UserRoleManager], code), "manager refused %s", code)
		assert.NoErrorf(t, dev5237Gate(enums.UserRoleSuperAdmin, nil, code), "super admin refused %s", code)
	}
	assert.NoError(t, dev5237Gate(enums.UserRoleDispatcher, withGrant, "settings.load_status.edit"), "a dispatcher given the edit right one by one is refused")
}
