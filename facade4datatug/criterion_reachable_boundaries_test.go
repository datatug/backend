package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestCriterionReachableInitialDigestSessionAndBindingRefusals(t *testing.T) {
	for _, mode := range []string{"foreign-incident", "stored-digest", "missing-session", "missing-binding"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, _, draft := criterionFixture(t)
			if mode == "stored-digest" {
				_, e := s.IncidentAction(ctx, "actor", draft)
				assetAssert.NoError(t, e)
				op := criterionReadOperation(t, s, draft)
				op.Digest = "different-original-intent"
				criterionReplaceOperation(t, s, draft, op)
			}
			before, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
			assetAssert.NoError(t, e)
			switch mode {
			case "foreign-incident":
				draft.IncidentRef = "foreign/INC-1"
				draft.Evidence.IncidentRef = draft.IncidentRef
			case "missing-session":
				draft.Evidence.Context.SessionID = "absent-session"
			case "missing-binding":
				draft.Evidence.Context.Bindings[0].RevisionID = "absent-revision"
			}
			denied, e := s.criterionAction(ctx, "actor", draft)
			if e == nil || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
				t.Fatal("unadmitted original intent exposed response", e)
			}
			current, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", before.Incident.Ref.String())
			assetAssert.NoError(t, e)
			if !reflect.DeepEqual(before, current) {
				t.Fatal("refused intent changed Incident")
			}
		})
	}
}
func TestCriterionReachableClockEncodingFailureHasNoPartialAppend(t *testing.T) {
	ctx := context.Background()
	s, a, _, draft := criterionFixture(t)
	first, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	before, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, e)
	clock := s.now
	s.now = func() time.Time { return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }
	denied, e := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, first.Event.Seq))
	s.now = clock
	if e == nil || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
		t.Fatal("non-JSON wall clock acknowledged finalization", e)
	}
	after, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, e)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("encoding failure partially finalized")
	}
	store := s.incidentStore.(*HostedIncidentStore)
	savedClock := store.now
	store.now = func() time.Time { return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }
	payload, e := json.Marshal(incidents.NoteAddedPayload{Body: "Existing human note"})
	assetAssert.NoError(t, e)
	ref, e := incidents.ParseIncidentRef(draft.IncidentRef)
	assetAssert.NoError(t, e)
	mutation := incidents.Mutation{MutationID: "out-of-json-clock", Incident: ref, ExpectedSeq: &first.Event.Seq, Event: incidents.EventDraft{At: s.now(), Actor: incidents.Actor{Kind: incidents.ActorHuman, ID: "actor", Via: incidents.ActorViaWeb}, Type: incidents.EventNoteAdded, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Payload: payload}}
	result, e := store.Append(withHostedIncidentScope(ctx, "actor", a.SpaceID, a.ProjectID, "demo"), mutation)
	store.now = savedClock
	if e == nil || !reflect.DeepEqual(result, incidents.AppendResult{}) {
		t.Fatal("non-JSON visibility clock appended", e)
	}
	after, e = s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, e)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("event encoding failure partially appended")
	}
}

// A retained private success intent must not recreate a rolled-back generic
// event/receipt stream. Restore only the actual pre-success projection; the
// original admitted operation, source evidence and rights remain unchanged.
func TestCriterionReachableHistoricalIntentCannotRecreateRolledBackAppend(t *testing.T) {
	for _, kind := range []string{"criterion", "resolve"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			var s *DetectiveService
			var request HostedIncidentAction
			if kind == "resolve" {
				s, _, _, request, _, _ = resolveJourneyFixture(t)
			} else {
				s, _, _, request = criterionFixture(t)
			}
			scope := hostedIncidentScope{"actor", request.SpaceID, request.Project, request.Environment}
			ref, e := incidents.ParseIncidentRef(request.IncidentRef)
			assetAssert.NoError(t, e)
			var before incidents.Incident
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				var e error
				before, e = s.incidentStore.(*HostedIncidentStore).readProjection(ctx, tx, scope, ref)
				return e
			}))
			success, e := s.IncidentAction(ctx, "actor", request)
			assetAssert.NoError(t, e)
			assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, d, e := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID)
				if e != nil {
					return e
				}
				if e = tx.Delete(ctx, models4datatug.NewDetectiveDocumentKey(scope.space, scope.project, models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID(success.Event.ID))); e != nil {
					return e
				}
				if e = tx.Delete(ctx, models4datatug.NewDetectiveDocumentKey(scope.space, scope.project, models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(ref.IncidentID, success.Event.Seq))); e != nil {
					return e
				}
				return writeDetectiveDocument(ctx, tx, r, d, scope.space, scope.project, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID, int64(before.LastSeq), before, s.now())
			}))
			denied, e := s.IncidentAction(ctx, "actor", request)
			if !errors.Is(e, ErrDetectiveUnavailable) || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
				t.Fatal("historical intent recreated rolled-back stream", e)
			}
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				current, e := s.incidentStore.(*HostedIncidentStore).readProjection(ctx, tx, scope, ref)
				if e != nil {
					return e
				}
				if !reflect.DeepEqual(current, before) {
					t.Fatal("replay rewrote projection")
				}
				return nil
			}))
		})
	}
}

type criterionReachableReaderFailure struct{ dal.RecordsReader }

func (criterionReachableReaderFailure) Next() (record.Record, error) {
	return nil, errCriterionCoverageReadFailure
}

type criterionReachableHistoryTx struct{ dal.ReadwriteTransaction }

func (tx criterionReachableHistoryTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	r, e := tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
	if e != nil {
		return nil, e
	}
	return criterionReachableReaderFailure{r}, nil
}
func TestCriterionReachableHistoryIterationAndNonRootKinds(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	first, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	base := s.project.db
	s.project.db = incidentFaultDB{DB: base, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction { return criterionReachableHistoryTx{tx} }}
	denied, e := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, first.Event.Seq))
	s.project.db = base
	if !errors.Is(e, errCriterionCoverageReadFailure) || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
		t.Fatal("unread history became no accepted roots", e)
	}
	overlay := HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "non-root-query-validators", ActionRequest: detective.ActionRequest{Type: "run-query-validators", Project: a.ProjectID, Environment: "demo", QueryID: "shipping/receipt", Inputs: run.Inputs}}
	result, e := s.Action(ctx, "actor", overlay)
	assetAssert.NoError(t, e)
	if result.Run == nil || result.Run.Kind != "query-validators" {
		t.Fatal("real query-validator fixture absent")
	}
	final, e := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, first.Event.Seq))
	assetAssert.NoError(t, e)
	if !final.Incident.ResolutionCriterion.Finalized {
		t.Fatal("query validator was mistaken for a root")
	}
}

type criterionReachableSupersessionTx struct {
	dal.ReadwriteTransaction
	oldFence string
	hit      *bool
}

func (tx criterionReachableSupersessionTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == models4datatug.DetectiveIncidentIntentsCollection && r.Key().ID == tx.oldFence {
		*tx.hit = true
		return errCriterionCoverageReadFailure
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func TestCriterionReachableSupersessionOldFenceReadFailureIsAtomic(t *testing.T) {
	ctx := context.Background()
	s, a, _, draft := criterionFixture(t)
	first, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	prior := criterionReadOperation(t, s, draft).State
	next := criterionCoverageClone(t, draft)
	next.OperationID = "failed-superseding-draft"
	next.ExpectedSeq = &first.Event.Seq
	next.Criterion.Version = 2
	next.Evidence = criterionAlternateEvidence(t, s, draft)
	before, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, e)
	base := s.project.db
	hit := false
	s.project.db = incidentFaultDB{DB: base, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return criterionReachableSupersessionTx{tx, criterionFenceID(prior), &hit}
	}}
	denied, e := s.IncidentAction(ctx, "actor", next)
	s.project.db = base
	if !hit || !errors.Is(e, errCriterionCoverageReadFailure) || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
		t.Fatal("old-fence read failure allowed replacement", hit, e)
	}
	after, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, e)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("failed replacement changed designation")
	}
	_, e = s.IncidentAction(ctx, "actor", next)
	assetAssert.NoError(t, e)
}
func TestCriterionReachableRepeatedQueryAndUnrelatedHistoricalRoot(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	var check detective.Check
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveChecksCollection, run.CheckID, &check)
	}))
	repeated := criterionCoverageClone(t, check)
	step := criterionCoverageClone(t, check.Steps[0])
	step.ID = "same-query-again"
	repeated.Steps = append(repeated.Steps, step)
	_, e := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-repeated-query-check", IfMatch: check.Version, ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &repeated}})
	assetAssert.NoError(t, e)
	_, e = s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	state := criterionReadOperation(t, s, draft).State
	if len(state.Definition.Check.Steps) != 2 || len(state.Definition.Queries) != 1 {
		t.Fatal("repeated query changed complete closure deduplication")
	}
	baseline := criterionCoverageClone(t, check)
	baseline.ID = "unrelated-history-root"
	baseline.Version = 0
	_, e = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-unrelated-history-check", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &baseline}})
	assetAssert.NoError(t, e)
	unrelated := run
	unrelated.OperationID = "unrelated-historical-root"
	unrelated.CheckID = baseline.ID
	_, e = s.Action(ctx, "actor", unrelated)
	assetAssert.NoError(t, e)
	// Exercise the existing historical record classifier with an actual produced
	// run whose older schema lacked root metadata. It grants no current proof.
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, a := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", unrelated.OperationID)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		a.Root = nil
		return tx.Set(ctx, r)
	}))
	current, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, e)
	finalized, e := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, current.Incident.LastSeq))
	assetAssert.NoError(t, e)
	if !finalized.Incident.ResolutionCriterion.Finalized {
		t.Fatal("unrelated historical root prevented designation")
	}
}

func TestCriterionReachableRootPreparationKeepsDefinitionAndIncidentOwnership(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	_, e := s.Action(ctx, "actor", run)
	assetAssert.NoError(t, e)
	accepted := readCriterionAcceptance(t, s, a, run)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	ref, e := incidents.ParseIncidentRef(draft.IncidentRef)
	assetAssert.NoError(t, e)
	var original incidents.Incident
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		original, e = s.incidentStore.(*HostedIncidentStore).readProjection(ctx, tx, scope, ref)
		return e
	}))
	for _, mode := range []string{"missing-admitted-query", "malformed-ref", "missing-incident", "corrupt-incident-ref", "other-environment"} {
		t.Run(mode, func(t *testing.T) {
			value := criterionCoverageClone(t, original)
			if mode == "corrupt-incident-ref" {
				value.Ref.IncidentID = "different-incident"
			}
			if mode == "other-environment" {
				value.Projects[0].Environment = "other"
			}
			if mode == "corrupt-incident-ref" || mode == "other-environment" {
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, d, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID)
					if e != nil {
						return e
					}
					return writeDetectiveDocument(ctx, tx, r, d, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID, d.Revision+1, value, s.now())
				}))
			}
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				catalog, e := detective.LoadCatalog(ctx, run.CheckID, "", detectiveCatalogReader{tx: tx, space: a.SpaceID, project: a.ProjectID})
				if e != nil {
					return e
				}
				queries := accepted.AcceptedQueries
				refs := []string{}
				switch mode {
				case "missing-admitted-query":
					queries = nil
				case "malformed-ref":
					refs = []string{"bad"}
				case "missing-incident":
					refs = []string{ref.StoreID + "/INC-nonexistent"}
				}
				root, writes, e := s.prepareRootAcceptance(ctx, tx, "actor", run, catalog, queries, accepted.Root.Inputs, accepted.Root.Source, accepted.Manifest, refs, s.now())
				if mode == "other-environment" {
					if e != nil || root == nil || len(root.Associations) != 0 || len(writes) == 0 {
						t.Fatal("foreign environment acquired Incident association", e)
					}
				} else if e == nil || root != nil || writes != nil {
					t.Fatal("incomplete root ownership admitted", e)
				}
				return nil
			}))
			// Keep the same actual source fixture valid for the following independent case.
			if mode == "corrupt-incident-ref" || mode == "other-environment" {
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, d, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID)
					if e != nil {
						return e
					}
					return writeDetectiveDocument(ctx, tx, r, d, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID, d.Revision+1, original, s.now())
				}))
			}
		})
	}
	// The disjoint private-operation validator refuses a different action kind,
	// even when the retained operation is otherwise genuinely admitted.
	current, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, e)
	draft.ExpectedSeq = &current.Incident.LastSeq
	_, e = s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	op := criterionReadOperation(t, s, draft)
	wrong := criterionCoverageClone(t, draft)
	wrong.Type = "other"
	if e = validateCriterionOperation(ctx, scope, wrong, op); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal("foreign operation kind accepted", e)
	}
}
