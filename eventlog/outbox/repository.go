package outbox

import (
	"context"

	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/TMS360/backend-pkg/tmsdb/model"
	"gorm.io/gorm/clause"
)

const StatusPending = "PENDING"

type Repository interface {
	// FetchPendingBatch locks and returns the next batch of events.
	FetchPendingBatch(ctx context.Context, limit int) ([]*model.OutboxEvent, error)
	// DeleteBatch removes processed events by ID.
	DeleteBatch(ctx context.Context, ids []string) error
}

// TopicFilteredRepository is an optional extension of Repository that skips
// pending rows belonging to topics currently in failure cooldown.
type TopicFilteredRepository interface {
	FetchPendingBatchExcludingTopics(ctx context.Context, limit int, excludeTopics []string) ([]*model.OutboxEvent, error)
}

type repo struct {
	tm tmsdb.TransactionManager
}

func NewOutboxEventRepository(tm tmsdb.TransactionManager) Repository {
	return &repo{tm}
}

// FetchPendingBatch locks and returns the next batch of events.
func (r *repo) FetchPendingBatch(ctx context.Context, limit int) ([]*model.OutboxEvent, error) {
	return r.FetchPendingBatchExcludingTopics(ctx, limit, nil)
}

// FetchPendingBatchExcludingTopics locks and returns the next batch of PENDING
// events, skipping any effective topic listed in excludeTopics.
func (r *repo) FetchPendingBatchExcludingTopics(ctx context.Context, limit int, excludeTopics []string) ([]*model.OutboxEvent, error) {
	var eventsList []*model.OutboxEvent

	q := r.tm.GetDB(ctx).
		Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
		Where("status = ?", StatusPending)
	if len(excludeTopics) > 0 {
		q = q.Where("COALESCE(NULLIF(topic, ''), entity_type) NOT IN ?", excludeTopics)
	}
	err := q.Order("created_at ASC").
		Limit(limit).
		Find(&eventsList).Error

	return eventsList, err
}

// DeleteBatch removes processed events by ID.
func (r *repo) DeleteBatch(ctx context.Context, ids []string) error {
	return r.tm.GetDB(ctx).
		Where("id IN ?", ids).
		Delete(&model.OutboxEvent{}).Error
}
