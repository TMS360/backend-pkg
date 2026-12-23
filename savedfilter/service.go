package savedfilter

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/response"
	"github.com/TMS360/backend-pkg/tmsdb/model"
	"github.com/google/uuid"
)

const maxFiltersPerUser = 10

var (
	ErrMaxFiltersReached = errors.New("maximum number of saved filters reached")
	ErrAccessDenied      = errors.New("access denied")
)

type Service struct {
	repo       Repository
	countFuncs map[string]CountFunc
	mu         sync.RWMutex
}

func NewService(repo Repository) *Service {
	return &Service{
		repo:       repo,
		countFuncs: make(map[string]CountFunc),
	}
}

// NewCountOnlyService creates a Service that only supports counting entities.
// Used by services that extend SavedFilter via Federation without owning the data.
func NewCountOnlyService() *Service {
	return &Service{
		countFuncs: make(map[string]CountFunc),
	}
}

// RegisterCountFunc registers a callback that counts entities for a given entity type.
// Entity type matching is case-insensitive — keys are normalized to lowercase
// on both registration and lookup, so callers may pass "shipment", "Shipment",
// or "SHIPMENT" interchangeably.
func (s *Service) RegisterCountFunc(entityType string, fn CountFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countFuncs[strings.ToLower(entityType)] = fn
}

func (s *Service) getCountFunc(entityType string) CountFunc {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.countFuncs[strings.ToLower(entityType)]
}

// Count returns the count of entities matching the given filter for the specified entity type.
func (s *Service) Count(ctx context.Context, entityType string, filter json.RawMessage) (int64, error) {
	countFn := s.getCountFunc(entityType)
	if countFn == nil {
		return 0, nil
	}
	return countFn(ctx, filter)
}

func (s *Service) Create(ctx context.Context, input CreateInput) (*SavedFilter, error) {
	actor, err := middleware.GetActor(ctx)
	if err != nil || actor == nil || actor.Claims == nil {
		return nil, ErrAccessDenied
	}

	isCompanyDefault := input.IsCompanyDefault != nil && *input.IsCompanyDefault
	if isCompanyDefault {
		if !isAdminActor(actor) {
			return nil, response.NewForbidden(
				"savedfilter: admin role required to create company default",
				"Only admins can create a company default view",
			)
		}
	} else {
		count, err := s.repo.CountByUserAndEntity(ctx, actor.Claims.UserID, input.Entity)
		if err != nil {
			return nil, err
		}
		if count >= maxFiltersPerUser {
			return nil, ErrMaxFiltersReached
		}
	}

	filter := &SavedFilter{
		UserID:           actor.Claims.UserID,
		Entity:           input.Entity,
		Name:             input.Name,
		Filter:           model.JSONRaw(input.Filter),
		View:             model.JSONRaw(input.View),
		Pinned:           true,
		IsCompanyDefault: isCompanyDefault,
	}
	if actor.Claims.CompanyID != nil {
		filter.CompanyID = *actor.Claims.CompanyID
	}

	if isCompanyDefault {
		err = s.runInTx(ctx, func(txCtx context.Context) error {
			if err := s.repo.ClearCompanyDefault(txCtx, input.Entity); err != nil {
				return err
			}
			return s.repo.Create(txCtx, filter)
		})
		if err != nil {
			return nil, err
		}
		return filter, nil
	}

	if err := s.repo.Create(ctx, filter); err != nil {
		return nil, err
	}
	return filter, nil
}

func (s *Service) Update(ctx context.Context, id uuid.UUID, input UpdateInput) (*SavedFilter, error) {
	filter, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	if err := s.checkWriteAccess(ctx, filter, input.IsCompanyDefault); err != nil {
		return nil, err
	}

	promotingToDefault := input.IsCompanyDefault != nil && *input.IsCompanyDefault && !filter.IsCompanyDefault
	applyUpdateFields(filter, input)

	if promotingToDefault {
		err = s.runInTx(ctx, func(txCtx context.Context) error {
			if err := s.repo.ClearCompanyDefault(txCtx, filter.Entity); err != nil {
				return err
			}
			return s.repo.Update(txCtx, filter)
		})
		if err != nil {
			return nil, err
		}
		return filter, nil
	}

	if err := s.repo.Update(ctx, filter); err != nil {
		return nil, err
	}
	return filter, nil
}

func applyUpdateFields(filter *SavedFilter, input UpdateInput) {
	if input.Name != nil {
		filter.Name = *input.Name
	}
	if input.Filter != nil {
		filter.Filter = model.JSONRaw(*input.Filter)
	}
	if input.View != nil {
		filter.View = model.JSONRaw(*input.View)
	}
	if input.Pinned != nil {
		filter.Pinned = *input.Pinned
	}
	if input.IsCompanyDefault != nil {
		filter.IsCompanyDefault = *input.IsCompanyDefault
	}
	filter.UpdatedAt = time.Now()
}

func (s *Service) SetPinned(ctx context.Context, id uuid.UUID, pinned bool) (*SavedFilter, error) {
	filter, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	if err := s.checkWriteAccess(ctx, filter, nil); err != nil {
		return nil, err
	}

	if filter.Pinned == pinned {
		return filter, nil
	}

	filter.Pinned = pinned
	filter.UpdatedAt = time.Now()

	if err := s.repo.Update(ctx, filter); err != nil {
		return nil, err
	}
	return filter, nil
}

func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	filter, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return err
	}

	if err := s.checkWriteAccess(ctx, filter, nil); err != nil {
		return err
	}

	return s.repo.Delete(ctx, id)
}

func (s *Service) List(ctx context.Context, entityType string) ([]*SavedFilterWithCount, error) {
	actor, err := middleware.GetActor(ctx)
	if err != nil || actor == nil || actor.Claims == nil {
		return nil, ErrAccessDenied
	}

	filters, err := s.repo.ListByUserAndEntity(ctx, actor.Claims.UserID, entityType)
	if err != nil {
		return nil, err
	}

	result := make([]*SavedFilterWithCount, len(filters))
	countFn := s.getCountFunc(entityType)

	for i, f := range filters {
		var count int64
		if countFn != nil {
			count, err = countFn(ctx, json.RawMessage(f.Filter))
			if err != nil {
				return nil, err
			}
		}
		result[i] = &SavedFilterWithCount{
			SavedFilter: f,
			Count:       count,
		}
	}

	return result, nil
}

func (s *Service) GetByID(ctx context.Context, id uuid.UUID) (*SavedFilterWithCount, error) {
	filter, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	if err := s.checkReadAccess(ctx, filter); err != nil {
		return nil, err
	}

	var count int64
	if countFn := s.getCountFunc(filter.Entity); countFn != nil {
		count, err = countFn(ctx, json.RawMessage(filter.Filter))
		if err != nil {
			return nil, err
		}
	}

	return &SavedFilterWithCount{
		SavedFilter: filter,
		Count:       count,
	}, nil
}

func (s *Service) runInTx(ctx context.Context, fn func(context.Context) error) error {
	if tm := s.repo.TM(); tm != nil {
		return tm.WithTransaction(ctx, fn)
	}
	return fn(ctx)
}

func (s *Service) checkReadAccess(ctx context.Context, filter *SavedFilter) error {
	actor, err := middleware.GetActor(ctx)
	if err != nil || actor == nil || actor.Claims == nil {
		return ErrAccessDenied
	}
	if filter.IsCompanyDefault {
		if actor.IsSuperAdmin() {
			return nil
		}
		companyID := actor.GetCompanyID()
		if companyID == nil || filter.CompanyID != *companyID {
			return ErrAccessDenied
		}
		return nil
	}
	if filter.UserID != actor.Claims.UserID {
		return ErrAccessDenied
	}
	return nil
}

func (s *Service) checkWriteAccess(ctx context.Context, filter *SavedFilter, requestedDefault *bool) error {
	actor, err := middleware.GetActor(ctx)
	if err != nil || actor == nil || actor.Claims == nil {
		return ErrAccessDenied
	}
	touchesCompanyDefault := filter.IsCompanyDefault || (requestedDefault != nil && *requestedDefault)
	if touchesCompanyDefault {
		if !isAdminActor(actor) {
			return response.NewForbidden(
				"savedfilter: admin role required to modify company default",
				"Only admins can modify a company default view",
			)
		}
		if !filter.IsCompanyDefault && filter.UserID != actor.Claims.UserID {
			return ErrAccessDenied
		}
		return nil
	}
	if filter.UserID != actor.Claims.UserID {
		return ErrAccessDenied
	}
	return nil
}

func isAdminActor(actor *consts.Actor) bool {
	return actor != nil && (actor.IsAdmin() || actor.IsSuperAdmin())
}
