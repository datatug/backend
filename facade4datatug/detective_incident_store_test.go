package facade4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestHostedIncidentStorePersistsEventsAndEnforcesProjectScope(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	if _, err := NewHostedIncidentStore(nil, "detective-incidents"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("nil project store configuration = %v", err)
	}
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
	if _, err := store.Create(ctx, mut); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("unscoped incident create = %v", err)
	}
	invalidMutation := mut
	invalidMutation.Reporter.ID = "another-actor"
	if _, err := store.Create(scoped, invalidMutation); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("incident create with mismatched reporter = %v", err)
	}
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
	invalidAppend := mutation
	invalidAppend.Event.Actor.ID = "another-actor"
	if _, err := reopened.Append(scoped, invalidAppend); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("incident append with mismatched actor = %v", err)
	}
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
	if _, err := reopened.Events(scoped, incidentRef, 3); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("future Incident cursor accepted: %v", err)
	}
	closed, err := reopened.List(scoped, incidents.CandidateListQuery{ProjectStoreID: projection.Projects[0].StoreID, ProjectID: projection.Projects[0].ProjectID, Environment: "demo", Statuses: []incidents.Status{incidents.StatusClosed}})
	if err != nil || len(closed) != 0 {
		t.Fatalf("open Incident appeared under closed status filter: %+v %v", closed, err)
	}
	open, err := reopened.List(scoped, incidents.CandidateListQuery{ProjectStoreID: projection.Projects[0].StoreID, ProjectID: projection.Projects[0].ProjectID, Environment: "demo", Statuses: []incidents.Status{incidents.StatusOpen}})
	if err != nil || len(open) != 1 {
		t.Fatalf("open Incident missing from status filter: %+v %v", open, err)
	}
	forged, err := json.Marshal(hostedIncidentCursor{Scope: "other-project", IncidentID: incidentRef.IncidentID, Seq: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Watch(scoped, incidents.WatchQuery{Incident: &incidentRef, Since: incidents.EventCursor(base64.RawURLEncoding.EncodeToString(forged))}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("foreign stream cursor accepted: %v", err)
	}
	stream, err = reopened.Watch(scoped, incidents.WatchQuery{Incident: &incidentRef})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := stream.Next(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled stream produced event: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("closed stream produced event: %v", err)
	}
	corruptThenRestore := func(collection, id string, assertRejected func()) {
		t.Helper()
		var original []byte
		write := func(payload []byte) {
			t.Helper()
			if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
				r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, collection, id)
				if err := tx.Get(txCtx, r); err != nil {
					return err
				}
				if original == nil {
					original = append([]byte(nil), doc.Payload...)
				}
				doc.Payload = payload
				return tx.Set(txCtx, r)
			}); err != nil {
				t.Fatal(err)
			}
		}
		write([]byte(`{"id":123}`))
		assertRejected()
		write(original)
	}
	corruptThenRestore(models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID(mut.MutationID), func() {
		if _, err := reopened.Create(scoped, mut); err == nil {
			t.Fatal("corrupt create receipt replayed")
		}
	})
	appendReceiptID := hostedIncidentReceiptID(mutation.MutationID)
	var originalAppendReceipt []byte
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveIncidentReceiptsCollection, appendReceiptID)
		if err := tx.Get(txCtx, r); err != nil {
			return err
		}
		originalAppendReceipt = append([]byte(nil), doc.Payload...)
		var receipt hostedIncidentMutationReceipt
		if err := json.Unmarshal(doc.Payload, &receipt); err != nil {
			return err
		}
		receipt.IncidentID = "another-incident"
		encoded, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		doc.Payload = encoded
		return tx.Set(txCtx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Append(scoped, mutation); !errors.Is(err, incidents.ErrMutationConflict) {
		t.Fatalf("append replay accepted a receipt for another Incident: %v", err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveIncidentReceiptsCollection, appendReceiptID)
		if err := tx.Get(txCtx, r); err != nil {
			return err
		}
		doc.Payload = originalAppendReceipt
		return tx.Set(txCtx, r)
	}); err != nil {
		t.Fatal(err)
	}
	corruptThenRestore(models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(incidentRef.IncidentID, 1), func() {
		if _, err := reopened.Events(scoped, incidentRef, 0); err == nil {
			t.Fatal("corrupt Incident event entered evidence history")
		}
		if _, err := reopened.Append(scoped, mutation); err == nil {
			t.Fatal("append replay trusted a corrupt event")
		}
		newMutation := mutation
		newMutation.MutationID = "note-after-corrupt-event"
		newMutation.ExpectedSeq = nil
		if _, err := reopened.Append(scoped, newMutation); err == nil {
			t.Fatal("new append trusted a corrupt event history")
		}
	})
	corruptThenRestore(models4datatug.DetectiveIncidentRecordsCollection, incidentRef.IncidentID, func() {
		if _, err := reopened.Projection(scoped, incidentRef, nil); err == nil {
			t.Fatal("corrupt Incident projection returned as current truth")
		}
		newMutation := mutation
		newMutation.MutationID = "note-after-corrupt-projection"
		newMutation.ExpectedSeq = nil
		if _, err := reopened.Append(scoped, newMutation); err == nil {
			t.Fatal("new append trusted a corrupt Incident projection")
		}
	})
	if stable, err := reopened.Projection(scoped, incidentRef, nil); err != nil || stable.LastSeq != 2 {
		t.Fatalf("repaired Incident could not be resumed: %+v %v", stable, err)
	}
	// A stopped or skewed host clock must not create a backward visible
	// timeline or admit a mutation without a usable receipt timestamp.
	reopened.now = func() time.Time { return time.Time{} }
	nextSeq := uint64(2)
	clockMutation := mutation
	clockMutation.MutationID = "note-with-bad-clock"
	clockMutation.ExpectedSeq = &nextSeq
	if _, err := reopened.Append(scoped, clockMutation); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("zero clock admitted a mutation: %v", err)
	}
	if unchanged, err := reopened.Projection(scoped, incidentRef, nil); err != nil || unchanged.LastSeq != 2 {
		t.Fatalf("zero-clock append changed projection: %+v %v", unchanged, err)
	}
	reopened.now = func() time.Time { return events[0].VisibleAt.Add(-time.Hour) }
	clockMutation.MutationID = "note-with-skewed-clock"
	appendedAfterSkew, err := reopened.Append(scoped, clockMutation)
	if err != nil || appendedAfterSkew.Event.VisibleAt.Before(events[1].VisibleAt) || appendedAfterSkew.Projection.LastSeq != 3 {
		t.Fatalf("skewed clock broke visible ordering: %+v %v", appendedAfterSkew, err)
	}
}

func TestHostedIncidentStoreRejectsOutOfRangePersistedSequenceValues(t *testing.T) {
	store := &HostedIncidentStore{}
	scope := hostedIncidentScope{actor: "actor", project: "project"}
	for _, seq := range []uint64{0, hostedIncidentMaxEvents + 1, ^uint64(0)} {
		saved := hostedIncidentMutationReceipt{Kind: "append", MutationID: "mutation", Actor: scope.actor, IncidentID: "incident", EventSeq: seq}
		if err := store.verifyReceipt(scope, saved, "append", "mutation", "digest"); err != incidents.ErrMutationConflict {
			t.Fatalf("verifyReceipt(EventSeq=%d) error = %v, want mutation conflict", seq, err)
		}
		projection := incidents.Incident{LastSeq: seq}
		if err := store.writeEventAndProjection(context.Background(), nil, scope, incidents.Event{}, projection, time.Time{}); err != ErrDetectiveCapacity {
			t.Fatalf("writeEventAndProjection(LastSeq=%d) error = %v, want capacity error", seq, err)
		}
		if _, err := store.foldThrough(context.Background(), nil, scope, incidents.IncidentRef{}, seq, nil); err != ErrDetectiveCapacity {
			t.Fatalf("foldThrough(Seq=%d) error = %v, want capacity error", seq, err)
		}
	}
}

func TestHostedIncidentStoreUsesCurrentPaidProjectAuthority(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	ref, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}}
	if err := service.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	store, err := NewHostedIncidentStore(project, "detective-incidents")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "paid-incident-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "paid-incident-case", Title: "Invoice review"}}})
	if err != nil || created.Case == nil {
		t.Fatalf("paid Case: %+v %v", created, err)
	}
	request := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "paid-incident-create", IfMatch: created.Case.Version, Type: "create", CaseID: created.Case.ID, Environment: "prod", Title: "Invoice mismatch"}
	linked, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || linked.Case == nil || linked.CaseLinkStatus != "linked" || linked.Incident.Ref.IncidentID == "" {
		t.Fatalf("paid Incident creation: %+v %v", linked, err)
	}
	binding.Sources = []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "crm", Collection: "Customer"}}
	if err := service.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Projection(withHostedIncidentScope(ctx, "actor", ref.SpaceID, ref.ProjectID, "other"), linked.Incident.Ref, nil); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("Incident read escaped current paid environment: %v", err)
	}
}
