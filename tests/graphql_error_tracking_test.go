package tests

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/TMS360/backend-pkg/client/tmsgraphql"
	"github.com/TMS360/backend-pkg/observability"
	"github.com/TMS360/backend-pkg/response"
	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

var (
	sentry5673Once      sync.Once
	sentry5673Transport *sentry.MockTransport
)

func sentrySpy5673(t *testing.T) func() []*sentry.Event {
	t.Helper()
	sentry5673Once.Do(func() {
		const dsn = "https://public@example.invalid/1"
		require.True(t, observability.Init(observability.Config{DSN: dsn, Env: "test", Service: "dev5673"}))
		sentry5673Transport = &sentry.MockTransport{}
		client, err := sentry.NewClient(sentry.ClientOptions{Dsn: dsn, Transport: sentry5673Transport})
		require.NoError(t, err)
		sentry.CurrentHub().BindClient(client)
	})
	start := len(sentry5673Transport.Events())
	return func() []*sentry.Event { return sentry5673Transport.Events()[start:] }
}

// TestGraphQLErrorTracking_WrappedCancelSkipsSentry verifies that a service
// wrapping a cancelled request into a 500 PublicError (either via %w or as
// plain text on a cancelled request ctx) sends zero Sentry events.
func TestGraphQLErrorTracking_WrappedCancelSkipsSentry(t *testing.T) {
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	cases := []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{
			name: "500 PublicError with plain text on cancelled ctx",
			ctx:  cancelledCtx,
			err:  response.NewInternalError("Something went wrong"),
		},
		{
			name: "wrapped context.Canceled carrying 500 PublicError",
			ctx:  context.Background(),
			err:  fmt.Errorf("%w: %w", response.NewInternalError("Something went wrong"), context.Canceled),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events := sentrySpy5673(t)

			gqlErr := tmsgraphql.NewErrorPresenter(false)(tc.ctx, tc.err)

			assert.Equal(t, "REQUEST_CANCELED", gqlErr.Extensions["code"])
			assert.Equal(t, 499, gqlErr.Extensions["status"])
			assert.Empty(t, events(), "cancelled request must not send any Sentry event")
		})
	}
}

// TestGraphQLErrorTracking_WrappedDeadlineStaysWarning verifies that a timeout
// wrapped inside a 500 PublicError stays a Sentry warning (504), not an error.
func TestGraphQLErrorTracking_WrappedDeadlineStaysWarning(t *testing.T) {
	timedOutCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	cases := []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{
			name: "500 PublicError on timed-out ctx",
			ctx:  timedOutCtx,
			err:  response.NewInternalError("Something went wrong"),
		},
		{
			name: "wrapped context.DeadlineExceeded carrying 500 PublicError",
			ctx:  context.Background(),
			err:  fmt.Errorf("%w: %w", response.NewInternalError("Something went wrong"), context.DeadlineExceeded),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events := sentrySpy5673(t)

			gqlErr := tmsgraphql.NewErrorPresenter(false)(tc.ctx, tc.err)

			assert.Equal(t, "DEADLINE_EXCEEDED", gqlErr.Extensions["code"])
			assert.Equal(t, http.StatusGatewayTimeout, gqlErr.Extensions["status"])
			got := events()
			require.Len(t, got, 1)
			assert.Equal(t, sentry.LevelWarning, got[0].Level)
		})
	}
}

// TestGraphQLErrorTracking_RealServerErrorStillAlerts verifies that a genuine
// server failure on a live request still lands in Sentry at Error level.
func TestGraphQLErrorTracking_RealServerErrorStillAlerts(t *testing.T) {
	events := sentrySpy5673(t)

	gqlErr := tmsgraphql.NewErrorPresenter(false)(context.Background(), response.NewInternalError("db connection refused"))

	assert.Equal(t, http.StatusInternalServerError, gqlErr.Extensions["status"])
	got := events()
	require.Len(t, got, 1)
	assert.Equal(t, sentry.LevelError, got[0].Level)
}

// batchFailSchema executes a single GraphQL operation that reports the same
// error across rowCount distinct paths, simulating a failed batched read.
type batchFailSchema struct {
	schema   *ast.Schema
	rowCount int
	err      error
}

func (s batchFailSchema) Schema() *ast.Schema { return s.schema }
func (s batchFailSchema) Complexity(_ context.Context, _, _ string, _ int, _ map[string]any) (int, bool) {
	return 0, false
}
func (s batchFailSchema) Exec(ctx context.Context) graphql.ResponseHandler {
	return func(ctx context.Context) *graphql.Response {
		for i := 0; i < s.rowCount; i++ {
			graphql.AddError(ctx, &gqlerror.Error{
				Err:     s.err,
				Message: s.err.Error(),
				Path:    ast.Path{ast.PathName("drivers"), ast.PathIndex(i), ast.PathName("earlierWeeks")},
			})
		}
		return &graphql.Response{Data: []byte(`{"drivers":null}`)}
	}
}

// TestGraphQLErrorTracking_BatchedReadDeduplicatesPerRequest verifies that one
// failed batched read hitting 50 rows in a single GraphQL request sends exactly
// one Sentry error tagged with affected_rows=50.
func TestGraphQLErrorTracking_BatchedReadDeduplicatesPerRequest(t *testing.T) {
	events := sentrySpy5673(t)

	schema := gqlparser.MustLoadSchema(&ast.Source{Input: `type Query { drivers: String }`})
	srv := tmsgraphql.NewHandler(batchFailSchema{
		schema:   schema,
		rowCount: 50,
		err:      errors.New("db query failed: earlier weeks"),
	}, false)

	req := httptest.NewRequest(http.MethodPost, "/query", bytes.NewBufferString(`{"query":"{ drivers }"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	got := events()
	require.Len(t, got, 1, "50 identical row failures in one request must send 1 Sentry event")
	assert.Equal(t, sentry.LevelError, got[0].Level)
	assert.Equal(t, "50", got[0].Tags["affected_rows"])
}
