package tmsgraphql

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/middleware"
)

// EnvEntityCallerCheck switches the caller check on federation entity lookups
// (the _entities root field). "enforce" refuses; anything else, unset
// included, is observe mode: the lookup runs and the would-be refusal is
// logged (at most once a minute).
const EnvEntityCallerCheck = "ENTITY_CALLER_CHECK"

// Option changes NewHandler defaults.
type Option func(*handlerOptions)

type handlerOptions struct {
	guestEntities bool
}

// WithGuestEntityLookups lets a share-link guest through the entity caller
// check. Use it only in a service whose entity resolvers check the guest's
// shared record themselves.
func WithGuestEntityLookups() Option {
	return func(o *handlerOptions) { o.guestEntities = true }
}

// entityCallerCheck refuses an entity lookup that has no signed-in caller,
// and one from a share-link guest unless the service allows guests. A system
// actor (set in-process only) and a signed-in user go through; the tenant
// scope then applies as for any other read.
func entityCallerCheck(o handlerOptions) graphql.RootFieldMiddleware {
	enforce := strings.EqualFold(strings.TrimSpace(os.Getenv(EnvEntityCallerCheck)), "enforce")
	var lastLog atomic.Int64
	return func(ctx context.Context, next graphql.RootResolver) graphql.Marshaler {
		rf := graphql.GetRootFieldContext(ctx)
		if rf == nil || rf.Field.Name != "_entities" {
			return next(ctx)
		}
		reason := entityCallerRefusal(ctx, o)
		if reason == "" {
			return next(ctx)
		}
		logEntityCaller(&lastLog, enforce, reason)
		if !enforce {
			return next(ctx)
		}
		graphql.AddError(ctx, consts.ErrUnauthorized)
		return graphql.Null
	}
}

func entityCallerRefusal(ctx context.Context, o handlerOptions) string {
	actor, err := middleware.GetActor(ctx)
	switch {
	case err != nil || actor == nil:
		return "no caller"
	case actor.IsGuest && !o.guestEntities:
		return "guest caller"
	}
	return ""
}

func logEntityCaller(last *atomic.Int64, enforce bool, reason string) {
	now := time.Now().Unix()
	prev := last.Load()
	if now-prev < 60 || !last.CompareAndSwap(prev, now) {
		return
	}
	mode := "observe mode, let through"
	if enforce {
		mode = "refused"
	}
	slog.Warn("entity lookup caller check: "+reason+" ("+mode+")", "env", EnvEntityCallerCheck)
}
