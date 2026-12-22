package tests

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/TMS360/backend-pkg/testutil/auditcheck"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeServiceFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	return root
}

func TestAuditCheck_DirectAndMultiHopAuditedMutationsPass(t *testing.T) {
	root := writeServiceFixture(t, map[string]string{
		"go.mod": "module example.com/svc\n\ngo 1.25\n",
		"internal/audit/audit.go": `package audit

import "context"

type orderAudit struct{}

var Order = orderAudit{}

func (orderAudit) Updated(ctx context.Context, tm TransactionManager) error {
	return tm.Event("orders", "updated", "1").Publish(ctx)
}

type TransactionManager interface {
	Event(agg, evt, id string) EventBuilder
	Publish(ctx context.Context, agg, evt, id string, data any) error
}

type EventBuilder interface {
	Publish(ctx context.Context) error
}
`,
		"internal/service/order/service.go": `package order

import (
	"context"
	"example.com/svc/internal/audit"
)

type Service interface {
	Create(ctx context.Context) error
	Update(ctx context.Context) error
	Archive(ctx context.Context) error
}

type service struct {
	tm audit.TransactionManager
}

func (s *service) Create(ctx context.Context) error {
	return s.tm.Publish(ctx, "orders", "created", "1", nil)
}

func (s *service) Update(ctx context.Context) error {
	return s.updateStep1(ctx)
}

func (s *service) updateStep1(ctx context.Context) error {
	return updateStep2(ctx, s.tm)
}

func updateStep2(ctx context.Context, tm audit.TransactionManager) error {
	return audit.Order.Updated(ctx, tm)
}

func (s *service) Archive(ctx context.Context) error {
	return runTx(ctx, func() error {
		return s.archiveInner(ctx)
	})
}

func (s *service) archiveInner(ctx context.Context) error {
	return s.tm.Event("orders", "archived", "1").Publish(ctx)
}

func runTx(ctx context.Context, fn func() error) error { return fn() }
`,
		"internal/transport/graph/resolver.go": `package graph

import "example.com/svc/internal/service/order"

type Resolver struct {
	orderService order.Service
}

type mutationResolver struct{ *Resolver }

func (r *Resolver) getOrderService() (order.Service, error) {
	return r.orderService, nil
}
`,
		"internal/transport/graph/order.resolvers.go": `package graph

import "context"

func (r *mutationResolver) CreateOrder(ctx context.Context) error {
	return r.orderService.Create(ctx)
}

func (r *mutationResolver) UpdateOrder(ctx context.Context) error {
	return r.orderService.Update(ctx)
}

func (r *mutationResolver) ArchiveOrder(ctx context.Context) error {
	return r.archiveHelper(ctx)
}

func (r *mutationResolver) ReopenOrder(ctx context.Context) error {
	svc, err := r.getOrderService()
	if err != nil {
		return err
	}
	return svc.Create(ctx)
}

// Unexported helper on mutationResolver is not itself a GraphQL mutation,
// but calls through it must still be traced.
func (r *mutationResolver) archiveHelper(ctx context.Context) error {
	return r.orderService.Archive(ctx)
}
`,
		".wt/old-branch/internal/transport/graph/stale.resolvers.go": `package graph

import "context"

func (r *mutationResolver) GhostFromWorktree(ctx context.Context) error {
	return nil
}
`,
	})

	findings, err := auditcheck.Check(root, nil)
	require.NoError(t, err)
	assert.Empty(t, findings)
}

func TestAuditCheck_UnauditedMutationFails(t *testing.T) {
	root := writeServiceFixture(t, map[string]string{
		"go.mod": "module example.com/svc\n\ngo 1.25\n",
		"internal/audit/audit.go": `package audit

import "context"

func CompanyID(ctx context.Context) string { return "c1" }
`,
		"internal/geoobs/geoobs.go": `package geoobs

import "context"

func Emit(ctx context.Context, rec any) {}
`,
		"internal/transport/graph/resolver.go": `package graph

type Resolver struct{}
type mutationResolver struct{ *Resolver }
`,
		"internal/transport/graph/thing.resolvers.go": `package graph

import (
	"context"
	"example.com/svc/internal/audit"
	"example.com/svc/internal/geoobs"
)

func (r *mutationResolver) SaveThing(ctx context.Context) error {
	// Reading audit.CompanyID and calling unrelated geoobs.Emit must NOT count as audit.
	_ = audit.CompanyID(ctx)
	geoobs.Emit(ctx, "ok")
	return r.cycleA(ctx)
}

func (r *mutationResolver) cycleA(ctx context.Context) error { return r.cycleB(ctx) }
func (r *mutationResolver) cycleB(ctx context.Context) error { return r.cycleA(ctx) }
`,
	})

	findings, err := auditcheck.Check(root, nil)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	assert.Equal(t, auditcheck.KindUnaudited, findings[0].Kind)
	assert.Equal(t, "SaveThing", findings[0].Mutation)
	assert.Equal(t, "internal/transport/graph/thing.resolvers.go", findings[0].File)
	assert.Greater(t, findings[0].Line, 0)
}

func TestAuditCheck_ExemptionValidBlankAndStale(t *testing.T) {
	root := writeServiceFixture(t, map[string]string{
		"go.mod": "module example.com/svc\n\ngo 1.25\n",
		"internal/transport/graph/resolver.go": `package graph

type Resolver struct{}
type mutationResolver struct{ *Resolver }
`,
		"internal/transport/graph/ui.resolvers.go": `package graph

import "context"

func (r *mutationResolver) PinSidebarItem(ctx context.Context) error {
	return nil
}

func (r *mutationResolver) RefreshCache(ctx context.Context) error {
	return nil
}
`,
	})

	t.Run("valid exemptions pass", func(t *testing.T) {
		findings, err := auditcheck.Check(root, map[string]string{
			"PinSidebarItem": "personal UI preference, no business state change",
			"RefreshCache":   "read-only cache refresh trigger",
		})
		require.NoError(t, err)
		assert.Empty(t, findings)
	})

	t.Run("blank reason fails", func(t *testing.T) {
		findings, err := auditcheck.Check(root, map[string]string{
			"PinSidebarItem": "   ",
			"RefreshCache":   "read-only cache refresh trigger",
		})
		require.NoError(t, err)
		require.Len(t, findings, 1)
		assert.Equal(t, auditcheck.KindBlankReason, findings[0].Kind)
		assert.Equal(t, "PinSidebarItem", findings[0].Mutation)
	})

	t.Run("stale exemption for deleted mutation fails", func(t *testing.T) {
		findings, err := auditcheck.Check(root, map[string]string{
			"PinSidebarItem": "personal UI preference",
			"RefreshCache":   "read-only cache refresh trigger",
			"DeletedAction":  "old mutation that was removed",
		})
		require.NoError(t, err)
		require.Len(t, findings, 1)
		assert.Equal(t, auditcheck.KindStaleExemption, findings[0].Kind)
		assert.Equal(t, "DeletedAction", findings[0].Mutation)
	})
}
