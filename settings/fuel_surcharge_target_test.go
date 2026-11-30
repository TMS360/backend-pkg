package settings

import (
	"context"
	"errors"
	"testing"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/require"
)

// DEV-4946. A company that never saved the setting — or whose read fails, or
// whose stored value is junk — keeps the fuel surcharge as company money.
func TestFuelSurchargeTargetFromCache(t *testing.T) {
	cases := []struct {
		name  string
		value string
		err   error
		want  FuelSurchargeTarget
	}{
		{name: "driver", value: "driver", want: FuelSurchargeTargetDriver},
		{name: "company", value: "company", want: FuelSurchargeTargetCompany},
		{name: "mixed case and padding still parses", value: " Driver ", want: FuelSurchargeTargetDriver},
		{name: "never saved reads company", err: redis.Nil, want: FuelSurchargeTargetCompany},
		{name: "read failure reads company", err: errors.New("dial tcp: connection refused"), want: FuelSurchargeTargetCompany},
		{name: "empty value reads company", value: "", want: FuelSurchargeTargetCompany},
		{name: "unrecognized value reads company", value: "driver_gross", want: FuelSurchargeTargetCompany},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, fuelSurchargeTargetFromCache(tc.value, tc.err))
		})
	}
}

func TestFuelSurchargeTargetForCompany_NoRedisReadsCompany(t *testing.T) {
	require.Equal(t, FuelSurchargeTargetCompany, FuelSurchargeTargetForCompany(context.Background(), "c1"))
}

// The stored spellings are a wire contract with tms-auth's save rule and the
// office app; renaming one silently resets every company to company money.
func TestFuelSurchargeTarget_WireValues(t *testing.T) {
	require.Equal(t, "company", FuelSurchargeTargetCompany.String())
	require.Equal(t, "driver", FuelSurchargeTargetDriver.String())
	require.Equal(t, FuelSurchargeTargetCompany, DefaultFuelSurchargeTarget)
	require.True(t, FuelSurchargeTargetDriver.IsDriver())
	require.False(t, FuelSurchargeTargetCompany.IsDriver())
	for _, v := range AllFuelSurchargeTargets {
		require.True(t, v.IsValid(), v)
	}
	require.Equal(t, "fuel_surcharge_goes_to", enums.CompanySettingsGeneralKeyFuelSurchargeGoesTo.String())
	require.True(t, enums.CompanySettingsGeneralKeyFuelSurchargeGoesTo.IsValid())
}
