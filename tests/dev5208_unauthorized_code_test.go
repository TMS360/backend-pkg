package tests

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/TMS360/backend-pkg/client/tmsgraphql"
	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/response"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DEV-5208 — response.NewUnauthorized (and consts.ErrUnauthorized built on it)
// answered extensions.code 0. It now answers "unauthorized" with the same
// message and the same 401.

func present5208(t *testing.T, err error) (code any, httpStatus any, message string) {
	t.Helper()
	_ = captureSlog(t)
	gqlErr := tmsgraphql.NewErrorPresenter(false)(context.Background(), err)
	require.NotNil(t, gqlErr)
	return gqlErr.Extensions["code"], gqlErr.Extensions["status"], gqlErr.Message
}

func TestDEV5208_NewUnauthorizedSendsCode(t *testing.T) {
	code, st, msg := present5208(t, response.NewUnauthorized("no actor", "sign in required"))
	assert.Equal(t, response.CodeUnauthorized, code)
	assert.Equal(t, "unauthorized", code)
	assert.Equal(t, http.StatusUnauthorized, st)
	assert.Equal(t, "sign in required", msg)
}

// AC2: changelog's admin guard answers consts.ErrUnauthorized.
func TestDEV5208_SharedErrUnauthorizedSendsCode(t *testing.T) {
	code, st, msg := present5208(t, consts.ErrUnauthorized)
	assert.Equal(t, "unauthorized", code)
	assert.Equal(t, http.StatusUnauthorized, st)
	assert.Equal(t, "Unauthorized!", msg)
}

func TestDEV5208_WrappedUnauthorizedKeepsCode(t *testing.T) {
	code, st, msg := present5208(t, fmt.Errorf("resolver: %w", consts.ErrUnauthorized))
	assert.Equal(t, "unauthorized", code)
	assert.Equal(t, http.StatusUnauthorized, st)
	assert.Equal(t, "Unauthorized!", msg)
}

// AC5 guard: the permission refusal keeps FORBIDDEN, never 0.
func TestDEV5208_ForbiddenStillForbidden(t *testing.T) {
	code, st, _ := present5208(t, response.NewForbidden("access denied: missing permission x", "access denied"))
	assert.Equal(t, response.CodeForbidden, code)
	assert.Equal(t, http.StatusForbidden, st)
}
