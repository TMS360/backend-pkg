package eventlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/TMS360/backend-pkg/observability"
	"github.com/segmentio/kafka-go"
)

// Retry and park (DEV-5441). A consumer that turns this on retries a failed
// event in place a few times, with a pause, so partition order is kept. If it
// still fails, the original message is written to the service's parking topic
// with the reason in headers, Sentry gets one alert, and the consumer goes on.
// The parked event is never re-published to its source topic: every other
// service would get it again. A dev sends it again with ResendParked.

const (
	DefaultRetryTries   = 5
	DefaultRetryBackoff = time.Second

	// Headers on a parked message. The value and key are the original ones.
	HeaderParkReason          = "park-reason" // ParkReasonExhausted | ParkReasonPermanent
	HeaderParkError           = "park-error"
	HeaderParkSourceTopic     = "park-source-topic"
	HeaderParkSourcePartition = "park-source-partition"
	HeaderParkSourceOffset    = "park-source-offset"
	HeaderParkTries           = "park-tries"
	HeaderParkEventID         = "park-event-id"

	ParkReasonExhausted = "exhausted" // every try failed
	ParkReasonPermanent = "permanent" // an error that can never pass (bad payload)
)

// ParkTopic is the parking topic name of a consumer group: "<group>.park".
func ParkTopic(groupID string) string { return groupID + ".park" }

// MessageWriter is the part of *kafka.Writer RetryPark needs.
type MessageWriter interface {
	WriteMessages(ctx context.Context, msgs ...kafka.Message) error
}

// RetryParkConfig turns retry and park on. Zero values take the defaults.
type RetryParkConfig struct {
	Tries     int           // handler runs before the event is parked (default 5)
	Backoff   time.Duration // pause before try n+1 is Backoff*n (default 1s)
	ParkTopic string        // required for RetryPark; Consumer.EnableRetryPark defaults it to ParkTopic(group)
	Writer    MessageWriter // required for RetryPark; Consumer.EnableRetryPark defaults it to NewWriter(brokers)
	// Alert reports a parked event, or a park that Kafka refused, once.
	// nil sends it to Sentry (observability.CaptureWithCtx).
	Alert func(ctx context.Context, err error)
}

func (c RetryParkConfig) withDefaults() RetryParkConfig {
	if c.Tries < 1 {
		c.Tries = DefaultRetryTries
	}
	if c.Backoff <= 0 {
		c.Backoff = DefaultRetryBackoff
	}
	if c.Alert == nil {
		c.Alert = observability.CaptureWithCtx
	}
	return c
}

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks an error that can never pass, such as a bad payload. RetryPark
// parks the event at once, with no retries.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err: err}
}

// IsPermanent reports whether err was marked with Permanent. For errors joined
// with errors.Join (several handlers of one event), every one must be
// permanent: one transient error is still worth a retry.
func IsPermanent(err error) bool {
	if err == nil {
		return false
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		errs := j.Unwrap()
		for _, e := range errs {
			if !IsPermanent(e) {
				return false
			}
		}
		return len(errs) > 0
	}
	var p permanentError
	return errors.As(err, &p)
}

// RetryPark runs handle for message m until it passes, the tries run out, or it
// returns a Permanent error; then it parks m on cfg.ParkTopic and alerts once.
//
// It returns nil when m may be committed: it was handled or it was parked. It
// returns an error only when ctx is cancelled first (shutdown); the caller must
// not commit then, so the event is read again after the restart.
//
// If the park itself fails (missing topic, Kafka refuses), the event is not
// dropped: RetryPark alerts once and starts over (handle again, then park
// again) until one of them works or ctx is cancelled.
//
// A service consumer with its own kafka.Reader loop uses it like this:
//
//	m, err := reader.FetchMessage(ctx)
//	...
//	if err := eventlog.RetryPark(ctx, m, func(ctx context.Context) error { return handle(ctx, m) }, cfg); err != nil {
//		return // shutting down: no commit
//	}
//	_ = reader.CommitMessages(ctx, m)
func RetryPark(ctx context.Context, m kafka.Message, handle func(context.Context) error, cfg RetryParkConfig) error {
	cfg = cfg.withDefaults()
	if cfg.Writer == nil || cfg.ParkTopic == "" {
		return errors.New("eventlog.RetryPark: Writer and ParkTopic are required")
	}
	eventID := messageEventID(m)
	parkFailAlerted := false
	for {
		tries, err := 0, error(nil)
		for tries < cfg.Tries {
			tries++
			if err = handle(ctx); err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if IsPermanent(err) {
				break
			}
			slog.WarnContext(ctx, "kafka event failed, will retry",
				"topic", m.Topic, "partition", m.Partition, "offset", m.Offset,
				"event_id", eventID, "try", tries, "of", cfg.Tries, "error", err)
			if tries < cfg.Tries && !sleepCtx(ctx, cfg.Backoff*time.Duration(tries)) {
				return ctx.Err()
			}
		}

		reason := ParkReasonExhausted
		if IsPermanent(err) {
			reason = ParkReasonPermanent
		}
		parkErr := cfg.Writer.WriteMessages(ctx, parkedMessage(m, cfg.ParkTopic, reason, err, tries, eventID))
		if parkErr == nil {
			slog.ErrorContext(ctx, "kafka event parked",
				"park_topic", cfg.ParkTopic, "topic", m.Topic, "partition", m.Partition, "offset", m.Offset,
				"event_id", eventID, "reason", reason, "tries", tries, "error", err)
			cfg.Alert(ctx, fmt.Errorf("kafka event parked on %s: topic=%s partition=%d offset=%d event_id=%s reason=%s tries=%d: %w",
				cfg.ParkTopic, m.Topic, m.Partition, m.Offset, eventID, reason, tries, err))
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.ErrorContext(ctx, "kafka park failed, event kept (not committed), retrying",
			"park_topic", cfg.ParkTopic, "topic", m.Topic, "partition", m.Partition, "offset", m.Offset,
			"event_id", eventID, "error", parkErr)
		if !parkFailAlerted {
			parkFailAlerted = true
			cfg.Alert(ctx, fmt.Errorf("kafka park on %s failed, event kept and retried: topic=%s partition=%d offset=%d event_id=%s: %w",
				cfg.ParkTopic, m.Topic, m.Partition, m.Offset, eventID, parkErr))
		}
		if !sleepCtx(ctx, cfg.Backoff*time.Duration(cfg.Tries)) {
			return ctx.Err()
		}
	}
}

func parkedMessage(m kafka.Message, parkTopic, reason string, err error, tries int, eventID string) kafka.Message {
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	return kafka.Message{
		Topic: parkTopic,
		Key:   m.Key,
		Value: m.Value,
		Headers: append(append([]kafka.Header(nil), m.Headers...),
			kafka.Header{Key: HeaderParkReason, Value: []byte(reason)},
			kafka.Header{Key: HeaderParkError, Value: []byte(errText)},
			kafka.Header{Key: HeaderParkSourceTopic, Value: []byte(m.Topic)},
			kafka.Header{Key: HeaderParkSourcePartition, Value: []byte(strconv.Itoa(m.Partition))},
			kafka.Header{Key: HeaderParkSourceOffset, Value: []byte(strconv.FormatInt(m.Offset, 10))},
			kafka.Header{Key: HeaderParkTries, Value: []byte(strconv.Itoa(tries))},
			kafka.Header{Key: HeaderParkEventID, Value: []byte(eventID)},
		),
	}
}

// messageEventID reads "event_id" from a JSON value, for logs and alerts. Empty
// when the value is not JSON or has none.
func messageEventID(m kafka.Message) string {
	var v struct {
		EventID json.RawMessage `json:"event_id"`
	}
	if json.Unmarshal(m.Value, &v) != nil || len(v.EventID) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.EventID, &s) == nil {
		return s
	}
	return string(v.EventID)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ParkReader is the part of *kafka.Reader ResendFrom needs.
type ParkReader interface {
	FetchMessage(ctx context.Context) (kafka.Message, error)
	CommitMessages(ctx context.Context, msgs ...kafka.Message) error
}

// ResendFrom reads parked messages from r and runs each through handle once.
// A message that passes is committed, which marks it as sent: the next resend
// starts after it. It stops at the first message that still fails and leaves
// it (and everything after it) parked: committing a later offset would mark
// the failed one as sent too. It also stops when no message arrives for idle
// (the parking topic is drained).
func ResendFrom(ctx context.Context, r ParkReader, handle func(context.Context, kafka.Message) error, idle time.Duration) (sent int, err error) {
	for {
		fetchCtx, cancel := context.WithTimeout(ctx, idle)
		m, err := r.FetchMessage(fetchCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return sent, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return sent, nil // drained
			}
			return sent, err
		}
		if err := handle(ctx, m); err != nil {
			return sent, fmt.Errorf("parked event %s (park offset %d) still fails, left parked: %w",
				headerValue(m, HeaderParkEventID), m.Offset, err)
		}
		if err := r.CommitMessages(ctx, m); err != nil {
			return sent, fmt.Errorf("parked event %s was sent but not marked as sent: %w", headerValue(m, HeaderParkEventID), err)
		}
		sent++
		slog.InfoContext(ctx, "parked kafka event sent again",
			"event_id", headerValue(m, HeaderParkEventID), "source_topic", headerValue(m, HeaderParkSourceTopic),
			"park_offset", m.Offset)
	}
}

func headerValue(m kafka.Message, key string) string {
	for _, h := range m.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}
