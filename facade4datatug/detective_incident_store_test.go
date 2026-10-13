package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestHostedIncidentStorePersistsEventsAndEnforcesProjectScope(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	store, err := NewHostedIncidentStore(project, "detective-incidents")
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "persistent-incidents"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "incident-store-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "incident-store-case", Title: "Invoice mismatch"}}})
	if err != nil {
		t.Fatal(err)
	}
	request := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "persistent-create", IfMatch: created.Case.Version, Type: "create", CaseID: created.Case.ID, Environment: "demo", Title: "Invoice mismatch"}
	digest, err := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:create", request)
	if err != nil {
		t.Fatal(err)
	}
	mut, err := service.acceptIncidentCreate(ctx, "actor", request, digest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(withHostedIncidentScope(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo"), mut); err != nil {
		t.Fatalf("persist provider: %v", err)
	}
	linked, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || linked.Case == nil {
		t.Fatalf("create link: %+v %v", linked, err)
	}
	incidentRef := linked.Incident.Ref
	if incidentRef.IncidentID != "INC-1" {
		t.Fatalf("allocated ref %+v", incidentRef)
	}
	if hostedIncidentStoreID("detective-incidents", "space", "other-project") == incidentRef.StoreID {
		t.Fatal("project-local INC-1 would collide globally")
	}
	reopened, err := NewHostedIncidentStore(project, "detective-incidents")
	if err != nil {
		t.Fatal(err)
	}
	scoped := withHostedIncidentScope(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo")
	projection, err := reopened.Projection(scoped, incidentRef, nil)
	if err != nil || projection.Title != request.Title || projection.LastSeq != 1 {
		t.Fatalf("reload %+v: %v", projection, err)
	}
	if _, err := reopened.Projection(ctx, incidentRef, nil); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("unscoped read: %v", err)
	}
	if _, err := reopened.Projection(withHostedIncidentScope(ctx, "other", ref.SpaceID, ref.ProjectID, "demo"), incidentRef, nil); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign actor: %v", err)
	}
	if _, err := reopened.Projection(withHostedIncidentScope(ctx, "actor", ref.SpaceID, ref.ProjectID, "qa"), incidentRef, nil); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign environment: %v", err)
	}
	if _, err := reopened.Projection(withHostedIncidentScope(ctx, "actor", ref.SpaceID, "other-project", "demo"), incidentRef, nil); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign project: %v", err)
	}
	listed, err := reopened.List(scoped, incidents.CandidateListQuery{ProjectStoreID: projection.Projects[0].StoreID, ProjectID: projection.Projects[0].ProjectID, Environment: "demo"})
	if err != nil || len(listed) != 1 {
		t.Fatalf("list %+v: %v", listed, err)
	}
	if _, err := reopened.List(scoped, incidents.CandidateListQuery{}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("unscoped list: %v", err)
	}
	payload, _ := json.Marshal(incidents.NoteAddedPayload{Body: "Review invoice lines"})
	sequence := uint64(1)
	mutation := incidents.Mutation{MutationID: "note-1", Incident: incidentRef, ExpectedSeq: &sequence, Event: incidents.EventDraft{At: time.Now().UTC(), Actor: incidents.Actor{Kind: incidents.ActorHuman, ID: "actor", Via: incidents.ActorViaWeb}, Type: incidents.EventNoteAdded, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Payload: payload}}
	appended, err := reopened.Append(scoped, mutation)
	if err != nil || appended.Projection.LastSeq != 2 || len(appended.Projection.Notes) != 1 {
		t.Fatalf("append %+v: %v", appended, err)
	}
	createReplay, err := reopened.Create(scoped, mut)
	if err != nil || !createReplay.Replayed || createReplay.Projection.LastSeq != 1 || len(createReplay.Projection.Notes) != 0 {
		t.Fatalf("create receipt drifted after later event: %+v %v", createReplay, err)
	}
	replay, err := reopened.Append(scoped, mutation)
	if err != nil || !replay.Replayed || replay.Event.Seq != 2 {
		t.Fatalf("append replay %+v: %v", replay, err)
	}
	changed := mutation
	changed.Event.Payload, _ = json.Marshal(incidents.NoteAddedPayload{Body: "Changed"})
	if _, err := reopened.Append(scoped, changed); !errors.Is(err, incidents.ErrMutationConflict) {
		t.Fatalf("changed replay: %v", err)
	}
	stale := mutation
	stale.MutationID = "note-stale-sequence"
	if _, err := reopened.Append(scoped, stale); !errors.Is(err, incidents.ErrSequenceConflict) {
		t.Fatalf("stale append sequence: %v", err)
	}
	wrongActor := mutation
	wrongActor.MutationID = "note-wrong-actor"
	wrongActor.Event.Actor.ID = "other"
	if _, err := reopened.Append(scoped, wrongActor); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign actor append: %v", err)
	}
	wrongStore := mutation
	wrongStore.MutationID = "note-wrong-store"
	wrongStore.Incident.StoreID = "other-store"
	if _, err := reopened.Append(scoped, wrongStore); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign Incident store append: %v", err)
	}
	if _, err := reopened.Append(ctx, mutation); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("unscoped append: %v", err)
	}
	if _, err := reopened.Merge(scoped, incidents.MergeMutation{}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("cross-Incident merge implied support: %v", err)
	}
	events, err := reopened.Events(scoped, incidentRef, 0)
	if err != nil || len(events) != 2 || events[1].Type != incidents.EventNoteAdded {
		t.Fatalf("events %+v: %v", events, err)
	}
	before := events[0].VisibleAt.Add(-time.Nanosecond)
	if _, err := reopened.Projection(scoped, incidentRef, &before); err == nil {
		t.Fatal("projection before first event should be unavailable")
	}
	stream, err := reopened.Watch(scoped, incidents.WatchQuery{Incident: &incidentRef})
	if err != nil {
		t.Fatal(err)
	}
	first, err := stream.Next(ctx)
	if err != nil || first.Event.Seq != 1 {
		t.Fatalf("watch first %+v: %v", first, err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := reopened.Watch(scoped, incidents.WatchQuery{Incident: &incidentRef, Since: first.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	second, err := resumed.Next(ctx)
	if err != nil || second.Event.Seq != 2 {
		t.Fatalf("watch resume %+v: %v", second, err)
	}
	if _, err := resumed.Next(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("bounded watch end: %v", err)
	}
}
