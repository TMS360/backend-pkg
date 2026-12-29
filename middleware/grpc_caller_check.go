package middleware

import (
	"context"
	"crypto/rsa"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// The modes of a CallerCheck. Case and surrounding spaces do not matter. Empty
// means log-only; an unknown value does too, and is warned about at start.
const (
	CallerCheckLogOnly = "log-only"
	CallerCheckEnforce = "enforce"
)

// CallerKind is the kind of proof a verified caller gave.
type CallerKind string

const (
	CallerUser      CallerKind = "user"      // a signed-in user's token
	CallerConnector CallerKind = "connector" // a user's token held by the AI connector
	CallerBroker    CallerKind = "broker"    // a broker user's token
	CallerInternal  CallerKind = "internal"  // the internal token of a service
	CallerOther     CallerKind = "other"     // a valid user token whose actor type is empty or not known here
)

// CallerCheckConfig configures a CallerCheck.
type CallerCheckConfig struct {
	// PublicKey verifies user tokens. It may be nil: a user token then counts
	// as not verified.
	PublicKey *rsa.PublicKey
	// InternalToken is this service's GRPC_INTERNAL_TOKEN.
	InternalToken string
	// Mode is the service's GRPC_CALLER_CHECK setting.
	Mode string
	// Exempt lists full method names that are neither checked nor logged, for
	// example "/grpc.health.v1.Health/Check". Empty by default.
	Exempt []string
	// Log defaults to slog.Default().
	Log *slog.Logger
}

// CallerCheck finds out who makes a gRPC call: the user of a valid user token,
// or a service holding the internal token. Unlike AuthServerInterceptor it does
// not put an Actor into the context, so tenant scoping in the handlers stays as
// it was; read the result with VerifiedCaller.
//
// Verified says who is calling, not what they may do. Connector and broker
// tokens count, so a handler that writes checks the kind and the permission
// itself. CallerOther counts in log-only mode and is refused by enforce.
//
// In log-only mode every call reaches its handler, whatever proof it carries.
// With CallerCheckEnforce a call without a verified caller is refused with
// codes.Unauthenticated. The check never panics: a call it fails on counts as
// not verified, and a failing log does not change the outcome.
type CallerCheck struct {
	publicKey     *rsa.PublicKey
	internalToken string
	enforce       bool
	exempt        map[string]struct{}
	log           *callerLog
}

// NewCallerCheck builds the check and logs its mode. Use one per server for both
// interceptors.
func NewCallerCheck(cfg CallerCheckConfig) *CallerCheck {
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	c := &CallerCheck{
		publicKey:     cfg.PublicKey,
		internalToken: cfg.InternalToken,
		exempt:        make(map[string]struct{}, len(cfg.Exempt)),
		log:           &callerLog{log: log, since: time.Now(), seen: map[string]struct{}{}, leftOut: map[string]int{}},
	}
	for _, method := range cfg.Exempt {
		c.exempt[method] = struct{}{}
	}
	mode := CallerCheckLogOnly
	switch strings.ToLower(strings.TrimSpace(cfg.Mode)) {
	case CallerCheckEnforce:
		mode, c.enforce = CallerCheckEnforce, true
	case CallerCheckLogOnly, "":
	default:
		c.log.write(context.Background(), slog.LevelWarn, "grpc caller check: unknown mode, only logging", "configured", cfg.Mode)
	}
	c.log.write(context.Background(), slog.LevelInfo, "grpc caller check active", "mode", mode, "exempt", cfg.Exempt)
	return c
}

// Unary is the check for unary calls.
func (c *CallerCheck) Unary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, err := c.check(ctx, info.FullMethod)
		if err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// Stream is the check for streaming calls.
func (c *CallerCheck) Stream() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, err := c.check(ss.Context(), info.FullMethod)
		if err != nil {
			return err
		}
		return handler(srv, &actorServerStream{ServerStream: ss, ctx: ctx})
	}
}

type verifiedCaller struct {
	actor *consts.Actor
	kind  CallerKind
}

type verifiedCallerKey struct{}

// VerifiedCaller is the caller CallerCheck verified and the kind of proof it
// gave, or nil and "" when it verified none.
func VerifiedCaller(ctx context.Context) (*consts.Actor, CallerKind) {
	caller, _ := ctx.Value(verifiedCallerKey{}).(verifiedCaller)
	return caller.actor, caller.kind
}

// WithVerifiedCaller returns a context for calls to other services on behalf of
// the verified caller: AuthClientInterceptor then sends that caller's proof. It
// returns ctx unchanged when no caller was verified.
//
// Use it for outgoing calls only. It sets the Actor, which changes the company
// filter of database work done on the returned context.
func WithVerifiedCaller(ctx context.Context) context.Context {
	actor, _ := VerifiedCaller(ctx)
	if actor == nil {
		return ctx
	}
	return WithActor(ctx, actor)
}

func (c *CallerCheck) check(ctx context.Context, method string) (context.Context, error) {
	if _, ok := c.exempt[method]; ok {
		return ctx, nil
	}
	actor, kind, reason := c.verify(ctx)
	switch {
	case reason == "":
		c.log.once(ctx, slog.LevelInfo, "grpc caller verified", method, "kind", string(kind))
	case c.enforce:
		c.log.once(ctx, slog.LevelWarn, "grpc call refused: caller not verified", method, "reason", reason)
		return nil, status.Error(codes.Unauthenticated, "caller not verified")
	default:
		c.log.once(ctx, slog.LevelWarn, "grpc call served: caller not verified", method, "reason", reason)
	}
	if actor == nil {
		return ctx, nil
	}
	return context.WithValue(ctx, verifiedCallerKey{}, verifiedCaller{actor, kind}), nil
}

// verify returns the caller and its kind, or nil and the reason. CallerOther
// comes with both: log-only hands that caller to the handler, enforce refuses it. As in
// AuthServerInterceptor, a call that sends an internal token is judged by it
// alone. The reasons never carry any part of a token.
func (c *CallerCheck) verify(ctx context.Context) (actor *consts.Actor, kind CallerKind, reason string) {
	defer func() {
		if recover() != nil {
			actor, kind, reason = nil, "", "check failed"
		}
	}()
	md, _ := metadata.FromIncomingContext(ctx)
	if sent := md.Get("x-internal-token"); len(sent) > 0 {
		switch {
		case c.internalToken == "":
			return nil, "", "internal token not configured"
		case subtle.ConstantTimeCompare([]byte(sent[0]), []byte(c.internalToken)) != 1:
			return nil, "", "internal token mismatch"
		}
		return buildSystemActorFromMetadata(md), CallerInternal, ""
	}
	auth := md.Get("authorization")
	switch {
	case len(auth) == 0:
		return nil, "", "no caller proof"
	case c.publicKey == nil:
		return nil, "", "public key not configured"
	}
	actor, err := parseAuthToken(auth[0], c.publicKey)
	switch {
	case errors.Is(err, jwt.ErrTokenExpired):
		return nil, "", "expired user token"
	case err != nil:
		return nil, "", "invalid user token"
	case actor.Connector:
		return actor, CallerConnector, ""
	}
	switch actor.Claims.ActorType {
	case consts.ActorCourier:
		return actor, CallerUser, ""
	case consts.ActorBroker:
		return actor, CallerBroker, ""
	default:
		return actor, CallerOther, fmt.Sprintf("other actor type %q", actor.Claims.ActorType)
	}
}

const (
	callerLogWindow   = time.Hour
	callerLogMaxLines = 500
)

// callerLog writes each (message, method, caller host, detail) once per window
// and at most callerLogMaxLines lines in a window, so neither a busy method nor
// many callers flood the log. The first call after the window logs how many
// calls it left out, per method and detail.
type callerLog struct {
	log     *slog.Logger
	mu      sync.Mutex
	since   time.Time
	seen    map[string]struct{}
	leftOut map[string]int
}

func (l *callerLog) once(ctx context.Context, level slog.Level, msg, method, detailKey, detail string) {
	defer func() { _ = recover() }()
	host := peerHost(ctx)
	ended, first, full := l.admit(msg+"|"+method+"|"+host+"|"+detail, method+" "+detail)
	if len(ended) > 0 {
		total := 0
		for _, n := range ended {
			total += n
		}
		l.write(ctx, slog.LevelInfo, "grpc caller check: calls left out of the log", "total", total, "calls", ended)
	}
	if first {
		l.write(ctx, level, msg, "method", method, "peer", host, detailKey, detail)
	}
	if full {
		l.write(ctx, slog.LevelWarn, "grpc caller check: line limit reached, new callers are only counted", "limit", callerLogMaxLines)
	}
}

// admit counts one call. It returns the counts of a window that just ended,
// whether to write this call's line, and whether that line is the last one.
func (l *callerLog) admit(key, group string) (ended map[string]int, first, full bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.since) > callerLogWindow {
		ended = l.leftOut
		l.since, l.seen, l.leftOut = time.Now(), map[string]struct{}{}, map[string]int{}
	}
	if _, repeat := l.seen[key]; repeat || len(l.seen) >= callerLogMaxLines {
		l.leftOut[group]++
		return ended, false, false
	}
	l.seen[key] = struct{}{}
	return ended, true, len(l.seen) == callerLogMaxLines
}

func (l *callerLog) write(ctx context.Context, level slog.Level, msg string, args ...any) {
	defer func() { _ = recover() }()
	l.log.Log(ctx, level, msg, args...)
}

// peerHost is the caller's address without the port, which changes per
// connection; "" when it is not known.
func peerHost(ctx context.Context) string {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return ""
	}
	addr := p.Addr.String()
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}
