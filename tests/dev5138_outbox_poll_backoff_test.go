package tests

import (
	"context"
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
)

// DEV-5138. The relay polled outbox_events every 500ms in every service, idle
// or not: the largest total cost in every database. An empty poll now doubles
// the wait up to outbox.MaxPollInterval; a poll that finds rows drops it back.

// pollRepo is a concurrency-safe outbox table that records when it was polled.
type pollRepo struct {
	mu    sync.Mutex
	rows  []*model.OutboxEvent
	polls []time.Time
}

func (r *pollRepo) FetchPendingBatch(_ context.Context, limit int) ([]*model.OutboxEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.polls = append(r.polls, time.Now())
	if len(r.rows) > limit {
		return append([]*model.OutboxEvent(nil), r.rows[:limit]...), nil
	}
	return append([]*model.OutboxEvent(nil), r.rows...), nil
}

func (r *pollRepo) DeleteBatch(_ context.Context, ids []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	drop := map[string]bool{}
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

func (r *pollRepo) MarkParked(context.Context, []string, string) error { return nil }

func (r *pollRepo) add() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, &model.OutboxEvent{
		ID: uuid.New(), EntityID: uuid.New(), EntityType: "loads", EventType: "UPDATED",
		Payload: model.JSONRaw(`{}`), Status: outbox.StatusPending, CreatedAt: time.Now(),
	})
}

func (r *pollRepo) pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.rows)
}

func (r *pollRepo) pollCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.polls)
}

type fakeTM struct{ tmsdb.TransactionManager }

func (fakeTM) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

type okWriter struct{}

func (okWriter) WriteMessages(context.Context, ...kafkaGo.Message) error { return nil }

func startRelay(t *testing.T, repo *pollRepo, minPoll, maxPoll time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	relay := outbox.NewRelayWithRepository(fakeTM{}, repo, okWriter{}, func(context.Context, error) {}).
		WithPollIntervals(minPoll, maxPoll)
	go relay.Start(ctx)
}

// AC1: empty polls back off up to the 5s cap.
func TestDEV5138_AC1_EmptyPollsBackOffToCap(t *testing.T) {
	assert.Equal(t, 500*time.Millisecond, outbox.MinPollInterval)
	assert.Equal(t, 5*time.Second, outbox.MaxPollInterval)

	want := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	wait := outbox.MinPollInterval
	for i, w := range want {
		wait = outbox.NextPollInterval(wait, outbox.MinPollInterval, outbox.MaxPollInterval, 0)
		assert.Equal(t, w, wait, "empty poll #%d", i+1)
	}
}

// AC1: an idle relay polls far less than once per min interval, and a new
// event is still published within the max backoff.
func TestDEV5138_AC1_IdleRelayPollsRarelyAndStillPublishes(t *testing.T) {
	const minPoll, maxPoll = 10 * time.Millisecond, 80 * time.Millisecond
	repo := &pollRepo{}
	startRelay(t, repo, minPoll, maxPoll)

	time.Sleep(600 * time.Millisecond)
	// Fixed 10ms polling would be ~60 polls; backoff gives 10+20+40+80*6 ≈ 9.
	assert.LessOrEqual(t, repo.pollCount(), 15, "idle relay must back off")

	repo.add()
	assert.Eventually(t, func() bool { return repo.pending() == 0 },
		maxPoll+100*time.Millisecond, 5*time.Millisecond, "event published within max backoff")
}

// AC2: a poll that finds rows resets to the fast interval, so a busy outbox
// polls exactly as before.
func TestDEV5138_AC2_RowsFoundResetsToFastInterval(t *testing.T) {
	for _, cur := range []time.Duration{500 * time.Millisecond, 2 * time.Second, 5 * time.Second} {
		assert.Equal(t, outbox.MinPollInterval,
			outbox.NextPollInterval(cur, outbox.MinPollInterval, outbox.MaxPollInterval, 1), "from %s", cur)
	}

	const minPoll, maxPoll = 10 * time.Millisecond, 200 * time.Millisecond
	repo := &pollRepo{}
	startRelay(t, repo, minPoll, maxPoll)
	time.Sleep(400 * time.Millisecond) // relay is now at the cap

	// Keep feeding events: every poll finds rows, so polls stay at minPoll.
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				repo.add()
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	require.Eventually(t, func() bool { return repo.pollCount() > 0 }, time.Second, 5*time.Millisecond)
	time.Sleep(maxPoll) // first poll after the cap finds rows and resets
	before := repo.pollCount()
	time.Sleep(200 * time.Millisecond)
	close(stop)
	// 200ms at a 10ms interval ≈ 20 polls; at the 200ms cap it would be ~1.
	assert.GreaterOrEqual(t, repo.pollCount()-before, 8, "busy relay polls at the fast interval")
}

// AC3: idle polls per hour drop by >= 80% (steady state: one poll per cap
// instead of one per old 500ms tick).
func TestDEV5138_AC3_IdlePollRateDropsAtLeast80Percent(t *testing.T) {
	oldPerHour := float64(time.Hour / (500 * time.Millisecond))
	newPerHour := float64(time.Hour / outbox.MaxPollInterval)
	assert.GreaterOrEqual(t, 1-newPerHour/oldPerHour, 0.80)
}
