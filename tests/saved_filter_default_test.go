package tests

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/savedfilter"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type noopConnPool struct{}

func (noopConnPool) PrepareContext(context.Context, string) (*sql.Stmt, error) { return nil, nil }
func (noopConnPool) ExecContext(context.Context, string, ...interface{}) (sql.Result, error) {
	return nil, nil
}
func (noopConnPool) QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error) {
	return nil, nil
}
func (noopConnPool) QueryRowContext(context.Context, string, ...interface{}) *sql.Row { return nil }

type dryRunTM struct {
	db *gorm.DB
}

func (m *dryRunTM) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}
func (m *dryRunTM) GetDB(ctx context.Context) *gorm.DB { return m.db.WithContext(ctx) }
func (m *dryRunTM) Publish(context.Context, string, string, uuid.UUID, interface{}, ...interface{}) error {
	return nil
}
func (m *dryRunTM) Event(string, string, uuid.UUID) *tmsdb.EventBuilder      { return nil }
func (m *dryRunTM) Filter(context.Context, interface{}) *tmsdb.FilterBuilder { return nil }

// TestSavedFilterClearCompanyDefaultSQL verifies that ClearCompanyDefault issues a
// tenant-scoped colliding-row DELETE before the tenant-scoped demotion UPDATE (DEV-5991 E2).
func TestSavedFilterClearCompanyDefaultSQL(t *testing.T) {
	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 noopConnPool{},
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		DryRun: true,
	})
	require.NoError(t, err)
	require.NoError(t, db.Use(&tmsdb.TenantScopePlugin{}))

	var statements []string
	recordSQL := func(tx *gorm.DB) {
		statements = append(statements, tx.Statement.SQL.String())
	}
	require.NoError(t, db.Callback().Delete().After("gorm:delete").Register("test:record_delete", recordSQL))
	require.NoError(t, db.Callback().Update().After("gorm:update").Register("test:record_update", recordSQL))

	companyID := uuid.New()
	actor := &consts.Actor{
		ID: uuid.New(),
		Claims: &consts.UserClaims{
			UserID:    uuid.New(),
			CompanyID: &companyID,
			Roles:     []string{enums.UserRoleAdmin.String()},
		},
	}
	ctx := context.WithValue(context.Background(), consts.ActorCtx, actor)

	repo := savedfilter.NewRepository(&dryRunTM{db: db})
	require.NoError(t, repo.ClearCompanyDefault(ctx, "planning_board"))

	require.Len(t, statements, 2, "expected colliding DELETE followed by demotion UPDATE")

	deleteSQL := statements[0]
	assert.True(t, strings.HasPrefix(deleteSQL, `DELETE FROM "saved_filters"`), "got: %s", deleteSQL)
	assert.Contains(t, deleteSQL, "EXISTS (")
	assert.Contains(t, deleteSQL, "p.user_id = saved_filters.user_id")
	assert.Contains(t, deleteSQL, "p.company_id = saved_filters.company_id")
	assert.Contains(t, deleteSQL, "p.entity = saved_filters.entity")
	assert.Contains(t, deleteSQL, "p.name = saved_filters.name")
	assert.Contains(t, deleteSQL, "p.is_company_default = FALSE")
	assert.Contains(t, deleteSQL, `"saved_filters".company_id =`)

	updateSQL := statements[1]
	assert.True(t, strings.HasPrefix(updateSQL, `UPDATE "saved_filters"`), "got: %s", updateSQL)
	assert.Contains(t, updateSQL, `"is_company_default"=`)
	assert.Contains(t, updateSQL, `"saved_filters".company_id =`)
}
