package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-4978 — only admin and accounting set or remove a driver's pay rate; every
// other built-in office role sees it and keeps every other Drivers right.

const (
	dev4978RateView = "drivers.tariff_assignment.view"
	dev4978RateEdit = "drivers.tariff_assignment.edit"
)

var dev4978OtherDriversCodes = []string{
	"drivers.drivers.view", "drivers.drivers.create", "drivers.drivers.edit", "drivers.drivers.delete",
	"drivers.balance.view", "drivers.balance.edit",
	"drivers.scheduled_payments.view", "drivers.weekly_deductions.view",
	"drivers.driver_absences.view", "drivers.driver_absences.edit",
}

func TestDEV4978_OfficeRolesSeeButDoNotEditTheRate(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	for _, role := range []enums.UserRoleEnum{
		enums.UserRoleDispatcher, enums.UserRoleTrackAndTrace, enums.UserRoleManager, enums.UserRoleFleet,
		enums.UserRoleSafety, enums.UserRoleHr, enums.UserRoleAuditor, enums.UserRoleOther,
	} {
		codes := defaults[role]
		assert.True(t, middleware.HasPermission(codes, dev4978RateView), "role %s cannot see the rate", role)
		assert.False(t, middleware.HasPermission(codes, dev4978RateEdit), "role %s can still edit the rate", role)
		for _, c := range dev4978OtherDriversCodes {
			assert.True(t, middleware.HasPermission(codes, c), "role %s lost %s", role, c)
		}
	}
}

func TestDEV4978_AdminAndAccountingEditTheRate(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	for _, role := range []enums.UserRoleEnum{enums.UserRoleAdmin, enums.UserRoleAccounting} {
		assert.Contains(t, defaults[role], enums.DriversModuleCode, "role %s lost the drivers module", role)
		assert.True(t, middleware.HasPermission(defaults[role], dev4978RateEdit), "role %s cannot edit the rate", role)
	}
}
