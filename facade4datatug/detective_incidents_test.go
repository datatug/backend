package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

type hostedIncidentFixture struct {
	calls     int
	mutations map[string]incidents.CreateMutation
	items     map[string]incidents.Incident
}

func TestIncidentStartCaseRespectsCaseCatalogCapacity(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	store := &hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "capacity-demo"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "capacity-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "capacity-case", Title: "Initial case"}}})
	if err != nil {
		t.Fatal(err)
	}
	linked, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "capacity-incident", Type: "create", CaseID: first.Case.ID, IfMatch: first.Case.Version, Environment: "demo", Title: "Incident"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 1; i < detectiveCatalogLimit; i++ {
			id := fmt.Sprintf("capacity-%03d", i)
			r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, id)
			if err := writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, id, 1, detective.Case{ID: id, Title: id, Version: 1, Status: "active"}, sharedTestTime); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "capacity-start-case", Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "case-over-limit", Title: "Overflow"}})
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("start-case bypassed catalog capacity: %v", err)
	}
}

func (f *hostedIncidentFixture) Create(_ context.Context, mutation incidents.CreateMutation) (incidents.CreateResult, error) {
	if err := mutation.Validate(); err != nil {
		return incidents.CreateResult{}, err
	}
	f.calls++
	if previous, ok := f.mutations[mutation.MutationID]; ok {
		if !reflect.DeepEqual(previous, mutation) {
			return incidents.CreateResult{}, incidents.ErrMutationConflict
		}
		return incidents.CreateResult{Projection: f.items["INC-1"], Replayed: true}, nil
	}
	f.mutations[mutation.MutationID] = mutation
	item := incidents.Incident{Ref: incidents.IncidentRef{StoreID: mutation.StoreID, IncidentID: "INC-1"}, UID: mutation.UID, Title: mutation.Title, Description: mutation.Description, Status: incidents.StatusOpen, Projects: []incidents.ProjectRef{mutation.PrimaryProject}, CanonicalContext: mutation.CanonicalContext, Participants: []incidents.Participant{{Actor: mutation.Reporter, Role: incidents.ParticipantReporter}}, LastSeq: 1}
	f.items["INC-1"] = item
	return incidents.CreateResult{Projection: item}, nil
}
func (f *hostedIncidentFixture) Projection(_ context.Context, ref incidents.IncidentRef, _ *time.Time) (incidents.Incident, error) {
	item, ok := f.items[ref.IncidentID]
	if !ok || item.Ref != ref {
		return incidents.Incident{}, errors.New("missing incident")
	}
	return item, nil
}
func (*hostedIncidentFixture) Append(context.Context, incidents.Mutation) (incidents.AppendResult, error) {
	return incidents.AppendResult{}, ErrDetectiveUnavailable
}
func (*hostedIncidentFixture) Events(context.Context, incidents.IncidentRef, uint64) ([]incidents.Event, error) {
	return nil, ErrDetectiveUnavailable
}
func (*hostedIncidentFixture) Merge(context.Context, incidents.MergeMutation) (incidents.MergeResult, error) {
	return incidents.MergeResult{}, ErrDetectiveUnavailable
}
func (*hostedIncidentFixture) List(context.Context, incidents.CandidateListQuery) ([]incidents.Incident, error) {
	return nil, ErrDetectiveUnavailable
}
func (*hostedIncidentFixture) Watch(context.Context, incidents.WatchQuery) (incidents.EventStream, error) {
	return nil, ErrDetectiveUnavailable
}

func TestHostedIncidentCreateLinkAndStartIndependentCase(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	store := &hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "incident-demo"})
	if err != nil {
		t.Fatal(err)
	}
	v := apicontract.NewIntegerValue("7")
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "incident-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "incident-case", Title: "Invoice mismatch", Context: map[string]detective.InputValue{"invoice_id": {Scalar: &v}}}}})
	if err != nil || created.Case == nil {
		t.Fatal(err)
	}
	request := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "create-incident", IfMatch: created.Case.Version, Type: "create", CaseID: created.Case.ID, Environment: "demo", Title: "Invoice mismatch"}
	linked, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || linked.Case == nil || len(linked.Case.IncidentRefs) != 1 || linked.Incident.Ref.IncidentID != "INC-1" || store.calls != 1 {
		t.Fatalf("created link %+v calls=%d: %v", linked, store.calls, err)
	}
	if len(store.mutations[request.OperationID].CanonicalContext.Facts) != 1 {
		t.Fatal("scalar Case context did not prefill Incidentius")
	}
	replayed, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || replayed.Receipt != linked.Receipt || store.calls != 1 {
		t.Fatalf("replay %+v calls=%d: %v", replayed, store.calls, err)
	}
	read, err := service.LinkedIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, created.Case.ID)
	if err != nil || len(read.Incidents) != 1 || len(read.Incidents[0].CanonicalContext.Facts) != 1 {
		t.Fatalf("read %+v: %v", read, err)
	}
	if _, err := service.LinkedIncidents(ctx, "other", ref.SpaceID, ref.ProjectID, created.Case.ID); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign reader: %v", err)
	}
	start, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-from-incident", Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "second-case", Title: "Independent angle"}})
	if err != nil || start.Case == nil || start.Case.Context["invoice_id"].Scalar == nil || len(start.Case.IncidentRefs) != 1 {
		t.Fatalf("start independent Case %+v: %v", start, err)
	}
	forged := *linked.Case
	forged.IncidentRefs = []string{linked.Incident.Ref.String()}
	forged.IncidentRefs = nil
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "forged-incident-link", IfMatch: linked.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &forged}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("raw Case edit bypassed incident authorization: %v", err)
	}
	second, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "incident-recovery-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "recovery-case", Title: "Investigate"}}})
	if err != nil {
		t.Fatal(err)
	}
	recoverRequest := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "recover-create", IfMatch: second.Case.Version, Type: "create", CaseID: second.Case.ID, Environment: "demo", Title: "Investigate"}
	digest, err := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:create", recoverRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.acceptIncidentCreate(ctx, "actor", recoverRequest, digest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo")); err != nil {
		t.Fatal(err)
	}
	changed := *second.Case
	changed.Title = "Investigate with new note"
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "concurrent-case-update", IfMatch: second.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &changed}}); err != nil {
		t.Fatal(err)
	}
	recovered, err := service.IncidentAction(ctx, "actor", recoverRequest)
	if err != nil || recovered.Case == nil || recovered.Case.Title != changed.Title || len(recovered.Case.IncidentRefs) != 1 {
		t.Fatalf("accepted create recovery %+v: %v", recovered, err)
	}
}
