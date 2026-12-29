package tests

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// These tests dial a real gRPC server over local TCP. Its handlers report the
// caller they were given, for a unary and for a streaming call.

const callerCheckToken = "caller-check-internal-token"

type seenCaller struct {
	caller, actor *consts.Actor
	internalToken bool // the call carried an internal token
}

type callerServer struct {
	healthpb.UnimplementedHealthServer
	mu   sync.Mutex
	seen []seenCaller
}

func (s *callerServer) saw(ctx context.Context) {
	actor, _ := middleware.GetActor(ctx)
	md, _ := metadata.FromIncomingContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, seenCaller{caller: middleware.VerifiedCaller(ctx), actor: actor, internalToken: len(md.Get("x-internal-token")) > 0})
}

func (s *callerServer) take() []seenCaller {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.seen
	s.seen = nil
	return out
}

func (s *callerServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	s.saw(ctx)
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func (s *callerServer) Watch(_ *healthpb.HealthCheckRequest, stream grpc.ServerStreamingServer[healthpb.HealthCheckResponse]) error {
	s.saw(stream.Context())
	return stream.Send(&healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING})
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startCallerServer(t *testing.T, cfg middleware.CallerCheckConfig) (*callerServer, string, *lockedBuffer) {
	t.Helper()
	logs := &lockedBuffer{}
	cfg.Log = slog.New(slog.NewTextHandler(logs, nil))
	handler := &callerServer{}
	return handler, serveCallers(t, cfg, handler), logs
}

// serveCallers starts a checked gRPC server for handler and returns its address.
func serveCallers(t *testing.T, cfg middleware.CallerCheckConfig, handler healthpb.HealthServer) string {
	t.Helper()
	check := middleware.NewCallerCheck(cfg)
	srv := grpc.NewServer(grpc.UnaryInterceptor(check.Unary()), grpc.StreamInterceptor(check.Stream()))
	healthpb.RegisterHealthServer(srv, handler)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func dialCaller(t *testing.T, addr string, opts ...grpc.DialOption) healthpb.HealthClient {
	t.Helper()
	conn, err := grpc.NewClient(addr, append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return healthpb.NewHealthClient(conn)
}

// callBoth makes one unary and one streaming call and returns both errors.
func callBoth(ctx context.Context, c healthpb.HealthClient) (unary, stream error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, unary = c.Check(ctx, &healthpb.HealthCheckRequest{})
	s, stream := c.Watch(ctx, &healthpb.HealthCheckRequest{})
	if stream == nil {
		_, stream = s.Recv()
	}
	return unary, stream
}

func callerToken(t *testing.T, key *rsa.PrivateKey, user, company uuid.UUID, exp time.Time) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodRS256, &consts.UserClaims{
		UserID: user, CompanyID: &company,
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(exp)},
	}).SignedString(key)
	require.NoError(t, err)
	return token
}

func TestCallerCheck(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	user, company := uuid.New(), uuid.New()
	valid := callerToken(t, key, user, company, time.Now().Add(time.Hour))
	expired := callerToken(t, key, user, company, time.Now().Add(-time.Hour))
	foreign := callerToken(t, otherKey, user, company, time.Now().Add(time.Hour))

	full := middleware.CallerCheckConfig{PublicKey: &key.PublicKey, InternalToken: callerCheckToken}
	noKey := middleware.CallerCheckConfig{InternalToken: callerCheckToken}
	noToken := middleware.CallerCheckConfig{PublicKey: &key.PublicKey}

	cases := []struct {
		name     string
		cfg      middleware.CallerCheckConfig
		md       []string
		verified bool
		system   bool
		log      string
	}{
		{"user token", full, []string{"authorization", "Bearer " + valid}, true, false, `proof="user token"`},
		{"internal token", full, []string{"x-internal-token", callerCheckToken, "x-actor-id", user.String(), "x-company-id", company.String()}, true, true, `proof="internal token"`},
		{"internal token without a key", noKey, []string{"x-internal-token", callerCheckToken}, true, true, `proof="internal token"`},
		{"no proof", full, nil, false, false, `reason="no caller proof"`},
		{"wrong internal token", full, []string{"x-internal-token", "wrong-secret"}, false, false, `reason="internal token mismatch"`},
		{"wrong internal token beside a valid user", full, []string{"x-internal-token", "wrong-secret", "authorization", "Bearer " + valid}, false, false, `reason="internal token mismatch"`},
		{"empty internal token, none configured", noToken, []string{"x-internal-token", ""}, false, false, `reason="internal token not configured"`},
		{"expired user token", full, []string{"authorization", "Bearer " + expired}, false, false, `reason="expired user token"`},
		{"user token of another key", full, []string{"authorization", "Bearer " + foreign}, false, false, `reason="invalid user token"`},
		{"not a token", full, []string{"authorization", "Bearer not-a-jwt"}, false, false, `reason="invalid user token"`},
		{"user token without a key", noKey, []string{"authorization", "Bearer " + valid}, false, false, `reason="public key not configured"`},
	}
	for _, mode := range []string{"", "observe", middleware.CallerCheckEnforce} {
		for _, tc := range cases {
			t.Run("mode="+mode+"/"+tc.name, func(t *testing.T) {
				tc.cfg.Mode = mode
				srv, addr, logs := startCallerServer(t, tc.cfg)
				client := dialCaller(t, addr)
				ctx := metadata.AppendToOutgoingContext(context.Background(), tc.md...)

				unary, stream := callBoth(ctx, client)
				seen := srv.take()
				if mode == middleware.CallerCheckEnforce && !tc.verified {
					require.Equal(t, codes.Unauthenticated, status.Code(unary))
					require.Equal(t, codes.Unauthenticated, status.Code(stream))
					require.Empty(t, seen)
				} else {
					require.NoError(t, unary)
					require.NoError(t, stream)
					require.Len(t, seen, 2)
				}
				for _, s := range seen {
					require.Nil(t, s.actor, "the check must not put an Actor into the context")
					require.Equal(t, tc.verified, s.caller != nil)
					if tc.verified {
						require.Equal(t, tc.system, s.caller.IsSystem)
					}
				}
				out := logs.String()
				require.Contains(t, out, tc.log)
				require.Contains(t, out, "method=/grpc.health.v1.Health/Check")
				require.Contains(t, out, "method=/grpc.health.v1.Health/Watch")
				for _, secret := range []string{valid, expired, foreign, callerCheckToken, "wrong-secret", "not-a-jwt"} {
					require.NotContains(t, out, secret)
				}

				// A repeat of the same call adds no line.
				_, _ = callBoth(ctx, client)
				require.Equal(t, out, logs.String())
			})
		}
	}
}

func authClientOptions() []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithUnaryInterceptor(middleware.AuthClientInterceptor(callerCheckToken)),
		grpc.WithStreamInterceptor(middleware.AuthStreamClientInterceptor(callerCheckToken)),
	}
}

// What a call carries: the user's token, the internal token, or nothing.
const (
	sendsUser = iota
	sendsService
	sendsNothing
)

func requireSent(t *testing.T, seen []seenCaller, calls, want int, id uuid.UUID, company *uuid.UUID) {
	t.Helper()
	require.Len(t, seen, calls)
	for _, s := range seen {
		require.Equal(t, want == sendsService, s.internalToken, "internal token sent")
		if want == sendsNothing {
			require.Nil(t, s.caller)
			continue
		}
		require.NotNil(t, s.caller)
		require.Equal(t, want == sendsService, s.caller.IsSystem)
		require.Equal(t, id, s.caller.ID)
		require.Equal(t, company, s.caller.GetCompanyID())
	}
}

// AuthClientInterceptor and its stream twin against a server that only logs, so
// that every call arrives and shows what it carried.
func TestCallerSentByAuthClient(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	srv, addr, _ := startCallerServer(t, middleware.CallerCheckConfig{PublicKey: &key.PublicKey, InternalToken: callerCheckToken})
	client := dialCaller(t, addr, authClientOptions()...)
	user, company := uuid.New(), uuid.New()
	token := callerToken(t, key, user, company, time.Now().Add(time.Hour))
	claims := &consts.UserClaims{UserID: user, CompanyID: &company}

	bg := context.Background()
	guest := middleware.WithActor(bg, &consts.Actor{IsGuest: true, Claims: claims})
	guestDone, cancel := context.WithCancel(guest)
	cancel()

	cases := []struct {
		name    string
		ctx     context.Context
		want    int
		id      uuid.UUID
		company *uuid.UUID
	}{
		{"signed-in user", middleware.WithActor(bg, &consts.Actor{ID: user, Token: &token, Claims: claims}), sendsUser, user, &company},
		{"system actor", middleware.WithSystemActor(bg), sendsService, uuid.Nil, nil},
		{"system actor of a company", middleware.WithCompanySystemActor(bg, company), sendsService, uuid.Nil, &company},
		{"no actor", bg, sendsNothing, uuid.Nil, nil},
		{"actor without a token", middleware.WithActor(bg, &consts.Actor{ID: user, Claims: claims}), sendsNothing, uuid.Nil, nil},
		{"guest", guest, sendsNothing, uuid.Nil, nil},
		{"guest in a detached context", context.WithoutCancel(guestDone), sendsNothing, uuid.Nil, nil},
		{"cleared actor", middleware.WithActor(guest, nil), sendsNothing, uuid.Nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// From a goroutine, as work that outlives a request is started.
			var unary, stream error
			done := make(chan struct{})
			go func() {
				defer close(done)
				unary, stream = callBoth(tc.ctx, client)
			}()
			<-done
			require.NoError(t, unary)
			require.NoError(t, stream)
			requireSent(t, srv.take(), 2, tc.want, tc.id, tc.company)
		})
	}
}

// A web route without sign-in that starts a goroutine sends nothing, on the
// detached request context and on a fresh one, unless the work is marked.
func TestCallerSentFromAWebRoute(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	srv, addr, _ := startCallerServer(t, middleware.CallerCheckConfig{PublicKey: &key.PublicKey, InternalToken: callerCheckToken})
	client := dialCaller(t, addr, authClientOptions()...)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.IdentifyUser(&key.PublicKey))
	done := make(chan struct{})
	start := func(work context.Context) {
		go func() {
			_, _ = callBoth(work, client)
			done <- struct{}{}
		}()
	}
	router.GET("/detached", func(c *gin.Context) { start(context.WithoutCancel(c.Request.Context())) })
	router.GET("/cleared", middleware.ClearAuthContext(), func(c *gin.Context) { start(context.WithoutCancel(c.Request.Context())) })
	router.GET("/fresh", func(*gin.Context) { start(context.Background()) })
	router.GET("/marked", func(*gin.Context) { start(middleware.WithSystemActor(context.Background())) })
	web := httptest.NewServer(router)
	defer web.Close()

	for path, want := range map[string]int{
		"/detached": sendsNothing, "/cleared": sendsNothing, "/fresh": sendsNothing, "/marked": sendsService,
	} {
		t.Run(path, func(t *testing.T) {
			res, err := http.Get(web.URL + path)
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			<-done
			requireSent(t, srv.take(), 2, want, uuid.Nil, nil)
		})
	}
}

// relayServer calls the next service from inside its own handlers.
type relayServer struct {
	healthpb.UnimplementedHealthServer
	next   healthpb.HealthClient
	passOn bool // hand the verified caller on
}

func (s *relayServer) relay(ctx context.Context) error {
	if s.passOn {
		ctx = middleware.WithActor(ctx, middleware.VerifiedCaller(ctx))
	}
	unary, stream := callBoth(ctx, s.next)
	return errors.Join(unary, stream)
}

func (s *relayServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	return &healthpb.HealthCheckResponse{}, s.relay(ctx)
}

func (s *relayServer) Watch(_ *healthpb.HealthCheckRequest, stream grpc.ServerStreamingServer[healthpb.HealthCheckResponse]) error {
	if err := s.relay(stream.Context()); err != nil {
		return err
	}
	return stream.Send(&healthpb.HealthCheckResponse{})
}

// A handler that calls onward: a caller nobody verified stays unverified, and a
// verified one is the same caller at the next service once it is passed on.
func TestCallerSentOnwardByAHandler(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	cfg := middleware.CallerCheckConfig{PublicKey: &key.PublicKey, InternalToken: callerCheckToken}
	last, lastAddr, _ := startCallerServer(t, cfg)
	user, company := uuid.New(), uuid.New()
	valid := callerToken(t, key, user, company, time.Now().Add(time.Hour))

	cases := []struct {
		name string
		md   []string
		want int // once the verified caller is passed on
	}{
		{"no proof", nil, sendsNothing},
		{"claimed ids without a token", []string{"x-actor-id", user.String(), "x-company-id", company.String()}, sendsNothing},
		{"invalid user token", []string{"authorization", "Bearer not-a-jwt"}, sendsNothing},
		{"wrong internal token", []string{"x-internal-token", "wrong-secret", "x-actor-id", user.String()}, sendsNothing},
		{"user token", []string{"authorization", "Bearer " + valid}, sendsUser},
		{"system caller", []string{"x-internal-token", callerCheckToken, "x-actor-id", user.String(), "x-company-id", company.String()}, sendsService},
	}
	for _, passOn := range []bool{false, true} {
		relayAddr := serveCallers(t, cfg, &relayServer{next: dialCaller(t, lastAddr, authClientOptions()...), passOn: passOn})
		client := dialCaller(t, relayAddr)
		for _, tc := range cases {
			t.Run(fmt.Sprintf("passOn=%v/%s", passOn, tc.name), func(t *testing.T) {
				unary, stream := callBoth(metadata.AppendToOutgoingContext(context.Background(), tc.md...), client)
				require.NoError(t, unary)
				require.NoError(t, stream)
				want := tc.want
				if !passOn {
					want = sendsNothing
				}
				requireSent(t, last.take(), 4, want, user, &company)
			})
		}
	}
}
