package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/stretchr/testify/assert"
)

// TestAccountingDefaultsCoverDispatchAndTrackAndTrace guards DEV-5778:
// accounting sits above dispatcher and track_and_trace in the role hierarchy,
// so its default permission bag must satisfy every right held by either role
// (including module-level grants covering leaf codes).
func TestAccountingDefaultsCoverDispatchAndTrackAndTrace(t *testing.T) {
	defaults := enums.DefaultRolePermissions()
	accountingSet := make(map[string]struct{})
	for _, p := range enums.ExpandPermissions(defaults[enums.UserRoleAccounting]) {
		accountingSet[p] = struct{}{}
	}

	for _, subordinate := range []enums.UserRoleEnum{enums.UserRoleDispatcher, enums.UserRoleTrackAndTrace} {
		for _, perm := range enums.ExpandPermissions(defaults[subordinate]) {
			_, ok := accountingSet[perm]
			assert.True(t, ok,
				"UserRoleAccounting default permissions must cover %q held by %s", perm, subordinate)
		}
	}
}
