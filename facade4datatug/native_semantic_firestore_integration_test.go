//go:build integration

package facade4datatug

import (
	"context"
	"errors"
	"sync"
	"testing"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo2firestore"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"google.golang.org/api/option"
)

// Uses only the externally owned existing harness; starts no listener.
func TestNativeSemanticFirestoreMappingAtomicReloadAndFreshOrder(t *testing.T) {
	_, _, projectID, ctx, s, ref := detectiveAIFirestoreFixture(t)
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	a := models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "semantic-sdk-init", Action: "initialize"}
	_, err := s.ShippingAction(ctx, "actor", a)
	assetAssert.NoError(t, err)
	_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "semantic-sdk-publish", Enabled: true})
	assetAssert.NoError(t, err)
	store, err := NewHostedIncidentStore(s.project, "detective-incidents")
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.ConfigureIncidents(store, "detective-incidents"))
	order := apicontract.NewIntegerValue("11045")
	_, err = s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "semantic-sdk-incident", Type: "create", Title: "Shipping request", Context: map[string]detective.InputValue{"order_id": {Scalar: &order}}})
	assetAssert.NoError(t, err)
	_, _, run, _, _ := shippingEvidenceContextFor(t, s, a, false)
	_, err = s.InstallShippingComponent(ctx, "actor", componentRequest(a))
	assetAssert.NoError(t, err)
	schema, err := s.ReadNativeSemanticSchema(ctx, "actor", a.SpaceID, a.ProjectID, "demo", a.SourceID)
	assetAssert.NoError(t, err)
	scope := models4datatug.NativeSemanticScope{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", SourceID: a.SourceID, Evidence: *run.Evidence}
	rows, err := s.BrowseNativeSemantic(ctx, "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: scope, SchemaToken: schema.SchemaToken, Collection: "current_routes"})
	assetAssert.NoError(t, err)
	if len(rows.Rows) != 1 {
		t.Fatal("missing broken view row")
	}
	entity, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "ShippingRequest")
	assetAssert.NoError(t, err)
	request := models4datatug.NativeSemanticMappingRequest{NativeSemanticSelectionRequest: models4datatug.NativeSemanticSelectionRequest{NativeSemanticScope: scope, Selection: models4datatug.NativeSemanticSelection{SchemaToken: schema.SchemaToken, Collection: "current_routes", RowToken: rows.Rows[0].RowToken, Column: "request_id"}}, OperationID: "semantic-sdk-fault", EntityID: "ShippingRequest", FieldID: "id", IfMatch: entity.Revision}
	base := s.project.db
	s.project.db = componentFaultDB{DB: base, failWrite: 1}
	_, err = s.AddNativeSemanticMapping(ctx, "actor", request)
	assetAssert.Error(t, err)
	s.project.db = base
	unchanged, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "ShippingRequest")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, entity.Entity, unchanged.Entity)
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"semantic-sdk-one", "semantic-sdk-two"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			r := request
			r.OperationID = id
			<-start
			_, e := s.AddNativeSemanticMapping(ctx, "actor", r)
			results <- e
		}(id)
	}
	close(start)
	wg.Wait()
	close(results)
	wins, conflicts := 0, 0
	for e := range results {
		if e == nil {
			wins++
		} else if errors.Is(e, ErrDetectiveConflict) || errors.Is(e, dto.ErrAssetRevisionConflict) {
			conflicts++
		} else {
			t.Fatal(e)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("wins%d conflicts%d", wins, conflicts)
	}
	client, err := firestore.NewClient(ctx, projectID, option.WithoutAuthentication())
	assetAssert.NoError(t, err)
	defer func() { _ = client.Close() }()
	project := *s.project
	project.db = dalgo2firestore.NewDatabase("(default)", client)
	reopened, err := NewDetectiveService(&project, nil)
	assetAssert.NoError(t, err)
	reopened.now = s.now
	assetAssert.NoError(t, reopened.ConfigureShippingSQL())
	coldIncidentStore, err := NewHostedIncidentStore(&project, "detective-incidents")
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, reopened.ConfigureIncidents(coldIncidentStore, "detective-incidents"))
	mount := hostedSessionTestMount{project.db}
	sessionScope, err := SessionOperationScopeFor(mount, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, err)
	options := s.shippingSessions.options
	options.Mounted = mount
	options.Detective = reopened
	// Rebuild authorization against the fresh SDK service, not a closure over s.
	options.AuthorizeContent = func(ctx context.Context, actor string, selected SessionOperationScope, scope *sessioncontext.Scope) error {
		if selected != sessionScope {
			return sessioncontext.ErrForbidden
		}
		if err := reopened.project.AuthorizeSessionContextProject(ctx, actor, selected.SpaceID, selected.ProjectID); err != nil {
			return err
		}
		if scope != nil {
			return reopened.AuthorizeShippingSessionScope(ctx, actor, selected.SpaceID, selected.ProjectID, *scope)
		}
		return nil
	}
	coldHost, err := NewHostedSessionDetectiveService(options)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, reopened.ConfigureShippingSessionContext(coldHost))
	_, coldCore, _, coldPrincipal, err := coldHost.owner(ctx, "actor", sessionScope)
	assetAssert.NoError(t, err)

	cold, err := reopened.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "ShippingRequest")
	assetAssert.NoError(t, err)
	if cold.Revision == entity.Revision {
		t.Fatal("second SDK client lost mapping")
	}
	originalRead, err := reopened.prepareNativeSemantic(ctx, "actor", scope, schema.SchemaToken)
	assetAssert.NoError(t, err)
	fresh := scope
	fresh.Evidence = *shippingFreshOrderContext(t, reopened, a, coldCore, coldPrincipal, "11062")
	if fresh.Evidence.IncidentRef == scope.Evidence.IncidentRef || fresh.Evidence.Context.SessionID == scope.Evidence.Context.SessionID {
		t.Fatal("fresh order reused the first Incident/session")
	}
	freshRead, err := reopened.prepareNativeSemantic(ctx, "actor", fresh, schema.SchemaToken)
	assetAssert.NoError(t, err)
	manifest := freshRead.manifest
	if manifest.Ref == "" || manifest.Ref == originalRead.manifest.Ref || manifest.IncidentRef != fresh.Evidence.IncidentRef ||
		manifest.Session.ID != "fresh-11062-session" || manifest.Bag.ID != "fresh-11062-bag" || manifest.Bag.SessionID != manifest.Session.ID ||
		manifest.Inputs["order_id"].Scalar == nil || manifest.Inputs["order_id"].Scalar.Str != "11062" || manifest.CaseID != "" {
		t.Fatal("cold fresh order lost its own applied session/bag/manifest")
	}
	if len(manifest.Entries) != 1 || manifest.Entries[0].EntryID != "fresh-11062-order" || manifest.Entries[0].RevisionID != "fresh-11062-revision" {
		t.Fatal("cold fresh order reused old applied entries")
	}
	requestRows, err := reopened.BrowseNativeSemantic(ctx, "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: fresh, SchemaToken: schema.SchemaToken, Collection: "requests"})
	assetAssert.NoError(t, err)
	if len(requestRows.Rows) != 1 {
		t.Fatal("fresh request missing")
	}
	requestsCollection, _ := semanticCollection(schema, "requests")
	_, requestIDIndex := semanticColumn(requestsCollection, "request_id")
	_, orderIDIndex := semanticColumn(requestsCollection, "order_id")
	if requestIDIndex < 0 || orderIDIndex < 0 || requestRows.Rows[0].Cells[requestIDIndex].Str != "request-11062" || requestRows.Rows[0].Cells[orderIDIndex].Str != "11062" {
		t.Fatal("cold request browse exposed the previous order")
	}
	stale := request.NativeSemanticSelectionRequest
	stale.NativeSemanticScope = fresh
	if _, err = reopened.ResolveNativeSemantic(ctx, "actor", stale); err == nil {
		t.Fatal("cold fresh scope admitted the previous order row token")
	}
	selected := models4datatug.NativeSemanticSelectionRequest{NativeSemanticScope: fresh, Selection: models4datatug.NativeSemanticSelection{SchemaToken: schema.SchemaToken, Collection: "requests", Column: "request_id", RowToken: requestRows.Rows[0].RowToken}}
	offers, err := reopened.RelatedNativeSemantic(ctx, "actor", selected)
	assetAssert.NoError(t, err)
	if len(offers.Lookups) != 1 {
		t.Fatal("cold learned mapping unavailable")
	}
	related, err := reopened.ReadNativeSemanticRelated(ctx, "actor", models4datatug.NativeSemanticRelatedReadRequest{NativeSemanticSelectionRequest: selected, Lookup: offers.Lookups[0]})
	assetAssert.NoError(t, err)
	c, _ := semanticCollection(schema, "current_routes")
	_, index := semanticColumn(c, "request_id")
	if len(related.Rows) != 1 || related.Rows[0].Cells[index].Str != "request-11062" {
		t.Fatal("SDK fresh order reused old rows")
	}
}
