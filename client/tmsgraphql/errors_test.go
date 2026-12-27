package tmsgraphql

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/TMS360/backend-pkg/client/postgresql"
	"github.com/TMS360/backend-pkg/response"
	"github.com/jackc/pgx/v5/pgconn"
)

// captureSpy counts how many errors hit each Sentry severity path.
type captureSpy struct {
	errors   int
	warnings int
}

// withCaptureSpy swaps both Sentry seams for counters and restores them after
// the test.
func withCaptureSpy(t *testing.T) *captureSpy {
	t.Helper()
	prevErr, prevWarn := captureFunc, captureWarningFunc
	spy := &captureSpy{}
	captureFunc = func(context.Context, error) { spy.errors++ }
	captureWarningFunc = func(context.Context, error) { spy.warnings++ }
	t.Cleanup(func() { captureFunc, captureWarningFunc = prevErr, prevWarn })
	return spy
}

// A bare Postgres constraint violation must degrade to a clean 4xx public
// message and be surfaced as a Sentry WARNING, never an error.
func TestErrorPresenter_BackstopsRawPgError(t *testing.T) {
	spy := withCaptureSpy(t)

	present := NewErrorPresenter(false)
	err := &pgconn.PgError{
		Code:           postgresql.PgForeignKeyViolationCode,
		ConstraintName: "orders_customer_id_fkey",
	}
	gqlErr := present(context.Background(), err)

	if gqlErr.Message == "Internal Server Error" || gqlErr.Message == "" {
		t.Fatalf("Message = %q, want a clean user-facing message", gqlErr.Message)
	}
	if got := gqlErr.Extensions["status"]; got != http.StatusBadRequest {
		t.Errorf("Extensions[status] = %v, want %d", got, http.StatusBadRequest)
	}
	if spy.errors != 0 {
		t.Errorf("error capture called %d times for a 4xx, want 0", spy.errors)
	}
	if spy.warnings != 1 {
		t.Errorf("warning capture called %d times for a 4xx, want 1", spy.warnings)
	}
}

// A 4xx PublicError (e.g. a permission wall) must be a Sentry warning, not an error.
func TestErrorPresenter_PublicError4xxWarns(t *testing.T) {
	spy := withCaptureSpy(t)

	present := NewErrorPresenter(false)
	gqlErr := present(context.Background(), response.NewForbidden("no perm", "You cannot do that."))

	if got := gqlErr.Extensions["status"]; got != http.StatusForbidden {
		t.Errorf("Extensions[status] = %v, want %d", got, http.StatusForbidden)
	}
	if spy.warnings != 1 || spy.errors != 0 {
		t.Errorf("captures = (err:%d, warn:%d), want (0, 1)", spy.errors, spy.warnings)
	}
}

// A 5xx PublicError must be captured as a Sentry error (it alerts), not a warning.
func TestErrorPresenter_PublicError5xxCaptures(t *testing.T) {
	spy := withCaptureSpy(t)

	present := NewErrorPresenter(false)
	gqlErr := present(context.Background(), response.NewInternalError("boom"))

	if got := gqlErr.Extensions["status"]; got != http.StatusInternalServerError {
		t.Errorf("Extensions[status] = %v, want %d", got, http.StatusInternalServerError)
	}
	if spy.errors != 1 || spy.warnings != 0 {
		t.Errorf("captures = (err:%d, warn:%d), want (1, 0)", spy.errors, spy.warnings)
	}
}

// A PublicError with a structured payload must have its extensions merged into
// gqlErr.Extensions on top of code/status — that is the contract the FE reads
// to render, e.g. a link to the blocking resource without parsing the message.
func TestErrorPresenter_MergesPublicErrorExtensions(t *testing.T) {
	withCaptureSpy(t)

	present := NewErrorPresenter(false)
	gqlErr := present(context.Background(), response.NewConflictWithExtensions(
		"tech",
		"user",
		map[string]any{
			"blockingTripId":     "11111111-1111-1111-1111-111111111111",
			"blockingTripNumber": 42,
		},
	))

	if got := gqlErr.Extensions["status"]; got != http.StatusConflict {
		t.Errorf("Extensions[status] = %v, want %d", got, http.StatusConflict)
	}
	if got := gqlErr.Extensions["blockingTripId"]; got != "11111111-1111-1111-1111-111111111111" {
		t.Errorf("Extensions[blockingTripId] = %v, want the uuid string", got)
	}
	if got := gqlErr.Extensions["blockingTripNumber"]; got != 42 {
		t.Errorf("Extensions[blockingTripNumber] = %v, want 42", got)
	}
}

// A payload key of "code" or "status" must not shadow the presenter's own
// values — those two keys are the shared contract every client reads first.
func TestErrorPresenter_ExtensionsCannotOverwriteCodeOrStatus(t *testing.T) {
	withCaptureSpy(t)

	present := NewErrorPresenter(false)
	gqlErr := present(context.Background(), response.NewConflictWithExtensions(
		"tech",
		"user",
		map[string]any{
			"code":   "HIJACKED",
			"status": 200,
			"detail": "ok",
		},
	))

	if got := gqlErr.Extensions["status"]; got != http.StatusConflict {
		t.Errorf("Extensions[status] = %v, want %d — payload must not overwrite", got, http.StatusConflict)
	}
	if got := gqlErr.Extensions["code"]; got == "HIJACKED" {
		t.Errorf("Extensions[code] = %v, payload must not overwrite the reserved code key", got)
	}
	if got := gqlErr.Extensions["detail"]; got != "ok" {
		t.Errorf("Extensions[detail] = %v, want ok — non-reserved keys still pass through", got)
	}
}

// A PublicError constructed without a payload must not add any extra keys to
// extensions — existing callers (NewConflict / NewBadRequest / ...) stay
// wire-compatible.
func TestErrorPresenter_PublicErrorWithoutExtensionsIsUnchanged(t *testing.T) {
	withCaptureSpy(t)

	present := NewErrorPresenter(false)
	gqlErr := present(context.Background(), response.NewConflict("tech", "user"))

	// Expect only the three keys the presenter always writes: code, status, requestId.
	if got, want := len(gqlErr.Extensions), 3; got != want {
		t.Errorf("Extensions has %d keys (%v), want %d", got, gqlErr.Extensions, want)
	}
}

// A CodedError must put its string code in extensions.code, replacing the
// legacy int. This is what lets a client branch on the failure kind instead of
// substring-matching the human message.
func TestErrorPresenter_CodedErrorSetsStringCode(t *testing.T) {
	withCaptureSpy(t)

	present := NewErrorPresenter(false)
	gqlErr := present(context.Background(), response.NewCodedConflict(
		"INVOICE_TRANSITION_INVALID",
		"cannot transition invoice from PAID to SUPERSEDED",
		"This invoice is paid and can't be changed.",
		map[string]any{
			"currentStatus":   "PAID",
			"attemptedStatus": "SUPERSEDED",
		},
	))

	if got := gqlErr.Extensions["code"]; got != "INVOICE_TRANSITION_INVALID" {
		t.Errorf("Extensions[code] = %v, want the string code", got)
	}
	if got := gqlErr.Extensions["status"]; got != http.StatusConflict {
		t.Errorf("Extensions[status] = %v, want %d", got, http.StatusConflict)
	}
	if got := gqlErr.Extensions["currentStatus"]; got != "PAID" {
		t.Errorf("Extensions[currentStatus] = %v, want PAID", got)
	}
	if got := gqlErr.Extensions["attemptedStatus"]; got != "SUPERSEDED" {
		t.Errorf("Extensions[attemptedStatus] = %v, want SUPERSEDED", got)
	}
}

// The string code comes from how the error was CONSTRUCTED, never from its
// payload — the reserved-key invariant must survive the CodedError path too.
func TestErrorPresenter_CodedErrorPayloadStillCannotShadowCode(t *testing.T) {
	withCaptureSpy(t)

	present := NewErrorPresenter(false)
	gqlErr := present(context.Background(), response.NewCodedConflict(
		"REAL_CODE",
		"tech",
		"user",
		map[string]any{"code": "HIJACKED", "status": 200},
	))

	if got := gqlErr.Extensions["code"]; got != "REAL_CODE" {
		t.Errorf("Extensions[code] = %v, want REAL_CODE — payload must not shadow it", got)
	}
	if got := gqlErr.Extensions["status"]; got != http.StatusConflict {
		t.Errorf("Extensions[status] = %v, want %d", got, http.StatusConflict)
	}
}

// An empty string code falls back to the legacy int, so adopting the interface
// is never a breaking change for a caller that does not set a code.
func TestErrorPresenter_EmptyStringCodeFallsBackToInt(t *testing.T) {
	withCaptureSpy(t)

	present := NewErrorPresenter(false)
	gqlErr := present(context.Background(), response.NewCodedError("", "tech", "user", http.StatusConflict, nil))

	if got := gqlErr.Extensions["code"]; got != 0 {
		t.Errorf("Extensions[code] = %v (%T), want the legacy int 0", got, got)
	}
}

// A CodedError found through %w wrapping must still be honoured — services wrap
// domain errors on the way out of the service layer.
func TestErrorPresenter_CodedErrorFoundThroughWrapping(t *testing.T) {
	withCaptureSpy(t)

	present := NewErrorPresenter(false)
	wrapped := fmt.Errorf("service layer: %w", response.NewCodedConflict("WRAPPED_CODE", "tech", "user", nil))
	gqlErr := present(context.Background(), wrapped)

	if got := gqlErr.Extensions["code"]; got != "WRAPPED_CODE" {
		t.Errorf("Extensions[code] = %v, want WRAPPED_CODE through the wrap", got)
	}
}

// A genuinely unexpected (non-Public) error must stay a 500 and be captured as
// an error, never a warning.
func TestErrorPresenter_UnknownErrorCaptures(t *testing.T) {
	spy := withCaptureSpy(t)

	present := NewErrorPresenter(false)
	gqlErr := present(context.Background(), errors.New("boom"))

	if gqlErr.Message != "Internal Server Error" {
		t.Errorf("Message = %q, want %q", gqlErr.Message, "Internal Server Error")
	}
	if got := gqlErr.Extensions["code"]; got != "INTERNAL_SERVER_ERROR" {
		t.Errorf("Extensions[code] = %v, want INTERNAL_SERVER_ERROR", got)
	}
	if spy.errors != 1 || spy.warnings != 0 {
		t.Errorf("captures = (err:%d, warn:%d), want (1, 0)", spy.errors, spy.warnings)
	}
}

// DEV-2222: a rejection marked response.Unreported must reach the client
// unchanged — same status, same user message, same extensions.code — but must
// NOT be reported to Sentry at any severity. This is the optimistic-concurrency
// conflict case: one working user produced 17 Sentry warnings in two hours for
// a refusal the client already resolves with a toast and a refetch.
func TestErrorPresenter_UnreportedSkipsSentry(t *testing.T) {
	spy := withCaptureSpy(t)

	present := NewErrorPresenter(false)
	err := response.Unreported(response.NewCodedConflict(
		"CELL_STALE_WRITE", "stale cell write", "the cell was modified by someone else",
		map[string]any{"currentValue": "winner"},
	))
	gqlErr := present(context.Background(), err)

	if spy.errors != 0 || spy.warnings != 0 {
		t.Errorf("captures = (err:%d, warn:%d), want (0, 0)", spy.errors, spy.warnings)
	}
	if got := gqlErr.Extensions["status"]; got != http.StatusConflict {
		t.Errorf("Extensions[status] = %v, want %d", got, http.StatusConflict)
	}
	if got := gqlErr.Extensions["code"]; got != "CELL_STALE_WRITE" {
		t.Errorf("Extensions[code] = %v, want CELL_STALE_WRITE", got)
	}
	if got := gqlErr.Extensions["currentValue"]; got != "winner" {
		t.Errorf("Extensions[currentValue] = %v, want winner", got)
	}
	if gqlErr.Message != "the cell was modified by someone else" {
		t.Errorf("Message = %q, want the unchanged user message", gqlErr.Message)
	}
}

// The opt-out is per-error, not per-status: an unmarked conflict of the same
// shape still warns, so only the path that asked for silence is silent.
func TestErrorPresenter_UnmarkedConflictStillWarns(t *testing.T) {
	spy := withCaptureSpy(t)

	present := NewErrorPresenter(false)
	present(context.Background(), response.NewCodedConflict(
		"SOME_OTHER_CONFLICT", "tech", "user", nil,
	))

	if spy.warnings != 1 || spy.errors != 0 {
		t.Errorf("captures = (err:%d, warn:%d), want (0, 1)", spy.errors, spy.warnings)
	}
}

// A wrapped Unreported error must still be recognised: services return errors
// through layers that add context with fmt.Errorf("%w").
func TestErrorPresenter_UnreportedSurvivesWrapping(t *testing.T) {
	spy := withCaptureSpy(t)

	present := NewErrorPresenter(false)
	inner := response.Unreported(response.NewCodedConflict("CELL_STALE_WRITE", "tech", "user", nil))
	present(context.Background(), fmt.Errorf("write cell: %w", inner))

	if spy.errors != 0 || spy.warnings != 0 {
		t.Errorf("captures = (err:%d, warn:%d), want (0, 0)", spy.errors, spy.warnings)
	}
}

// The opt-out must never silence a server fault: 5xx is reported even if a
// caller wraps it in Unreported by mistake.
func TestErrorPresenter_UnreportedNeverSilences5xx(t *testing.T) {
	spy := withCaptureSpy(t)

	present := NewErrorPresenter(false)
	present(context.Background(), response.Unreported(response.NewInternalError("boom")))

	if spy.errors != 1 || spy.warnings != 0 {
		t.Errorf("captures = (err:%d, warn:%d), want (1, 0)", spy.errors, spy.warnings)
	}
}

// DEV-6372: class-22 Postgres bad-input codes must map to clean 400 warnings
// without exposing SQLSTATE or column type details.
func TestErrorPresenter_BackstopsPgDataExceptions(t *testing.T) {
	cases := []struct {
		code    string
		message string
		wantMsg string
	}{
		{
			code:    postgresql.PgStringDataRightTruncationCode,
			message: "value too long for type character varying(20)",
			wantMsg: "One of the fields is too long. Shorten your input and try again.",
		},
		{
			code:    postgresql.PgNumericValueOutOfRangeCode,
			message: "numeric field overflow",
			wantMsg: "A number you entered is out of range.",
		},
		{
			code:    postgresql.PgInvalidTextRepresentationCode,
			message: "invalid input syntax for type integer",
			wantMsg: "One of the fields has an invalid format.",
		},
		{
			code:    postgresql.PgInvalidDatetimeFormatCode,
			message: "invalid input syntax for type date",
			wantMsg: "Invalid date or time format.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			spy := withCaptureSpy(t)
			present := NewErrorPresenter(false)

			err := fmt.Errorf("failed to create user: %w", &pgconn.PgError{
				Code:    tc.code,
				Message: tc.message,
			})
			gqlErr := present(context.Background(), err)

			if gqlErr.Message != tc.wantMsg {
				t.Errorf("Message = %q, want %q", gqlErr.Message, tc.wantMsg)
			}
			if got := gqlErr.Extensions["status"]; got != http.StatusBadRequest {
				t.Errorf("Extensions[status] = %v, want %d", got, http.StatusBadRequest)
			}
			if spy.errors != 0 || spy.warnings != 1 {
				t.Errorf("captures = (err:%d, warn:%d), want (0, 1)", spy.errors, spy.warnings)
			}
		})
	}
}

// DEV-6372: wrapping a class-22/23 PgError alongside a 500 PublicError must
// still downgrade to a clean 4xx warning instead of alerting as a 500.
func TestErrorPresenter_Wrapped500WithPgErrorMapsTo400(t *testing.T) {
	spy := withCaptureSpy(t)
	present := NewErrorPresenter(false)

	pgErr := &pgconn.PgError{
		Code:    postgresql.PgStringDataRightTruncationCode,
		Message: "value too long for type character varying(20)",
	}
	err := fmt.Errorf("%w: %w", response.NewInternalError("failed to save"), pgErr)
	gqlErr := present(context.Background(), err)

	if got := gqlErr.Extensions["status"]; got != http.StatusBadRequest {
		t.Errorf("Extensions[status] = %v, want %d", got, http.StatusBadRequest)
	}
	if gqlErr.Message != "One of the fields is too long. Shorten your input and try again." {
		t.Errorf("Message = %q, want clean 22001 message", gqlErr.Message)
	}
	if spy.errors != 0 || spy.warnings != 1 {
		t.Errorf("captures = (err:%d, warn:%d), want (0, 1)", spy.errors, spy.warnings)
	}
}

// DEV-6372: real server/schema Postgres errors (42703, 40001) must remain 500
// error alerts and never leak SQLSTATE into gqlErr.Message even when isDebug
// is true.
func TestErrorPresenter_ServerPgErrorsStay500AndHideSQLState(t *testing.T) {
	for _, isDebug := range []bool{false, true} {
		t.Run(fmt.Sprintf("debug=%v", isDebug), func(t *testing.T) {
			spy := withCaptureSpy(t)
			present := NewErrorPresenter(isDebug)

			err := fmt.Errorf("query failed: %w", &pgconn.PgError{
				Code:    "42703",
				Message: "column foo does not exist",
			})
			gqlErr := present(context.Background(), err)

			if strings.Contains(strings.ToUpper(gqlErr.Message), "SQLSTATE") {
				t.Errorf("Message = %q must not contain SQLSTATE", gqlErr.Message)
			}
			if spy.errors != 1 || spy.warnings != 0 {
				t.Errorf("captures = (err:%d, warn:%d), want (1, 0)", spy.errors, spy.warnings)
			}
			if isDebug {
				tech, _ := gqlErr.Extensions["technical"].(string)
				if !strings.Contains(tech, "42703") {
					t.Errorf("Extensions[technical] = %q, want it to retain SQLSTATE in debug mode", tech)
				}
			}
		})
	}
}

// DEV-6372: even if a service embeds raw SQLSTATE text directly into a
// PublicError user message, the presenter must strip it before returning to
// the client (for both isDebug=false and isDebug=true).
func TestErrorPresenter_SanitizesSQLStateInPublicErrorMessage(t *testing.T) {
	for _, isDebug := range []bool{false, true} {
		t.Run(fmt.Sprintf("debug=%v", isDebug), func(t *testing.T) {
			withCaptureSpy(t)
			present := NewErrorPresenter(isDebug)

			err := response.NewBadRequest(
				"tech detail",
				"failed to create user: ERROR: value too long (sqlstate 22001)",
			)
			gqlErr := present(context.Background(), err)

			if strings.Contains(strings.ToUpper(gqlErr.Message), "SQLSTATE") {
				t.Errorf("Message = %q must not contain SQLSTATE", gqlErr.Message)
			}
			if gqlErr.Message != "Something went wrong. Please try again." {
				t.Errorf("Message = %q, want generic fallback message", gqlErr.Message)
			}
		})
	}
}
