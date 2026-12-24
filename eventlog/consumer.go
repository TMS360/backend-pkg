package eventlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"time"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/eventlog/events"
	"github.com/TMS360/backend-pkg/eventlog/rules"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/observability"
	"github.com/google/uuid"
	"github.com/segmentio/kafka-go"
)

// DefaultFetchMaxWait caps how long Kafka waits to fill MinBytes on a quiet
// topic, keeping small event delivery well under a second instead of kafka-go's
// 10-second default.
const DefaultFetchMaxWait = 300 * time.Millisecond

// SystemHandlerFunc is simpler than ActionFunc because it doesn't need DB config
type SystemHandlerFunc func(ctx context.Context, event events.EventPayload) error

// ActionFunc defines the signature for your business logic functions
type ActionFunc func(ctx context.Context, event events.EventPayload, config json.RawMessage) error

type Consumer struct {
	reader         *kafka.Reader
	engine         *rules.Engine
	systemHandlers map[string][]SystemHandlerFunc // Registry of system handlers
	actions        map[string]ActionFunc          // Registry of executable functions

	retryPark *RetryParkConfig // nil: a failed event is logged and committed (as before DEV-5441)
	parkOwned *kafka.Writer    // the writer EnableRetryPark made, closed by Start
}

func NewConsumer(
	brokers []string,
	groupID string,
	topics []string,
	engine *rules.Engine, // nil switches the legacy event_rules engine off
	systemHandlers map[string][]SystemHandlerFunc, // <--- Add this
	actions map[string]ActionFunc,
) *Consumer {

	// Configure Reader to listen to multiple topics
	reader := kafka.NewReader(kafka.ReaderConfig{
		Brokers:        brokers,
		GroupTopics:    topics, // <--- Listen to "users", "teams", etc.
		GroupID:        groupID,
		MinBytes:       10e3,
		MaxBytes:       10e6,
		MaxWait:        DefaultFetchMaxWait,
		CommitInterval: 1 * time.Second,
	})

	return &Consumer{
		reader:         reader,
		engine:         engine,
		systemHandlers: systemHandlers,
		actions:        actions,
	}
}

// EnableRetryPark turns retry and park on for this consumer (DEV-5441): a
// failed event is tried again in place, then parked on cfg.ParkTopic with its
// reason, and Sentry gets one alert. Without it the consumer works as before:
// a handler error is only logged and the offset is committed.
//
// cfg.ParkTopic defaults to ParkTopic(groupID) and cfg.Writer to a NewWriter on
// the consumer's brokers. The parking topic must exist (the service's
// RequiredTopics). Every handler must be safe to run twice: on a retry, a
// handler of the same event that already worked runs again.
func (c *Consumer) EnableRetryPark(cfg RetryParkConfig) *Consumer {
	rc := c.reader.Config()
	if cfg.ParkTopic == "" {
		cfg.ParkTopic = ParkTopic(rc.GroupID)
	}
	if cfg.Writer == nil {
		c.parkOwned = NewWriter(rc.Brokers)
		cfg.Writer = c.parkOwned
	}
	c.retryPark = &cfg
	return c
}

func (c *Consumer) Start(ctx context.Context) {
	defer c.reader.Close()
	if c.parkOwned != nil {
		defer c.parkOwned.Close()
	}
	defer observability.RecoverGoroutine(ctx)
	log.Printf("Dynamic Dispatcher started for topics: %v", c.reader.Config().GroupTopics)

	for {
		m, err := c.reader.FetchMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			} // Context cancelled
			log.Printf("Consumer fetch error: %v", err)
			observability.CaptureWithCtx(ctx, err)
			time.Sleep(3 * time.Second)
			continue
		}

		if c.retryPark != nil {
			if err := RetryPark(ctx, m, func(ctx context.Context) error { return c.Handle(ctx, m) }, *c.retryPark); err != nil {
				return // shutting down: no commit, the event is read again after the restart
			}
		} else {
			c.handleNoRetry(ctx, m)
		}

		// 3. Commit Offset
		if err := c.reader.CommitMessages(ctx, m); err != nil {
			log.Printf("Failed to commit offset: %v", err)
			observability.CaptureWithCtx(ctx, err)
		}
	}
}

// handleNoRetry is the behaviour without EnableRetryPark, unchanged by DEV-5441:
// a malformed event goes to Sentry, a handler error is only logged.
func (c *Consumer) handleNoRetry(ctx context.Context, m kafka.Message) {
	// 1. Parse Envelope
	var payload events.EventPayload
	if err := json.Unmarshal(m.Value, &payload); err != nil {
		log.Printf("Skipping malformed event: %v", err)
		observability.CaptureWithCtx(ctx, err)
		return
	}

	// 2. Dispatch Logic
	if err := c.dispatch(ctx, payload); err != nil {
		log.Printf("Error dispatching event %s: %v", payload.EventID, err)
	}
}

// Handle parses one Kafka message and runs it through the consumer's handlers
// once. It returns the handlers' errors joined; a malformed payload is a
// Permanent error. Start (with EnableRetryPark) and ResendParked use it.
func (c *Consumer) Handle(ctx context.Context, m kafka.Message) error {
	var payload events.EventPayload
	if err := json.Unmarshal(m.Value, &payload); err != nil {
		return Permanent(fmt.Errorf("malformed event: %w", err))
	}
	return c.dispatch(ctx, payload)
}

// ResendParked sends the consumer's parked events again, through the same
// handlers, after the cause is fixed. A sent event is committed on the group
// "<group>.resend", which marks it as sent. It stops when the parking topic
// has had no new message for idle, or at the first event that still fails
// (that one stays parked). It needs EnableRetryPark.
func (c *Consumer) ResendParked(ctx context.Context, idle time.Duration) (int, error) {
	if c.retryPark == nil {
		return 0, errors.New("eventlog: ResendParked needs EnableRetryPark")
	}
	rc := c.reader.Config()
	r := kafka.NewReader(kafka.ReaderConfig{
		Brokers:     rc.Brokers,
		GroupID:     rc.GroupID + ".resend",
		Topic:       c.retryPark.ParkTopic,
		StartOffset: kafka.FirstOffset,
		MinBytes:    1,
		MaxBytes:    10e6,
		// CommitInterval 0: each commit is synchronous, so "sent" is stored
		// before the next event is sent.
	})
	defer r.Close()
	return ResendFrom(ctx, r, c.Handle, idle)
}

func (c *Consumer) dispatch(ctx context.Context, event events.EventPayload) error {
	handlerKey := fmt.Sprintf("%s.%s", event.EntityType, event.Action)

	slog.DebugContext(ctx, "received event", "event", handlerKey, "id", event.EventID)

	// Default to Nil UUID if it's a system event without a specific actor
	actorID := uuid.Nil
	if event.ActorID != nil {
		actorID = *event.ActorID
	}

	// Create a "Synthetic" Background Actor
	systemActor := &consts.Actor{
		ID:       actorID,
		IsSystem: true, // Flag it as a background process if needed
		Claims: &consts.UserClaims{
			UserID:    actorID,
			CompanyID: event.CompanyID, // Inject the tenant!
		},
	}

	// Wrap the context so the GORM plugin can find it
	ctxWithActor := middleware.WithActor(ctx, systemActor)

	// Handler and action errors are returned joined (DEV-5441). Without
	// EnableRetryPark the caller only logs them, as before.
	var errs []error
	handlerFound := false
	if handlers, exists := c.systemHandlers[handlerKey]; exists {
		handlerFound = true
		for _, handler := range handlers {
			if err := handler(ctxWithActor, event); err != nil {
				log.Printf("❌ System handler execution failed: %v", err)
				errs = append(errs, fmt.Errorf("%s handler: %w", handlerKey, err))
			}
		}
	}

	// A. Find Rules. A nil engine switches the legacy event_rules engine off
	// (services moved to RMS automations): system handlers still run, and no
	// event_rules query is made per event.
	if c.engine == nil {
		if !handlerFound {
			log.Printf("ignored event: %s", handlerKey)
		}
		return errors.Join(errs...)
	}
	matchingRules, err := c.engine.GetMatchingRules(ctx, event.EntityType, event.Action, event.Data)
	if err != nil {
		log.Printf("Error getting matching rules: %v", err)
		return errors.Join(errs...) // Fail-safe: a rules lookup failure does not block event processing
	}

	for _, rule := range matchingRules {
		handler, exists := c.actions[rule.ActionType]
		if !exists {
			continue
		}

		log.Printf("Executing Rule %s -> Action %s", rule.ID, rule.ActionType)
		if err := handler(ctxWithActor, event, json.RawMessage(rule.ActionConfig)); err != nil {
			log.Printf("Action execution failed: %v", err)
			errs = append(errs, fmt.Errorf("rule %s action %s: %w", rule.ID, rule.ActionType, err))
		}
	}

	if !handlerFound {
		slog.DebugContext(ctx, "ignored event", "event", handlerKey)
	}

	return errors.Join(errs...)
}
