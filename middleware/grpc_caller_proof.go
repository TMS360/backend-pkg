package middleware

import (
	"context"

	"github.com/TMS360/backend-pkg/consts"
	"google.golang.org/grpc"
)

// CallerProof returns the dial options that make a call say who is asking: the
// signed-in user's token, or the shared internal token for work the service does
// itself. AuthClientInterceptor alone sends nothing for such work unless the
// context already carries a system actor.
//
// Work that outlives its request keeps the request's caller when it runs on
// context.WithoutCancel(ctx); a fresh context.Background() counts as the
// service's own work.
func CallerProof(internalToken string) []grpc.DialOption {
	unary := AuthClientInterceptor(internalToken)
	stream := AuthStreamClientInterceptor(internalToken)
	return []grpc.DialOption{
		grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			return unary(withServiceActor(ctx), method, req, reply, cc, invoker, opts...)
		}),
		grpc.WithChainStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
			return stream(withServiceActor(ctx), desc, cc, method, streamer, opts...)
		}),
	}
}

// withServiceActor returns ctx with a system actor when the service itself is
// calling: a background context without an actor, or an actor that is neither a
// guest nor signed in with a token (an event's author), whose id and company are
// kept. Any other context is returned unchanged. Only the outgoing call sees the
// result; the caller's own context, and so its tenant scope, stays as it was.
func withServiceActor(ctx context.Context) context.Context {
	actor, err := GetActor(ctx)
	if err != nil {
		if GetClientOrigin(ctx) != nil {
			return ctx // an inbound web request nobody signed in to
		}
		return WithSystemActor(ctx)
	}
	if actor == nil || actor.IsGuest || actor.IsSystem || (actor.Token != nil && *actor.Token != "") {
		return ctx
	}
	service := &consts.Actor{ID: actor.ID, IsSystem: true}
	if companyID := actor.GetCompanyID(); companyID != nil {
		service.Claims = &consts.UserClaims{CompanyID: companyID}
	}
	return WithActor(ctx, service)
}
