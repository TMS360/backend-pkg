package consts

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/TMS360/backend-pkg/enums"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

type ActorType string

const (
	ActorCourier ActorType = "courier"
	ActorBroker  ActorType = "broker"
)

type contextKey string

// TODO: encapsulate context keys with methods to avoid collisions
const ActorCtx contextKey = "actor"

// PermsCtx holds the caller's resolved permission codes (stashed by
// IdentifyUserPerms). It lives here — not in middleware — so low-level packages
// (auth, cache) can read/write request-scoped auth data without importing
// middleware, which would form an import cycle
// (middleware -> auth -> cache -> middleware).
const PermsCtx contextKey = "user_perms"

// PermsUnresolvedCtx marks that the upstream perm lookup failed for this
// request. When set, @hasPerm / RequirePerms must NOT treat an empty list as a
// real denial — that was the false "access denied: missing permission" flap
// (DEV-1555). Readers use middleware.PermsUnresolved.
const PermsUnresolvedCtx contextKey = "perms_unresolved"

// CodeTokenRevoked / MsgTokenRevoked are the distinct signal a request carries a
// token that was revoked (session ended, user terminated) rather than a token
// that merely lacks a permission. Support and Sentry can tell "your access was
// withdrawn" (401, this code) apart from "you lack permission" (403,
// "access denied: missing permission") without reading code. The FE treats it
// like any other 401 — refresh once, then sign out if the refresh also fails.
const (
	CodeTokenRevoked = "token_revoked"
	MsgTokenRevoked  = "Your access has been revoked. Please sign in again."
)

// CodeRateLimited / MsgRateLimited are the signal that an authenticated caller
// exceeded the per-(user, IP) request ceiling (DEV-1485). It is deliberately
// distinct from the guest sign-in throttle (which returns its own GraphQL error
// string) so the two 429s stay tellable apart in logs, Sentry and the FE. The
// message is intentionally generic — it must not leak the limit or the window.
const (
	CodeRateLimited = "rate_limited"
	MsgRateLimited  = "Too many requests. Please slow down and try again shortly."
)

// WithActor / GetActor / MustGetActor / WithSystemActor are the canonical actor
// context accessors. They live in consts (alongside the ActorCtx key) so that
// cache and auth can reach the actor without importing middleware. middleware
// keeps same-named wrappers that delegate here, so existing call sites are
// unaffected.
func WithActor(ctx context.Context, actor *Actor) context.Context {
	return context.WithValue(ctx, ActorCtx, actor)
}

func WithSystemActor(ctx context.Context) context.Context {
	return context.WithValue(ctx, ActorCtx, &Actor{ID: uuid.Nil, IsSystem: true})
}

// WithCompanySystemActor is WithSystemActor for a run that knows which company
// it acts for: a scheduler tick, a Kafka message, a sweep over one company's
// rows. The actor stays a system actor — it keeps the system actor's tenant
// reach and stamps no actor id — but it now answers GetCompanyID, so the
// history (activity) event it writes carries that company and shows on that
// company's Activity page as "System". Without it such a run wrote a row with
// no company, which no tenant read ever returns (DEV-5501).
//
// Roles and permissions stay empty: this is not a user and must not pass a
// permission check.
func WithCompanySystemActor(ctx context.Context, companyID uuid.UUID) context.Context {
	return context.WithValue(ctx, ActorCtx, &Actor{
		ID:       uuid.Nil,
		IsSystem: true,
		Claims:   &UserClaims{CompanyID: &companyID},
	})
}

func GetActor(ctx context.Context) (*Actor, error) {
	actor, ok := ctx.Value(ActorCtx).(*Actor)
	if !ok {
		return nil, errors.New("actor not found in context")
	}
	return actor, nil
}

// MustGetActor returns a default system actor when none is present, for call
// sites that would otherwise have to panic or nil-check.
func MustGetActor(ctx context.Context) *Actor {
	actor, ok := ctx.Value(ActorCtx).(*Actor)
	if !ok {
		return &Actor{ID: uuid.Nil, Claims: nil, IsSystem: true}
	}
	return actor
}

// WithUserPerms stashes resolved permission codes; GetUserPermsFromContext reads
// them back (empty slice when absent, which denies all under HasPermission).
func WithUserPerms(ctx context.Context, perms []string) context.Context {
	return context.WithValue(ctx, PermsCtx, perms)
}

type Actor struct {
	ID       uuid.UUID
	Claims   *UserClaims
	Token    *string
	IsSystem bool
	IsGuest  bool

	// Connector marks a token whose audience is ConnectorAudience: the short
	// internal token tms-auth issues to the AI connector. REST routes refuse it
	// unless they opt in (middleware.AllowConnector). In GraphQL it may run
	// queries, and only the mutations a service opens to its scope
	// (tmsgraphql.WithConnectorMutations).
	Connector bool
}

// ConnectorAudience is the aud of the internal token the AI connector calls the
// gateway with. Ordinary session tokens carry no aud.
const ConnectorAudience = "tms-mcp"

// Connector scopes a service reads. The full list of grantable scopes is in
// tms-auth.
const (
	ConnectorScopeWorkspacesRead  = "tms.read.workspaces"
	ConnectorScopeWorkspacesWrite = "tms.write.workspaces"
)

// IsReadOnly reports whether the actor's token may only read (UserClaims.ReadOnly).
func (actor *Actor) IsReadOnly() bool {
	return actor != nil && actor.Claims != nil && actor.Claims.ReadOnly
}

// IsConnector reports whether the caller is the AI connector (Connector).
func (actor *Actor) IsConnector() bool {
	return actor != nil && actor.Connector
}

// HasScope reports whether the token's scp claim carries the scope.
func (actor *Actor) HasScope(scope string) bool {
	return actor != nil && actor.Claims != nil && scope != "" &&
		slices.Contains(strings.Fields(actor.Claims.Scope), scope)
}

// IsSuperAdmin reports whether the actor carries the super-admin role.
//
// A system actor (cron, scheduler, seeder) has no JWT, so Claims is nil and the
// answer is simply false. The nil check is load-bearing, not defensive: callers
// evaluate this BEFORE the IsSystem branch — e.g. model/tenant_scoped.go does
// `if actor.IsSuperAdmin() || actor.IsSystem` — so reaching through Claims here
// panics on the exact path that is supposed to produce a readable error
// (DEV-1732, same family as the audit-writer crash).
func (actor *Actor) IsSuperAdmin() bool {
	if actor.Claims == nil {
		return false
	}
	for _, role := range actor.Claims.Roles {
		if role == enums.UserRoleSuperAdmin.String() {
			return true
		}
	}
	return false
}

// IsAdmin reports whether the actor carries the admin role. Nil-safe for the
// same reason as IsSuperAdmin: a system actor has no claims.
func (actor *Actor) IsAdmin() bool {
	if actor.Claims == nil {
		return false
	}
	for _, role := range actor.Claims.Roles {
		if role == enums.UserRoleAdmin.String() {
			return true
		}
	}
	return false
}

func (actor *Actor) GetCompanyID() *uuid.UUID {
	if actor.Claims == nil {
		return nil
	}
	return actor.Claims.CompanyID
}

type UserClaims struct {
	UserID    uuid.UUID  `json:"sub"`
	CompanyID *uuid.UUID `json:"company_id"`
	ActorType ActorType  `json:"actor_type"`
	Roles     []string   `json:"roles"`

	// SessionID (sid) links an access token to the refresh_tokens row that
	// minted it so single-session logout/revoke can invalidate only this
	// session without bouncing the user's other active devices. Optional for
	// backwards compatibility with tokens minted before this claim existed.
	SessionID string `json:"sid,omitempty"`

	// ReadOnly marks a token that may only read: every mutation and subscription
	// made with it is rejected by tmsgraphql.ReadOnlyGuard, except the mutations
	// a service opens to a connector scope (tmsgraphql.WithConnectorMutations).
	ReadOnly bool `json:"ro,omitempty"`

	// Scope (scp) and ConnectorTokenID (cid) are set only on the short internal
	// token tms-auth issues to the AI connector in exchange for a personal access
	// token (DEV-3927). Scope is the PAT's scopes, space separated; cid is the PAT
	// id. aud and jti ride in RegisteredClaims (Audience, ID). Scopes limit what
	// the connector may do; see the service that uses them. Web and mobile tokens
	// never carry them, so their claims are unchanged.
	Scope            string `json:"scp,omitempty"`
	ConnectorTokenID string `json:"cid,omitempty"`

	// --- Guest/Share Fields ---
	Resource   string    `json:"res,omitempty"`
	ResourceID uuid.UUID `json:"res_id,omitempty"`

	// Internal Maps (Use JSON:"-" so they don't interfere with JWT parsing)
	RolesMap       map[string]struct{} `json:"-"`
	PermissionsMap map[string]struct{} `json:"-"`

	// Embed Standard/Registered claims for standard fields like exp, iat, iss
	jwt.RegisteredClaims
}

// PopulateMaps hydrates the fast-lookup maps from the string slices.
// Call this AFTER parsing a JWT or BEFORE injecting into an internal Go context.
func (c *UserClaims) PopulateMaps() {
	c.RolesMap = make(map[string]struct{}, len(c.Roles))
	for _, r := range c.Roles {
		c.RolesMap[r] = struct{}{}
	}
}
