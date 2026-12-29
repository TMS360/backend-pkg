package tmsgraphql

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/errcode"
	"github.com/TMS360/backend-pkg/client/postgresql"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/observability"
	"github.com/TMS360/backend-pkg/response"
	"github.com/TMS360/backend-pkg/validate"
	"github.com/google/uuid"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// grpcPublicError translates a gRPC status error from a downstream subservice
// into a user-facing GraphQL error. A gRPC call that fails across the wire
// arrives here as an opaque status error (often fmt.Errorf-wrapped by the
// resolver), so without this it falls into the 500-class fallback and the
// client sees INTERNAL_SERVER_ERROR for what is a plain user condition
// (bad input, precondition, upstream temporarily down). Only codes a service
// sets deliberately for the caller are mapped; server-fault codes
// (Unknown/Internal/DataLoss/…) return ok=false and stay 500. Uses errors.As so
// a wrapped status is still found. The status Message is surfaced as-is because
// services set it intentionally for these caller-facing codes.
func grpcPublicError(err error) (message, code string, httpStatus int, ok bool) {
	type grpcStatuser interface{ GRPCStatus() *status.Status }
	var gs grpcStatuser
	if !errors.As(err, &gs) {
		return "", "", 0, false
	}
	st := gs.GRPCStatus()
	switch st.Code() {
	case codes.InvalidArgument:
		return st.Message(), "BAD_USER_INPUT", http.StatusBadRequest, true
	case codes.FailedPrecondition:
		return st.Message(), "FAILED_PRECONDITION", http.StatusUnprocessableEntity, true
	case codes.Unavailable:
		return st.Message(), "SERVICE_UNAVAILABLE", http.StatusServiceUnavailable, true
	case codes.NotFound:
		return st.Message(), "NOT_FOUND", http.StatusNotFound, true
	case codes.AlreadyExists:
		return st.Message(), "ALREADY_EXISTS", http.StatusConflict, true
	case codes.PermissionDenied:
		return st.Message(), response.CodeForbidden, http.StatusForbidden, true
	case codes.Unauthenticated:
		return st.Message(), "UNAUTHENTICATED", http.StatusUnauthorized, true
	case codes.ResourceExhausted:
		return st.Message(), "RESOURCE_EXHAUSTED", http.StatusTooManyRequests, true
	default:
		// Unknown, Internal, DataLoss, Unimplemented, Aborted, DeadlineExceeded
		// — server-fault class; keep the 500 handling. Canceled is handled
		// separately by isClientCanceled (a caller abort, not a server fault).
		return "", "", 0, false
	}
}

// isInvalidUUIDInput reports whether err is a UUID parse failure, for example
// gqlgen's UUID scalar rejecting a malformed or empty id argument
// ("invalid UUID length: 0"). That is caller input, not a server fault, so it
// must not fall through to the 500-class fallback, which reports it as a
// Sentry error and masks it as "Internal Server Error".
func isInvalidUUIDInput(err error) bool {
	if uuid.IsInvalidLengthError(err) {
		return true
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		if e.Error() == "invalid UUID format" {
			return true
		}
	}
	return false
}

// statusClientClosedRequest is the de-facto (nginx) status for a request the
// client abandoned before the server responded.
const statusClientClosedRequest = 499

// isClientCanceled reports whether err stems from the caller aborting the
// request (navigation away, router/client cancel) rather than a server fault.
// Such errors are expected noise and must not be captured as Sentry errors.
func isClientCanceled(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	type grpcStatuser interface{ GRPCStatus() *status.Status }
	var gs grpcStatuser
	if errors.As(err, &gs) && gs.GRPCStatus().Code() == codes.Canceled {
		return true
	}
	return ctx != nil && errors.Is(ctx.Err(), context.Canceled)
}

// isParseFailed reports whether err is gqlgen's own "query text could not be
// parsed" error (extensions.code GRAPHQL_PARSE_FAILED). That is a caller
// mistake — a typo, a single word, half a query — never a server fault
// (DEV-5020). Validation failures (GRAPHQL_VALIDATION_FAILED: unknown field or
// type) are deliberately NOT matched: they catch real FE-vs-schema drift
// (DEV-1544) and must keep alerting.
func isParseFailed(err error) bool {
	var gqlErr *gqlerror.Error
	if !errors.As(err, &gqlErr) {
		return false
	}
	code, _ := gqlErr.Extensions["code"].(string)
	return code == errcode.ParseFailed
}

// isInvalidUUID reports whether err came from unmarshaling a malformed or empty
// UUID scalar (graphql.UnmarshalUUID / uuid.Parse). Unwraps the error chain so
// errors wrapped by gqlgen's graphql.ErrorOnPath match reliably without
// matching resolver/DB errors or GraphQL validation failures.
func isInvalidUUID(err error) bool {
	for cur := err; cur != nil; cur = errors.Unwrap(cur) {
		if uuid.IsInvalidLengthError(cur) {
			return true
		}
		msg := cur.Error()
		if msg == "invalid UUID format" ||
			strings.HasPrefix(msg, "invalid urn prefix: ") ||
			strings.HasSuffix(msg, " is not a uuid") {
			return true
		}
	}
	return false
}

// isDeadlineExceeded reports whether err or ctx hit a server-side deadline.
func isDeadlineExceeded(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	type grpcStatuser interface{ GRPCStatus() *status.Status }
	var gs grpcStatuser
	if errors.As(err, &gs) && gs.GRPCStatus().Code() == codes.DeadlineExceeded {
		return true
	}
	return ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// captureFunc / captureWarningFunc report to Sentry at Error / Warning level.
// Indirected through package vars so tests can assert which severity each path
// uses: server faults (5xx) capture as errors, user rejections (4xx) as
// warnings.
var (
	captureFunc            = observability.CaptureWithCtx
	captureWarningFunc     = observability.CaptureWarningWithCtx
	captureTagsFunc        = observability.CaptureWithTags
	captureWarningTagsFunc = observability.CaptureWarningWithTags
)

// NewErrorPresenter creates a consistent error formatter for all services.
// Every emitted error carries `code` and `requestId` in extensions so clients
// can branch on the code (never the message) and quote the request ID for
// support. 5xx errors are captured to Sentry as errors (they alert); 4xx
// PublicErrors are captured as warnings so user friction is queryable without
// paging anyone.
//
// extensions.code precedence, highest first:
//  1. a response.CodedError's ErrorCodeString(), when non-empty — the stable
//     string contract (e.g. "INVOICE_TRANSITION_INVALID");
//  2. PublicError.ErrorCode(), the legacy int (0 unless a service sets it);
//  3. the gRPC-mapped string set, or "INTERNAL_SERVER_ERROR"/"VALIDATION_ERROR".
//
// The payload map from Extensions() can never supply `code` or `status` — those
// two keys are reserved so a caller cannot break the shared contract.
func NewErrorPresenter(isDebug bool) graphql.ErrorPresenterFunc {
	return func(ctx context.Context, err error) *gqlerror.Error {
		requestID := middleware.GetRequestID(ctx)

		if validationErrors := validate.GetValidationErrors(ctx); validationErrors != nil && validationErrors.HasErrors() {
			return &gqlerror.Error{
				Message: "Validation failed",
				Extensions: map[string]interface{}{
					"code":             "VALIDATION_ERROR",
					"requestId":        requestID,
					"validationErrors": validationErrors.ToArray(),
				},
			}
		}

		gqlErr := graphql.DefaultErrorPresenter(ctx, err)

		// 1. Check caller-cancel and deadline BEFORE PublicError so a service
		// that wraps a cancelled/timed-out call into a 500 PublicError still
		// skips error-level Sentry alerts (DEV-5673).
		if isClientCanceled(ctx, err) {
			slog.Debug("GraphQL request canceled by client", "err", err, "path", gqlErr.Path, "request_id", requestID)
			gqlErr.Message = "Request canceled"
			gqlErr.Extensions = map[string]any{
				"code":      "REQUEST_CANCELED",
				"status":    statusClientClosedRequest,
				"requestId": requestID,
			}
			if isDebug {
				gqlErr.Extensions["technical"] = err.Error()
			}
			return gqlErr
		}
		if isDeadlineExceeded(ctx, err) {
			slog.Warn("GraphQL request deadline exceeded", "err", err, "path", gqlErr.Path, "request_id", requestID)
			captureWarning(ctx, err)
			if !isDebug {
				gqlErr.Message = "Request timed out"
				gqlErr.Extensions = map[string]any{
					"code":   "DEADLINE_EXCEEDED",
					"status": http.StatusGatewayTimeout,
				}
			}
			if gqlErr.Extensions == nil {
				gqlErr.Extensions = make(map[string]any)
			}
			gqlErr.Extensions["requestId"] = requestID
			if isDebug {
				gqlErr.Extensions["technical"] = err.Error()
			}
			sanitizeSQLStateMessage(gqlErr, err)
			return gqlErr
		}

		// 2. Check for your custom "PublicError"
		var customErr response.PublicError
		if !errors.As(err, &customErr) || customErr.ErrorStatus() >= http.StatusInternalServerError {
			// Backstop: a raw Postgres constraint or bad-input error is a
			// routine user-input error, not a server fault. Map it to a public
			// 4xx even when wrapped alongside a 500 PublicError so it still
			// returns a clean message — and route it through the same handling
			// below (surfaced as a Sentry warning, not an error).
			if pub, ok := postgresql.AsPublicError(err); ok {
				customErr = pub
			}
		}

		if customErr != nil {
			gqlErr.Message = customErr.UserMessage()
			gqlErr.Extensions = map[string]any{
				"code":   customErr.ErrorCode(),
				"status": customErr.ErrorStatus(),
			}
			// Merge the error's structured payload (if any) so callers can attach
			// details like a blocking resource's id/number that the FE reads
			// directly from extensions instead of parsing the human message.
			// code/status are reserved keys — the payload cannot overwrite them.
			for k, v := range customErr.Extensions() {
				if k == "code" || k == "status" {
					continue
				}
				gqlErr.Extensions[k] = v
			}
			// A CodedError carries a stable machine-readable string code. Applied
			// AFTER the merge loop on purpose: the reserved-key invariant above
			// still holds (a payload map can never shadow `code`), while the code
			// the error was CONSTRUCTED with wins. Without this, extensions.code is
			// customErr.ErrorCode() — an int no constructor populates, so every 4xx
			// ships `"code": 0` and clients are forced to parse the message.
			var coded response.CodedError
			if errors.As(customErr, &coded) {
				if s := coded.ErrorCodeString(); s != "" {
					gqlErr.Extensions["code"] = s
				}
			}
			// 5xx are server faults — capture as errors (they alert). 4xx are
			// user-facing rejections — capture as warnings so friction is
			// queryable in Sentry without paging anyone, unless the rejection
			// opted out via response.Unreported: an expected race the client
			// resolves on its own (DEV-2222) is noise, not friction. The opt-out
			// never applies to 5xx — a server fault is always reported.
			switch {
			case customErr.ErrorStatus() >= http.StatusInternalServerError:
				captureError(ctx, err)
			case response.IsUnreported(err):
				// Deliberately silent: the construction line is already in the logs.
			default:
				captureWarning(ctx, err)
			}
		} else if isInvalidUUIDInput(err) {
			// A malformed/empty UUID in the request (e.g. updateTruck.input.id = "").
			// Present it as a clean 400 instead of masking it as a 500, and still
			// capture it — as a warning with the offending path — so bad callers
			// remain visible in Sentry without paging anyone.
			slog.Warn("GraphQL invalid UUID input", "err", err, "path", gqlErr.Path, "request_id", requestID)
			gqlErr.Message = "Invalid ID: " + err.Error()
			gqlErr.Extensions = map[string]any{
				"code":   "BAD_USER_INPUT",
				"status": http.StatusBadRequest,
			}
			captureWarningFunc(ctx, err)
		} else if msg, code, httpStatus, ok := grpcPublicError(err); ok {
			// A gRPC status from a downstream subservice carrying a caller-facing
			// code (bad input / precondition / upstream unavailable). Present it as
			// a clean user error instead of masking it as a 500. Capture as a
			// warning — user friction, never page.
			gqlErr.Message = msg
			gqlErr.Extensions = map[string]any{"code": code, "status": httpStatus}
			captureWarning(ctx, err)
		} else if isParseFailed(err) {
			// Unreadable query text is a caller mistake (DEV-5020). Keep the
			// parser's own message ("Unexpected Name ...") so the caller sees the
			// real reason, answer 400, and capture as a warning: searchable in
			// Sentry, but off the daily error list.
			slog.Warn("GraphQL query parse failed", "err", err, "request_id", requestID)
			gqlErr.Extensions = map[string]any{
				"code":   errcode.ParseFailed,
				"status": http.StatusBadRequest,
			}
			captureWarning(ctx, err)
		} else if isInvalidUUID(err) {
			// A broken or empty UUID argument/input is a caller input error,
			// never a server fault. Return BAD_USER_INPUT (400) with a clear
			// message naming the invalid ID, and capture as a Sentry warning
			// rather than an error.
			slog.Warn("GraphQL invalid UUID input", "err", err, "path", gqlErr.Path, "request_id", requestID)
			gqlErr.Message = "Invalid ID format: expected a valid UUID"
			gqlErr.Extensions = map[string]any{
				"code":   "BAD_USER_INPUT",
				"status": http.StatusBadRequest,
			}
			captureWarning(ctx, err)
		} else {
			// 3. Unexpected errors — always treat as 500-class.
			slog.Error("GraphQL Internal Error", "err", err, "path", gqlErr.Path, "request_id", requestID)
			captureError(ctx, err)

			if !isDebug {
				gqlErr.Message = "Internal Server Error"
				gqlErr.Extensions = map[string]any{
					"code": "INTERNAL_SERVER_ERROR",
				}
			}
		}

		// 4. Always include requestId so the user/client can quote it.
		if gqlErr.Extensions == nil {
			gqlErr.Extensions = make(map[string]any)
		}
		gqlErr.Extensions["requestId"] = requestID

		// 5. Debug info
		if isDebug {
			gqlErr.Extensions["technical"] = err.Error()
		}

		// 6. Final leak guard: never expose raw SQLSTATE text in the
		// user-facing message on any path (DEV-6372).
		sanitizeSQLStateMessage(gqlErr, err)

		return gqlErr
	}
}

// sanitizeSQLStateMessage replaces gqlErr.Message when it contains raw
// PostgreSQL SQLSTATE text (case-insensitive), even if a service embedded
// err.Error() into a PublicError or isDebug is true (technical details live in
// extensions.technical when isDebug is enabled).
func sanitizeSQLStateMessage(gqlErr *gqlerror.Error, err error) {
	if gqlErr == nil || !strings.Contains(strings.ToUpper(gqlErr.Message), "SQLSTATE") {
		return
	}
	if pub, ok := postgresql.AsPublicError(err); ok {
		gqlErr.Message = pub.UserMessage()
		return
	}
	gqlErr.Message = "Something went wrong. Please try again."
}

// BatchError wraps a batch-wide failure so dataloadgen propagates it to every
// caller. The library only treats a single-element errors slice as a global
// error; returning N errors alongside nil results trips its length check and
// masks the real cause with "bug in fetch function: 0 values returned for N keys".
func BatchError(err error) []error {
	return []error{err}
}

// FillErrors is a helper function to create a slice of errors with the same error repeated n times. This can be useful for batch operations where you want to return the same error for multiple items.
func FillErrors(n int, err error) []error {
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		errs[i] = err
	}
	return errs
}
