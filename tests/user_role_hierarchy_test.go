package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DEV-5775 — accounting and auditor sit at band 3 (peers), above dispatcher,
// track_and_trace, hr, fleet and safety at band 4, and above driver/other at 5.
func TestUserRoleHierarchy_DEV5775Ranks(t *testing.T) {
	want := map[enums.UserRoleEnum]int32{
		enums.UserRoleSuperAdmin:    0,
		enums.UserRoleAdmin:         1,
		enums.UserRoleManager:       2,
		enums.UserRoleAccounting:    3,
		enums.UserRoleAuditor:       3,
		enums.UserRoleDispatcher:    4,
		enums.UserRoleTrackAndTrace: 4,
		enums.UserRoleHr:            4,
		enums.UserRoleFleet:         4,
		enums.UserRoleSafety:        4,
		enums.UserRoleDriver:        5,
		enums.UserRoleOther:         5,
	}

	require.Len(t, enums.UserRoleHierarchy, len(want), "every office hierarchy entry must be covered")
	for role, expected := range want {
		got, ok := enums.UserRoleHierarchy[role]
		require.Truef(t, ok, "missing hierarchy for %s", role)
		assert.EqualValuesf(t, expected, got, "hierarchy for %s", role)
	}
}

func TestEffectiveHierarchy_DEV5775CombinedRoles(t *testing.T) {
	assert.EqualValues(t, 3, enums.EffectiveHierarchy([]string{"accounting", "dispatcher"}))
	assert.EqualValues(t, 3, enums.EffectiveHierarchy([]string{"auditor", "hr"}))
	assert.EqualValues(t, 4, enums.EffectiveHierarchy([]string{"dispatcher", "driver"}))
	assert.EqualValues(t, 4, enums.EffectiveHierarchy([]string{"hr", "driver"}))
	assert.EqualValues(t, 4, enums.EffectiveHierarchy([]string{"fleet", "driver"}))
	assert.EqualValues(t, 4, enums.EffectiveHierarchy([]string{"safety", "driver"}))
	assert.EqualValues(t, 5, enums.EffectiveHierarchy([]string{"driver", "other"}))
}
