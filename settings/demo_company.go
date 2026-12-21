package settings

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/TMS360/backend-pkg/cache"
	"github.com/TMS360/backend-pkg/response"
	"github.com/go-redis/redis/v8"
	"github.com/google/uuid"
)

// DemoCompanyNoKeysCode is the stable GraphQL error code returned when a demo
// company attempts to save an integration key.
const DemoCompanyNoKeysCode = "DEMO_COMPANY_NO_KEYS"

// DemoCompanyMark is the global Redis value written by tms-auth for active
// demo companies under company:is_demo:{companyID}.
type DemoCompanyMark struct {
	IsDemo          bool   `json:"is_demo"`
	RealCompanyName string `json:"real_company_name,omitempty"`
}

// DemoCompanyCacheKey returns the actor-independent Redis key for a demo
// company mark.
func DemoCompanyCacheKey(companyID uuid.UUID) string {
	return fmt.Sprintf("company:is_demo:%s", companyID.String())
}

// SetDemoCompany writes the demo mark for companyID into the shared Redis
// cache so other services can detect demo companies without a DB query.
func SetDemoCompany(ctx context.Context, companyID uuid.UUID, realCompanyName string) error {
	if companyID == uuid.Nil {
		return errors.New("set demo company mark: company_id is empty")
	}
	if cache.Client() == nil {
		return errors.New("set demo company mark: cache client is not initialized")
	}
	mark := DemoCompanyMark{
		IsDemo:          true,
		RealCompanyName: strings.TrimSpace(realCompanyName),
	}
	if err := cache.SetGlobal(ctx, DemoCompanyCacheKey(companyID), mark, 0); err != nil {
		return fmt.Errorf("set demo company mark: %w", err)
	}
	return nil
}

// ClearDemoCompany removes the demo mark for companyID from the shared Redis
// cache when a demo company is closed or reset.
func ClearDemoCompany(ctx context.Context, companyID uuid.UUID) error {
	if companyID == uuid.Nil {
		return nil
	}
	if cache.Client() == nil {
		return errors.New("clear demo company mark: cache client is not initialized")
	}
	if err := cache.DeleteGlobal(ctx, DemoCompanyCacheKey(companyID)); err != nil {
		return fmt.Errorf("clear demo company mark: %w", err)
	}
	return nil
}

// IsDemoCompany reports whether companyID is marked as a demo company in the
// shared Redis cache. A missing key returns (false, nil); an unreadable cache
// returns an error so callers that guard key saves can fail closed.
func IsDemoCompany(ctx context.Context, companyID uuid.UUID) (bool, error) {
	_, isDemo, err := ReadDemoCompanyMark(ctx, companyID)
	return isDemo, err
}

// ReadDemoCompanyMark reads the demo mark (including the linked real company
// name) for companyID from the shared Redis cache.
func ReadDemoCompanyMark(ctx context.Context, companyID uuid.UUID) (DemoCompanyMark, bool, error) {
	if companyID == uuid.Nil {
		return DemoCompanyMark{}, false, nil
	}
	if cache.Client() == nil {
		return DemoCompanyMark{}, false, errors.New("read demo company mark: cache client is not initialized")
	}
	return ReadDemoCompanyMarkFrom(func(key string, dest any) error {
		return cache.GetGlobal(ctx, key, dest)
	}, companyID)
}

// ReadDemoCompanyMarkFrom resolves a demo company mark using the supplied
// reader, keeping the decision testable without a Redis connection.
func ReadDemoCompanyMarkFrom(read func(key string, dest any) error, companyID uuid.UUID) (DemoCompanyMark, bool, error) {
	if companyID == uuid.Nil {
		return DemoCompanyMark{}, false, nil
	}
	var mark DemoCompanyMark
	err := read(DemoCompanyCacheKey(companyID), &mark)
	switch {
	case err == nil:
		return mark, mark.IsDemo, nil
	case errors.Is(err, redis.Nil):
		return DemoCompanyMark{}, false, nil
	default:
		return DemoCompanyMark{}, false, fmt.Errorf("read demo company mark: %w", err)
	}
}

// DemoCompanyNoKeysError builds the 403 coded error returned when a demo
// company attempts to save an integration key.
func DemoCompanyNoKeysError(realCompanyName string) response.PublicError {
	name := strings.TrimSpace(realCompanyName)
	userMsg := "This is a demo company — keys can only be saved in your real company"
	if name != "" {
		userMsg = fmt.Sprintf("This is a demo company — keys can only be saved in %s", name)
	}
	return response.NewCodedError(
		DemoCompanyNoKeysCode,
		"integration keys cannot be saved in a demo company",
		userMsg,
		http.StatusForbidden,
		nil,
	)
}
