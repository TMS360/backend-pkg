package tmsdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TMS360/backend-pkg/eventlog/events"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/observability"
	"github.com/TMS360/backend-pkg/tmsdb/model"
	"github.com/TMS360/backend-pkg/utils"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type ctxTransactionKey struct{}
type ctxOutboxDirtyKey struct{}

// GormTransactionManager TransactionManager implementation for GORM
type GormTransactionManager struct {
	db             *gorm.DB
	sourceService  string
	wakeMu         sync.RWMutex
	onOutboxCommit func()
}

func NewGormTransactionManager(db *gorm.DB, sourceService string) TransactionManager {
	return &GormTransactionManager{db: db, sourceService: sourceService}
}

// SetOnOutboxCommit registers a non-blocking callback invoked right after a
// transaction that wrote at least one outbox row commits (or after an
// auto-commit outbox insert). Outbox relays register Wake here so new events
// leave immediately instead of waiting out the idle poll backoff.
func (m *GormTransactionManager) SetOnOutboxCommit(fn func()) {
	m.wakeMu.Lock()
	m.onOutboxCommit = fn
	m.wakeMu.Unlock()
}

func (m *GormTransactionManager) notifyOutboxCommit() {
	m.wakeMu.RLock()
	fn := m.onOutboxCommit
	m.wakeMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// WithTransaction implement interface service.TransactionManager
func (m *GormTransactionManager) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	// Re-entrant: if a transaction is already active on the context, run inside
	// it instead of opening a second connection. A nested WithTransaction on a
	// fresh connection self-deadlocks against the outer tx's row locks — the
	// inner UPDATE waits on a lock the outer holds, while the outer waits in Go
	// for the inner call to return. Postgres can't detect it (outer is
	// idle-in-transaction), so the request hangs to a gateway 504. See DEV-703.
	if _, ok := ctx.Value(ctxTransactionKey{}).(*gorm.DB); ok {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn(ctx)
	}
	var outboxDirty atomic.Bool
	err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		txCtx := context.WithValue(ctx, ctxTransactionKey{}, tx)
		txCtx = context.WithValue(txCtx, ctxOutboxDirtyKey{}, &outboxDirty)
		return fn(txCtx)
	})
	if err == nil && outboxDirty.Load() {
		m.notifyOutboxCommit()
	}
	return err
}

// GetDB извлекает транзакцию или возвращает fallback DB.
func (m *GormTransactionManager) GetDB(ctx context.Context) *gorm.DB {
	if tx, ok := ctx.Value(ctxTransactionKey{}).(*gorm.DB); ok {
		return tx.WithContext(ctx)
	}
	return m.db.WithContext(ctx)
}

// Publish is the legacy shorthand. The published event's root_entity is itself
// (root_entity_type = aggType, root_entity_id = aggID). For nested leaves that
// roll up to a parent aggregate (e.g. trip_events → shipments), use Event(...).
func (m *GormTransactionManager) Publish(ctx context.Context, aggType, evtType string, aggID uuid.UUID, data interface{}, oldData ...interface{}) error {
	b := m.Event(aggType, evtType, aggID).WithData(data)
	if len(oldData) > 0 && oldData[0] != nil {
		b = b.WithOldData(oldData[0])
	}
	return b.Publish(ctx)
}

// Event opens a fluent builder for emitting an event.
func (m *GormTransactionManager) Event(aggType, evtType string, aggID uuid.UUID) *EventBuilder {
	return &EventBuilder{tm: m, aggType: aggType, evtType: evtType, aggID: aggID}
}

// actorIdentity resolves the (actor, company) pair stamped on an event row.
//
// It is a separate function so the regression it carries can be tested without a
// database: DEV-1732 crash-looped backend-workspaces because this resolution read
// actor.Claims.CompanyID directly, and a system actor (cron, scheduler, seeder)
// carries no JWT at all — Claims is nil, not empty. The panic killed the whole
// process, so the HTTP server never stayed up and Apollo could not introspect the
// subgraph. Both returns are nil-able on purpose: an event emitted by a system
// actor legitimately has no company.
//
// A system actor stamps NO actor id (DEV-5501). Its id is the zero uuid, and the
// Activity page reads a row as "System" only when the actor id is empty — a
// stored zero uuid reads there as a person nobody can name. A company-scoped
// system actor (middleware.WithCompanySystemActor) therefore writes a row with
// the company and no actor, which is what a scheduled job or a Kafka message is.
func actorIdentity(ctx context.Context) (actorID, companyID *uuid.UUID) {
	actor, _ := middleware.GetActor(ctx)
	if actor == nil {
		return nil, nil
	}
	if !actor.IsSystem && actor.ID != uuid.Nil {
		actorID = utils.Pointer(actor.ID)
	}
	// GetCompanyID is the nil-safe accessor (same guard notify.go uses); never
	// reach through Claims here.
	if cid := actor.GetCompanyID(); cid != nil {
		companyID = utils.Pointer(*cid)
	}
	return actorID, companyID
}

// errNoCompanyOnActor is the reason a history event is reported lost when the
// run carries no user and no company — a scheduler tick or a Kafka handler that
// never wrapped its context with middleware.WithCompanySystemActor.
var errNoCompanyOnActor = errors.New("no company")

func (m *GormTransactionManager) writeEvent(ctx context.Context, b *EventBuilder) error {
	actorID, companyID := actorIdentity(ctx)

	// Origin (IP + user-agent) кладёт в контекст middleware.IdentifyUser на входе
	// HTTP-запроса. Для событий без запроса (Kafka-консьюмеры, крон, сидеры)
	// контекст пустой -> оба поля nil, а не адрес самого сервиса (DEV-1411).
	var actorIP, userAgent *string
	if origin := middleware.GetClientOrigin(ctx); origin != nil {
		if origin.IP != "" {
			actorIP = utils.Pointer(origin.IP)
		}
		if origin.UserAgent != "" {
			userAgent = utils.Pointer(origin.UserAgent)
		}
	}

	dataBytes, err := json.Marshal(b.data)
	if err != nil {
		return err // marshal-ошибка = реальный баг, до БД, txn не трогает — surface it
	}

	var changes []events.Change
	if b.oldData != nil {
		changes = CalculateChanges(b.oldData, b.data)
	}

	rootType := b.rootType
	rootID := b.rootID
	if rootType == "" {
		rootType = b.aggType
		rootID = b.aggID
	}

	// Sensitivity is assigned on the PRODUCING side so the class travels with the
	// event. An explicit WithSensitivity wins; otherwise classify from the
	// event's structured shape (entity_type + changed field names), never from a
	// rendered label. Empty stays empty only if the producer explicitly set it so.
	sensitivity := b.sensitivity
	if sensitivity == "" {
		changedFields := make([]string, 0, len(changes))
		for _, c := range changes {
			changedFields = append(changedFields, c.Field)
		}
		sensitivity = events.Classify(m.sourceService, b.aggType, b.evtType, changedFields)
	}

	// The caller is always a participant (ACTOR); producers add SUBJECT/AFFECTED/
	// ASSIGNED. Centralised so every emit path stamps the actor identically.
	participants := events.WithActor(b.participants, actorID)

	eventPayload := events.EventPayload{
		SourceService:  m.sourceService,
		EventID:        uuid.New(),
		ActorID:        actorID,
		CompanyID:      companyID,
		EntityType:     b.aggType,
		EntityID:       b.aggID,
		Action:         b.evtType,
		Data:           json.RawMessage(dataBytes),
		Changes:        changes,
		Reason:         b.reason,
		ActorIP:        actorIP,
		CorrelationID:  middleware.GetRequestID(ctx),
		UserAgent:      userAgent,
		Timestamp:      time.Now(),
		RootEntityType: rootType,
		RootEntityID:   rootID,
		Sensitivity:    sensitivity,
		Participants:   participants,
	}

	payloadBytes, err := json.Marshal(eventPayload)
	if err != nil {
		return err
	}

	// Version 7 ids sort in the order they were created. The row id used to be
	// a random v4 from Postgres, so the earliest row for an entity was a coin
	// flip once a second event was written for it.
	rowID, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("outbox: id: %w", err)
	}

	event := &model.OutboxEvent{
		ID:         rowID,
		EntityID:   b.aggID,
		EntityType: b.aggType,
		EventType:  b.evtType,
		Payload:    payloadBytes,
		Status:     "PENDING",
		Topic:      b.topic,
		CreatedAt:  time.Now(),
	}

	// A run with neither a user nor a company writes a row that no tenant read
	// ever returns: the Activity page of every company skips it, so the history
	// is lost even though the insert succeeds. It used to happen in silence —
	// now it is reported like any other lost row, and the caller still saves
	// (DEV-5501). A real user is never reported here, company or not: their id
	// is stamped and the row is theirs to find.
	if actorID == nil && companyID == nil {
		observability.ReportLostHistory(ctx, b.aggType, b.evtType, b.aggID, errNoCompanyOnActor)
	}

	db := m.GetDB(ctx)

	// Savepoint возможен только внутри explicit-транзакции. Если publish вызван
	// вне txn (auto-commit), сохраняем прежнее поведение — просто INSERT.
	// Это же закрывает edge-кейс с вложенными транзакциями: savepoint'ы в PG
	// стекаются на любую глубину, нам достаточно факта "мы в txn".
	inTx := false
	if db.Statement != nil {
		_, inTx = db.Statement.ConnPool.(gorm.TxCommitter)
	}
	if !inTx {
		if err := db.Create(event).Error; err != nil {
			return err
		}
		m.notifyOutboxCommit()
		return nil
	}

	const sp = "publish_sp"
	if err := db.Exec("SAVEPOINT " + sp).Error; err != nil {
		return fmt.Errorf("outbox: savepoint: %w", err)
	}

	if createErr := db.Create(event).Error; createErr != nil {
		// ROLLBACK TO SAVEPOINT снимает aborted-состояние, оставленное упавшим
		// INSERT'ом, и возвращает txn к точке savepoint. Работа каллера до этого — жива.
		if rbErr := db.Exec("ROLLBACK TO SAVEPOINT " + sp).Error; rbErr != nil {
			// Провал rollback-to — единственный по-настоящему невосстановимый случай:
			// txn застряла в abort. Пробрасываем, чтобы каллер откатился чисто.
			return fmt.Errorf("outbox: rollback to savepoint (insert err: %v): %w", createErr, rbErr)
		}
		_ = db.Exec("RELEASE SAVEPOINT " + sp).Error // чистим, чтобы имя не шэдоуило при след. publish в этой же txn

		// Non-fatal by design: лог + nil, каллер коммитит бизнес-данные.
		// Trade-off: этот domain-event теряется — и теперь эта потеря видна
		// в логе И в Sentry, с видом записи, действием и id (DEV-5501).
		observability.ReportLostHistory(ctx, event.EntityType, event.EventType, event.EntityID, createErr)
		return nil
	}

	if err := db.Exec("RELEASE SAVEPOINT " + sp).Error; err != nil {
		// INSERT уже прошёл; невыпущенный savepoint просто доживёт до COMMIT. Не валим каллера.
		log.Printf("outbox: release savepoint after successful insert: %v", err)
	}

	if dirty, ok := ctx.Value(ctxOutboxDirtyKey{}).(*atomic.Bool); ok && dirty != nil {
		dirty.Store(true)
	}

	return nil
}

func (m *GormTransactionManager) Filter(ctx context.Context, model interface{}) *FilterBuilder {
	return newFilterBuilder(m.GetDB(ctx), model)
}

// CalculateChanges compares two structs and returns a list of changes.
//
// Contract: audit change values are scalar-only. Object fields (nested struct,
// map, slice/array of struct, pointer-to-struct) are skipped via
// isAssociationField and MUST NOT produce a Change — an object value renders in
// the activity feed as an unreadable Go map dump (e.g. a whole Shipment struct:
// map[BillToID:<nil> BillingNote:<nil> ...]) that no human can diff by eye.
// Scalars — including time.Time, uuid.UUID ([16]byte) and []byte — still diff.
// This is guaranteed by TestCalculateChanges_* in gorm_tm_test.go; keep it green.
func CalculateChanges(oldVal, newVal interface{}) []events.Change {
	var changes []events.Change

	// 1. Safety check: if either is nil, return empty
	if oldVal == nil || newVal == nil {
		return changes
	}

	// 2. Use reflect.Indirect to safely handle both pointers and direct values
	vOld := reflect.Indirect(reflect.ValueOf(oldVal))
	vNew := reflect.Indirect(reflect.ValueOf(newVal))

	// 3. Ensure both are actually structs and of the same type
	if vOld.Kind() != reflect.Struct || vNew.Kind() != reflect.Struct || vOld.Type() != vNew.Type() {
		return changes
	}

	typeOf := vOld.Type()

	for i := 0; i < vOld.NumField(); i++ {
		field := typeOf.Field(i)

		// Skip unexported fields or fields tagged to be ignored
		if field.PkgPath != "" {
			continue
		}

		// Get the JSON tag (e.g., `json:"first_name,omitempty"`)
		jsonTag := field.Tag.Get("json")
		if jsonTag == "-" || isAssociationField(field.Type) {
			continue // Skip explicitly ignored fields
		}

		// Extract the actual name from the json tag (ignore ",omitempty")
		fieldName := field.Name
		if jsonTag != "" {
			fieldName = strings.Split(jsonTag, ",")[0]
		}

		valOld := vOld.Field(i).Interface()
		valNew := vNew.Field(i).Interface()

		// DeepEqual handles nested structs, arrays, and basic types
		if !reflect.DeepEqual(valOld, valNew) {
			changes = append(changes, events.Change{
				Field:    fieldName,
				OldValue: valOld,
				NewValue: valNew,
			})
		}
	}

	return changes
}

var timeType = reflect.TypeOf(time.Time{})

// associations (pointer-to-struct, struct, slice/map of structs) не являются
// колонками — они утекают в changes как "object -> null", когда old/new
// загружены с разными preload'ами. Трекаем только скаляры.
func isAssociationField(t reflect.Type) bool {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		return t != timeType // time.Time оставляем как скаляр
	case reflect.Slice, reflect.Array:
		elem := t.Elem()
		for elem.Kind() == reflect.Ptr {
			elem = elem.Elem()
		}
		if elem.Kind() == reflect.Uint8 {
			return false // []byte и uuid.UUID([16]byte) — это скаляры
		}
		return elem.Kind() == reflect.Struct
	case reflect.Map:
		return true
	default:
		return false
	}
}
