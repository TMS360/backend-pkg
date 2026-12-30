package tests

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/eventlog/outbox"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/TMS360/backend-pkg/tmsdb/model"
	"github.com/google/uuid"
	kafkaGo "github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type stuckFakeTM struct{ tmsdb.TransactionManager }

func (stuckFakeTM) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

type stuckAlertSpy struct {
	mu   sync.Mutex
	errs []error
}

func (a *stuckAlertSpy) capture(_ context.Context, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.errs = append(a.errs, err)
}

// topicAwareRepo is an in-memory outbox repository that implements
// outbox.TopicFilteredRepository, matching the real Postgres query's effective
// topic expression COALESCE(NULLIF(topic, ”), entity_type) and created_at ASC.
type topicAwareRepo struct {
	mu   sync.Mutex
	rows []*model.OutboxEvent
}

func effectiveTopic(e *model.OutboxEvent) string {
	if e.Topic != "" {
		return e.Topic
	}
	return e.EntityType
}

func (r *topicAwareRepo) FetchPendingBatch(ctx context.Context, limit int) ([]*model.OutboxEvent, error) {
	return r.FetchPendingBatchExcludingTopics(ctx, limit, nil)
}

func (r *topicAwareRepo) FetchPendingBatchExcludingTopics(_ context.Context, limit int, excludeTopics []string) ([]*model.OutboxEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	excluded := make(map[string]struct{}, len(excludeTopics))
	for _, t := range excludeTopics {
		excluded[t] = struct{}{}
	}

	var out []*model.OutboxEvent
	for _, e := range r.rows {
		if e.Status != outbox.StatusPending {
			continue
		}
		if _, skip := excluded[effectiveTopic(e)]; skip {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (r *topicAwareRepo) DeleteBatch(_ context.Context, ids []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	drop := make(map[string]bool, len(ids))
	for _, id := range ids {
		drop[id] = true
	}
	kept := r.rows[:0]
	for _, e := range r.rows {
		if !drop[e.ID.String()] {
			kept = append(kept, e)
		}
	}
	r.rows = kept
	return nil
}

func (r *topicAwareRepo) MarkParked(_ context.Context, ids []string, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, id := range ids {
		for _, e := range r.rows {
			if e.ID.String() == id && e.Status == outbox.StatusPending {
				e.Status = status
			}
		}
	}
	return nil
}

func (r *topicAwareRepo) add(entityType, topicOverride string, entityID uuid.UUID, payload string, at time.Time) *model.OutboxEvent {
	r.mu.Lock()
	defer r.mu.Unlock()

	e := &model.OutboxEvent{
		ID:         uuid.New(),
		EntityID:   entityID,
		EntityType: entityType,
		Topic:      topicOverride,
		EventType:  "UPDATED",
		Payload:    model.JSONRaw(payload),
		Status:     outbox.StatusPending,
		CreatedAt:  at,
	}
	r.rows = append(r.rows, e)
	return e
}

func (r *topicAwareRepo) pendingCount(topic string) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := 0
	for _, e := range r.rows {
		if e.Status == outbox.StatusPending && (topic == "" || effectiveTopic(e) == topic) {
			n++
		}
	}
	return n
}

// dynamicWriter allows tests to toggle missing topics at runtime (AC4).
type dynamicWriter struct {
	mu      sync.Mutex
	missing map[string]error
	written []kafkaGo.Message
	calls   map[string]int
}

func newDynamicWriter(missing map[string]error) *dynamicWriter {
	m := make(map[string]error, len(missing))
	for k, v := range missing {
		m[k] = v
	}
	return &dynamicWriter{missing: m, calls: make(map[string]int)}
}

func (w *dynamicWriter) WriteMessages(_ context.Context, msgs ...kafkaGo.Message) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(msgs) == 0 {
		return nil
	}
	topic := msgs[0].Topic
	w.calls[topic]++
	if err := w.missing[topic]; err != nil {
		return err
	}
	w.written = append(w.written, msgs...)
	return nil
}

func (w *dynamicWriter) createTopic(topic string) {
	w.mu.Lock()
	delete(w.missing, topic)
	w.mu.Unlock()
}

func (w *dynamicWriter) failTopic(topic string, err error) {
	w.mu.Lock()
	w.missing[topic] = err
	w.mu.Unlock()
}

func (w *dynamicWriter) writtenFor(topic string) []kafkaGo.Message {
	w.mu.Lock()
	defer w.mu.Unlock()

	var out []kafkaGo.Message
	for _, m := range w.written {
		if m.Topic == topic {
			out = append(out, m)
		}
	}
	return out
}

func (w *dynamicWriter) callCount(topic string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls[topic]
}

// --- AC1: 100 stuck events of a missing topic do not delay other topics ------

func TestOutboxStuckTopic_AC1_HundredStuckEventsDoNotBlockOtherTopics(t *testing.T) {
	repo := &topicAwareRepo{}
	t0 := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	// 100 oldest events on a missing topic.
	for i := 0; i < 100; i++ {
		repo.add("detention_policies", "", uuid.New(), fmt.Sprintf(`{"seq":%d}`, i), t0.Add(time.Duration(i)*time.Millisecond))
	}
	// 200 newer events on healthy topics (including one with Topic override).
	for i := 0; i < 100; i++ {
		repo.add("trips", "", uuid.New(), fmt.Sprintf(`{"trip":%d}`, i), t0.Add(time.Second+time.Duration(i)*time.Millisecond))
	}
	for i := 0; i < 100; i++ {
		repo.add("customer_comments", "customers", uuid.New(), fmt.Sprintf(`{"cust":%d}`, i), t0.Add(2*time.Second+time.Duration(i)*time.Millisecond))
	}

	w := newDynamicWriter(map[string]error{"detention_policies": kafkaGo.UnknownTopicOrPartition})
	alerts := &stuckAlertSpy{}
	now := t0.Add(5 * time.Second)
	relay := outbox.NewRelayWithRepository(stuckFakeTM{}, repo, w, (&stuckAlertSpy{}).capture).
		WithTopicAlert(alerts.capture).
		WithTopicBackoff(5*time.Second, 60*time.Second).
		WithClock(func() time.Time { return now })

	// 4 batches of 50 drain all 200 healthy events immediately despite 100 stuck rows ahead of them.
	for i := 0; i < 4; i++ {
		require.NoError(t, relay.ProcessBatch(context.Background(), 50))
	}

	assert.Len(t, w.writtenFor("trips"), 100, "all 100 trip events sent without delay")
	assert.Len(t, w.writtenFor("customers"), 100, "all 100 customer events sent without delay")
	assert.Equal(t, 100, repo.pendingCount("detention_policies"), "stuck events stay pending")
	assert.Equal(t, 0, repo.pendingCount("trips"))
	assert.Equal(t, 0, repo.pendingCount("customers"))
	assert.Len(t, alerts.errs, 1, "exactly one alert for the stuck topic")
}

// --- AC2: events of one record keep their written order ----------------------

func TestOutboxStuckTopic_AC2_RecordOrderPreservedForHealthyAndRecoveredTopics(t *testing.T) {
	repo := &topicAwareRepo{}
	t0 := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	stuckRecord := uuid.New()
	healthyRecord := uuid.New()

	// 60 ordered events for one record on the missing topic.
	for i := 0; i < 60; i++ {
		repo.add("detention_policies", "", stuckRecord, fmt.Sprintf(`{"step":%d}`, i), t0.Add(time.Duration(i)*time.Millisecond))
	}
	// 60 ordered events for one record on a healthy topic.
	for i := 0; i < 60; i++ {
		repo.add("trips", "", healthyRecord, fmt.Sprintf(`{"step":%d}`, i), t0.Add(time.Second+time.Duration(i)*time.Millisecond))
	}

	w := newDynamicWriter(map[string]error{"detention_policies": kafkaGo.UnknownTopicOrPartition})
	now := t0.Add(5 * time.Second)
	relay := outbox.NewRelayWithRepository(stuckFakeTM{}, repo, w, (&stuckAlertSpy{}).capture).
		WithTopicAlert((&stuckAlertSpy{}).capture).
		WithTopicBackoff(5*time.Second, 60*time.Second).
		WithClock(func() time.Time { return now })

	// Drain healthy record across 2 batches (50 + 10).
	require.NoError(t, relay.ProcessBatch(context.Background(), 50))
	require.NoError(t, relay.ProcessBatch(context.Background(), 50))

	tripMsgs := w.writtenFor("trips")
	require.Len(t, tripMsgs, 60)
	for i, m := range tripMsgs {
		assert.Equal(t, healthyRecord.String(), string(m.Key))
		assert.Equal(t, fmt.Sprintf(`{"step":%d}`, i), string(m.Value), "healthy record order preserved at %d", i)
	}

	// Create the missing topic and advance clock past cooldown.
	w.createTopic("detention_policies")
	now = now.Add(6 * time.Second)

	require.NoError(t, relay.ProcessBatch(context.Background(), 50))
	require.NoError(t, relay.ProcessBatch(context.Background(), 50))

	policyMsgs := w.writtenFor("detention_policies")
	require.Len(t, policyMsgs, 60)
	for i, m := range policyMsgs {
		assert.Equal(t, stuckRecord.String(), string(m.Key))
		assert.Equal(t, fmt.Sprintf(`{"step":%d}`, i), string(m.Value), "recovered record order preserved at %d", i)
	}
}

// --- AC3: one alert per stuck topic, not one per try -------------------------

func TestOutboxStuckTopic_AC3_OneAlertPerStuckTopicAcrossRetries(t *testing.T) {
	repo := &topicAwareRepo{}
	t0 := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	repo.add("missing_a", "", uuid.New(), `{"a":1}`, t0)
	repo.add("missing_b", "", uuid.New(), `{"b":1}`, t0.Add(time.Millisecond))

	w := newDynamicWriter(map[string]error{
		"missing_a": kafkaGo.UnknownTopicOrPartition,
		"missing_b": kafkaGo.UnknownTopicOrPartition,
	})
	alerts := &stuckAlertSpy{}
	now := t0.Add(time.Second)
	relay := outbox.NewRelayWithRepository(stuckFakeTM{}, repo, w, (&stuckAlertSpy{}).capture).
		WithTopicAlert(alerts.capture).
		WithTopicBackoff(5*time.Second, 20*time.Second).
		WithClock(func() time.Time { return now })

	// First try: both fail -> 1 alert each (2 total).
	require.NoError(t, relay.ProcessBatch(context.Background(), 50))
	require.Len(t, alerts.errs, 2)

	// Advance past cooldown several times (5s, 10s, 20s, 20s): retries happen, no extra alerts.
	for _, step := range []time.Duration{6 * time.Second, 11 * time.Second, 21 * time.Second, 21 * time.Second} {
		now = now.Add(step)
		require.NoError(t, relay.ProcessBatch(context.Background(), 50))
	}

	assert.Equal(t, 5, w.callCount("missing_a"), "topic retried after each cooldown")
	assert.Equal(t, 5, w.callCount("missing_b"), "topic retried after each cooldown")
	assert.Len(t, alerts.errs, 2, "still only one alert per stuck topic")

	// Recover missing_a, then fail it again later -> new outage alerts once.
	w.createTopic("missing_a")
	now = now.Add(21 * time.Second)
	require.NoError(t, relay.ProcessBatch(context.Background(), 50))
	assert.Equal(t, 0, repo.pendingCount("missing_a"))

	w.failTopic("missing_a", kafkaGo.UnknownTopicOrPartition)
	repo.add("missing_a", "", uuid.New(), `{"a":2}`, now)
	require.NoError(t, relay.ProcessBatch(context.Background(), 50))
	assert.Len(t, alerts.errs, 3, "a new outage after recovery alerts once again")
}

// --- AC4: when the topic is created, its events are sent ---------------------

func TestOutboxStuckTopic_AC4_EventsSentOnceTopicIsCreated(t *testing.T) {
	repo := &topicAwareRepo{}
	t0 := time.Now()
	for i := 0; i < 100; i++ {
		repo.add("detention_policies", "", uuid.New(), fmt.Sprintf(`{"i":%d}`, i), t0.Add(time.Duration(i)*time.Microsecond))
	}
	for i := 0; i < 20; i++ {
		repo.add("trips", "", uuid.New(), fmt.Sprintf(`{"t":%d}`, i), t0.Add(time.Second+time.Duration(i)*time.Microsecond))
	}

	w := newDynamicWriter(map[string]error{"detention_policies": kafkaGo.UnknownTopicOrPartition})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	relay := outbox.NewRelayWithRepository(stuckFakeTM{}, repo, w, (&stuckAlertSpy{}).capture).
		WithTopicAlert((&stuckAlertSpy{}).capture).
		WithPollIntervals(10*time.Millisecond, 30*time.Millisecond).
		WithTopicBackoff(40*time.Millisecond, 80*time.Millisecond)
	go relay.Start(ctx)

	// Healthy events drain right away while detention_policies is missing.
	require.Eventually(t, func() bool { return repo.pendingCount("trips") == 0 },
		500*time.Millisecond, 10*time.Millisecond, "healthy topic must drain while missing topic is stuck")
	assert.Equal(t, 100, repo.pendingCount("detention_policies"))

	// Now the missing topic is created in Kafka -> all 100 stuck events drain.
	w.createTopic("detention_policies")
	require.Eventually(t, func() bool { return repo.pendingCount("detention_policies") == 0 },
		time.Second, 10*time.Millisecond, "stuck topic must drain once created")
	assert.Len(t, w.writtenFor("detention_policies"), 100)
}

// --- Repository SQL check ----------------------------------------------------

type stuckSQLCapture struct{ sql []string }

func (s *stuckSQLCapture) LogMode(logger.LogLevel) logger.Interface      { return s }
func (s *stuckSQLCapture) Info(context.Context, string, ...interface{})  {}
func (s *stuckSQLCapture) Warn(context.Context, string, ...interface{})  {}
func (s *stuckSQLCapture) Error(context.Context, string, ...interface{}) {}
func (s *stuckSQLCapture) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	s.sql = append(s.sql, sql)
}

func TestOutboxStuckTopic_RepositorySQL_ExcludesCooledDownTopics(t *testing.T) {
	sqls := &stuckSQLCapture{}
	db, err := gorm.Open(
		postgres.New(postgres.Config{
			DSN:                  "host=127.0.0.1 port=1 user=dryrun dbname=dryrun sslmode=disable",
			PreferSimpleProtocol: true,
		}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true, Logger: sqls},
	)
	require.NoError(t, err)
	tm := tmsdb.NewGormTransactionManager(db, "pkg-test")
	repo := outbox.NewOutboxEventRepository(tm).(outbox.TopicFilteredRepository)
	ctx := context.Background()

	_, err = repo.FetchPendingBatchExcludingTopics(ctx, 50, nil)
	require.NoError(t, err)
	_, err = repo.FetchPendingBatchExcludingTopics(ctx, 50, []string{"detention_policies", "settings"})
	require.NoError(t, err)

	require.Len(t, sqls.sql, 2)
	assert.NotContains(t, sqls.sql[0], "NOT IN", "no exclusion filter when no topics are stuck")
	assert.Contains(t, sqls.sql[1], "status = 'PENDING'")
	assert.Contains(t, sqls.sql[1], "COALESCE(NULLIF(topic, ''), entity_type) NOT IN ('detention_policies','settings')")
	assert.Contains(t, sqls.sql[1], "LIMIT 50")
}
