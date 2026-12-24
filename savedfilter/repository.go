package savedfilter

import (
	"context"
	"time"

	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/google/uuid"
)

type Repository interface {
	tmsdb.BaseRepository[SavedFilter]
	ListByUserAndEntity(ctx context.Context, userID uuid.UUID, entityType string) ([]*SavedFilter, error)
	CountByUserAndEntity(ctx context.Context, userID uuid.UUID, entityType string) (int64, error)
	// ClearCompanyDefault unsets is_company_default on any existing company default
	// for the caller's tenant and entityType, deleting a prior default instead if
	// demoting it would collide with the same user's personal view (DEV-5991).
	ClearCompanyDefault(ctx context.Context, entityType string) error
}

type repository struct {
	tmsdb.BaseRepository[SavedFilter]
}

func NewRepository(tm tmsdb.TransactionManager) Repository {
	return &repository{
		BaseRepository: tmsdb.NewBaseRepository[SavedFilter](tm),
	}
}

func (r *repository) ListByUserAndEntity(ctx context.Context, userID uuid.UUID, entityType string) ([]*SavedFilter, error) {
	var filters []*SavedFilter
	err := r.TM().GetDB(ctx).
		Where("entity = ? AND (user_id = ? OR is_company_default = ?)", entityType, userID, true).
		Order("is_company_default DESC, pinned DESC, created_at DESC").
		Find(&filters).Error
	if err != nil {
		return nil, err
	}
	return filters, nil
}

func (r *repository) CountByUserAndEntity(ctx context.Context, userID uuid.UUID, entityType string) (int64, error) {
	var count int64
	err := r.TM().GetDB(ctx).
		Model(&SavedFilter{}).
		Where("user_id = ? AND entity = ? AND is_company_default = ?", userID, entityType, false).
		Count(&count).Error
	return count, err
}

func (r *repository) ClearCompanyDefault(ctx context.Context, entityType string) error {
	// Delete any prior company default that would violate uq_saved_filter_name_personal
	// when demoted because its owner already has a personal view with the same name (DEV-5991).
	if err := r.TM().GetDB(ctx).
		Where("entity = ? AND is_company_default = ?", entityType, true).
		Where(`EXISTS (
			SELECT 1 FROM saved_filters p
			WHERE p.user_id = saved_filters.user_id
			  AND p.company_id = saved_filters.company_id
			  AND p.entity = saved_filters.entity
			  AND p.name = saved_filters.name
			  AND p.is_company_default = FALSE
		)`).
		Delete(&SavedFilter{}).Error; err != nil {
		return err
	}

	return r.TM().GetDB(ctx).
		Model(&SavedFilter{}).
		Where("entity = ? AND is_company_default = ?", entityType, true).
		Updates(map[string]any{
			"is_company_default": false,
			"updated_at":         time.Now(),
		}).Error
}
