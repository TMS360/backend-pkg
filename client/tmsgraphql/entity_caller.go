package tmsgraphql

import (
	"context"
	"log/slog"
	"os"
	"slices"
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
	guestTypes map[string]bool
	// connectorMutations maps a connector scope to the mutations it opens.
	connectorMutations map[string]map[string]bool
}

// WithGuestEntityLookups lets a share-link guest through the entity caller
// check for the named entity types only, and only when every representation
// in the lookup is one of them. Name only types whose entity resolver checks
// the guest's shared record itself.
func WithGuestEntityLookups(typenames ...string) Option {
	return func(o *handlerOptions) {
		if o.guestTypes == nil {
			o.guestTypes = map[string]bool{}
		}
		for _, t := range typenames {
			o.guestTypes[t] = true
		}
	}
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
		reason := entityCallerRefusal(ctx, o, rf.Field)
		if reason == "" {
			return next(ctx)
		}
		logEntityCaller(&lastLog, enforce, reason, entityTypes(ctx, rf.Field))
		if !enforce {
			return next(ctx)
		}
		graphql.AddError(ctx, consts.ErrUnauthorized)
		return graphql.Null
	}
}

func entityCallerRefusal(ctx context.Context, o handlerOptions, field graphql.CollectedField) string {
	actor, err := middleware.GetActor(ctx)
	switch {
	case err != nil || actor == nil:
		return "no caller"
	case actor.IsGuest && !guestTypesAllowed(ctx, o, field):
		return "guest caller"
	}
	return ""
}

// guestTypesAllowed reports whether every representation of the lookup names
// a type the service allows guests to look up.
func guestTypesAllowed(ctx context.Context, o handlerOptions, field graphql.CollectedField) bool {
	if len(o.guestTypes) == 0 {
		return false
	}
	types := entityTypes(ctx, field)
	if len(types) == 0 {
		return false
	}
	for _, name := range types {
		if !o.guestTypes[name] {
			return false
		}
	}
	return true
}

// entityTypes returns the __typename of each representation of the lookup
// (type names only, never the keys).
func entityTypes(ctx context.Context, field graphql.CollectedField) []string {
	var vars map[string]any
	if graphql.HasOperationContext(ctx) {
		vars = graphql.GetOperationContext(ctx).Variables
	}
	reps, _ := field.ArgumentMap(vars)["representations"].([]any)
	types := make([]string, 0, len(reps))
	for _, r := range reps {
		m, _ := r.(map[string]any)
		name, _ := m["__typename"].(string)
		types = append(types, name)
	}
	return types
}

func logEntityCaller(last *atomic.Int64, enforce bool, reason string, types []string) {
	now := time.Now().Unix()
	prev := last.Load()
	if now-prev < 60 || !last.CompareAndSwap(prev, now) {
		return
	}
	mode := "observe mode, let through"
	if enforce {
		mode = "refused"
	}
	slog.Warn("entity lookup caller check: "+reason+" ("+mode+")", "env", EnvEntityCallerCheck, "types", strings.Join(slices.Compact(slices.Sorted(slices.Values(types))), ","))
}
