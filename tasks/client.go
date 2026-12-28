// Package tasks is the shared client (DEV-1666) for the tasks producer gRPC API
// (CreateTask / ResolveTask, shipped by DEV-1035). Any backend service — the
// rule engine, load, messaging, compliance — opens and closes a rule-driven
// task through this one client instead of copying protobuf dial glue.
//
// Auth and tenancy travel exactly like every other internal service-to-service
// call: nothing goes in the request body. The caller puts an Actor in the
// context (a real user's Actor, or a system Actor for cron / Kafka / rule-engine
// work) and middleware.AuthClientInterceptor attaches the JWT — or, for a system
// Actor, x-internal-token + x-actor-id + x-company-id — to the outgoing
// metadata. The tasks service's AuthServerInterceptor reconstructs the actor and
// scopes the write to that company, so a wrong company context can never create
// a task another company can see.
//
// Config (same names as other internal hosts):
//
//	TASKS_GRPC_ADDR      host:port of the tasks service gRPC endpoint
//	GRPC_INTERNAL_TOKEN  shared internal token (system-actor calls)
//
// Example (a system worker opening a task for a failed validation):
//
//	cli, err := tasks.Dial(os.Getenv(tasks.EnvAddr), os.Getenv("GRPC_INTERNAL_TOKEN"))
//	if err != nil { return err }
//	defer cli.Close()
//	// ctx must carry a (system) Actor for auth to be attached.
//	res, err := cli.CreateForValidation(ctx, tasks.CreateParams{
//	    Key: tasks.Key{
//	        RuleID: ruleID, EntityType: "load", EntityID: loadID.String(),
//	        ValidationInstance: "missing_rate_con",
//	    },
//	    Title:        "Load is missing a rate confirmation",
//	    AssigneeType: "department", AssigneeID: dispatchDeptID.String(),
//	})
//	// res.Created is false when the task was already open (retry / duplicate).
package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TMS360/backend-pkg/middleware"
	pb "github.com/TMS360/backend-pkg/proto/tasks"
)

// EnvAddr is the env var other services read for the tasks gRPC host, matching
// the TEAMS_GRPC_ADDR / FILES_GRPC_ADDR convention.
const EnvAddr = "TASKS_GRPC_ADDR"

// defaultTimeout bounds a single Create/Resolve call so a hung tasks service
// surfaces as a clear deadline error rather than blocking the caller forever.
const defaultTimeout = 5 * time.Second

// Client is the shared tasks producer client. Callers depend on this interface
// so they can substitute a fake in tests without a live tasks service.
type Client interface {
	// CreateForValidation opens the task for a rule-driven validation, or returns
	// the one already open for the same DedupKey. Idempotent: calling twice while
	// the validation is live yields one task (Result.Created tells which happened).
	CreateForValidation(ctx context.Context, p CreateParams) (CreateResult, error)
	// ResolveForValidation auto-resolves the open task for a validation that no
	// longer holds. Idempotent: a no-op (Resolved=false, no error) when nothing
	// is open.
	ResolveForValidation(ctx context.Context, p ResolveParams) (ResolveResult, error)
	// ListOpenAuditChecks reports the audit checks of one team-week that are
	// still waiting for a department's verdict (DEV-2448). Read-only: an empty
	// crew list, a week with no checks and a crew with none all answer with an
	// empty slice and no error.
	ListOpenAuditChecks(ctx context.Context, p OpenAuditChecksParams) ([]OpenAuditCheck, error)
	// CreateAuditCheck opens one audit check (DEV-2445), or returns the one
	// already open for the same claim — idempotent per (crew, day), or per
	// (truck, day) for a truck-day-with-no-driver check, so a producer retry
	// never makes a second card.
	CreateAuditCheck(ctx context.Context, p AuditCheckParams) (AuditCheckResult, error)
	// GetAuditCheckAnswer reads one check's current verdict straight from the
	// task — the repair path for a lost answered event. A check nobody has
	// answered yet returns (nil, nil), never an error.
	GetAuditCheckAnswer(ctx context.Context, taskID uuid.UUID) (*AuditCheckAnswer, error)
	// Close releases the underlying connection (a no-op when the client wraps a
	// caller-owned connection or a raw generated client).
	Close() error
}

// Key identifies the specific validation occurrence a task belongs to — the
// whole key together is what "the same problem" means (server-side dedup).
type Key struct {
	RuleID             string // the rule that fired
	EntityType         string // load | trip | driver | document | ...
	EntityID           string // the TMS entity the task concerns (UUID)
	ValidationInstance string // the specific check that triggered
}

// CreateParams is the input to CreateForValidation.
type CreateParams struct {
	Key          Key
	Title        string
	Description  string
	Priority     string // low|normal|high|urgent — empty = normal
	Kind         string // general|incident|maintenance|audit_check|approval|case — empty = general
	AssigneeType string // user|department|role|all
	AssigneeID   string // UUID; required unless AssigneeType == "all"
	DueAt        *time.Time
}

// CreateResult is the outcome of CreateForValidation.
type CreateResult struct {
	TaskID  string
	Status  string
	Created bool // true = new task; false = existing one returned (dup/retry)
}

// ResolveParams is the input to ResolveForValidation.
type ResolveParams struct {
	Key    Key
	Reason string // optional; recorded on the system status change
}

// ResolveResult is the outcome of ResolveForValidation.
type ResolveResult struct {
	TaskID   string
	Resolved bool // true = a task was auto-resolved; false = nothing was open
}

// OpenAuditChecksParams names ONE team-week by the crew-weeks it is made of.
// The caller owns the Audit board, so it already knows its crews — the tasks
// service never calls back to find them.
type OpenAuditChecksParams struct {
	CrewIDs []uuid.UUID
	// WeekStart is the naive company-local week start ("2026-09-22"), exactly as
	// the producer wrote it on the check. Never an instant (DEV-2076).
	WeekStart string
}

// OpenAuditCheck is one check still waiting for an answer — what a refusal has
// to name so the manager knows who to go and ask.
type OpenAuditCheck struct {
	TaskID     uuid.UUID
	CrewID     uuid.UUID
	Day        string // YYYY-MM-DD
	StatusName string
	// Department is the well-known key of the department that owes the answer
	// ("maintenance", "safety", …); empty when the check was never routed.
	Department string
	Title      string
}

// AuditCheckParams is one whole audit-check claim (DEV-2445) — everything the
// department needs to answer it, sent in ONE call so the tasks service never
// calls the dispatch service back. Dates are naive company-local YYYY-MM-DD
// strings, never instants (DEV-2076).
type AuditCheckParams struct {
	// The day under question and what it was closed with.
	Day         string // YYYY-MM-DD
	WeekStart   string // YYYY-MM-DD
	StatusName  string
	Explanation string // optional
	CaseNumber  string // optional, e.g. "WO-1182"

	// The crew-week the day belongs to and who set it. BOTH are Nil on a
	// truck-day-with-no-driver check: no crew held the truck and nobody set a
	// status — the system noticed the gap.
	CrewID uuid.UUID
	SetBy  uuid.UUID

	// Who answers, and who may not.
	Department     string // well-known key ("maintenance", …)
	DispatcherIDs  []uuid.UUID
	ManagerID      *uuid.UUID
	DispatchTeamID *uuid.UUID

	// What the day is about — the crew's truck, or its driver when it has none.
	EntityType string // truck | driver
	EntityID   uuid.UUID

	Title       string // optional; empty = generated from status + day
	Description string // optional

	// The other records the card links to beside its subject: the crew's
	// driver and the loads it ran that day. Optional; Nil / empty are skipped.
	DriverID uuid.UUID
	LoadIDs  []uuid.UUID

	// OpenCaseOnReject — a Reject opens a case only when true (DEV-5060).
	OpenCaseOnReject bool
}

// AuditCheckResult is the outcome of CreateAuditCheck.
type AuditCheckResult struct {
	TaskID  uuid.UUID
	Created bool // false = the same claim's check already existed (retry)
}

// AuditCheckAnswer is a department's verdict read back from the task.
type AuditCheckAnswer struct {
	Outcome    string // confirmed | rejected — lower-case, as the task stores it
	Note       string
	AnsweredBy uuid.UUID
	AnsweredAt time.Time
}

type client struct {
	conn    *grpc.ClientConn // nil when wrapping a caller-owned conn / raw client
	svc     pb.TasksServiceClient
	timeout time.Duration
}

// Option configures the client.
type Option func(*client)

// WithTimeout overrides the per-call deadline (<=0 keeps the default).
func WithTimeout(d time.Duration) Option {
	return func(c *client) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// Dial connects to the tasks service and returns a ready client. internalToken
// is GRPC_INTERNAL_TOKEN — it is used only for system-actor calls; a call
// carrying a real user Actor sends that user's JWT instead. Internal traffic is
// plaintext (insecure), like every other internal gRPC client.
func Dial(addr, internalToken string, opts ...Option) (Client, error) {
	if addr == "" {
		return nil, errors.New("tasks: gRPC address is empty (set " + EnvAddr + ")")
	}
	conn, err := grpc.NewClient(
		addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(middleware.AuthClientInterceptor(internalToken)),
	)
	if err != nil {
		return nil, fmt.Errorf("tasks: connect %s: %w", addr, err)
	}
	c := &client{conn: conn, svc: pb.NewTasksServiceClient(conn), timeout: defaultTimeout}
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

// NewFromConn wraps a caller-owned connection (bufconn tests, or sharing one
// connection). Close does not close the borrowed connection.
func NewFromConn(conn *grpc.ClientConn, opts ...Option) Client {
	c := &client{svc: pb.NewTasksServiceClient(conn), timeout: defaultTimeout}
	for _, o := range opts {
		o(c)
	}
	return c
}

// NewWithClient wraps a raw generated client — the seam for unit tests, which
// pass a fake pb.TasksServiceClient and never touch the network.
func NewWithClient(svc pb.TasksServiceClient, opts ...Option) Client {
	c := &client{svc: svc, timeout: defaultTimeout}
	for _, o := range opts {
		o(c)
	}
	return c
}

func (c *client) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *client) CreateForValidation(ctx context.Context, p CreateParams) (CreateResult, error) {
	if err := p.Key.validate(); err != nil {
		return CreateResult{}, err
	}
	if p.Title == "" {
		return CreateResult{}, errors.New("tasks: title is required")
	}
	// Assignee is required unless the task targets everyone.
	if p.AssigneeType != "" && p.AssigneeType != "all" {
		if p.AssigneeID == "" {
			return CreateResult{}, fmt.Errorf("tasks: assignee_id is required for assignee_type %q", p.AssigneeType)
		}
		if _, err := uuid.Parse(p.AssigneeID); err != nil {
			return CreateResult{}, fmt.Errorf("tasks: assignee_id %q is not a valid UUID", p.AssigneeID)
		}
	}

	req := &pb.CreateTaskRequest{
		Key:          p.Key.toProto(),
		Title:        p.Title,
		Description:  p.Description,
		Priority:     p.Priority,
		Kind:         p.Kind,
		AssigneeType: p.AssigneeType,
		AssigneeId:   p.AssigneeID,
	}
	if p.DueAt != nil {
		req.DueAt = timestamppb.New(*p.DueAt)
	}

	ctx, cancel := c.withTimeout(ctx)
	defer cancel()

	resp, err := c.svc.CreateTask(ctx, req)
	if err != nil {
		return CreateResult{}, fmt.Errorf("tasks: create task: %w", err)
	}
	return CreateResult{TaskID: resp.GetTaskId(), Status: resp.GetStatus(), Created: resp.GetCreated()}, nil
}

func (c *client) ResolveForValidation(ctx context.Context, p ResolveParams) (ResolveResult, error) {
	if err := p.Key.validate(); err != nil {
		return ResolveResult{}, err
	}

	ctx, cancel := c.withTimeout(ctx)
	defer cancel()

	resp, err := c.svc.ResolveTask(ctx, &pb.ResolveTaskRequest{Key: p.Key.toProto(), Reason: p.Reason})
	if err != nil {
		return ResolveResult{}, fmt.Errorf("tasks: resolve task: %w", err)
	}
	return ResolveResult{TaskID: resp.GetTaskId(), Resolved: resp.GetResolved()}, nil
}

func (c *client) ListOpenAuditChecks(ctx context.Context, p OpenAuditChecksParams) ([]OpenAuditCheck, error) {
	if strings.TrimSpace(p.WeekStart) == "" {
		return nil, errors.New("tasks: week_start is required")
	}
	// Nothing to ask about is a legitimate answer, not a round trip: a team-week
	// with no crews has no checks by construction.
	if len(p.CrewIDs) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(p.CrewIDs))
	for _, id := range p.CrewIDs {
		if id == uuid.Nil {
			continue
		}
		ids = append(ids, id.String())
	}
	if len(ids) == 0 {
		return nil, nil
	}

	ctx, cancel := c.withTimeout(ctx)
	defer cancel()

	resp, err := c.svc.ListOpenAuditChecks(ctx, &pb.ListOpenAuditChecksRequest{
		CrewIds:   ids,
		WeekStart: strings.TrimSpace(p.WeekStart),
	})
	if err != nil {
		return nil, fmt.Errorf("tasks: list open audit checks: %w", err)
	}

	out := make([]OpenAuditCheck, 0, len(resp.GetChecks()))
	for _, c := range resp.GetChecks() {
		// A row whose ids do not parse is a corrupt record, not a reason to hide
		// the rest: the caller's refusal still has to name the other checks.
		taskID, _ := uuid.Parse(c.GetTaskId())
		crewID, _ := uuid.Parse(c.GetCrewId())
		out = append(out, OpenAuditCheck{
			TaskID:     taskID,
			CrewID:     crewID,
			Day:        c.GetDay(),
			StatusName: c.GetStatusName(),
			Department: c.GetDepartment(),
			Title:      c.GetTitle(),
		})
	}
	return out, nil
}

func (c *client) CreateAuditCheck(ctx context.Context, p AuditCheckParams) (AuditCheckResult, error) {
	// Refused BEFORE any network call: without these the server cannot even
	// name the claim, so the round trip is a guaranteed BadRequest.
	switch {
	case strings.TrimSpace(p.Day) == "":
		return AuditCheckResult{}, errors.New("tasks: audit check day is required")
	case strings.TrimSpace(p.WeekStart) == "":
		return AuditCheckResult{}, errors.New("tasks: audit check week_start is required")
	case strings.TrimSpace(p.StatusName) == "":
		return AuditCheckResult{}, errors.New("tasks: audit check status_name is required")
	case p.EntityType == "" || p.EntityID == uuid.Nil:
		return AuditCheckResult{}, errors.New("tasks: audit check entity is required")
	}

	req := &pb.CreateAuditCheckRequest{
		Day:              strings.TrimSpace(p.Day),
		WeekStart:        strings.TrimSpace(p.WeekStart),
		StatusName:       strings.TrimSpace(p.StatusName),
		Explanation:      p.Explanation,
		CaseNumber:       p.CaseNumber,
		Department:       strings.TrimSpace(p.Department),
		EntityType:       p.EntityType,
		EntityId:         p.EntityID.String(),
		Title:            strings.TrimSpace(p.Title),
		Description:      p.Description,
		OpenCaseOnReject: p.OpenCaseOnReject,
	}
	// Nil means "absent" on the wire, not the zero UUID: a truck-day check has
	// no crew and no setter, and sending zeros would make the server treat them
	// as real (unparseable-as-absent) parties.
	if p.CrewID != uuid.Nil {
		req.CrewId = p.CrewID.String()
	}
	if p.SetBy != uuid.Nil {
		req.SetBy = p.SetBy.String()
	}
	if p.ManagerID != nil && *p.ManagerID != uuid.Nil {
		req.ManagerId = p.ManagerID.String()
	}
	if p.DispatchTeamID != nil && *p.DispatchTeamID != uuid.Nil {
		req.DispatchTeamId = p.DispatchTeamID.String()
	}
	if p.DriverID != uuid.Nil {
		req.DriverId = p.DriverID.String()
	}
	for _, id := range p.LoadIDs {
		if id != uuid.Nil {
			req.LoadIds = append(req.LoadIds, id.String())
		}
	}
	for _, id := range p.DispatcherIDs {
		if id != uuid.Nil {
			req.DispatcherIds = append(req.DispatcherIds, id.String())
		}
	}

	ctx, cancel := c.withTimeout(ctx)
	defer cancel()

	resp, err := c.svc.CreateAuditCheck(ctx, req)
	if err != nil {
		return AuditCheckResult{}, fmt.Errorf("tasks: create audit check: %w", err)
	}
	taskID, err := uuid.Parse(resp.GetTaskId())
	if err != nil {
		return AuditCheckResult{}, fmt.Errorf("tasks: create audit check: bad task id %q", resp.GetTaskId())
	}
	return AuditCheckResult{TaskID: taskID, Created: resp.GetCreated()}, nil
}

func (c *client) GetAuditCheckAnswer(ctx context.Context, taskID uuid.UUID) (*AuditCheckAnswer, error) {
	if taskID == uuid.Nil {
		return nil, errors.New("tasks: task id is required")
	}

	ctx, cancel := c.withTimeout(ctx)
	defer cancel()

	resp, err := c.svc.GetAuditCheckAnswer(ctx, &pb.GetAuditCheckAnswerRequest{TaskId: taskID.String()})
	if err != nil {
		return nil, fmt.Errorf("tasks: get audit check answer: %w", err)
	}
	if !resp.GetAnswered() {
		return nil, nil
	}
	by, _ := uuid.Parse(resp.GetAnsweredBy())
	a := &AuditCheckAnswer{
		Outcome:    resp.GetOutcome(),
		Note:       resp.GetNote(),
		AnsweredBy: by,
	}
	if ts := resp.GetAnsweredAt(); ts != nil {
		a.AnsweredAt = ts.AsTime()
	}
	return a, nil
}

func (c *client) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, c.timeout)
}

// validate refuses an incomplete key BEFORE any network call: the whole DedupKey
// must be present (it is what the server dedups on) and the entity id must be a
// real UUID.
func (k Key) validate() error {
	switch {
	case k.RuleID == "":
		return errors.New("tasks: rule_id is required")
	case k.EntityType == "":
		return errors.New("tasks: entity_type is required")
	case k.EntityID == "":
		return errors.New("tasks: entity_id is required")
	case k.ValidationInstance == "":
		return errors.New("tasks: validation_instance is required")
	}
	if _, err := uuid.Parse(k.EntityID); err != nil {
		return fmt.Errorf("tasks: entity_id %q is not a valid UUID", k.EntityID)
	}
	return nil
}

func (k Key) toProto() *pb.DedupKey {
	return &pb.DedupKey{
		RuleId:             k.RuleID,
		EntityType:         k.EntityType,
		EntityId:           k.EntityID,
		ValidationInstance: k.ValidationInstance,
	}
}
