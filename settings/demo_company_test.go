package settings

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/TMS360/backend-pkg/cache"
	"github.com/TMS360/backend-pkg/response"
	"github.com/go-redis/redis/v8"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestDemoCompanyCacheKey(t *testing.T) {
	id := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	require.Equal(t, "company:is_demo:11111111-2222-3333-4444-555555555555", DemoCompanyCacheKey(id))
}

func TestReadDemoCompanyMarkFrom(t *testing.T) {
	id := uuid.New()
	boom := errors.New("redis timeout")

	t.Run("active demo mark", func(t *testing.T) {
		var gotKey string
		mark, isDemo, err := ReadDemoCompanyMarkFrom(func(key string, dest any) error {
			gotKey = key
			ptr := dest.(*DemoCompanyMark)
			*ptr = DemoCompanyMark{IsDemo: true, RealCompanyName: "Swift Haul"}
			return nil
		}, id)
		require.NoError(t, err)
		require.Equal(t, DemoCompanyCacheKey(id), gotKey)
		require.True(t, isDemo)
		require.Equal(t, "Swift Haul", mark.RealCompanyName)
	})

	t.Run("cache miss means not demo", func(t *testing.T) {
		mark, isDemo, err := ReadDemoCompanyMarkFrom(func(_ string, _ any) error {
			return redis.Nil
		}, id)
		require.NoError(t, err)
		require.False(t, isDemo)
		require.Equal(t, DemoCompanyMark{}, mark)
	})

	t.Run("cache error fails closed with error", func(t *testing.T) {
		_, isDemo, err := ReadDemoCompanyMarkFrom(func(_ string, _ any) error {
			return boom
		}, id)
		require.ErrorIs(t, err, boom)
		require.False(t, isDemo)
	})

	t.Run("nil company id returns false without calling reader", func(t *testing.T) {
		called := false
		_, isDemo, err := ReadDemoCompanyMarkFrom(func(_ string, _ any) error {
			called = true
			return nil
		}, uuid.Nil)
		require.NoError(t, err)
		require.False(t, isDemo)
		require.False(t, called)
	})
}

func TestIsDemoCompany_UninitializedCacheReturnsError(t *testing.T) {
	prev := cache.Client()
	cache.Init(nil)
	t.Cleanup(func() { cache.Init(prev) })

	isDemo, err := IsDemoCompany(context.Background(), uuid.New())
	require.Error(t, err)
	require.False(t, isDemo)

	require.Error(t, SetDemoCompany(context.Background(), uuid.New(), "Swift Haul"))
	require.Error(t, ClearDemoCompany(context.Background(), uuid.New()))
}

func TestDemoCompanyNoKeysError(t *testing.T) {
	err := DemoCompanyNoKeysError("Swift Haul")
	require.Equal(t, http.StatusForbidden, err.ErrorStatus())
	require.Equal(t, "This is a demo company — keys can only be saved in Swift Haul", err.UserMessage())
	coded, ok := err.(response.CodedError)
	require.True(t, ok)
	require.Equal(t, DemoCompanyNoKeysCode, coded.ErrorCodeString())

	fallback := DemoCompanyNoKeysError("   ")
	require.Equal(t, "This is a demo company — keys can only be saved in your real company", fallback.UserMessage())
}
