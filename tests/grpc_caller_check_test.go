package tests

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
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
	check := middleware.NewCallerCheck(cfg)
	srv := grpc.NewServer(grpc.UnaryInterceptor(check.Unary()), grpc.StreamInterceptor(check.Stream()))
	handler := &callerServer{}
	healthpb.RegisterHealthServer(srv, handler)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return handler, lis.Addr().String(), logs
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

// CallerProof against a server that only logs, so that every call arrives and
// the caller it was given can be read. Unary and streaming calls behave alike.
func TestCallerProof(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	srv, addr, _ := startCallerServer(t, middleware.CallerCheckConfig{PublicKey: &key.PublicKey, InternalToken: callerCheckToken})
	client := dialCaller(t, addr, middleware.CallerProof(callerCheckToken)...)
	user, company := uuid.New(), uuid.New()
	token := callerToken(t, key, user, company, time.Now().Add(time.Hour))
	claims := &consts.UserClaims{UserID: user, CompanyID: &company}

	bg := context.Background()
	web := middleware.WithClientOrigin(bg, &middleware.ClientOrigin{})
	guest := middleware.WithActor(web, &consts.Actor{IsGuest: true, Claims: claims})
	guestDone, cancel := context.WithCancel(guest)
	cancel()

	const (
		asUser = iota
		asService
		nothing
	)
	cases := []struct {
		name    string
		ctx     context.Context
		want    int
		id      uuid.UUID
		company *uuid.UUID
	}{
		{"signed-in user", middleware.WithActor(web, &consts.Actor{ID: user, Token: &token, Claims: claims}), asUser, user, &company},
		{"system actor", middleware.WithCompanySystemActor(bg, company), asService, uuid.Nil, &company},
		{"no actor in the background", bg, asService, uuid.Nil, nil},
		{"actor without a token", middleware.WithActor(bg, &consts.Actor{ID: user, Claims: claims}), asService, user, &company},
		{"guest", guest, nothing, uuid.Nil, nil},
		{"guest without a web request", middleware.WithActor(bg, &consts.Actor{IsGuest: true, Claims: claims}), nothing, uuid.Nil, nil},
		{"guest in a detached context", context.WithoutCancel(guestDone), nothing, uuid.Nil, nil},
		{"guest cleared from the context", middleware.WithActor(guest, nil), nothing, uuid.Nil, nil},
		{"web request without an actor", web, nothing, uuid.Nil, nil},
		{"web request without an actor, detached", context.WithoutCancel(web), nothing, uuid.Nil, nil},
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
			seen := srv.take()
			require.Len(t, seen, 2)
			for _, s := range seen {
				require.Equal(t, tc.want == asService, s.internalToken, "internal token sent")
				if tc.want == nothing {
					require.Nil(t, s.caller)
					continue
				}
				require.NotNil(t, s.caller)
				require.Equal(t, tc.want == asService, s.caller.IsSystem)
				require.Equal(t, tc.id, s.caller.ID)
				require.Equal(t, tc.company, s.caller.GetCompanyID())
			}
		})
	}
}

// A route without sign-in that starts a goroutine: on the detached request
// context nothing is sent, on a fresh context the work is the service's own.
func TestCallerProofFromAWebRoute(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	srv, addr, _ := startCallerServer(t, middleware.CallerCheckConfig{PublicKey: &key.PublicKey, InternalToken: callerCheckToken})
	client := dialCaller(t, addr, middleware.CallerProof(callerCheckToken)...)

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
	web := httptest.NewServer(router)
	defer web.Close()

	for path, asService := range map[string]bool{"/detached": false, "/cleared": false, "/fresh": true} {
		t.Run(path, func(t *testing.T) {
			res, err := http.Get(web.URL + path)
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			<-done
			seen := srv.take()
			require.Len(t, seen, 2)
			for _, s := range seen {
				require.Equal(t, asService, s.internalToken)
				require.Equal(t, asService, s.caller != nil)
			}
		})
	}
}
