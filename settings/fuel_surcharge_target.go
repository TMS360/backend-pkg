package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/TMS360/backend-pkg/cache"
	"github.com/TMS360/backend-pkg/enums"
	"github.com/go-redis/redis/v8"
)

// FuelSurchargeTarget is who a load's fuel surcharge is paid to (DEV-4946).
type FuelSurchargeTarget string

const (
	// FuelSurchargeTargetCompany keeps the fuel surcharge as company money.
	FuelSurchargeTargetCompany FuelSurchargeTarget = "company"
	// FuelSurchargeTargetDriver adds the fuel surcharge to the Driver gross of a
	// load whose Driver rate follows the customer rate.
	FuelSurchargeTargetDriver FuelSurchargeTarget = "driver"
)

// DefaultFuelSurchargeTarget is what an unconfigured (or unreadable) tenant
// gets: company money, as every company had before the setting existed. An
// unreadable setting must never move driver pay.
const DefaultFuelSurchargeTarget = FuelSurchargeTargetCompany

// AllFuelSurchargeTargets lists the accepted values, in the order they are shown.
var AllFuelSurchargeTargets = []FuelSurchargeTarget{FuelSurchargeTargetCompany, FuelSurchargeTargetDriver}

func (t FuelSurchargeTarget) IsValid() bool {
	switch t {
	case FuelSurchargeTargetCompany, FuelSurchargeTargetDriver:
		return true
	}
	return false
}

// IsDriver is the predicate the trip-gross writer branches on.
func (t FuelSurchargeTarget) IsDriver() bool { return t == FuelSurchargeTargetDriver }

func (t FuelSurchargeTarget) String() string { return string(t) }

// FuelSurchargeTargetForCompany reads the company's setting with the
// company-scoped key, so it works with or without an actor in ctx (gRPC, Kafka,
// background), mirroring TruckOwnerPDFModeForCompany.
func FuelSurchargeTargetForCompany(ctx context.Context, companyID string) FuelSurchargeTarget {
	if cache.Client() == nil {
		return DefaultFuelSurchargeTarget
	}
	key := fmt.Sprintf("%s:setting:%s", companyID, enums.CompanySettingsGeneralKeyFuelSurchargeGoesTo)
	data, err := cache.Client().Get(ctx, key).Bytes()
	var v string
	if err == nil {
		err = json.Unmarshal(data, &v)
	}
	return fuelSurchargeTargetFromCache(v, err)
}

// fuelSurchargeTargetFromCache maps a raw cache read to a target. A miss, a
// read failure and an unrecognized stored value all read as company.
func fuelSurchargeTargetFromCache(v string, err error) FuelSurchargeTarget {
	switch {
	case err == nil:
		if t := FuelSurchargeTarget(strings.ToLower(strings.TrimSpace(v))); t.IsValid() {
			return t
		}
		slog.Warn("fuel surcharge target: unrecognized value, defaulting to company", "value", v)
		return DefaultFuelSurchargeTarget
	case errors.Is(err, redis.Nil):
		return DefaultFuelSurchargeTarget
	default:
		slog.Error("fuel surcharge target: cache read failed, defaulting to company", "error", err)
		return DefaultFuelSurchargeTarget
	}
}
