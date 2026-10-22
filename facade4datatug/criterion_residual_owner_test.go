package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"reflect"
	"testing"
)

func TestCriterionResidualOwnerRootFolderReadsActualSavedQuery(t *testing.T) {
	ctx := context.Background()
	s, a, _, _ := criterionFixture(t)
	read, e := s.project.ReadSharedProjectQuery(ctx, "actor", a.SpaceID, a.ProjectID, "shipping", "receipt")
	assetAssert.NoError(t, e)
	var query datatug.QueryDefWithFolderPath
	assetAssert.NoError(t, strictAssetDecode(read.Query, &query))
	query.ID = "root-receipt"
	query.FolderPath = "~"
	save := sharedQuerySaveRequest(a.ProjectID, "root-folder-query-save")
	save.Query = query
	saved, e := s.project.SaveSharedProjectQuery(ctx, "actor", a.SpaceID, save)
	assetAssert.NoError(t, e)
	check := detective.Check{ID: "root-folder-criterion", Title: "Actual root saved query", Steps: []detective.Step{{ID: "root", Kind: "query", QueryID: query.ID}}}
	_, e = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "root-folder-check-save", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
	assetAssert.NoError(t, e)
	expected, _ := models4datatug.NewSharedProjectQueryRecord(a.SpaceID, a.ProjectID, "~", query.ID)
	rootReads, sourceReads := 0, 0
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		wrapped := criterionResidualReadTx{tx, func(r record.Record) error {
			if reflect.DeepEqual(r.Key(), expected.Key()) && r.Exists() {
				rootReads++
			}
			if _, ok := r.Data().(*models4datatug.ShippingPublication); ok && r.Exists() {
				sourceReads++
			}
			return nil
		}}
		definition, _, e := s.admitCriterionDefinition(ctx, wrapped, hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}, check.ID, nil)
		// Known Core071 integration limitation: root storage requires '~', whereas
		// canonical definition pinning expects '' for a slashless query ID. This
		// regression protects real owner lookup/admission, not a fake Ready result.
		if !errors.Is(e, ErrDetectiveUnavailable) || len(definition.Queries) != 1 || rootReads < 2 || sourceReads == 0 {
			t.Fatalf("root saved owner not preserved: reads=%d source=%d err=%v", rootReads, sourceReads, e)
		}
		if definition.Queries[0].Revision != saved.Revision {
			t.Fatal("criterion read a different root query revision")
		}
		return nil
	}))
}
func TestResolveResidualOwnerFreshPreparationStillValidatesPrivateOperation(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	ref, e := incidents.ParseIncidentRef(request.IncidentRef)
	assetAssert.NoError(t, e)
	var capture resolveCapture
	var before, after []byte
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		capture, before, after, e = s.captureResolve(ctx, tx, scope, request)
		return e
	}))
	proof, e := prepareResolveProof(ctx, capture, before, after, request)
	assetAssert.NoError(t, e)
	digest, e := resolveRequestDigest(request)
	assetAssert.NoError(t, e)
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		operation, stage, e := s.prepareFreshResolveOperation(ctx, tx, s.incidentStore.(*HostedIncidentStore), scope, ref, request, digest, capture.State, proof, s.now())
		assetAssert.NoError(t, e)
		if stage == nil || stage.result.Event.Type != incidents.EventIncidentResolved {
			t.Fatal("actual staged resolved event missing")
		}
		assetAssert.NoError(t, validateResolveOperation(ctx, scope, request, operation))
		corrupt := criterionCoverageClone(t, capture.State)
		corrupt.Association.IncidentRef = "other/INC-corrupt"
		_, _, e = s.prepareFreshResolveOperation(ctx, tx, s.incidentStore.(*HostedIncidentStore), scope, ref, request, digest, corrupt, proof, s.now())
		if !errors.Is(e, ErrDetectiveUnavailable) {
			t.Fatal("fresh builder skipped mandatory immutable operation validator", e)
		}
		current, e := s.incidentStore.(*HostedIncidentStore).readProjection(ctx, tx, scope, ref)
		if e != nil {
			return e
		}
		if current.Resolution != nil || current.LastSeq != *request.ExpectedSeq {
			t.Fatal("preparation wrote Incident proof")
		}
		return nil
	}))
}

func TestCriterionResidualOwnerClearedSelectedBagCannotFinalizeOriginalDraft(t *testing.T) {
	ctx := context.Background()
	s, a, _, draft := criterionFixture(t)
	first, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	selected, e := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, e)
	_, core, _, p, e := s.shippingSessions.owner(ctx, "actor", selected)
	assetAssert.NoError(t, e)
	snapshot, e := core.GetSnapshot(ctx, p, draft.Evidence.Context.SessionID)
	assetAssert.NoError(t, e)
	slot := snapshot.ContextSet.Slots[0]
	_, e = core.Execute(ctx, p, sessioncontext.Command{OpID: "clear-selected-before-finalization", Action: "clearBag", SessionID: snapshot.Session.ID, BagID: slot.BagID, ExpectedVersion: snapshot.Session.Version, ExpectedBagVersion: slot.BagVersion, ExpectedContextSetID: snapshot.ContextSet.ID, ExpectedSlotVersion: slot.Version, Scope: &draft.Evidence.Context.Scope})
	assetAssert.NoError(t, e)
	request := criterionFinalizeRequest(draft, first.Event.Seq)
	out, e := s.IncidentAction(ctx, "actor", request)
	if !errors.Is(e, ErrDetectiveInvalid) || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
		t.Fatal("cleared current bag finalized the frozen draft", e)
	}
	current, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, e)
	if current.Incident.LastSeq != first.Event.Seq || current.Incident.ResolutionCriterion.Finalized {
		t.Fatal("cleared selection produced partial finalization")
	}
}
