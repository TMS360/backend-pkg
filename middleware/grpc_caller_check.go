package middleware

import (
	"context"
	"crypto/rsa"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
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

// CallerCheckEnforce is the CallerCheckConfig.Mode that refuses calls. Any
// other value, the empty one included, only logs.
const CallerCheckEnforce = "enforce"

// CallerCheckConfig configures a CallerCheck.
type CallerCheckConfig struct {
	// PublicKey verifies user tokens. It may be nil: a user token then counts
	// as not verified.
	PublicKey *rsa.PublicKey
	// InternalToken is this service's GRPC_INTERNAL_TOKEN.
	InternalToken string
	// Mode is the service's GRPC_CALLER_CHECK setting.
	Mode string
	// Log defaults to slog.Default().
	Log *slog.Logger
}

// CallerCheck finds out who makes a gRPC call: the user of a valid user token,
// or a service holding the internal token. Unlike AuthServerInterceptor it does
// not put an Actor into the context, so tenant scoping in the handlers stays as
// it was; read the result with VerifiedCaller.
//
// In log-only mode every call reaches its handler, whatever proof it carries.
// With CallerCheckEnforce a call without a verified caller is refused with
// codes.Unauthenticated.
type CallerCheck struct {
	publicKey     *rsa.PublicKey
	internalToken string
	enforce       bool
	log           *callerLog
}

// NewCallerCheck builds the check. Use one per server for both interceptors.
func NewCallerCheck(cfg CallerCheckConfig) *CallerCheck {
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &CallerCheck{
		publicKey:     cfg.PublicKey,
		internalToken: cfg.InternalToken,
		enforce:       cfg.Mode == CallerCheckEnforce,
		log:           &callerLog{log: log, seen: map[string]struct{}{}, since: time.Now()},
	}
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

type verifiedCallerKey struct{}

// VerifiedCaller is the caller CallerCheck verified, nil when it verified none.
// A handler that calls another service on the caller's behalf passes it on with
// WithActor(ctx, VerifiedCaller(ctx)); AuthClientInterceptor does the rest.
func VerifiedCaller(ctx context.Context) *consts.Actor {
	actor, _ := ctx.Value(verifiedCallerKey{}).(*consts.Actor)
	return actor
}

func (c *CallerCheck) check(ctx context.Context, method string) (context.Context, error) {
	actor, detail := c.verify(ctx)
	switch {
	case actor != nil:
		c.log.once(ctx, slog.LevelInfo, "grpc caller verified", method, "proof", detail)
		return context.WithValue(ctx, verifiedCallerKey{}, actor), nil
	case c.enforce:
		c.log.once(ctx, slog.LevelWarn, "grpc call refused: caller not verified", method, "reason", detail)
		return nil, status.Error(codes.Unauthenticated, "caller not verified")
	default:
		c.log.once(ctx, slog.LevelWarn, "grpc call served: caller not verified", method, "reason", detail)
		return ctx, nil
	}
}

// verify returns the caller and the kind of proof, or nil and the reason. As in
// AuthServerInterceptor, a call that sends an internal token is judged by it
// alone. The reasons never carry any part of a token.
func (c *CallerCheck) verify(ctx context.Context) (*consts.Actor, string) {
	md, _ := metadata.FromIncomingContext(ctx)
	if sent := md.Get("x-internal-token"); len(sent) > 0 {
		switch {
		case c.internalToken == "":
			return nil, "internal token not configured"
		case subtle.ConstantTimeCompare([]byte(sent[0]), []byte(c.internalToken)) != 1:
			return nil, "internal token mismatch"
		}
		return buildSystemActorFromMetadata(md), "internal token"
	}
	auth := md.Get("authorization")
	switch {
	case len(auth) == 0:
		return nil, "no caller proof"
	case c.publicKey == nil:
		return nil, "public key not configured"
	}
	actor, err := parseAuthToken(auth[0], c.publicKey)
	switch {
	case errors.Is(err, jwt.ErrTokenExpired):
		return nil, "expired user token"
	case err != nil:
		return nil, "invalid user token"
	}
	return actor, "user token"
}

const (
	callerLogWindow  = time.Hour
	callerLogMaxKeys = 500
)

// callerLog writes each (message, method, caller host, detail) once per window,
// so a busy method does not flood the log. The window ends after an hour or at
// callerLogMaxKeys keys, with a count of the lines held back.
type callerLog struct {
	log      *slog.Logger
	mu       sync.Mutex
	seen     map[string]struct{}
	heldBack int
	since    time.Time
}

func (l *callerLog) once(ctx context.Context, level slog.Level, msg, method, detailKey, detail string) {
	host := ""
	if p, ok := peer.FromContext(ctx); ok {
		host = p.Addr.String()
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h // the port changes per connection
		}
	}
	key := msg + "|" + method + "|" + host + "|" + detail

	l.mu.Lock()
	ended := 0
	if time.Since(l.since) > callerLogWindow || len(l.seen) >= callerLogMaxKeys {
		ended = l.heldBack
		l.seen, l.heldBack, l.since = map[string]struct{}{}, 0, time.Now()
	}
	_, repeat := l.seen[key]
	if repeat {
		l.heldBack++
	} else {
		l.seen[key] = struct{}{}
	}
	l.mu.Unlock()

	if ended > 0 {
		l.log.InfoContext(ctx, "grpc caller check: repeated lines held back", "count", ended)
	}
	if !repeat {
		l.log.Log(ctx, level, msg, "method", method, "peer", host, detailKey, detail)
	}
}
