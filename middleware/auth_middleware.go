package middleware

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/eventlog/permissiondenied"
	"github.com/TMS360/backend-pkg/utils"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// IdentifyUser извлекает и проверяет JWT из заголовка Authorization и устанавливает информацию о пользователе в контекст.
//
// Здесь же в контекст кладётся ClientOrigin (IP + user-agent). Это единственная
// точка, которую подключают все сервисы, поэтому origin попадает в контекст
// каждого запроса без правок в самих сабграфах — ровно так же, как actor.
// tmsdb.writeEvent читает его при штамповке outbox-события (DEV-1411).
func IdentifyUser(rsaPubKey *rsa.PublicKey) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		// 0. Origin ставим до аутентификации: он нужен и анонимным, и гостевым
		// запросам, и запросам с невалидным токеном.
		ctx.Request = ctx.Request.WithContext(
			WithClientOrigin(ctx.Request.Context(), ResolveClientOrigin(ctx.Request)),
		)
		// DEV-3618: a trusted internal bulk read (X-Internal-Token +
		// X-Bulk-Read-Limit) may ask list queries for pages above their ceiling.
		ctx.Request = withRequestBulkReadLimit(ctx.Request)

		// 1. Attempt System User Authentication
		if authHeader := ctx.GetHeader("Authorization"); authHeader != "" {
			actor, err := parseAuthToken(authHeader, rsaPubKey)
			if err == nil {
				ctx.Request = ctx.Request.WithContext(WithActor(ctx.Request.Context(), actor))
				ctx.Next()
				return
			}
			slog.Debug("System auth attempt failed", "error", err)
		}

		// 3. Unauthenticated (Anonymous)
		ctx.Next()
	}
}

// RequireAuth проверяет, был ли пользователь установлен в контекст предыдущим middleware
func RequireAuth() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		actor, err := GetActor(ctx.Request.Context())
		if err != nil {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}

		// Prevent guests from accessing standard REST routes
		if actor.IsGuest {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}
		if refuseConnector(ctx, actor) {
			return
		}

		ctx.Next()
	}
}

// RequirePerms is the REST mirror of the GraphQL @hasPerm directive. Both read
// the perms IdentifyUserPerms stashed in ctx and check them with the same
// hierarchical auth.HasPermission — so a route and a resolver gated on the same
// code behave identically. Holding ANY of perms passes (OR semantics, like the
// directive).
//
// A share-link guest is always refused (DEV-4758): a guest holds no perms, and
// a route that serves guests is mounted without RequirePerms behind
// RequireAuthOrGuest + CheckGuestResource, which then check the shared record.
func RequirePerms(perms ...string) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		actor, err := GetActor(ctx.Request.Context())
		if err != nil || actor == nil {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}

		if actor.IsGuest {
			ctx.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Forbidden: share links cannot use this route"})
			return
		}
		if refuseConnector(ctx, actor) {
			return
		}
		if actor.IsSuperAdmin() {
			ctx.Next()
			return
		}

		reqCtx := ctx.Request.Context()
		if PermsUnresolved(reqCtx) {
			// DEV-1555: infra failure loading perms is not a real grant denial.
			ctx.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
				"error":   "PERMS_UNRESOLVED",
				"message": "permission service unavailable, please retry",
			})
			return
		}

		userPerms := GetUserPermsFromContext(reqCtx)
		for _, required := range perms {
			if HasPermission(userPerms, required) {
				ctx.Next()
				return
			}
		}

		const msg = "Forbidden: missing permission"
		permissiondenied.Record(reqCtx, actor.ID, actor.GetCompanyID(), msg, http.StatusForbidden)
		ctx.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": msg})
	}
}

// GetUserPermsFromContext returns the perms stashed by IdentifyUserPerms.
// Missing context entry → empty slice, which means deny-all under
// HasPermission's matching rules. The key and reader live in consts so auth
// (which stashes the perms) does not have to import middleware.
func GetUserPermsFromContext(ctx context.Context) []string {
	if perms, ok := ctx.Value(consts.PermsCtx).([]string); ok {
		return perms
	}
	return []string{}
}

// PermsUnresolved reports that IdentifyUserPerms failed to load the caller's
// permission list for this request. Gates must treat this as a temporary
// service failure, never as "missing permission" (DEV-1555).
func PermsUnresolved(ctx context.Context) bool {
	v, ok := ctx.Value(consts.PermsUnresolvedCtx).(bool)
	return ok && v
}

// RequireAdmin guards routes that require an admin or super_admin role.
// Must be installed AFTER RequireAuth so that an actor is in context.
// Used by destructive ops endpoints (e.g. the tenant-data cleaner).
func RequireAdmin() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		actor, err := GetActor(ctx.Request.Context())
		if err != nil || actor == nil {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}
		if !actor.IsAdmin() && !actor.IsSuperAdmin() {
			ctx.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Admin role required"})
			return
		}
		ctx.Next()
	}
}

// RequireSuperAdmin guards routes restricted to super_admin only. Stricter than
// RequireAdmin — used for the most destructive ops (tenant cleaner orchestrator).
func RequireSuperAdmin() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		actor, err := GetActor(ctx.Request.Context())
		if err != nil || actor == nil {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}
		if !actor.IsSuperAdmin() {
			ctx.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Super admin role required"})
			return
		}
		ctx.Next()
	}
}

// RequireAuthOrGuest allows access if there's a valid-authenticated user or a guest token, but not if unauthenticated
func RequireAuthOrGuest() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		actor, err := GetActor(ctx.Request.Context())
		if err != nil {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}
		if refuseConnector(ctx, actor) {
			return
		}

		ctx.Next()
	}
}

type connectorAllowedKey struct{}

// AllowConnector opts a REST route in to the AI connector's token. RequireAuth,
// RequireAuthOrGuest and RequirePerms refuse that token (403) on every other
// route. Put it in front of them in the handler chain:
//
//	api.GET(path, AllowConnector(), RequireAuth(), handler)
func AllowConnector() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		ctx.Request = ctx.Request.WithContext(context.WithValue(ctx.Request.Context(), connectorAllowedKey{}, true))
		ctx.Next()
	}
}

// refuseConnector answers 403 and reports true when a connector token reaches a
// route that did not opt in with AllowConnector.
func refuseConnector(ctx *gin.Context, actor *consts.Actor) bool {
	if actor == nil || !actor.Connector {
		return false
	}
	if allowed, _ := ctx.Request.Context().Value(connectorAllowedKey{}).(bool); allowed {
		return false
	}
	ctx.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Forbidden: this token cannot use this route"})
	return true
}

// CheckGuestResource checks if the actor is a guest and if so, verifies that their claims allow access to the specified resources.
func CheckGuestResource(allowedResources []string) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		actor, _ := GetActor(ctx.Request.Context())
		if !actor.IsGuest {
			ctx.Next()
			return
		}

		for _, r := range allowedResources {
			if actor.Claims.Resource == r {
				ctx.Next()
				return
			}
		}

		ctx.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Forbidden: guest access not allowed for this resource"})
	}
}

func ClearAuthContext() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		ctx.Request = ctx.Request.WithContext(WithActor(ctx.Request.Context(), nil))
		ctx.Next()
	}
}

func WithActor(ctx context.Context, actor *consts.Actor) context.Context {
	return context.WithValue(ctx, consts.ActorCtx, actor)
}

func WithSystemActor(ctx context.Context) context.Context {
	return context.WithValue(ctx, consts.ActorCtx, &consts.Actor{ID: uuid.Nil, IsSystem: true})
}

// WithCompanySystemActor is the middleware-side wrapper of
// consts.WithCompanySystemActor: a system actor that carries the company it
// acts for, so the history event a scheduler or a Kafka handler writes lands on
// that company's Activity page instead of being lost (DEV-5501).
func WithCompanySystemActor(ctx context.Context, companyID uuid.UUID) context.Context {
	return consts.WithCompanySystemActor(ctx, companyID)
}

// GetActor safely extracts the actor.
func GetActor(ctx context.Context) (*consts.Actor, error) {
	actor, ok := ctx.Value(consts.ActorCtx).(*consts.Actor)
	if !ok {
		return nil, errors.New("actor not found in context")
	}
	return actor, nil
}

// MustGetActor for when you are sure (or want to panic/default)
func MustGetActor(ctx context.Context) *consts.Actor {
	actor, ok := ctx.Value(consts.ActorCtx).(*consts.Actor)
	if !ok {
		return &consts.Actor{ID: uuid.Nil, Claims: nil, IsSystem: true}
	}
	return actor
}

func parseAuthToken(authHeader string, publicKey *rsa.PublicKey) (*consts.Actor, error) {
	parts := strings.Split(authHeader, " ")
	if len(parts) != 2 || parts[0] != "Bearer" {
		return nil, errors.New("invalid authorization header format")
	}

	tokenString := parts[1]
	token, err := jwt.ParseWithClaims(tokenString, &consts.UserClaims{}, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return publicKey, nil
	})

	if err != nil || !token.Valid {
		return nil, fmt.Errorf("invalid token: %w", err)
	}

	claims, ok := token.Claims.(*consts.UserClaims)
	if !ok {
		return nil, errors.New("failed to cast user claims")
	}

	claims.PopulateMaps()

	return &consts.Actor{
		ID:        claims.UserID,
		Claims:    claims,
		Token:     utils.Pointer(tokenString),
		IsGuest:   false,
		Connector: slices.Contains(claims.Audience, consts.ConnectorAudience),
	}, nil
}
