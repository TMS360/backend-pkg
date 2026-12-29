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
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// These tests dial a real gRPC server over local TCP. Its handlers report the
// caller they were given, for a unary and for a streaming call.

const callerCheckToken = "caller-check-internal-token"

type seenCaller struct {
	caller, actor *consts.Actor
	kind          middleware.CallerKind
	internalToken bool // the call carried an internal token
}

type callerServer struct {
	healthpb.UnimplementedHealthServer
	mu   sync.Mutex
	seen []seenCaller
}

func (s *callerServer) saw(ctx context.Context) {
	actor, _ := middleware.GetActor(ctx)
	caller, kind := middleware.VerifiedCaller(ctx)
	md, _ := metadata.FromIncomingContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, seenCaller{caller: caller, kind: kind, actor: actor, internalToken: len(md.Get("x-internal-token")) > 0})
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
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serveCallersOn(t, lis, cfg, handler)
	return lis.Addr().String()
}

func serveCallersOn(t *testing.T, lis net.Listener, cfg middleware.CallerCheckConfig, handler healthpb.HealthServer) {
	t.Helper()
	check := middleware.NewCallerCheck(cfg)
	srv := grpc.NewServer(grpc.UnaryInterceptor(check.Unary()), grpc.StreamInterceptor(check.Stream()))
	healthpb.RegisterHealthServer(srv, handler)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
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

func callerToken(t *testing.T, key *rsa.PrivateKey, user, company uuid.UUID, exp time.Time, change ...func(*consts.UserClaims)) string {
	t.Helper()
	claims := &consts.UserClaims{
		UserID: user, CompanyID: &company, ActorType: consts.ActorCourier,
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(exp)},
	}
	for _, c := range change {
		c(claims)
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(key)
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
	connector := callerToken(t, key, user, company, time.Now().Add(time.Hour), func(c *consts.UserClaims) {
		c.Audience = jwt.ClaimStrings{consts.ConnectorAudience}
	})
	broker := callerToken(t, key, user, company, time.Now().Add(time.Hour), func(c *consts.UserClaims) { c.ActorType = consts.ActorBroker })
	driver := callerToken(t, key, user, company, time.Now().Add(time.Hour), func(c *consts.UserClaims) { c.Roles = []string{"driver"} })
	noType := callerToken(t, key, user, company, time.Now().Add(time.Hour), func(c *consts.UserClaims) { c.ActorType = "" })
	newType := callerToken(t, key, user, company, time.Now().Add(time.Hour), func(c *consts.UserClaims) { c.ActorType = "robot" })
	foreign := callerToken(t, otherKey, user, company, time.Now().Add(time.Hour))

	full := middleware.CallerCheckConfig{PublicKey: &key.PublicKey, InternalToken: callerCheckToken}
	noKey := middleware.CallerCheckConfig{InternalToken: callerCheckToken}
	noToken := middleware.CallerCheckConfig{PublicKey: &key.PublicKey}

	cases := []struct {
		name string
		cfg  middleware.CallerCheckConfig
		md   []string
		kind middleware.CallerKind // "" when nobody is verified
		log  string
	}{
		{"user token", full, []string{"authorization", "Bearer " + valid}, middleware.CallerUser, "kind=user"},
		{"driver token", full, []string{"authorization", "Bearer " + driver}, middleware.CallerUser, "kind=user"},
		{"token without an actor type", full, []string{"authorization", "Bearer " + noType}, middleware.CallerOther, `reason="other actor type \"\""`},
		{"token of an unknown actor type", full, []string{"authorization", "Bearer " + newType}, middleware.CallerOther, `reason="other actor type \"robot\""`},
		{"connector token", full, []string{"authorization", "Bearer " + connector}, middleware.CallerConnector, "kind=connector"},
		{"broker token", full, []string{"authorization", "Bearer " + broker}, middleware.CallerBroker, "kind=broker"},
		{"internal token", full, []string{"x-internal-token", callerCheckToken, "x-actor-id", user.String(), "x-company-id", company.String()}, middleware.CallerInternal, "kind=internal"},
		{"internal token without a key", noKey, []string{"x-internal-token", callerCheckToken}, middleware.CallerInternal, "kind=internal"},
		{"no proof", full, nil, "", `reason="no caller proof"`},
		{"wrong internal token", full, []string{"x-internal-token", "wrong-secret"}, "", `reason="internal token mismatch"`},
		{"wrong internal token beside a valid user", full, []string{"x-internal-token", "wrong-secret", "authorization", "Bearer " + valid}, "", `reason="internal token mismatch"`},
		{"empty internal token, none configured", noToken, []string{"x-internal-token", ""}, "", `reason="internal token not configured"`},
		{"expired user token", full, []string{"authorization", "Bearer " + expired}, "", `reason="expired user token"`},
		{"user token of another key", full, []string{"authorization", "Bearer " + foreign}, "", `reason="invalid user token"`},
		{"not a token", full, []string{"authorization", "Bearer not-a-jwt"}, "", `reason="invalid user token"`},
		{"user token without a key", noKey, []string{"authorization", "Bearer " + valid}, "", `reason="public key not configured"`},
	}
	for _, mode := range []string{"", " Log-Only ", "unknown", middleware.CallerCheckEnforce, " Enforce "} {
		for _, tc := range cases {
			t.Run("mode="+mode+"/"+tc.name, func(t *testing.T) {
				tc.cfg.Mode = mode
				srv, addr, logs := startCallerServer(t, tc.cfg)
				client := dialCaller(t, addr)
				ctx := metadata.AppendToOutgoingContext(context.Background(), tc.md...)

				unary, stream := callBoth(ctx, client)
				seen := srv.take()
				if strings.EqualFold(strings.TrimSpace(mode), middleware.CallerCheckEnforce) && (tc.kind == "" || tc.kind == middleware.CallerOther) {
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
					require.Equal(t, tc.kind, s.kind)
					require.Equal(t, tc.kind != "", s.caller != nil)
					if s.caller != nil {
						require.Equal(t, tc.kind == middleware.CallerInternal, s.caller.IsSystem)
					}
				}
				out := logs.String()
				require.Contains(t, out, tc.log)
				require.Contains(t, out, "method=/grpc.health.v1.Health/Check")
				require.Contains(t, out, "method=/grpc.health.v1.Health/Watch")
				for _, secret := range []string{valid, driver, noType, newType, connector, broker, expired, foreign, callerCheckToken, "wrong-secret", "not-a-jwt"} {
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
		ctx = middleware.WithVerifiedCaller(ctx)
		if actor, err := middleware.GetActor(ctx); err == nil && actor == nil {
			return errors.New("a nil actor was put into the context")
		}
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

func TestCallerCheckMode(t *testing.T) {
	for mode, want := range map[string]string{
		"": "mode=log-only", "LOG-ONLY": "mode=log-only", "ENFORCE ": "mode=enforce", "true": "mode=log-only",
	} {
		_, _, logs := startCallerServer(t, middleware.CallerCheckConfig{Mode: mode})
		out := logs.String()
		require.Equal(t, 1, strings.Count(out, "grpc caller check active"))
		require.Contains(t, out, want)
		require.Equal(t, mode == "true", strings.Contains(out, "unknown mode"), mode)
	}
}

func TestCallerCheckExemptMethod(t *testing.T) {
	srv, addr, logs := startCallerServer(t, middleware.CallerCheckConfig{
		Mode: middleware.CallerCheckEnforce, Exempt: []string{healthpb.Health_Check_FullMethodName},
	})
	unary, stream := callBoth(context.Background(), dialCaller(t, addr))
	require.NoError(t, unary)
	require.Equal(t, codes.Unauthenticated, status.Code(stream), "only the listed method is exempt")
	require.Len(t, srv.take(), 1)
	require.NotContains(t, logs.String(), "method="+healthpb.Health_Check_FullMethodName)
}

// panicHandler is a log handler that always fails.
type panicHandler struct{ slog.Handler }

func (panicHandler) Enabled(context.Context, slog.Level) bool  { return true }
func (panicHandler) Handle(context.Context, slog.Record) error { panic("log handler") }

// A failing log changes no outcome and leaves the server running.
func TestCallerCheckSurvivesAFailingLog(t *testing.T) {
	proof := metadata.AppendToOutgoingContext(context.Background(), "x-internal-token", callerCheckToken)
	for _, mode := range []string{middleware.CallerCheckLogOnly, middleware.CallerCheckEnforce} {
		srv := &callerServer{}
		client := dialCaller(t, serveCallers(t, middleware.CallerCheckConfig{
			InternalToken: callerCheckToken, Mode: mode, Log: slog.New(panicHandler{}),
		}, srv))
		for range 2 {
			unary, stream := callBoth(context.Background(), client)
			want := codes.OK
			if mode == middleware.CallerCheckEnforce {
				want = codes.Unauthenticated
			}
			require.Equal(t, want, status.Code(unary))
			require.Equal(t, want, status.Code(stream))
			unary, stream = callBoth(proof, client)
			require.NoError(t, unary)
			require.NoError(t, stream)
		}
	}
}

// noAddrListener hands out connections that do not know their peer's address.
type noAddrListener struct{ net.Listener }

type noAddrConn struct{ net.Conn }

func (noAddrConn) RemoteAddr() net.Addr { return nil }

func (l noAddrListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return noAddrConn{conn}, nil
}

func TestCallerCheckWithoutAPeerAddress(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &callerServer{}
	serveCallersOn(t, noAddrListener{lis}, middleware.CallerCheckConfig{}, srv)
	unary, stream := callBoth(context.Background(), dialCaller(t, lis.Addr().String()))
	require.NoError(t, unary)
	require.NoError(t, stream)
	require.Len(t, srv.take(), 2)
}

// Every caller has its own address here, as with many short-lived containers.
func TestCallerCheckLineLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &lockedBuffer{}
		check := middleware.NewCallerCheck(middleware.CallerCheckConfig{Log: slog.New(slog.NewTextHandler(logs, nil))}).Unary()
		call := func(host int, method string) {
			ctx := peer.NewContext(context.Background(), &peer.Peer{Addr: &net.TCPAddr{IP: net.IPv4(10, 0, byte(host>>8), byte(host)), Port: 1}})
			served := false
			_, err := check(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method}, func(context.Context, any) (any, error) {
				served = true
				return nil, nil
			})
			require.NoError(t, err)
			require.True(t, served)
		}
		for i := range 5000 {
			call(i, "/a.B/C")
		}
		call(0, "/a.B/D")
		out := logs.String()
		require.Equal(t, 500, strings.Count(out, "caller not verified"))
		require.Equal(t, 1, strings.Count(out, "line limit reached"))
		require.NotContains(t, out, "left out")

		time.Sleep(time.Hour + time.Second)
		call(0, "/a.B/C")
		out = logs.String()
		require.Contains(t, out, "total=4501")
		require.Contains(t, out, "/a.B/C no caller proof:4500")
		require.Contains(t, out, "/a.B/D no caller proof:1")
		require.Equal(t, 501, strings.Count(out, "caller not verified"))
	})
}
