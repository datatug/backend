package api4datatug_test

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type sourceOperationAccountDB struct {
	dal.DB
	reads int
}

func (db *sourceOperationAccountDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	db.reads++
	return db.DB.RunReadonlyTransaction(ctx, worker, options...)
}

// Actual project DB has an active native actor; the mounted/checker DB has no
// account. Both memory DBs intentionally report the same ID. Configuration must
// refuse this mismatch, not label project transactions as checker-DB readers.
func TestShippingSourceOperationRejectsForeignMountedAccountDB(t *testing.T) {
	projectDB, ctx, project, service, ref, _ := shippingNativeFixture(t)
	if _, e := service.PublishShippingSource(ctx, projectActorTestID, models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "foreign-account-source", Enabled: true}); e != nil {
		t.Fatal(e)
	}
	foreign := &sourceOperationAccountDB{DB: sneatcoretesting.NewMemoryDB()}
	if foreign.ID() != projectDB.ID() {
		t.Fatal("fixture must exercise equal database IDs")
	}
	checker, err := host4datatug.NewActiveAccountChecker(foreign, func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: projectActorTestID}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	options := api4datatug.NewSessionContextRouteOptions(shippingNativeMount{foreign}, project, api4datatug.GitHubProjectRouteOptions{}, nil)
	_, err = api4datatug.WithHostedShippingSessionContext(options, shippingNativeMount{foreign}, service, checker)
	if err == nil {
		// This is a real owner read, not an assertion about API type names. The old
		// code leaks source operations by reading active projectDB's native account
		// while presenting that reader as belonging to the absent-account DB.
		if _, e := service.ShippingSourceOperations(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo"); e == nil {
			t.Fatal("foreign checker database accepted active project account")
		}
		t.Fatal("foreign mounted native account owner was configured")
	}
	if foreign.reads != 0 {
		t.Fatal("mismatched configuration attempted a foreign/nested account transaction")
	}
}

type mutableSourceOperationMount struct{ db dal.DB }

func (m *mutableSourceOperationMount) DB() dal.DB   { return m.db }
func (*mutableSourceOperationMount) ID() string     { return "shipping-native-context" }
func (*mutableSourceOperationMount) Engine() string { return "firestore" }
func TestShippingSourceOperationSameWrapperAccountReaderAndMountedRebind(t *testing.T) {
	wrapped := &sourceOperationAccountDB{DB: sneatcoretesting.NewMemoryDB()}
	_, ctx, project, service, ref, checker := shippingNativeFixture(t, wrapped)
	if _, e := service.PublishShippingSource(ctx, projectActorTestID, models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "same-wrapper-source", Enabled: true}); e != nil {
		t.Fatal(e)
	}
	mount := &mutableSourceOperationMount{db: wrapped}
	options := api4datatug.NewSessionContextRouteOptions(mount, project, api4datatug.GitHubProjectRouteOptions{}, nil)
	if _, e := api4datatug.WithHostedShippingSessionContext(options, mount, service, checker); e != nil {
		t.Fatal("same actual wrapper was refused", e)
	}
	wrapped.reads = 0
	list, err := service.ShippingSourceOperations(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo")
	if err != nil || len(list.Operations) != 1 {
		t.Fatal("actual wrapped account/source owner", err)
	}
	if wrapped.reads != 2 {
		t.Fatal("account checker started a nested transaction rather than reusing exact owned readers", wrapped.reads)
	}
	wrapped.reads = 0
	opened, err := service.OpenShippingSourceOperation(ctx, projectActorTestID, facade4datatug.ShippingSourceOperationOpenRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Environment: "demo", Reference: list.Operations[0].Reference})
	if err != nil || opened.Reference != list.Operations[0].Reference {
		t.Fatal("actual wrapped receipt open", err)
	}
	if wrapped.reads != 2 {
		t.Fatal("opener account check nested instead of owned reader", wrapped.reads)
	}
	// A mutable host cannot replace its DB after the exact binding and acquire a
	// forged label for the old project transaction. No foreign read is attempted.
	foreign := &sourceOperationAccountDB{DB: sneatcoretesting.NewMemoryDB()}
	mount.db = foreign
	denied, err := service.ShippingSourceOperations(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo")
	if err == nil || denied.Operations != nil {
		t.Fatal("mounted DB replacement released protected metadata")
	}
	if foreign.reads != 0 {
		t.Fatal("replacement attempted a foreign/nested account read")
	}
}

// Models two independently owned clients over one persisted target without
// starting an emulator. Actual Firestore two-client acceptance stays separately
// gated by the existing integration test.
func TestShippingNativeContextCoherentSecondClientComposition(t *testing.T) {
	first := sneatcoretesting.NewMemoryDB()
	second := &sourceOperationAccountDB{DB: first}
	testShippingNativeContextActualHTTPAuthoringAndRestart(t, first, second)
}
