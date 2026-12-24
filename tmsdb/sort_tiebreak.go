package tmsdb

import (
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// stableSortTiebreak returns a table-qualified primary-key ORDER BY expression
// (e.g. "statements.id DESC") when the query can safely append one to make
// offset pagination deterministic across ties.
//
// It returns "" when:
//   - the builder has no db, statement, or model
//   - the query uses GROUP BY or DISTINCT (adding PK would fail in Postgres)
//   - the model does not have a single primary key
//   - the caller overrode Table() with an alias, subquery, or different table
//   - the primary key is already present in the applied ORDER BY clauses
func (fb *FilterBuilder) stableSortTiebreak(appliedOrders []string) string {
	if fb == nil || fb.db == nil || fb.db.Statement == nil || fb.model == nil {
		return ""
	}
	stmt := fb.db.Statement
	if hasGroupBy(stmt) || hasDistinct(stmt) {
		return ""
	}
	table, pkCol := singlePrimaryKey(fb.db, fb.model)
	if table == "" || pkCol == "" {
		return ""
	}
	if !tableMatchesModel(stmt, table) {
		return ""
	}
	if orderIncludesColumn(appliedOrders, table, pkCol) {
		return ""
	}
	return table + "." + pkCol + " DESC"
}

func hasGroupBy(stmt *gorm.Statement) bool {
	c, ok := stmt.Clauses["GROUP BY"]
	if !ok || c.Expression == nil {
		return false
	}
	if gb, ok := c.Expression.(clause.GroupBy); ok {
		return len(gb.Columns) > 0
	}
	return true
}

func hasDistinct(stmt *gorm.Statement) bool {
	if stmt.Distinct {
		return true
	}
	if c, ok := stmt.Clauses["SELECT"]; ok && c.Expression != nil {
		if sel, ok := c.Expression.(clause.Select); ok && sel.Distinct {
			return true
		}
	}
	for _, s := range stmt.Selects {
		if containsSQLWord(s, "DISTINCT") {
			return true
		}
	}
	return false
}

func singlePrimaryKey(db *gorm.DB, model interface{}) (table, pkCol string) {
	probe := &gorm.Statement{DB: db}
	if err := probe.Parse(model); err != nil || probe.Schema == nil {
		return "", ""
	}
	if len(probe.Schema.PrimaryFields) != 1 {
		return "", ""
	}
	table = probe.Schema.Table
	pkCol = probe.Schema.PrimaryFields[0].DBName
	if !isSimpleSQLIdent(table) || !isSimpleSQLIdent(pkCol) {
		return "", ""
	}
	return table, pkCol
}

func tableMatchesModel(stmt *gorm.Statement, modelTable string) bool {
	if stmt.TableExpr != nil {
		return false
	}
	return stmt.Table == "" || stmt.Table == modelTable
}

func orderIncludesColumn(orders []string, table, pkCol string) bool {
	qualified := strings.ToLower(table + "." + pkCol)
	bare := strings.ToLower(pkCol)
	for _, raw := range orders {
		for _, part := range strings.Split(raw, ",") {
			col := normalizeOrderColumn(part)
			if col == bare || col == qualified {
				return true
			}
		}
	}
	return false
}

func normalizeOrderColumn(orderPart string) string {
	fields := strings.Fields(orderPart)
	if len(fields) == 0 {
		return ""
	}
	col := strings.Trim(fields[0], `"`)
	col = strings.ReplaceAll(col, `"`, "")
	return strings.ToLower(col)
}

func containsSQLWord(s, word string) bool {
	upper := strings.ToUpper(s)
	for _, tok := range strings.FieldsFunc(upper, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_')
	}) {
		if tok == word {
			return true
		}
	}
	return false
}

func isSimpleSQLIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !(isDigit && i > 0) {
			return false
		}
	}
	return true
}
