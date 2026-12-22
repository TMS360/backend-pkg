package tests

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/eventlog/outbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type wakeableTM struct {
	fakeTM
	mu sync.Mutex
	fn func()
}

func (w *wakeableTM) SetOnOutboxCommit(fn func()) {
	w.mu.Lock()
	w.fn = fn
	w.mu.Unlock()
}

func (w *wakeableTM) fireCommit() {
	w.mu.Lock()
	fn := w.fn
	w.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func TestOutboxWake_IdleRelayPublishesImmediatelyOnWake(t *testing.T) {
	const minPoll, maxPoll = 20 * time.Millisecond, 3 * time.Second
	repo := &pollRepo{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	relay := outbox.NewRelayWithRepository(fakeTM{}, repo, okWriter{}, func(context.Context, error) {}).
		WithPollIntervals(minPoll, maxPoll)
	go relay.Start(ctx)

	// Wait until the relay has backed off past several empty polls (20+40+80+160ms).
	require.Eventually(t, func() bool { return repo.pollCount() >= 4 }, time.Second, 5*time.Millisecond)
	time.Sleep(50 * time.Millisecond)

	repo.add()
	started := time.Now()
	relay.Wake()

	require.Eventually(t, func() bool { return repo.pending() == 0 }, 300*time.Millisecond, 5*time.Millisecond,
		"idle relay must publish immediately on Wake rather than waiting out maxPoll")
	assert.Less(t, time.Since(started), 300*time.Millisecond)
}

func TestOutboxWake_MultipleWakesAreNonBlocking(t *testing.T) {
	relay := outbox.NewRelayWithRepository(fakeTM{}, &pollRepo{}, okWriter{}, func(context.Context, error) {})
	for i := 0; i < 100; i++ {
		relay.Wake()
	}
}

func TestOutboxWake_NewRelayAutoWiresTransactionManager(t *testing.T) {
	const minPoll, maxPoll = 20 * time.Millisecond, 3 * time.Second
	tm := &wakeableTM{}
	repo := &pollRepo{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	relay := outbox.NewRelayWithRepository(tm, repo, okWriter{}, func(context.Context, error) {}).
		WithPollIntervals(minPoll, maxPoll)
	go relay.Start(ctx)

	require.Eventually(t, func() bool { return repo.pollCount() >= 4 }, time.Second, 5*time.Millisecond)
	time.Sleep(50 * time.Millisecond)

	repo.add()
	tm.fireCommit()

	require.Eventually(t, func() bool { return repo.pending() == 0 }, 300*time.Millisecond, 5*time.Millisecond,
		"commit callback wired by NewRelay must wake the idle relay")
}
