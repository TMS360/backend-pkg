package tmsgraphql

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

type operationErrorDedupKey struct{}

type dedupKey struct {
	isError bool
	message string
}

type dedupEntry struct {
	isError bool
	err     error
	count   int
}

// operationErrorDedup collapses identical Sentry captures within one GraphQL
// operation so a batched read failing across N rows sends one event with
// affected_rows=N instead of N copies.
type operationErrorDedup struct {
	mu      sync.Mutex
	index   map[dedupKey]int
	entries []dedupEntry
}

func collectOperationErrors(ctx context.Context, next graphql.OperationHandler) graphql.ResponseHandler {
	return next(context.WithValue(ctx, operationErrorDedupKey{}, &operationErrorDedup{
		index: make(map[dedupKey]int),
	}))
}

func flushOperationErrors(ctx context.Context, next graphql.ResponseHandler) *graphql.Response {
	resp := next(ctx)
	d, ok := ctx.Value(operationErrorDedupKey{}).(*operationErrorDedup)
	if !ok {
		return resp
	}
	d.mu.Lock()
	entries := append([]dedupEntry(nil), d.entries...)
	d.entries = nil
	clear(d.index)
	d.mu.Unlock()

	for _, e := range entries {
		if e.count <= 1 {
			if e.isError {
				captureFunc(ctx, e.err)
			} else {
				captureWarningFunc(ctx, e.err)
			}
			continue
		}
		tags := map[string]string{"affected_rows": strconv.Itoa(e.count)}
		if e.isError {
			slog.Error("GraphQL batched error deduplicated", "affected_rows", e.count, "err", e.err)
			captureTagsFunc(ctx, e.err, tags)
		} else {
			slog.Warn("GraphQL batched warning deduplicated", "affected_rows", e.count, "err", e.err)
			captureWarningTagsFunc(ctx, e.err, tags)
		}
	}
	return resp
}

// captureError routes an error-level capture through the per-operation
// deduplicator when present, or directly to captureFunc when the presenter is
// called outside NewHandler.
func captureError(ctx context.Context, err error) {
	if !recordDedupCapture(ctx, true, err) {
		captureFunc(ctx, err)
	}
}

// captureWarning routes a warning-level capture through the per-operation
// deduplicator when present, or directly to captureWarningFunc otherwise.
func captureWarning(ctx context.Context, err error) {
	if !recordDedupCapture(ctx, false, err) {
		captureWarningFunc(ctx, err)
	}
}

func recordDedupCapture(ctx context.Context, isError bool, err error) bool {
	if ctx == nil {
		return false
	}
	d, ok := ctx.Value(operationErrorDedupKey{}).(*operationErrorDedup)
	if !ok {
		return false
	}
	key := dedupKey{isError: isError, message: unwrapErrorKey(err)}
	d.mu.Lock()
	defer d.mu.Unlock()
	if idx, exists := d.index[key]; exists {
		d.entries[idx].count++
		return true
	}
	d.index[key] = len(d.entries)
	d.entries = append(d.entries, dedupEntry{isError: isError, err: err, count: 1})
	return true
}

// unwrapErrorKey extracts the path-independent error text so gqlgen's per-row
// *gqlerror.Error wrappers (e.g. drivers.0.field vs drivers.1.field) collapse
// into one key.
func unwrapErrorKey(err error) string {
	if err == nil {
		return ""
	}
	var ge *gqlerror.Error
	if errors.As(err, &ge) {
		if inner := ge.Unwrap(); inner != nil {
			return inner.Error()
		}
		return ge.Message
	}
	return err.Error()
}
