package tests

import (
	"context"
	"testing"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/TMS360/backend-pkg/tmsdb/model"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type testScopedRecord struct {
	ID uuid.UUID `gorm:"type:uuid;primaryKey"`
	model.CompanyBase
}

func (testScopedRecord) TableName() string { return "test_scoped_records" }

type testSharedRecord struct {
	ID uuid.UUID `gorm:"type:uuid;primaryKey"`
	model.SharedTenantBase
}

func (testSharedRecord) TableName() string { return "test_shared_records" }

type testGlobalRecord struct {
	ID uuid.UUID `gorm:"type:uuid;primaryKey"`
}

func (testGlobalRecord) TableName() string { return "test_global_records" }

func newTenantScopeDryRunDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 noopConnPool{},
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		DryRun: true,
	})
	require.NoError(t, err)
	require.NoError(t, db.Use(&tmsdb.TenantScopePlugin{}))
	return db
}

func TestTenantScopePlugin_MissingActorFailsClosed(t *testing.T) {
	db := newTenantScopeDryRunDB(t)
	bg := context.Background()

	t.Run("tenant-scoped read without actor fails with ErrMissingActor", func(t *testing.T) {
		var rows []testScopedRecord
		err := db.WithContext(bg).Find(&rows).Error
		require.Error(t, err)
		assert.ErrorIs(t, err, tmsdb.ErrMissingActor)
	})

	t.Run("shared-tenant read without actor fails with ErrMissingActor", func(t *testing.T) {
		var rows []testSharedRecord
		err := db.WithContext(bg).Find(&rows).Error
		require.Error(t, err)
		assert.ErrorIs(t, err, tmsdb.ErrMissingActor)
	})

	t.Run("tenant-scoped update without actor fails with ErrMissingActor", func(t *testing.T) {
		err := db.WithContext(bg).Model(&testScopedRecord{}).Where("id = ?", uuid.New()).Update("company_id", uuid.New()).Error
		require.Error(t, err)
		assert.ErrorIs(t, err, tmsdb.ErrMissingActor)
	})

	t.Run("tenant-scoped delete without actor fails with ErrMissingActor", func(t *testing.T) {
		err := db.WithContext(bg).Where("id = ?", uuid.New()).Delete(&testScopedRecord{}).Error
		require.Error(t, err)
		assert.ErrorIs(t, err, tmsdb.ErrMissingActor)
	})

	t.Run("non-tenant model read without actor still succeeds", func(t *testing.T) {
		var rows []testGlobalRecord
		tx := db.WithContext(bg).Find(&rows)
		require.NoError(t, tx.Error)
		assert.NotContains(t, tx.Statement.SQL.String(), "company_id")
	})

	t.Run("explicit system actor reads across companies without company_id filter", func(t *testing.T) {
		var rows []testScopedRecord
		ctx := middleware.WithSystemActor(bg)
		tx := db.WithContext(ctx).Find(&rows)
		require.NoError(t, tx.Error)
		assert.NotContains(t, tx.Statement.SQL.String(), "company_id")
	})

	t.Run("company system actor scopes read to that company", func(t *testing.T) {
		var rows []testScopedRecord
		companyID := uuid.New()
		ctx := middleware.WithCompanySystemActor(bg, companyID)
		tx := db.WithContext(ctx).Find(&rows)
		require.NoError(t, tx.Error)
		assert.Contains(t, tx.Statement.SQL.String(), `"test_scoped_records".company_id =`)
	})

	t.Run("signed-in user scopes read to their company", func(t *testing.T) {
		var rows []testScopedRecord
		companyID := uuid.New()
		ctx := middleware.WithActor(bg, &consts.Actor{
			ID:     uuid.New(),
			Claims: &consts.UserClaims{CompanyID: &companyID},
		})
		tx := db.WithContext(ctx).Find(&rows)
		require.NoError(t, tx.Error)
		assert.Contains(t, tx.Statement.SQL.String(), `"test_scoped_records".company_id =`)
	})

	t.Run("unscoped query without actor remains allowed", func(t *testing.T) {
		var rows []testScopedRecord
		tx := db.WithContext(bg).Unscoped().Find(&rows)
		require.NoError(t, tx.Error)
		assert.NotContains(t, tx.Statement.SQL.String(), "company_id")
	})
}
