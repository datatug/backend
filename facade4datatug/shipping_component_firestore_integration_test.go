//go:build integration

package facade4datatug

import (
	"cloud.google.com/go/firestore"
	"errors"
	"github.com/dal-go/dalgo2firestore"
	"github.com/datatug/backend/models4datatug"
	"google.golang.org/api/option"
	"sync"
	"testing"
)

// Existing externally owned harness only. No test starts a listener or emulator.
func TestShippingComponentFirestoreAtomicInstallAndCurrentAdmission(t *testing.T) {
	_, _, projectID, ctx, s, ref := detectiveAIFirestoreFixture(t)
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	action := models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "component-sdk-initialize", Action: "initialize"}
	_, err := s.ShippingAction(ctx, "actor", action)
	assetAssert.NoError(t, err)
	_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: action.SourceID, Environment: "demo", OperationID: "component-sdk-publish", Enabled: true})
	assetAssert.NoError(t, err)
	request := componentRequest(action)
	base := s.project.db
	// Final receipt failure after all12 definitions and metadata were staged:
	// actual Firestore must roll the entire transaction back.
	s.project.db = componentFaultDB{DB: base, failWrite: 14}
	out, err := s.InstallShippingComponent(ctx, "actor", request)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
	s.project.db = base
	assertComponentNotInstalled(t, s, request)
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, op := range []string{"component-sdk-one", "component-sdk-two"} {
		wg.Add(1)
		go func(op string) {
			defer wg.Done()
			r := request
			r.OperationID = op
			<-start
			_, e := s.InstallShippingComponent(ctx, "actor", r)
			results <- e
		}(op)
	}
	close(start)
	wg.Wait()
	close(results)
	wins, conflicts := 0, 0
	for e := range results {
		if e == nil {
			wins++
		} else if errors.Is(e, ErrDetectiveConflict) {
			conflicts++
		} else {
			t.Fatal(e)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("wins=%d conflicts=%d", wins, conflicts)
	}
	client, err := firestore.NewClient(ctx, projectID, option.WithoutAuthentication())
	assetAssert.NoError(t, err)
	defer func() { _ = client.Close() }()
	project := *s.project
	project.db = dalgo2firestore.NewDatabase("(default)", client)
	reopened, err := NewDetectiveService(&project, nil)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, reopened.ConfigureShippingSQL())
	reopened.now = s.now
	state, err := reopened.ReadShippingComponent(ctx, "actor", ref.SpaceID, ref.ProjectID, action.SourceID, "demo")
	assetAssert.NoError(t, err)
	if !state.Exists || state.Installation == nil {
		t.Fatal("fresh client lost install")
	}
	request.OperationID = state.Installation.OperationID
	replay, err := reopened.InstallShippingComponent(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, *state.Installation, replay)
	_, err = reopened.ReadProjectBoard(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", "shipping")
	assetAssert.NoError(t, err)
	for _, id := range replay.EntityIDs {
		_, err = reopened.ReadProjectEntity(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", id)
		assetAssert.NoError(t, err)
	}
	for _, id := range replay.QueryIDs {
		folder, leaf, err := splitDetectiveQueryID(id)
		assetAssert.NoError(t, err)
		_, err = project.ReadSharedProjectQuery(ctx, "actor", ref.SpaceID, ref.ProjectID, folder, leaf)
		assetAssert.NoError(t, err)
	}
	detectiveState, err := reopened.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	assetAssert.NoError(t, err)
	found := false
	for _, check := range detectiveState.Checks {
		if check.ID == "shipping-request-received" {
			found = true
		}
		if check.ID == "shipping-carrier-assignment" {
			t.Fatal("later authored Check was installed")
		}
	}
	if !found || len(detectiveState.Cases) != 0 {
		t.Fatal("initial seed or Incident-before-Case boundary changed")
	}
	_, err = reopened.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: action.SourceID, Environment: "demo", OperationID: "component-sdk-disable", ExpectedRevision: 1, Enabled: false})
	assetAssert.NoError(t, err)
	denied, err := reopened.InstallShippingComponent(ctx, "actor", request)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, denied)
	deniedState, err := reopened.ReadShippingComponent(ctx, "actor", ref.SpaceID, ref.ProjectID, action.SourceID, "demo")
	assetAssert.Error(t, err)
	assetAssert.Equal(t, models4datatug.ShippingComponentState{}, deniedState)
}
