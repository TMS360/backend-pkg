package tests

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/eventlog/events"
	"github.com/TMS360/backend-pkg/eventlog/outbox"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/google/uuid"
	kafkaGo "github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type wakeFakeTM struct {
	mu sync.Mutex
	fn func()
}

func (w *wakeFakeTM) WithTransaction(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}
func (w *wakeFakeTM) GetDB(context.Context) *gorm.DB                     { return nil }
func (w *wakeFakeTM) Publish(context.Context, *tmsdb.EventBuilder) error { return nil }
func (w *wakeFakeTM) SetOnOutboxCommit(fn func()) {
	w.mu.Lock()
	w.fn = fn
	w.mu.Unlock()
}
func (w *wakeFakeTM) fireCommit() {
	w.mu.Lock()
	fn := w.fn
	w.mu.Unlock()
	if fn != nil {
		fn()
	}
}

type wakePollRepo struct {
	mu     sync.Mutex
	events []events.OutboxEvent
}

func (p *wakePollRepo) add() {
	p.mu.Lock()
	p.events = append(p.events, events.OutboxEvent{
		ID:         uuid.New(),
		EntityID:   uuid.New(),
		EntityType: "driver",
		Payload:    []byte(`{"ok":true}`),
	})
	p.mu.Unlock()
}

func (p *wakePollRepo) pending() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.events)
}

func (p *wakePollRepo) FetchPendingBatch(_ context.Context, _ int) ([]events.OutboxEvent, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]events.OutboxEvent, len(p.events))
	copy(out, p.events)
	return out, nil
}

func (p *wakePollRepo) DeleteBatch(_ context.Context, ids []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	drop := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		drop[id] = struct{}{}
	}
	kept := p.events[:0]
	for _, ev := range p.events {
		if _, ok := drop[ev.ID.String()]; !ok {
			kept = append(kept, ev)
		}
	}
	p.events = kept
	return nil
}

type wakeOkWriter struct{}

func (wakeOkWriter) WriteMessages(_ context.Context, _ ...kafkaGo.Message) error { return nil }

func TestOutboxWake_IdleRelayPublishesImmediatelyOnWake(t *testing.T) {
	repo := &wakePollRepo{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	relay := outbox.NewRelayWithRepository(&wakeFakeTM{}, repo, wakeOkWriter{}).
		WithPollInterval(3 * time.Second)
	go relay.Start(ctx)
	time.Sleep(30 * time.Millisecond)

	repo.add()
	started := time.Now()
	relay.Wake()

	require.Eventually(t, func() bool { return repo.pending() == 0 }, 300*time.Millisecond, 5*time.Millisecond,
		"idle relay must publish immediately on Wake rather than waiting out pollInterval")
	assert.Less(t, time.Since(started), 300*time.Millisecond)
}

func TestOutboxWake_MultipleWakesAreNonBlocking(t *testing.T) {
	relay := outbox.NewRelayWithRepository(&wakeFakeTM{}, &wakePollRepo{}, wakeOkWriter{})
	for i := 0; i < 100; i++ {
		relay.Wake()
	}
}

func TestOutboxWake_NewRelayAutoWiresTransactionManager(t *testing.T) {
	tm := &wakeFakeTM{}
	repo := &wakePollRepo{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	relay := outbox.NewRelayWithRepository(tm, repo, wakeOkWriter{}).
		WithPollInterval(3 * time.Second)
	go relay.Start(ctx)
	time.Sleep(30 * time.Millisecond)

	repo.add()
	tm.fireCommit()

	require.Eventually(t, func() bool { return repo.pending() == 0 }, 300*time.Millisecond, 5*time.Millisecond,
		"commit callback wired by NewRelay must wake the idle relay")
}
