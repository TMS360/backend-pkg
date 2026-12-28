package tmsgraphql

import (
	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/TMS360/backend-pkg/consts"
)

// WithConnectorMutations lets a connector token that carries the scope run the
// named mutations of this service. The token stays read-only for everything
// else, and a service that does not use this option accepts no mutation from it.
// A mutation belongs to one scope: naming it again moves it to the later one.
//
// The option opens the door only: permissions, limits and what each mutation
// may do for a connector caller are checked by the service.
func WithConnectorMutations(scope string, mutations ...string) Option {
	return func(o *handlerOptions) {
		if o.connectorMutations == nil {
			o.connectorMutations = map[string]string{}
		}
		for _, m := range mutations {
			o.connectorMutations[m] = scope
		}
	}
}

// connectorMutationsAllow reports whether the operation is a mutation whose
// every root field is open to this connector token. One field that is not open
// refuses the whole operation, so nothing in it runs.
//
// The fields are collected the way the executor collects them: schema names,
// fragments included, without the ones @skip or @include leave out. No type is
// named, so a fragment is read whatever its type condition says.
func (o handlerOptions) connectorMutationsAllow(actor *consts.Actor, oc *graphql.OperationContext) bool {
	if oc.Operation.Operation != ast.Mutation || !actor.IsConnector() || !actor.IsReadOnly() {
		return false
	}
	fields := graphql.CollectFields(oc, oc.Operation.SelectionSet, nil)
	for _, field := range fields {
		scope, open := o.connectorMutations[field.Name]
		if !open || !actor.HasScope(scope) {
			return false
		}
	}
	return len(fields) > 0
}
