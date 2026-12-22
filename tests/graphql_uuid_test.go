package tests

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/TMS360/backend-pkg/client/tmsgraphql"
	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"
)

func unmarshalUUIDOnPath(ctx context.Context, v any, path ast.Path) error {
	for _, el := range path {
		switch p := el.(type) {
		case ast.PathName:
			ctx = graphql.WithPathContext(ctx, graphql.NewPathWithField(string(p)))
		case ast.PathIndex:
			ctx = graphql.WithPathContext(ctx, graphql.NewPathWithIndex(int(p)))
		}
	}
	_, err := graphql.UnmarshalUUID(v)
	return graphql.ErrorOnPath(ctx, err)
}

func TestGraphQLInvalidUUID_ReturnsBadUserInputAndWarning(t *testing.T) {
	cases := []struct {
		name  string
		input any
		path  ast.Path
	}{
		{
			name:  "single id non-uuid string",
			input: "not-a-uuid",
			path:  ast.Path{ast.PathName("variable"), ast.PathName("id")},
		},
		{
			name:  "single id short string",
			input: "1",
			path:  ast.Path{ast.PathName("variable"), ast.PathName("id")},
		},
		{
			name:  "single id empty string",
			input: "",
			path:  ast.Path{ast.PathName("variable"), ast.PathName("id")},
		},
		{
			name:  "single id blank string",
			input: "   ",
			path:  ast.Path{ast.PathName("variable"), ast.PathName("id")},
		},
		{
			name:  "single id 36-char bad hex",
			input: "zzzzzzzz-zzzz-zzzz-zzzz-zzzzzzzzzzzz",
			path:  ast.Path{ast.PathName("variable"), ast.PathName("id")},
		},
		{
			name:  "single id bad urn prefix",
			input: "bad:uuid:12345678-1234-1234-1234-123456789012",
			path:  ast.Path{ast.PathName("variable"), ast.PathName("id")},
		},
		{
			name:  "single id non-string scalar",
			input: 12345,
			path:  ast.Path{ast.PathName("variable"), ast.PathName("id")},
		},
		{
			name:  "list of ids with one invalid item",
			input: "not-a-uuid",
			path:  ast.Path{ast.PathName("variable"), ast.PathName("threadIds"), ast.PathIndex(1)},
		},
		{
			name:  "id inside input object",
			input: "not-a-uuid",
			path:  ast.Path{ast.PathName("variable"), ast.PathName("input"), ast.PathName("threadId")},
		},
		{
			name:  "nested attachment fileId inside input",
			input: "",
			path:  ast.Path{ast.PathName("variable"), ast.PathName("input"), ast.PathName("attachments"), ast.PathIndex(0), ast.PathName("fileId")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureSlog(t)
			events := sentrySpy5020(t)

			rawErr := unmarshalUUIDOnPath(context.Background(), tc.input, tc.path)
			require.Error(t, rawErr)

			gqlErr := tmsgraphql.NewErrorPresenter(false)(context.Background(), rawErr)

			assert.Equal(t, "BAD_USER_INPUT", gqlErr.Extensions["code"])
			assert.Equal(t, http.StatusBadRequest, gqlErr.Extensions["status"])
			assert.Contains(t, gqlErr.Extensions, "requestId")
			assert.NotEqual(t, "Internal Server Error", gqlErr.Message)
			assert.Contains(t, gqlErr.Message, "Invalid ID")
			assert.Equal(t, tc.path, gqlErr.Path)

			got := events()
			require.Len(t, got, 1)
			assert.Equal(t, sentry.LevelWarning, got[0].Level)
			assert.NotContains(t, buf.String(), "level=ERROR")
		})
	}
}

func TestGraphQLInvalidUUID_DebugModeStillSetsCodeAndStatus(t *testing.T) {
	_ = captureSlog(t)
	events := sentrySpy5020(t)

	rawErr := unmarshalUUIDOnPath(context.Background(), "not-a-uuid", ast.Path{ast.PathName("variable"), ast.PathName("id")})
	gqlErr := tmsgraphql.NewErrorPresenter(true)(context.Background(), rawErr)

	assert.Equal(t, "BAD_USER_INPUT", gqlErr.Extensions["code"])
	assert.Equal(t, http.StatusBadRequest, gqlErr.Extensions["status"])
	assert.Contains(t, gqlErr.Extensions, "technical")
	got := events()
	require.Len(t, got, 1)
	assert.Equal(t, sentry.LevelWarning, got[0].Level)
}

func TestGraphQLInvalidUUID_RealDBErrorStays500AndSentryError(t *testing.T) {
	_ = captureSlog(t)
	events := sentrySpy5020(t)

	gqlErr := tmsgraphql.NewErrorPresenter(false)(context.Background(), errors.New("dial tcp 10.0.0.5:5432: connect: connection refused"))

	assert.Equal(t, "Internal Server Error", gqlErr.Message)
	assert.Equal(t, "INTERNAL_SERVER_ERROR", gqlErr.Extensions["code"])
	got := events()
	require.Len(t, got, 1)
	assert.Equal(t, sentry.LevelError, got[0].Level)
}

func TestGraphQLInvalidUUID_ValidationFailedStaysSentryError(t *testing.T) {
	_ = captureSlog(t)
	events := sentrySpy5020(t)

	gqlErr := tmsgraphql.NewErrorPresenter(false)(context.Background(), validationError5020(t))

	assert.NotEqual(t, "BAD_USER_INPUT", gqlErr.Extensions["code"])
	got := events()
	require.Len(t, got, 1)
	assert.Equal(t, sentry.LevelError, got[0].Level)
}
