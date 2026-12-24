package outbox

import (
	"sort"
	"sync"
	"time"
)

// Topic backoff bounds. When a topic fails to publish (for example because the
// topic does not exist in Kafka yet), it is excluded from pending fetches for
// an exponentially growing cooldown so healthy topics keep draining instead of
// starving behind 50 stuck rows.
const (
	InitialTopicBackoff = 5 * time.Second
	MaxTopicBackoff     = 60 * time.Second
)

type topicFailureState struct {
	nextRetry time.Time
	delay     time.Duration
	alerted   bool
}

// topicBackoff tracks failing topics, their retry cooldowns, and whether an
// alert has already been emitted for the current outage.
type topicBackoff struct {
	mu      sync.Mutex
	initial time.Duration
	max     time.Duration
	topics  map[string]topicFailureState
}

func newTopicBackoff(initial, max time.Duration) *topicBackoff {
	return &topicBackoff{
		initial: initial,
		max:     max,
		topics:  make(map[string]topicFailureState),
	}
}

func (b *topicBackoff) setBounds(initial, max time.Duration) {
	if initial <= 0 || max < initial {
		return
	}
	b.mu.Lock()
	b.initial = initial
	b.max = max
	b.mu.Unlock()
}

// excluded returns the sorted list of topics currently in cooldown at now.
func (b *topicBackoff) excluded(now time.Time) []string {
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.topics) == 0 {
		return nil
	}
	var out []string
	for topic, st := range b.topics {
		if now.Before(st.nextRetry) {
			out = append(out, topic)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// recordFailure puts topic on cooldown and reports whether this failure should
// emit an alert (true only once per stuck period, until the topic recovers).
func (b *topicBackoff) recordFailure(topic string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	st, ok := b.topics[topic]
	if !ok {
		b.topics[topic] = topicFailureState{
			nextRetry: now.Add(b.initial),
			delay:     b.initial,
			alerted:   true,
		}
		return true
	}

	nextDelay := st.delay * 2
	if nextDelay > b.max {
		nextDelay = b.max
	}
	shouldAlert := !st.alerted
	b.topics[topic] = topicFailureState{
		nextRetry: now.Add(nextDelay),
		delay:     nextDelay,
		alerted:   true,
	}
	return shouldAlert
}

// recordSuccess clears any backoff and alert state for topic once it publishes
// again, so a future outage will alert once as expected.
func (b *topicBackoff) recordSuccess(topic string) {
	b.mu.Lock()
	delete(b.topics, topic)
	b.mu.Unlock()
}
