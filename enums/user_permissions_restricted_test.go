package enums_test

import (
	"strings"
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/stretchr/testify/assert"
)

// DEV-3433, DEV-5902: restricted drug test / custom restricted documents are
// opened by admin, safety and hr by default; every other role is default-deny.
func TestComplianceRestrictedView_DefaultGrants(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	code := string(enums.PermComplianceRestrictedView)

	assert.True(t, enums.IsCustomPermissionCode(code), "must be grantable")
	assert.True(t, middleware.HasPermission(defaults[enums.UserRoleAdmin], code))
	assert.True(t, middleware.HasPermission(defaults[enums.UserRoleSafety], code))
	assert.True(t, middleware.HasPermission(defaults[enums.UserRoleHr], code))

	for _, role := range []enums.UserRoleEnum{
		enums.UserRoleManager, enums.UserRoleAccounting, enums.UserRoleFleet,
		enums.UserRoleDispatcher, enums.UserRoleAuditor,
		enums.UserRoleDriver, enums.UserRoleOther,
	} {
		assert.Falsef(t, middleware.HasPermission(defaults[role], code),
			"%s must not hold %s by default", role, code)
	}
}

// DEV-5902: the Settings -> Roles label for compliance_restricted_view must no
// longer mention "SSN card", since SSN cards use private_data_view.
func TestComplianceRestrictedView_LabelOmitsSSNCard(t *testing.T) {
	code := string(enums.PermComplianceRestrictedView)
	var label string
	for _, item := range enums.CustomPermissionCatalog {
		if item.Code == code {
			label = item.Label
			break
		}
	}
	assert.NotEmpty(t, label, "%s must be in CustomPermissionCatalog", code)
	assert.NotContains(t, strings.ToLower(label), "ssn")
}
