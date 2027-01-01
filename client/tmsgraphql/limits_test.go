package tmsgraphql

import (
	"context"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/graphql"
)

func buildNestedQuery(depth int) string {
	var b strings.Builder
	b.WriteString("query Deep {")
	for i := 0; i < depth; i++ {
		b.WriteString(" level {")
	}
	b.WriteString(" leaf ")
	for i := 0; i < depth; i++ {
		b.WriteString("}")
	}
	b.WriteString("}")
	// Total field depth = depth + 1 (level repeated `depth` times + `leaf`)
	return b.String()
}

func TestOperationLimitsMaxDepth(t *testing.T) {
	lim := operationLimits{
		maxAliases: defaultMaxAliases,
		maxFields:  defaultMaxFields,
		maxDepth:   defaultMaxDepth, // 15
	}

	// Depth 15 (14 nested `level` + 1 `leaf`) passes
	q15 := buildNestedQuery(14)
	if err := lim.MutateOperationParameters(context.Background(), &graphql.RawParams{
		OperationName: "Deep",
		Query:         q15,
	}); err != nil {
		t.Fatalf("expected depth 15 query to pass, got error: %v", err)
	}

	// Depth 16 (15 nested `level` + 1 `leaf`) rejected with OPERATION_TOO_DEEP
	q16 := buildNestedQuery(15)
	err := lim.MutateOperationParameters(context.Background(), &graphql.RawParams{
		OperationName: "Deep",
		Query:         q16,
	})
	if err == nil {
		t.Fatal("expected depth 16 query to be rejected, got nil")
	}
	if code, _ := err.Extensions["code"].(string); code != "OPERATION_TOO_DEEP" && !strings.Contains(err.Error(), "exceeds max depth 15") {
		t.Fatalf("unexpected error for depth 16: %v (extensions=%v)", err, err.Extensions)
	}

	// Fragment spreads do not add artificial depth beyond their fields, but deep fragment chains are counted
	fragQuery := `
		query WithFrags {
			a { ...F1 }
		}
		fragment F1 on A { b { c { d { e } } } }
	`
	tightLim := operationLimits{maxAliases: 30, maxFields: 5000, maxDepth: 4}
	if err := tightLim.MutateOperationParameters(context.Background(), &graphql.RawParams{
		OperationName: "WithFrags",
		Query:         fragQuery,
	}); err == nil {
		t.Fatal("expected fragment-expanded depth 5 query to fail maxDepth=4")
	}

	okLim := operationLimits{maxAliases: 30, maxFields: 5000, maxDepth: 5}
	if err := okLim.MutateOperationParameters(context.Background(), &graphql.RawParams{
		OperationName: "WithFrags",
		Query:         fragQuery,
	}); err != nil {
		t.Fatalf("expected fragment-expanded depth 5 query to pass maxDepth=5, got: %v", err)
	}
}
