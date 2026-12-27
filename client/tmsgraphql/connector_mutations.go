package tmsgraphql

import (
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/TMS360/backend-pkg/consts"
)

// WithConnectorMutations lets a connector token that carries the scope run the
// named mutations of this service. The token stays read-only for everything
// else, and a service that does not use this option accepts no mutation from it.
//
// The option opens the door only: permissions, limits and what each mutation
// may do for a connector caller are checked by the service.
func WithConnectorMutations(scope string, mutations ...string) Option {
	return func(o *handlerOptions) {
		if o.connectorMutations == nil {
			o.connectorMutations = map[string]map[string]bool{}
		}
		if o.connectorMutations[scope] == nil {
			o.connectorMutations[scope] = map[string]bool{}
		}
		for _, m := range mutations {
			o.connectorMutations[scope][m] = true
		}
	}
}

// connectorMutationsAllow reports whether the operation is a mutation whose
// every root field is open to this connector token. One field that is not open
// refuses the whole operation, so nothing in it runs.
func (o handlerOptions) connectorMutationsAllow(actor *consts.Actor, op *ast.OperationDefinition) bool {
	if op.Operation != ast.Mutation || !actor.IsConnector() || !actor.IsReadOnly() {
		return false
	}
	fields, ok := rootFieldNames(op.SelectionSet)
	if !ok || len(fields) == 0 {
		return false
	}
	for _, field := range fields {
		if !o.connectorMayRun(actor, field) {
			return false
		}
	}
	return true
}

func (o handlerOptions) connectorMayRun(actor *consts.Actor, mutation string) bool {
	for scope, mutations := range o.connectorMutations {
		if mutations[mutation] && actor.HasScope(scope) {
			return true
		}
	}
	return false
}

// rootFieldNames lists the schema names (never the aliases) of the selected
// root fields, inside fragments too. ok is false when a fragment is not
// resolved or a selection is of an unknown kind.
func rootFieldNames(set ast.SelectionSet) (names []string, ok bool) {
	for _, selection := range set {
		var nested ast.SelectionSet
		switch sel := selection.(type) {
		case *ast.Field:
			names = append(names, sel.Name)
			continue
		case *ast.InlineFragment:
			nested = sel.SelectionSet
		case *ast.FragmentSpread:
			if sel.Definition == nil {
				return nil, false
			}
			nested = sel.Definition.SelectionSet
		default:
			return nil, false
		}
		inner, ok := rootFieldNames(nested)
		if !ok {
			return nil, false
		}
		names = append(names, inner...)
	}
	return names, true
}
