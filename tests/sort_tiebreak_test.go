package tests

import (
	"context"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type singlePKRow struct {
	ID        string    `gorm:"primaryKey;column:id"`
	Status    string    `gorm:"column:status"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func (singlePKRow) TableName() string { return "statements" }

type compositePKRow struct {
	TenantID string `gorm:"primaryKey;column:tenant_id"`
	ItemID   string `gorm:"primaryKey;column:item_id"`
}

func (compositePKRow) TableName() string { return "tenant_items" }

type noPKRow struct {
	Code string `gorm:"column:code"`
}

func (noPKRow) TableName() string { return "audit_rows" }

func dryRunFilterForModel(t *testing.T, model interface{}) *tmsdb.FilterBuilder {
	t.Helper()

	db, err := gorm.Open(
		postgres.New(postgres.Config{
			DSN:                  "host=127.0.0.1 port=1 user=dryrun dbname=dryrun sslmode=disable",
			PreferSimpleProtocol: true,
		}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, Logger: logger.Discard},
	)
	require.NoError(t, err)

	return tmsdb.NewGormTransactionManager(db, "pkg-test").Filter(context.Background(), model)
}

func renderModelSQL(t *testing.T, fb *tmsdb.FilterBuilder, dest interface{}) string {
	t.Helper()
	return fb.DB().Find(dest).Statement.SQL.String()
}

func TestApplySort_AppendsQualifiedPKTiebreak(t *testing.T) {
	allowed := map[string]string{
		"status":    "status",
		"createdAt": "created_at",
		"id":        "id",
	}

	t.Run("default order gets qualified primary key tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &singlePKRow{})
		fb.ApplySort(nil, allowed)

		sql := renderModelSQL(t, fb, &[]singlePKRow{})
		assert.Contains(t, sql, "ORDER BY created_at DESC,statements.id DESC")
	})

	t.Run("client sort gets qualified primary key tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &singlePKRow{})
		fb.ApplySort([]*tmsdb.SortInput{{Field: "status", Order: tmsdb.SortOrderAsc}}, allowed)

		sql := renderModelSQL(t, fb, &[]singlePKRow{})
		assert.Contains(t, sql, "ORDER BY status ASC,statements.id DESC")
	})

	t.Run("join query still uses unambiguous table-qualified primary key", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &singlePKRow{})
		fb.DB().Joins("LEFT JOIN batches b ON b.id = statements.batch_id")
		fb.ApplySort([]*tmsdb.SortInput{{Field: "status", Order: tmsdb.SortOrderAsc}}, allowed)

		sql := renderModelSQL(t, fb, &[]singlePKRow{})
		assert.Contains(t, sql, "ORDER BY status ASC,statements.id DESC")
	})

	t.Run("explicit id sort does not duplicate tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &singlePKRow{})
		fb.ApplySort([]*tmsdb.SortInput{{Field: "id", Order: tmsdb.SortOrderAsc}}, allowed)

		sql := renderModelSQL(t, fb, &[]singlePKRow{})
		assert.Contains(t, sql, "ORDER BY id ASC")
		assert.NotContains(t, sql, "statements.id DESC")
	})

	t.Run("default order already ending on id does not duplicate tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &singlePKRow{})
		fb.SetDefaultOrder("created_at DESC, id DESC").ApplySort(nil, allowed)

		sql := renderModelSQL(t, fb, &[]singlePKRow{})
		assert.Contains(t, sql, "ORDER BY created_at DESC, id DESC")
		assert.NotContains(t, sql, "statements.id DESC")
	})
}

func TestApplySort_SkipsTiebreakOnGroupAndDistinct(t *testing.T) {
	allowed := map[string]string{
		"status":    "status",
		"createdAt": "created_at",
	}

	t.Run("GROUP BY skips tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &singlePKRow{})
		fb.DB().Select("status, count(*)").Group("status")
		fb.ApplySort([]*tmsdb.SortInput{{Field: "status", Order: tmsdb.SortOrderAsc}}, allowed)

		sql := renderModelSQL(t, fb, &[]singlePKRow{})
		assert.Contains(t, sql, "ORDER BY status ASC")
		assert.NotContains(t, sql, "statements.id DESC")
	})

	t.Run("Distinct() skips tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &singlePKRow{})
		fb.DB().Distinct("status")
		fb.ApplySort([]*tmsdb.SortInput{{Field: "status", Order: tmsdb.SortOrderAsc}}, allowed)

		sql := renderModelSQL(t, fb, &[]singlePKRow{})
		assert.Contains(t, sql, "ORDER BY status ASC")
		assert.NotContains(t, sql, "statements.id DESC")
	})

	t.Run("Select DISTINCT skips tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &singlePKRow{})
		fb.DB().Select("DISTINCT status")
		fb.ApplySort([]*tmsdb.SortInput{{Field: "status", Order: tmsdb.SortOrderAsc}}, allowed)

		sql := renderModelSQL(t, fb, &[]singlePKRow{})
		assert.Contains(t, sql, "ORDER BY status ASC")
		assert.NotContains(t, sql, "statements.id DESC")
	})
}

func TestApplySort_SkipsTiebreakOnNonSinglePKOrAliasedTable(t *testing.T) {
	allowed := map[string]string{
		"status":    "status",
		"createdAt": "created_at",
	}

	t.Run("composite primary key skips tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &compositePKRow{})
		fb.ApplySort(nil, allowed)

		sql := renderModelSQL(t, fb, &[]compositePKRow{})
		assert.Contains(t, sql, "ORDER BY created_at DESC")
		assert.NotContains(t, sql, "tenant_items.")
	})

	t.Run("model without primary key skips tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &noPKRow{})
		fb.ApplySort(nil, allowed)

		sql := renderModelSQL(t, fb, &[]noPKRow{})
		assert.Contains(t, sql, "ORDER BY created_at DESC")
		assert.NotContains(t, sql, "audit_rows.")
	})

	t.Run("aliased Table override skips tiebreak", func(t *testing.T) {
		fb := dryRunFilterForModel(t, &singlePKRow{})
		fb.DB().Table("statements AS s")
		fb.ApplySort([]*tmsdb.SortInput{{Field: "status", Order: tmsdb.SortOrderAsc}}, allowed)

		sql := renderModelSQL(t, fb, &[]singlePKRow{})
		assert.Contains(t, sql, "ORDER BY status ASC")
		assert.NotContains(t, sql, "statements.id DESC")
	})
}
