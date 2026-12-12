package eventlog

import (
	"context"
	"encoding/json"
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

// SystemHandlerFunc is simpler than ActionFunc because it doesn't need DB config
type SystemHandlerFunc func(ctx context.Context, event events.EventPayload) error

// ActionFunc defines the signature for your business logic functions
type ActionFunc func(ctx context.Context, event events.EventPayload, config json.RawMessage) error

type Consumer struct {
	reader         *kafka.Reader
	engine         *rules.Engine
	systemHandlers map[string][]SystemHandlerFunc // Registry of system handlers
	actions        map[string]ActionFunc          // Registry of executable functions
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
		CommitInterval: 1 * time.Second,
	})

	return &Consumer{
		reader:         reader,
		engine:         engine,
		systemHandlers: systemHandlers,
		actions:        actions,
	}
}

func (c *Consumer) Start(ctx context.Context) {
	defer c.reader.Close()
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

		// 1. Parse Envelope
		var payload events.EventPayload
		if err := json.Unmarshal(m.Value, &payload); err != nil {
			log.Printf("Skipping malformed event: %v", err)
			observability.CaptureWithCtx(ctx, err)
			commitCtx, cancel := commitContext(ctx)
			_ = c.reader.CommitMessages(commitCtx, m)
			cancel()
			if ctx.Err() != nil {
				return
			}
			continue
		}

		// 2. Dispatch Logic
		if err := c.dispatch(ctx, payload); err != nil {
			log.Printf("Error dispatching event %s: %v", payload.EventID, err)
			observability.CaptureWithCtx(ctx, err)
			// Decide here: Commit anyway? Or retry?
			// Usually safe to commit if it's just a rule failure.
		}

		// 3. Commit Offset. The message has already been processed, so commit it
		// even if shutdown cancelled ctx meanwhile — otherwise the commit fails
		// with context.Canceled and the message is redelivered on restart.
		commitCtx, cancel := commitContext(ctx)
		if err := c.reader.CommitMessages(commitCtx, m); err != nil {
			log.Printf("Failed to commit offset: %v", err)
			observability.CaptureWithCtx(ctx, err)
		}
		cancel()

		// Stop after the in-flight message is committed if shutdown began.
		if ctx.Err() != nil {
			return
		}
	}
}

// commitTimeout bounds how long an offset commit may block, notably during
// shutdown when the parent context is already cancelled.
const commitTimeout = 5 * time.Second

// commitContext returns a context for committing offsets that keeps ctx's
// values but is not cancelled when ctx is, bounded by commitTimeout.
func commitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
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

	handlerFound := false
	if handlers, exists := c.systemHandlers[handlerKey]; exists {
		handlerFound = true
		for _, handler := range handlers {
			if err := handler(ctxWithActor, event); err != nil {
				log.Printf("❌ System handler execution failed: %v", err)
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
		return nil
	}
	matchingRules, err := c.engine.GetMatchingRules(ctx, event.EntityType, event.Action, event.Data)
	if err != nil {
		log.Printf("Error getting matching rules: %v", err)
		return nil // Fail-safe: don't block event processing
	}

	for _, rule := range matchingRules {
		handler, exists := c.actions[rule.ActionType]
		if !exists {
			continue
		}

		log.Printf("Executing Rule %s -> Action %s", rule.ID, rule.ActionType)
		if err := handler(ctxWithActor, event, json.RawMessage(rule.ActionConfig)); err != nil {
			log.Printf("Action execution failed: %v", err)
		}
	}

	if !handlerFound {
		slog.DebugContext(ctx, "ignored event", "event", handlerKey)
	}

	return nil
}
