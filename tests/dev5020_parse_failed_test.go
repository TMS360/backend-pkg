package tests

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/99designs/gqlgen/graphql/errcode"
	"github.com/TMS360/backend-pkg/client/tmsgraphql"
	"github.com/TMS360/backend-pkg/observability"
	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"
)

// DEV-5020 — a request whose query text cannot be parsed at all (e.g. the
// single word `changes`) used to answer "Internal Server Error" and land in
// Sentry as an error. It is a caller mistake: answer the parser's real reason,
// code GRAPHQL_PARSE_FAILED, status 400, and capture a Sentry warning. A
// readable query asking for an unknown field stays a Sentry error (DEV-1544).

var sentry5020Once sync.Once
var sentry5020Transport *sentry.MockTransport

// sentrySpy5020 turns the shared observability capture path on and routes its
// events into an in-memory transport, so a test sees the real Sentry level the
// presenter produced. The transport is shared across the package (the
// observability enable flag is process-global); each test reads only the
// events added after its start.
func sentrySpy5020(t *testing.T) func() []*sentry.Event {
	t.Helper()
	sentry5020Once.Do(func() {
		const dsn = "https://public@example.invalid/1"
		require.True(t, observability.Init(observability.Config{DSN: dsn, Env: "test", Service: "dev5020"}))
		sentry5020Transport = &sentry.MockTransport{}
		client, err := sentry.NewClient(sentry.ClientOptions{Dsn: dsn, Transport: sentry5020Transport})
		require.NoError(t, err)
		sentry.CurrentHub().BindClient(client)
	})
	start := len(sentry5020Transport.Events())
	return func() []*sentry.Event { return sentry5020Transport.Events()[start:] }
}

// parseError5020 reproduces what gqlgen's executor hands the presenter for an
// unreadable query: the parser's error tagged GRAPHQL_PARSE_FAILED.
func parseError5020(t *testing.T, query string) *gqlerror.Error {
	t.Helper()
	_, err := parser.ParseQuery(&ast.Source{Input: query})
	require.Error(t, err)
	gqlErr, ok := err.(*gqlerror.Error)
	require.True(t, ok)
	errcode.Set(gqlErr, errcode.ParseFailed)
	return gqlErr
}

// validationError5020 reproduces gqlgen's error for a readable query that asks
// for a field the schema does not have: tagged GRAPHQL_VALIDATION_FAILED.
func validationError5020(t *testing.T) *gqlerror.Error {
	t.Helper()
	schema := gqlparser.MustLoadSchema(&ast.Source{Input: `
		type Customer { name: String }
		type Shipment { customer: Customer }
		type Query { getShipment(id: ID!): Shipment }
	`})
	doc, err := parser.ParseQuery(&ast.Source{Input: `{ getShipment(id:"1") { customer { companyName } } }`})
	require.NoError(t, err)
	errs := validator.Validate(schema, doc)
	require.NotEmpty(t, errs)
	errcode.Set(errs[0], errcode.ValidationFailed)
	return errs[0]
}

// AC1: unreadable query text answers the real reason, GRAPHQL_PARSE_FAILED, 400.
func TestDEV5020_ParseFailed_AnswersRealReasonAnd400(t *testing.T) {
	_ = captureSlog(t)
	_ = sentrySpy5020(t)

	gqlErr := tmsgraphql.NewErrorPresenter(false)(context.Background(), parseError5020(t, "changes"))

	assert.Equal(t, `Unexpected Name "changes"`, gqlErr.Message)
	assert.NotEqual(t, "Internal Server Error", gqlErr.Message)
	assert.Equal(t, "GRAPHQL_PARSE_FAILED", gqlErr.Extensions["code"])
	assert.Equal(t, http.StatusBadRequest, gqlErr.Extensions["status"])
	assert.Contains(t, gqlErr.Extensions, "requestId")
}

// AC1: same for a half-written query, not just a single word.
func TestDEV5020_ParseFailed_HalfQuery(t *testing.T) {
	_ = captureSlog(t)
	_ = sentrySpy5020(t)

	gqlErr := tmsgraphql.NewErrorPresenter(false)(context.Background(), parseError5020(t, "{ getShipment(id:"))

	assert.NotEqual(t, "Internal Server Error", gqlErr.Message)
	assert.Equal(t, "GRAPHQL_PARSE_FAILED", gqlErr.Extensions["code"])
	assert.Equal(t, http.StatusBadRequest, gqlErr.Extensions["status"])
}

// AC2: an unreadable query makes a Sentry warning and no Sentry error.
func TestDEV5020_ParseFailed_SentryWarningNotError(t *testing.T) {
	buf := captureSlog(t)
	events := sentrySpy5020(t)

	_ = tmsgraphql.NewErrorPresenter(false)(context.Background(), parseError5020(t, "changes"))

	got := events()
	require.Len(t, got, 1)
	assert.Equal(t, sentry.LevelWarning, got[0].Level)
	assert.NotContains(t, buf.String(), "level=ERROR")
}

// AC3: a readable query asking for an unknown field stays a Sentry error.
func TestDEV5020_ValidationFailed_StaysSentryError(t *testing.T) {
	_ = captureSlog(t)
	events := sentrySpy5020(t)

	gqlErr := tmsgraphql.NewErrorPresenter(false)(context.Background(), validationError5020(t))

	got := events()
	require.Len(t, got, 1)
	assert.Equal(t, sentry.LevelError, got[0].Level)
	assert.NotEqual(t, "GRAPHQL_PARSE_FAILED", gqlErr.Extensions["code"])
}

// AC4: an ordinary resolver fault (no gqlgen code) is untouched — still the
// masked 500 and a Sentry error.
func TestDEV5020_PlainResolverError_Unchanged(t *testing.T) {
	_ = captureSlog(t)
	events := sentrySpy5020(t)

	gqlErr := tmsgraphql.NewErrorPresenter(false)(context.Background(), gqlerror.Errorf("boom"))

	assert.Equal(t, "Internal Server Error", gqlErr.Message)
	assert.Equal(t, "INTERNAL_SERVER_ERROR", gqlErr.Extensions["code"])
	got := events()
	require.Len(t, got, 1)
	assert.Equal(t, sentry.LevelError, got[0].Level)
}
