package tests

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/auth"
	"github.com/TMS360/backend-pkg/cache"
	"github.com/TMS360/backend-pkg/consts"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// IssuedBeforeCutoff is the pure core of the revocation decision. These cases
// pin the two things that matter: an old token IS rejected, and clock skew never
// rejects a token that was actually issued after the cutoff.
func TestIssuedBeforeCutoff(t *testing.T) {
	cutoff := time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name     string
		issuedAt time.Time
		want     bool
	}{
		{
			name:     "issued days before cutoff is revoked",
			issuedAt: cutoff.Add(-7 * 24 * time.Hour),
			want:     true,
		},
		{
			name:     "issued just before cutoff, beyond skew, is revoked",
			issuedAt: cutoff.Add(-auth.RevocationClockSkew - time.Second),
			want:     true,
		},
		{
			name:     "issued within skew before cutoff is NOT revoked (clock skew guard)",
			issuedAt: cutoff.Add(-auth.RevocationClockSkew + time.Second),
			want:     false,
		},
		{
			name:     "issued exactly at cutoff is NOT revoked",
			issuedAt: cutoff,
			want:     false,
		},
		{
			name:     "issued after cutoff (fresh refresh) is NOT revoked",
			issuedAt: cutoff.Add(time.Minute),
			want:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := auth.IssuedBeforeCutoff(tc.issuedAt, cutoff); got != tc.want {
				t.Fatalf("IssuedBeforeCutoff(%s, %s) = %v, want %v", tc.issuedAt, cutoff, got, tc.want)
			}
		})
	}
}

// The marker must outlive the longest access token that could still be
// presented, otherwise a revoked token could survive its own cutoff. Guards
// against someone shortening the TTL below the (historical) 7-day access token.
func TestTokensValidAfterTTLOutlivesLongestToken(t *testing.T) {
	const longestObservedAccessToken = 7 * 24 * time.Hour
	if auth.TokensValidAfterTTL <= longestObservedAccessToken {
		t.Fatalf("TokensValidAfterTTL %s must exceed the longest access-token life %s",
			auth.TokensValidAfterTTL, longestObservedAccessToken)
	}
	if auth.SessionRevokedTTL <= longestObservedAccessToken {
		t.Fatalf("SessionRevokedTTL %s must exceed the longest access-token life %s",
			auth.SessionRevokedTTL, longestObservedAccessToken)
	}
}

type fakeRedisEntry struct {
	value string
	ttlMs int64
}

type fakeRedisServer struct {
	ln      net.Listener
	mu      sync.Mutex
	entries map[string]fakeRedisEntry
}

func startFakeRedis(t *testing.T) *fakeRedisServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &fakeRedisServer{
		ln:      ln,
		entries: make(map[string]fakeRedisEntry),
	}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *fakeRedisServer) addr() string {
	return s.ln.Addr().String()
}

func (s *fakeRedisServer) entry(key string) (fakeRedisEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[key]
	return e, ok
}

func (s *fakeRedisServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *fakeRedisServer) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	for {
		args, err := readRESPArray(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		switch strings.ToUpper(args[0]) {
		case "GET":
			if len(args) < 2 {
				_, _ = w.WriteString("-ERR wrong number of arguments\r\n")
				_ = w.Flush()
				continue
			}
			s.mu.Lock()
			e, ok := s.entries[args[1]]
			s.mu.Unlock()
			if !ok {
				_, _ = w.WriteString("$-1\r\n")
			} else {
				_, _ = fmt.Fprintf(w, "$%d\r\n%s\r\n", len(e.value), e.value)
			}
		case "SET":
			if len(args) < 3 {
				_, _ = w.WriteString("-ERR wrong number of arguments\r\n")
				_ = w.Flush()
				continue
			}
			var ttlMs int64
			for i := 3; i+1 < len(args); i++ {
				flag := strings.ToUpper(args[i])
				if flag == "PX" {
					ttlMs, _ = strconv.ParseInt(args[i+1], 10, 64)
				} else if flag == "EX" {
					sec, _ := strconv.ParseInt(args[i+1], 10, 64)
					ttlMs = sec * 1000
				}
			}
			s.mu.Lock()
			s.entries[args[1]] = fakeRedisEntry{value: args[2], ttlMs: ttlMs}
			s.mu.Unlock()
			_, _ = w.WriteString("+OK\r\n")
		default:
			_, _ = w.WriteString("+OK\r\n")
		}
		_ = w.Flush()
	}
}

func readRESPArray(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return nil, fmt.Errorf("unexpected RESP prefix: %q", line)
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		lenLine, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		lenLine = strings.TrimRight(lenLine, "\r\n")
		if !strings.HasPrefix(lenLine, "$") {
			return nil, fmt.Errorf("unexpected bulk prefix: %q", lenLine)
		}
		size, err := strconv.Atoi(lenLine[1:])
		if err != nil {
			return nil, err
		}
		buf := make([]byte, size+2)
		if _, err := r.Read(buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:size]))
	}
	return args, nil
}

func withTestRedis(t *testing.T, rdb *redis.Client) {
	t.Helper()
	prev := cache.Client()
	cache.Init(rdb)
	t.Cleanup(func() {
		cache.Init(prev)
		_ = rdb.Close()
	})
}

type stubAuthClient struct {
	perms []string
}

func (c stubAuthClient) ResolveUserPerms(_ context.Context, _ uuid.UUID) ([]string, error) {
	return c.perms, nil
}

func runIdentifyUserPerms(actor *consts.Actor, route string, exemptPrefixes ...string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if actor != nil {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), consts.ActorCtx, actor))
		}
		c.Next()
	})
	pr := auth.NewPermResolver(stubAuthClient{perms: []string{"loads.view"}})
	r.Use(auth.IdentifyUserPerms(pr, exemptPrefixes...))
	r.GET(route, func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	req := httptest.NewRequest(http.MethodGet, route, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestUserClaimsSessionIDJSON(t *testing.T) {
	uid := uuid.New()
	sid := uuid.New().String()

	withSID := consts.UserClaims{UserID: uid, SessionID: sid}
	raw, err := json.Marshal(withSID)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"sid":"`+sid+`"`)

	var decoded consts.UserClaims
	require.NoError(t, json.Unmarshal(raw, &decoded))
	assert.Equal(t, sid, decoded.SessionID)

	withoutSID := consts.UserClaims{UserID: uid}
	rawLegacy, err := json.Marshal(withoutSID)
	require.NoError(t, err)
	assert.NotContains(t, string(rawLegacy), `"sid"`)
}

func TestSessionRevocationHelpersAndTTL(t *testing.T) {
	srv := startFakeRedis(t)
	rdb := redis.NewClient(&redis.Options{Addr: srv.addr()})
	withTestRedis(t, rdb)

	ctx := context.Background()
	sidA := uuid.New().String()
	sidB := uuid.New().String()

	// Empty sid is always a safe no-op.
	require.NoError(t, auth.RevokeSessionToken(ctx, ""))
	revoked, err := auth.SessionRevoked(ctx, "")
	require.NoError(t, err)
	assert.False(t, revoked)

	// Revoking session A marks only session A with bounded TTL.
	require.NoError(t, auth.RevokeSessionToken(ctx, sidA))

	entry, ok := srv.entry("session_revoked:" + sidA)
	require.True(t, ok, "expected session_revoked:<sidA> in Redis")
	assert.Equal(t, auth.SessionRevokedTTL.Milliseconds(), entry.ttlMs)

	revokedA, err := auth.SessionRevoked(ctx, sidA)
	require.NoError(t, err)
	assert.True(t, revokedA)

	revokedB, err := auth.SessionRevoked(ctx, sidB)
	require.NoError(t, err)
	assert.False(t, revokedB)
}

func TestIdentifyUserPermsPerSessionAndUserCutoff(t *testing.T) {
	srv := startFakeRedis(t)
	rdb := redis.NewClient(&redis.Options{Addr: srv.addr()})
	withTestRedis(t, rdb)

	ctx := context.Background()
	userID := uuid.New()
	sidA := uuid.New().String()
	sidB := uuid.New().String()
	issuedAt := time.Now().Add(-time.Minute)

	actorA := &consts.Actor{
		ID: userID,
		Claims: &consts.UserClaims{
			UserID:           userID,
			SessionID:        sidA,
			RegisteredClaims: jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(issuedAt)},
		},
	}
	actorB := &consts.Actor{
		ID: userID,
		Claims: &consts.UserClaims{
			UserID:           userID,
			SessionID:        sidB,
			RegisteredClaims: jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(issuedAt)},
		},
	}
	legacyActor := &consts.Actor{
		ID: userID,
		Claims: &consts.UserClaims{
			UserID:           userID,
			RegisteredClaims: jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(issuedAt)},
		},
	}

	// AC1: Revoking Session A rejects A (401 token_revoked) while B and legacy stay 200.
	require.NoError(t, auth.RevokeSessionToken(ctx, sidA))

	recA := runIdentifyUserPerms(actorA, "/graphql")
	assert.Equal(t, http.StatusUnauthorized, recA.Code)
	assert.Contains(t, recA.Body.String(), consts.CodeTokenRevoked)

	recB := runIdentifyUserPerms(actorB, "/graphql")
	assert.Equal(t, http.StatusOK, recB.Code)

	recLegacy := runIdentifyUserPerms(legacyActor, "/graphql")
	assert.Equal(t, http.StatusOK, recLegacy.Code)

	// Exempt route (/api/auth) still allows even a revoked session.
	recExempt := runIdentifyUserPerms(actorA, "/api/auth/refresh", "/api/auth")
	assert.Equal(t, http.StatusOK, recExempt.Code)

	// Guest and system actors are exempt from revocation.
	recSystem := runIdentifyUserPerms(&consts.Actor{ID: userID, IsSystem: true, Claims: actorA.Claims}, "/graphql")
	assert.Equal(t, http.StatusOK, recSystem.Code)
	recGuest := runIdentifyUserPerms(&consts.Actor{ID: userID, IsGuest: true, Claims: actorA.Claims}, "/graphql")
	assert.Equal(t, http.StatusOK, recGuest.Code)

	// AC3 & AC4: Per-user cutoff rejects ALL sessions including B and legacy (no sid).
	require.NoError(t, auth.RevokeUserTokens(ctx, userID))

	recBAfterCutoff := runIdentifyUserPerms(actorB, "/graphql")
	assert.Equal(t, http.StatusUnauthorized, recBAfterCutoff.Code)
	assert.Contains(t, recBAfterCutoff.Body.String(), consts.CodeTokenRevoked)

	recLegacyAfterCutoff := runIdentifyUserPerms(legacyActor, "/graphql")
	assert.Equal(t, http.StatusUnauthorized, recLegacyAfterCutoff.Code)
	assert.Contains(t, recLegacyAfterCutoff.Body.String(), consts.CodeTokenRevoked)
}

func TestIdentifyUserPermsFailOpenOnRedisError(t *testing.T) {
	// AC5: unreachable Redis fails open for both SessionRevoked and TokenRevoked.
	rdb := redis.NewClient(&redis.Options{
		Addr:        "127.0.0.1:1",
		DialTimeout: 50 * time.Millisecond,
		MaxRetries:  -1,
	})
	withTestRedis(t, rdb)

	sid := uuid.New().String()
	revoked, err := auth.SessionRevoked(context.Background(), sid)
	assert.False(t, revoked)
	assert.Error(t, err)

	userID := uuid.New()
	actor := &consts.Actor{
		ID: userID,
		Claims: &consts.UserClaims{
			UserID:           userID,
			SessionID:        sid,
			RegisteredClaims: jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(time.Now().Add(-time.Minute))},
		},
	}
	rec := runIdentifyUserPerms(actor, "/graphql")
	assert.Equal(t, http.StatusOK, rec.Code)
}
