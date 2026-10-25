package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"strings"
	"testing"
)

func TestCriterionResidualFinalRootDocumentCapacityRefusesBeforePublication(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	// Source definitions are saved/admitted normally. Large legitimate prose is
	// inside each Core query limit; no synthetic source pin or successful proof.
	queryRead, e := s.project.ReadSharedProjectQuery(ctx, "actor", a.SpaceID, a.ProjectID, "shipping", "receipt")
	assetAssert.NoError(t, e)
	var original datatug.QueryDefWithFolderPath
	assetAssert.NoError(t, strictAssetDecode(queryRead.Query, &original))
	saves := make([]dto.SaveQueryRequest, 4)
	responses := make([]*dto.SaveQueryResponse, 4)
	check := detective.Check{ID: "bounded-root-document", Title: "Bounded root document", Inputs: []detective.Input{{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}}}
	for i := range saves {
		q := criterionCoverageClone(t, original)
		q.ID = fmt.Sprintf("root-document-%d", i)
		q.Purpose = strings.Repeat("x", 60000)
		save := sharedQuerySaveRequest(a.ProjectID, fmt.Sprintf("save-root-document-%d", i))
		save.Query = q
		responses[i], e = s.project.SaveSharedProjectQuery(ctx, "actor", a.SpaceID, save)
		assetAssert.NoError(t, e)
		saves[i] = save
		check.Steps = append(check.Steps, detective.Step{ID: fmt.Sprintf("query-%d", i), Kind: "query", QueryID: "shipping/" + q.ID, Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}})
	}
	_, e = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-bounded-root-check", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
	assetAssert.NoError(t, e)
	draft.Criterion.CheckID = check.ID
	draft.OperationID = "bounded-root-first-draft"
	created, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	admitted := criterionReadOperation(t, s, draft).State
	refs := []string{draft.IncidentRef}
	value := apicontract.NewIntegerValue("11045")
	for i := 0; i < 50; i++ {
		incident, e := s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: fmt.Sprintf("root-document-incident-%d", i), Type: "create", Title: "Actual related Incident", Context: map[string]detective.InputValue{"order_id": {Scalar: &value}}})
		assetAssert.NoError(t, e)
		refs = append(refs, incident.Incident.Ref.String())
	}
	// Determine padding from the real admitted definition and actual related
	// references. This calculates a boundary; it is never persisted as proof.
	root := models4datatug.DetectiveRootAcceptance{Version: 1, CheckID: check.ID, Environment: "demo", Source: &admitted.Source, Inputs: criterionInputs(admitted.Manifest.Inputs), ManifestRef: admitted.Manifest.Ref, Definition: admitted.Definition, DefinitionDigest: admitted.Criterion.DefinitionDigest, ServerStartedAt: s.now()}
	for _, ref := range refs {
		root.Associations = append(root.Associations, models4datatug.IncidentNativeAssociation{SpaceID: a.SpaceID, ProjectID: a.ProjectID, IncidentRef: ref})
	}
	finalized := admitted.Criterion
	at := s.now()
	finalized.FinalizedAt = &at
	finalized.Finalized = true
	finalized.Version = 3
	payload, e := json.Marshal(finalized)
	assetAssert.NoError(t, e)
	before, e := json.Marshal(root)
	assetAssert.NoError(t, e)
	// Keep the first Root encoding inside the limit, but its required retained
	// criterion pushes the second encoding beyond the same unchanged limit.
	target := models4datatug.MaxDetectiveRecordBytes - len(payload) + 10
	extra := target - len(before)
	for i := range saves {
		pad := extra / len(saves)
		if i < extra%len(saves) {
			pad++
		}
		saves[i].Query.Purpose += strings.Repeat("x", pad)
		saves[i].IfNoneMatch = false
		saves[i].IfMatch = responses[i].Revision
		saves[i].OperationID += "-near-boundary"
		responses[i], e = s.project.SaveSharedProjectQuery(ctx, "actor", a.SpaceID, saves[i])
		assetAssert.NoError(t, e)
	}
	next := criterionCoverageClone(t, draft)
	next.OperationID = "bounded-root-updated-draft"
	next.ExpectedSeq = &created.Event.Seq
	next.Criterion.Version = 2
	actual, e := s.IncidentAction(ctx, "actor", next)
	assetAssert.NoError(t, e)
	final := criterionFinalizeRequest(next, actual.Event.Seq)
	final.OperationID = "bounded-root-final"
	_, e = s.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, e)
	state := criterionReadOperation(t, s, final).State
	run.CheckID = check.ID
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		catalog, e := detective.LoadCatalog(ctx, check.ID, "", detectiveCatalogReader{tx: tx, space: a.SpaceID, project: a.ProjectID})
		if e != nil {
			return e
		}
		queries := map[string]models4datatug.DetectiveAcceptedQuery{}
		for _, q := range state.Definition.Queries {
			queries[q.QueryID] = models4datatug.DetectiveAcceptedQuery{Revision: q.Revision, JSON: q.DefinitionJSON, SourcePin: &state.Source}
		}
		// All query sources have just been admitted by the actual draft/finalize
		// owner; the root helper is invoked without execution or committing writes.
		denied, writes, e := s.prepareRootAcceptance(ctx, tx, "actor", run, catalog, queries, criterionInputs(state.Manifest.Inputs), &state.Source, &state.Manifest, refs, s.now())
		if e == nil || denied != nil || writes != nil {
			t.Fatal("post-criterion Root capacity admitted durable metadata", e)
		}
		// The same complete definition/inputs/source and related identities fit
		// before attaching the criterion, proving this is the second bound.
		root.Definition = state.Definition
		root.DefinitionDigest = state.Criterion.DefinitionDigest
		raw, e := detectiveJSON(root)
		assetAssert.NoError(t, e)
		root.Criterion, e = models4datatug.NewDetectiveAcceptedCriterion(state.Criterion)
		assetAssert.NoError(t, e)
		withCriterion, e := json.Marshal(root)
		assetAssert.NoError(t, e)
		if len(raw) > models4datatug.MaxDetectiveRecordBytes || len(withCriterion) <= models4datatug.MaxDetectiveRecordBytes {
			t.Fatalf("wrong boundary before=%d after=%d", len(raw), len(withCriterion))
		}
		return nil
	}))
}
