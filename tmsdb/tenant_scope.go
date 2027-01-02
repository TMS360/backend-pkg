package tmsdb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/tmsdb/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// SuperAdminScopeMode controls how TenantScopePlugin handles a super admin
// whose sign-in carries a company_id (DEV-6432).
type SuperAdminScopeMode string

const (
	// SuperAdminScopeOff leaves super-admin queries unscoped without logging.
	SuperAdminScopeOff SuperAdminScopeMode = "off"
	// SuperAdminScopeAudit leaves super-admin queries unscoped and logs a
	// warning (service, table, operation; no values) when a query or write
	// touches rows belonging to another company than the sign-in company.
	SuperAdminScopeAudit SuperAdminScopeMode = "audit"
	// SuperAdminScopeEnforce scopes a super admin with a company_id in claims
	// to that company, unless the context carries WithAllCompanies.
	SuperAdminScopeEnforce SuperAdminScopeMode = "enforce"
)

// ParseSuperAdminScopeMode parses a configured mode string. Empty defaults to
// SuperAdminScopeAudit.
func ParseSuperAdminScopeMode(raw string) (SuperAdminScopeMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(SuperAdminScopeAudit):
		return SuperAdminScopeAudit, nil
	case string(SuperAdminScopeEnforce):
		return SuperAdminScopeEnforce, nil
	case string(SuperAdminScopeOff):
		return SuperAdminScopeOff, nil
	default:
		return "", fmt.Errorf("invalid super_admin_scope_mode %q: must be audit, enforce, or off", raw)
	}
}

type allCompaniesCtxKey struct{}
type skipScopeCtxKey struct{}

// WithAllCompanies marks ctx as intentionally operating across all companies
// for a super-admin caller (DEV-6432). It has no effect for non-super-admin
// actors, who remain strictly scoped to their own company.
func WithAllCompanies(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, allCompaniesCtxKey{}, true)
}

// IsAllCompanies reports whether ctx was explicitly marked with WithAllCompanies.
func IsAllCompanies(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(allCompaniesCtxKey{}).(bool)
	return v
}

func isSkipScope(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(skipScopeCtxKey{}).(bool)
	return v
}

// tenantConfig holds the cached interface flags and field indices for a model struct.
type tenantConfig struct {
	isScoped        bool
	isShared        bool
	companyIDIndex  []int
	companyIDIsPtr  bool
	hasCompanyField bool
	isSystemIndex   []int
	hasSystemField  bool
}

type scopeDecision int

const (
	// scopeGlobal runs the query with no company filter at all.
	scopeGlobal scopeDecision = iota
	// scopeCompany filters to one tenant.
	scopeCompany
	// scopeReject refuses the query: this actor should have had a tenant.
	scopeReject
)

const auditMetaKey = "tenant_scope:audit_meta"

type auditMeta struct {
	table     string
	operation string
	companyID uuid.UUID
	isShared  bool
	config    tenantConfig
	rawOnly   bool
}

// ErrMissingActor is returned when a tenant-scoped or shared-tenant query runs
// without an actor in context. Background jobs, consumers, and migrations that
// intentionally query across tenants must attach an explicit system actor via
// middleware.WithSystemActor (or middleware.WithCompanySystemActor for a single
// tenant).
var ErrMissingActor = errors.New("tenant_plugin: missing actor in context")

// decideScope answers which tenant an actor may see.
//
// The interesting case is the system actor, because it is two different callers
// wearing one name:
//
//   - A cross-tenant sweep — a poller, the outbox relay, a seeder — built by
//     WithSystemActor. It carries no JWT and therefore no claims, and it has to
//     stay global or it reads nothing at all.
//   - One service answering an RPC on behalf of ONE tenant. The internal-token
//     interceptor puts that tenant in claims from x-company-id, and it is the
//     only tenant those rows may come from.
//
// A super admin without a company in claims always stays global. A super admin
// with a company in claims stays global in audit/off modes or when allCompanies
// is true, and is scoped to that company in enforce mode.
func decideScope(actor *consts.Actor, mode SuperAdminScopeMode, allCompanies bool) (scopeDecision, uuid.UUID) {
	if actor == nil {
		return scopeReject, uuid.Nil
	}

	hasCompany := actor.Claims != nil && actor.Claims.CompanyID != nil

	if actor.IsSuperAdmin() {
		if !hasCompany || allCompanies || mode != SuperAdminScopeEnforce {
			return scopeGlobal, uuid.Nil
		}
		return scopeCompany, *actor.Claims.CompanyID
	}

	if actor.IsSystem {
		if !hasCompany {
			return scopeGlobal, uuid.Nil
		}
		return scopeCompany, *actor.Claims.CompanyID
	}

	if !hasCompany {
		return scopeReject, uuid.Nil
	}
	return scopeCompany, *actor.Claims.CompanyID
}

// TenantScopePlugin enforces tenant isolation on all database queries.
type TenantScopePlugin struct {
	// ServiceName is logged in super-admin cross-company audit entries.
	ServiceName string
	// SuperAdminScopeMode controls super-admin handling when claims carry a company_id.
	// Empty defaults to SuperAdminScopeAudit.
	SuperAdminScopeMode SuperAdminScopeMode
	// Logger overrides slog.Default() for audit logs.
	Logger *slog.Logger

	// typeCache prevents running expensive reflection on every query.
	// Key: reflect.Type, Value: tenantConfig
	typeCache sync.Map
}

func (t *TenantScopePlugin) Name() string {
	return "TenantScopePlugin"
}

func (t *TenantScopePlugin) mode() SuperAdminScopeMode {
	if t.SuperAdminScopeMode == "" {
		return SuperAdminScopeAudit
	}
	return t.SuperAdminScopeMode
}

func (t *TenantScopePlugin) logger() *slog.Logger {
	if t.Logger != nil {
		return t.Logger
	}
	return slog.Default()
}

// Initialize registers the plugin with GORM.
func (t *TenantScopePlugin) Initialize(db *gorm.DB) error {
	db.Callback().Query().Before("gorm:query").Register("tenant:query", t.addTenantConditionQuery)
	db.Callback().Query().After("gorm:query").Register("tenant:audit_query", t.auditAfterQuery)
	db.Callback().Row().Before("gorm:row").Register("tenant:row", t.addTenantConditionRow)
	db.Callback().Raw().Before("gorm:raw").Register("tenant:raw", t.addTenantConditionRaw)
	db.Callback().Raw().After("gorm:raw").Register("tenant:audit_raw", t.auditAfterQuery)

	db.Callback().Update().Before("gorm:update").Register("tenant:update", t.addTenantConditionUpdate)
	db.Callback().Delete().Before("gorm:delete").Register("tenant:delete", t.addTenantConditionDelete)
	return nil
}

func (t *TenantScopePlugin) addTenantConditionQuery(db *gorm.DB) {
	t.applyScope(db, true, "query", false)
}

func (t *TenantScopePlugin) addTenantConditionRow(db *gorm.DB) {
	t.applyScope(db, true, "query", true)
}

func (t *TenantScopePlugin) addTenantConditionRaw(db *gorm.DB) {
	t.applyScope(db, true, "query", false)
}

func (t *TenantScopePlugin) addTenantConditionUpdate(db *gorm.DB) {
	t.applyScope(db, false, "update", true)
}

func (t *TenantScopePlugin) addTenantConditionDelete(db *gorm.DB) {
	t.applyScope(db, false, "delete", true)
}

// applyScope adds tenant filtering conditions to the DB query, or sets up
// super-admin cross-company audit logging when in audit mode.
func (t *TenantScopePlugin) applyScope(db *gorm.DB, isRead bool, operation string, probeBefore bool) {
	if db.Statement.Context != nil && isSkipScope(db.Statement.Context) {
		return
	}

	// 1. Respect GORM's .Unscoped()
	if db.Statement.Unscoped {
		return
	}

	// 2. Determine target type (Prioritize Model for aggregations, fallback to Dest)
	var targetType reflect.Type
	if db.Statement.Model != nil {
		targetType = reflect.TypeOf(db.Statement.Model)
	} else if db.Statement.Dest != nil {
		targetType = reflect.TypeOf(db.Statement.Dest)
	} else {
		return // Nothing to evaluate
	}

	// 3. FAST PATH: Check the Cache (Zero memory allocation)
	var config tenantConfig
	if cached, ok := t.typeCache.Load(targetType); ok {
		config = cached.(tenantConfig)
	} else {
		// SLOW PATH: First time seeing this type. Evaluate and cache.
		config = t.evaluateType(targetType)
		t.typeCache.Store(targetType, config)
	}

	// If the model doesn't implement either interface, exit cleanly (e.g., global admin tables)
	if !config.isScoped && !config.isShared {
		return
	}

	// 4. Actor Verification
	var actor *consts.Actor
	ctx := db.Statement.Context
	if ctx != nil {
		actor, _ = middleware.GetActor(ctx)
	}
	if actor == nil {
		db.AddError(ErrMissingActor)
		return
	}

	mode := t.mode()
	allCompanies := IsAllCompanies(ctx)
	decision, companyID := decideScope(actor, mode, allCompanies)
	switch decision {
	case scopeGlobal:
		// In audit mode, observe super-admin queries/writes that carry a sign-in
		// company and are not explicitly marked WithAllCompanies.
		if mode == SuperAdminScopeAudit && actor.IsSuperAdmin() && !allCompanies && actor.Claims != nil && actor.Claims.CompanyID != nil {
			tableName := resolveTableName(db)
			if tableName == "" {
				return
			}
			meta := auditMeta{
				table:     tableName,
				operation: operation,
				companyID: *actor.Claims.CompanyID,
				isShared:  config.isShared,
				config:    config,
				rawOnly:   db.Statement.SQL.Len() > 0,
			}
			if probeBefore {
				if !db.DryRun && t.probeCrossCompany(db, meta) {
					t.logCrossCompany(ctx, meta.table, meta.operation)
				}
			} else {
				db.InstanceSet(auditMetaKey, meta)
			}
		}
		return
	case scopeReject:
		db.AddError(errors.New("tenant_plugin: non-admin actor missing company_id"))
		return
	}

	// 5. Safely Resolve Table Name
	tableName := resolveTableName(db)
	if tableName == "" {
		return // Safety fallback: cannot determine table
	}

	// 6. Apply Security Clause
	quotedTable := db.Statement.Quote(tableName)

	if isRead && config.isShared {
		// READ on a Shared table: User sees their company records OR system records
		db.Where(fmt.Sprintf("(%s.company_id = ? OR %s.is_system = ?)", quotedTable, quotedTable), companyID, true)
	} else {
		// WRITE on a Shared table, OR ANY operation on a strict Tenant table
		db.Where(fmt.Sprintf("%s.company_id = ?", quotedTable), companyID)
	}
}

// auditAfterQuery checks the result of a super-admin read in audit mode.
// For normal users and non-audit queries, InstanceGet misses immediately with
// zero allocations and zero extra queries.
func (t *TenantScopePlugin) auditAfterQuery(db *gorm.DB) {
	rawMeta, ok := db.InstanceGet(auditMetaKey)
	if !ok {
		return
	}
	db.Statement.Settings.Delete(auditMetaKey)

	if db.Error != nil || db.DryRun {
		return
	}

	meta, ok := rawMeta.(auditMeta)
	if !ok {
		return
	}

	if inspected, touched := inspectDestCrossCompany(db.Statement.Dest, meta); inspected {
		if touched {
			t.logCrossCompany(db.Statement.Context, meta.table, meta.operation)
		}
		return
	}

	// Dest had no company_id field (e.g. Count, Pluck, custom DTO).
	// Probe with SELECT 1 ... LIMIT 1 unless this was a raw SQL statement.
	if !meta.rawOnly && t.probeCrossCompany(db, meta) {
		t.logCrossCompany(db.Statement.Context, meta.table, meta.operation)
	}
}

// inspectDestCrossCompany inspects the scanned GORM Dest in memory without
// issuing any extra DB query. Returns (true, touched) when Dest is a struct or
// slice of structs carrying a company_id field; returns (false, false) when
// Dest does not expose company_id (e.g. scalar Count, Pluck, DTO).
func inspectDestCrossCompany(dest interface{}, meta auditMeta) (inspected bool, touched bool) {
	if dest == nil || !meta.config.hasCompanyField {
		return false, false
	}

	v := reflect.ValueOf(dest)
	for v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return false, false
		}
		v = v.Elem()
	}

	switch v.Kind() {
	case reflect.Struct:
		return checkStructRow(v, meta)
	case reflect.Slice, reflect.Array:
		elemType := v.Type().Elem()
		for elemType.Kind() == reflect.Ptr {
			elemType = elemType.Elem()
		}
		if elemType.Kind() != reflect.Struct {
			return false, false
		}
		// Verify Dest's element type actually has the expected company_id field.
		if !matchesCompanyField(elemType, meta.config) {
			return false, false
		}
		for i := 0; i < v.Len(); i++ {
			elem := v.Index(i)
			for elem.Kind() == reflect.Ptr {
				if elem.IsNil() {
					break
				}
				elem = elem.Elem()
			}
			if elem.Kind() != reflect.Struct {
				continue
			}
			if _, cross := checkStructRow(elem, meta); cross {
				return true, true
			}
		}
		return true, false
	default:
		return false, false
	}
}

func matchesCompanyField(structType reflect.Type, cfg tenantConfig) bool {
	if !cfg.hasCompanyField || len(cfg.companyIDIndex) == 0 {
		return false
	}
	f, ok := fieldByIndexSafe(structType, cfg.companyIDIndex)
	if !ok {
		return false
	}
	if cfg.companyIDIsPtr {
		return f.Type == reflect.TypeOf((*uuid.UUID)(nil))
	}
	return f.Type == reflect.TypeOf(uuid.UUID{})
}

func fieldByIndexSafe(t reflect.Type, index []int) (reflect.StructField, bool) {
	var f reflect.StructField
	cur := t
	for _, idx := range index {
		if cur.Kind() != reflect.Struct || idx < 0 || idx >= cur.NumField() {
			return reflect.StructField{}, false
		}
		f = cur.Field(idx)
		cur = f.Type
	}
	return f, true
}

func checkStructRow(v reflect.Value, meta auditMeta) (inspected bool, touched bool) {
	if !matchesCompanyField(v.Type(), meta.config) {
		return false, false
	}

	if meta.isShared && meta.config.hasSystemField {
		sysVal := v.FieldByIndex(meta.config.isSystemIndex)
		if sysVal.Kind() == reflect.Bool && sysVal.Bool() {
			// System records are readable by any company on TenantShared tables.
			return true, false
		}
	}

	cidVal := v.FieldByIndex(meta.config.companyIDIndex)
	var rowCompanyID uuid.UUID
	if meta.config.companyIDIsPtr {
		if cidVal.IsNil() {
			return true, false
		}
		rowCompanyID = cidVal.Elem().Interface().(uuid.UUID)
	} else {
		rowCompanyID = cidVal.Interface().(uuid.UUID)
		if rowCompanyID == uuid.Nil {
			// Column was not selected or zero-valued; avoid false positive.
			return true, false
		}
	}

	return true, rowCompanyID != meta.companyID
}

// probeCrossCompany checks whether the current query/write would touch at least
// one row belonging to a company other than meta.companyID. It runs on a clean
// session sharing ConnPool (so active transactions are respected) and never
// modifies or fails the caller's statement.
func (t *TenantScopePlugin) probeCrossCompany(db *gorm.DB, meta auditMeta) bool {
	ctx := db.Statement.Context
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx := context.WithValue(ctx, skipScopeCtxKey{}, true)

	probeDB := db.Session(&gorm.Session{
		NewDB:                  true,
		SkipHooks:              true,
		SkipDefaultTransaction: true,
		Context:                probeCtx,
		Logger:                 logger.Discard,
	})

	quotedTable := db.Statement.Quote(meta.table)
	tx := probeDB.Table(meta.table).Select("1")

	for _, j := range db.Statement.Joins {
		tx = tx.Joins(j.Name, j.Conds...)
	}

	hasFilter := false
	if wc, ok := db.Statement.Clauses["WHERE"]; ok && wc.Expression != nil {
		if where, ok := wc.Expression.(clause.Where); ok && len(where.Exprs) > 0 {
			exprs := make([]clause.Expression, len(where.Exprs))
			copy(exprs, where.Exprs)
			tx = tx.Clauses(clause.Where{Exprs: exprs})
			hasFilter = true
		}
	}

	if db.Statement.Schema == nil {
		if db.Statement.Model != nil {
			_ = db.Statement.Parse(db.Statement.Model)
		} else if db.Statement.Dest != nil {
			_ = db.Statement.Parse(db.Statement.Dest)
		}
	}

	if pkConds := extractPrimaryKeyConds(db, quotedTable); len(pkConds) > 0 {
		for _, cond := range pkConds {
			tx = tx.Where(cond.sql, cond.val)
		}
		hasFilter = true
	}

	// For writes without WHERE or PK, GORM will reject with ErrMissingWhereClause
	// unless AllowGlobalUpdate is set; avoid a misleading table-wide probe.
	if meta.operation != "query" && !hasFilter && !db.AllowGlobalUpdate {
		return false
	}

	// Respect soft-delete so already-deleted rows of another company do not trigger
	// false positives on normal queries/updates/deletes.
	if db.Statement.Schema != nil && !db.Statement.Unscoped {
		if df := db.Statement.Schema.LookUpField("deleted_at"); df != nil {
			tx = tx.Where(fmt.Sprintf("%s.%s IS NULL", quotedTable, db.Statement.Quote(df.DBName)))
		}
	}

	if meta.operation == "query" && meta.isShared {
		tx = tx.Where(fmt.Sprintf("(%s.company_id IS DISTINCT FROM ? AND %s.is_system IS NOT TRUE)", quotedTable, quotedTable), meta.companyID)
	} else {
		tx = tx.Where(fmt.Sprintf("%s.company_id IS DISTINCT FROM ?", quotedTable), meta.companyID)
	}

	var found int
	if err := tx.Limit(1).Scan(&found).Error; err != nil {
		return false
	}
	return found == 1
}

type pkCond struct {
	sql string
	val interface{}
}

func extractPrimaryKeyConds(db *gorm.DB, quotedTable string) []pkCond {
	schema := db.Statement.Schema
	if schema == nil || len(schema.PrimaryFields) == 0 {
		return nil
	}

	var conds []pkCond
	seen := make(map[string]struct{}, len(schema.PrimaryFields))
	ctx := db.Statement.Context
	if ctx == nil {
		ctx = context.Background()
	}

	for _, src := range []interface{}{db.Statement.Model, db.Statement.Dest} {
		if src == nil {
			continue
		}
		rv := reflect.ValueOf(src)
		for rv.Kind() == reflect.Ptr {
			if rv.IsNil() {
				break
			}
			rv = rv.Elem()
		}
		if rv.Kind() != reflect.Struct {
			continue
		}
		for _, pf := range schema.PrimaryFields {
			if _, ok := seen[pf.DBName]; ok {
				continue
			}
			if val, isZero := pf.ValueOf(ctx, rv); !isZero {
				seen[pf.DBName] = struct{}{}
				conds = append(conds, pkCond{
					sql: fmt.Sprintf("%s.%s = ?", quotedTable, db.Statement.Quote(pf.DBName)),
					val: val,
				})
			}
		}
	}
	return conds
}

func (t *TenantScopePlugin) logCrossCompany(ctx context.Context, table, operation string) {
	if ctx == nil {
		ctx = context.Background()
	}
	t.logger().WarnContext(ctx, "tenant_scope: super admin touched cross-company rows",
		slog.String("service", t.ServiceName),
		slog.String("table", table),
		slog.String("operation", operation),
	)
}

func resolveTableName(db *gorm.DB) string {
	tableName := db.Statement.Table
	if tableName == "" {
		if db.Statement.Model != nil {
			_ = db.Statement.Parse(db.Statement.Model)
		} else if db.Statement.Dest != nil {
			_ = db.Statement.Parse(db.Statement.Dest)
		}
		if db.Statement.Schema != nil {
			tableName = db.Statement.Schema.Table
		}
	}
	return tableName
}

// evaluateType unwraps pointers/slices and checks for tenant interfaces and
// caches the CompanyID / IsSystem struct field indices.
func (t *TenantScopePlugin) evaluateType(typ reflect.Type) tenantConfig {
	// Unwrap pointers, arrays, and slices to get the base struct
	for typ.Kind() == reflect.Ptr || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
		typ = typ.Elem()
	}

	if typ.Kind() != reflect.Struct {
		return tenantConfig{isScoped: false, isShared: false}
	}

	// Create a single pointer instance to check pointer-receiver interfaces
	modelPtr := reflect.New(typ).Interface()

	_, isScoped := modelPtr.(model.TenantScoped)
	_, isShared := modelPtr.(model.TenantShared)

	cfg := tenantConfig{
		isScoped: isScoped,
		isShared: isShared,
	}

	if isScoped || isShared {
		if f, ok := typ.FieldByName("CompanyID"); ok {
			if f.Type == reflect.TypeOf(uuid.UUID{}) {
				cfg.companyIDIndex = f.Index
				cfg.hasCompanyField = true
			} else if f.Type == reflect.TypeOf((*uuid.UUID)(nil)) {
				cfg.companyIDIndex = f.Index
				cfg.companyIDIsPtr = true
				cfg.hasCompanyField = true
			}
		}
		if isShared {
			if f, ok := typ.FieldByName("IsSystem"); ok && f.Type.Kind() == reflect.Bool {
				cfg.isSystemIndex = f.Index
				cfg.hasSystemField = true
			}
		}
	}

	return cfg
}
