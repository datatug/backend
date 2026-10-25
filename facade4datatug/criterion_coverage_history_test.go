package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestCriterionCoverageHistoricalClassificationRefusesCorruptAcceptance(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	first, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	_, e = s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, first.Event.Seq))
	assetAssert.NoError(t, e)
	_, e = s.Action(ctx, "actor", run)
	assetAssert.NoError(t, e)
	acceptance := readCriterionAcceptance(t, s, a, run)
	state := criterionReadOperation(t, s, draft).State
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	var saved detective.CheckRun
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, acceptance.RunID, &saved)
	}))
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveCasesCollection, "coverage-case")
		return writeDetectiveDocument(ctx, tx, r, doc, a.SpaceID, a.ProjectID, models4datatug.DetectiveCasesCollection, "coverage-case", 1, detective.Case{ID: "coverage-case", Version: 1, IncidentRefs: []string{draft.IncidentRef}}, s.now())
	}))
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveCasesCollection, "coverage-case-no-link")
		return writeDetectiveDocument(ctx, tx, r, d, a.SpaceID, a.ProjectID, models4datatug.DetectiveCasesCollection, "coverage-case-no-link", 1, detective.Case{ID: "coverage-case-no-link", Version: 1}, s.now())
	}))
	for name, change := range map[string]func(*models4datatug.DetectiveRunAcceptance, *detective.CheckRun){
		"malformed header":     func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) { a.Version = 2 },
		"wrong run actor":      func(_ *models4datatug.DetectiveRunAcceptance, r *detective.CheckRun) { r.Actor = "other" },
		"query validator root": func(_ *models4datatug.DetectiveRunAcceptance, r *detective.CheckRun) { r.Kind = "query-validators" },
		"unknown run kind":     func(_ *models4datatug.DetectiveRunAcceptance, r *detective.CheckRun) { r.Kind = "unknown" },
		"unretained root clock": func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) {
			a.Root.ServerStartedAt = time.Time{}
		},
		"invalid full closure": func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) {
			a.Root.Definition.Check.ID = "other"
		},
		"invalid typed input": func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) {
			a.Root.Inputs["invalid name!"] = a.Root.Inputs["order_id"]
		},
		"foreign association": func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) {
			a.Root.Associations[0].IncidentRef = "bad"
		},
		"different retained manifest": func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) { a.Manifest.Ref = "other" },
		"missing selected root input": func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) { a.Root.Inputs = nil },
		"legacy malformed manifest": func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) {
			a.Root = nil
			a.Manifest.AuditSHA256 = "bad"
		},
		"legacy missing source": func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) {
			a.Root = nil
			for k, q := range a.AcceptedQueries {
				q.SourcePin = nil
				a.AcceptedQueries[k] = q
			}
		},
		"legacy conflicting sources": func(a *models4datatug.DetectiveRunAcceptance, _ *detective.CheckRun) {
			a.Root = nil
			for _, q := range a.AcceptedQueries {
				other := criterionCoverageClone(t, q)
				other.SourcePin.SourceID = "different"
				a.AcceptedQueries["other"] = other
				break
			}
		},
		"legacy lost Case link": func(a *models4datatug.DetectiveRunAcceptance, r *detective.CheckRun) {
			a.Root = nil
			a.Manifest = nil
			r.CaseID = "coverage-case-no-link"
		},
		"legacy Session Case without manifest": func(a *models4datatug.DetectiveRunAcceptance, r *detective.CheckRun) {
			a.Root = nil
			a.Manifest = nil
			r.CaseID = ""
			a.SessionPin = &sessioncontext.DetectiveInputPin{Dispatch: sessioncontext.DetectiveDispatchBinding{CaseID: "case"}}
		},
		"legacy Case missing": func(a *models4datatug.DetectiveRunAcceptance, r *detective.CheckRun) {
			a.Root = nil
			a.Manifest = nil
			r.CaseID = "missing-case"
		},
		"legacy Case cannot classify": func(a *models4datatug.DetectiveRunAcceptance, r *detective.CheckRun) {
			a.Root = nil
			a.Manifest = nil
			r.CaseID = "coverage-case"
		},
	} {
		t.Run(name, func(t *testing.T) {
			ac := criterionCoverageClone(t, *acceptance)
			r := criterionCoverageClone(t, saved)
			change(&ac, &r)
			assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				ar, v := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
				if err := tx.Get(ctx, ar); err != nil {
					return err
				}
				*v = ac
				rr, doc, err := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, r.ID)
				if err != nil {
					return err
				}
				if err := tx.Set(ctx, ar); err != nil {
					return err
				}
				return writeDetectiveDocument(ctx, tx, rr, doc, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, r.ID, doc.Revision+1, r, s.now())
			}))
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				found, err := s.criterionHasAcceptedRoot(ctx, tx, scope, state)
				if err == nil || found {
					t.Fatalf("corrupt history classified as accepted/absent: %v %v", found, err)
				}
				return nil
			}))
		})
	}
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		ar, value := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
		if e := tx.Get(ctx, ar); e != nil {
			return e
		}
		rr, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, saved.ID)
		if e != nil {
			return e
		}
		*value = *acceptance
		if e = tx.Set(ctx, ar); e != nil {
			return e
		}
		if e = writeDetectiveDocument(ctx, tx, rr, doc, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, saved.ID, doc.Revision+1, saved, s.now()); e != nil {
			return e
		}
		wrong := record.NewRecordWithData(record.NewKeyWithParentAndID(ar.Key().Parent(), models4datatug.DetectiveRunAcceptancesCollection, "wrong-key"), acceptance)
		return tx.Insert(ctx, wrong)
	}))
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if found, e := s.criterionHasAcceptedRoot(ctx, tx, scope, state); e == nil || found {
			t.Fatal("wrong-key history classified")
		}
		return nil
	}))

}
func TestCriterionCoverageDefinitionAndSelectionRefusals(t *testing.T) {
	ctx := context.Background()
	for _, queries := range []map[string]models4datatug.DetectiveAcceptedQuery{nil, {"query": {Revision: "r", JSON: json.RawMessage(`{}`)}}} {
		_, _, err := criterionDefinition(ctx, "root", detective.Catalog{Checks: map[string]detective.Check{"root": {ID: "root", Steps: []detective.Step{{Kind: "query", QueryID: "missing"}}}}}, queries)
		if err == nil {
			t.Fatal("missing admitted query accepted")
		}
	}
	if _, _, err := criterionDefinition(ctx, "missing", detective.Catalog{}, nil); err == nil {
		t.Fatal("invalid closure accepted")
	}
	if _, err := criterionSelectedInputs(nil, nil); err == nil {
		t.Fatal("nil selection accepted")
	}
	s, _, _, draft := criterionFixture(t)
	authority, err := s.prepareShippingContext(ctx, "actor", draft.SpaceID, draft.Project, draft.Evidence)
	assetAssert.NoError(t, err)
	evidence := criterionCoverageClone(t, *draft.Evidence)
	evidence.Context.Bindings[0].InputName = "other"
	if _, err = criterionSelectedInputs(authority, &evidence); err == nil {
		t.Fatal("undeclared binding accepted")
	}
	evidence = criterionCoverageClone(t, *draft.Evidence)
	evidence.Context.Bindings[0].RevisionID = "missing"
	if _, err = criterionSelectedInputs(authority, &evidence); err == nil {
		t.Fatal("missing revision accepted")
	}
	if incidentActionShape(HostedIncidentAction{Run: &incidents.CheckRunRef{}}) || incidentActionShape(HostedIncidentAction{Type: "create", CriterionVersion: 1}) {
		t.Fatal("mixed ordinary action accepted")
	}
	// A genuine input still survives detachment without scalar coercion.
	values, err := criterionSelectedInputs(authority, draft.Evidence)
	assetAssert.NoError(t, err)
	if values["order_id"].Scalar.Type != apicontract.ValueTypeInteger {
		t.Fatal("typed selected value lost")
	}
}
