package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/client/tmsgraphql"
	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/eventlog/permissiondenied"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type spyDenialWriter struct {
	mu      sync.Mutex
	msgs    []kafka.Message
	err     error
	blockCh chan struct{}
}

func (w *spyDenialWriter) WriteMessages(_ context.Context, msgs ...kafka.Message) error {
	if w.blockCh != nil {
		<-w.blockCh
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	w.msgs = append(w.msgs, msgs...)
	return nil
}

func (w *spyDenialWriter) Close() error { return nil }

func (w *spyDenialWriter) messages() []kafka.Message {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]kafka.Message(nil), w.msgs...)
}

func ctxWithActor(actor *consts.Actor, perms []string, unresolved bool) context.Context {
	ctx := consts.WithActor(context.Background(), actor)
	ctx = consts.WithUserPerms(ctx, perms)
	if unresolved {
		ctx = context.WithValue(ctx, consts.PermsUnresolvedCtx, true)
	}
	return ctx
}

func TestPermissionDenials_GraphQLAndRESTEmitOnlyReal403(t *testing.T) {
	gin.SetMode(gin.TestMode)
	writer := &spyDenialWriter{}
	sender := permissiondenied.NewSenderWithWriter(writer, 64, time.Minute, func(context.Context, error) {})
	permissiondenied.SetDefault(sender)
	t.Cleanup(func() {
		permissiondenied.SetDefault(nil)
		sender.Close()
	})

	userID := uuid.New()
	companyID := uuid.New()
	regularActor := &consts.Actor{
		ID:     userID,
		Claims: &consts.UserClaims{UserID: userID, CompanyID: &companyID, Roles: []string{string(enums.UserRoleDispatcher)}},
	}

	// AC1: GraphQL real 403 emits event with exact message & status 403.
	gqlCtx := ctxWithActor(regularActor, []string{"loads.view"}, false)
	_, err := tmsgraphql.HasPermDirective(gqlCtx, nil, func(context.Context) (interface{}, error) {
		return "ok", nil
	}, []string{"accounting.invoices.view"})
	require.Error(t, err)

	// AC2: REST real 403 emits event with exact message & status 403.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/invoices", nil).WithContext(gqlCtx)
	middleware.RequirePerms("accounting.invoices.view")(c)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// AC3: 503 lookup failure emits nothing on GraphQL or REST.
	unresolvedCtx := ctxWithActor(regularActor, nil, true)
	_, err = tmsgraphql.HasPermDirective(unresolvedCtx, nil, func(context.Context) (interface{}, error) {
		return "ok", nil
	}, []string{"accounting.invoices.view"})
	require.Error(t, err)
	rec503 := httptest.NewRecorder()
	c503, _ := gin.CreateTestContext(rec503)
	c503.Request = httptest.NewRequest(http.MethodGet, "/api/invoices", nil).WithContext(unresolvedCtx)
	middleware.RequirePerms("accounting.invoices.view")(c503)
	assert.Equal(t, http.StatusServiceUnavailable, rec503.Code)

	// AC5: super admin & share-link guest emit nothing.
	superActor := &consts.Actor{
		ID:     uuid.New(),
		Claims: &consts.UserClaims{CompanyID: &companyID, Roles: []string{string(enums.UserRoleSuperAdmin)}},
	}
	guestActor := &consts.Actor{ID: uuid.New(), IsGuest: true}

	_, err = tmsgraphql.HasPermDirective(ctxWithActor(superActor, nil, false), nil, func(context.Context) (interface{}, error) {
		return "ok", nil
	}, []string{"accounting.invoices.view"})
	require.NoError(t, err)
	_, err = tmsgraphql.HasPermDirective(ctxWithActor(guestActor, nil, false), nil, func(context.Context) (interface{}, error) {
		return "ok", nil
	}, []string{"accounting.invoices.view"})
	require.Error(t, err)

	recGuest := httptest.NewRecorder()
	cGuest, _ := gin.CreateTestContext(recGuest)
	cGuest.Request = httptest.NewRequest(http.MethodGet, "/api/invoices", nil).WithContext(ctxWithActor(guestActor, nil, false))
	middleware.RequirePerms("accounting.invoices.view")(cGuest)
	assert.Equal(t, http.StatusForbidden, recGuest.Code)

	require.Eventually(t, func() bool { return len(writer.messages()) == 2 }, time.Second, 10*time.Millisecond)
	msgs := writer.messages()
	require.Len(t, msgs, 2)

	// AC7: verify exact JSON keys (no body, args, or email).
	for i, wantMsg := range []string{
		"access denied: missing permission: accounting.invoices.view",
		"Forbidden: missing permission",
	} {
		var raw map[string]any
		require.NoError(t, json.Unmarshal(msgs[i].Value, &raw))
		assert.ElementsMatch(t, []string{"event_id", "user_id", "company_id", "timestamp", "message", "status"}, mapKeys(raw))
		assert.Equal(t, userID.String(), raw["user_id"])
		assert.Equal(t, companyID.String(), raw["company_id"])
		assert.Equal(t, wantMsg, raw["message"])
		assert.Equal(t, float64(http.StatusForbidden), raw["status"])
		assert.NotEmpty(t, raw["event_id"])
		_, parseErr := time.Parse(time.RFC3339Nano, raw["timestamp"].(string))
		assert.NoError(t, parseErr)
	}
}

func TestPermissionDenials_KafkaDownRateLimitsAlertsAndNeverBlocks(t *testing.T) {
	writer := &spyDenialWriter{err: errors.New("broker refused connection")}
	var alerts atomic.Int32
	sender := permissiondenied.NewSenderWithWriter(writer, 16, time.Minute, func(context.Context, error) {
		alerts.Add(1)
	})
	defer sender.Close()

	start := time.Now()
	for i := 0; i < 10; i++ {
		sender.Send(permissiondenied.Event{
			EventID:   uuid.New().String(),
			UserID:    uuid.New().String(),
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			Message:   "Forbidden: missing permission",
			Status:    http.StatusForbidden,
		})
	}
	assert.Less(t, time.Since(start), 50*time.Millisecond, "Send must never block on Kafka")

	sender.Close()
	assert.Equal(t, int32(1), alerts.Load(), "Kafka outage must alert at most once per minute per service")
}

func TestPermissionDenials_QueueFullDropsWithoutBlocking(t *testing.T) {
	block := make(chan struct{})
	writer := &spyDenialWriter{blockCh: block}
	sender := permissiondenied.NewSenderWithWriter(writer, 2, time.Minute, func(context.Context, error) {})

	for i := 0; i < 20; i++ {
		sender.Send(permissiondenied.Event{
			EventID:   uuid.New().String(),
			UserID:    uuid.New().String(),
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			Message:   "Forbidden: missing permission",
			Status:    http.StatusForbidden,
		})
	}
	assert.Greater(t, sender.Dropped(), int64(0), "events past queue cap must be dropped and counted")

	close(block)
	sender.Close()
}

func TestPermissionDenials_EmptyBrokersDisablesCleanly(t *testing.T) {
	s := permissiondenied.NewSender(nil)
	assert.Nil(t, s)
	s.Close() // nil-safe
}

func mapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
