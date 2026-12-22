package permissiondenied

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"github.com/segmentio/kafka-go"
)

// Topic is the fixed Kafka topic for permission-denied events consumed by admin-worker.
const Topic = "permission_denials"

// DefaultQueueSize caps in-memory buffering during traffic spikes or Kafka outages.
const DefaultQueueSize = 1024

// Event is the wire contract for permission_denials.
// Intentionally minimal: no request body, arguments, or email.
type Event struct {
	EventID   string  `json:"event_id"`
	UserID    string  `json:"user_id"`
	CompanyID *string `json:"company_id,omitempty"`
	Timestamp string  `json:"timestamp"`
	Message   string  `json:"message"`
	Status    int     `json:"status"`
}

// MessageWriter is the subset of *kafka.Writer used by Sender (swappable in tests).
type MessageWriter interface {
	WriteMessages(ctx context.Context, msgs ...kafka.Message) error
	Close() error
}

// Sender asynchronously ships permission-denied events to Kafka from a bounded queue.
type Sender struct {
	writer      MessageWriter
	ch          chan Event
	done        chan struct{}
	closeOnce   sync.Once
	dropped     atomic.Int64
	reportErr   func(ctx context.Context, err error)
	errInterval time.Duration
	alertMu     sync.Mutex
	lastAlert   time.Time
}

var (
	defaultSender atomic.Pointer[Sender]
	noKafkaOnce   sync.Once
)

// BrokersFromEnv resolves Kafka brokers from KAFKA_BROKERS or KAFKA_HOST/KAFKA_PORT.
func BrokersFromEnv() []string {
	if raw := strings.TrimSpace(os.Getenv("KAFKA_BROKERS")); raw != "" {
		parts := strings.Split(raw, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if host := strings.TrimSpace(os.Getenv("KAFKA_HOST")); host != "" {
		port := strings.TrimSpace(os.Getenv("KAFKA_PORT"))
		if port == "" {
			port = "9092"
		}
		return []string{host + ":" + port}
	}
	return nil
}

// InitFromEnv creates and registers the process-wide sender using env Kafka settings.
// If no Kafka settings are configured, logs once and leaves sending disabled.
func InitFromEnv() *Sender {
	return Init(BrokersFromEnv())
}

// Init creates and registers the process-wide sender for brokers.
func Init(brokers []string) *Sender {
	s := NewSender(brokers)
	SetDefault(s)
	return s
}

// SetDefault replaces the process-wide sender (nil disables sending).
func SetDefault(s *Sender) {
	defaultSender.Store(s)
}

// Default returns the process-wide sender, or nil if disabled.
func Default() *Sender {
	return defaultSender.Load()
}

// NewSender creates a Kafka-backed Sender. Returns nil (logging once) when brokers is empty.
func NewSender(brokers []string) *Sender {
	clean := make([]string, 0, len(brokers))
	for _, b := range brokers {
		if s := strings.TrimSpace(b); s != "" {
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		noKafkaOnce.Do(func() {
			slog.Warn("permission_denials sender disabled: no Kafka brokers configured")
		})
		return nil
	}
	w := &kafka.Writer{
		Addr:                   kafka.TCP(clean...),
		Topic:                  Topic,
		Balancer:               &kafka.Hash{},
		RequiredAcks:           kafka.RequireOne,
		MaxAttempts:            3,
		BatchSize:              100,
		BatchTimeout:           50 * time.Millisecond,
		WriteTimeout:           2 * time.Second,
		Compression:            kafka.Snappy,
		AllowAutoTopicCreation: true,
	}
	return NewSenderWithWriter(w, DefaultQueueSize, time.Minute, nil)
}

// NewSenderWithWriter constructs a Sender with an explicit writer and bounds (for tests).
func NewSenderWithWriter(w MessageWriter, queueSize int, errInterval time.Duration, reportErr func(ctx context.Context, err error)) *Sender {
	if queueSize <= 0 {
		queueSize = DefaultQueueSize
	}
	if errInterval <= 0 {
		errInterval = time.Minute
	}
	if reportErr == nil {
		reportErr = func(_ context.Context, err error) {
			sentry.CaptureException(err)
		}
	}
	s := &Sender{
		writer:      w,
		ch:          make(chan Event, queueSize),
		done:        make(chan struct{}),
		reportErr:   reportErr,
		errInterval: errInterval,
	}
	go s.run()
	return s
}

// Record enqueues a permission-denied event on the default sender without blocking.
func Record(ctx context.Context, userID uuid.UUID, companyID *uuid.UUID, message string, status int) {
	s := Default()
	if s == nil {
		return
	}
	var cid *string
	if companyID != nil && *companyID != uuid.Nil {
		v := companyID.String()
		cid = &v
	}
	s.Send(Event{
		EventID:   uuid.New().String(),
		UserID:    userID.String(),
		CompanyID: cid,
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		Message:   message,
		Status:    status,
	})
}

// Send enqueues ev without blocking. When the queue is full, ev is dropped and logged.
func (s *Sender) Send(ev Event) {
	if s == nil {
		return
	}
	select {
	case s.ch <- ev:
	default:
		n := s.dropped.Add(1)
		slog.Warn("permission_denials queue full, dropping event", "dropped_total", n)
	}
}

// Dropped returns the total number of events dropped due to a full queue.
func (s *Sender) Dropped() int64 {
	if s == nil {
		return 0
	}
	return s.dropped.Load()
}

// Close stops the background goroutine and closes the underlying writer. Safe on nil.
func (s *Sender) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		close(s.ch)
		<-s.done
		if s.writer != nil {
			_ = s.writer.Close()
		}
	})
}

func (s *Sender) run() {
	defer close(s.done)
	defer func() {
		if r := recover(); r != nil {
			slog.Error("permission_denials sender panic recovered", "panic", r)
			sentry.CurrentHub().Recover(r)
		}
	}()

	for ev := range s.ch {
		payload, err := json.Marshal(ev)
		if err != nil {
			slog.Warn("permission_denials marshal failed", "error", err)
			continue
		}
		writeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err = s.writer.WriteMessages(writeCtx, kafka.Message{
			Key:   []byte(ev.UserID),
			Value: payload,
		})
		cancel()
		if err != nil {
			s.maybeReportError(err)
		}
	}
}

func (s *Sender) maybeReportError(err error) {
	now := time.Now()
	s.alertMu.Lock()
	shouldReport := s.lastAlert.IsZero() || now.Sub(s.lastAlert) >= s.errInterval
	if shouldReport {
		s.lastAlert = now
	}
	s.alertMu.Unlock()

	if shouldReport {
		slog.Error("permission_denials kafka write failed", "error", err)
		s.reportErr(context.Background(), err)
	}
}
