//go:build integration

package facade4datatug

import (
	"sync"
	"testing"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo2firestore"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"google.golang.org/api/option"
)

// The existing owner-controlled emulator harness is required; no listener starts.
func TestShippingSQLFirestorePinnedEvidenceAndConcurrentAttachment(t *testing.T) {
	_, _, projectID, ctx, s, ref := detectiveAIFirestoreFixture(t)
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	a := models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "sql-initialize", Action: "initialize"}
	_, err := s.ShippingAction(ctx, "actor", a)
	assetAssert.NoError(t, err)
	_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "sql-publish", Enabled: true})
	assetAssert.NoError(t, err)
	store, err := NewHostedIncidentStore(s.project, "detective-incidents")
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.ConfigureIncidents(store, "detective-incidents"))
	order := apicontract.NewIntegerValue("11045")
	_, err = s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "sql-incident", Type: "create", Title: "Shipping request", Context: map[string]detective.InputValue{"order_id": {Scalar: &order}}})
	assetAssert.NoError(t, err)
	_, _, request, _, _ := shippingEvidenceContextFor(t, s, a, false)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	second, err := firestore.NewClient(ctx, projectID, option.WithoutAuthentication())
	assetAssert.NoError(t, err)
	defer func() { _ = second.Close() }()
	project := *s.project
	project.db = dalgo2firestore.NewDatabase("(default)", second)
	restarted, err := NewDetectiveService(&project, nil)
	assetAssert.NoError(t, err)
	restarted.now = s.now
	assetAssert.NoError(t, restarted.ConfigureShippingSQL())
	otherStore, err := NewHostedIncidentStore(&project, "detective-incidents")
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, restarted.ConfigureIncidents(otherStore, "detective-incidents"))
	options := s.shippingSessions.options
	options.Detective = restarted
	options.Mounted = hostedSessionTestMount{project.db}
	host, err := NewHostedSessionDetectiveService(options)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, restarted.ConfigureShippingSessionContext(host))
	opened, err := restarted.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first.Result, opened.Result)
	// Concurrent distinct pinned operations fold onto the current Incident stream.
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for index, service := range []*DetectiveService{s, restarted} {
		wg.Add(1)
		go func(index int, service *DetectiveService) {
			defer wg.Done()
			<-start
			next := request
			next.OperationID = []string{"parallel-pinned-a", "parallel-pinned-b"}[index]
			_, err := service.RunSavedQuery(ctx, "actor", next)
			results <- err
		}(index, service)
	}
	close(start)
	wg.Wait()
	close(results)
	for err := range results {
		assetAssert.NoError(t, err)
	}
	history, err := restarted.IncidentEvents(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef, 0, 100)
	assetAssert.NoError(t, err)
	notes := 0
	for _, event := range history.Events {
		if event.Type == "note.added" {
			notes++
		}
	}
	assetAssert.Equal(t, 3, notes)
	retry, err := restarted.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, retry)
	history, err = restarted.IncidentEvents(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef, 0, 100)
	assetAssert.NoError(t, err)
	notes = 0
	for _, event := range history.Events {
		if event.Type == "note.added" {
			notes++
		}
	}
	assetAssert.Equal(t, 3, notes)
	// A reset changes the current generation without erasing admitted evidence.
	current, _, err := restarted.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	reset := a
	reset.Action = "reset"
	reset.OperationID = "reset-after-pinned"
	reset.Expected = &current.ShippingPointer
	changed, err := restarted.ShippingAction(ctx, "actor", reset)
	assetAssert.NoError(t, err)
	assetAssert.NotEqual(t, current.Generation, changed.Current.Generation)
	assetAssert.NoError(t, restarted.AuthorizeShippingSessionScope(ctx, "actor", a.SpaceID, a.ProjectID, opened.Manifest.Scope))
	old, err := restarted.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, opened, old)

}
