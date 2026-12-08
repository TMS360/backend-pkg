package tmsgraphql

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/99designs/gqlgen/graphql"
	"github.com/TMS360/backend-pkg/response"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// Default limits on one GraphQL operation (DEV-4274). Chosen from the
// operations the web and mobile apps sent on 2026-12-07: the largest selects
// 1,015 fields (counting __typename) and none uses more than 6 aliases.
const (
	defaultMaxAliases = 30
	defaultMaxFields  = 5000
)

// Env overrides, read once in NewHandler. 0 switches that limit off.
const (
	EnvMaxAliases = "GRAPHQL_MAX_ALIASES"
	EnvMaxFields  = "GRAPHQL_MAX_FIELDS"
)

// operationLimits refuses an operation with more aliased fields or more
// fields than allowed, before any resolver runs. Fields are counted the way
// gqlgen counts complexity by default: each field once, fragments expanded
// each time they are used.
type operationLimits struct {
	maxAliases int
	maxFields  int
}

var _ interface {
	graphql.HandlerExtension
	graphql.OperationContextMutator
} = operationLimits{}

func newOperationLimits() operationLimits {
	return operationLimits{
		maxAliases: envLimit(EnvMaxAliases, defaultMaxAliases),
		maxFields:  envLimit(EnvMaxFields, defaultMaxFields),
	}
}

func envLimit(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return def
}

func (operationLimits) ExtensionName() string { return "OperationLimits" }

func (operationLimits) Validate(graphql.ExecutableSchema) error { return nil }

func (l operationLimits) MutateOperationContext(_ context.Context, oc *graphql.OperationContext) *gqlerror.Error {
	var fields, aliases int
	// walk stops as soon as a limit is passed, so the check never costs more
	// than the limit itself, however many times fragments are spread.
	var walk func(ast.SelectionSet) bool
	walk = func(set ast.SelectionSet) bool {
		for _, sel := range set {
			switch s := sel.(type) {
			case *ast.Field:
				fields++
				if s.Alias != s.Name {
					aliases++
				}
				if l.over(fields, aliases) || !walk(s.SelectionSet) {
					return false
				}
			case *ast.InlineFragment:
				if !walk(s.SelectionSet) {
					return false
				}
			case *ast.FragmentSpread:
				if s.Definition != nil && !walk(s.Definition.SelectionSet) {
					return false
				}
			}
		}
		return true
	}
	if walk(oc.Operation.SelectionSet) {
		return nil
	}

	var pub response.PublicError
	if l.maxAliases > 0 && aliases > l.maxAliases {
		pub = response.NewCodedError("TOO_MANY_ALIASES",
			fmt.Sprintf("operation %q has more than %d aliases", oc.OperationName, l.maxAliases),
			fmt.Sprintf("This request uses more than %d aliases. Split it into smaller requests.", l.maxAliases),
			http.StatusBadRequest, nil)
	} else {
		pub = response.NewCodedError("OPERATION_TOO_LARGE",
			fmt.Sprintf("operation %q selects more than %d fields", oc.OperationName, l.maxFields),
			fmt.Sprintf("This request asks for more than %d fields. Split it into smaller requests.", l.maxFields),
			http.StatusBadRequest, nil)
	}
	return gqlerror.Wrap(pub)
}

func (l operationLimits) over(fields, aliases int) bool {
	return (l.maxAliases > 0 && aliases > l.maxAliases) || (l.maxFields > 0 && fields > l.maxFields)
}
