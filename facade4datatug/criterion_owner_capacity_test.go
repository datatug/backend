package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"reflect"
	"testing"
)

func criterionOwnerCapacityEvidence(t *testing.T, s *DetectiveService, draft HostedIncidentAction, prefix string) *models4datatug.ShippingEvidenceRequest {
	t.Helper()
	ctx := context.Background()
	scope, err := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", draft.Project, draft.SpaceID, draft.Project)
	assetAssert.NoError(t, err)
	_, core, _, p, err := s.shippingSessions.owner(ctx, "actor", scope)
	assetAssert.NoError(t, err)
	source, subject, err := s.ShippingContextScope(ctx, "actor", draft.SpaceID, draft.Project, draft.Environment)
	assetAssert.NoError(t, err)
	created, err := core.Execute(ctx, p, sessioncontext.Command{OpID: prefix + "-create", Action: "createSession", SessionID: prefix + "-session", BagID: prefix + "-bag", DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, Scope: &source, Title: "Alternate actual selection"})
	assetAssert.NoError(t, err)
	value := apicontract.NewIntegerValue("11045")
	put, err := core.Execute(ctx, p, sessioncontext.Command{OpID: prefix + "-put", Action: "putEntry", SessionID: prefix + "-session", BagID: prefix + "-bag", EntryID: prefix + "-entry", RevisionID: prefix + "-revision", ExpectedVersion: created.Receipt.SessionVersion, ExpectedBagVersion: 1, Scope: &source, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}})
	assetAssert.NoError(t, err)
	snapshot, err := core.GetSnapshot(ctx, p, prefix+"-session")
	assetAssert.NoError(t, err)
	enabled := true
	_, err = core.Execute(ctx, p, sessioncontext.Command{OpID: prefix + "-apply", Action: "applyContext", SessionID: prefix + "-session", BagID: prefix + "-bag", ExpectedVersion: put.Receipt.SessionVersion, ExpectedBagVersion: snapshot.Bags[0].Version, ExpectedContextSetID: snapshot.ContextSet.ID, Scope: &source, Enabled: &enabled, Selection: []sessioncontext.EntryRef{{EntryID: prefix + "-entry", RevisionID: prefix + "-revision"}}})
	assetAssert.NoError(t, err)
	snapshot, err = core.GetSnapshot(ctx, p, prefix+"-session")
	assetAssert.NoError(t, err)
	return &models4datatug.ShippingEvidenceRequest{Retention: "project-pinned", IncidentRef: draft.IncidentRef, Context: models4datatug.ShippingEvidenceContext{SessionID: snapshot.Session.ID, ExpectedSessionVersion: snapshot.Session.Version, ExpectedContextSetID: snapshot.ContextSet.ID, Scope: source, Bindings: []models4datatug.ShippingEvidenceBinding{{InputName: "order_id", EntryID: prefix + "-entry", RevisionID: prefix + "-revision"}}}}
}

func TestCriterionOwnerActualDesignationCapacityRollsBackAtomically(t *testing.T) {
	ctx := context.Background()
	s, a, _, draft := criterionFixture(t)
	current, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	// Every index entry comes from the real draft owner and a separately applied
	// native Session/Bag selection. No unowned IDs or fabricated fence successes.
	for i := 1; i < criterionLimit; i++ {
		if i == criterionLimit/2 {
			value := apicontract.NewIntegerValue("11045")
			current, e = s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: draft.Storage, SpaceID: draft.SpaceID, Project: draft.Project, Environment: draft.Environment, Type: "create", OperationID: "capacity-second-incident", Title: "Second actual bounded Incident", Context: map[string]detective.InputValue{"order_id": {Scalar: &value}}})
			assetAssert.NoError(t, e)
			draft.IncidentRef = current.Incident.Ref.String()
		}
		next := criterionCoverageClone(t, draft)
		next.OperationID = fmt.Sprintf("capacity-draft-%03d", i)
		next.Criterion.Version = 1
		if current.Incident.ResolutionCriterion != nil {
			next.Criterion.Version = current.Incident.ResolutionCriterion.Version + 1
		}
		next.ExpectedSeq = &current.Incident.LastSeq
		next.Evidence = criterionOwnerCapacityEvidence(t, s, draft, fmt.Sprintf("capacity-%03d", i))
		current, e = s.IncidentAction(ctx, "actor", next)
		if e != nil {
			t.Fatalf("designation %d seq %d version %d ref %s: %v", i, *next.ExpectedSeq, next.Criterion.Version, next.IncidentRef, e)
		}
	}
	next := criterionCoverageClone(t, draft)
	next.OperationID = "capacity-one-over"
	next.Criterion.Version = current.Incident.ResolutionCriterion.Version + 1
	next.ExpectedSeq = &current.Incident.LastSeq
	next.Evidence = criterionOwnerCapacityEvidence(t, s, draft, "capacity-over")
	refused, e := s.IncidentAction(ctx, "actor", next)
	if !errors.Is(e, ErrDetectiveCapacity) || !reflect.DeepEqual(refused, HostedIncidentResponse{}) {
		t.Fatal("capacity overflow admitted", e)
	}
	after, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, e)
	if !reflect.DeepEqual(current.Incident, after.Incident) {
		t.Fatal("capacity refusal changed Incident designation")
	}
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		index, e := readCriterionIndex(ctx, tx, hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"})
		if e != nil {
			return e
		}
		if len(index.Fences) != criterionLimit {
			t.Fatal("capacity refusal changed index")
		}
		_, found, e := readCriterionState(ctx, tx, hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}, criterionStateID(draft.IncidentRef))
		if e != nil {
			return e
		}
		if !found {
			t.Fatal("current designation disappeared")
		}
		r, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, criterionOperationID("actor", next.OperationID))
		if e = tx.Get(ctx, r); e != nil && !record.IsNotFound(e) {
			return e
		}
		if r.Exists() {
			t.Fatal("capacity refusal retained success intent")
		}
		return nil
	}))
}
