package tmsgraphql

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/99designs/gqlgen/graphql"
	"github.com/TMS360/backend-pkg/response"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/parser"
)

// Default limits on one GraphQL operation (DEV-4274). Chosen from the
// operations the web and mobile apps sent on 2026-12-07: the largest selects
// 1,015 fields (counting __typename), is about 1,700 tokens with its fragments
// expanded, and none uses more than 6 aliases.
const (
	defaultMaxAliases = 30
	defaultMaxFields  = 5000
	defaultMaxDepth   = 15
	// parserTokenLimit matches the gateway's parser_max_tokens.
	parserTokenLimit = 15000
	// maxVisits bounds the walk when the field limit is switched off.
	maxVisits = 1_000_000
)

// Env overrides, read once in NewHandler. 0 switches that limit off.
const (
	EnvMaxAliases = "GRAPHQL_MAX_ALIASES"
	EnvMaxFields  = "GRAPHQL_MAX_FIELDS"
	EnvMaxDepth   = "GRAPHQL_MAX_DEPTH"
)

// operationLimits refuses an operation with more aliased fields, deeper
// nesting, or more selections than allowed. It runs on the raw query before
// gqlgen validates it, so a refused operation costs one linear parse and a walk
// that stops at the limit. Selections are fields, fragment spreads and inline
// fragments, with fragments expanded each time they are used.
type operationLimits struct {
	maxAliases int
	maxFields  int
	maxDepth   int
}

var _ interface {
	graphql.HandlerExtension
	graphql.OperationParameterMutator
} = operationLimits{}

func newOperationLimits() operationLimits {
	l := operationLimits{
		maxAliases: envLimit(EnvMaxAliases, defaultMaxAliases),
		maxFields:  envLimit(EnvMaxFields, defaultMaxFields),
		maxDepth:   envLimit(EnvMaxDepth, defaultMaxDepth),
	}
	slog.Info("GraphQL operation limits", "max_aliases", l.maxAliases, "max_fields", l.maxFields, "max_depth", l.maxDepth, "parser_token_limit", parserTokenLimit)
	return l
}

func envLimit(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	switch {
	case err != nil || n < 0:
		slog.Warn("invalid GraphQL limit, using the default", "env", key, "value", v, "default", def)
		return def
	case n == 0:
		slog.Warn("GraphQL limit switched off", "env", key)
	}
	return n
}

func (operationLimits) ExtensionName() string { return "OperationLimits" }

func (operationLimits) Validate(graphql.ExecutableSchema) error { return nil }

func (l operationLimits) MutateOperationParameters(_ context.Context, p *graphql.RawParams) *gqlerror.Error {
	doc, err := parser.ParseQueryWithTokenLimit(&ast.Source{Input: p.Query}, parserTokenLimit)
	if err != nil {
		if strings.Contains(err.Error(), "exceeded token limit") {
			return gqlerror.Wrap(response.NewCodedError("OPERATION_TOO_LARGE",
				fmt.Sprintf("operation %q has more than %d tokens", p.OperationName, parserTokenLimit),
				"This request is too long. Split it into smaller requests.",
				http.StatusBadRequest, nil))
		}
		return nil // gqlgen reports the parse error itself
	}
	op := doc.Operations.ForName(p.OperationName)
	if op == nil {
		return nil
	}

	var visits, aliases, maxSeenDepth int
	onStack := map[string]bool{} // fragment cycles are not rejected yet at this point
	var walk func(ast.SelectionSet, int) bool
	walk = func(set ast.SelectionSet, depth int) bool {
		for _, sel := range set {
			visits++
			if l.over(visits, aliases, maxSeenDepth) {
				return false
			}
			switch s := sel.(type) {
			case *ast.Field:
				fieldDepth := depth + 1
				if fieldDepth > maxSeenDepth {
					maxSeenDepth = fieldDepth
					if l.over(visits, aliases, maxSeenDepth) {
						return false
					}
				}
				if s.Alias != s.Name {
					aliases++
					if l.over(visits, aliases, maxSeenDepth) {
						return false
					}
				}
				if !walk(s.SelectionSet, fieldDepth) {
					return false
				}
			case *ast.InlineFragment:
				if !walk(s.SelectionSet, depth) {
					return false
				}
			case *ast.FragmentSpread:
				f := doc.Fragments.ForName(s.Name)
				if f == nil || onStack[s.Name] {
					continue
				}
				onStack[s.Name] = true
				ok := walk(f.SelectionSet, depth)
				onStack[s.Name] = false
				if !ok {
					return false
				}
			}
		}
		return true
	}
	if walk(op.SelectionSet, 0) || (l.maxFields <= 0 && l.maxAliases <= 0 && l.maxDepth <= 0 && visits > maxVisits) {
		return nil
	}

	var pub response.PublicError
	switch {
	case l.maxDepth > 0 && maxSeenDepth > l.maxDepth:
		pub = response.NewCodedError("OPERATION_TOO_DEEP",
			fmt.Sprintf("operation %q exceeds max depth %d", p.OperationName, l.maxDepth),
			fmt.Sprintf("This request nests fields deeper than %d levels. Simplify the query.", l.maxDepth),
			http.StatusBadRequest, nil)
	case l.maxAliases > 0 && aliases > l.maxAliases:
		pub = response.NewCodedError("TOO_MANY_ALIASES",
			fmt.Sprintf("operation %q has more than %d aliases", p.OperationName, l.maxAliases),
			fmt.Sprintf("This request uses more than %d aliases. Split it into smaller requests.", l.maxAliases),
			http.StatusBadRequest, nil)
	default:
		pub = response.NewCodedError("OPERATION_TOO_LARGE",
			fmt.Sprintf("operation %q has more than %d selections", p.OperationName, l.maxFields),
			fmt.Sprintf("This request asks for more than %d fields. Split it into smaller requests.", l.maxFields),
			http.StatusBadRequest, nil)
	}
	return gqlerror.Wrap(pub)
}

// over reports whether the walk must stop: a limit is passed, or, with the
// field limit off, the hard visit ceiling is reached (the request then goes on).
func (l operationLimits) over(visits, aliases, depth int) bool {
	if l.maxDepth > 0 && depth > l.maxDepth {
		return true
	}
	if l.maxAliases > 0 && aliases > l.maxAliases {
		return true
	}
	if l.maxFields > 0 {
		return visits > l.maxFields
	}
	return visits > maxVisits
}
