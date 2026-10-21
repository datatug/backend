package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"reflect"
	"testing"
	"time"
)

func TestEnvironmentHostedCreateOrderReplayAndScope(t *testing.T) {
	ctx := context.Background()
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	scope := dto.EnvironmentScope{StoreID: models4datatug.FirestoreStoreID, ProjectID: created.ProjectID, SpaceID: &created.SpaceID}
	state, err := service.ReadEnvironmentState(ctx, "actor", scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Environments) != 0 || !state.Capabilities.CanCreateEnvironment {
		t.Fatalf("empty state %+v", state)
	}
	firstRequest := dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111"}, Name: "PROD"}
	first, err := service.CreateEnvironment(ctx, "actor", firstRequest)
	if err != nil {
		t.Fatal(err)
	}

	assertMetadata := func(generation int64, count int) {
		t.Helper()
		err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			r, m := models4datatug.NewSharedEnvironmentMetadataRecord(created.SpaceID, created.ProjectID)
			if err := tx.Get(ctx, r); err != nil {
				return err
			}
			if m.EnvironmentGeneration != generation || len(m.EnvironmentIndex) != count {
				t.Fatalf("root metadata generation=%d index=%+v", m.EnvironmentGeneration, m.EnvironmentIndex)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	assertMetadata(1, 1)
	if first.EnvironmentID != "prod" || first.Status != "committed" {
		t.Fatalf("create %+v", first)
	}
	replay, err := service.CreateEnvironment(ctx, "actor", firstRequest)
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatalf("replay %+v %v", replay, err)
	}
	assertMetadata(1, 1) // Replay must not create another watch event.
	stale := firstRequest
	stale.OperationID = state.ScopeBinding + ".22222222-2222-4222-8222-222222222222"
	stale.Name = "DEV"
	if _, err = service.CreateEnvironment(ctx, "actor", stale); !errors.Is(err, ErrEnvironmentConflict) {
		t.Fatalf("stale %v", err)
	}
	state, err = service.ReadEnvironmentState(ctx, "actor", scope)
	if err != nil {
		t.Fatal(err)
	}
	stale.IfRevision = state.Revision
	second, err := service.CreateEnvironment(ctx, "actor", stale)
	if err != nil {
		t.Fatal(err)
	}
	state, err = service.ReadEnvironmentState(ctx, "actor", scope)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(state.Order, []string{second.EnvironmentID, first.EnvironmentID}) {
		t.Fatalf("default order %v", state.Order)
	}
	save := dto.SaveEnvironmentOrderRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".33333333-3333-4333-8333-333333333333"}, EnvironmentOrder: []string{"prod", "dev"}}
	result, err := service.SaveEnvironmentOrder(ctx, "actor", save)
	if err != nil {
		t.Fatal(err)
	}
	state, err = service.ReadEnvironmentState(ctx, "actor", scope)
	if err != nil || !reflect.DeepEqual(state.Order, save.EnvironmentOrder) {
		t.Fatalf("saved %+v %v", state, err)
	}
	assertMetadata(3, 2) // Two membership commits and one order commit.
	changed := save
	changed.EnvironmentOrder = []string{"dev", "prod"}
	if _, err = service.SaveEnvironmentOrder(ctx, "actor", changed); !errors.Is(err, ErrEnvironmentOperationConflict) {
		t.Fatalf("payload reuse %v", err)
	}
	status, err := service.EnvironmentOperationStatus(ctx, "actor", dto.EnvironmentOperationStatusRequest{Scope: state.Scope, OperationID: result.OperationID})
	if err != nil || !reflect.DeepEqual(result, status) {
		t.Fatalf("status %+v %v", status, err)
	}
	if _, err = service.EnvironmentOperationStatus(ctx, "other", dto.EnvironmentOperationStatusRequest{Scope: state.Scope, OperationID: result.OperationID}); !errors.Is(err, ErrEnvironmentOperationConflict) {
		t.Fatalf("other actor receipt %v", err)
	}
	receiptKey, _ := models4datatug.NewEnvironmentOperationRecord("actor", firstRequest.OperationID)
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, receiptKey.Key(), []update.Update{update.ByFieldPath([]string{"result", "replayUntil"}, sharedTestTime.Add(-time.Hour).Format(time.RFC3339Nano))})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = service.CreateEnvironment(ctx, "actor", firstRequest); !errors.Is(err, ErrEnvironmentExpired) {
		t.Fatalf("expired %v", err)
	}
}
func TestEnvironmentScopeBindingRetainsQualifiers(t *testing.T) {
	api := "https://example.test"
	empty := ""
	a := dto.EnvironmentScope{StoreID: "firestore", ProjectID: "project", AuthorityID: "cloud"}
	b := a
	b.ProjectAPI = &api
	if EnvironmentScopeBinding("a", a) == EnvironmentScopeBinding("a", b) || EnvironmentScopeBinding("a", a) == EnvironmentScopeBinding("b", a) {
		t.Fatal("scope or actor collision")
	}
	b = a
	b.Branch = &empty
	if EnvironmentScopeBinding("a", a) == EnvironmentScopeBinding("a", b) {
		t.Fatal("absent and empty collapsed")
	}
}
func TestEnvironmentHostedViewerAndCanonicalMembershipFence(t *testing.T) {
	ctx := context.Background()
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	scope := dto.EnvironmentScope{StoreID: "firestore", ProjectID: created.ProjectID, SpaceID: &created.SpaceID}
	viewer := contactFixtureRef(created.SpaceID, "environment-viewer")
	seedProjectContact(t, db, viewer, "viewer", true)
	linkActivityContact(t, db, projectFixtureRef(created.SpaceID, created.ProjectID), viewer, string(models4datatug.ProjectRoleViewer))
	state, err := service.ReadEnvironmentState(ctx, "viewer", scope)
	if err != nil || !state.Capabilities.CanReadOrder || state.Capabilities.CanWriteOrder || state.Capabilities.CanCreateEnvironment {
		t.Fatalf("viewer state %+v %v", state, err)
	}
	denied := dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111"}, Name: "QA"}
	if _, err = service.CreateEnvironment(ctx, "viewer", denied); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("viewer mutation %v", err)
	}
	state, err = service.ReadEnvironmentState(ctx, "actor", scope)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		root, _ := models4datatug.NewSharedProjectRecord(created.SpaceID, created.ProjectID)
		store, err := dalgostore.NewProjectItemsStore(tx, created.ProjectID, root.Key())
		if err != nil {
			return err
		}
		env := new(datatug.Environment)
		env.ID = "external"
		env.Title = "External"
		return store.SaveEnvironment(ctx, env)
	}); err != nil {
		t.Fatal(err)
	}
	old := dto.SaveEnvironmentOrderRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".22222222-2222-4222-8222-222222222222"}, EnvironmentOrder: []string{}}
	if _, err = service.SaveEnvironmentOrder(ctx, "actor", old); !errors.Is(err, ErrEnvironmentConflict) {
		t.Fatalf("stale index hid canonical child %v", err)
	}
	latest, err := service.ReadEnvironmentState(ctx, "actor", scope)
	if err != nil || !reflect.DeepEqual(latest.Order, []string{"external"}) {
		t.Fatalf("canonical %+v %v", latest, err)
	}
}

type environmentLostResponseDB struct {
	dal.DB
	lose bool
}

func (db *environmentLostResponseDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, options ...dal.TransactionOption) error {
	err := db.DB.RunReadwriteTransaction(ctx, fn, options...)
	if err == nil && db.lose {
		db.lose = false
		return errors.New("lost response after durable commit")
	}
	return err
}
func TestEnvironmentHostedLostResponseReconcilesOriginalID(t *testing.T) {
	ctx := context.Background()
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	state, err := service.ReadEnvironmentState(ctx, "actor", dto.EnvironmentScope{StoreID: "firestore", ProjectID: created.ProjectID, SpaceID: &created.SpaceID})
	if err != nil {
		t.Fatal(err)
	}
	request := dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111"}, Name: "QA"}
	service.db = &environmentLostResponseDB{DB: db, lose: true}
	if result, err := service.CreateEnvironment(ctx, "actor", request); err == nil || result != nil {
		t.Fatal("response loss was not injected")
	}
	status, err := service.EnvironmentOperationStatus(ctx, "actor", dto.EnvironmentOperationStatusRequest{Scope: state.Scope, OperationID: request.OperationID})
	if err != nil || status.Status != "committed" || status.EnvironmentID != "qa" {
		t.Fatalf("status %+v %v", status, err)
	}
	replayed, err := service.CreateEnvironment(ctx, "actor", request)
	if err != nil || !reflect.DeepEqual(status, replayed) {
		t.Fatalf("replay %+v %v", replayed, err)
	}
	after, err := service.ReadEnvironmentState(ctx, "actor", state.Scope)
	if err != nil || len(after.Environments) != 1 || after.Environments[0].ID != "qa" {
		t.Fatalf("duplicate create %+v %v", after, err)
	}
}
