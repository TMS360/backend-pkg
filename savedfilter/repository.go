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
	// for the caller's tenant and entityType (DEV-5991).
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
	return r.TM().GetDB(ctx).
		Model(&SavedFilter{}).
		Where("entity = ? AND is_company_default = ?", entityType, true).
		Updates(map[string]any{
			"is_company_default": false,
			"updated_at":         time.Now(),
		}).Error
}
