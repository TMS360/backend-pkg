package savedfilter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/enums"
	"github.com/TMS360/backend-pkg/response"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type fakeTM struct {
	txCalls int
}

func (f *fakeTM) WithTransaction(ctx context.Context, fn func(ctx context.Context) error) error {
	f.txCalls++
	return fn(ctx)
}

func (f *fakeTM) GetDB(context.Context) *gorm.DB { return nil }
func (f *fakeTM) Publish(context.Context, string, string, uuid.UUID, interface{}, ...interface{}) error {
	return nil
}
func (f *fakeTM) Event(string, string, uuid.UUID) *tmsdb.EventBuilder { return nil }
func (f *fakeTM) Filter(context.Context, interface{}) *tmsdb.FilterBuilder {
	return nil
}

type fakeRepo struct {
	tmsdb.BaseRepository[SavedFilter]
	tm         *fakeTM
	rows       map[uuid.UUID]*SavedFilter
	clearCalls int
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		tm:   &fakeTM{},
		rows: make(map[uuid.UUID]*SavedFilter),
	}
}

func (r *fakeRepo) TM() tmsdb.TransactionManager { return r.tm }

func (r *fakeRepo) Create(ctx context.Context, f *SavedFilter) error {
	if f.ID == uuid.Nil {
		f.ID = uuid.New()
	}
	cp := *f
	r.rows[cp.ID] = &cp
	return nil
}

func (r *fakeRepo) Update(ctx context.Context, f *SavedFilter) error {
	if _, ok := r.rows[f.ID]; !ok {
		return tmsdb.ErrNotFound
	}
	cp := *f
	r.rows[cp.ID] = &cp
	return nil
}

func (r *fakeRepo) Delete(ctx context.Context, id uuid.UUID) error {
	if _, ok := r.rows[id]; !ok {
		return tmsdb.ErrNotFound
	}
	delete(r.rows, id)
	return nil
}

func (r *fakeRepo) GetByID(ctx context.Context, id uuid.UUID) (*SavedFilter, error) {
	actor, _ := ctx.Value(consts.ActorCtx).(*consts.Actor)
	f, ok := r.rows[id]
	if !ok {
		return nil, tmsdb.ErrNotFound
	}
	// Simulate TenantScopePlugin isolation.
	if actor != nil && !actor.IsSuperAdmin() && actor.GetCompanyID() != nil && f.CompanyID != *actor.GetCompanyID() {
		return nil, tmsdb.ErrNotFound
	}
	cp := *f
	return &cp, nil
}

func (r *fakeRepo) ListByUserAndEntity(ctx context.Context, userID uuid.UUID, entityType string) ([]*SavedFilter, error) {
	actor, _ := ctx.Value(consts.ActorCtx).(*consts.Actor)
	var out []*SavedFilter
	for _, f := range r.rows {
		if actor != nil && !actor.IsSuperAdmin() && actor.GetCompanyID() != nil && f.CompanyID != *actor.GetCompanyID() {
			continue
		}
		if f.Entity != entityType {
			continue
		}
		if f.UserID == userID || f.IsCompanyDefault {
			cp := *f
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (r *fakeRepo) CountByUserAndEntity(ctx context.Context, userID uuid.UUID, entityType string) (int64, error) {
	var n int64
	for _, f := range r.rows {
		if f.UserID == userID && f.Entity == entityType && !f.IsCompanyDefault {
			n++
		}
	}
	return n, nil
}

func (r *fakeRepo) ClearCompanyDefault(ctx context.Context, entityType string) error {
	r.clearCalls++
	actor, _ := ctx.Value(consts.ActorCtx).(*consts.Actor)
	var toDelete []uuid.UUID
	for id, f := range r.rows {
		if actor != nil && actor.GetCompanyID() != nil && f.CompanyID != *actor.GetCompanyID() {
			continue
		}
		if f.Entity != entityType || !f.IsCompanyDefault {
			continue
		}
		if r.hasPersonalWithSameName(f) {
			toDelete = append(toDelete, id)
			continue
		}
		f.IsCompanyDefault = false
	}
	for _, id := range toDelete {
		delete(r.rows, id)
	}
	return nil
}

func (r *fakeRepo) hasPersonalWithSameName(target *SavedFilter) bool {
	for _, other := range r.rows {
		if other.ID == target.ID || other.IsCompanyDefault {
			continue
		}
		if other.UserID == target.UserID &&
			other.CompanyID == target.CompanyID &&
			other.Entity == target.Entity &&
			other.Name == target.Name {
			return true
		}
	}
	return false
}

func actorCtx(userID, companyID uuid.UUID, role enums.UserRoleEnum) context.Context {
	cid := companyID
	actor := &consts.Actor{
		ID: userID,
		Claims: &consts.UserClaims{
			UserID:    userID,
			CompanyID: &cid,
			Roles:     []string{role.String()},
		},
	}
	return context.WithValue(context.Background(), consts.ActorCtx, actor)
}

func boolPtr(v bool) *bool { return &v }
func strPtr(v string) *string {
	return &v
}

func assertForbidden(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var coded response.CodedError
	require.True(t, errors.As(err, &coded), "expected response.CodedError, got %T: %v", err, err)
	assert.Equal(t, http.StatusForbidden, coded.ErrorStatus())
	assert.Equal(t, response.CodeForbidden, coded.ErrorCodeString())
}

// AC 1: Admin creates company default; every user in company sees it with isCompanyDefault=true.
func TestCompanyDefault_CreateAndReadByDispatcher(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo)

	companyA := uuid.New()
	adminID := uuid.New()
	dispatcherID := uuid.New()

	adminCtx := actorCtx(adminID, companyA, enums.UserRoleAdmin)
	dispCtx := actorCtx(dispatcherID, companyA, enums.UserRoleDispatcher)

	created, err := svc.Create(adminCtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Company Default",
		Filter:           json.RawMessage(`{"status":"ACTIVE"}`),
		View:             json.RawMessage(`{"columns":["id"]}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)
	assert.True(t, created.IsCompanyDefault)
	assert.Equal(t, companyA, created.CompanyID)
	assert.Equal(t, 1, repo.tm.txCalls)
	assert.Equal(t, 1, repo.clearCalls)

	// Dispatcher sees the company default in List and GetByID.
	list, err := svc.List(dispCtx, "planning_board")
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, created.ID, list[0].ID)
	assert.True(t, list[0].IsCompanyDefault)

	got, err := svc.GetByID(dispCtx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, created.ID, got.ID)
	assert.True(t, got.IsCompanyDefault)
}

// AC 2: Setting a second company default atomically clears the previous default.
func TestCompanyDefault_SecondDefaultClearsFirst(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo)

	companyA := uuid.New()
	adminCtx := actorCtx(uuid.New(), companyA, enums.UserRoleAdmin)

	first, err := svc.Create(adminCtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Default 1",
		Filter:           json.RawMessage(`{}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)

	second, err := svc.Create(adminCtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Default 2",
		Filter:           json.RawMessage(`{}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)

	assert.False(t, repo.rows[first.ID].IsCompanyDefault, "previous default must be cleared")
	assert.True(t, repo.rows[second.ID].IsCompanyDefault, "new default must be active")
	assert.Equal(t, 2, repo.tm.txCalls)
}

// AC 2 (Update path): Promoting an existing personal filter to company default clears prior default in a tx.
func TestCompanyDefault_UpdatePromotesAndClearsPrevious(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo)

	companyA := uuid.New()
	adminCtx := actorCtx(uuid.New(), companyA, enums.UserRoleAdmin)

	first, err := svc.Create(adminCtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Default 1",
		Filter:           json.RawMessage(`{}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)

	personal, err := svc.Create(adminCtx, CreateInput{
		Entity: "planning_board",
		Name:   "My View",
		Filter: json.RawMessage(`{}`),
		View:   json.RawMessage(`{}`),
	})
	require.NoError(t, err)
	assert.False(t, personal.IsCompanyDefault)

	updated, err := svc.Update(adminCtx, personal.ID, UpdateInput{
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)
	assert.True(t, updated.IsCompanyDefault)
	assert.False(t, repo.rows[first.ID].IsCompanyDefault)
	assert.Equal(t, 2, repo.tm.txCalls)
}

// AC 3: Non-admin cannot create, update, pin, or delete a company default; own personal views still work.
func TestCompanyDefault_NonAdminRejected(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo)

	companyA := uuid.New()
	adminCtx := actorCtx(uuid.New(), companyA, enums.UserRoleAdmin)
	dispCtx := actorCtx(uuid.New(), companyA, enums.UserRoleDispatcher)

	// Non-admin create with isCompanyDefault=true -> forbidden.
	_, err := svc.Create(dispCtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Illegal Default",
		Filter:           json.RawMessage(`{}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	assertForbidden(t, err)

	// Admin creates company default.
	def, err := svc.Create(adminCtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Official Default",
		Filter:           json.RawMessage(`{}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)

	// Non-admin update / pin / delete on company default -> forbidden.
	_, err = svc.Update(dispCtx, def.ID, UpdateInput{Name: strPtr("Hacked")})
	assertForbidden(t, err)

	_, err = svc.SetPinned(dispCtx, def.ID, false)
	assertForbidden(t, err)

	err = svc.Delete(dispCtx, def.ID)
	assertForbidden(t, err)

	// Non-admin creates own personal view (isCompanyDefault omitted) -> succeeds, false.
	own, err := svc.Create(dispCtx, CreateInput{
		Entity: "planning_board",
		Name:   "My Personal View",
		Filter: json.RawMessage(`{}`),
		View:   json.RawMessage(`{}`),
	})
	require.NoError(t, err)
	assert.False(t, own.IsCompanyDefault)

	// Non-admin attempting to promote own personal view to company default -> forbidden.
	_, err = svc.Update(dispCtx, own.ID, UpdateInput{IsCompanyDefault: boolPtr(true)})
	assertForbidden(t, err)

	// Non-admin can still update and delete own personal view.
	updatedOwn, err := svc.Update(dispCtx, own.ID, UpdateInput{Name: strPtr("Renamed")})
	require.NoError(t, err)
	assert.Equal(t, "Renamed", updatedOwn.Name)
	require.NoError(t, svc.Delete(dispCtx, own.ID))
}

// AC 4: Admin (including a different admin in the same company) can delete the company default.
func TestCompanyDefault_AdminDeleteAndList(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo)

	companyA := uuid.New()
	admin1Ctx := actorCtx(uuid.New(), companyA, enums.UserRoleAdmin)
	admin2Ctx := actorCtx(uuid.New(), companyA, enums.UserRoleAdmin)
	dispCtx := actorCtx(uuid.New(), companyA, enums.UserRoleDispatcher)

	def, err := svc.Create(admin1Ctx, CreateInput{
		Entity:           "planning_board",
		Name:             "Default",
		Filter:           json.RawMessage(`{}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)

	own, err := svc.Create(dispCtx, CreateInput{
		Entity: "planning_board",
		Name:   "My View",
		Filter: json.RawMessage(`{}`),
		View:   json.RawMessage(`{}`),
	})
	require.NoError(t, err)

	// Another admin deletes the company default (covers "original admin deactivated" case).
	require.NoError(t, svc.Delete(admin2Ctx, def.ID))

	list, err := svc.List(dispCtx, "planning_board")
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, own.ID, list[0].ID)
	assert.False(t, list[0].IsCompanyDefault)
}

// AC 5 & Edge Case: Cross-company isolation + omitting isCompanyDefault defaults to false.
func TestCompanyDefault_CrossCompanyIsolation(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo)

	companyA := uuid.New()
	companyB := uuid.New()
	adminACtx := actorCtx(uuid.New(), companyA, enums.UserRoleAdmin)
	dispBCtx := actorCtx(uuid.New(), companyB, enums.UserRoleDispatcher)

	defA, err := svc.Create(adminACtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Company A Default",
		Filter:           json.RawMessage(`{}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)

	listB, err := svc.List(dispBCtx, "planning_board")
	require.NoError(t, err)
	assert.Empty(t, listB, "Company B must never see Company A's default")

	_, err = svc.GetByID(dispBCtx, defA.ID)
	require.Error(t, err)
}

// AC 2 Edge Case E2: Admin owns both a personal view and a company default with the
// same name on the same entity; replacing or promoting a new company default deletes
// the colliding prior default rather than failing uq_saved_filter_name_personal.
func TestCompanyDefault_ReplaceWhenSameNamePersonalExists(t *testing.T) {
	repo := newFakeRepo()
	svc := NewService(repo)

	companyA := uuid.New()
	adminID := uuid.New()
	adminCtx := actorCtx(adminID, companyA, enums.UserRoleAdmin)
	dispCtx := actorCtx(uuid.New(), companyA, enums.UserRoleDispatcher)

	personal, err := svc.Create(adminCtx, CreateInput{
		Entity: "planning_board",
		Name:   "Collide",
		Filter: json.RawMessage(`{"v":"personal"}`),
		View:   json.RawMessage(`{}`),
	})
	require.NoError(t, err)

	firstDef, err := svc.Create(adminCtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Collide",
		Filter:           json.RawMessage(`{"v":"default1"}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)

	secondDef, err := svc.Create(adminCtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Collide v2",
		Filter:           json.RawMessage(`{"v":"default2"}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)
	assert.True(t, secondDef.IsCompanyDefault)
	assert.NotContains(t, repo.rows, firstDef.ID, "colliding prior default should be deleted")
	assert.Contains(t, repo.rows, personal.ID, "admin personal view must be preserved")
	assert.False(t, repo.rows[personal.ID].IsCompanyDefault)

	dispList, err := svc.List(dispCtx, "planning_board")
	require.NoError(t, err)
	require.Len(t, dispList, 1)
	assert.Equal(t, secondDef.ID, dispList[0].ID)

	// Same-name promote: create another default with the same name as personal, then promote personal.
	thirdDef, err := svc.Create(adminCtx, CreateInput{
		Entity:           "planning_board",
		Name:             "Collide",
		Filter:           json.RawMessage(`{"v":"default3"}`),
		View:             json.RawMessage(`{}`),
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)
	assert.Contains(t, repo.rows, secondDef.ID, "non-colliding prior default is demoted, not deleted")
	assert.False(t, repo.rows[secondDef.ID].IsCompanyDefault)

	promoted, err := svc.Update(adminCtx, personal.ID, UpdateInput{
		IsCompanyDefault: boolPtr(true),
	})
	require.NoError(t, err)
	assert.True(t, promoted.IsCompanyDefault)
	assert.NotContains(t, repo.rows, thirdDef.ID, "colliding prior default deleted on promote")
}
