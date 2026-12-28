package tmsgraphql

import (
	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/lru"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/TMS360/backend-pkg/validate"
	"github.com/vektah/gqlparser/v2/ast"
)

// NewHandler DefaultServer creates a handler with your organization's standard configuration
func NewHandler(es graphql.ExecutableSchema, isDebug bool, opts ...Option) *handler.Server {
	var o handlerOptions
	for _, opt := range opts {
		opt(&o)
	}
	srv := handler.New(es)

	// Apply the shared Error Presenter
	srv.SetErrorPresenter(NewErrorPresenter(isDebug))
	srv.AroundOperations(ReadOnlyGuard(opts...))
	srv.AroundRootFields(entityCallerCheck(o))
	srv.AroundOperations(validate.OperationMiddleware())
	srv.AroundFields(validate.Middleware())
	// Rule warnings of the whole operation ride in extensions.ruleWarnings.
	srv.AroundOperations(collectRuleWarnings)
	srv.AroundResponses(attachRuleWarnings)
	// Per-operation Sentry error deduplication for batched reads (DEV-5673).
	srv.AroundOperations(collectOperationErrors)
	srv.AroundResponses(flushOperationErrors)

	// Standard Transports
	srv.AddTransport(transport.Options{})
	srv.AddTransport(transport.GET{})
	srv.AddTransport(transport.POST{})
	srv.AddTransport(transport.MultipartForm{
		MaxUploadSize: 32 * 1024 * 1024,
		MaxMemory:     32 * 1024 * 1024,
	})

	// Standard Caching & Extensions
	srv.SetQueryCache(lru.New[*ast.QueryDocument](1000))

	srv.Use(extension.Introspection{})
	srv.Use(extension.AutomaticPersistedQuery{
		Cache: lru.New[string](100),
	})
	// Caps query size, aliases and fields per operation; see limits.go.
	// Registered after AutomaticPersistedQuery so a persisted query is counted too.
	srv.SetParserTokenLimit(parserTokenLimit)
	srv.Use(newOperationLimits())

	// If you have APM (DataDog/Sentry/Prometheus), add it here too!

	return srv
}
