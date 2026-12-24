package tmsdb

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/TMS360/backend-pkg/middleware"
	"gorm.io/gorm"
)

// ============================================================================
// ENUMS
// ============================================================================

type QueryMode string

const (
	QueryModeDefault     QueryMode = "default"
	QueryModeInsensitive QueryMode = "insensitive"
)

type SortOrder string

const (
	SortOrderAsc  SortOrder = "asc"
	SortOrderDesc SortOrder = "desc"
)

// ============================================================================
// FILTER TYPES
// ============================================================================

type StringFilter struct {
	Equals     *string   `json:"equals,omitempty"`
	Not        *string   `json:"not,omitempty"`
	In         []string  `json:"in,omitempty"`
	NotIn      []string  `json:"notIn,omitempty"`
	Contains   *string   `json:"contains,omitempty"`
	StartsWith *string   `json:"startsWith,omitempty"`
	EndsWith   *string   `json:"endsWith,omitempty"`
	Like       *string   `json:"like,omitempty"`
	Regex      *string   `json:"regex,omitempty"`
	Mode       QueryMode `json:"mode,omitempty"`
	IsNull     *bool     `json:"isNull,omitempty"`
}

type IntFilter struct {
	Equals *int  `json:"equals,omitempty"`
	Not    *int  `json:"not,omitempty"`
	In     []int `json:"in,omitempty"`
	NotIn  []int `json:"notIn,omitempty"`
	Lt     *int  `json:"lt,omitempty"`
	Lte    *int  `json:"lte,omitempty"`
	Gt     *int  `json:"gt,omitempty"`
	Gte    *int  `json:"gte,omitempty"`
	IsNull *bool `json:"isNull,omitempty"`
}

type FloatFilter struct {
	Equals *float64  `json:"equals,omitempty"`
	Not    *float64  `json:"not,omitempty"`
	In     []float64 `json:"in,omitempty"`
	NotIn  []float64 `json:"notIn,omitempty"`
	Lt     *float64  `json:"lt,omitempty"`
	Lte    *float64  `json:"lte,omitempty"`
	Gt     *float64  `json:"gt,omitempty"`
	Gte    *float64  `json:"gte,omitempty"`
	IsNull *bool     `json:"isNull,omitempty"`
}

type BoolFilter struct {
	Equals *bool `json:"equals,omitempty"`
	IsNull *bool `json:"isNull,omitempty"`
}

type DateTimeFilter struct {
	Equals *time.Time  `json:"equals,omitempty"`
	Not    *time.Time  `json:"not,omitempty"`
	In     []time.Time `json:"in,omitempty"`
	NotIn  []time.Time `json:"notIn,omitempty"`
	Lt     *time.Time  `json:"lt,omitempty"`
	Lte    *time.Time  `json:"lte,omitempty"`
	Gt     *time.Time  `json:"gt,omitempty"`
	Gte    *time.Time  `json:"gte,omitempty"`
	IsNull *bool       `json:"isNull,omitempty"`
}

type IDFilter struct {
	Equals *string  `json:"equals,omitempty"`
	Not    *string  `json:"not,omitempty"`
	In     []string `json:"in,omitempty"`
	NotIn  []string `json:"notIn,omitempty"`
	IsNull *bool    `json:"isNull,omitempty"`
}

type UUIDFilter = IDFilter

type JSONFilter struct {
	Equals      any      `json:"equals,omitempty"`
	Contains    any      `json:"contains,omitempty"`
	ContainedBy any      `json:"containedBy,omitempty"`
	HasKey      *string  `json:"hasKey,omitempty"`
	HasKeys     []string `json:"hasKeys,omitempty"`
	HasAnyKey   []string `json:"hasAnyKey,omitempty"`
	IsNull      *bool    `json:"isNull,omitempty"`
}

// ============================================================================
// PAGINATION
// ============================================================================

// DefaultLimit is the page size a list serves when the caller states no page
// size of its own.
const DefaultLimit = 20

type PaginationInput struct {
	Page  int32 `json:"page"`
	Limit int32 `json:"limit"`
}

func (p *PaginationInput) GetOffset() int {
	if p == nil || p.Page <= 1 {
		return 0
	}
	return int(p.Page-1) * p.GetLimit()
}

// isUnset reports whether the input states no preference at all: no pagination
// object, or the wholly zero-value struct. GraphQL cannot produce the second
// shape (PaginationInput declares both `page` and `limit` non-null), so it only
// ever reaches here from Go call sites that pass an empty input to mean "just
// give me a first page".
func (p *PaginationInput) isUnset() bool {
	return p == nil || (p.Page == 0 && p.Limit == 0)
}

// GetLimit resolves the page size to serve.
//
// DEV-903: `limit: 0` is an answer, not a missing value. It asks for an empty
// page — zero rows, totals still counted — and must not be folded back into
// DefaultLimit, or a caller that wanted just the count silently receives twenty
// rows and believes that is the list. The explicit "use the default" sentinel
// is a negative limit.
func (p *PaginationInput) GetLimit() int {
	if p.isUnset() || p.Limit < 0 {
		return DefaultLimit
	}
	return int(p.Limit)
}

func (p *PaginationInput) GetPage() int {
	if p == nil || p.Page <= 0 {
		return 1
	}
	return int(p.Page)
}

type Pagination struct {
	Page       int32 `json:"page"`
	Limit      int32 `json:"limit"`
	Total      int32 `json:"total"`
	TotalPages int32 `json:"totalPages"`
}

// NewPagination reports the page that was actually served, so `limit` here is
// the resolved page size rather than the raw request. An empty page (limit 0)
// has no pages to walk through, so totalPages is 0: reporting 1 would invite
// the client to ask for a page that can never hold a row.
func NewPagination(input *PaginationInput, total int64) *Pagination {
	page := int32(input.GetPage())
	limit := int32(input.GetLimit())
	totalInt := int32(total)

	var totalPages int32
	if limit > 0 {
		totalPages = totalInt / limit
		if totalInt%limit > 0 {
			totalPages++
		}
		if totalPages == 0 {
			totalPages = 1
		}
	}

	return &Pagination{
		Page:       page,
		Limit:      limit,
		Total:      totalInt,
		TotalPages: totalPages,
	}
}

// ============================================================================
// FILTER BUILDER
// ============================================================================

type FilterBuilder struct {
	db           *gorm.DB
	model        interface{}
	maxLimit     int
	defaultOrder string
}

func newFilterBuilder(db *gorm.DB, model interface{}) *FilterBuilder {
	return &FilterBuilder{
		db:           db.Model(model),
		model:        model,
		maxLimit:     100,
		defaultOrder: "created_at DESC",
	}
}

func (fb *FilterBuilder) DB() *gorm.DB {
	return fb.db
}

func (fb *FilterBuilder) SetMaxLimit(max int) *FilterBuilder {
	fb.maxLimit = max
	return fb
}

// SetDefaultOrder overrides the ORDER BY expression that ApplySort falls
// back to when no whitelisted sort entry is provided. The argument is appended
// verbatim to `ORDER BY`, so callers can pass either a bare column ("name")
// or a column with direction ("registered_at DESC"). Default is "created_at DESC".
func (fb *FilterBuilder) SetDefaultOrder(defaultOrder string) *FilterBuilder {
	fb.defaultOrder = defaultOrder
	return fb
}

// String применяет StringFilter
func (fb *FilterBuilder) String(col string, f *StringFilter) *FilterBuilder {
	if f == nil {
		return fb
	}

	like, regex := "LIKE", "~"
	if f.Mode == QueryModeInsensitive {
		like, regex = "ILIKE", "~*"
	}

	if f.Equals != nil {
		fb.db = fb.db.Where(col+" = ?", *f.Equals)
	}
	if f.Not != nil {
		fb.db = fb.db.Where(col+" != ?", *f.Not)
	}
	if len(f.In) > 0 {
		fb.db = fb.db.Where(col+" IN ?", f.In)
	}
	if len(f.NotIn) > 0 {
		fb.db = fb.db.Where(col+" NOT IN ?", f.NotIn)
	}
	if f.Contains != nil {
		fb.db = fb.db.Where(col+" ILIKE ?", "%"+*f.Contains+"%")
	}
	if f.StartsWith != nil {
		fb.db = fb.db.Where(col+" "+like+" ?", *f.StartsWith+"%")
	}
	if f.EndsWith != nil {
		fb.db = fb.db.Where(col+" "+like+" ?", "%"+*f.EndsWith)
	}
	if f.Like != nil {
		fb.db = fb.db.Where(col+" "+like+" ?", *f.Like)
	}
	if f.Regex != nil {
		fb.db = fb.db.Where(col+" "+regex+" ?", *f.Regex)
	}
	if f.IsNull != nil {
		if *f.IsNull {
			fb.db = fb.db.Where(col + " IS NULL")
		} else {
			fb.db = fb.db.Where(col + " IS NOT NULL")
		}
	}
	return fb
}

// Int применяет IntFilter
func (fb *FilterBuilder) Int(col string, f *IntFilter) *FilterBuilder {
	if f == nil {
		return fb
	}
	if f.Equals != nil {
		fb.db = fb.db.Where(col+" = ?", *f.Equals)
	}
	if f.Not != nil {
		fb.db = fb.db.Where(col+" != ?", *f.Not)
	}
	if f.Lt != nil {
		fb.db = fb.db.Where(col+" < ?", *f.Lt)
	}
	if f.Lte != nil {
		fb.db = fb.db.Where(col+" <= ?", *f.Lte)
	}
	if f.Gt != nil {
		fb.db = fb.db.Where(col+" > ?", *f.Gt)
	}
	if f.Gte != nil {
		fb.db = fb.db.Where(col+" >= ?", *f.Gte)
	}
	if len(f.In) > 0 {
		fb.db = fb.db.Where(col+" IN ?", f.In)
	}
	if len(f.NotIn) > 0 {
		fb.db = fb.db.Where(col+" NOT IN ?", f.NotIn)
	}
	if f.IsNull != nil {
		if *f.IsNull {
			fb.db = fb.db.Where(col + " IS NULL")
		} else {
			fb.db = fb.db.Where(col + " IS NOT NULL")
		}
	}
	return fb
}

// Float применяет FloatFilter
func (fb *FilterBuilder) Float(col string, f *FloatFilter) *FilterBuilder {
	if f == nil {
		return fb
	}
	if f.Equals != nil {
		fb.db = fb.db.Where(col+" = ?", *f.Equals)
	}
	if f.Not != nil {
		fb.db = fb.db.Where(col+" != ?", *f.Not)
	}
	if f.Lt != nil {
		fb.db = fb.db.Where(col+" < ?", *f.Lt)
	}
	if f.Lte != nil {
		fb.db = fb.db.Where(col+" <= ?", *f.Lte)
	}
	if f.Gt != nil {
		fb.db = fb.db.Where(col+" > ?", *f.Gt)
	}
	if f.Gte != nil {
		fb.db = fb.db.Where(col+" >= ?", *f.Gte)
	}
	if len(f.In) > 0 {
		fb.db = fb.db.Where(col+" IN ?", f.In)
	}
	if len(f.NotIn) > 0 {
		fb.db = fb.db.Where(col+" NOT IN ?", f.NotIn)
	}
	if f.IsNull != nil {
		if *f.IsNull {
			fb.db = fb.db.Where(col + " IS NULL")
		} else {
			fb.db = fb.db.Where(col + " IS NOT NULL")
		}
	}
	return fb
}

// Bool применяет BoolFilter
func (fb *FilterBuilder) Bool(col string, f *BoolFilter) *FilterBuilder {
	if f == nil {
		return fb
	}
	if f.Equals != nil {
		fb.db = fb.db.Where(col+" = ?", *f.Equals)
	}
	if f.IsNull != nil {
		if *f.IsNull {
			fb.db = fb.db.Where(col + " IS NULL")
		} else {
			fb.db = fb.db.Where(col + " IS NOT NULL")
		}
	}
	return fb
}

// DateTime применяет DateTimeFilter
func (fb *FilterBuilder) DateTime(col string, f *DateTimeFilter) *FilterBuilder {
	if f == nil {
		return fb
	}
	if f.Equals != nil {
		fb.db = fb.db.Where(col+" = ?", *f.Equals)
	}
	if f.Not != nil {
		fb.db = fb.db.Where(col+" != ?", *f.Not)
	}
	if f.Lt != nil {
		fb.db = fb.db.Where(col+" < ?", *f.Lt)
	}
	if f.Lte != nil {
		fb.db = fb.db.Where(col+" <= ?", *f.Lte)
	}
	if f.Gt != nil {
		fb.db = fb.db.Where(col+" > ?", *f.Gt)
	}
	if f.Gte != nil {
		fb.db = fb.db.Where(col+" >= ?", *f.Gte)
	}
	if len(f.In) > 0 {
		fb.db = fb.db.Where(col+" IN ?", f.In)
	}
	if len(f.NotIn) > 0 {
		fb.db = fb.db.Where(col+" NOT IN ?", f.NotIn)
	}
	if f.IsNull != nil {
		if *f.IsNull {
			fb.db = fb.db.Where(col + " IS NULL")
		} else {
			fb.db = fb.db.Where(col + " IS NOT NULL")
		}
	}
	return fb
}

// ID применяет IDFilter
func (fb *FilterBuilder) ID(col string, f *IDFilter) *FilterBuilder {
	if f == nil {
		return fb
	}
	if f.Equals != nil {
		fb.db = fb.db.Where(col+" = ?", *f.Equals)
	}
	if f.Not != nil {
		fb.db = fb.db.Where(col+" != ?", *f.Not)
	}
	if len(f.In) > 0 {
		fb.db = fb.db.Where(col+" IN ?", f.In)
	}
	if len(f.NotIn) > 0 {
		fb.db = fb.db.Where(col+" NOT IN ?", f.NotIn)
	}
	if f.IsNull != nil {
		if *f.IsNull {
			fb.db = fb.db.Where(col + " IS NULL")
		} else {
			fb.db = fb.db.Where(col + " IS NOT NULL")
		}
	}
	return fb
}

// UUID алиас для ID
func (fb *FilterBuilder) UUID(col string, f *UUIDFilter) *FilterBuilder {
	return fb.ID(col, f)
}

// JSON применяет JSONFilter
func (fb *FilterBuilder) JSON(col string, f *JSONFilter) *FilterBuilder {
	if f == nil {
		return fb
	}
	if f.Equals != nil {
		data, _ := json.Marshal(f.Equals)
		fb.db = fb.db.Where(col+" = ?::jsonb", string(data))
	}
	if f.Contains != nil {
		data, _ := json.Marshal(f.Contains)
		fb.db = fb.db.Where(col+" @> ?::jsonb", string(data))
	}
	if f.ContainedBy != nil {
		data, _ := json.Marshal(f.ContainedBy)
		fb.db = fb.db.Where(col+" <@ ?::jsonb", string(data))
	}
	if f.HasKey != nil {
		fb.db = fb.db.Where(col+" ? ?", *f.HasKey)
	}
	if len(f.HasKeys) > 0 {
		fb.db = fb.db.Where(col+" ?& ?", f.HasKeys)
	}
	if len(f.HasAnyKey) > 0 {
		fb.db = fb.db.Where(col+" ?| ?", f.HasAnyKey)
	}
	if f.IsNull != nil {
		if *f.IsNull {
			fb.db = fb.db.Where(col + " IS NULL")
		} else {
			fb.db = fb.db.Where(col + " IS NOT NULL")
		}
	}
	return fb
}

// Search ищет по нескольким колонкам через OR + ILIKE
func (fb *FilterBuilder) Search(term *string, columns ...string) *FilterBuilder {
	if term == nil || *term == "" || len(columns) == 0 {
		return fb
	}

	pattern := "%" + *term + "%"
	query := fb.db.Session(&gorm.Session{NewDB: true})

	for i, col := range columns {
		if i == 0 {
			query = query.Where(col+" ILIKE ?", pattern)
		} else {
			query = query.Or(col+" ILIKE ?", pattern)
		}
	}

	fb.db = fb.db.Where(query)
	return fb
}

// Enum применяет enum фильтр
func (fb *FilterBuilder) Enum(col string, equals, not *string, in, notIn []string) *FilterBuilder {
	if equals != nil {
		fb.db = fb.db.Where(col+" = ?", *equals)
	}
	if not != nil {
		fb.db = fb.db.Where(col+" != ?", *not)
	}
	if len(in) > 0 {
		fb.db = fb.db.Where(col+" IN ?", in)
	}
	if len(notIn) > 0 {
		fb.db = fb.db.Where(col+" NOT IN ?", notIn)
	}
	return fb
}

// ============================================================================
// LOGICAL OPERATORS
// ============================================================================

// OR объединяет условия через OR
//func (fb *FilterBuilder) OR(conditions ...func(*FilterBuilder)) *FilterBuilder {
//	if len(conditions) == 0 {
//		return fb
//	}
//
//	fb.db = fb.db.Where(fb.db.Session(&gorm.Session{NewDB: true}).Scopes(func(db *gorm.DB) *gorm.DB {
//		var result *gorm.DB
//		for i, cond := range conditions {
//			subDB := db.Session(&gorm.Session{NewDB: true}).Model(fb.model)
//			subFB := &FilterBuilder{db: subDB, model: fb.model, maxLimit: fb.maxLimit}
//			cond(subFB)
//
//			if i == 0 {
//				result = subFB.db
//			} else {
//				result = result.Or(subFB.db)
//			}
//		}
//		return result
//	}))
//	return fb
//}

// OR объединяет условия через OR
func (fb *FilterBuilder) OR(conditions ...func(*FilterBuilder)) *FilterBuilder {
	if len(conditions) == 0 {
		return fb
	}

	var result *gorm.DB
	for i, cond := range conditions {
		// 1. Create a clean DB session to isolate the WHERE clauses
		subDB := fb.db.Session(&gorm.Session{NewDB: true})

		// 2. Safely inherit the current query context (Table or Model)
		// This ensures subqueries like .Some() keep their "Table" context
		// instead of getting overridden by the root model.
		if fb.db.Statement.Table != "" {
			subDB = subDB.Table(fb.db.Statement.Table)
		} else if fb.db.Statement.Model != nil {
			subDB = subDB.Model(fb.db.Statement.Model)
		}

		// 3. Execute the condition
		subFB := &FilterBuilder{db: subDB, model: fb.model, maxLimit: fb.maxLimit}
		cond(subFB)

		// 4. Chain the OR logic
		if i == 0 {
			result = subFB.db
		} else {
			result = result.Or(subFB.db)
		}
	}

	// 5. Apply the fully built OR block back to the main builder
	if result != nil {
		fb.db = fb.db.Where(result)
	}

	return fb
}

// AND объединяет условия через AND
func (fb *FilterBuilder) AND(conditions ...func(*FilterBuilder)) *FilterBuilder {
	for _, cond := range conditions {
		subDB := fb.db.Session(&gorm.Session{NewDB: true}).Model(fb.model)
		subFB := &FilterBuilder{db: subDB, model: fb.model, maxLimit: fb.maxLimit}
		cond(subFB)
		fb.db = fb.db.Where(subFB.db)
	}
	return fb
}

// NOT инвертирует условие
func (fb *FilterBuilder) NOT(condition func(*FilterBuilder)) *FilterBuilder {
	subDB := fb.db.Session(&gorm.Session{NewDB: true}).Model(fb.model)
	subFB := &FilterBuilder{db: subDB, model: fb.model, maxLimit: fb.maxLimit}
	condition(subFB)
	fb.db = fb.db.Not(subFB.db)
	return fb
}

// ============================================================================
// RELATION FILTERS
// ============================================================================

// Some - EXISTS подзапрос
func (fb *FilterBuilder) Some(subTable, fk, pk string, condition func(*FilterBuilder)) *FilterBuilder {
	subDB := fb.db.Session(&gorm.Session{NewDB: true}).Table(subTable)
	subFB := &FilterBuilder{db: subDB, model: fb.model, maxLimit: fb.maxLimit}
	condition(subFB)
	subQuery := subFB.db.Select("1").Where(fk + " = " + pk)
	fb.db = fb.db.Where("EXISTS (?)", subQuery)
	return fb
}

// None - NOT EXISTS подзапрос
func (fb *FilterBuilder) None(subTable, fk, pk string, condition func(*FilterBuilder)) *FilterBuilder {
	subDB := fb.db.Session(&gorm.Session{NewDB: true}).Table(subTable)
	subFB := &FilterBuilder{db: subDB, model: fb.model, maxLimit: fb.maxLimit}
	condition(subFB)
	subQuery := subFB.db.Select("1").Where(fk + " = " + pk)
	fb.db = fb.db.Where("NOT EXISTS (?)", subQuery)
	return fb
}

// InIDs добавляет WHERE col IN (ids)
func (fb *FilterBuilder) InIDs(col string, ids []string) *FilterBuilder {
	if len(ids) == 0 {
		fb.db = fb.db.Where("1 = 0")
		return fb
	}
	fb.db = fb.db.Where(col+" IN ?", ids)
	return fb
}

// ============================================================================
// SORTING
// ============================================================================

type SortInput struct {
	Field string    `json:"field"`
	Order SortOrder `json:"order"`
}

// OrderBy applies sorting by column and direction.
func (fb *FilterBuilder) OrderBy(col string, order *SortOrder) *FilterBuilder {
	if order == nil {
		return fb
	}
	dir := "ASC"
	if *order == SortOrderDesc {
		dir = "DESC"
	}
	fb.db = fb.db.Order(col + " " + dir)
	return fb
}

// OrderByDefault applies default sorting order.
func (fb *FilterBuilder) OrderByDefault(defaultOrder string) *FilterBuilder {
	fb.db = fb.db.Order(defaultOrder)
	return fb
}

// ApplySort applies sorting from []*SortInput with allowed fields validation.
// If no valid sorts are provided, defaults to "created_at DESC".
// When the model has a single primary key and the query has no GROUP BY or
// DISTINCT, a table-qualified primary key tie-breaker is appended last so
// offset pagination stays deterministic across equal sort values.
// allowedFields maps GraphQL field names (camelCase) to actual database column names.
// Accepts both camelCase and snake_case input: "createdAt" and "created_at" both match.
// Example: allowedFields = map[string]string{"createdAt": "created_at", "name": "name"}
func (fb *FilterBuilder) ApplySort(sorts []*SortInput, allowedFields map[string]string) *FilterBuilder {
	appliedOrders := make([]string, 0, len(sorts)+1)
	for _, s := range sorts {
		if s == nil {
			continue
		}
		col, ok := allowedFields[s.Field]
		if !ok {
			// Try converting snake_case to camelCase: "created_at" → "createdAt"
			col, ok = allowedFields[snakeToCamel(s.Field)]
			if !ok {
				continue
			}
		}
		dir := "ASC"
		if s.Order == SortOrderDesc {
			dir = "DESC"
		}
		orderExpr := col + " " + dir
		fb.db = fb.db.Order(orderExpr)
		appliedOrders = append(appliedOrders, orderExpr)
	}
	if len(appliedOrders) == 0 {
		fallback := fb.defaultOrder
		if fallback == "" {
			fallback = "created_at DESC"
		}
		fb.db = fb.db.Order(fallback)
		appliedOrders = append(appliedOrders, fallback)
	}
	if tiebreak := fb.stableSortTiebreak(appliedOrders); tiebreak != "" {
		fb.db = fb.db.Order(tiebreak)
	}
	return fb
}

// snakeToCamel converts snake_case to camelCase: "created_at" → "createdAt"
func snakeToCamel(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if len(parts[i]) > 0 {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

// ============================================================================
// PAGINATION
// ============================================================================

// pageCeiling is the biggest page Paginate serves: the list's own maxLimit,
// lifted to the trusted bulk-read limit when the statement's context carries
// one (DEV-3618, middleware.WithBulkReadLimit). It only ever raises the
// ceiling — a list that already allows more keeps its own.
func (fb *FilterBuilder) pageCeiling() int {
	ceiling := fb.maxLimit
	if fb.db != nil && fb.db.Statement != nil {
		if bulk := middleware.BulkReadLimit(fb.db.Statement.Context); bulk > ceiling {
			ceiling = bulk
		}
	}
	return ceiling
}

// Paginate применяет пагинацию. Call it after Count(), the way FindWithCount
// does — Count() deliberately ignores whatever page is set.
//
// DEV-2596: when the list's ceiling cuts the requested page size, the served
// size is written back into p. Repositories build their reply with
// NewPagination(p, total) after this call, so the reply then states the page
// that was actually served (`limit: 100`, totalPages over 100) instead of the
// one that was asked for — and the offset steps by the served size too, so
// page 2 starts at row 101 rather than skipping past rows nobody received.
func (fb *FilterBuilder) Paginate(p *PaginationInput) *FilterBuilder {
	limit := p.GetLimit()

	if ceiling := fb.pageCeiling(); limit > ceiling {
		limit = ceiling
		if p != nil {
			p.Limit = int32(limit)
		}
	}
	offset := 0
	if page := p.GetPage(); page > 1 {
		offset = (page - 1) * limit
	}

	if limit == 0 {
		// gorm will not let a zero LIMIT overwrite one the statement already
		// carries (clause.Limit.MergeClause keeps the old value), and Count()
		// leaves `LIMIT -1` behind, which renders as no LIMIT at all. Asking
		// for Limit(0) on top of that would hand back every row — the exact
		// opposite of the empty page. Drop the stale clause first.
		delete(fb.db.Statement.Clauses, "LIMIT")
	}

	fb.db = fb.db.Limit(limit).Offset(offset)
	return fb
}

// ============================================================================
// EXECUTE
// ============================================================================

// Count возвращает количество записей
func (fb *FilterBuilder) Count() (int64, error) {
	var count int64
	err := fb.db.Limit(-1).Offset(-1).Count(&count).Error
	return count, err
}

// Find выполняет запрос
func (fb *FilterBuilder) Find(dest interface{}) error {
	return fb.db.Find(dest).Error
}

// First возвращает первую запись
func (fb *FilterBuilder) First(dest interface{}) error {
	return fb.db.First(dest).Error
}

// FindWithCount - основной метод: данные + count + pagination
func (fb *FilterBuilder) FindWithCount(dest interface{}, p *PaginationInput) (*Pagination, error) {
	total, err := fb.Count()
	if err != nil {
		return nil, err
	}

	fb.Paginate(p)

	if err := fb.Find(dest); err != nil {
		return nil, err
	}

	return NewPagination(p, total), nil
}

// Where добавляет произвольное условие
func (fb *FilterBuilder) Where(query interface{}, args ...interface{}) *FilterBuilder {
	fb.db = fb.db.Where(query, args...)
	return fb
}

// ============================================================================
// APPLY LOGICAL HELPER
// ============================================================================

// ApplyLogical применяет OR/AND/NOT операторы
func ApplyLogical[T any](fb *FilterBuilder, or []*T, and []*T, not *T, applyFn func(*FilterBuilder, *T)) {
	if len(or) > 0 {
		funcs := make([]func(*FilterBuilder), len(or))
		for i, w := range or {
			w := w
			funcs[i] = func(b *FilterBuilder) {
				applyFn(b, w)
			}
		}
		fb.OR(funcs...)
	}

	if len(and) > 0 {
		fb.AND(func(b *FilterBuilder) {
			for _, w := range and {
				applyFn(b, w)
			}
		})
	}

	if not != nil {
		fb.NOT(func(b *FilterBuilder) {
			applyFn(b, not)
		})
	}
}

func StringFilterToSearch(f *StringFilter) *string {
	if f == nil {
		return nil
	}
	if f.Contains != nil {
		return f.Contains
	}
	if f.Equals != nil {
		return f.Equals
	}
	if f.StartsWith != nil {
		return f.StartsWith
	}
	if f.Like != nil {
		return f.Like
	}
	return nil
}
