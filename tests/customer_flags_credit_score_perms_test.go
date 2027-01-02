package tests

import (
	"strings"
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// Customer flags and customer credit score each have their own flat custom
// permission code. Dotted customers.* codes would be implied for every office
// role that holds the customers module.

func TestCustomerFlagsAndCreditScore_AreFlatCustomCodes(t *testing.T) {
	cases := []struct {
		perm  enums.UserPermissionEnum
		code  string
		label string
	}{
		{enums.PermCustomerFlagsManage, "customer_flags_manage", "Manage customer flags"},
		{enums.PermCustomerCreditScoreManage, "customer_credit_score_manage", "Manage customer credit score"},
	}

	for _, tc := range cases {
		code := string(tc.perm)
		assert.Equal(t, tc.code, code)
		assert.False(t, strings.Contains(code, "."), "%s must be flat (no dots)", code)
		assert.True(t, enums.IsCustomPermissionCode(code), "%s must be in CustomPermissionCatalog", code)
		assert.True(t, enums.IsValidPermissionCode(code), "%s must be a valid permission code", code)

		var label string
		for _, c := range enums.CustomPermissionCatalog {
			if c.Code == code {
				label = c.Label
			}
		}
		assert.Equal(t, tc.label, label)

		for _, held := range [][]string{
			{"customers"},
			{"customers.brokers"},
			{"customers.brokers.create"},
			{"customers.brokers.edit"},
			enums.ModulePermissionCodes(),
		} {
			assert.Falsef(t, middleware.HasPermission(held, code), "%v must not cover %s", held, code)
		}
	}
}

func TestCustomerFlagsAndCreditScore_DefaultHolders(t *testing.T) {
	want := map[enums.UserRoleEnum]bool{
		enums.UserRoleAdmin:      true,
		enums.UserRoleManager:    true,
		enums.UserRoleAccounting: true,
	}

	for _, perm := range []enums.UserPermissionEnum{
		enums.PermCustomerFlagsManage,
		enums.PermCustomerCreditScoreManage,
	} {
		code := string(perm)
		for role, codes := range enums.DefaultRolePermissions() {
			assert.Equalf(t, want[role], middleware.HasPermission(codes, code),
				"default holder of %s: %s", code, role)
		}
	}
}
