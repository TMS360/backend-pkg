package tests

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/eventlog"
	"github.com/TMS360/backend-pkg/eventlog/events"
	"github.com/google/uuid"
	kafkaGo "github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DEV-5441. The shared consumer logged a handler error and committed the
// offset: the event was lost. With EnableRetryPark a failed event is retried in
// place, then parked with its reason, Sentry gets one alert, and the next event
// goes on. A dev sends a parked event again with ResendParked.

type fakeParkWriter struct {
	mu       sync.Mutex
	failures int // the first n writes fail
	calls    int
	written  []kafkaGo.Message
}

func (w *fakeParkWriter) WriteMessages(_ context.Context, msgs ...kafkaGo.Message) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	if w.failures > 0 {
		w.failures--
		return errors.New("[3] Unknown Topic Or Partition")
	}
	w.written = append(w.written, msgs...)
	return nil
}

type alerts struct{ errs []error }

func (a *alerts) alert(_ context.Context, err error) { a.errs = append(a.errs, err) }

func dev5441Cfg(w *fakeParkWriter, a *alerts) eventlog.RetryParkConfig {
	return eventlog.RetryParkConfig{Tries: 3, Backoff: time.Millisecond, ParkTopic: "tms-auth-group.park", Writer: w, Alert: a.alert}
}

func dev5441Msg(t *testing.T, action string, offset int64) (kafkaGo.Message, events.EventPayload) {
	t.Helper()
	ev := events.EventPayload{EventID: uuid.New(), EntityType: "drivers", Action: action, EntityID: uuid.New(), Timestamp: time.Now()}
	raw, err := json.Marshal(ev)
	require.NoError(t, err)
	return kafkaGo.Message{Topic: "driver_crews", Partition: 1, Offset: offset, Key: []byte(ev.EntityID.String()), Value: raw}, ev
}

func dev5441Header(m kafkaGo.Message, key string) string {
	for _, h := range m.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

// failingNTimes is a handler that fails its first n runs per event.
func failingNTimes(n int, runs map[uuid.UUID]int) eventlog.SystemHandlerFunc {
	return func(_ context.Context, ev events.EventPayload) error {
		runs[ev.EventID]++
		if runs[ev.EventID] <= n {
			return errors.New("write timeout")
		}
		return nil
	}
}

func newDev5441Consumer(handlers map[string][]eventlog.SystemHandlerFunc, cfg eventlog.RetryParkConfig) *eventlog.Consumer {
	return eventlog.NewConsumer([]string{"localhost:9092"}, "tms-auth-group", []string{"driver_crews"}, nil, handlers, nil).
		EnableRetryPark(cfg)
}

// AC1: the write fails once, then works: the retry handles it, nothing is parked.
func TestDEV5441_FailsOnceThenRetryHandlesIt(t *testing.T) {
	w, a, runs := &fakeParkWriter{}, &alerts{}, map[uuid.UUID]int{}
	c := newDev5441Consumer(map[string][]eventlog.SystemHandlerFunc{"drivers.terminated": {failingNTimes(1, runs)}}, dev5441Cfg(w, a))
	m, ev := dev5441Msg(t, "terminated", 10)

	err := eventlog.RetryPark(context.Background(), m, func(ctx context.Context) error { return c.Handle(ctx, m) }, dev5441Cfg(w, a))

	require.NoError(t, err, "nil means the offset may be committed")
	assert.Equal(t, 2, runs[ev.EventID], "one failure, one retry that worked")
	assert.Empty(t, w.written, "nothing parked")
	assert.Empty(t, a.errs, "no Sentry alert")
}

// AC2: the write keeps failing: parked with event id, topic and error; one alert, not one per try.
func TestDEV5441_KeepsFailingIsParkedWithOneAlert(t *testing.T) {
	w, a, runs := &fakeParkWriter{}, &alerts{}, map[uuid.UUID]int{}
	cfg := dev5441Cfg(w, a)
	c := newDev5441Consumer(map[string][]eventlog.SystemHandlerFunc{"drivers.terminated": {failingNTimes(100, runs)}}, cfg)
	m, ev := dev5441Msg(t, "terminated", 10)

	err := eventlog.RetryPark(context.Background(), m, func(ctx context.Context) error { return c.Handle(ctx, m) }, cfg)

	require.NoError(t, err)
	assert.Equal(t, 3, runs[ev.EventID], "tried Tries times")
	require.Len(t, w.written, 1)
	p := w.written[0]
	assert.Equal(t, "tms-auth-group.park", p.Topic, "parked on the parking topic, never back on driver_crews")
	assert.Equal(t, m.Value, p.Value, "the original event")
	assert.Equal(t, m.Key, p.Key)
	assert.Equal(t, ev.EventID.String(), dev5441Header(p, eventlog.HeaderParkEventID))
	assert.Equal(t, "driver_crews", dev5441Header(p, eventlog.HeaderParkSourceTopic))
	assert.Equal(t, "1", dev5441Header(p, eventlog.HeaderParkSourcePartition))
	assert.Equal(t, "10", dev5441Header(p, eventlog.HeaderParkSourceOffset))
	assert.Equal(t, eventlog.ParkReasonExhausted, dev5441Header(p, eventlog.HeaderParkReason))
	assert.Equal(t, "3", dev5441Header(p, eventlog.HeaderParkTries))
	assert.Contains(t, dev5441Header(p, eventlog.HeaderParkError), "write timeout")
	require.Len(t, a.errs, 1, "one Sentry alert, not one per try")
	assert.Contains(t, a.errs[0].Error(), ev.EventID.String())
	assert.Contains(t, a.errs[0].Error(), "driver_crews")
}

// Edge: a bad payload is parked at once, with no retries.
func TestDEV5441_BadPayloadParkedAtOnce(t *testing.T) {
	w, a := &fakeParkWriter{}, &alerts{}
	cfg := dev5441Cfg(w, a)
	c := newDev5441Consumer(nil, cfg)
	m := kafkaGo.Message{Topic: "driver_crews", Value: []byte("{not json")}
	tries := 0

	err := eventlog.RetryPark(context.Background(), m, func(ctx context.Context) error { tries++; return c.Handle(ctx, m) }, cfg)

	require.NoError(t, err)
	assert.Equal(t, 1, tries)
	require.Len(t, w.written, 1)
	assert.Equal(t, eventlog.ParkReasonPermanent, dev5441Header(w.written[0], eventlog.HeaderParkReason))
	assert.Len(t, a.errs, 1)
}

// AC3: while one event is parked, the next event on the topic is still handled.
func TestDEV5441_NextEventFlowsAfterAPark(t *testing.T) {
	w, a, runs := &fakeParkWriter{}, &alerts{}, map[uuid.UUID]int{}
	cfg := dev5441Cfg(w, a)
	reactivated := 0
	c := newDev5441Consumer(map[string][]eventlog.SystemHandlerFunc{
		"drivers.terminated":  {failingNTimes(100, runs)},
		"drivers.reactivated": {func(context.Context, events.EventPayload) error { reactivated++; return nil }},
	}, cfg)
	bad, _ := dev5441Msg(t, "terminated", 10)
	next, _ := dev5441Msg(t, "reactivated", 11)

	for _, m := range []kafkaGo.Message{bad, next} {
		require.NoError(t, eventlog.RetryPark(context.Background(), m, func(ctx context.Context) error { return c.Handle(ctx, m) }, cfg))
	}

	assert.Len(t, w.written, 1, "only the bad one is parked")
	assert.Equal(t, 1, reactivated, "the later event was handled")
}

// Edge: the parking topic is missing / Kafka refuses the park: the event is
// kept (RetryPark does not return, so nothing is committed), retried, one alert.
func TestDEV5441_ParkRefusedKeepsTheEvent(t *testing.T) {
	w, a := &fakeParkWriter{failures: 2}, &alerts{}
	cfg := dev5441Cfg(w, a)
	m, _ := dev5441Msg(t, "terminated", 10)
	runs := 0

	err := eventlog.RetryPark(context.Background(), m, func(context.Context) error { runs++; return errors.New("down") }, cfg)

	require.NoError(t, err)
	assert.Equal(t, 3, w.calls, "two refused parks, then it worked")
	assert.Len(t, w.written, 1)
	assert.Equal(t, 9, runs, "handler retried in every round")
	require.Len(t, a.errs, 2, "one alert for the refused park, one for the park")
	assert.Contains(t, a.errs[0].Error(), "park on tms-auth-group.park failed")
}

// Edge: a restart in the middle of retrying returns an error, so the caller
// does not commit and the event is read again.
func TestDEV5441_ShutdownMidRetryDoesNotCommit(t *testing.T) {
	w, a := &fakeParkWriter{}, &alerts{}
	cfg := dev5441Cfg(w, a)
	cfg.Backoff = time.Hour
	m, _ := dev5441Msg(t, "terminated", 10)
	ctx, cancel := context.WithCancel(context.Background())

	err := eventlog.RetryPark(ctx, m, func(context.Context) error { cancel(); return errors.New("down") }, cfg)

	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, w.written)
	assert.Empty(t, a.errs)
}

// dispatch now returns the handler errors joined; every handler still runs.
func TestDEV5441_HandleReturnsJoinedHandlerErrors(t *testing.T) {
	second := 0
	c := eventlog.NewConsumer([]string{"localhost:9092"}, "g", []string{"t"}, nil, map[string][]eventlog.SystemHandlerFunc{
		"drivers.terminated": {
			func(context.Context, events.EventPayload) error { return errors.New("first broke") },
			func(context.Context, events.EventPayload) error { second++; return errors.New("second broke") },
		},
	}, nil)
	m, _ := dev5441Msg(t, "terminated", 1)

	err := c.Handle(context.Background(), m)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "first broke")
	assert.Contains(t, err.Error(), "second broke")
	assert.Equal(t, 1, second)
	assert.False(t, eventlog.IsPermanent(err))
	assert.True(t, eventlog.IsPermanent(errors.Join(eventlog.Permanent(errors.New("a")), eventlog.Permanent(errors.New("b")))))
	assert.False(t, eventlog.IsPermanent(errors.Join(eventlog.Permanent(errors.New("a")), errors.New("b"))), "one transient error is worth a retry")
}

type fakeParkReader struct {
	msgs      []kafkaGo.Message
	next      int
	committed []int64
}

func (r *fakeParkReader) FetchMessage(ctx context.Context) (kafkaGo.Message, error) {
	if r.next < len(r.msgs) {
		r.next++
		return r.msgs[r.next-1], nil
	}
	<-ctx.Done()
	return kafkaGo.Message{}, ctx.Err()
}

func (r *fakeParkReader) CommitMessages(_ context.Context, msgs ...kafkaGo.Message) error {
	for _, m := range msgs {
		r.committed = append(r.committed, m.Offset)
	}
	return nil
}

// AC4: after the cause is fixed, the parked event is sent again through the
// same handlers and then marked as sent (committed on the resend group).
func TestDEV5441_ResendParkedEvent(t *testing.T) {
	w, a := &fakeParkWriter{}, &alerts{}
	cfg := dev5441Cfg(w, a)
	broken := true
	blocked := map[uuid.UUID]bool{}
	c := newDev5441Consumer(map[string][]eventlog.SystemHandlerFunc{"drivers.terminated": {func(_ context.Context, ev events.EventPayload) error {
		if broken {
			return errors.New("write timeout")
		}
		blocked[ev.EntityID] = true
		return nil
	}}}, cfg)
	m, ev := dev5441Msg(t, "terminated", 10)
	require.NoError(t, eventlog.RetryPark(context.Background(), m, func(ctx context.Context) error { return c.Handle(ctx, m) }, cfg))
	require.Len(t, w.written, 1)
	parked := w.written[0]
	parked.Offset = 0

	broken = false // the cause is fixed
	r := &fakeParkReader{msgs: []kafkaGo.Message{parked}}
	sent, err := eventlog.ResendFrom(context.Background(), r, c.Handle, 20*time.Millisecond)

	require.NoError(t, err)
	assert.Equal(t, 1, sent)
	assert.True(t, blocked[ev.EntityID], "the driver is blocked")
	assert.Equal(t, []int64{0}, r.committed, "the parked copy is marked as sent")
}

// AC4 edge: an event that still fails stays parked, and nothing after it is
// marked as sent (a later commit would mark it sent too).
func TestDEV5441_ResendStopsAtAStillFailingEvent(t *testing.T) {
	r := &fakeParkReader{msgs: []kafkaGo.Message{{Offset: 0}, {Offset: 1}, {Offset: 2}}}
	sent, err := eventlog.ResendFrom(context.Background(), r, func(_ context.Context, m kafkaGo.Message) error {
		if m.Offset == 1 {
			return errors.New("still broken")
		}
		return nil
	}, 20*time.Millisecond)

	require.Error(t, err)
	assert.Equal(t, 1, sent)
	assert.Equal(t, []int64{0}, r.committed)
}

// AC5: a consumer that does not turn this on keeps today's path (no retry, no
// park writer); ResendParked refuses instead of reading a topic it never parks to.
func TestDEV5441_NotTurnedOnKeepsOldBehaviour(t *testing.T) {
	c := eventlog.NewConsumer([]string{"localhost:9092"}, "tms-files-group", []string{"files"}, nil, nil, nil)
	_, err := c.ResendParked(context.Background(), time.Millisecond)
	require.Error(t, err)
	assert.Equal(t, "tms-files-group.park", eventlog.ParkTopic("tms-files-group"))
}
